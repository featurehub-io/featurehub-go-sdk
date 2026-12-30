package core

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planSource is an edge client whose answers the test gives itself, through its repository:
type planSource struct {
	repository interfaces.InternalRepository
	mu         sync.Mutex
	asked      []string
	reason     error
}

func (s *planSource) Connect()    {}
func (s *planSource) Poll() error { return nil }
func (s *planSource) Close()      { s.stop(errors.ErrClientClosed) }
func (s *planSource) stop(reason error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reason = reason
}
func (s *planSource) Stopped() bool { return s.StopReason() != nil }
func (s *planSource) StopReason() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}
func (s *planSource) ContextChange(header string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, header)
}
func (s *planSource) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.asked)
}

const (
	freeHeader = "plan=free,userkey=ling"
	paidHeader = "plan=paid,userkey=ling"
)

func onPlan(plan string) openfeature.FlattenedContext {
	return openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": plan}
}

func pastry(version int64, value string) *models.FeatureState {
	return &models.FeatureState{ID: "pastry-id", Key: "pastry", Type: models.TypeString, Version: version, Value: value}
}

// newPlanProvider is a server-evaluated provider for one user, Ling, on the free plan, holding the pastry feature at
// version 5 for it:
func newPlanProvider(t *testing.T, features ...*models.FeatureState) (*Config, *planSource) {
	t.Helper()
	if features == nil {
		features = []*models.FeatureState{pastry(5, "free value")}
	}
	source := &planSource{}
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source.repository = repository
		source.stop(nil) // (it is used again for a new connection)
		interfaces.ProcessFeaturesFor(repository, freeHeader, features)
		return source, nil
	}).ActiveRest(time.Hour)
	config.WithWaitForData(100 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
	drainEvents(config)
	return config, source
}

func drainEvents(config *Config) []openfeature.Event {
	var events []openfeature.Event
	for {
		select {
		case event := <-config.events:
			events = append(events, event)
		default:
			return events
		}
	}
}

func readPastry(config *Config, plan string) openfeature.StringResolutionDetail {
	return config.StringEvaluation(context.Background(), "pastry", "none", onPlan(plan))
}

// The protocol's new-context-older-version: the first full set after a change of context replaces everything held.
func TestTheFirstSetForANewContextReplacesNewerVersions(t *testing.T) {
	config, source := newPlanProvider(t)
	assert.ErrorContains(t, readPastry(config, "paid").Error(), string(openfeature.ProviderNotReadyCode))

	interfaces.ProcessFeaturesFor(source.repository, paidHeader, []*models.FeatureState{pastry(4, "paid value")})
	assert.Equal(t, "paid value", readPastry(config, "paid").Value)

	interfaces.ProcessFeaturesFor(source.repository, paidHeader, []*models.FeatureState{pastry(3, "older value")})
	assert.Equal(t, "paid value", readPastry(config, "paid").Value, "the update rule applies again afterwards")
}

// The protocol's new-context-single-update: until the new context's full set, single updates change nothing.
func TestSingleUpdatesWhileANewContextIsAwaitedChangeNothing(t *testing.T) {
	for name, held := range map[string][]*models.FeatureState{"held": {pastry(5, "free value")}, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			config, source := newPlanProvider(t, held...)
			if len(held) == 0 {
				interfaces.ProcessFeaturesFor(source.repository, freeHeader, []*models.FeatureState{})
			}
			readPastry(config, "paid")
			drainEvents(config)

			source.repository.ProcessFeature(pastry(9, "single value"))
			source.repository.ProcessDeleteFeature(&models.FeatureState{ID: "pastry-id", Key: "pastry"})
			assert.Len(t, config.currentRepository().featureMap(), len(held))
			assert.Empty(t, drainEvents(config))

			interfaces.ProcessFeaturesFor(source.repository, paidHeader, []*models.FeatureState{pastry(4, "paid value")})
			source.repository.ProcessFeature(pastry(6, "updated value"))
			assert.Equal(t, "updated value", readPastry(config, "paid").Value, "applied once the full set has arrived")
		})
	}
}

// A late set for the earlier context is not the new context's, and a stop leaves the held context's values:
func TestALateSetForTheEarlierContextIsIgnored(t *testing.T) {
	config, source := newPlanProvider(t)
	readPastry(config, "paid")
	interfaces.ProcessFeaturesFor(source.repository, freeHeader, []*models.FeatureState{pastry(8, "late value")})
	source.stop(errors.NewStopReason(errors.ErrKeyRejected, "status 403"))

	assert.ErrorContains(t, readPastry(config, "paid").Error(), string(openfeature.ProviderNotReadyCode))
	assert.Equal(t, "free value", readPastry(config, "free").Value)
}

const strategyJSON = `{"id":"pastry-id","key":"pastry","type":"STRING","version":1,"value":"plain","strategies":[
	{"id":"s1","name":"n","percentage":0,"percentageAttributes":null,"attributes":[
		{"id":"a1","conditional":"EQUALS","fieldName":"country","type":"STRING","values":["%"]}],"value":"special"}]}`

func pastryFor(t *testing.T, country string) *models.FeatureState {
	feature := &models.FeatureState{}
	require.NoError(t, json.Unmarshal([]byte(strategyFor(country)), feature))
	return feature
}

func strategyFor(country string) string {
	out := []byte{}
	for _, c := range []byte(strategyJSON) {
		if c == '%' {
			out = append(out, country...)
		} else {
			out = append(out, c)
		}
	}
	return string(out)
}

// The protocol's strategies-only-change:
func TestStrategiesOnlyChange(t *testing.T) {
	for name, send := range map[string]func(*ClientFeatureHubRepository, *models.FeatureState){
		"full set": func(r *ClientFeatureHubRepository, f *models.FeatureState) {
			r.ProcessFeatures([]*models.FeatureState{f})
		},
		"single": func(r *ClientFeatureHubRepository, f *models.FeatureState) { r.ProcessFeature(f) },
	} {
		t.Run(name, func(t *testing.T) {
			config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
			repository := config.repo()
			repository.ProcessFeatures([]*models.FeatureState{pastryFor(t, "thailand")})
			drainEvents(config)
			inNZ := openfeature.FlattenedContext{"country": "nz"}
			assert.Equal(t, "plain", config.StringEvaluation(t.Context(), "pastry", "none", inNZ).Value)

			send(repository, pastryFor(t, "nz"))
			assert.Equal(t, "special", config.StringEvaluation(t.Context(), "pastry", "none", inNZ).Value)
			events := drainEvents(config)
			require.Len(t, events, 1)
			assert.Equal(t, []string{"pastry"}, events[0].FlagChanges)

			send(repository, pastryFor(t, "nz"))
			assert.Empty(t, drainEvents(config), "the same set decoded afresh is no change")
		})
	}
}

func TestAbsentNullAndEmptyStrategiesAreTheSame(t *testing.T) {
	none, empty := pastry(1, "v"), pastry(1, "v")
	empty.Strategies = models.Strategies{}
	assert.False(t, replaces(none, empty))
	assert.False(t, replaces(empty, none))
	nullAttributes, emptyAttributes := pastry(1, "v"), pastry(1, "v")
	nullAttributes.Strategies = models.Strategies{{ID: "s", Percentage: 5}}
	emptyAttributes.Strategies = models.Strategies{{ID: "s", Percentage: 5, Attributes: []*models.StrategyAttribute{}, PercentageAttributes: new([]string{})}}
	assert.False(t, replaces(nullAttributes, emptyAttributes))
}

func named(id, key string, version int64) *models.FeatureState {
	return &models.FeatureState{ID: id, Key: key, Type: models.TypeString, Version: version, Value: id}
}

func heldKeys(r *ClientFeatureHubRepository) map[string]string {
	keys := map[string]string{}
	for key, f := range r.featureMap() {
		keys[key] = f.ID
	}
	return keys
}

// The protocol's renamed_feature: versions, swapped_keys and new_key_in_use.
func TestRenamedFeatures(t *testing.T) {
	set := func(features ...*models.FeatureState) func(*ClientFeatureHubRepository) {
		return func(r *ClientFeatureHubRepository) { r.ProcessFeatures(features) }
	}
	single := func(f *models.FeatureState) func(*ClientFeatureHubRepository) {
		return func(r *ClientFeatureHubRepository) { r.ProcessFeature(f) }
	}
	for name, test := range map[string]struct {
		held []*models.FeatureState
		send func(*ClientFeatureHubRepository)
		want map[string]string
		keys []string
	}{
		"set, same version":      {[]*models.FeatureState{named("1", "old", 1)}, set(named("1", "new", 1)), map[string]string{"new": "1"}, []string{"old", "new"}},
		"set, lower version":     {[]*models.FeatureState{named("1", "old", 3)}, set(named("1", "new", 1)), map[string]string{"new": "1"}, []string{"old", "new"}},
		"single, same version":   {[]*models.FeatureState{named("1", "old", 1)}, single(named("1", "new", 1)), map[string]string{"new": "1"}, []string{"old", "new"}},
		"single, late":           {[]*models.FeatureState{named("1", "new", 2)}, single(named("1", "old", 1)), map[string]string{"new": "1"}, nil},
		"set, swapped":           {[]*models.FeatureState{named("1", "a", 5), named("2", "b", 1)}, set(named("1", "b", 1), named("2", "a", 1)), map[string]string{"b": "1", "a": "2"}, []string{"a", "b"}},
		"single, new key in use": {[]*models.FeatureState{named("1", "a", 1), named("2", "b", 5)}, single(named("1", "b", 2)), map[string]string{"a": "1", "b": "2"}, nil},
		"no ids":                 {[]*models.FeatureState{named("", "a", 1)}, single(named("", "b", 1)), map[string]string{"a": "", "b": ""}, []string{"b"}},
	} {
		t.Run(name, func(t *testing.T) {
			config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
			repository := config.repo()
			repository.ProcessFeatures(test.held)
			drainEvents(config)
			test.send(repository)
			assert.Equal(t, test.want, heldKeys(repository))
			var keys []string
			for _, event := range drainEvents(config) {
				keys = append(keys, event.FlagChanges...)
			}
			assert.ElementsMatch(t, test.keys, keys)
		})
	}
}

// A delete finds a feature by its id before its key, whatever order the features are looked at in:
func TestADeletePrefersTheId(t *testing.T) {
	for range 50 {
		repository := NewClientFeatureHubRepository(NewConfig("", "", nil).Logger)
		repository.ProcessFeatures([]*models.FeatureState{named("1", "renamed", 1), named("", "old", 1)})
		repository.ProcessDeleteFeature(named("1", "old", 0))
		require.Equal(t, map[string]string{"old": ""}, heldKeys(repository))
	}
}

// Only a full set makes the provider ready: until it has one, the other features would be FLAG_NOT_FOUND.
func TestASingleFeatureDoesNotMakeTheProviderReady(t *testing.T) {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, nil)
	repository := config.repo()
	repository.ProcessFeature(pastry(2, "single"))
	repository.ProcessDeleteFeature(named("other", "other", 1))
	assert.False(t, repository.IsReady())
	repository.ProcessFeatures([]*models.FeatureState{pastry(1, "set")})
	assert.True(t, repository.IsReady())
	assert.Equal(t, "single", config.StringEvaluation(t.Context(), "pastry", "none", nil).Value, "the newer version is kept")
}

// The protocol's transport.context_of_features, for an edge client of the application's own: whatever was asked for before
// the plan changed to paid and back to free is for an earlier context, though the header is the same again.
func TestAReceiverFromBeforeTheContextChangedAndBackIsIgnored(t *testing.T) {
	config, source := newPlanProvider(t)
	old := interfaces.ReceiverFor(source.repository, freeHeader)
	assert.True(t, old.Current())
	assert.True(t, old.ProcessFeature(pastry(6, "newer free value")))
	assert.Equal(t, "newer free value", readPastry(config, "free").Value)

	assert.ErrorContains(t, readPastry(config, "paid").Error(), string(openfeature.ProviderNotReadyCode))
	assert.False(t, old.Current())
	assert.False(t, interfaces.ReceiverFor(source.repository, freeHeader).Current(), "made too late")
	assert.Equal(t, "newer free value", readPastry(config, "free").Value, "the features held are for free")

	assert.False(t, old.Current())
	assert.False(t, old.ProcessFeatures([]*models.FeatureState{pastry(7, "late")}))
	assert.False(t, old.ProcessFeature(pastry(8, "late")))
	assert.False(t, old.ProcessDeleteFeature(pastry(8, "late")))
	assert.Equal(t, "newer free value", readPastry(config, "free").Value)

	current := interfaces.ReceiverFor(source.repository, freeHeader)
	assert.True(t, current.ProcessFeatures([]*models.FeatureState{pastry(4, "free again")}))
	assert.Equal(t, "free again", readPastry(config, "free").Value)
	assert.True(t, current.ProcessDeleteFeature(pastry(4, "")))
	assert.ErrorContains(t, readPastry(config, "free").Error(), string(openfeature.FlagNotFoundCode))
}
