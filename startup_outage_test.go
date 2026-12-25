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

const outageInterval = 5 * time.Second

// outageServer answers with status until it is up, then with one feature, streaming or polling (or as a snapshot):
type outageServer struct {
	*httptest.Server
	status   int
	up       atomic.Bool
	requests atomic.Int32
}

func newOutageServer(t *testing.T, status int) *outageServer {
	s := &outageServer{status: status}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if !s.up.Load() {
			w.WriteHeader(s.status)
			return
		}
		features := `[{"id":"1","key":"tofu","version":1,"type":"BOOLEAN","value":true}]`
		switch {
		case r.URL.Path == "/snapshot":
			_, _ = fmt.Fprint(w, features)
		case r.URL.Path == "/features":
			_, _ = fmt.Fprintf(w, `[{"id":"kohn-kaen","features":%s}]`, features)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: features\ndata: %s\n\n", features)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

// outageModes makes a provider of each kind for a server:
var outageModes = map[string]func(url string) *core.Config{
	"streaming": func(url string) *core.Config {
		config := New(url, "default/env/*key")
		policy := core.DefaultReconnectPolicy()
		policy.StatusDelay = 100 * time.Millisecond
		config.WithReconnectPolicy(policy)
		return config
	},
	"active polling":  func(url string) *core.Config { return New(url, "default/env/*key").ActiveRest(outageInterval) },
	"passive polling": func(url string) *core.Config { return New(url, "default/env/*key").PassiveRest(outageInterval) },
	"passive polling, server evaluated": func(url string) *core.Config {
		return New(url, "default/env/key").PassiveRest(outageInterval)
	},
	"passive snapshot": func(url string) *core.Config {
		return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot"}).PassiveRest(outageInterval)
	},
	"passive snapshot, sending the context": func(url string) *core.Config {
		return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).PassiveRest(outageInterval)
	},
}

// The protocol's ready-after-timeout check (providers.initialisation.after_a_timeout), through OpenFeature: a server
// that is down when the provider starts, and comes up later, is recovered from without setting the provider again.
func TestAnOutageAtStartUpIsRecoveredFrom(t *testing.T) {
	for name, newConfig := range outageModes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newOutageServer(t, http.StatusServiceUnavailable)
			config := newConfig(server.URL)
			config.Logger.SetOutput(io.Discard)
			config.WithWaitForData(300 * time.Millisecond)
			t.Cleanup(config.Shutdown)

			err := openfeature.SetNamedProviderAndWait(t.Name(), config)
			var initErr *openfeature.ProviderInitError
			require.ErrorAs(t, err, &initErr)
			assert.Equal(t, openfeature.GeneralCode, initErr.ErrorCode)

			client := openfeature.NewClient(t.Name())
			before := server.requests.Load()
			for range 50 {
				_, err := client.BooleanValue(t.Context(), "tofu", false, openfeature.EvaluationContext{})
				require.Error(t, err)
			}
			if name != "streaming" {
				assert.Equal(t, before, server.requests.Load(), "reads ask at most once an interval")
			}

			server.up.Store(true)
			assert.Eventually(t, func() bool {
				value, err := client.BooleanValue(t.Context(), "tofu", false, openfeature.EvaluationContext{})
				return err == nil && value && client.State() == openfeature.ReadyState
			}, 2*outageInterval, 20*time.Millisecond)
		})
	}
}

// Without WithWaitForData, Init waits for as long as its context allows, and OpenFeature answers reads itself
// meanwhile, so in passive mode it is Init that has to ask again.
func TestInitWithoutALimitOutlastsAnOutage(t *testing.T) {
	for name, newConfig := range outageModes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newOutageServer(t, http.StatusBadGateway)
			config := newConfig(server.URL)
			config.Logger.SetOutput(io.Discard)
			t.Cleanup(config.Shutdown)
			result := inBackground(func() error { return config.Init(openfeature.EvaluationContext{}) })
			assert.Eventually(t, func() bool { return server.requests.Load() > 0 }, 2*time.Second, 5*time.Millisecond)
			server.up.Store(true)
			select {
			case err := <-result:
				assert.NoError(t, err)
			case <-time.After(2 * outageInterval):
				t.Fatal("Init did not recover")
			}
		})
	}
}

func inBackground(f func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- f() }()
	return result
}

// A rejection is still final, whatever the mode:
func TestARejectionAtStartUpIsFinal(t *testing.T) {
	for name, newConfig := range outageModes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newOutageServer(t, http.StatusNotFound)
			config := newConfig(server.URL)
			config.Logger.SetOutput(io.Discard)
			t.Cleanup(config.Shutdown)
			err := config.Init(openfeature.EvaluationContext{})
			var initErr *openfeature.ProviderInitError
			require.ErrorAs(t, err, &initErr)
			assert.Equal(t, openfeature.ProviderFatalCode, initErr.ErrorCode)
			server.up.Store(true)
			time.Sleep(300 * time.Millisecond)
			config.BooleanEvaluation(t.Context(), "tofu", false, nil)
			time.Sleep(100 * time.Millisecond)
			assert.EqualValues(t, 1, server.requests.Load())
		})
	}
}

// Shutdown while the server is still down stops the attempts, and doesn't wait for a server that never answers.
func TestShutdownDuringAStartUpOutage(t *testing.T) {
	release := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer hanging.Close()
	defer close(release)
	down := newOutageServer(t, http.StatusServiceUnavailable)

	for name, url := range map[string]string{"down": down.URL, "never answering": hanging.URL} {
		t.Run(name, func(t *testing.T) {
			config := outageModes["streaming"](url)
			config.Logger.SetOutput(io.Discard)
			config.WithWaitForData(200 * time.Millisecond)
			require.Error(t, config.Init(openfeature.EvaluationContext{}))
			start := time.Now()
			config.Shutdown()
			assert.Less(t, time.Since(start), time.Second)
			time.Sleep(50 * time.Millisecond)
			requests := down.requests.Load()
			time.Sleep(400 * time.Millisecond)
			assert.Equal(t, requests, down.requests.Load())
		})
	}
}

// A context change whose request fails in passive mode is asked for again by a later read, once the interval has passed:
// nothing else would.
func TestAFailedContextChangeIsRecoveredFromInPassiveMode(t *testing.T) {
	t.Parallel()
	server := newOutageServer(t, http.StatusServiceUnavailable)
	server.up.Store(true)
	config := New(server.URL, "default/env/key").PassiveRest(outageInterval)
	config.Logger.SetOutput(io.Discard)
	config.WithWaitForData(200 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", nil)))

	server.up.Store(false)
	paid := openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "paid"}
	require.Error(t, config.BooleanEvaluation(t.Context(), "tofu", false, paid).Error())
	before := server.requests.Load()
	require.Error(t, config.BooleanEvaluation(t.Context(), "tofu", false, paid).Error())
	assert.Equal(t, before, server.requests.Load(), "not before the interval has passed")

	server.up.Store(true)
	assert.Eventually(t, func() bool {
		return config.BooleanEvaluation(t.Context(), "tofu", false, paid).Value
	}, 2*outageInterval, 50*time.Millisecond)
}
