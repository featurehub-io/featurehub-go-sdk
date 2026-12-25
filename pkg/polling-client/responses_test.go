package pollingclient

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ interfaces.RequestReporter = (*FeatureHubPollingClient)(nil)

// The protocol's superseded-rejection: a rejection, or a 236, for a context that has changed while it was in flight is
// ignored, and the new context's request is made, even if the context has changed back to the same one.
func TestAStopForAnOldContextIsIgnored(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, 236} {
		for name, contexts := range map[string][]string{"changed": {paidHeader}, "and back": {paidHeader, freeHeader}} {
			t.Run(fmt.Sprint(status, " ", name), func(t *testing.T) {
				var client *FeatureHubPollingClient
				server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
					if n > 1 {
						return false
					}
					for _, header := range contexts {
						client.ContextChange(header)
					}
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `[{"id":"env","features":[{"id":"f1","key":"dessert","version":1,"type":"STRING","value":"old"}]}]`)
					return true
				}}
				client, repo := pollingClientFor(t, server.start(t), true, time.Hour)
				client.polling.AttributeHeader(freeHeader)
				client.Connect()

				last := contexts[len(contexts)-1]
				assert.False(t, client.Stopped())
				assert.Equal(t, last, dessert(repo))
				assert.Equal(t, []string{freeHeader + " ", last + " "}, server.seen())
			})
		}
	}
}

// The protocol's stale-unreadable-body: a 236 whose body can't be read is an ordinary failure, and polling carries on.
func TestA236ThatCannotBeReadIsNotAStop(t *testing.T) {
	for name, body := range map[string]string{"empty": "", "cut off": `[{"id":"env","features":[`, "not JSON": "<html>"} {
		t.Run(name, func(t *testing.T) {
			server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
				w.WriteHeader(236)
				if n == 1 {
					_, _ = io.WriteString(w, body)
					return true
				}
				_, _ = io.WriteString(w, `[{"id":"env","features":[{"id":"f1","key":"dessert","version":1,"type":"STRING","value":"tofu"}]}]`)
				return true
			}}
			client, repo := pollingClientFor(t, server.start(t), true, 20*time.Millisecond)
			client.Connect()
			assert.False(t, client.Stopped())
			require.Eventually(t, client.Stopped, 2*time.Second, time.Millisecond)
			assert.Equal(t, "tofu", dessert(repo), "it stops with the features of a 236 it can read")
			assert.ErrorIs(t, client.StopReason(), errors.ErrServerRequestedStop)
			assert.Len(t, server.seen(), 2)
		})
	}
}

// Nothing is delivered, nor logged as a failure, once the client has been closed:
func TestAResponseAfterCloseIsNotDelivered(t *testing.T) {
	var client *FeatureHubPollingClient
	server := &contextServer{answer: func(int, http.ResponseWriter, *http.Request) bool {
		client.Close()
		return false
	}}
	client, repo := pollingClientFor(t, server.start(t), true, time.Hour)
	var logged bytes.Buffer
	client.logger.SetOutput(&logged)
	client.Connect()
	assert.False(t, repo.IsReady())
	assert.NotContains(t, logged.String(), "failed")
}

// Connect makes the first request, and doesn't wait for features after it: Init does, and can be cancelled.
func TestConnectDoesNotWaitForData(t *testing.T) {
	client, _ := newTestClient(true, &mockPollingService{frequency: time.Hour, pollErr: fmt.Errorf("refused")})
	wait := 2 * time.Second
	client.config.WaitForData = &wait
	start := time.Now()
	client.Connect()
	assert.Less(t, time.Since(start), time.Second)
	client.Close()
}

// RequestFailed is about the last request for the current context, until it is asked for again:
func TestRequestFailed(t *testing.T) {
	status := http.StatusServiceUnavailable
	release := make(chan struct{})
	server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
		if n == 1 {
			w.WriteHeader(status)
			return true
		}
		<-release
		return false
	}}
	client, repo := pollingClientFor(t, server.start(t), false, 0)
	client.polling.AttributeHeader(freeHeader)
	require.NoError(t, client.RequestFailed())
	client.Connect()
	require.EqualError(t, client.RequestFailed(), "HTTP 503: Service Unavailable")

	client.ContextChange(freeHeader)
	assert.NoError(t, client.RequestFailed(), "asked for again")
	close(release)
	require.Eventually(t, func() bool { return dessert(repo) == freeHeader }, time.Second, time.Millisecond)
	assert.NoError(t, client.RequestFailed())
}

// The protocol's urls-in-logs: neither a log line nor an error has the request's query, user, password or key.
func TestPollingNeverLogsAURL(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		connection, _, _ := w.(http.Hijacker).Hijack()
		_ = connection.Close()
	}))
	defer broken.Close()
	odd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, _, _ := w.(http.Hijacker).Hijack()
		_, _ = io.WriteString(connection, "HTTP/1.1 503 "+r.URL.String()+" hunter2\r\nContent-Type: text/hunter2\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		_ = connection.Close()
	}))
	defer odd.Close()
	answering := func(status int, body string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	for name, url := range map[string]string{
		"refused": "http://127.0.0.1:1", "dropped": broken.URL, "status text": odd.URL, "rejected": answering(403, "hunter2"), "failed": answering(500, "hunter2"),
		"unreadable": answering(200, "hunter2"), "wrong shape": answering(200, `"hunter2"`), "odd key": answering(200, `[{"id":"e","features":[{"id":"1","key":"http://x/?hunter2","version":1,"type":"hunter2","value":"hunter2"}]}]`),
	} {
		t.Run(name, func(t *testing.T) {
			config := core.NewConfig("http://kwong:hunter2@"+url[len("http://"):]+"/edge?token=hunter2", "default/env/hunter2", nil).ActiveRest(0)
			var logged bytes.Buffer
			config.Logger.SetOutput(&logged)
			config.Logger.SetLevel(logrus.TraceLevel)
			client, err := NewPollingClient(config, core.NewClientFeatureHubRepository(config.Logger))
			require.NoError(t, err)
			client.Connect()
			assert.NotEmpty(t, logged.String())
			assert.NotContains(t, logged.String(), "hunter2")
			if name == "status text" {
				assert.Contains(t, logged.String(), "503")
			}
			for _, reason := range []error{client.StopReason(), client.RequestFailed()} {
				if reason != nil {
					assert.NotContains(t, reason.Error(), "hunter2")
				}
			}
			client.Close()
		})
	}
}
