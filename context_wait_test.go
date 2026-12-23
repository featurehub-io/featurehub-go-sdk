package client

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Go SDK is only used through its provider, so the protocol's single_context.used_directly (its
// direct-context-change-limit and direct-context-change-overtaken checks) doesn't apply as written. These check the
// same of what changes the context here: another Init, and a read with another context.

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
		return config.StringEvaluation(ctx, "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "orm"}).Error()
	}
	initAgain := func(ctx context.Context, config *core.Config) error { return config.InitWithContext(ctx, user("orm")) }

	for name, change := range map[string]func(context.Context, *core.Config) error{"read": read, "init": initAgain} {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				server := newUserServer(t, func(user string) int {
					if user == "orm" {
						return http.StatusServiceUnavailable
					}
					return http.StatusOK
				})

				limited := newConfig(server.URL)
				limited.WithWaitForData(300 * time.Millisecond)
				require.NoError(t, limited.Init(user("ling")))
				assert.Error(t, finishes(t, 2*time.Second, inBackground(func() error { return change(t.Context(), limited) })))

				unlimited := newConfig(server.URL)
				require.NoError(t, unlimited.Init(user("ling")))
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
				assert.Error(t, finishes(t, 2*time.Second, inBackground(func() error { return change(ctx, unlimited) })))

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
		server := newUserServer(t, func(user string) int {
			if user == "orm" && !up.Load() {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		})
		config := newConfig(server.URL).ActiveRest(outageInterval)
		config.WithWaitForData(300 * time.Millisecond)
		require.NoError(t, config.Init(user("ling")))
		require.Error(t, config.Init(user("orm")))
		up.Store(true)
		require.Eventually(t, func() bool { return server.counts()["orm"] >= 2 }, 2*outageInterval, 20*time.Millisecond)
		value := dessert(config, t, "orm")
		require.NoError(t, value.Error())
		assert.Equal(t, dessertOf("orm"), value.Value)
	})
}

// An Init for ling, overtaken by one for orm, doesn't finish when ling's answer comes, but when orm's features are held,
// whether ling's request was still in flight or had failed (and, polling actively, was waiting to be retried).
func TestAnOvertakenInitWaitsForTheNewestContext(t *testing.T) {
	for name, status := range map[string]int{"in flight": http.StatusOK, "failed": http.StatusServiceUnavailable} {
		t.Run(name, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				lingAnswer, ormAnswer := make(chan struct{}), make(chan struct{})
				var lingAnswered atomic.Bool
				server := newUserServer(t, func(user string) int {
					switch user {
					case "ling":
						<-lingAnswer
						lingAnswered.Store(true)
						return status
					case "orm":
						<-ormAnswer
					}
					return http.StatusOK
				})
				config := newConfig(server.URL) // (no limit: a call left hanging would never finish)
				require.NoError(t, config.Init(user("fiona")))

				first := inBackground(func() error { return config.Init(user("ling")) })
				require.Eventually(t, func() bool { return server.counts()["ling"] == 1 }, promptly, time.Millisecond)
				if status != http.StatusOK {
					close(lingAnswer)
					require.Eventually(t, lingAnswered.Load, promptly, time.Millisecond)
					time.Sleep(50 * time.Millisecond) // for the client to have read it
				}
				second := inBackground(func() error { return config.Init(user("orm")) })
				time.Sleep(50 * time.Millisecond) // for orm to be the active context
				if status == http.StatusOK {
					close(lingAnswer)
				}
				require.Eventually(t, func() bool { return server.counts()["orm"] == 1 }, promptly, time.Millisecond)

				select {
				case err := <-first:
					assert.Fail(t, "ling's Init finished before orm's features", "%v", err)
				case err := <-second:
					assert.Fail(t, "orm's Init finished before its features", "%v", err)
				case <-time.After(200 * time.Millisecond):
				}
				close(ormAnswer)
				assert.NoError(t, finishes(t, 2*time.Second, first))
				assert.NoError(t, finishes(t, 2*time.Second, second))
				assert.Equal(t, dessertOf("orm"), dessert(config, t, "orm").Value)
			})
		})
	}
}
