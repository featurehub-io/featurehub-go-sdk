package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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

// heldPlanServer evaluates "dessert" for the plan it is sent. For the plans in held it sends nothing, or half of the answer, until
// they are released. It answers 304 whenever it is sent the plan's ETag.
type heldPlanServer struct {
	*httptest.Server
	held    string // the plan
	half    bool
	release chan struct{}

	mu    sync.Mutex
	plans []string // in the order they were asked for
}

func newHeldPlanServer(t *testing.T, held string, half bool) *heldPlanServer {
	server := &heldPlanServer{held: held, half: half, release: make(chan struct{})}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plan := r.URL.Query().Get("plan")
		if r.URL.Path == "/features" {
			plan, _, _ = strings.Cut(strings.TrimPrefix(r.Header.Get("x-featurehub"), "plan="), ",")
		}
		server.mu.Lock()
		server.plans = append(server.plans, plan)
		server.mu.Unlock()

		etag := `"` + plan + `"`
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		body := fmt.Sprintf(`[{"id":"1","key":"dessert","version":1,"type":"STRING","value":"%s"}]`, dessertOf(plan))
		if r.URL.Path == "/features" {
			body = fmt.Sprintf(`[{"id":"isaan","features":%s}]`, body)
		}
		if plan == server.held {
			if server.half {
				_, _ = w.Write([]byte(body[:len(body)/2]))
				w.(http.Flusher).Flush()
				body = body[len(body)/2:]
			}
			<-server.release // (whether or not the request has been cancelled)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(func() { server.letGo(); server.Close() })
	return server
}

func (s *heldPlanServer) letGo() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.release:
	default:
		close(s.release)
	}
}

func (s *heldPlanServer) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.plans)
}

// deafTransport can't cancel a request: it goes on waiting for the answer.
type deafTransport struct{ transport http.RoundTripper }

func (d deafTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return d.transport.RoundTrip(request.WithContext(context.WithoutCancel(request.Context())))
}

// The protocol's polling-request-never-answered: the request for Ling's plan free is never answered, or only half of it is. Their plan
// changes to paid, which is asked for at once, and free's answer, when it does come, changes nothing.
func TestAPollThatIsNeverAnswered(t *testing.T) {
	for name, test := range map[string]struct{ half, deaf bool }{
		"nothing": {}, "half": {half: true}, "nothing, and can't be cancelled": {deaf: true}, "half, and can't be cancelled": {half: true, deaf: true},
	} {
		t.Run(name, func(t *testing.T) {
			if test.deaf {
				original := http.DefaultTransport
				http.DefaultTransport = deafTransport{original}
				t.Cleanup(func() { http.DefaultTransport = original })
			}
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				server := newHeldPlanServer(t, "free", test.half)
				config := newConfig(server.URL)
				config.WithWaitForData(100 * time.Millisecond)
				require.Error(t, config.Init(onPlan("free")))
				config.WithWaitForData(2 * time.Second)

				start := time.Now()
				assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
				assert.Less(t, time.Since(start), time.Second)
				server.letGo()
				time.Sleep(50 * time.Millisecond)
				assert.Equal(t, dessertOf("paid"), dessert(config, t, "paid").Value)
				assert.Equal(t, []string{"free", "paid"}, server.asked())
			})
		})
	}
}

// Where there is a request timeout it covers the whole answer: one that stops half way ends when the timeout does, and polling goes on.
func TestHalfAnAnswerTimesOut(t *testing.T) {
	server := newHeldPlanServer(t, "free", true)
	config := NewSnapshot(core.SnapshotOptions{URL: server.URL + "/snapshot", SendContext: true, RequestTimeout: 50 * time.Millisecond}).ActiveRest(20 * time.Millisecond)
	t.Cleanup(config.Shutdown)
	go func() { _ = config.Init(onPlan("free")) }()
	require.Eventually(t, func() bool { return len(server.asked()) >= 3 }, 2*time.Second, 5*time.Millisecond)
	server.letGo()
	require.Eventually(t, func() bool { return dessert(config, t, "free").Value == dessertOf("free") }, 2*time.Second, 5*time.Millisecond)
}

// Ling's plan changes from free to paid and straight back. Free is asked for again, with no ETag (the server would answer 304), and its
// features are read: whether or not paid's request is answered (the protocol's changed_back).
func TestAPlanChangedStraightBack(t *testing.T) {
	for _, held := range []string{"", "paid"} {
		t.Run("held "+held, func(t *testing.T) {
			forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
				server := newHeldPlanServer(t, held, false)
				config := newConfig(server.URL)
				config.WithWaitForData(2 * time.Second)
				require.NoError(t, config.Init(onPlan("free")))
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				defer cancel()
				config.StringEvaluation(ctx, "dessert", "none", plan("paid"))
				start := time.Now()
				assert.Equal(t, dessertOf("free"), dessert(config, t, "free").Value)
				assert.Less(t, time.Since(start), time.Second)
				assert.Eventually(t, func() bool { return slices.Equal(server.asked(), []string{"free", "paid", "free"}) }, time.Second, time.Millisecond, server.asked())
			})
		})
	}
}

// Several reads for paid at once, which is never answered, all end about WaitForData after the first:
func TestReadsTogetherEndTogether(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newHeldPlanServer(t, "paid", true)
		config := newConfig(server.URL)
		config.WithWaitForData(300 * time.Millisecond)
		require.NoError(t, config.Init(onPlan("free")))
		start := time.Now()
		var reads sync.WaitGroup
		for range 8 {
			reads.Go(func() {
				assert.ErrorContains(t, dessert(config, t, "paid").Error(), string(openfeature.ProviderNotReadyCode))
			})
		}
		reads.Wait()
		assert.Less(t, time.Since(start), 600*time.Millisecond)
		assert.Equal(t, []string{"free", "paid"}, server.asked())
	})
}

// A read for paid is waiting when the connection is replaced with one for gold: it ends at once, without gold's value, and paid is not
// asked for again, also once passive polling's interval has passed (the protocol's overtaken).
func TestAnOvertakenReadEndsAtOnce(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newHeldPlanServer(t, "paid", false)
		config := newConfig(server.URL)
		config.WithWaitForData(3 * time.Second)
		require.NoError(t, config.Init(onPlan("free")))
		read := make(chan openfeature.StringResolutionDetail, 1)
		go func() { read <- dessert(config, t, "paid") }()
		require.Eventually(t, func() bool { return len(server.asked()) == 2 }, time.Second, time.Millisecond)
		if config.EdgeType() == models.EdgePassiveRest {
			config.PassiveRest(100 * time.Millisecond)
		} else {
			reconnect(config)
		}
		require.NoError(t, config.Init(onPlan("gold")))
		select {
		case detail := <-read:
			assert.Equal(t, "none", detail.Value)
			assert.ErrorContains(t, detail.Error(), string(openfeature.ProviderNotReadyCode))
		case <-time.After(20 * time.Millisecond):
			t.Error("the read for paid is still waiting")
		}
		time.Sleep(150 * time.Millisecond)
		assert.Equal(t, dessertOf("gold"), dessert(config, t, "gold").Value)
		asked := server.asked()
		assert.Equal(t, 1, strings.Count(strings.Join(asked, " "), "paid"), asked)
	})
}

// A value interceptor reads a flag for the user's other plan: no context's turn is held while it runs, so it gets the value.
func TestAnInterceptorReadsAnotherPlansFlag(t *testing.T) {
	forContextModes(t, func(t *testing.T, newConfig func(url string) *core.Config) {
		server := newHeldPlanServer(t, "", false)
		config := newConfig(server.URL)
		config.WithWaitForData(time.Second)
		var once sync.Once
		var paid string
		config.AddValueInterceptor(interfaces.NewInterceptor(func(context.Context, string, interfaces.FeatureRepository, *models.FeatureState) (interface{}, bool) {
			once.Do(func() { paid = "pending" })
			if paid == "pending" {
				paid = "asked"
				paid = dessert(config, t, "paid").Value
			}
			return nil, false
		}))
		require.NoError(t, config.Init(onPlan("free")))
		assert.Equal(t, dessertOf("gold"), dessert(config, t, "gold").Value)
		assert.Equal(t, dessertOf("paid"), paid)
	})
}
