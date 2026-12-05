package snapshot

import (
	"bytes"
	"context"
	goerrors "errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/interfaces"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// request is what the snapshot server saw of one request:
type request struct {
	url         string
	ifNoneMatch string
	header      http.Header
}

// recordingServer serves a snapshot handler, recording the requests. status, if it returns non-zero, answers a
// request (by number, from 1) with that status instead; slow, if it returns true, delays it:
type recordingServer struct {
	mu       sync.Mutex
	requests []request
	status   func(n int) int
	slow     func(r *http.Request) bool
}

func (s *recordingServer) start(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, request{url: r.URL.String(), ifNoneMatch: r.Header.Get("If-None-Match"), header: r.Header.Clone()})
		n := len(s.requests)
		s.mu.Unlock()
		if s.slow != nil && s.slow(r) {
			time.Sleep(300 * time.Millisecond)
		}
		if s.status != nil {
			if status := s.status(n); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (s *recordingServer) seen() []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]request(nil), s.requests...)
}

// snapshotProvider is a provider getting its features from url, with the client it makes:
type snapshotProvider struct {
	*core.Config
	mu     sync.Mutex
	client *Client
}

func newSnapshotProvider(t *testing.T, options core.SnapshotOptions, active bool, interval time.Duration) *snapshotProvider {
	t.Helper()
	p := &snapshotProvider{}
	p.Config = core.NewConfig("", "", func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		client, err := NewClient(config, repository)
		p.mu.Lock()
		p.client = client
		p.mu.Unlock()
		return client, err
	})
	p.Config.Logger.SetOutput(new(bytes.Buffer))
	p.Config.Snapshot = &options
	if active {
		p.Config.ActiveRest(interval)
	} else {
		p.Config.PassiveRest(interval)
	}
	t.Cleanup(p.Config.Shutdown)
	return p
}

func (p *snapshotProvider) edge() *Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client
}

func (p *snapshotProvider) init(t *testing.T, targetingKey string, attributes map[string]any) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return p.InitWithContext(ctx, openfeature.NewEvaluationContext(targetingKey, attributes))
}

func (p *snapshotProvider) colour(contextAttributes map[string]any) string {
	return p.StringEvaluation(context.Background(), "colour", "none", contextAttributes).Value
}

func TestSnapshotRoundTripEvaluatedLocally(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{}
	ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))

	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", Headers: map[string]string{"X-Gateway-Key": "kwong"}}, true, time.Hour)
	require.NoError(t, provider.init(t, "lingling", map[string]any{"country": "nz"}))

	serverSHA, _ := server.FeaturesSHA()
	clientSHA, _ := provider.FeaturesSHA()
	assert.Equal(t, serverSHA, clientSHA, "the client's repository SHA equals the server's")

	// without SendContext no context is sent, and the strategies are evaluated here
	seen := recorder.seen()
	require.Len(t, seen, 1)
	assert.Equal(t, "/features", seen[0].url)
	assert.Equal(t, "kwong", seen[0].header.Get("X-Gateway-Key"))
	assert.Equal(t, "application/json", seen[0].header.Get("Accept"))
	assert.Equal(t, "green", provider.colour(map[string]any{"country": "nz"}))
	assert.Equal(t, "blue", provider.colour(map[string]any{"country": "au"}))
}

func TestSnapshotRequestURLWithContext(t *testing.T) {
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: "https://my.app/api/features?app=web&country=replaced", SendContext: true}, true, time.Hour)
	provider.EdgeProvider = func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
		client, err := NewClient(config, repository)
		provider.mu.Lock()
		provider.client = client
		provider.mu.Unlock()
		// never connected: the test only looks at the URL
		repository.ProcessFeatures(nil)
		return &unconnected{client}, err
	}
	require.NoError(t, provider.init(t, "fred", map[string]any{"country": "nz", "tags": []string{"a", "b"}}))

	assert.Equal(t, "https://my.app/api/features?app=web&userkey=fred&country=nz&tags=a&tags=b", provider.edge().RequestURL(),
		"the URL's parameters, then the context (userkey first), replacing a parameter of the same name")
}

// unconnected is a client whose Connect does nothing:
type unconnected struct{ *Client }

func (u *unconnected) Connect() {}

func TestSnapshotSendsTheContextAndFollowsAContextChange(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{}
	ts := recorder.start(t, NewHandler(server))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", SendContext: true}, true, time.Hour)

	require.NoError(t, provider.init(t, "lingling", map[string]any{"country": "nz"}))
	lingling := openfeature.FlattenedContext{openfeature.TargetingKey: "lingling", "country": "nz"}
	result := provider.StringEvaluation(context.Background(), "colour", "none", lingling)
	assert.Equal(t, "green", result.Value, "the server evaluated it for the context sent")
	assert.Equal(t, openfeature.TargetingMatchReason, result.Reason)
	assert.Equal(t, "nz", result.Variant, "the server's v is the variant")

	// a forced request for the same URL sends the ETag, and gets a 304
	require.NoError(t, provider.edge().request(true))
	seen := recorder.seen()
	require.Len(t, seen, 2)
	assert.Empty(t, seen[0].ifNoneMatch)
	assert.NotEmpty(t, seen[1].ifNoneMatch)

	// a new context is fetched straight away, without the old URL's ETag
	require.NoError(t, provider.init(t, "orm", map[string]any{"country": "au"}))
	require.Eventually(t, func() bool { return len(recorder.seen()) == 3 }, 2*time.Second, 10*time.Millisecond)
	assert.Empty(t, recorder.seen()[2].ifNoneMatch, "the first request for a new context carries no If-None-Match")
	assert.Contains(t, recorder.seen()[2].url, "country=au")
	assert.Eventually(t, func() bool {
		orm := openfeature.FlattenedContext{openfeature.TargetingKey: "orm", "country": "au"}
		return provider.StringEvaluation(context.Background(), "colour", "none", orm).Value == "blue"
	}, 2*time.Second, 10*time.Millisecond)
}

func TestSnapshotDiscardsAResponseForAnOldContext(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{slow: func(r *http.Request) bool { return r.URL.Query().Get("slow") == "yes" }}
	ts := recorder.start(t, NewHandler(server))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", SendContext: true}, true, time.Hour)

	require.NoError(t, provider.init(t, "ling", map[string]any{"country": "au"}))
	lingAU := map[string]any{openfeature.TargetingKey: "ling", "country": "au"}
	assert.Equal(t, "blue", provider.colour(lingAU))

	// a slow request for nz, and while it waits, the context goes back to au
	require.NoError(t, provider.init(t, "ling", map[string]any{"country": "nz", "slow": "yes"}))
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, provider.init(t, "ling", map[string]any{"country": "au"}))
	require.Eventually(t, func() bool { return len(recorder.seen()) == 3 }, 2*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)

	assert.Equal(t, "blue", provider.colour(lingAU), "nz's features arrived after the context changed, so were not loaded")
}

func TestSnapshotRejectionStopsTheClient(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{status: func(int) int { return http.StatusUnauthorized }}
	ts := recorder.start(t, NewHandler(server))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, 50*time.Millisecond)

	err := provider.init(t, "", nil)

	var initErr *openfeature.ProviderInitError
	require.True(t, goerrors.As(err, &initErr))
	assert.Equal(t, openfeature.ProviderFatalCode, initErr.ErrorCode)
	assert.ErrorIs(t, err, errors.ErrKeyRejected)
	assert.True(t, provider.edge().Stopped())
	event := <-provider.EventChannel()
	assert.Equal(t, openfeature.ProviderError, event.EventType)
	assert.Equal(t, openfeature.ProviderFatalCode, event.ErrorCode)

	time.Sleep(200 * time.Millisecond)
	assert.Len(t, recorder.seen(), 1, "no further requests are made")
}

func TestSnapshotRetriesAfterAServerError(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{status: func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}}
	ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, 100*time.Millisecond)

	// Init waits while the first request fails and the next poll succeeds
	require.NoError(t, provider.init(t, "", nil))
	assert.Len(t, recorder.seen(), 2)
	assert.Equal(t, "blue", provider.colour(nil))
}

func TestSnapshotPollsEveryInterval(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{}
	ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, 250*time.Millisecond)

	start := time.Now()
	require.NoError(t, provider.init(t, "", nil))
	time.Sleep(875*time.Millisecond - time.Since(start))

	assert.Len(t, recorder.seen(), 4, "the first request and one every interval")
	provider.Shutdown()
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, recorder.seen(), 4, "a closed client stops polling")
}

// a poll interval of 0 polls once and stops, deliberately, in both modes:
func TestSnapshotZeroIntervalPollsOnce(t *testing.T) {
	for _, active := range []bool{true, false} {
		server, _ := newServerProvider(t, serverFeatures(1))
		recorder := &recordingServer{}
		ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))
		provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, active, 0)

		require.NoError(t, provider.init(t, "", nil))
		for range 20 {
			assert.Equal(t, "blue", provider.colour(nil)) // passive: every read would refresh a stale snapshot
			time.Sleep(10 * time.Millisecond)
		}
		assert.Len(t, recorder.seen(), 1, "active %v", active)
		provider.Shutdown()
	}
}

func TestSnapshotPassiveRefreshesOnlyWhenStale(t *testing.T) {
	server, repository := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{}
	ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, false, 200*time.Millisecond)

	require.NoError(t, provider.init(t, "", nil))
	assert.Equal(t, "blue", provider.colour(nil)) // a read while fresh makes no request
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, recorder.seen(), 1, "passive mode makes no requests of its own")

	// the server's features change; the next read finds the snapshot stale and refreshes it
	updated := serverFeatures(2)[0]
	updated.Value = "red"
	repository.ProcessFeature(updated)
	provider.colour(nil)
	require.Eventually(t, func() bool { return len(recorder.seen()) == 2 }, 2*time.Second, 10*time.Millisecond)
	assert.Eventually(t, func() bool { return provider.colour(map[string]any{"country": "au"}) == "red" }, 2*time.Second, 10*time.Millisecond)
	assert.NotEmpty(t, recorder.seen()[1].ifNoneMatch)
}

func TestSnapshotNotModifiedLeavesTheFeatures(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{}
	ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, time.Hour)
	require.NoError(t, provider.init(t, "", nil))
	before, _ := provider.FeaturesSHA()

	require.NoError(t, provider.edge().request(true))

	after, _ := provider.FeaturesSHA()
	assert.Equal(t, before, after)
	assert.Len(t, recorder.seen(), 2)
	assertNoProviderEvent(t, provider.Config)
}

func assertNoProviderEvent(t *testing.T, config *core.Config) {
	t.Helper()
	select {
	case event := <-config.EventChannel():
		t.Fatalf("unexpected event %s", event.EventType)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestNewClientNeedsAValidURL(t *testing.T) {
	config := core.NewConfig("", "", nil)
	config.Snapshot = &core.SnapshotOptions{URL: "not a url"}
	config.ActiveRest(time.Second)
	_, err := NewClient(config, core.NewClientFeatureHubRepository(config.Logger))
	assert.Error(t, err)

	_, err = NewClient(core.NewConfig("http://localhost", "default/env/key*", nil), nil)
	assert.Error(t, err, "a config without snapshot options")
}

func TestSnapshot429IsRetriedButOther4xxStop(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{status: func(n int) int {
		if n == 1 {
			return http.StatusTooManyRequests // your own server may rate-limit
		}
		return 0
	}}
	ts := recorder.start(t, NewHandler(server, WithStrategiesWithoutContext()))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, 100*time.Millisecond)
	require.NoError(t, provider.init(t, "", nil))
	assert.Len(t, recorder.seen(), 2)

	timeout := &recordingServer{status: func(int) int { return http.StatusRequestTimeout }}
	ts = timeout.start(t, NewHandler(server, WithStrategiesWithoutContext()))
	rejected := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, 100*time.Millisecond)
	err := rejected.init(t, "", nil)
	assert.ErrorIs(t, err, errors.ErrKeyRejected, "a 408 is permanent")
}

// With neither an ETag header nor a sha in the body, the client stores no ETag and sends no If-None-Match:
func TestTheClientSendsNoIfNoneMatchWithoutAnETagOrSHA(t *testing.T) {
	recorder := &recordingServer{}
	ts := recorder.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"id":"id-fiona","key":"fiona","version":1,"type":"BOOLEAN","value":true}]`))
	}))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, true, time.Hour)
	require.NoError(t, provider.init(t, "", nil))

	require.NoError(t, provider.edge().request(true))
	seen := recorder.seen()
	require.Len(t, seen, 2)
	assert.Empty(t, seen[1].ifNoneMatch, "nothing to validate with")
}
