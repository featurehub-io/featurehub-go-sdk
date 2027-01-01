package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replaceFromAnotherGoroutine adds a listener that has another goroutine replace the connection, change the user's plan and
// read a flag, and waits for it. The SDK holds no lock a listener may need (the protocol's connection_events.no_locks), so that
// finishes. A read waits 5s for its features, so anything near that hung on something.
func replaceFromAnotherGoroutine(config *core.Config, replace func()) <-chan string {
	result := make(chan string, 1)
	var once atomic.Bool
	config.AddConnectionEventListener(func(models.ConnectionEvent) {
		if !once.CompareAndSwap(false, true) {
			return
		}
		read := make(chan string)
		go func() {
			replace()
			if err := config.Init(onPlan("free")); err != nil {
				read <- err.Error()
				return
			}
			read <- config.StringEvaluation(context.Background(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "paid"}).Value
		}()
		result <- <-read
	})
	return result
}

func assertListenerFinished(t *testing.T, result <-chan string, value string) {
	t.Helper()
	select {
	case got := <-result:
		assert.Equal(t, value, got)
	case <-time.After(3 * time.Second):
		t.Fatal("the listener is hanging")
	}
}

// A connection that fails on its first request, or later (when the plan is changed), however FeatureHub ends it:
func TestAListenerWaitsForAnotherGoroutineThatReplacesTheConnection(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		for _, later := range []bool{false, true} {
			for _, end := range []string{"403", "236", "no environments"} {
				t.Run(fmt.Sprintf("%s, later %v", end, later), func(t *testing.T) {
					var ended atomic.Bool
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						plan := r.URL.Query().Get("plan")
						snapshot := r.URL.Path != "/features"
						if !snapshot {
							plan, _, _ = strings.Cut(strings.TrimPrefix(r.Header.Get("x-featurehub"), "plan="), ",")
						}
						features := fmt.Sprintf(`[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"%s"}]`, dessertOf(plan))
						if !snapshot {
							features = fmt.Sprintf(`[{"id":"isaan","features":%s}]`, features)
						}
						if (!later || plan == "gold") && ended.CompareAndSwap(false, true) {
							switch end {
							case "403":
								w.WriteHeader(http.StatusForbidden)
								return
							case "236":
								w.WriteHeader(236)
							default:
								features = "[]"
							}
						}
						_, _ = io.WriteString(w, features)
					}))
					t.Cleanup(server.Close)
					config := newConfig(server.URL)
					if config.Snapshot != nil && end != "403" {
						t.Skip("a snapshot server has no such answer")
					}
					config.WithWaitForData(5 * time.Second)
					result := replaceFromAnotherGoroutine(config, func() { reconnect(config) })
					go func() {
						_ = config.Init(onPlan("free"))
						if later {
							_ = config.StringEvaluation(context.Background(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "gold"})
						}
					}()
					assertListenerFinished(t, result, dessertOf("paid"))
				})
			}
		}
	})
}

// ... and an application's own connection that reports a 403 while it is being made, or as it is told the context:
func TestAListenerWaitsForAnotherGoroutineAsAConnectionIsMade(t *testing.T) {
	for _, when := range []string{"made", "told the context", "connected", "told a new plan"} {
		t.Run(when, func(t *testing.T) {
			server := newPlanServer(t, nil)
			var made atomic.Int32
			config := core.NewConfig(server.URL, "default/env/key", func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				if made.Add(1) > 1 {
					return edgeClient(config, repository)
				}
				client := &endingClient{config: config, repository: repository, when: when}
				client.end("made")
				return client, nil
			}).ActiveRest(time.Hour)
			config.Logger.SetOutput(io.Discard)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(5 * time.Second)
			result := replaceFromAnotherGoroutine(config, func() { config.ActiveRest(time.Hour) })
			go func() {
				_ = config.Init(onPlan("free"))
				_ = config.StringEvaluation(context.Background(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "gold"})
			}()
			assertListenerFinished(t, result, dessertOf("paid"))
		})
	}
}

// A stream that ends for good, with a client-evaluated key:
func TestAListenerWaitsForAnotherGoroutineThatReplacesAStream(t *testing.T) {
	features := `[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"kwong pastry for paid"}]`
	for name, events := range map[string]string{
		"403":        "",
		"edge.stale": "event: features\ndata: " + features + "\n\nevent: config\ndata: {\"edge.stale\":true}\n\n",
		"failure":    "event: failure\ndata: {}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			var ended atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := "event: features\ndata: " + features + "\n\n"
				if ended.CompareAndSwap(false, true) {
					if events == "" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					body = events
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, body)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			t.Cleanup(server.Close)
			config := New(server.URL, "default/env/*key").Streaming()
			config.Logger.SetOutput(io.Discard)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(5 * time.Second)
			result := replaceFromAnotherGoroutine(config, func() { config.Streaming() })
			go func() { _ = config.Init(onPlan("free")) }()
			assertListenerFinished(t, result, dessertOf("paid"))
			require.False(t, config.ConnectionFailed())
		})
	}
}

// endingClient is an application's own connection, which reports a 403 at one point. It has features for any plan until then.
type endingClient struct {
	config     *core.Config
	repository interfaces.InternalRepository
	when       string
	told       atomic.Int32
	stopped    atomic.Bool
}

func (c *endingClient) end(when string) {
	if when == c.when && c.stopped.CompareAndSwap(false, true) {
		c.config.ReportStoppedFrom(c.repository, c.StopReason(), "refused", nil)
	}
}

func (c *endingClient) Connect()    { c.end("connected") }
func (c *endingClient) Poll() error { return nil }
func (c *endingClient) ContextChange(header string) {
	if c.told.Add(1) == 1 {
		c.end("told the context")
	} else {
		c.end("told a new plan")
	}
	if !c.stopped.Load() {
		interfaces.ProcessFeaturesFor(c.repository, header, []*models.FeatureState{{ID: "1", Key: "dessert", Version: 1, Type: models.TypeString, Value: "old"}})
	}
}
func (c *endingClient) Close()        { c.stopped.Store(true) }
func (c *endingClient) Stopped() bool { return c.stopped.Load() }
func (c *endingClient) StopReason() error {
	if c.stopped.Load() {
		return errors.NewStopReason(errors.ErrKeyRejected, "status 403")
	}
	return nil
}

// Nothing waits for a listener to finish: neither the Init that made the connection, nor closing it, nor a read (the
// protocol's connection_events.no_locks). The listener here waits for each.
func TestNothingWaitsForAListener(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newPlanServer(t, func(string) int { return http.StatusForbidden })
		config := newConfig(server.URL)
		config.WithWaitForData(5 * time.Second)
		initialised := make(chan struct{})
		result := make(chan string, 1)
		config.AddConnectionEventListener(func(models.ConnectionEvent) {
			_ = dessert(config, t, "free") // with passive polling, this asks for a request
			waitedFor := "Init"
			select {
			case <-initialised:
				closed := make(chan struct{})
				go func() { config.Shutdown(); close(closed) }()
				select {
				case <-closed:
					waitedFor = "nothing"
				case <-time.After(time.Second):
					waitedFor = "Shutdown"
				}
			case <-time.After(time.Second):
			}
			result <- waitedFor
		})
		go func() { _ = config.Init(onPlan("free")); close(initialised) }()
		assertListenerFinished(t, result, "nothing")
	})
}
