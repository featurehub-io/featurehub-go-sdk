package core

import (
	"slices"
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
				var told atomic.Int64
				config.AddConnectionEventListener(func(models.ConnectionEvent) { told.Add(1) })
				_ = config.Init(openfeature.EvaluationContext{})
				config.ActiveRest(2 * time.Hour)
				_ = config.Init(openfeature.EvaluationContext{})
				require.Len(t, sources, 2)

				config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(reason, "status"), "late", nil)
				time.Sleep(2 * afterInitDelay)
				assert.Empty(t, drainEvents(config))
				assert.Zero(t, told.Load())
				assert.False(t, config.ConnectionFailed())
				assert.False(t, config.EnvironmentStale())
				sources[1].repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new")})
				assert.Equal(t, "new", config.StringEvaluation(t.Context(), "pastry", "none", nil).Value)

				config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(reason, "status"), "its own", nil)
				assert.Eventually(t, func() bool { return told.Load() == 1 }, time.Second, time.Millisecond, "the new one's own end counts")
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
			var mu sync.Mutex
			var told []string
			names := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(told) }
			replaced := make(chan struct{})
			listen := func(name string, then func()) {
				config.AddConnectionEventListener(func(models.ConnectionEvent) {
					mu.Lock()
					told = append(told, name)
					mu.Unlock()
					then()
				})
			}
			listen("first", func() {
				if len(sources) == 1 {
					config.ActiveRest(2 * time.Hour)
					assert.NoError(t, config.Init(openfeature.EvaluationContext{}))
					close(replaced)
				}
			})
			listen("second", func() {})
			config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(reason, "status"), "the old one", nil)
			<-replaced
			require.Len(t, sources, 2)
			time.Sleep(20 * time.Millisecond)
			assert.Equal(t, []string{"first"}, names())

			config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(reason, "status"), "its own", nil)
			require.Eventually(t, func() bool { return len(names()) == 3 }, time.Second, time.Millisecond)
			assert.Equal(t, []string{"first", "first", "second"}, names(), "the new one's own end is told to both")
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
			var second atomic.Int64
			var once atomic.Bool
			config.AddConnectionEventListener(func(models.ConnectionEvent) {
				if !once.CompareAndSwap(false, true) {
					return
				}
				config.ActiveRest(2 * time.Hour)
				if replace {
					assert.NoError(t, config.Init(openfeature.EvaluationContext{}))
					config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "its own", nil)
				}
			})
			config.AddConnectionEventListener(func(models.ConnectionEvent) { second.Add(1) })
			config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "the old one", nil)
			require.Eventually(t, func() bool { return second.Load() > 0 }, time.Second, time.Millisecond)
			time.Sleep(20 * time.Millisecond)
			assert.EqualValues(t, 1, second.Load())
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
			var told atomic.Int64
			config.AddConnectionEventListener(func(models.ConnectionEvent) { told.Add(1) })
			refused := errors.NewStopReason(errors.ErrKeyRejected, "status 403")
			config.ReportStoppedFrom(sources[0].repository, refused, "refused", nil)
			require.Eventually(t, func() bool { return told.Load() == 1 }, time.Second, time.Millisecond)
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
			assert.Eventually(t, func() bool { return told.Load() == 2 }, time.Second, time.Millisecond)
			assert.True(t, config.ConnectionFailed())
		})
	}
}

// A provider that was fatal reports an ordinary error as its connection is replaced, at once, though an Init is running (the
// protocol's transport.replaced_connection.starts_afresh), then READY with the features, or FATAL if the new one is refused too.
// If the new one can't be made, or has ended or has its features already, it doesn't.
func TestAFatalProviderIsAnOrdinaryErrorOnceReplaced(t *testing.T) {
	refuse := func(config *Config, repository interfaces.InternalRepository) {
		config.ReportStoppedFrom(repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
	}
	type news struct {
		event openfeature.EventType
		code  openfeature.ErrorCode
	}
	general, fatal := news{openfeature.ProviderError, openfeature.GeneralCode}, news{openfeature.ProviderError, openfeature.ProviderFatalCode}
	ready := news{event: openfeature.ProviderReady}
	features := []*models.FeatureState{pastry(1, "value")}
	for name, test := range map[string]struct {
		making func(*Config, interfaces.InternalRepository) error
		after  func(*Config, interfaces.InternalRepository)
		want   []news
	}{
		"features arrive": {after: func(_ *Config, repository interfaces.InternalRepository) { repository.ProcessFeatures(features) }, want: []news{general, ready}},
		"refused too":     {after: refuse, want: []news{general, fatal}},
		"no features yet": {want: []news{general}},
		"features as it is made": {making: func(_ *Config, repository interfaces.InternalRepository) error {
			repository.ProcessFeatures(features)
			return nil
		}, want: []news{ready}},
		"refused as it is made": {making: func(config *Config, repository interfaces.InternalRepository) error {
			refuse(config, repository)
			return nil
		}, want: []news{fatal}},
		"it can't be made": {making: func(*Config, interfaces.InternalRepository) error {
			return errors.NewErrBadConfig("an invalid timeout")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			config := NewConfig("http://isaan.example", clientEvaluatedKey, func(config *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				if len(sources) > 0 && test.making != nil {
					if err := test.making(config, repository); err != nil {
						return nil, err
					}
				}
				sources = append(sources, &planSource{repository: repository})
				return sources[len(sources)-1], nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(50 * time.Millisecond)
			require.Error(t, config.Init(openfeature.EvaluationContext{}))
			time.Sleep(2 * afterInitDelay)
			refuse(config, sources[0].repository)
			require.Len(t, drainEvents(config), 1)

			config.ActiveRest(2 * time.Hour)
			started := make(chan struct{})
			go func() { defer close(started); _ = config.Init(openfeature.EvaluationContext{}) }()
			if test.after != nil {
				select {
				case event := <-config.EventChannel(): // Init is still waiting
					assert.Equal(t, general, news{event.EventType, event.ErrorCode})
				case <-time.After(time.Second):
					assert.Fail(t, "nothing was reported at once")
				}
				test.want = test.want[1:]
				test.after(config, sources[1].repository)
			}
			<-started
			time.Sleep(2 * afterInitDelay)
			var got []news
			for _, event := range drainEvents(config) {
				got = append(got, news{event.EventType, event.ErrorCode})
			}
			assert.Equal(t, test.want, got)
			assert.Equal(t, name == "it can't be made" || name == "refused too" || name == "refused as it is made", config.failed.Load())
		})
	}
}

// A READY held until after Init for a connection that has stopped by then isn't reported, only that it has stopped:
func TestAHeldReadyIsNotReportedOnceItsConnectionHasStopped(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	time.Sleep(2 * afterInitDelay)
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
	require.Len(t, drainEvents(config), 1)
	config.ActiveRest(2 * time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	config.ReportStoppedFrom(sources[1].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused too", nil)
	time.Sleep(2 * afterInitDelay)
	events := drainEvents(config)
	require.Len(t, events, 1)
	assert.Equal(t, openfeature.ProviderStale, events[0].EventType)
	assert.Equal(t, "refused too", events[0].Message)
}

// Listeners passed over because the connection was being replaced are told of its end after all, once, if the new one can't be
// made. One that has been removed meanwhile isn't:
func TestAListenerPassedOverForAConnectionThatCannotBeMadeIsTold(t *testing.T) {
	var sources []*planSource
	config := newReplaceableProvider(t, &sources)
	making, fail := make(chan struct{}), make(chan struct{})
	config.EdgeProvider = func(*Config, interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		close(making)
		<-fail
		return nil, errors.NewErrBadConfig("it can't be made")
	}
	var first, second, removed atomic.Int64
	initialised := make(chan error, 1)
	config.AddConnectionEventListener(func(models.ConnectionEvent) {
		first.Add(1)
		config.ActiveRest(2 * time.Hour)
		go func() { initialised <- config.Init(openfeature.EvaluationContext{}) }()
		<-making
	})
	config.AddConnectionEventListener(func(models.ConnectionEvent) { second.Add(1) })
	remove := config.AddConnectionEventListener(func(models.ConnectionEvent) { removed.Add(1) })
	config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
	assert.Zero(t, second.Load(), "the connection is being replaced")
	remove()

	close(fail)
	require.Error(t, <-initialised)
	require.True(t, config.ConnectionFailed())
	assert.Eventually(t, func() bool { return second.Load() == 1 }, time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, []int64{1, 1, 0}, []int64{first.Load(), second.Load(), removed.Load()})
}

// Late news of the features an Init gave up waiting for (the first ones, or its context's) isn't READY either, if their
// connection has stopped and been replaced by then:
func TestLateNewsAfterInitGaveUpIsNotReady(t *testing.T) {
	for name, key := range map[string]string{"the first features": clientEvaluatedKey, "the context's features": serverEvaluatedKey} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			sendsContext := key == serverEvaluatedKey
			config := NewConfig("http://isaan.example", key, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				if sendsContext && len(sources) == 0 {
					interfaces.ProcessFeaturesFor(repository, paidHeader, []*models.FeatureState{pastry(1, "paid value")})
				}
				sources = append(sources, &planSource{repository: repository})
				return sources[len(sources)-1], nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(30 * time.Millisecond)
			free := openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})
			if sendsContext { // it has features already, for the paid plan
				require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "paid"})))
				config.ActiveRest(3 * time.Hour)
			}
			require.Error(t, config.Init(free))
			time.Sleep(2 * afterInitDelay)
			drainEvents(config)
			old := sources[len(sources)-1]
			require.Equal(t, sendsContext, config.announceContext)

			repository := config.repo()
			original := *repository.listener.Load()
			replace := func() {
				repository.setListener(&original)
				config.ReportStoppedFrom(old.repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
				config.ActiveRest(2 * time.Hour)
				_ = config.Init(free)
			}
			late := original
			if sendsContext {
				late.contextFeatures = func(connection int) { replace(); original.contextFeatures(connection) }
			} else {
				late.ready = func() { replace(); original.ready() }
			}
			repository.setListener(&late)
			interfaces.ProcessFeaturesFor(old.repository, freeHeader, []*models.FeatureState{pastry(1, "value")})
			replacement := sources[len(sources)-1]
			require.NotSame(t, old, replacement)
			time.Sleep(2 * afterInitDelay)
			for _, event := range drainEvents(config) {
				assert.NotEqual(t, openfeature.ProviderReady, event.EventType, "the new connection has no features yet")
			}

			interfaces.ProcessFeaturesFor(replacement.repository, freeHeader, []*models.FeatureState{pastry(2, "new value")})
			ready := 0
			for _, event := range drainEvents(config) {
				if event.EventType == openfeature.ProviderReady {
					ready++
				}
			}
			assert.Equal(t, 1, ready)
		})
	}
}

// A connection can fail while it is being made, or told the context (an application's own that reports a 403 at once, say).
// That is kept, and a listener told of it may replace the connection again: the newest one is then used, for a read and for a
// change of plan.
func TestAListenerReplacesAConnectionThatFailsAsItIsMade(t *testing.T) {
	for _, when := range []string{"made", "told the context"} {
		t.Run(when, func(t *testing.T) {
			var sources []*planSource
			var config *Config
			fail := func(source *planSource) {
				source.stop(errors.ErrKeyRejected)
				config.ReportStoppedFrom(source.repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
			}
			config = NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				source := &planSource{repository: repository}
				sources = append(sources, source)
				if len(sources) > 1 {
					return source, nil
				}
				if when == "made" {
					fail(source)
					return source, nil
				}
				return &failingContextSource{planSource: source, fail: func() { fail(source) }}, nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(2 * time.Second)
			free := openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})
			replaced := make(chan error, 1)
			config.AddConnectionEventListener(func(models.ConnectionEvent) {
				assert.True(t, config.ConnectionFailed())
				config.ActiveRest(2 * time.Hour)
				replaced <- config.Init(free)
			})
			started := make(chan error, 1)
			go func() { started <- config.Init(free) }()
			client := func() *planSource { source, _ := config.currentEdgeClient().(*planSource); return source }
			done := make(chan struct{})
			go func() {
				defer close(done)
				for source := client(); source == nil || source.Stopped() || source.requests() == 0; source = client() {
					time.Sleep(time.Millisecond)
				}
			}()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("the listener could not replace the connection")
			}
			newest := client()
			interfaces.ProcessFeaturesFor(newest.repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
			require.NoError(t, <-replaced)
			<-started
			assert.Equal(t, "free value", readPastry(config, "free").Value)
			assert.False(t, config.ConnectionFailed())
			assert.ErrorIs(t, sources[0].StopReason(), errors.ErrClientClosed, "the older one is closed")
			require.Len(t, sources, 2)
			go func() {
				for newest.requests() < 2 {
					time.Sleep(time.Millisecond)
				}
				interfaces.ProcessFeaturesFor(newest.repository, paidHeader, []*models.FeatureState{pastry(1, "paid value")})
			}()
			assert.Equal(t, "paid value", readPastry(config, "paid").Value)
		})
	}
}

type failingContextSource struct {
	*planSource
	fail func()
}

func (s *failingContextSource) ContextChange(string) { s.fail() }

// An application's own replacement connection that couldn't be made at first is told the user's context when it is, and of a
// change of plan after that:
func TestAReplacementMadeAtTheSecondAttemptIsToldTheContext(t *testing.T) {
	var sources []*planSource
	attempts := 0
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		if attempts++; attempts == 2 {
			return nil, errors.NewErrBadConfig("it can't be made")
		}
		sources = append(sources, &planSource{repository: repository})
		interfaces.ProcessFeaturesFor(repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
		return sources[len(sources)-1], nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(50 * time.Millisecond)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
	config.ActiveRest(2 * time.Hour)
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	require.Len(t, sources, 2)
	assert.Equal(t, []string{freeHeader}, sources[1].asked)
	require.Error(t, readPastry(config, "paid").Error())
	assert.Equal(t, []string{freeHeader, paidHeader}, sources[1].asked)
}

// An edge provider that returns no edge client is an error, and is asked once for each Init:
func TestAnEdgeProviderThatReturnsNothing(t *testing.T) {
	asked := 0
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(*Config, interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		asked++
		return nil, nil
	}).ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	config.WithWaitForData(100 * time.Millisecond)
	var badConfig *errors.ErrBadConfig
	assert.ErrorAs(t, config.Init(openfeature.EvaluationContext{}), &badConfig)
	assert.Equal(t, 1, asked)
}

// A new connection that brings features and then can't be made leaves how the old one ended as it was, and the provider STALE:
// nothing will bring those features up to date.
func TestAConnectionThatBringsFeaturesAndThenCannotBeMade(t *testing.T) {
	for name, hadFeatures := range map[string]bool{"refused at first": false, "refused later": true} {
		t.Run(name, func(t *testing.T) {
			var sources []*planSource
			config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				sources = append(sources, &planSource{repository: repository})
				if len(sources) == 2 {
					repository.ProcessFeatures([]*models.FeatureState{pastry(2, "new value")})
					return nil, errors.NewErrBadConfig("it can't be made")
				}
				return sources[len(sources)-1], nil
			}).ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(30 * time.Millisecond)
			require.Error(t, config.Init(openfeature.EvaluationContext{}))
			if hadFeatures {
				sources[0].repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
			}
			time.Sleep(2 * afterInitDelay)
			config.ReportStoppedFrom(sources[0].repository, errors.NewStopReason(errors.ErrKeyRejected, "status 403"), "refused", nil)
			drainEvents(config)

			config.ActiveRest(2 * time.Hour)
			require.Error(t, config.Init(openfeature.EvaluationContext{}))
			time.Sleep(2 * afterInitDelay)
			assert.True(t, config.ConnectionFailed())
			assert.Equal(t, "new value", config.StringEvaluation(t.Context(), "pastry", "none", nil).Value)
			var last openfeature.EventType
			for _, event := range drainEvents(config) {
				assert.NotEqual(t, openfeature.ProviderReady, event.EventType)
				last = event.EventType
			}
			assert.Equal(t, openfeature.ProviderStale, last)

			config.ActiveRest(time.Hour)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			sources[2].repository.ProcessFeatures([]*models.FeatureState{pastry(3, "newest value")})
			time.Sleep(2 * afterInitDelay)
			events := drainEvents(config)
			require.NotEmpty(t, events)
			assert.Equal(t, openfeature.ProviderReady, events[len(events)-1].EventType)
		})
	}
}
