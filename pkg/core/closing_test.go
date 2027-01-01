package core

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closingSource is a connection of the application's own that runs something as it is closed:
type closingSource struct {
	planSource
	closing func()
}

func (s *closingSource) Close() {
	s.planSource.Close()
	s.closing()
}

// closingProvider is a provider for Ling, on the free plan, whose connection runs closing as it is closed:
func closingProvider(t *testing.T, closing func(config *Config)) *Config {
	config := NewConfig("http://isaan.example", serverEvaluatedKey, func(c *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		interfaces.ProcessFeaturesFor(repository, freeHeader, []*models.FeatureState{pastry(1, "free value")})
		return &closingSource{planSource{repository: repository}, func() { closing(c) }}, nil
	}).ActiveRest(time.Hour)
	require.NoError(t, config.Init(freeContext()))
	return config
}

// Closing a connection of the application's own has another goroutine use the provider, and waits for it: no lock is held, so nothing
// hangs (the protocol's connection_events.no_locks).
func TestClosingAConnectionMayWaitForAnotherGoroutine(t *testing.T) {
	for name, closes := range map[string]func(config *Config){
		"ActiveRest":  func(config *Config) { config.ActiveRest(2 * time.Hour) },
		"PassiveRest": func(config *Config) { config.PassiveRest(time.Hour) },
		"Streaming":   func(config *Config) { config.Streaming() },
		"Shutdown":    func(config *Config) { config.Shutdown() },
	} {
		t.Run(name, func(t *testing.T) {
			var closed atomic.Int64
			config := closingProvider(t, func(config *Config) {
				done := make(chan struct{})
				go func() {
					defer close(done)
					readPastry(config, "paid")
					config.AwaitContextChange()
				}()
				<-done
				closed.Add(1)
			})
			start := time.Now()
			closes(config)
			assert.Less(t, time.Since(start), time.Second)
			assert.EqualValues(t, 1, closed.Load())
			config.Shutdown()
			assert.EqualValues(t, 1, closed.Load())
		})
	}
}

// A connection that never finishes closing holds up neither Shutdown nor a replacement for longer than CloseTimeout:
func TestAConnectionThatNeverCloses(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	for _, closes := range []func(config *Config){(*Config).Shutdown, func(config *Config) { config.PassiveRest(time.Hour) }} {
		config := closingProvider(t, func(*Config) { <-never })
		config.WithCloseTimeout(50 * time.Millisecond)
		done := make(chan struct{})
		go func() { closes(config); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("it is still waiting")
		}
	}
}

// heldLogger holds up whatever logs a message:
type heldLogger struct{ release chan struct{} }

func (heldLogger) Levels() []logrus.Level { return logrus.AllLevels }
func (h heldLogger) Fire(entry *logrus.Entry) error {
	if entry.Message == "Repository is ready" || entry.Message == "Received 1 features from server" {
		<-h.release
	}
	return nil
}

// A slow logger doesn't hold up what waits for the features (the protocol's connection_events.loggers):
func TestALoggerDoesNotHoldUpTheFeatures(t *testing.T) {
	logger := logrus.New()
	logger.SetLevel(logrus.TraceLevel)
	release := make(chan struct{})
	logger.AddHook(heldLogger{release})
	config := NewConfig("http://isaan.example", clientEvaluatedKey, func(_ *Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		go repository.ProcessFeatures([]*models.FeatureState{pastry(1, "value")})
		return &planSource{repository: repository}, nil
	}).ActiveRest(time.Hour)
	config.Logger = logger
	t.Cleanup(config.Shutdown)
	t.Cleanup(func() { close(release) })
	done := make(chan error, 1)
	go func() { done <- config.Init(openfeature.EvaluationContext{}) }()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Error("Init is waiting for the logger")
	}
}

// Shutdown closes everything the application supplied, once each, though one of them fails or shuts the provider down itself (the
// protocol's connection_events.closing). So does replacing a connection whose closing fails.
func TestClosingGoesOnWhenOneFails(t *testing.T) {
	for name, fail := range map[string]func(config *Config){
		"panics":     func(*Config) { panic("the cashew harvest failed") },
		"shuts down": func(config *Config) { config.Shutdown() },
	} {
		t.Run(name, func(t *testing.T) {
			var connections, first, second, late atomic.Int64
			config := closingProvider(t, func(config *Config) { connections.Add(1); fail(config) })
			config.WithCloseTimeout(200 * time.Millisecond)
			interceptor := func(closed *atomic.Int64, closing func(*Config)) interfaces.FeatureValueInterceptor {
				i := interfaces.NewInterceptor(func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
					return nil, false
				})
				i.Close = func() { closed.Add(1); closing(config) }
				return i
			}
			repository := config.repo()
			config.AddValueInterceptor(interceptor(&first, fail))
			config.AddValueInterceptor(interceptor(&second, func(*Config) {}))
			config.ActiveRest(time.Hour)
			assert.EqualValues(t, 1, connections.Load())
			config.Shutdown()
			config.Shutdown()
			repository.AddValueInterceptor(interceptor(&late, fail)) // closed at once
			assert.Eventually(t, func() bool { return second.Load() == 1 }, 2*time.Second, time.Millisecond)
			assert.EqualValues(t, 1, connections.Load())
			assert.EqualValues(t, 1, first.Load())
			assert.EqualValues(t, 1, late.Load())
		})
	}
}

// A connection whose closing fails doesn't keep Shutdown from closing the interceptors:
func TestInterceptorsAreClosedThoughTheConnectionFailsTo(t *testing.T) {
	config := closingProvider(t, func(*Config) { panic("the cashew harvest failed") })
	var closed atomic.Int64
	config.AddValueInterceptor(interfaces.FeatureValueInterceptor{Close: func() { closed.Add(1) }})
	config.Shutdown()
	assert.EqualValues(t, 1, closed.Load())
}
