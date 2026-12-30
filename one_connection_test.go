package client

import (
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
)

// The protocol's one-connection check (transport.one_connection).
func TestStartingAtOnceOpensOneConnection(t *testing.T) {
	for name, newConfig := range outageModes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newOutageServer(t, http.StatusServiceUnavailable)
			server.up.Store(true)
			config := newConfig(server.URL)
			config.Logger.SetOutput(io.Discard)
			var starts sync.WaitGroup
			for range 20 {
				starts.Go(func() { assert.NoError(t, config.Init(openfeature.EvaluationContext{})) })
			}
			starts.Wait()
			time.Sleep(50 * time.Millisecond)
			assert.EqualValues(t, 1, server.requests.Load())
			config.Shutdown()
		})
	}
}

// Nothing opens a connection once the provider has been shut down: a read, another context, another Init, nor a retry
// that was waiting.
func TestNothingConnectsAfterShutdown(t *testing.T) {
	for name, newConfig := range outageModes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newOutageServer(t, http.StatusServiceUnavailable)
			config := newConfig(server.URL)
			config.Logger.SetOutput(io.Discard)
			config.WithWaitForData(50 * time.Millisecond)
			assert.Error(t, config.Init(openfeature.EvaluationContext{}))
			config.Shutdown()
			time.Sleep(20 * time.Millisecond)
			requests := server.requests.Load()

			config.BooleanEvaluation(t.Context(), "tofu", false, nil)
			config.BooleanEvaluation(t.Context(), "tofu", false, openfeature.FlattenedContext{openfeature.TargetingKey: "ling"})
			assert.Error(t, config.Init(openfeature.NewEvaluationContext("ling", nil)))
			time.Sleep(outageInterval + time.Second)
			assert.Equal(t, requests, server.requests.Load())
		})
	}
}
