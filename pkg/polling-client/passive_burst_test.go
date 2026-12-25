package pollingclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Passive reads ask at most once an interval, however many there are at once and though the request fails: while a
// provider has no features every read asks, so a server that is down would otherwise be hammered.
func TestManyPassivePollsTogetherMakeOneRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	config := core.NewConfig(server.URL, "default/env/*key", nil).PassiveRest(time.Minute)
	config.Logger.SetOutput(io.Discard)
	client, err := NewPollingClient(config, core.NewClientFeatureHubRepository(config.Logger))
	require.NoError(t, err)
	defer client.Close()

	var reads sync.WaitGroup
	for range 50 {
		reads.Go(func() {
			for range 200 {
				_ = client.Poll()
			}
		})
	}
	reads.Wait()
	assert.Eventually(t, func() bool { return requests.Load() > 0 }, 2*time.Second, 5*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 1, requests.Load())
}
