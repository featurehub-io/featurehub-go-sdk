package pollingclient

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

// A context change and Connect, or a read and Connect, start with one request between them (the protocol's
// transport.one_connection), even when one has finished before the other gets going, and even if it failed.
func TestStartingMakesOneRequestWhicheverFinishesFirst(t *testing.T) {
	starts := map[string]func(*FeatureHubPollingClient){
		"context change": func(c *FeatureHubPollingClient) { c.ContextChange("userkey=ling") },
		"read":           func(c *FeatureHubPollingClient) { _ = c.Poll() },
	}
	for name, start := range starts {
		for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
			t.Run(name+" "+http.StatusText(status), func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `[{"id":"kohn-kaen","features":[{"id":"1","key":"tofu","version":1,"type":"BOOLEAN","value":true}]}]`)
				}))
				defer server.Close()
				config := core.NewConfig(server.URL, "default/env/key", nil).PassiveRest(time.Minute)
				config.Logger.SetOutput(io.Discard)
				client, err := NewPollingClient(config, core.NewClientFeatureHubRepository(config.Logger))
				require.NoError(t, err)
				defer client.Close()

				start(client)
				require.Eventually(t, func() bool { return !client.polling.AwaitingFirstPollResult() }, 2*time.Second, time.Millisecond)
				client.Connect()
				assert.EqualValues(t, 1, requests.Load())

				client.Connect()
				assert.EqualValues(t, 2, requests.Load(), "connecting again is a new request")
			})
		}
	}
}
