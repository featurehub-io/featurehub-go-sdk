package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const promptly = time.Second

// quietServer streams one feature, a change to it for each send on change, and otherwise nothing, with the connection
// left open. dropped is told when the client's connection has gone.
type quietServer struct {
	*httptest.Server
	change  chan struct{}
	dropped chan struct{}
}

func newQuietServer(t *testing.T, first string) *quietServer {
	s := &quietServer{change: make(chan struct{}), dropped: make(chan struct{}, 10)}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, first)
		w.(http.Flusher).Flush()
		for {
			select {
			case <-s.change:
				_, _ = fmt.Fprint(w, "event: feature\ndata: {\"id\":\"1\",\"key\":\"tofu\",\"version\":2,\"type\":\"BOOLEAN\",\"value\":false}\n\n")
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				s.dropped <- struct{}{}
				return
			}
		}
	}))
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

const quietFeatures = "event: features\ndata: [{\"id\":\"1\",\"key\":\"tofu\",\"version\":1,\"type\":\"BOOLEAN\",\"value\":true}]\n\n"

// streamGoroutines are the stacks of the goroutines reading a stream or handling its events:
func streamGoroutines() []string {
	buffer := make([]byte, 1<<20)
	var found []string
	for _, stack := range strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
		if strings.Contains(stack, "launchdarkly/eventsource") || strings.Contains(stack, "pkg/streaming-client") {
			found = append(found, stack)
		}
	}
	return found
}

// assertStreamEnds checks the server sees the connection drop, and that nothing is left reading it:
func assertStreamEnds(t *testing.T, server *quietServer) {
	select {
	case <-server.dropped:
	case <-time.After(promptly):
		t.Error("the server still has the connection")
	}
	if !assert.Eventually(t, func() bool { return len(streamGoroutines()) == 0 }, promptly, 5*time.Millisecond) {
		t.Log(strings.Join(streamGoroutines(), "\n\n"))
	}
}

func assertPrompt(t *testing.T, shutdown func()) {
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		shutdown()
	}()
	select {
	case <-finished:
	case <-time.After(promptly):
		t.Error("Shutdown is waiting for the quiet stream")
	}
}

// Shutdown doesn't wait for a quiet stream to send something (FeatureHub may send nothing for minutes).
func TestShutdownWhileTheStreamIsQuiet(t *testing.T) {
	for name, first := range map[string]string{
		"after the features": quietFeatures,
		"part of an event":   quietFeatures + "event: feature\ndata: {\"id\":",
	} {
		t.Run(name, func(t *testing.T) {
			server := newQuietServer(t, first)
			config := New(server.URL, "default/env/*key")
			config.Logger.SetOutput(io.Discard)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			time.Sleep(50 * time.Millisecond)
			require.NotEmpty(t, streamGoroutines(), "the stream is being read")

			assertPrompt(t, config.Shutdown)
			assertStreamEnds(t, server)
		})
	}

	t.Run("before any features", func(t *testing.T) {
		server := newQuietServer(t, "event: ack\ndata: {\"status\":\"discover\"}\n\n")
		config := New(server.URL, "default/env/*key")
		config.Logger.SetOutput(io.Discard)
		result := inBackground(func() error { return config.Init(openfeature.EvaluationContext{}) })
		require.Eventually(t, func() bool { return len(streamGoroutines()) > 0 }, promptly, time.Millisecond)
		time.Sleep(50 * time.Millisecond)

		assertPrompt(t, config.Shutdown)
		assertStreamEnds(t, server)
		select {
		case err := <-result:
			assert.Error(t, err)
		case <-time.After(promptly):
			t.Error("Init is still waiting")
		}
	})
}

// The same from the application's own code called by the SDK: an OpenFeature handler told of a changed feature, and an
// interceptor reading one.
func TestShutdownFromACallbackWhileTheStreamIsQuiet(t *testing.T) {
	shutdowns := map[string]func(*core.Config){
		"provider":    (*core.Config).Shutdown,
		"openfeature": func(*core.Config) { openfeature.Shutdown() },
	}
	for name, shutdown := range shutdowns {
		t.Run("change handler, "+name, func(t *testing.T) {
			server := newQuietServer(t, quietFeatures)
			config := New(server.URL, "default/env/*key")
			config.Logger.SetOutput(io.Discard)
			t.Cleanup(config.Shutdown)
			require.NoError(t, openfeature.SetNamedProviderAndWait(t.Name(), config))

			finished := make(chan struct{})
			handler := func(openfeature.EventDetails) {
				shutdown(config)
				close(finished)
			}
			openfeature.NewClient(t.Name()).AddHandler(openfeature.ProviderConfigChange, &handler)
			server.change <- struct{}{}
			assertPrompt(t, func() { <-finished })
			assertStreamEnds(t, server)
		})
	}

	t.Run("interceptor", func(t *testing.T) {
		server := newQuietServer(t, quietFeatures)
		config := New(server.URL, "default/env/*key")
		config.Logger.SetOutput(io.Discard)
		config.AddValueInterceptor(interfaces.NewInterceptor(
			func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
				config.Shutdown()
				return nil, false
			}))
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		assertPrompt(t, func() { config.BooleanEvaluation(context.Background(), "tofu", false, nil) })
		assertStreamEnds(t, server)
	})
}
