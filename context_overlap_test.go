package client

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/core"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// userServer evaluates one feature, "dessert", for the user it is sent, as FeatureHub does for a server-evaluated key
// (or a snapshot server for a context): the value names the user. answer (if set) may delay a user's features, or fail.
type userServer struct {
	*httptest.Server
	answer func(user string) int

	mu       sync.Mutex
	requests map[string]int
}

func newUserServer(t *testing.T, answer func(user string) int) *userServer {
	s := &userServer{answer: answer, requests: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := r.URL.Query().Get("userkey")
		if r.URL.Path == "/features" {
			user, _ = url.PathUnescape(strings.TrimPrefix(r.Header.Get("x-featurehub"), "userkey="))
		}
		s.mu.Lock()
		s.requests[user]++
		s.mu.Unlock()
		if s.answer != nil {
			if status := s.answer(user); status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
		}
		features := fmt.Sprintf(`[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"%s"}]`, dessertOf(user))
		if r.URL.Path == "/features" {
			features = fmt.Sprintf(`[{"id":"isaan","features":%s}]`, features)
		}
		_, _ = io.WriteString(w, features)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *userServer) counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[string]int{}
	for user, count := range s.requests {
		counts[user] = count
	}
	return counts
}

func dessertOf(user string) string { return "kwong pastry for " + user }

func user(name string) openfeature.EvaluationContext {
	return openfeature.NewEvaluationContext(name, nil)
}

func dessert(config *core.Config, t *testing.T, name string) openfeature.StringResolutionDetail {
	return config.StringEvaluation(t.Context(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: name})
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

// While an Init with another user's context waits for its features, and for good if they can't be fetched, a read for
// that user is never given the last user's value (the protocol's single_context).
func TestInitWithAnotherContextNeverServesTheLastOnesValues(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				server := newUserServer(t, func(user string) int {
					if user != "orm" {
						return http.StatusOK
					}
					time.Sleep(300 * time.Millisecond)
					return status
				})
				config := newConfig(server.URL)
				config.WithWaitForData(time.Second)
				require.NoError(t, config.Init(openfeature.EvaluationContext{}))
				require.Equal(t, dessertOf("ling"), dessert(config, t, "ling").Value)

				result := inBackground(func() error { return config.Init(user("orm")) })
				for range 20 {
					value := dessert(config, t, "orm")
					if status == http.StatusOK {
						assert.Equal(t, dessertOf("orm"), value.Value)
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
				func() { assert.NoError(t, config.Init(user("ling"))) },
				func() { assert.NoError(t, config.Init(user("orm"))) },
			}
		},
		"start and read": func(t *testing.T, config *core.Config) []func() {
			require.NoError(t, config.Init(user("fiona")))
			return []func(){
				func() { assert.NoError(t, config.Init(user("ling"))) },
				func() { dessert(config, t, "orm") },
			}
		},
	}
	for name, overlap := range overlaps {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				for try := range 200 {
					server := newUserServer(t, nil)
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
					for _, name := range []string{"ling", "orm"} {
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
		server := newUserServer(t, func(user string) int {
			if user == "ling" {
				time.Sleep(300 * time.Millisecond)
			}
			return http.StatusOK
		})
		config := newConfig(server.URL)
		first := inBackground(func() error { return config.Init(user("ling")) })
		require.Eventually(t, func() bool { return server.counts()["ling"] == 1 }, promptly, time.Millisecond)
		second := inBackground(func() error { return config.Init(user("orm")) })
		for _, result := range []<-chan error{first, second} {
			select {
			case err := <-result:
				assert.NoError(t, err)
			case <-time.After(3 * time.Second):
				t.Fatal("Init is still waiting")
			}
		}
		assert.Equal(t, dessertOf("orm"), dessert(config, t, "orm").Value)
	})
}

// Several contexts asked for in quick succession while a request is in flight share one, for the last of them:
func TestContextChangesInQuickSuccessionShareARequest(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		release := make(chan struct{})
		server := newUserServer(t, func(user string) int {
			if user == "ling" {
				<-release
			}
			return http.StatusOK
		})
		config := newConfig(server.URL)
		config.WithWaitForData(5 * time.Second)
		require.NoError(t, config.Init(user("fiona")))
		var inits sync.WaitGroup
		inits.Go(func() { _ = config.Init(user("ling")) })
		require.Eventually(t, func() bool { return server.counts()["ling"] == 1 }, promptly, time.Millisecond)
		for i := range 10 {
			inits.Go(func() { _ = config.Init(user(fmt.Sprintf("tofu-%d", i))) })
		}
		time.Sleep(50 * time.Millisecond)
		close(release)
		inits.Wait()
		total := 0
		for _, count := range server.counts() {
			total += count
		}
		assert.Equal(t, 3, total, "fiona's, ling's, and the last one's: %v", server.counts())
	})
}
