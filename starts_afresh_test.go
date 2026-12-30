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
				require.EqualValues(t, 1, told.Load())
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
				assert.EqualValues(t, 2, told.Load())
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
