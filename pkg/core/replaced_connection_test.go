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
	for _, event := range drainEvents(config) {
		assert.Equal(t, openfeature.ProviderReady, event.EventType, "the new connection's features have arrived")
	}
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

// A connection that is stopped, closed, and can't be replaced (or whose replacement can't be made) stays as it was: only one that is
// made starts afresh.
func TestAConnectionThatCannotBeMadeClearsNothing(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
	require.True(t, config.ConnectionFailed())
	provide := config.EdgeProvider
	config.EdgeProvider = func(*Config, interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return nil, errors.NewErrBadConfig("it can't be made")
	}
	config.ActiveRest(2 * time.Hour)
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	assert.True(t, config.ConnectionFailed())
	config.ActiveRest(-time.Hour)
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	assert.True(t, config.ConnectionFailed())
	time.Sleep(2 * afterInitDelay)
	events := drainEvents(config)
	require.NotEmpty(t, events)
	for _, event := range events {
		assert.Equal(t, openfeature.ProviderStale, event.EventType)
	}

	config.EdgeProvider = provide
	config.ActiveRest(time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	assert.False(t, config.ConnectionFailed())
	time.Sleep(2 * afterInitDelay)
	events = drainEvents(config)
	require.Len(t, events, 1)
	assert.Equal(t, openfeature.ProviderReady, events[0].EventType)
}

// A new connection that stops as it is made is reported once, and leaves the provider stale:
func TestANewConnectionThatStopsTooIsReportedOnce(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
	require.Len(t, drainEvents(config), 1)
	config.EdgeProvider = func(config *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		source := &planSource{repository: repository}
		source.stop(errors.ErrKeyRejected)
		config.ReportStoppedFrom(repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
		return source, nil
	}
	config.ActiveRest(2 * time.Hour)
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	time.Sleep(2 * afterInitDelay)
	events := drainEvents(config)
	require.Len(t, events, 1)
	assert.Equal(t, openfeature.ProviderStale, events[0].EventType)
}

// The protocol's listeners-still-true: a listener that only closes the connection doesn't keep the next from being told, and if
// the first replaces it with one that stops too, the second is told of that once.
func TestListenersAreToldWhatIsStillTrue(t *testing.T) {
	for name, replace := range map[string]bool{"closed": false, "replaced by one that stops too": true} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			config := newReplaceableProvider(t, &sources)
			second, once := 0, false
			config.AddConnectionEventListener(func(models.ConnectionEvent) {
				if once {
					return
				}
				once = true
				config.ActiveRest(2 * time.Hour)
				if replace {
					assert.NoError(t, config.Init(openfeature.EvaluationContext{}))
					config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "its own", nil)
				}
			})
			config.AddConnectionEventListener(func(models.ConnectionEvent) { second++ })
			config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "the old one", nil)
			assert.Equal(t, 1, second)
		})
	}
}

// refusedAndUnreplaceable is a provider that was refused, and whose next connection can't be made: whileMaking runs, and fails.
func refusedAndUnreplaceable(t *testing.T, whileMaking func(config *Config)) *Config {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
	config.EdgeProvider = func(config *Config, _ interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		whileMaking(config)
		return nil, errors.NewErrBadConfig("it can't be made")
	}
	config.ActiveRest(2 * time.Hour)
	return config
}

// If making the new connection fails after Init has given up waiting, and its result has been recorded, nothing is left held:
func TestEventsPutBackAfterInitAreEmitted(t *testing.T) {
	config := refusedAndUnreplaceable(t, func(*Config) { time.Sleep(4 * afterInitDelay) })
	config.WithWaitForData(10 * time.Millisecond)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}), "it has features")
	require.Eventually(t, config.ConnectionFailed, 2*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	config.eventsMu.Lock()
	assert.Empty(t, config.heldEvents)
	config.eventsMu.Unlock()
	events := drainEvents(config)
	require.NotEmpty(t, events)
	assert.Equal(t, openfeature.ProviderStale, events[len(events)-1].EventType)
}

// A listener added while the new connection was being made is told, once it can't be, that the old one had failed. The others know:
func TestAListenerAddedWhileAConnectionCannotBeMadeIsTold(t *testing.T) {
	var before, during atomic.Int64
	config := refusedAndUnreplaceable(t, func(config *Config) {
		config.AddConnectionEventListener(func(models.ConnectionEvent) { during.Add(1) })
	})
	config.AddConnectionEventListener(func(models.ConnectionEvent) { before.Add(1) })
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	assert.Eventually(t, func() bool { return during.Load() == 1 }, time.Second, time.Millisecond)
	assert.EqualValues(t, 1, before.Load())
}

// The old connection's features arrive, but the provider hears of them only once that connection has been refused and replaced: they
// are not the new one's, so the provider isn't READY.
func TestLateNewsOfTheOldConnectionsFeaturesIsNotReady(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	repository := config.repo()
	original := *repository.listener.Load()
	late := original
	late.contextFeatures = func(connection int) {
		repository.setListener(&original)
		config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
		config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
			sources = append(sources, &planSource{repository: repository})
			return sources[1], nil
		}
		config.ActiveRest(2 * time.Hour)
		assert.NoError(t, config.Init(openfeature.EvaluationContext{}))
		original.contextFeatures(connection)
	}
	repository.setListener(&late)
	sources[0].repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
	time.Sleep(2 * afterInitDelay)
	last := func() openfeature.EventType {
		events := drainEvents(config)
		require.NotEmpty(t, events)
		return events[len(events)-1].EventType
	}
	assert.Equal(t, openfeature.ProviderStale, last())
	sources[1].repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
	assert.Equal(t, openfeature.ProviderReady, last())
}

// A provider that is still STALE when the new connection stops too, long after Init, doesn't say so again. (Its connection's
// listeners are told.) Once READY has been reported in between, it does:
func TestAProviderStillStaleIsNotReportedStaleAgain(t *testing.T) {
	for name, arrive := range map[string]bool{"no features in between": false, "features in between": true} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			config := newReplaceableProvider(t, &sources)
			time.Sleep(2 * afterInitDelay)
			told := 0
			config.AddConnectionEventListener(func(models.ConnectionEvent) { told++ })
			refused := errors.NewStopReason(errors.ErrKeyRejected, "status 403")
			config.ReportStoppedFrom(sources[0].repository, refused, "refused", nil)
			config.EdgeProvider = func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				sources = append(sources, &planSource{repository: repository})
				return sources[1], nil
			}
			config.ActiveRest(2 * time.Hour)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			time.Sleep(2 * afterInitDelay)
			var reported []openfeature.EventType
			read := func() {
				for _, event := range drainEvents(config) {
					reported = append(reported, event.EventType)
				}
			}
			read()
			require.Equal(t, []openfeature.EventType{openfeature.ProviderStale}, reported)
			want := reported
			if arrive {
				sources[1].repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
				want = []openfeature.EventType{openfeature.ProviderStale, openfeature.ProviderReady, openfeature.ProviderStale}
			}
			config.ReportStoppedFrom(sources[1].repository, refused, "refused again", nil)
			read()
			assert.Equal(t, want, reported)
			assert.Equal(t, 2, told)
			assert.True(t, config.ConnectionFailed())
		})
	}
}
