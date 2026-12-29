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
			config.PassiveRest(100 * time.Millisecond)
		}
		config.WithWaitForData(2 * time.Second)
		require.NoError(t, config.Init(onPlan("free")))
		time.Sleep(200 * time.Millisecond) // for the passive interval to pass
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		require.Error(t, config.Init(openfeature.NewEvaluationContext("orm", nil)))
		require.NoError(t, config.Init(onPlan("paid")))
		time.Sleep(100 * time.Millisecond) // for a needless request to arrive
		assert.Equal(t, map[string]int{"free": 1}, server.counts())
		assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
		assert.Equal(t, map[string]int{"free": 1, "paid": 1}, server.counts())
	})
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
	for _, host := range []string{"http://kwong:hunter2@bad host", "http://[::1?token=hunter2", "http://isaan/%zz?token=hunter2", "kwong:hunter2@isaan", "http://isaan:hunter2"} {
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
				config.WithWaitForData(100 * time.Millisecond)
				err := config.Init(openfeature.EvaluationContext{})
				config.Shutdown()
				require.Error(t, err)
				var out strings.Builder
				everythingIn(reflect.ValueOf(err), map[uintptr]bool{}, &out)
				assert.NotContains(t, out.String()+fmt.Sprintf("%+v %#v", err, err), "hunter2")
				assert.NotContains(t, log.String(), "hunter2")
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
			assert.NotContains(t, out.String()+fmt.Sprintf("%+v %#v", err, err), "hunter2")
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
