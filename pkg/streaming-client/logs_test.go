package streamingclient

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protocol's urls-in-logs: a stream's URL has the API key in it, and a server's answer may repeat it. Neither they, nor
// the address's query, user or password, are in any log line, error or event.
func TestStreamingNeverLogsTheURLOrTheServersText(t *testing.T) {
	stream := func(events string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, events)
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}
	for name, answer := range map[string]http.HandlerFunc{
		"rejected": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no such key: "+r.URL.String(), 404) },
		"failed":   func(w http.ResponseWriter, r *http.Request) { http.Error(w, "hunter2", 503) },
		// (errors-in-logs: the status's own text, and the Content-Type)
		"status text": func(w http.ResponseWriter, r *http.Request) {
			connection, _, _ := w.(http.Hijacker).Hijack()
			_, _ = io.WriteString(connection, "HTTP/1.1 503 "+r.URL.String()+" hunter2\r\nContent-Type: text/hunter2\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = connection.Close()
		},
		"not a stream, with status text": func(w http.ResponseWriter, r *http.Request) {
			connection, _, _ := w.(http.Hijacker).Hijack()
			_, _ = io.WriteString(connection, "HTTP/1.1 200 "+r.URL.String()+" hunter2\r\nContent-Type: text/hunter2\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = connection.Close()
		},
		"not a stream": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/hunter2")
		},
		"never answers": func(w http.ResponseWriter, r *http.Request) { time.Sleep(150 * time.Millisecond) },
		"dropped": func(w http.ResponseWriter, r *http.Request) {
			connection, _, _ := w.(http.Hijacker).Hijack()
			_ = connection.(*net.TCPConn).SetLinger(0)
			_ = connection.Close()
		},
		"failure event": stream("event: failure\ndata: \"hunter2\"\n\n"),
		"error event":   stream("event: error\ndata: \"hunter2\"\n\n"),
		"unreadable":    stream("event: features\ndata: hunter2\n\nevent: feature\ndata: \"hunter2\"\n\nevent: delete_feature\ndata: hunter2\n\nevent: config\ndata: hunter2\n\n"),
		"odd feature":   stream("event: feature\ndata: {\"id\":\"1\",\"key\":\"http://x/?hunter2\",\"type\":\"hunter2\",\"version\":1,\"value\":\"hunter2\"}\n\nevent: delete_feature\ndata: {\"id\":\"9\",\"key\":\"http://x/?hunter2\"}\n\nevent: features\ndata: [{\"id\":\"1\",\"key\":\"a\",\"type\":\"STRING\",\"version\":\"hunter2\"}]\n\n"),
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(answer)
			defer server.Close()
			config := core.NewConfig("http://kwong:hunter2@"+server.Listener.Addr().String()+"/edge?token=hunter2", "default/env/hunter2*", func(config *core.Config, repository interfaces.InternalRepository) (interfaces.EdgeClient, error) {
				return NewStreamingClient(config, repository)
			})
			logged := &lockedBuffer{}
			config.Logger.SetOutput(logged)
			config.Logger.SetLevel(logrus.TraceLevel)
			policy := core.DefaultReconnectPolicy()
			policy.StatusDelay, policy.NetworkErrorDelay, policy.MaxAttempts = time.Millisecond, time.Millisecond, 2
			config.WithReconnectPolicy(policy)
			config.WithSSEConnectTimeout(50 * time.Millisecond)
			config.WithWaitForData(400 * time.Millisecond)
			err := config.Init(openfeature.EvaluationContext{})
			time.Sleep(50 * time.Millisecond)
			assert.NotContains(t, fmt.Sprint(err), "hunter2")
			for len(config.EventChannel()) > 0 {
				event := <-config.EventChannel()
				assert.NotContains(t, fmt.Sprintf("%+v", event), "hunter2")
			}
			config.Shutdown()
			require.NotEmpty(t, logged.String())
			assert.NotContains(t, logged.String(), "hunter2")
			if name == "status text" {
				assert.Contains(t, logged.String(), "503")
			}
		})
	}
}
