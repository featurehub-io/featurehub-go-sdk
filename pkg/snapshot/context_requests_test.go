package snapshot

import (
	"net/http"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The snapshot protocol's client-etag-context-change check, and the protocol's same-context-asked-again one: an
// interval of 0, so nothing is requested that isn't asked for.
func TestAContextChangeForgetsTheETag(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{status: func(n int) int {
		if n == 2 {
			return http.StatusServiceUnavailable
		}
		return 0
	}}
	ts := recorder.start(t, NewHandler(server))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", SendContext: true}, false, 0)
	seen := func(n int) {
		t.Helper()
		require.Eventually(t, func() bool { return len(recorder.seen()) == n }, 2*time.Second, time.Millisecond)
	}
	nz := map[string]any{"country": "nz"}
	require.NoError(t, provider.init(t, "ling", nz))
	seen(1)

	// the context asked for again, with its features held: nothing to do
	require.NoError(t, provider.init(t, "ling", nz))
	time.Sleep(50 * time.Millisecond)
	seen(1)

	provider.WithWaitForData(100 * time.Millisecond)
	assert.Error(t, provider.init(t, "ling", map[string]any{"country": "au"}), "its request fails")
	seen(2)
	time.Sleep(50 * time.Millisecond)
	seen(2)

	// back to the first context, whose features were the last fetched
	require.NoError(t, provider.init(t, "ling", nz))
	seen(3)
	assert.Empty(t, recorder.seen()[2].ifNoneMatch)
	assert.Equal(t, "green", provider.colour(map[string]any{openfeature.TargetingKey: "ling", "country": "nz"}))
}

// The failed context asked for again is requested again:
func TestAContextWhoseRequestFailedCanBeAskedForAgain(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{status: func(n int) int {
		if n == 2 {
			return http.StatusServiceUnavailable
		}
		return 0
	}}
	ts := recorder.start(t, NewHandler(server))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", SendContext: true}, false, 0)
	require.NoError(t, provider.init(t, "ling", map[string]any{"country": "nz"}))
	provider.WithWaitForData(time.Second)
	assert.Error(t, provider.init(t, "ling", map[string]any{"country": "au"}))
	require.NoError(t, provider.init(t, "ling", map[string]any{"country": "au"}))
	assert.Len(t, recorder.seen(), 3)
	assert.Equal(t, "blue", provider.colour(map[string]any{openfeature.TargetingKey: "ling", "country": "au"}))
}

// The protocol's bounded-waits check: a server that never answers, with no request timeout.
func TestASnapshotServerThatNeverAnswersHoldsNothingUp(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	handler := NewHandler(server)
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	hangFrom := func(n int) *snapshotProvider {
		requests := &recordingServer{}
		ts := requests.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(requests.seen()) >= n {
				select {
				case <-never:
				case <-r.Context().Done():
				}
				return
			}
			handler.ServeHTTP(w, r)
		}))
		provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features"}, false, time.Millisecond)
		provider.WithWaitForData(100 * time.Millisecond)
		return provider
	}

	start := time.Now()
	assert.Error(t, hangFrom(1).init(t, "ling", nil))
	assert.Less(t, time.Since(start), time.Second)

	provider := hangFrom(2)
	provider.WithWaitForData(2 * time.Second)
	require.NoError(t, provider.init(t, "ling", nil))
	time.Sleep(10 * time.Millisecond) // the features are stale, so a resolution refreshes them
	start = time.Now()
	for range 3 {
		assert.NotEqual(t, "none", provider.colour(map[string]any{openfeature.TargetingKey: "ling"}))
	}
	assert.Less(t, time.Since(start), time.Second)
}
