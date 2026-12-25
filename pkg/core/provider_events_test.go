package core

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lateEdgeProvider returns client, whose repository gets readyFeatures only when send is closed:
func lateEdgeProvider(client *mockEdgeClient, send chan struct{}) EdgeProviderFunc {
	return func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		go func() {
			<-send
			repository.ProcessFeatures(readyFeatures)
		}()
		return client, nil
	}
}

// nextEvent returns the provider's next event, failing the test if there is none within a second:
func nextEvent(t *testing.T, config *Config) openfeature.Event {
	t.Helper()
	select {
	case event := <-config.EventChannel():
		return event
	case <-time.After(time.Second):
		t.Fatal("no provider event was emitted")
		return openfeature.Event{}
	}
}

func assertNoEvent(t *testing.T, config *Config) {
	t.Helper()
	select {
	case event := <-config.EventChannel():
		t.Fatalf("unexpected provider event %s %v", event.EventType, event.FlagChanges)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestInitWaitsForTheFirstFeatures(t *testing.T) {
	send := make(chan struct{})
	config := NewConfig("http://localhost", "default/env/key*", lateEdgeProvider(&mockEdgeClient{}, send))

	done := make(chan error, 1)
	go func() { done <- config.Init(openfeature.EvaluationContext{}) }()

	select {
	case <-done:
		t.Fatal("Init returned before there were any features")
	case <-time.After(100 * time.Millisecond):
	}

	close(send)
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("Init did not return once the features arrived")
	}
	assertNoEvent(t, config) // OpenFeature emits PROVIDER_READY itself when Init succeeds
}

func TestInitGivesUpAfterWaitForDataAndAnnouncesReadyLater(t *testing.T) {
	send := make(chan struct{})
	config := NewConfig("http://localhost", "default/env/key*", lateEdgeProvider(&mockEdgeClient{}, send))
	config.WithWaitForData(100 * time.Millisecond)

	err := config.Init(openfeature.EvaluationContext{})
	require.Error(t, err)
	assert.False(t, isFatal(err), "the features may still arrive")
	assert.Contains(t, err.Error(), "did not become ready within 100ms")

	close(send)
	event := nextEvent(t, config)
	assert.Equal(t, openfeature.ProviderReady, event.EventType)
	assert.Equal(t, ProviderName, event.ProviderName)
}

func TestInitStopsWaitingWhenItsContextIsDone(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key*", newMockEdgeProvider(&mockEdgeClient{}))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := config.InitWithContext(ctx, openfeature.EvaluationContext{})

	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, isFatal(err))
}

// stoppingClient is an edge client that can be stopped from another goroutine (as rejected, unless reason is set
// before stop):
type stoppingClient struct {
	mockEdgeClient
	stop   atomic.Bool
	reason error
}

func (s *stoppingClient) Stopped() bool { return s.stop.Load() }
func (s *stoppingClient) StopReason() error {
	if !s.stop.Load() {
		return nil
	}
	if s.reason != nil {
		return s.reason
	}
	return errors.NewStopReason(errors.ErrKeyRejected, "status 401")
}

func TestInitStopsWaitingWhenTheClientStops(t *testing.T) {
	client := &stoppingClient{}
	config := NewConfig("http://localhost", "default/env/key*", func(*Config, interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return client, nil
	})
	go func() {
		// e.g. the key is rejected after Connect returns
		time.Sleep(100 * time.Millisecond)
		client.stop.Store(true)
	}()

	err := config.Init(openfeature.EvaluationContext{})

	assert.True(t, isFatal(err))
	assert.ErrorIs(t, err, errors.ErrKeyRejected, "the stop reason can be matched")
}

func TestInitStopsWaitingWhenShutDown(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key*", newMockEdgeProvider(&mockEdgeClient{}))

	done := make(chan error, 1)
	go func() { done <- config.Init(openfeature.EvaluationContext{}) }()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, config.ShutdownWithContext(context.Background()))

	select {
	case err := <-done:
		assert.True(t, isFatal(err))
	case <-time.After(time.Second):
		t.Fatal("Init kept waiting after Shutdown")
	}
}

func TestFeatureChangesAreConfigurationChangeEvents(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key*", nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	repository := config.repo()

	// the first features make the provider ready, which is not a change
	repository.ProcessFeatures([]*models.FeatureState{
		{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: true, Version: 1},
		{ID: "id-orm", Key: "orm", Type: models.TypeBoolean, Value: true, Version: 1},
		{ID: "id-keep", Key: "keep-silent", Type: models.TypeString, Value: "chago", Version: 1},
	})
	assertNoEvent(t, config)

	// a newer version
	repository.ProcessFeature(&models.FeatureState{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: false, Version: 2})
	event := nextEvent(t, config)
	assert.Equal(t, openfeature.ProviderConfigChange, event.EventType)
	assert.Equal(t, []string{"ling"}, event.FlagChanges)

	// an old version is ignored
	repository.ProcessFeature(&models.FeatureState{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: true, Version: 1})
	assertNoEvent(t, config)

	// a changed key changes both keys
	repository.ProcessFeature(&models.FeatureState{ID: "id-orm", Key: "ormkorn", Type: models.TypeBoolean, Value: true, Version: 2})
	assert.ElementsMatch(t, []string{"ormkorn", "orm"}, nextEvent(t, config).FlagChanges)

	// a deleted feature
	repository.ProcessDeleteFeature(&models.FeatureState{ID: "id-keep", Key: "keep-silent"})
	assert.Equal(t, []string{"keep-silent"}, nextEvent(t, config).FlagChanges)
	repository.ProcessDeleteFeature(&models.FeatureState{ID: "id-unknown", Key: "unknown"})
	assertNoEvent(t, config)

	// a whole new set: new, newer and removed features change
	repository.ProcessFeatures([]*models.FeatureState{
		{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: false, Version: 2},
		{ID: "id-omu", Key: "omu-co", Type: models.TypeBoolean, Value: true, Version: 1},
	})
	assert.ElementsMatch(t, []string{"omu-co", "ormkorn"}, nextEvent(t, config).FlagChanges)

	// the same set again changes nothing
	repository.ProcessFeatures([]*models.FeatureState{
		{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: false, Version: 2},
		{ID: "id-omu", Key: "omu-co", Type: models.TypeBoolean, Value: true, Version: 1},
	})
	assertNoEvent(t, config)
}

func TestNoEventsAfterShutdown(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key*", nil)
	repository := config.repo()
	repository.ProcessFeatures(readyFeatures)
	config.Shutdown()

	repository.ProcessFeature(&models.FeatureState{ID: "id-ling", Key: "ling", Type: models.TypeBoolean, Value: false, Version: 2})

	assertNoEvent(t, config)
}

func TestEventsAreDroppedRatherThanBlocking(t *testing.T) {
	config := NewConfig("http://localhost", "default/env/key*", nil)
	config.Logger.SetOutput(new(bytes.Buffer))

	done := make(chan struct{})
	go func() {
		for i := 0; i < eventBufferSize+10; i++ {
			config.featuresChanged([]string{"ling"})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("emitting blocked with nobody reading events")
	}
	assert.Len(t, config.events, eventBufferSize)
}

// staleEdgeProvider makes a client that, like FeatureHub answering with a 236 or sending edge.stale, delivers the
// features and then stops for good at the server's request:
func staleEdgeProvider(client *stoppingClient) EdgeProviderFunc {
	return func(config *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		client.onConnect = func() {
			repository.ProcessFeatures(readyFeatures)
			client.stop.Store(true)
			client.reason = errors.NewStopReason(errors.ErrServerRequestedStop, "edge.stale")
			config.ReportStopped(client.reason, "The FeatureHub server has requested that we close our connection (edge.stale)", nil)
			// Connect carries on a little (as the polling client's does, waiting for data), so OpenFeature reads the
			// event before Init returns
			time.Sleep(100 * time.Millisecond)
		}
		return client, nil
	}
}

func TestServerStopWithTheFeaturesDuringInitIsStale(t *testing.T) {
	provider := NewConfig("http://localhost", "default/env/key*", staleEdgeProvider(&stoppingClient{}))
	provider.Logger.SetOutput(new(bytes.Buffer))

	api := isolated.NewAPI()
	require.NoError(t, api.SetProviderAndWait(context.Background(), provider), "a stop after the features is not a failure")
	t.Cleanup(func() { api.Shutdown(context.Background()) }) //nolint:errcheck

	client := api.NewClient()
	assert.Eventually(t, func() bool { return client.State() == openfeature.StaleState }, 2*time.Second, 10*time.Millisecond,
		"the provider ends up stale, not ready")
	value, err := client.BooleanValue(context.Background(), "ling", false, openfeature.EvaluationContext{})
	require.NoError(t, err)
	assert.True(t, value, "a stale provider still serves its features")
}

func TestServerStopAfterInitIsStaleStraightAway(t *testing.T) {
	provider := NewConfig("http://localhost", "default/env/key*", newReadyMockEdgeProvider(&mockEdgeClient{}))
	provider.Logger.SetOutput(new(bytes.Buffer))
	require.NoError(t, provider.Init(openfeature.EvaluationContext{}))
	time.Sleep(2 * afterInitDelay) // for Init's own result to have been recorded

	provider.ReportStopped(errors.NewStopReason(errors.ErrServerRequestedStop, "status 236"), "stop", nil)

	select {
	case event := <-provider.EventChannel():
		assert.Equal(t, openfeature.ProviderStale, event.EventType)
	default:
		t.Fatal("no stale event")
	}
}
