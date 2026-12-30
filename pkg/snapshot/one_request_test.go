package snapshot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Asking for the current context while its request is in flight waits for that request (the protocol's
// context_changed.same_context), and shares its failure: it doesn't make a request each.
func TestAskingForTheContextInFlightSharesAFailure(t *testing.T) {
	var requests atomic.Int32
	arrived, release := make(chan struct{}, 100), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		arrived <- struct{}{}
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := oneRequestClient(t, server.URL)

	client.ContextChange("")
	connected := make(chan struct{})
	go func() {
		client.Connect()
		close(connected)
	}()
	<-arrived
	for range 20 {
		client.ContextChange("")
	}
	close(release)
	<-connected
	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 1, requests.Load())

	client.ContextChange("")
	assert.Eventually(t, func() bool { return requests.Load() == 2 }, 2*time.Second, 5*time.Millisecond, "asked again after the failure")
}

// A read that gets in before Connect makes the first request: Connect doesn't make another.
func TestAReadBeforeConnectIsTheFirstRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `[{"id":"1","key":"tofu","version":1,"type":"BOOLEAN","value":true}]`)
	}))
	defer server.Close()
	client := oneRequestClient(t, server.URL)

	require.NoError(t, client.Poll())
	require.Eventually(t, client.repository.IsReady, 2*time.Second, time.Millisecond)
	client.Connect()
	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 1, requests.Load())
}

// Unless the context has changed since: then the read was for another context.
func TestAReadForAnotherContextBeforeConnectIsNotTheFirstRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `[{"id":"1","key":"tofu","version":1,"type":"BOOLEAN","value":true}]`)
	}))
	defer server.Close()
	client := oneRequestClient(t, server.URL)

	require.NoError(t, client.Poll())
	require.Eventually(t, client.repository.IsReady, 2*time.Second, time.Millisecond)
	client.ContextChange("userkey=orm")
	client.Connect()
	assert.Eventually(t, func() bool { return requests.Load() == 2 }, 2*time.Second, 5*time.Millisecond)
}

func oneRequestClient(t *testing.T, url string) *Client {
	config := core.NewConfig("", "", nil)
	config.Snapshot = &core.SnapshotOptions{URL: url, SendContext: true}
	config.PassiveRest(time.Minute)
	config.Logger.SetOutput(io.Discard)
	client, err := NewClient(config, core.NewClientFeatureHubRepository(config.Logger))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}
