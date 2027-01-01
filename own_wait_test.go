package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unansweredPlanServer is FeatureHub and a snapshot server in one. It answers for the plan asked for, except that it never does for paid, and
// takes goldAfter for gold:
type unansweredPlanServer struct {
	*httptest.Server
	mu        sync.Mutex
	plans     []string // in the order they were asked for
	cancelled chan struct{}
}

func newUnansweredPlanServer(t *testing.T, goldAfter time.Duration) *unansweredPlanServer {
	server := &unansweredPlanServer{cancelled: make(chan struct{}, 10)}
	closing := make(chan struct{})
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plan := ""
		for _, name := range []string{"free", "paid", "gold"} {
			if strings.Contains(r.Header.Get("x-featurehub"), "plan="+name) || r.URL.Query().Get("plan") == name {
				plan = name
			}
		}
		server.mu.Lock()
		server.plans = append(server.plans, plan)
		server.mu.Unlock()
		switch plan {
		case "paid":
			select {
			case <-r.Context().Done():
				server.cancelled <- struct{}{}
			case <-closing:
			}
			return
		case "gold":
			time.Sleep(goldAfter)
		}
		features := `[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"` + plan + `"}]`
		if r.URL.Path == "/features" {
			features = `[{"id":"isaan","features":` + features + `}]`
		}
		_, _ = w.Write([]byte(features))
	}))
	t.Cleanup(func() { close(closing); server.Close() })
	return server
}

func (s *unansweredPlanServer) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.plans...)
}

func plan(name string) openfeature.FlattenedContext {
	return openfeature.FlattenedContext{openfeature.TargetingKey: "ling", "plan": name}
}

// eachPlanProvider runs a test with each kind of provider that sends the context, for one user, Ling, on the free plan:
func eachPlanProvider(t *testing.T, goldAfter time.Duration, test func(t *testing.T, config *core.Config, server *unansweredPlanServer)) {
	for name, newConfig := range map[string]func(url string) *core.Config{
		"active":  func(url string) *core.Config { return New(url, "default/isaan/key").ActiveRest(time.Hour) },
		"passive": func(url string) *core.Config { return New(url, "default/isaan/key").PassiveRest(time.Hour) },
		"snapshot": func(url string) *core.Config {
			return NewSnapshot(core.SnapshotOptions{URL: url + "/snapshot", SendContext: true}).ActiveRest(time.Hour)
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := newUnansweredPlanServer(t, goldAfter)
			config := newConfig(server.URL)
			t.Cleanup(config.Shutdown)
			config.WithWaitForData(400 * time.Millisecond)
			require.NoError(t, config.Init(openfeature.NewEvaluationContext("ling", map[string]any{"plan": "free"})))
			test(t, config, server)
		})
	}
}

// The user's plan paid is never answered for, and is then changed to gold. Gold has a request and a full wait of its own, which its
// reads share (the protocol's asynchronous_resolution.own_wait).
func TestEachContextHasAWaitOfItsOwn(t *testing.T) {
	eachPlanProvider(t, 300*time.Millisecond, func(t *testing.T, config *core.Config, server *unansweredPlanServer) {
		type result struct {
			plan, value string
			err         error
			took        time.Duration
		}
		results := make(chan result, 4)
		read := func(name string) {
			start := time.Now()
			detail := config.StringEvaluation(context.Background(), "dessert", "none", plan(name))
			results <- result{name, detail.Value, detail.Error(), time.Since(start)}
		}
		go read("paid")
		time.Sleep(100 * time.Millisecond)
		go read("gold")
		go read("gold")
		time.Sleep(100 * time.Millisecond)
		go read("paid") // shares the first one's wait, so gold's isn't put off
		for range 4 {
			got := <-results
			if got.plan == "paid" {
				assert.Equal(t, "none", got.value)
				assert.ErrorContains(t, got.err, string(openfeature.ProviderNotReadyCode))
				assert.Less(t, got.took, 550*time.Millisecond)
			} else {
				assert.Equal(t, "gold", got.value)
				assert.NoError(t, got.err)
			}
		}
		assert.Equal(t, []string{"free", "paid", "gold"}, server.asked())
	})
}

// A read for paid gives up, and the plan is changed to gold: paid's request is cancelled, so that gold's doesn't wait for it (the
// protocol's changed_by_a_listener.in_flight).
func TestTheOlderContextsRequestIsCancelled(t *testing.T) {
	eachPlanProvider(t, 0, func(t *testing.T, config *core.Config, server *unansweredPlanServer) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		assert.Error(t, config.StringEvaluation(ctx, "dessert", "none", plan("paid")).Error())
		start := time.Now()
		assert.Equal(t, "gold", config.StringEvaluation(t.Context(), "dessert", "none", plan("gold")).Value)
		assert.Less(t, time.Since(start), 300*time.Millisecond)
		select {
		case <-server.cancelled:
		case <-time.After(time.Second):
			t.Error("the request for paid was not cancelled")
		}
		assert.Equal(t, []string{"free", "paid", "gold"}, server.asked())
	})
}

// A listener removes itself as it is told of something:
func TestAListenerMayRemoveItself(t *testing.T) {
	config := New("http://isaan.example", "default/isaan/key*client").ActiveRest(time.Hour)
	t.Cleanup(config.Shutdown)
	told := make(chan struct{}, 2)
	ready := make(chan struct{})
	var remove func()
	remove = config.AddConnectionEventListener(func(models.ConnectionEvent) {
		<-ready
		remove()
		told <- struct{}{}
	})
	close(ready)
	config.ReportStopped(assert.AnError, "stopped", nil)
	config.ReportStopped(errors.ErrServerRequestedStop, "stale", nil) // is queued behind it
	select {
	case <-told:
	case <-time.After(time.Second):
		t.Fatal("it is still waiting")
	}
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, told)
}
