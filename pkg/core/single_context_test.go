package core

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contextSource is an edge client that evaluates a "dessert" feature for each context it is sent, as FeatureHub
// does for a server-evaluated key: the value names the context. delay (if set) says how long a context's features
// take to arrive.
type contextSource struct {
	repository interfaces.InternalRepository
	delay      func(header string) time.Duration

	mu      sync.Mutex
	changes []string
	stopped atomic.Bool
}

func (s *contextSource) Connect()    {}
func (s *contextSource) Poll() error { return nil }
func (s *contextSource) Close()      { s.stopped.Store(true) }
func (s *contextSource) Stopped() bool {
	return s.stopped.Load()
}
func (s *contextSource) StopReason() error {
	if s.stopped.Load() {
		return errors.NewStopReason(errors.ErrServerRequestedStop, "status 236")
	}
	return nil
}

func (s *contextSource) ContextChange(header string) {
	s.mu.Lock()
	s.changes = append(s.changes, header)
	s.mu.Unlock()
	var delay time.Duration
	if s.delay != nil {
		delay = s.delay(header)
	}
	go func() {
		time.Sleep(delay)
		interfaces.ProcessFeaturesFor(s.repository, header, []*models.FeatureState{
			{ID: "dessert-id", Key: "dessert", Type: models.TypeString, Version: 1, Value: dessertFor(header)},
		})
	}()
}

func (s *contextSource) changesFor(header string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, change := range s.changes {
		if change == header {
			count++
		}
	}
	return count
}

func dessertFor(header string) string {
	return "kwong pastry for " + header
}

// newContextProvider is a server-evaluated provider fed by a contextSource, initialised for Ling's context:
func newContextProvider(t *testing.T, delay func(header string) time.Duration) (*Config, *contextSource) {
	t.Helper()
	source := &contextSource{delay: delay}
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source.repository = repository
		return source, nil
	}).ActiveRest(0)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"country": "thailand"})))
	t.Cleanup(config.Shutdown)
	return config, source
}

var (
	lingContext = openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "country": "thailand"}
	ormContext  = openfeature.FlattenedContext{openfeature.TargetingKey: "orm", "country": "thailand"}
)

const (
	lingHeader = "country=thailand,userkey=ling"
	ormHeader  = "country=thailand,userkey=orm"
)

func TestTheInitContextResolvesWithoutAChange(t *testing.T) {
	config, source := newContextProvider(t, nil)

	result := config.StringEvaluation(context.Background(), "dessert", "none", lingContext)

	assert.Equal(t, dessertFor(lingHeader), result.Value)
	assert.NoError(t, result.Error())
	assert.Equal(t, 1, source.changesFor(lingHeader), "only Init sent it")
}

// The protocol's single-context check, for an asynchronous SDK: resolutions for two contexts made at once each get
// their own context's value, never the other's.
func TestEachContextGetsItsOwnFeatures(t *testing.T) {
	config, _ := newContextProvider(t, func(string) time.Duration { return 5 * time.Millisecond })

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		evaluationContext, header := lingContext, lingHeader
		if i%2 == 1 {
			evaluationContext, header = ormContext, ormHeader
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			result := config.StringEvaluation(context.Background(), "dessert", "none", evaluationContext)
			assert.NoError(t, result.Error())
			assert.Equal(t, dessertFor(header), result.Value, "never another context's value")
		}()
	}
	wg.Wait()
}

// A context change whose features arrive after the wait is PROVIDER_NOT_READY, not the previous context's value;
// the next resolution for that context waits again, and the source is asked once.
func TestAContextWhoseFeaturesAreLateIsNotReady(t *testing.T) {
	config, source := newContextProvider(t, func(header string) time.Duration {
		if header == ormHeader {
			return 300 * time.Millisecond
		}
		return 0
	})
	config.WithWaitForData(100 * time.Millisecond)

	late := config.StringEvaluation(context.Background(), "dessert", "none", ormContext)
	assert.Equal(t, "none", late.Value)
	assert.Equal(t, openfeature.ErrorReason, late.Reason)
	assert.ErrorContains(t, late.Error(), string(openfeature.ProviderNotReadyCode))

	require.Eventually(t, func() bool {
		return config.StringEvaluation(context.Background(), "dessert", "none", ormContext).Value == dessertFor(ormHeader)
	}, 2*time.Second, 20*time.Millisecond)
	assert.Equal(t, 1, source.changesFor(ormHeader), "the source is asked once")
}

// Once the source has stopped for good, only the context the features belong to resolves: any other is
// PROVIDER_NOT_READY, and nothing is fetched.
func TestAfterAStopOnlyTheHeldContextResolves(t *testing.T) {
	config, source := newContextProvider(t, nil)
	source.stopped.Store(true)

	other := config.StringEvaluation(context.Background(), "dessert", "none", ormContext)
	assert.Equal(t, "none", other.Value)
	assert.ErrorContains(t, other.Error(), string(openfeature.ProviderNotReadyCode))
	assert.Zero(t, source.changesFor(ormHeader), "nothing is fetched")

	held := config.StringEvaluation(context.Background(), "dessert", "none", lingContext)
	assert.NoError(t, held.Error())
	assert.Equal(t, dessertFor(lingHeader), held.Value, "the held context still resolves")
}

// An edge client that doesn't say which context its features are for (ProcessFeatures) is taken to be serving the
// active context:
func TestFeaturesOfNoKnownContextServeTheActiveOne(t *testing.T) {
	mockClient := &mockEdgeClient{}
	config := NewConfig("http://isaan.example", serverEvaluatedKey, newReadyMockEdgeProvider(mockClient)).ActiveRest(0)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", nil)))

	result := config.BooleanEvaluation(context.Background(), "ling", false, ormContext)
	assert.NoError(t, result.Error())
	assert.Equal(t, []string{"userkey=ling", ormHeader}, mockClient.contextChangeArgs, "the change is still sent")
}

// A second Init with another context waits for that context's features (the protocol's providers.initialisation):
func TestInitWithANewContextWaitsForItsFeatures(t *testing.T) {
	config, source := newContextProvider(t, func(header string) time.Duration {
		if header == ormHeader {
			return 100 * time.Millisecond
		}
		return 0
	})

	require.NoError(t, config.Init(openfeature.NewEvaluationContext("orm", map[string]any{"country": "thailand"})))

	assert.Equal(t, 1, source.changesFor(ormHeader))
	result := config.StringEvaluation(context.Background(), "dessert", "none", ormContext)
	assert.Equal(t, dessertFor(ormHeader), result.Value, "Init returned with the new context's features")
}

// ... and one whose features don't arrive in time is a GENERAL error, not success with the old context's features:
func TestInitWithANewContextThatIsLateIsAGeneralError(t *testing.T) {
	config, _ := newContextProvider(t, func(header string) time.Duration {
		if header == ormHeader {
			return time.Hour
		}
		return 0
	})
	config.WithWaitForData(100 * time.Millisecond)

	err := config.Init(openfeature.NewEvaluationContext("orm", map[string]any{"country": "thailand"}))

	var initErr *openfeature.ProviderInitError
	require.ErrorAs(t, err, &initErr)
	assert.Equal(t, openfeature.GeneralCode, initErr.ErrorCode)
}
