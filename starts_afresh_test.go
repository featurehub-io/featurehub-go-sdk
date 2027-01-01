package client

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protocol's replaced-connection-starts-afresh: updates stop for good (a 403, or a 236 whose features are held), and the
// connection is replaced. The provider is STALE, and still serves its features, until the new connection's arrive.
func TestAConnectionThatReplacesAStoppedOneStartsAfresh(t *testing.T) {
	const interval = 300 * time.Millisecond
	for _, status := range []int{http.StatusForbidden, 236} {
		for _, key := range []string{"default/env/key", "default/env/key*client"} {
			t.Run(fmt.Sprint(status, " ", key), func(t *testing.T) {
				var answer atomic.Int64
				answer.Store(http.StatusOK)
				server := newPlanServer(t, func(string) int { return int(answer.Load()) })
				server.Config.Handler = withFeatures236(server.Config.Handler, &answer)
				config := New(server.URL, key).ActiveRest(interval)
				t.Cleanup(config.Shutdown)
				config.WithWaitForData(100 * time.Millisecond)
				var told atomic.Int64
				config.AddConnectionEventListener(func(models.ConnectionEvent) { told.Add(1) })
				require.NoError(t, openfeature.SetNamedProviderWithContextAndWait(t.Context(), t.Name(), config))
				client := openfeature.NewClient(t.Name())
				becomes := func(state openfeature.State) {
					t.Helper()
					require.Eventually(t, func() bool { return client.State() == state }, 2*time.Second, 5*time.Millisecond, "%s", state)
				}
				becomes(openfeature.ReadyState)
				held := dessert(config, t, "free").Value
				require.NotEqual(t, "none", held)

				answer.Store(int64(status))
				becomes(openfeature.StaleState)
				require.True(t, config.ConnectionFailed() || config.EnvironmentStale())
				require.Eventually(t, func() bool { return told.Load() == 1 }, time.Second, time.Millisecond)
				held = dessert(config, t, "free").Value // (the 236 has features of its own)

				// closing the old connection clears nothing
				answer.Store(http.StatusServiceUnavailable)
				config.PassiveRest(interval)
				assert.True(t, config.ConnectionFailed() || config.EnvironmentStale())

				// the new one is made, but FeatureHub is down
				require.NoError(t, config.Init(openfeature.EvaluationContext{}))
				assert.False(t, config.ConnectionFailed() || config.EnvironmentStale())
				time.Sleep(150 * time.Millisecond)
				assert.Equal(t, openfeature.StaleState, client.State(), "until its features arrive")
				assert.Equal(t, held, dessert(config, t, "free").Value)

				// a read asks again, once the interval has passed
				answer.Store(http.StatusOK)
				time.Sleep(interval)
				dessert(config, t, "free")
				becomes(openfeature.ReadyState)
				if !config.ClientEvaluated() {
					assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
				}

				// ... and if it stops too, the listener is told again
				answer.Store(http.StatusForbidden)
				time.Sleep(interval + 50*time.Millisecond)
				dessert(config, t, "free")
				becomes(openfeature.StaleState)
				assert.True(t, config.ConnectionFailed())
				require.Eventually(t, func() bool { return told.Load() == 2 }, time.Second, time.Millisecond)
			})
		}
	}
}

// withFeatures236 has a 236 answered with features:
func withFeatures236(next http.Handler, answer *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answer.Load() == 236 {
			w.WriteHeader(236)
			_, _ = fmt.Fprintf(w, `[{"id":"isaan","features":[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"%s"}]}]`, dessertOf("free"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Registered with OpenFeature again, which makes it READY itself, a provider whose new connection has no features yet is
// STALE until it has.
func TestAReplacedConnectionWithNoFeaturesYetIsStale(t *testing.T) {
	var answer atomic.Int64
	answer.Store(http.StatusOK)
	server := newPlanServer(t, func(string) int { return int(answer.Load()) })
	config := New(server.URL, "default/env/key*").ActiveRest(200 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	require.NoError(t, openfeature.SetNamedProviderWithContextAndWait(t.Context(), t.Name(), config))
	client := openfeature.NewClient(t.Name() + " again")
	answer.Store(http.StatusForbidden)
	require.Eventually(t, config.ConnectionFailed, 2*time.Second, 5*time.Millisecond)

	answer.Store(http.StatusServiceUnavailable)
	config.ActiveRest(500 * time.Millisecond)
	require.NoError(t, openfeature.SetNamedProviderWithContextAndWait(t.Context(), t.Name()+" again", config))
	require.Eventually(t, func() bool { return client.State() == openfeature.StaleState }, 400*time.Millisecond, 5*time.Millisecond)
	answer.Store(http.StatusOK)
	require.Eventually(t, func() bool { return client.State() == openfeature.ReadyState }, 2*time.Second, 5*time.Millisecond)
}

// The plan changes while the updates have stopped: the new connection's first request has the new plan.
func TestAPlanChangedWhileStoppedIsInTheFirstRequest(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		var answer atomic.Int64
		answer.Store(http.StatusOK)
		server := newPlanServer(t, func(string) int { return int(answer.Load()) })
		config := newConfig(server.URL)
		config.WithWaitForData(500 * time.Millisecond)
		require.NoError(t, config.Init(onPlan("free")))
		answer.Store(http.StatusForbidden)
		require.Error(t, dessert(config, t, "gold").Error())
		require.True(t, config.ConnectionFailed())
		require.Error(t, dessert(config, t, "paid").Error())
		assert.Equal(t, map[string]int{"free": 1, "gold": 1}, server.counts())
		answer.Store(http.StatusOK)
		reconnect(config)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
		assert.Equal(t, map[string]int{"free": 1, "gold": 1, "paid": 1}, server.counts())
	})
}

// The 403 comes before any features: FATAL, and READY once a new connection has them.
func TestAConnectionThatReplacesOneRefusedAtFirst(t *testing.T) {
	var answer atomic.Int64
	answer.Store(http.StatusForbidden)
	server := newPlanServer(t, func(string) int { return int(answer.Load()) })
	config := New(server.URL, "default/env/key*").ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	client := openfeature.NewClient(t.Name())
	require.Error(t, openfeature.SetNamedProviderWithContextAndWait(t.Context(), t.Name(), config))
	time.Sleep(150 * time.Millisecond)
	require.Equal(t, openfeature.FatalState, client.State())
	answer.Store(http.StatusOK)
	config.ActiveRest(time.Hour)
	require.NoError(t, config.Init(openfeature.EvaluationContext{}))
	require.Eventually(t, func() bool { return client.State() == openfeature.ReadyState }, 2*time.Second, 5*time.Millisecond)
	assert.False(t, config.ConnectionFailed())
}

// The protocol's host_name_escapes: a % in a host name, which is most likely a password, is refused before anything is asked
// for. One in the user, the password, the path, the query or an IPv6 zone is not.
func TestAHostNameWithAPercentSignIsRefused(t *testing.T) {
	for host, valid := range map[string]bool{
		"http://password%40isaan.example": false, "http://password%2Fx": false, "http://password%C3%A9/": false, "http://password%c3%a9:8085": false,
		"password%C3%A9/": false, "http://kwong@password%C3%A9": false,
		"http://password%25x/": false, "password%25x/": false, "\x01http://password%25x/": false, " http://password%25x/": false, "\thttp://password%25x/": false,
		"http:///password%61x/": false, "https:///ling@password%C3%A9": false, "http:/\\password%61x/": false, "http:\\/password%61x/": false,
		"http:/password%61x/": false, "\x01http:\\/password%61x/": false, "/\\password%61x/": false, "//password%61x/fh": false, "password%C3%A9/a://b": false,
		"http:password%61x/": false, "http://\\/password%61x/": false,
		"http://kwong%40:pass%2Fword@isaan.example/a%20b?token=%20": true, "http://[fe80::1%25en0]:8085": true, "http://isaan.example#%": true,
	} {
		t.Run(host, func(t *testing.T) {
			_, updaterErr := NewFeatureUpdater(host, "default/env/key")
			for name, err := range map[string]error{
				"FeatureHub": New(host, "default/env/key").ActiveRest(0).Validate(),
				"snapshot":   NewSnapshot(core.SnapshotOptions{URL: host}).ActiveRest(0).Validate(),
				"updater":    updaterErr,
			} {
				if valid {
					assert.NoError(t, err, name)
				} else if assert.Error(t, err, name) {
					assert.NotContains(t, err.Error(), "pass", name)
				}
			}
		})
	}
}

// A provider that was fatal is an ordinary error once its connection is replaced, as OpenFeature gives a fatal one no reads:
// with passive polling only a read asks again when the new connection's first request has failed.
func TestAFatalProviderRecoversWithPassivePolling(t *testing.T) {
	var answer, requests atomic.Int64
	answer.Store(http.StatusForbidden)
	server := newPlanServer(t, func(string) int { requests.Add(1); return int(answer.Load()) })
	config := New(server.URL, "default/env/key*").PassiveRest(20 * time.Millisecond)
	config.WithWaitForData(10 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	client := openfeature.NewClient(t.Name())
	require.Error(t, openfeature.SetNamedProviderWithContextAndWait(t.Context(), t.Name(), config))
	require.Eventually(t, func() bool { return client.State() == openfeature.FatalState }, 2*time.Second, 5*time.Millisecond)
	time.Sleep(150 * time.Millisecond)

	answer.Store(http.StatusServiceUnavailable)
	config.PassiveRest(20 * time.Millisecond)
	require.Error(t, config.Init(openfeature.EvaluationContext{}))
	require.Eventually(t, func() bool { return client.State() == openfeature.ErrorState }, 2*time.Second, 5*time.Millisecond)
	time.Sleep(150 * time.Millisecond)
	answer.Store(http.StatusOK)
	require.Eventually(t, func() bool {
		client.String(t.Context(), "pastry", "none", openfeature.EvaluationContext{})
		return client.State() == openfeature.ReadyState
	}, 2*time.Second, 10*time.Millisecond)
}

// The plan goes from free to paid and back while the updates have stopped: the new connection asks for the free one.
func TestAPlanChangedAndBackWhileStopped(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		var answer atomic.Int64
		answer.Store(http.StatusOK)
		server := newPlanServer(t, func(string) int { return int(answer.Load()) })
		config := newConfig(server.URL)
		config.WithWaitForData(500 * time.Millisecond)
		require.NoError(t, config.Init(onPlan("free")))
		answer.Store(http.StatusForbidden)
		require.Error(t, dessert(config, t, "gold").Error())
		require.True(t, config.ConnectionFailed())
		require.Error(t, dessert(config, t, "paid").Error())
		dessert(config, t, "free")
		answer.Store(http.StatusOK)
		reconnect(config)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		assert.Equal(t, dessertOf("free"), dessert(config, t, "free").Value)
		// (a snapshot's request is made in the background, as there are features)
		assert.Eventually(t, func() bool { return server.counts()["free"] == 2 }, time.Second, time.Millisecond)
		assert.Len(t, server.counts(), 2, "nothing is asked for the paid plan")
		assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
	})
}

// The plan changes while the provider is fatal: the new connection's features are the new plan's, whether Init is given it or
// the first read afterwards has it.
func TestAPlanChangedWhileFatal(t *testing.T) {
	for _, given := range []string{"free", "paid"} {
		t.Run("Init is given "+given, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				var answer atomic.Int64
				answer.Store(http.StatusForbidden)
				server := newPlanServer(t, func(string) int { return int(answer.Load()) })
				config := newConfig(server.URL)
				config.WithWaitForData(500 * time.Millisecond)
				require.Error(t, config.Init(onPlan("free")))
				require.Error(t, dessert(config, t, "paid").Error())
				answer.Store(http.StatusOK)
				reconnect(config)
				require.NoError(t, config.Init(onPlan(given)))
				assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
				assert.Equal(t, 1, server.counts()["paid"])
			})
		})
	}
}

// A flag read with a new plan before any features have come (the first request got a 503) asks for the new plan's and waits for
// them, as a change of plan does later (the protocol's single_context.asynchronous_resolution). One with the plan Init was given
// doesn't wait, as Init has.
func TestAPlanChangedBeforeAnyFeatures(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newPlanServer(t, func(plan string) int {
			if plan == "free" {
				return http.StatusServiceUnavailable
			}
			time.Sleep(50 * time.Millisecond)
			return http.StatusOK
		})
		config := newConfig(server.URL)
		config.WithWaitForData(300 * time.Millisecond)
		require.Error(t, config.Init(onPlan("free")))
		started := time.Now()
		require.Error(t, dessert(config, t, "free").Error())
		assert.Less(t, time.Since(started), 100*time.Millisecond)
		result := dessert(config, t, "paid")
		require.NoError(t, result.Error())
		assert.Equal(t, dessertOf("paid"), result.Value)
		assert.Equal(t, 1, server.counts()["paid"])
	})
}

// If they don't come in time it is PROVIDER_NOT_READY, and the next read waits again without asking again. If FeatureHub
// rejects the request, it is PROVIDER_FATAL.
func TestAPlanChangedBeforeAnyFeaturesThatDoNotCome(t *testing.T) {
	for status, code := range map[int]openfeature.ErrorCode{
		http.StatusServiceUnavailable: openfeature.ProviderNotReadyCode, http.StatusForbidden: openfeature.ProviderFatalCode,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := newPlanServer(t, func(plan string) int {
				if plan == "paid" {
					return status
				}
				return http.StatusServiceUnavailable
			})
			config := New(server.URL, "default/env/key").ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(200 * time.Millisecond)
			require.Error(t, config.Init(onPlan("free")))
			for range 2 {
				started := time.Now()
				result := dessert(config, t, "paid")
				require.Error(t, result.Error())
				assert.Contains(t, result.Error().Error(), string(code))
				if status == http.StatusServiceUnavailable {
					assert.GreaterOrEqual(t, time.Since(started), 190*time.Millisecond)
				}
			}
			assert.Equal(t, 1, server.counts()["paid"])
		})
	}
}
