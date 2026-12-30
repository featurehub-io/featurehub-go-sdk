package pollingclient

import (
	"bytes"
	"encoding/json"
	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// headerRecorder is a FeatureHub polling endpoint that records each request's headers:
type headerRecorder struct {
	mu      sync.Mutex
	headers []http.Header
	maxAge  string // a Cache-Control header to answer with, if set
}

func (h *headerRecorder) start(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.headers = append(h.headers, r.Header.Clone())
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"lingorm"`)
		if h.maxAge != "" {
			w.Header().Set("Cache-Control", h.maxAge)
		}
		json.NewEncoder(w).Encode([]*models.FeatureEnvironmentCollection{{ID: "env", Features: []*models.FeatureState{
			{ID: "f1", Key: "ling", Type: models.TypeBoolean, Value: true, Version: 1}}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (h *headerRecorder) requests() []http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]http.Header(nil), h.headers...)
}

func TestPollSendsExtraHeadersButTheSDKsOwnWin(t *testing.T) {
	recorder := &headerRecorder{}
	srv := recorder.start(t)

	pb := newPollingBase(srv.URL+"/features?apiKey=test", time.Minute, 5*time.Second, func(_ []*models.FeatureEnvironmentCollection, _ string) {}, newTestLogger())
	pb.ExtraHeaders(map[string]string{"X-Gateway-Key": "kornaphat", "x-featurehub": "chago", "if-none-match": `"other"`})
	pb.AttributeHeader("userkey=orm")

	require.NoError(t, pb.Poll())
	require.NoError(t, pb.Poll())

	requests := recorder.requests()
	require.Len(t, requests, 2)
	for _, headers := range requests {
		assert.Equal(t, "kornaphat", headers.Get("X-Gateway-Key"))
		assert.Equal(t, "userkey=orm", headers.Get("x-featurehub"), "the context header wins")
	}
	assert.Empty(t, requests[0].Get("If-None-Match"), "an extra If-None-Match is never sent, in any case")
	assert.Equal(t, `"lingorm"`, requests[1].Get("If-None-Match"), "the SDK's own If-None-Match wins once it has an ETag")
}

func TestPollingClientSendsTheConfigHeadersWithEveryPoll(t *testing.T) {
	recorder := &headerRecorder{}
	srv := recorder.start(t)

	config := core.NewConfig(srv.URL, "default/env/key", nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	config.ActiveRest(50 * time.Millisecond)
	config.WithHeader("X-Gateway-Key", "sirilak")
	repo := core.NewClientFeatureHubRepository(config.Logger)
	require.NoError(t, config.SetRepository(repo))

	client, err := NewPollingClient(config, repo)
	require.NoError(t, err)
	client.Connect()
	t.Cleanup(client.Close)

	require.Eventually(t, func() bool { return len(recorder.requests()) >= 3 }, 5*time.Second, 10*time.Millisecond)
	for i, headers := range recorder.requests() {
		assert.Equal(t, "sirilak", headers.Get("X-Gateway-Key"), "poll %d", i+1)
	}
}

// pollInterval only comes from a 200 or 236 body, never from Cache-Control (featurehub_edge.polling.poll_interval):
func TestPollIntervalOnlyComesFromA200Or236Body(t *testing.T) {
	for status, applied := range map[int]bool{http.StatusOK: true, 236: true, http.StatusNotModified: false,
		http.StatusServiceUnavailable: false, http.StatusBadGateway: false, http.StatusTooManyRequests: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "max-age=7")
			w.WriteHeader(status)
			w.Write([]byte(`[{"id":"env","features":[],"pollInterval":30}]`))
		}))
		pb := newPollingBase(srv.URL+"/features?apiKey=test", time.Minute, 5*time.Second, func(_ []*models.FeatureEnvironmentCollection, _ string) {}, newTestLogger())
		pb.Poll() //nolint:errcheck // only the interval matters here
		srv.Close()

		want := time.Minute
		if applied {
			want = 30 * time.Second
		}
		assert.Equal(t, want, pb.Frequency(), "status %d", status)
	}
}

// pollingClientFor returns a polling client for srv with interval (active or passive):
func pollingClientFor(t *testing.T, srv *httptest.Server, active bool, interval time.Duration) (*FeatureHubPollingClient, *core.ClientFeatureHubRepository) {
	t.Helper()
	config := core.NewConfig(srv.URL, "default/env/key", nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	if active {
		config.ActiveRest(interval)
	} else {
		config.PassiveRest(interval)
	}
	repo := core.NewClientFeatureHubRepository(config.Logger)
	require.NoError(t, config.SetRepository(repo))
	client, err := NewPollingClient(config, repo)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client, repo
}

// a polling interval of 0 polls once and stops, deliberately, in both modes:
func TestAZeroIntervalPollsOnce(t *testing.T) {
	for _, active := range []bool{true, false} {
		recorder := &headerRecorder{maxAge: "max-age=1"} // nothing in the response starts polling again
		srv := recorder.start(t)
		client, repo := pollingClientFor(t, srv, active, 0)

		client.Connect()
		require.Eventually(t, repo.IsReady, 2*time.Second, 10*time.Millisecond)
		for range 20 {
			require.NoError(t, client.Poll()) // passive: as every read of a feature does
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(1200 * time.Millisecond)
		assert.Len(t, recorder.requests(), 1, "active %v", active)
		assert.False(t, client.Stopped(), "polling once is not a stop")
	}
}

func TestANegativeIntervalIsInvalid(t *testing.T) {
	for _, config := range []*core.Config{
		core.NewConfig("http://localhost", "default/env/key", nil).ActiveRest(-time.Second),
		core.NewConfig("http://localhost", "default/env/key", nil).PassiveRest(-time.Second),
	} {
		assert.ErrorContains(t, config.Validate(), "negative")
	}
	assert.NoError(t, core.NewConfig("http://localhost", "default/env/key", nil).PassiveRest(0).Validate())
}

// The protocol's poll_interval examples (with the real 5s minimum):
func TestPollIntervalExamples(t *testing.T) {
	lowered := limits.PollingInterval
	limits.PollingInterval = core.MinPollingInterval
	t.Cleanup(func() { limits.PollingInterval = lowered })

	for _, example := range []struct {
		body     string
		interval time.Duration
	}{
		{`[{"id":"a","pollInterval":30}]`, 30 * time.Second},
		{`[{"id":"a","pollInterval":120}]`, 120 * time.Second},
		{`[{"id":"a","pollInterval":45},{"id":"b","pollInterval":20},{"id":"c","pollInterval":null}]`, 20 * time.Second},
		{`[{"id":"a","pollInterval":3},{"id":"b","pollInterval":40}]`, 40 * time.Second},
		{`[{"id":"a","pollInterval":5}]`, 5 * time.Second},
		{`[{"id":"a","pollInterval":4},{"id":"b","pollInterval":5}]`, 5 * time.Second},
		{`[{"id":"a","pollInterval":"30"},{"id":"b","pollInterval":7.5}]`, time.Minute},
		{`[{"id":"a"}]`, time.Minute},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(example.body)) }))
		pb := newPollingBase(srv.URL+"/features?apiKey=test", time.Minute, 5*time.Second, func(_ []*models.FeatureEnvironmentCollection, _ string) {}, newTestLogger())
		pb.applyPollInterval([]*models.FeatureEnvironmentCollection{{PollInterval: 30.0}})
		require.NoError(t, pb.Poll())
		srv.Close()
		assert.Equal(t, example.interval, pb.Frequency(), example.body)
	}
}

// An extra x-featurehub is never sent, even when the SDK sends none itself (a client-evaluated key):
func TestAnExtraContextHeaderIsNeverSent(t *testing.T) {
	recorder := &headerRecorder{}
	srv := recorder.start(t)
	pb := newPollingBase(srv.URL+"/features?apiKey=test", time.Minute, 5*time.Second, func(_ []*models.FeatureEnvironmentCollection, _ string) {}, newTestLogger())
	pb.ExtraHeaders(map[string]string{"X-FeatureHub": "userkey=chago"})

	require.NoError(t, pb.Poll())

	assert.Empty(t, recorder.requests()[0].Get("x-featurehub"))
}
