package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With an interval of 0 nothing asks again by itself, so an Init after one that failed does, with a client-evaluated key too. Once
// it has its features the provider is running, and an Init makes no request.
func TestInitAsksAgainAfterAFailureWithAnIntervalOfZero(t *testing.T) {
	var requests, status atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if code := int(status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		features := `[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"sticky rice"}]`
		if strings.HasPrefix(r.URL.Path, "/features") {
			features = `[{"id":"isaan","features":` + features + `}]`
		}
		_, _ = w.Write([]byte(features))
	}))
	t.Cleanup(server.Close)
	for name, config := range map[string]*core.Config{
		"active":           New(server.URL, "default/isaan/key*client").ActiveRest(0),
		"passive":          New(server.URL, "default/isaan/key*client").PassiveRest(0),
		"active snapshot":  NewSnapshot(core.SnapshotOptions{URL: server.URL + "/snapshot"}).ActiveRest(0),
		"passive snapshot": NewSnapshot(core.SnapshotOptions{URL: server.URL + "/snapshot"}).PassiveRest(0),
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(3 * time.Second)
			requests.Store(0)
			status.Store(http.StatusServiceUnavailable)
			require.Error(t, config.Init(openfeature.EvaluationContext{}))
			require.EqualValues(t, 1, requests.Load())
			require.Error(t, config.Init(openfeature.EvaluationContext{}))
			assert.EqualValues(t, 2, requests.Load())
			status.Store(http.StatusOK)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			assert.EqualValues(t, 3, requests.Load())
			assert.Equal(t, "sticky rice", config.StringEvaluation(t.Context(), "dessert", "none", nil).Value)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			time.Sleep(50 * time.Millisecond)
			assert.EqualValues(t, 3, requests.Load())
		})
	}
}

// With passive polling, a flag read for the user's changed plan once the interval has passed makes one request, for that plan. (The
// changed plan's request is the refresh too.)
func TestAPlanChangedOnceThePassiveIntervalHasPassed(t *testing.T) {
	const interval = 100 * time.Millisecond
	for name, newConfig := range map[string]func(url string) *core.Config{
		"polling": func(url string) *core.Config { return New(url, "default/env/key").PassiveRest(interval) },
		"snapshot": func(url string) *core.Config {
			return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).PassiveRest(interval)
		},
	} {
		t.Run(name, func(t *testing.T) {
			for range 10 {
				server := newPlanServer(t, nil)
				config := newConfig(server.URL)
				require.NoError(t, config.Init(onPlan("free")))
				time.Sleep(interval + 20*time.Millisecond)
				assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
				time.Sleep(interval / 3)
				assert.Equal(t, map[string]int{"free": 1, "paid": 1}, server.counts())
				config.Shutdown()
			}
		})
	}
}

// ... and so it does for a provider that is running, but whose own connection has had no answer: its features came from a repository of
// the application's, or from a connection that has since been replaced (the protocol's context_changed.initialised_again).
func TestInitOfARunningProviderAsksAgainIfNoRequestHasSucceeded(t *testing.T) {
	var requests, status atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if code := int(status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		features := `[{"id":"1","key":"dessert","version":2,"type":"STRING","value":"mango"}]`
		if strings.HasPrefix(r.URL.Path, "/features") {
			features = `[{"id":"isaan","features":` + features + `}]`
		}
		_, _ = w.Write([]byte(features))
	}))
	t.Cleanup(server.Close)
	for name, newConfig := range map[string]func() *core.Config{
		"active":  func() *core.Config { return New(server.URL, "default/isaan/key*client").ActiveRest(0) },
		"passive": func() *core.Config { return New(server.URL, "default/isaan/key*client").PassiveRest(0) },
		"snapshot": func() *core.Config {
			return NewSnapshot(core.SnapshotOptions{URL: server.URL + "/snapshot"}).ActiveRest(0)
		},
	} {
		for _, replaced := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				config := newConfig()
				t.Cleanup(config.Shutdown)
				if replaced {
					status.Store(http.StatusOK)
					require.NoError(t, config.Init(openfeature.EvaluationContext{}))
					reconnect(config)
				} else {
					repository := core.NewClientFeatureHubRepository(logrus.New())
					repository.ProcessFeatures([]*models.FeatureState{{ID: "1", Key: "dessert", Version: 1, Type: models.TypeString, Value: "sticky rice"}})
					require.NoError(t, config.SetRepository(repository))
				}
				status.Store(http.StatusServiceUnavailable)
				requests.Store(0)
				require.NoError(t, config.Init(openfeature.EvaluationContext{}), "it has features")
				time.Sleep(50 * time.Millisecond)
				require.EqualValues(t, 1, requests.Load())
				status.Store(http.StatusOK)
				require.NoError(t, config.Init(openfeature.EvaluationContext{}))
				require.Eventually(t, func() bool {
					return config.StringEvaluation(t.Context(), "dessert", "none", nil).Value == "mango" && requests.Load() == 2
				}, time.Second, time.Millisecond)
				require.NoError(t, config.Init(openfeature.EvaluationContext{}))
				time.Sleep(30 * time.Millisecond)
				assert.EqualValues(t, 2, requests.Load())
			})
		}
	}
}

// ... with a server-evaluated key too: Ling, on the plan free, has a running provider whose connection is replaced, and the new one's
// only request fails. Init asks once more for free, with no user key or their own (and whatever plan it is given), and makes no request
// for another user, or once its features have come.
func TestInitOfARunningProviderThatSendsTheContextAsksAgain(t *testing.T) {
	for name, again := range map[string]openfeature.EvaluationContext{
		"no user key": {}, "their own": onPlan("free"), "their own, on another plan": onPlan("paid"),
	} {
		t.Run(name, func(t *testing.T) {
			for mode, newConfig := range map[string]func(url string) *core.Config{
				"active":  func(url string) *core.Config { return New(url, "default/isaan/key").ActiveRest(0) },
				"passive": func(url string) *core.Config { return New(url, "default/isaan/key").PassiveRest(0) },
				"active snapshot": func(url string) *core.Config {
					return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).ActiveRest(0)
				},
				"passive snapshot": func(url string) *core.Config {
					return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).PassiveRest(0)
				},
			} {
				t.Run(mode, func(t *testing.T) {
					var status atomic.Int64
					status.Store(http.StatusOK)
					server := newPlanServer(t, func(string) int { return int(status.Load()) })
					asked := func(times int) {
						t.Helper()
						require.Eventually(t, func() bool { return server.counts()["free"] >= times }, time.Second, time.Millisecond)
						time.Sleep(30 * time.Millisecond)
						require.Equal(t, map[string]int{"free": times}, server.counts())
					}
					config := newConfig(server.URL)
					t.Cleanup(config.Shutdown)
					config.WithWaitForData(time.Second)
					require.NoError(t, config.Init(onPlan("free")))
					asked(1)
					require.NoError(t, config.Init(again))
					asked(1)

					status.Store(http.StatusServiceUnavailable)
					reconnect(config)
					require.NoError(t, config.Init(openfeature.EvaluationContext{}), "it has features")
					asked(2)
					require.ErrorIs(t, config.Init(openfeature.NewEvaluationContext("chago", nil)), errors.ErrAnotherUser)
					asked(2)
					status.Store(http.StatusOK)
					require.NoError(t, config.Init(again))
					asked(3)
					assert.Equal(t, dessertOf("free"), dessert(config, t, "free").Value)
					require.NoError(t, config.Init(again))
					asked(3)
				})
			}
		})
	}
}
