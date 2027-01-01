package client

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/updater"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *planServer) total() int {
	total := 0
	for _, count := range s.counts() {
		total += count
	}
	return total
}

// The protocol's already-running, against a server that counts requests: initialising again makes none, though the passive
// polling interval has passed, and the next read with the user's changed plan makes one.
func TestInitialisingARunningProviderMakesNoRequest(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newPlanServer(t, nil)
		config := newConfig(server.URL)
		if config.EdgeType() == models.EdgePassiveRest {
			config.PassiveRest(400 * time.Millisecond)
		}
		config.WithWaitForData(2 * time.Second)
		require.NoError(t, config.Init(onPlan("free")))
		time.Sleep(500 * time.Millisecond) // for the passive interval to pass
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		require.NoError(t, config.Init(openfeature.NewTargetlessEvaluationContext(map[string]any{"plan": "paid"})))
		require.Error(t, config.Init(openfeature.NewEvaluationContext("orm", nil)))
		require.NoError(t, config.Init(onPlan("paid")))
		time.Sleep(100 * time.Millisecond) // for a needless request to arrive
		assert.Equal(t, map[string]int{"free": 1}, server.counts())
		assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
		time.Sleep(100 * time.Millisecond)
		assert.Equal(t, map[string]int{"free": 1, "paid": 1}, server.counts(), "exactly one request")
	})
}

// With passive polling, and the interval passed, the read after a plan change makes one request, never one for the old plan
// too. Many providers at once, each for its own one user, as a second request would be a matter of timing.
func TestAPlanChangeWithAPollDueMakesOneRequest(t *testing.T) {
	const interval = time.Second
	for name, newConfig := range map[string]func(url string) *core.Config{
		"polling": func(url string) *core.Config { return New(url, "default/env/key") },
		"snapshot": func(url string) *core.Config {
			return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			var all sync.WaitGroup
			for range 40 {
				server := newPlanServer(t, nil)
				config := newConfig(server.URL).PassiveRest(interval)
				t.Cleanup(config.Shutdown)
				config.WithWaitForData(5 * time.Second)
				require.NoError(t, config.Init(onPlan("free")))
				all.Go(func() {
					time.Sleep(interval + 100*time.Millisecond)
					assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
					time.Sleep(200 * time.Millisecond)
					assert.Equal(t, map[string]int{"free": 1, "paid": 1}, server.counts())
				})
			}
			all.Wait()
		})
	}
}

// ... nor with a client-evaluated key, or a snapshot that isn't sent the context, whatever context is given.
func TestInitialisingARunningClientEvaluatedProviderMakesNoRequest(t *testing.T) {
	for name, newConfig := range map[string]func(url string) *core.Config{
		"active polling":  func(url string) *core.Config { return New(url, "default/env/key*").ActiveRest(time.Hour) },
		"passive polling": func(url string) *core.Config { return New(url, "default/env/key*").PassiveRest(100 * time.Millisecond) },
		"polling once":    func(url string) *core.Config { return New(url, "default/env/key*").ActiveRest(0) },
		"passive snapshot": func(url string) *core.Config {
			return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot"}).PassiveRest(100 * time.Millisecond)
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := newPlanServer(t, nil)
			config := newConfig(server.URL)
			t.Cleanup(config.Shutdown)
			require.NoError(t, config.Init(openfeature.EvaluationContext{}))
			time.Sleep(150 * time.Millisecond) // for the passive interval to pass
			for _, given := range []openfeature.EvaluationContext{{}, onPlan("paid"), openfeature.NewEvaluationContext("orm", nil)} {
				require.NoError(t, config.Init(given))
			}
			time.Sleep(50 * time.Millisecond) // for a needless request to arrive
			assert.Equal(t, 1, server.total())
		})
	}
}

// The protocol's replaced-connection-carries-on: the plan changes while there is no connection, and the new one's first
// request, which has it, fails. The features held are the old plan's, so the provider isn't ready.
func TestAPlanChangedWithNoConnectionWhoseRequestFails(t *testing.T) {
	changes := map[string]func(t *testing.T, config *core.Config) openfeature.EvaluationContext{
		"by a read": func(t *testing.T, config *core.Config) openfeature.EvaluationContext {
			require.Error(t, dessert(config, t, "paid").Error())
			return openfeature.EvaluationContext{}
		},
		"by Init": func(*testing.T, *core.Config) openfeature.EvaluationContext { return onPlan("paid") },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			var down atomic.Bool
			server := newPlanServer(t, func(string) int {
				if down.Load() {
					return http.StatusServiceUnavailable
				}
				return http.StatusOK
			})
			config := New(server.URL, "default/env/key").ActiveRest(time.Hour)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(200 * time.Millisecond)
			require.NoError(t, config.Init(onPlan("free")))
			down.Store(true)
			config.PassiveRest(time.Hour)
			given := change(t, config)
			assert.Error(t, config.Init(given))
			assert.Equal(t, map[string]int{"free": 1, "paid": 1}, server.counts())
			assert.ErrorContains(t, dessert(config, t, "paid").Error(), string(openfeature.ProviderNotReadyCode))
		})
	}
}

// ... and if the user has not changed, the features held go on being served, whatever the answer to the new connection was:
func TestAFailedReconnectionLeavesTheFeaturesServed(t *testing.T) {
	const notAsked = 0 // the new connection's settings are not valid
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusForbidden, notAsked} {
		for _, key := range []string{"default/env/key", "default/env/key*client"} {
			t.Run(fmt.Sprint(status, " ", key), func(t *testing.T) {
				var down atomic.Bool
				server := newPlanServer(t, func(string) int {
					if down.Load() {
						return status
					}
					return http.StatusOK
				})
				config := New(server.URL, key).ActiveRest(time.Hour)
				t.Cleanup(config.Shutdown)
				config.WithWaitForData(500 * time.Millisecond)
				domain := t.Name()
				require.NoError(t, openfeature.SetNamedProviderWithContextAndWait(t.Context(), domain, config))
				client := openfeature.NewClient(domain)
				read := func() (string, error) { return client.StringValue(t.Context(), "dessert", "none", onPlan("free")) }
				held, err := read()
				require.NoError(t, err)
				before := server.total()

				down.Store(true)
				requests := 1
				config.PassiveRest(time.Hour)
				if status == notAsked {
					requests = 0
					config.PassiveRest(-time.Hour)
				}
				err = openfeature.SetNamedProviderWithContextAndWait(t.Context(), domain+" again", config)
				if status != http.StatusServiceUnavailable {
					var refused *openfeature.ProviderInitError
					require.ErrorAs(t, err, &refused)
					assert.Equal(t, openfeature.GeneralCode, refused.ErrorCode)
				}
				for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end) && !t.Failed(); time.Sleep(5 * time.Millisecond) {
					for _, name := range []string{domain, domain + " again"} {
						client = openfeature.NewClient(name)
						value, err := read()
						assert.NoError(t, err, name)
						assert.Equal(t, held, value, name)
					}
				}
				assert.Equal(t, before+requests, server.total())
			})
		}
	}
}

// everythingIn writes out a value with all it refers to, private fields included, as an error reporter can:
func everythingIn(value reflect.Value, seen map[uintptr]bool, out *strings.Builder) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() && !seen[value.Pointer()] {
			seen[value.Pointer()] = true
			everythingIn(value.Elem(), seen, out)
		}
	case reflect.Interface:
		if !value.IsNil() {
			everythingIn(value.Elem(), seen, out)
		}
	case reflect.Struct:
		for i := range value.NumField() {
			everythingIn(value.Field(i), seen, out)
		}
	case reflect.Slice, reflect.Array:
		for i := range value.Len() {
			everythingIn(value.Index(i), seen, out)
		}
	case reflect.Map:
		for entry := value.MapRange(); entry.Next(); {
			everythingIn(entry.Key(), seen, out)
			everythingIn(entry.Value(), seen, out)
		}
	case reflect.String:
		out.WriteString(value.String() + " ")
	}
}

// The protocol's stack-traces and urls-in-logs, for a host that is not a valid URL (Go's own error quotes all of it): neither
// the errors the application is given, written out in full, nor the log has the API key, or the URL's query or password.
func TestAHostThatIsNotAURLIsNotRepeated(t *testing.T) {
	for _, host := range []string{"http://kwong:hunter2@bad host", "http://[::1?token=hunter2", "http://isaan/%zz?token=hunter2", "kwong:hunter2@isaan", "http://isaan:hunter2",
		"isaan.example/?token=hunter2", "kwong:hunter2@isaan.example:8085/features?token=hunter2", "http://kwong:hunter2/features",
		"kwong:hunter2/path", "kwong:hunter2", "http://127.0.0.1:1/hunter2@isaan.example", "http:/kwong:hunter2@isaan.example", "http:kwong:hunter2@isaan.example",
		"kwong://hunter2/path", "//hunter2/path", "http://hunter2%40isaan.example/", "http://hunter2%C3%A9:1/", "http://hunter2%2Fx/", "hunter2%C3%A9/", "hunter2%2Fx/", "hunter2%40isaan.example/", "http://Hunter2%C3%A9/", "http://127.0.0.1:1/hunter2?word@isaan.example", "http://127.0.0.1:1/hunter2#word@isaan.example",
		"http://127.0.0.1:1/hunter2%40isaan.example", "http://127.0.0.1:1/hunter2?word%40isaan.example", "http://127.0.0.1:1/hunter2#word%40isaan.example"} {
		for name, newConfig := range map[string]func() *core.Config{
			"streaming":       func() *core.Config { return New(host, "default/env/hunter2*key") },
			"active polling":  func() *core.Config { return New(host, "default/env/hunter2").ActiveRest(time.Hour) },
			"passive polling": func() *core.Config { return New(host, "default/env/hunter2*key").PassiveRest(time.Hour) },
			"polling once":    func() *core.Config { return New(host, "default/env/hunter2").ActiveRest(0) },
			"snapshot":        func() *core.Config { return NewSnapshot(core.SnapshotOptions{URL: host}).ActiveRest(time.Hour) },
			"passive snapshot": func() *core.Config {
				return NewSnapshot(core.SnapshotOptions{URL: host, SendContext: true}).PassiveRest(0)
			},
		} {
			t.Run(name+" "+host, func(t *testing.T) {
				config := newConfig()
				log := &lockedBuffer{}
				config.Logger.SetOutput(log)
				config.Logger.SetLevel(logrus.TraceLevel)
				config.WithWaitForData(100 * time.Millisecond)
				err := config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"email": "hunter2"}))
				config.Shutdown()
				require.Error(t, err)
				for len(config.EventChannel()) > 0 {
					assert.NotContains(t, strings.ToLower(fmt.Sprintf("%+v", <-config.EventChannel())), "hunter2")
				}
				var out strings.Builder
				everythingIn(reflect.ValueOf(err), map[uintptr]bool{}, &out)
				assert.NotContains(t, strings.ToLower(out.String()+fmt.Sprintf("%+v %#v", err, err)), "hunter2")
				assert.NotContains(t, strings.ToLower(log.String()), "hunter2")
			})
		}
		t.Run("updater "+host, func(t *testing.T) {
			changes, err := NewFeatureUpdater(host, "default/env/hunter2")
			if err == nil {
				err = changes.Update(context.Background(), "dessert", updater.Lock(true)).Err
			}
			require.Error(t, err)
			var out strings.Builder
			everythingIn(reflect.ValueOf(err), map[uintptr]bool{}, &out)
			assert.NotContains(t, strings.ToLower(out.String()+fmt.Sprintf("%+v %#v", err, err)), "hunter2")
		})
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(text []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(text)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}
