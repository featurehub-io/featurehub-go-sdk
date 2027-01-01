package core

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a connection reports once it has been replaced, while it is still connecting, is ignored: features, a rejection and a
// stale environment (the protocol's connection_events.superseded).
func TestWhatAReplacedConnectionReportsWhileItConnectsIsIgnored(t *testing.T) {
	var older, newer *slowSource
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		if older == nil {
			older = newSlowSource(repository, false)
			return older, nil
		}
		newer = newSlowSource(repository, true)
		close(newer.finish)
		return newer, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(time.Second)
	first := make(chan error, 1)
	go func() { first <- config.Init(freeContext()) }()
	require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
	<-older.connecting
	config.ActiveRest(2 * time.Hour)
	require.NoError(t, config.Init(freeContext()))

	interfaces.ProcessFeaturesFor(older.repository, freeHeader, []*models.FeatureState{pastry(9, "older value")})
	older.repository.ProcessFeature(pastry(10, "older value"))
	config.ReportStoppedFrom(older.repository, errors.ErrKeyRejected, "rejected", nil)
	config.ReportStoppedFrom(older.repository, errors.ErrServerRequestedStop, "stale", nil)
	close(older.finish)
	require.NoError(t, <-first)

	assert.False(t, config.ConnectionFailed())
	assert.False(t, config.EnvironmentStale())
	assert.Equal(t, "value", readPastry(config, "free").Value)
	time.Sleep(2 * afterInitDelay)
	assert.Empty(t, drainEvents(config))
}

// The older connection's features may be told of late, after the newer one's. Those held are still the newer one's: if it can't be made
// after all, nothing will update them, so the provider is STALE.
func TestFeaturesBelongToTheConnectionThatBroughtThem(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	drainEvents(config)
	config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		repository.ProcessFeatures([]*models.FeatureState{pastry(2, "newer value")})
		config.contextFeatures(config.replacedBy - 1)
		return nil, errors.NewErrBadConfig("it can't be made")
	}
	config.ActiveRest(2 * time.Hour)
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	time.Sleep(2 * afterInitDelay)
	stale := 0
	for _, event := range drainEvents(config) {
		if event.EventType == openfeature.ProviderStale {
			stale++
		}
	}
	assert.Equal(t, 1, stale)
}

// If a replacement can't be made, the listeners are still told of the old connection's events in the order they happened, while an
// earlier listener is still being told:
func TestEventsKeepTheirOrderWhenAReplacementCannotBeMade(t *testing.T) {
	repository := NewClientFeatureHubRepository(logrus.New())
	started, release := make(chan struct{}), make(chan struct{})
	repository.AddConnectionEventListener(func(event models.ConnectionEvent) {
		if event == models.EnvironmentStale {
			close(started)
			<-release
		}
	})
	told := make(chan models.ConnectionEvent, 5)
	repository.AddConnectionEventListener(func(event models.ConnectionEvent) { told <- event })

	repository.markConnectionEvent(models.EnvironmentStale)()
	<-started
	tell, restored := repository.resetConnectionEvents()()
	require.True(t, restored)
	repository.markConnectionEvent(models.ConnectionFailed)()
	time.Sleep(20 * time.Millisecond)
	go tell()
	time.Sleep(20 * time.Millisecond)
	close(release)
	assert.Equal(t, models.EnvironmentStale, <-told)
	assert.Equal(t, models.ConnectionFailed, <-told)
	time.Sleep(20 * time.Millisecond)
	assert.Empty(t, told)
}

// A connection that is closed as Init connects it leaves the provider with none, though it had brought its features: Init says so. The
// next one makes a connection, and its features make the provider READY.
func TestAnInitLeftWithNoConnectionFails(t *testing.T) {
	for name, key := range map[string]string{"server": serverEvaluatedKey, "client": clientEvaluatedKey} {
		t.Run(name, func(t *testing.T) {
			var sources []*slowSource
			config := NewConfig("http://isaan.example", key, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				source := newSlowSource(repository, true)
				if key == clientEvaluatedKey {
					repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
				}
				if len(sources) > 0 {
					close(source.finish)
				}
				sources = append(sources, source)
				return source, nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(time.Second)
			first := make(chan error, 1)
			go func() { first <- config.Init(freeContext()) }()
			require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
			<-sources[0].connecting
			config.ActiveRest(2 * time.Hour)
			close(sources[0].finish)
			var initError *openfeature.ProviderInitError
			require.ErrorAs(t, <-first, &initError)
			assert.Equal(t, openfeature.GeneralCode, initError.ErrorCode)
			assert.Equal(t, "value", readPastry(config, "free").Value, "it serves the features it has")
			time.Sleep(2 * afterInitDelay)
			drainEvents(config)

			require.NoError(t, config.Init(freeContext()))
			require.Len(t, sources, 2)
			time.Sleep(2 * afterInitDelay)
			ready := false
			for _, event := range drainEvents(config) {
				ready = ready || event.EventType == openfeature.ProviderReady
			}
			assert.True(t, ready)
		})
	}
}

// ... and so it is if another Init is still making the next connection when this one's time runs out, as that may fail. If it is made,
// its features make the provider READY; if it had already brought them, this Init has what it waited for.
func TestAnInitWhoseReplacementIsStillBeingMadeFails(t *testing.T) {
	for _, next := range []string{"fails", "is made", "has brought its features"} {
		t.Run(next, func(t *testing.T) {
			var older *slowSource
			var once sync.Once
			making, finish := make(chan struct{}), make(chan struct{})
			config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				if older == nil {
					older = newSlowSource(repository, false)
					repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
					return older, nil
				}
				if next == "has brought its features" {
					repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new value")})
				}
				once.Do(func() { close(making) }) // (an Init that gave up tries again once this has failed)
				<-finish
				if next == "fails" {
					return nil, errors.NewErrBadConfig("it can't be made")
				}
				repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new value")})
				return &planSource{repository: repository}, nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(300 * time.Millisecond)
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- config.Init(openfeature.EvaluationContext{}) }()
			require.Eventually(t, func() bool { return config.currentEdgeClient() != nil }, time.Second, time.Millisecond)
			<-older.connecting
			config.ActiveRest(2 * time.Hour)
			go func() { second <- config.Init(openfeature.EvaluationContext{}) }()
			<-making
			close(older.finish)

			err := <-first
			if next == "has brought its features" {
				assert.NoError(t, err)
			} else {
				var initError *openfeature.ProviderInitError
				if assert.ErrorAs(t, err, &initError) {
					assert.Equal(t, openfeature.GeneralCode, initError.ErrorCode)
				}
			}
			// the one making the connection gave up waiting for it too, and no Init has succeeded yet:
			if err := <-second; next == "has brought its features" {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
				assert.Error(t, config.Init(openfeature.EvaluationContext{}), "nor does one that starts now")
			}
			time.Sleep(2 * afterInitDelay)
			drainEvents(config)
			close(finish)
			if next == "is made" {
				require.Eventually(t, func() bool {
					for _, event := range drainEvents(config) {
						if event.EventType == openfeature.ProviderReady {
							return true
						}
					}
					return false
				}, time.Second, 5*time.Millisecond)
			}
		})
	}
}

// Shutdown waits no longer than its limit for an application's edge provider that is still making a connection. That connection is
// closed once it has been made.
func TestShutdownWhileAConnectionIsStillBeingMade(t *testing.T) {
	making, finish := make(chan struct{}), make(chan struct{})
	source := &planSource{}
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		close(making)
		<-finish
		source.repository = repository
		return source, nil
	}).ActiveRest(time.Hour)
	config.WithCloseTimeout(50 * time.Millisecond)
	result := make(chan error, 1)
	go func() { result <- config.Init(openfeature.EvaluationContext{}) }()
	<-making
	done := make(chan struct{})
	go func() { config.Shutdown(); config.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("Shutdown is still waiting")
	}
	close(finish)
	require.Error(t, <-result)
	require.Eventually(t, source.Stopped, time.Second, time.Millisecond)
	require.Eventually(t, func() bool { return config.repo() == nil }, time.Second, time.Millisecond)
	assert.Error(t, config.Init(openfeature.EvaluationContext{}))
}

// While a listener of the application's is blocked, the provider still reports that a connection has failed, and what the next
// one changes (the protocol's connection_events.no_locks):
func TestAProviderReportsWhileAListenerIsBlocked(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	blocked, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	var once sync.Once
	config.AddConnectionEventListener(func(models.ConnectionEvent) {
		once.Do(func() { close(blocked) })
		<-release
	})
	time.Sleep(2 * afterInitDelay)
	drainEvents(config)

	last := func() *planSource { return sources[len(sources)-1] }
	seen := func(wanted openfeature.EventType) {
		t.Helper()
		require.Eventually(t, func() bool {
			for _, event := range drainEvents(config) {
				if event.EventType == wanted {
					return true
				}
			}
			return false
		}, time.Second, 5*time.Millisecond, "%s", wanted)
	}
	config.ReportStoppedFrom(last().repository, errors.ErrKeyRejected, "rejected", nil)
	<-blocked
	seen(openfeature.ProviderStale)
	config.ActiveRest(2 * time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	last().repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new value")})
	seen(openfeature.ProviderReady)
	last().repository.ProcessFeatures([]*models.FeatureState{pastry(3, "newest value")})
	seen(openfeature.ProviderConfigChange)
	config.ReportStoppedFrom(last().repository, errors.ErrKeyRejected, "rejected", nil)
	seen(openfeature.ProviderStale)
}

// A listener that replaces the connection several times leaves only the newest open:
func TestAListenerThatReplacesTheConnectionSeveralTimes(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	done := make(chan struct{})
	var once atomic.Bool
	config.AddConnectionEventListener(func(models.ConnectionEvent) {
		if once.CompareAndSwap(false, true) {
			for i := range 4 {
				config.ActiveRest(time.Duration(i+2) * time.Hour)
				assert.NoError(t, config.Init(openfeature.EvaluationContext{}))
			}
			close(done)
		}
	})
	made := len(sources)
	config.ReportStoppedFrom(sources[made-1].repository, errors.ErrKeyRejected, "rejected", nil)
	<-done
	require.Len(t, sources, made+4)
	for i, source := range sources {
		assert.Equal(t, i != len(sources)-1, source.Stopped(), "source %d", i)
	}
	assert.Same(t, sources[len(sources)-1], config.currentEdgeClient())
}
