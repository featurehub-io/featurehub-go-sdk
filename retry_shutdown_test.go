package client

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// droppingServer ends its first connection (once it has sent the features, or with a 503), and leaves any later one
// open, so a client that reconnects after Shutdown is seen to.
type droppingServer struct {
	*httptest.Server
	requests, open atomic.Int32
}

func newDroppingServer(t *testing.T, first func(w http.ResponseWriter)) *droppingServer {
	s := &droppingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.requests.Add(1) == 1 {
			first(w)
			return
		}
		s.open.Add(1)
		defer s.open.Add(-1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, quietFeatures)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

func sendAndDrop(retry string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, retry+quietFeatures)
	}
}

func retryingProvider(url string, delay time.Duration) *core.Config {
	config := New(url, "default/env/*key")
	config.Logger.SetOutput(io.Discard)
	policy := core.DefaultReconnectPolicy()
	policy.NetworkErrorDelay, policy.StatusDelay = delay, delay
	config.WithReconnectPolicy(policy)
	return config
}

// Shutdown while the stream is waiting to reconnect ends the wait: it never connects again, though the server is back.
func TestShutdownWhileWaitingToReconnect(t *testing.T) {
	for name, first := range map[string]func(w http.ResponseWriter){
		"dropped":               sendAndDrop(""),
		"dropped, server retry": sendAndDrop("retry: 1000\n\n"),
		"unavailable":           func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
	} {
		t.Run(name, func(t *testing.T) {
			server := newDroppingServer(t, first)
			config := retryingProvider(server.URL, time.Second)
			config.WithWaitForData(200 * time.Millisecond)
			_ = config.Init(openfeature.EvaluationContext{})
			time.Sleep(200 * time.Millisecond)
			require.EqualValues(t, 1, server.requests.Load(), "waiting to reconnect")
			require.NotEmpty(t, streamGoroutines())

			assertPrompt(t, config.Shutdown)
			assert.Eventually(t, func() bool { return len(streamGoroutines()) == 0 }, promptly, 5*time.Millisecond)
			time.Sleep(2 * time.Second) // longer than the delay with its jitter
			assert.EqualValues(t, 1, server.requests.Load())
		})
	}
}

// Shutdown at the moment the wait ends may be too late to stop the request, but never leaves it connected.
func TestShutdownAsTheStreamReconnectsLeavesNothingOpen(t *testing.T) {
	const delay = core.MinReconnectDelay
	reconnected := 0
	for i := range 60 {
		server := newDroppingServer(t, sendAndDrop(""))
		config := retryingProvider(server.URL, delay)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		time.Sleep(delay - 30*time.Millisecond + time.Duration(i)*time.Millisecond) // from before the wait ends until after
		config.Shutdown()
		time.Sleep(10 * time.Millisecond)
		after := server.requests.Load()
		if after > 1 {
			reconnected++
		}
		require.Eventually(t, func() bool { return server.open.Load() == 0 && len(streamGoroutines()) == 0 }, promptly, time.Millisecond)
		time.Sleep(60 * time.Millisecond)
		require.Equal(t, after, server.requests.Load())
	}
	t.Logf("%d of 60 had begun to reconnect", reconnected)
}
