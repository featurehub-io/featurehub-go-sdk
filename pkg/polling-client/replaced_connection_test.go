package pollingclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func providerFor(t *testing.T, url string) *core.Config {
	config := core.NewConfig(url, "default/env/key", func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		return NewPollingClient(config, repository)
	})
	config.Logger.SetOutput(io.Discard)
	t.Cleanup(config.Shutdown)
	return config
}

// The protocol's replaced-connection: a request is in flight when its connection is replaced by one in another mode, and is
// then answered, before or after the new one's.
func TestTheAnswerToAReplacedConnectionIsIgnored(t *testing.T) {
	for _, status := range []int{200, 403, 236} {
		for _, oldFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d, old first %t", status, oldFirst), func(t *testing.T) {
				arrived, releaseOld, releaseNew := make(chan struct{}, 10), make(chan struct{}), make(chan struct{})
				server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
					arrived <- struct{}{}
					if n > 1 {
						<-releaseNew
						return false
					}
					<-releaseOld
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `[{"id":"env","features":[{"id":"f1","key":"dessert","version":9,"type":"STRING","value":"old"}]}]`)
					return true
				}}
				provider := providerFor(t, server.start(t).URL).ActiveRest(time.Hour)
				user := openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})
				var both sync.WaitGroup
				defer both.Wait()
				both.Go(func() {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					_ = provider.InitWithContext(ctx, user)
				})
				<-arrived
				provider.PassiveRest(time.Hour)
				started := make(chan error, 1)
				both.Go(func() {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					started <- provider.InitWithContext(ctx, user)
				})
				<-arrived
				if oldFirst {
					close(releaseOld)
					time.Sleep(50 * time.Millisecond)
					close(releaseNew)
				} else {
					close(releaseNew)
				}
				require.NoError(t, <-started)
				if !oldFirst {
					close(releaseOld)
					time.Sleep(50 * time.Millisecond)
				}
				result := provider.StringEvaluation(t.Context(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "free"})
				assert.NoError(t, result.Error())
				assert.Equal(t, freeHeader, result.Value)
				assert.False(t, provider.ConnectionFailed())
				assert.False(t, provider.EnvironmentStale())
			})
		}
	}
}

// The protocol's first-request-has-context, with flags read all the while the first context, and then a change of the user's
// plan, is on its way: each makes one request, with its own context.
func TestReadsDuringAChangeOfContextMakeNoRequestOfTheirOwn(t *testing.T) {
	for _, interval := range []time.Duration{0, time.Hour} {
		for _, active := range []bool{true, false} {
			t.Run(fmt.Sprint(interval, " active ", active), func(t *testing.T) {
				server := &contextServer{answer: func(int, http.ResponseWriter, *http.Request) bool {
					time.Sleep(50 * time.Millisecond)
					return false
				}}
				provider := providerFor(t, server.start(t).URL)
				if active {
					provider.ActiveRest(interval)
				} else {
					provider.PassiveRest(interval)
				}
				var plan sync.Map
				plan.Store("plan", "free")
				done := make(chan struct{})
				var readers sync.WaitGroup
				for _, key := range []string{"dessert", "not-held"} {
					for range 4 {
						readers.Go(func() {
							for {
								select {
								case <-done:
									return
								default:
								}
								current, _ := plan.Load("plan")
								_ = provider.StringEvaluation(t.Context(), key, "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": current})
								time.Sleep(time.Millisecond)
							}
						})
					}
				}
				time.Sleep(10 * time.Millisecond)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				assert.NoError(t, provider.InitWithContext(ctx, openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
				assert.Equal(t, []string{freeHeader + " "}, server.seen())
				plan.Store("plan", "paid")
				time.Sleep(150 * time.Millisecond)
				close(done)
				readers.Wait()
				seen := server.seen()
				require.NotEmpty(t, seen)
				assert.Equal(t, freeHeader+" ", seen[0])
				assert.Equal(t, paidHeader+" ", seen[len(seen)-1])
				assert.LessOrEqual(t, len(seen), 4, "%v", seen) // a reader may have read the old plan just before it changed
			})
		}
	}
}

// The protocol's replaced-connection-carries-on: a provider that has features carries on with the connection that replaces
// its own, whose first request has its user's current context.
func TestAProviderCarriesOnWithItsNewConnection(t *testing.T) {
	const interval = 100 * time.Millisecond
	ling := map[string]any{openfeature.TargetingKey: "ling"}
	for name, test := range map[string]struct {
		key           string
		attributes    map[string]any // the user's, but for the plan
		between, then string         // the plan read between the two connections, and after the interval
	}{
		"read":                  {key: "default/env/key", attributes: ling, then: "free"},
		"plan changes":          {key: "default/env/key", attributes: ling, then: "paid"},
		"changed between":       {key: "default/env/key", attributes: ling, between: "paid", then: "paid"},
		"anonymous":             {key: "default/env/key", then: "free"},
		"anonymous, between":    {key: "default/env/key", between: "paid", then: "paid"},
		"client-evaluated read": {key: "default/env/key*", attributes: ling, then: "free"},
	} {
		t.Run(name, func(t *testing.T) {
			evaluated := func(plan string) openfeature.FlattenedContext {
				flat := openfeature.FlattenedContext{"plan": plan}
				for name, value := range test.attributes {
					flat[name] = value
				}
				return flat
			}
			header := func(plan string) string {
				switch {
				case test.key == "default/env/key*":
					return ""
				case test.attributes == nil:
					return "plan=" + plan
				}
				return "plan=" + plan + ",userkey=ling"
			}
			server := &contextServer{answer: func(_ int, w http.ResponseWriter, r *http.Request) bool {
				sha := models.ContextSHA(r.Header.Get("x-featurehub"))
				if r.URL.Query().Get("contextSha") != sha {
					t.Errorf("the contextSha is not its header's: %s", r.URL)
				}
				return false
			}}
			provider := providerFor(t, server.start(t).URL)
			provider.SDKKey = test.key
			provider.ActiveRest(time.Hour)
			provider.WithWaitForData(2 * time.Second)
			first := map[string]any{"plan": "free"}
			user, _ := test.attributes[openfeature.TargetingKey].(string)
			require.NoError(t, provider.Init(openfeature.NewEvaluationContext(user, first)))
			contexts := func() []string {
				var headers []string
				for _, request := range server.seen() {
					headers = append(headers, strings.TrimSpace(strings.TrimSuffix(request, `"tofu"`)))
				}
				return headers
			}
			read := func(plan string) openfeature.StringResolutionDetail {
				return provider.StringEvaluation(t.Context(), "dessert", "none", evaluated(plan))
			}
			require.Equal(t, header("free"), read("free").Value)
			require.Equal(t, []string{header("free")}, contexts())

			provider.PassiveRest(interval)
			current := "free"
			if test.between != "" {
				current = test.between
				_ = read(current)
			}
			// (an anonymous user's context may be left out: the provider still has it)
			again := openfeature.EvaluationContext{}
			if user != "" {
				again = openfeature.NewEvaluationContext(user, map[string]any{"plan": current})
			}
			require.NoError(t, provider.Init(again))
			require.Equal(t, []string{header("free"), header(current)}, contexts())
			assert.Equal(t, header(current), read(current).Value)

			time.Sleep(interval + 20*time.Millisecond)
			assert.Equal(t, header(test.then), read(test.then).Value)
			time.Sleep(interval / 2)
			assert.Equal(t, []string{header("free"), header(current), header(test.then)}, contexts(), "exactly one more")
		})
	}
}

// Initialising again after a first try failed, with nothing closed between: the connection it has carries on, with the
// context now given, and no other is made.
func TestInitialisingAgainAfterAFailureHasTheNewContext(t *testing.T) {
	for _, interval := range []time.Duration{0, time.Hour} {
		for _, active := range []bool{true, false} {
			for name, plan := range map[string]string{"same context": "free", "changed plan": "paid"} {
				t.Run(fmt.Sprint(name, " ", interval, " active ", active), func(t *testing.T) {
					server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
						if n == 1 {
							w.WriteHeader(http.StatusServiceUnavailable)
						}
						return n == 1
					}}
					connections := 0
					provider := core.NewConfig(server.start(t).URL, "default/env/key", func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
						connections++
						return NewPollingClient(config, repository)
					})
					provider.Logger.SetOutput(io.Discard)
					t.Cleanup(provider.Shutdown)
					if active {
						provider.ActiveRest(interval)
					} else {
						provider.PassiveRest(interval)
					}
					provider.WithWaitForData(100 * time.Millisecond)
					require.Error(t, provider.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
					provider.WithWaitForData(2 * time.Second)
					require.NoError(t, provider.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": plan})))
					want := "plan=" + plan + ",userkey=ling"
					result := provider.StringEvaluation(t.Context(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": plan})
					assert.Equal(t, want, result.Value)
					assert.Equal(t, []string{freeHeader + " ", want + " "}, server.seen())
					assert.Equal(t, 1, connections)
				})
			}
		}
	}
}

// earlyReader reads flags at each step of a change of context: before the client is told of it, and just after.
type earlyReader struct {
	*FeatureHubPollingClient
	read func()
}

func (e *earlyReader) ContextChange(header string) {
	e.read()
	e.FeatureHubPollingClient.ContextChange(header)
	e.read()
}

// The protocol's early-context-features: a flag read while the user's plan is changing, by when a passive poll is due, can't
// ask for the new context's features before the change does, nor be answered with them and have them asked for again.
func TestAReadCannotGetInBeforeAChangeOfContext(t *testing.T) {
	const interval = 100 * time.Millisecond
	server := &contextServer{}
	var client *earlyReader
	var provider *core.Config
	var reads sync.WaitGroup
	provider = core.NewConfig(server.start(t).URL, "default/env/key", func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		polling, err := NewPollingClient(config, repository)
		client = &earlyReader{FeatureHubPollingClient: polling, read: func() {}}
		return client, err
	})
	provider.Logger.SetOutput(io.Discard)
	t.Cleanup(provider.Shutdown)
	provider.PassiveRest(interval)
	provider.WithWaitForData(2 * time.Second)
	require.NoError(t, provider.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
	time.Sleep(interval + 10*time.Millisecond) // a poll is due

	paid := func() openfeature.StringResolutionDetail {
		return provider.StringEvaluation(t.Context(), "dessert", "none", openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": "paid"})
	}
	client.read = func() {
		for range 4 {
			reads.Go(func() { assert.Equal(t, paidHeader, paid().Value) })
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.Equal(t, paidHeader, paid().Value, "the wait for the change ends")
	reads.Wait()
	assert.Equal(t, []string{freeHeader + " ", paidHeader + " "}, server.seen(), "one request with paid")
}
