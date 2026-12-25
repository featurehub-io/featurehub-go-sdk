package pollingclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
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
