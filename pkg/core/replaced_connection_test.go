package core

import (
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

// What an edge client brings once it has been replaced is ignored, however late it comes: it may have decided to apply it
// just before it was closed.
func TestLateFeaturesFromAReplacedConnectionAreIgnored(t *testing.T) {
	for name, replace := range map[string]func(*Config){ // every way to replace one
		"active rest":  func(c *Config) { c.ActiveRest(2 * time.Hour) },
		"passive rest": func(c *Config) { c.PassiveRest(time.Hour) },
		"streaming":    func(c *Config) { c.Streaming() },
	} {
		t.Run(name, func(t *testing.T) { testLateFeaturesAreIgnored(t, replace) })
	}
}

func testLateFeaturesAreIgnored(t *testing.T, replace func(*Config)) {
	var sources []*planSource
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source := &planSource{repository: repository}
		sources = append(sources, source)
		repository.ProcessFeatures([]*models.FeatureState{pastry(int64(len(sources)), "from its own connection")})
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	read := func() any { return config.StringEvaluation(t.Context(), "pastry", "none", nil).Value }
	old := sources[0].repository
	receiver := interfaces.ReceiverFor(old, "")
	assert.True(t, receiver.Current())

	replace(config)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	require.Len(t, sources, 2)
	drainEvents(config)

	late := []*models.FeatureState{pastry(9, "late")}
	old.ProcessFeatures(late)
	interfaces.ProcessFeaturesFor(old, "", late)
	old.ProcessFeature(late[0])
	old.ProcessDeleteFeature(late[0])
	assert.False(t, receiver.Current())
	assert.False(t, receiver.ProcessFeatures(late))
	assert.False(t, receiver.ProcessFeature(late[0]))
	assert.False(t, receiver.ProcessDeleteFeature(late[0]))
	assert.False(t, interfaces.ReceiverFor(old, "").Current())
	assert.Equal(t, "from its own connection", read())
	assert.Empty(t, drainEvents(config))

	sources[1].repository.ProcessFeature(pastry(3, "new"))
	assert.Equal(t, "new", read())
}

// Nor does its end count: an edge client may be stopped by its server just before it is replaced, and report it just after.
func TestALateStopOfAReplacedConnectionIsIgnored(t *testing.T) {
	for name, reason := range map[string]error{"rejected": errors.ErrKeyRejected, "stale": errors.ErrServerRequestedStop} {
		for state, ready := range map[string]bool{"ready": true, "not ready": false} {
			t.Run(name+" "+state, func(t *testing.T) {
				var sources []*planSource
				config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
					sources = append(sources, &planSource{repository: repository})
					if ready {
						repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
					}
					return sources[len(sources)-1], nil
				}).ActiveRest(time.Hour)
				t.Cleanup(config.Shutdown)
				config.WithWaitForData(20 * time.Millisecond)
				var told []models.ConnectionEvent
				config.AddConnectionEventListener(func(event models.ConnectionEvent) { told = append(told, event) })
				_ = config.Init(openfeature.EvaluationContext{})
				config.ActiveRest(2 * time.Hour)
				_ = config.Init(openfeature.EvaluationContext{})
				require.Len(t, sources, 2)

				config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(reason, "status"), "late", nil)
				time.Sleep(2 * afterInitDelay)
				assert.Empty(t, drainEvents(config))
				assert.Empty(t, told)
				assert.False(t, config.ConnectionFailed())
				assert.False(t, config.EnvironmentStale())
				sources[1].repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new")})
				assert.Equal(t, "new", config.StringEvaluation(t.Context(), "pastry", "none", nil).Value)

				config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(reason, "status"), "its own", nil)
				assert.Len(t, told, 1, "the new one's own end counts")
			})
		}
	}
}

// A connection's end that is still waiting to be told to OpenFeature (until Init's result is recorded) is not told of the
// connection that has replaced it:
func TestAStaleEventStillHeldIsDroppedWithItsConnection(t *testing.T) {
	var sources []*planSource
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		sources = append(sources, &planSource{repository: repository})
		repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
		return sources[len(sources)-1], nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrServerRequestedStop, "status 236"), "stale", nil)
	config.ActiveRest(2 * time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	time.Sleep(3 * afterInitDelay)
	assert.Empty(t, drainEvents(config))
}

// ... nor is one that OpenFeature has not read yet, though what else it has not read is:
func TestAStaleEventNotYetReadIsDroppedWithItsConnection(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	sources[0].repository.ProcessFeature(pastry(2, "changed"))
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrServerRequestedStop, "status 236"), "stale", nil)
	sources[0].repository.ProcessFeature(pastry(3, "changed again"))
	require.Len(t, config.EventChannel(), 3)
	config.ActiveRest(2 * time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	events := drainEvents(config)
	require.Len(t, events, 2)
	for _, event := range events {
		assert.Equal(t, openfeature.ProviderConfigChange, event.EventType)
	}
}

// A listener told only after the connection has been replaced (here by the listener before it) is told nothing that is no
// longer true:
func TestAListenerIsNotToldOfAReplacedConnectionsEnd(t *testing.T) {
	for name, reason := range map[string]error{"rejected": errors.ErrKeyRejected, "stale": errors.ErrServerRequestedStop} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			config := newReplaceableProvider(t, &sources)
			var told []string
			listen := func(name string, then func()) {
				config.AddConnectionEventListener(func(models.ConnectionEvent) {
					told = append(told, name)
					then()
				})
			}
			listen("first", func() {
				if len(sources) == 1 {
					config.ActiveRest(2 * time.Hour)
					assert.NoError(t, config.Init(openfeature.EvaluationContext{}))
				}
			})
			listen("second", func() {})
			config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(reason, "status"), "the old one", nil)
			require.Len(t, sources, 2)
			assert.Equal(t, []string{"first"}, told)

			config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(reason, "status"), "its own", nil)
			assert.Equal(t, []string{"first", "first", "second"}, told, "the new one's own end is told to both")
		})
	}
}

// newReplaceableProvider is an initialised provider whose edge clients have features at once, and are added to sources:
func newReplaceableProvider(t *testing.T, sources *[]*planSource) *Config {
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source := &planSource{repository: repository}
		*sources = append(*sources, source)
		repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
		return source, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	return config
}

// Checking that a connection has not been replaced and applying what it brought are one step. The versions are all the same,
// so whichever set is applied last is the one held: the new connection's.
func TestReplacingAConnectionWhileItsFeaturesArrive(t *testing.T) {
	for range 300 {
		var sources []*planSource
		config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			sources = append(sources, &planSource{repository: repository})
			value := "old"
			if len(sources) > 1 {
				value = "new"
			}
			repository.ProcessFeatures([]*models.FeatureState{pastry(1, value)})
			return sources[len(sources)-1], nil
		}).ActiveRest(time.Hour)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		old := sources[0].repository
		done := make(chan struct{})
		var arriving sync.WaitGroup
		for range 4 {
			arriving.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
						old.ProcessFeatures([]*models.FeatureState{pastry(1, "old")})
						old.ProcessFeature(pastry(1, "old"))
					}
				}
			})
		}
		config.ActiveRest(2 * time.Hour)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		close(done)
		arriving.Wait()
		require.Equal(t, "new", config.StringEvaluation(t.Context(), "pastry", "none", nil).Value)
		config.Shutdown()
	}
}

// A read waiting for its context's features when the connection is replaced gets them from the new one:
func TestAReadCarriesOnWaitingForTheNewConnection(t *testing.T) {
	var sources []*planSource
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		sources = append(sources, &planSource{repository: repository})
		if len(sources) == 1 {
			interfaces.ProcessFeaturesFor(repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
		}
		return sources[len(sources)-1], nil
	}).ActiveRest(time.Hour)
	config.WithWaitForData(2 * time.Second)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))

	read := make(chan openfeature.StringResolutionDetail, 1)
	go func() { read <- readPastry(config, "paid") }()
	require.Eventually(t, func() bool { return config.context.activeHeader() == paidHeader }, time.Second, time.Millisecond)
	config.ActiveRest(2 * time.Hour)
	started := make(chan error, 1)
	go func() {
		started <- config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"}))
	}()
	require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Microsecond)
	assert.Equal(t, []string{paidHeader}, sources[1].asked)
	time.Sleep(3 * stopCheckInterval)
	interfaces.ProcessFeaturesFor(sources[1].repository, paidHeader, []*models.FeatureState{pastry(1, "paid value")})
	result := <-read
	assert.NoError(t, result.Error())
	assert.Equal(t, "paid value", result.Value)
	assert.NoError(t, <-started)
}
