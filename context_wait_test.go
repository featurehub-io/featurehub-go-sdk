package client

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Go SDK is only used through its provider, so the protocol's single_context.used_directly (its
// direct-context-change-limit and direct-context-change-overtaken checks) doesn't apply as written. These check the
// same of what changes the context here: an Init that makes a new connection (or overtakes another), and a read.

// finishes is the result of a call that must end within a time:
func finishes(t *testing.T, within time.Duration, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(within):
		require.FailNow(t, "still waiting", "after %s", within)
		return nil
	}
}

// While the server answers a new context with 503, whatever changed the context waits no longer than its limit, and
// Shutdown ends the wait of one that has a long limit, or none.
func TestTheWaitForAChangedContextIsLimited(t *testing.T) {
	read := func(ctx context.Context, config *core.Config) error {
		return config.StringEvaluation(ctx, "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "paid"}).Error()
	}
	initAgain := func(ctx context.Context, config *core.Config) error {
		reconnect(config)
		return config.InitWithContext(ctx, onPlan("paid"))
	}

	for name, change := range map[string]func(context.Context, *core.Config) error{"read": read, "init": initAgain} {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				server := newPlanServer(t, func(plan string) int {
					if plan == "paid" {
						return http.StatusServiceUnavailable
					}
					return http.StatusOK
				})

				limited := newConfig(server.URL)
				limited.WithWaitForData(300 * time.Millisecond)
				require.NoError(t, limited.Init(onPlan("free")))
				assert.Error(t, finishes(t, 2*time.Second, inBackground(func() error { return change(t.Context(), limited) })))

				unlimited := newConfig(server.URL)
				require.NoError(t, unlimited.Init(onPlan("free")))
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
				assert.Error(t, finishes(t, 2*time.Second, inBackground(func() error { return change(ctx, unlimited) })))

				if unlimited.Timeout() == 0 {
					// (nothing asks again, so there is nothing to wait for: the protocol's waiting-zero-interval)
					err := finishes(t, time.Second, inBackground(func() error { return change(t.Context(), unlimited) }))
					assert.ErrorContains(t, err, "polling interval of 0")
					return
				}
				waiting := inBackground(func() error { return change(t.Context(), unlimited) })
				select {
				case err := <-waiting:
					require.FailNow(t, "finished without the features", "%v", err)
				case <-time.After(200 * time.Millisecond):
				}
				unlimited.Shutdown()
				err := finishes(t, time.Second, waiting)
				require.Error(t, err)
				if name == "init" {
					var closed *errors.ErrConfigClosed
					assert.ErrorAs(t, err, &closed)
				}
			})
		})
	}
}

// Active polling carries on after the wait has ended, and the features its next poll brings are used:
func TestFeaturesThatArriveAfterTheWaitAreUsed(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		if newConfig("http://localhost").Timeout() == 0 || newConfig("http://localhost").EdgeType() != models.EdgeActiveRest {
			t.Skip("only active polling asks again by itself")
		}
		var up atomic.Bool
		server := newPlanServer(t, func(plan string) int {
			if plan == "paid" && !up.Load() {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		})
		config := newConfig(server.URL).ActiveRest(outageInterval)
		config.WithWaitForData(300 * time.Millisecond)
		require.NoError(t, config.Init(onPlan("free")))
		require.Error(t, dessert(config, t, "paid").Error())
		up.Store(true)
		require.Eventually(t, func() bool { return server.counts()["paid"] >= 2 }, 2*outageInterval, 20*time.Millisecond)
		value := dessert(config, t, "paid")
		require.NoError(t, value.Error())
		assert.Equal(t, dessertOf("paid"), value.Value)
	})
}

// An Init for the free plan, overtaken by one for the paid one, doesn't finish when free's answer comes, but when paid's features are held,
// whether free's request was still in flight or had failed (and, polling actively, was waiting to be retried).
func TestAnOvertakenInitWaitsForTheNewestContext(t *testing.T) {
	for name, status := range map[string]int{"in flight": http.StatusOK, "failed": http.StatusServiceUnavailable} {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				freeAnswer, paidAnswer := make(chan struct{}), make(chan struct{})
				var freeAnswered atomic.Bool
				server := newPlanServer(t, func(plan string) int {
					switch plan {
					case "free":
						<-freeAnswer
						freeAnswered.Store(true)
						return status
					case "paid":
						<-paidAnswer
					}
					return http.StatusOK
				})
				config := newConfig(server.URL) // (no limit: a call left hanging would never finish)
				first := inBackground(func() error { return config.Init(onPlan("free")) })
				require.Eventually(t, func() bool { return server.counts()["free"] == 1 }, promptly, time.Millisecond)
				if status != http.StatusOK {
					close(freeAnswer)
					require.Eventually(t, freeAnswered.Load, promptly, time.Millisecond)
					time.Sleep(50 * time.Millisecond) // for the client to have read it
				}
				if status != http.StatusOK && config.Timeout() == 0 {
					assert.Error(t, finishes(t, time.Second, first), "nothing asks again, so it doesn't wait")
					close(paidAnswer)
					assert.NoError(t, finishes(t, 2*time.Second, inBackground(func() error { return config.Init(onPlan("paid")) })))
					return
				}
				second := inBackground(func() error { return config.Init(onPlan("paid")) })
				time.Sleep(50 * time.Millisecond) // for paid to be the active context
				if status == http.StatusOK {
					close(freeAnswer)
				}
				require.Eventually(t, func() bool { return server.counts()["paid"] == 1 }, promptly, time.Millisecond)

				select {
				case err := <-first:
					assert.Fail(t, "free's Init finished before paid's features", "%v", err)
				case err := <-second:
					assert.Fail(t, "paid's Init finished before its features", "%v", err)
				case <-time.After(200 * time.Millisecond):
				}
				close(paidAnswer)
				assert.NoError(t, finishes(t, 2*time.Second, first))
				assert.NoError(t, finishes(t, 2*time.Second, second))
				assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
			})
		})
	}
}

// The protocol's waiting-asks-again: while a resolution, or Init, waits for features whose request has failed, passive
// polling asks again once each interval, as nothing else would.
func TestPassivePollingAsksAgainWhileItIsWaitedFor(t *testing.T) {
	for name, change := range map[string]func(*core.Config) error{
		"read": func(config *core.Config) error { return dessert(config, t, "paid").Error() },
		"init": func(config *core.Config) error {
			reconnect(config)
			return config.Init(onPlan("paid"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				if newConfig("http://localhost").EdgeType() != models.EdgePassiveRest {
					t.Skip("active polling asks again by itself")
				}
				var failures atomic.Int32
				server := newPlanServer(t, func(plan string) int {
					if plan == "paid" && failures.Add(1) <= 2 {
						return http.StatusServiceUnavailable
					}
					return http.StatusOK
				})
				config := newConfig(server.URL).PassiveRest(200 * time.Millisecond)
				config.WithWaitForData(5 * time.Second)
				require.NoError(t, config.Init(onPlan("free")))
				start := time.Now()
				require.NoError(t, change(config))
				assert.GreaterOrEqual(t, time.Since(start), 400*time.Millisecond, "at most once an interval")
				assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
				assert.LessOrEqual(t, server.counts()["paid"], 4)
			})
		})
	}
}
