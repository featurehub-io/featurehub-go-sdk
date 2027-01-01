package client

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planServer evaluates one feature, "dessert", for the plan it is sent, as FeatureHub does for a server-evaluated key
// (or a snapshot server for a context): the value names the plan. answer (if set) may delay a plan's features, or fail.
type planServer struct {
	*httptest.Server
	answer func(plan string) int

	mu       sync.Mutex
	requests map[string]int
}

func newPlanServer(t *testing.T, answer func(plan string) int) *planServer {
	s := &planServer{answer: answer, requests: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plan := r.URL.Query().Get("plan")
		if r.URL.Path == "/features" {
			plan, _, _ = strings.Cut(strings.TrimPrefix(r.Header.Get("x-featurehub"), "plan="), ",")
		}
		s.mu.Lock()
		s.requests[plan]++
		s.mu.Unlock()
		if s.answer != nil {
			if status := s.answer(plan); status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
		}
		features := fmt.Sprintf(`[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"%s"}]`, dessertOf(plan))
		if r.URL.Path == "/features" {
			features = fmt.Sprintf(`[{"id":"isaan","features":%s}]`, features)
		}
		_, _ = io.WriteString(w, features)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *planServer) counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[string]int{}
	for plan, count := range s.requests {
		counts[plan] = count
	}
	return counts
}

func dessertOf(plan string) string { return "kwong pastry for " + plan }

// onPlan is the context of the provider's one user, Ling, on a plan. (A provider that sends the context is for one user, but
// their own attributes may change.)
func onPlan(name string) openfeature.EvaluationContext {
	return openfeature.NewEvaluationContext("ling", map[string]any{"plan": name})
}

func dessert(config *core.Config, t *testing.T, name string) openfeature.StringResolutionDetail {
	return config.StringEvaluation(t.Context(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": name})
}

// contextModes makes a provider of each kind that sends the context:
var contextModes = map[string]func(url string) *core.Config{
	"active polling":  func(url string) *core.Config { return New(url, "default/env/key").ActiveRest(time.Hour) },
	"passive polling": func(url string) *core.Config { return New(url, "default/env/key").PassiveRest(time.Hour) },
	"polling once":    func(url string) *core.Config { return New(url, "default/env/key").ActiveRest(0) },
	"active snapshot": func(url string) *core.Config {
		return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).ActiveRest(time.Hour)
	},
	"passive snapshot": func(url string) *core.Config {
		return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).PassiveRest(time.Hour)
	},
}

// reconnect closes the provider's connection, so its next Init makes a new one, and waits for its context's features. (While
// it has a connection, Init changes nothing.)
func reconnect(config *core.Config) {
	if config.EdgeType() == models.EdgePassiveRest {
		config.PassiveRest(config.Timeout())
	} else {
		config.ActiveRest(config.Timeout())
	}
}

// The modes take turns, as closing an httptest server also closes the idle connections of the default transport, which can
// fail another test's request.
func forContextModes(t *testing.T, test func(t *testing.T, newConfig func(url string) *core.Config)) {
	for name, newConfig := range contextModes {
		t.Run(name, func(t *testing.T) {
			test(t, func(url string) *core.Config {
				config := newConfig(url)
				config.Logger.SetOutput(io.Discard)
				t.Cleanup(config.Shutdown)
				return config
			})
		})
	}
}

// While an Init that makes a new connection, with another context, waits for its features, and for good if they can't be fetched, a read for
// that context is never given the last one's value (the protocol's single_context).
func TestInitWithAnotherContextNeverServesTheLastOnesValues(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				server := newPlanServer(t, func(plan string) int {
					if plan != "paid" {
						return http.StatusOK
					}
					time.Sleep(300 * time.Millisecond)
					return status
				})
				config := newConfig(server.URL)
				config.WithWaitForData(time.Second)
				require.NoError(t, config.Init(openfeature.EvaluationContext{}))
				require.Equal(t, dessertOf("free"), dessert(config, t, "free").Value)

				reconnect(config)
				result := inBackground(func() error { return config.Init(onPlan("paid")) })
				require.Eventually(t, func() bool { return server.counts()["paid"] == 1 }, promptly, time.Millisecond)
				for range 20 {
					value := dessert(config, t, "paid")
					if status == http.StatusOK {
						assert.Equal(t, dessertOf("paid"), value.Value)
						continue
					}
					assert.Equal(t, "none", value.Value)
					assert.ErrorContains(t, value.Error(), string(openfeature.ProviderNotReadyCode))
					break // (each waits its second)
				}
				if status == http.StatusOK {
					assert.NoError(t, <-result)
				} else {
					assert.Error(t, <-result)
				}
			})
		})
	}
}

// Two contexts asked for at the same moment make at most one request each, whichever comes first, and both can be read
// afterwards.
func TestContextsAskedForTogetherMakeOneRequestEach(t *testing.T) {
	overlaps := map[string]func(t *testing.T, config *core.Config) []func(){
		"two starts": func(t *testing.T, config *core.Config) []func() {
			return []func(){
				func() { assert.NoError(t, config.Init(onPlan("free"))) },
				func() { assert.NoError(t, config.Init(onPlan("paid"))) },
			}
		},
		"start and read": func(t *testing.T, config *core.Config) []func() {
			require.NoError(t, config.Init(onPlan("trial")))
			reconnect(config)
			return []func(){
				func() { assert.NoError(t, config.Init(onPlan("free"))) },
				func() { dessert(config, t, "paid") },
			}
		},
	}
	for name, overlap := range overlaps {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				for try := range 200 {
					server := newPlanServer(t, nil)
					config := newConfig(server.URL)
					config.WithWaitForData(2 * time.Second)
					start := make(chan struct{})
					var all sync.WaitGroup
					for _, do := range overlap(t, config) {
						all.Go(func() {
							<-start
							do()
						})
					}
					close(start)
					all.Wait()
					for name, count := range server.counts() {
						require.LessOrEqual(t, count, 1, "%s, try %d: %v", name, try, server.counts())
					}
					for _, name := range []string{"free", "paid"} {
						value := dessert(config, t, name)
						require.NoError(t, value.Error(), "%s, try %d", name, try)
						require.Equal(t, dessertOf(name), value.Value)
					}
					config.Shutdown()
					server.Close()
				}
			})
		})
	}
}

// Init with no limit isn't left waiting for a context that another Init has replaced:
func TestAnInitWhoseContextIsReplacedFinishes(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newPlanServer(t, func(plan string) int {
			if plan == "free" {
				time.Sleep(300 * time.Millisecond)
			}
			return http.StatusOK
		})
		config := newConfig(server.URL)
		first := inBackground(func() error { return config.Init(onPlan("free")) })
		require.Eventually(t, func() bool { return server.counts()["free"] == 1 }, promptly, time.Millisecond)
		second := inBackground(func() error { return config.Init(onPlan("paid")) })
		for _, result := range []<-chan error{first, second} {
			select {
			case err := <-result:
				assert.NoError(t, err)
			case <-time.After(3 * time.Second):
				t.Fatal("Init is still waiting")
			}
		}
		assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
	})
}

// Several contexts asked for in quick succession while a request is in flight: each change cancels the request before it (the
// protocol's in_flight), so some between may be asked for, but none twice, and the last one's features are the ones read.
func TestContextChangesInQuickSuccession(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		release := make(chan struct{})
		server := newPlanServer(t, func(plan string) int {
			if plan == "free" {
				<-release
			}
			return http.StatusOK
		})
		config := newConfig(server.URL)
		config.WithWaitForData(5 * time.Second)
		var inits sync.WaitGroup
		inits.Go(func() { _ = config.Init(onPlan("free")) })
		require.Eventually(t, func() bool { return server.counts()["free"] == 1 }, promptly, time.Millisecond)
		for i := range 10 {
			inits.Go(func() { _ = config.Init(onPlan(fmt.Sprintf("tofu-%d", i))) })
		}
		time.Sleep(50 * time.Millisecond)
		close(release)
		inits.Wait()
		last := config.ContextAttributes()["plan"][0]
		assert.Equal(t, dessertOf(last), dessert(config, t, last).Value)
		assert.Equal(t, 1, server.counts()[last])
		for plan, count := range server.counts() {
			assert.Equal(t, 1, count, plan)
		}
	})
}
