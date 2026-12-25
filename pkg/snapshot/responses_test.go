package snapshot

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ interfaces.RequestReporter = (*Client)(nil)

// The protocol's superseded-rejection: a rejection of a context that has since changed is ignored, even if it has
// changed back to the same one, which is requested again.
func TestARejectionOfAnOldContextIsIgnored(t *testing.T) {
	for name, countries := range map[string][]string{"changed": {"au"}, "and back": {"au", "nz"}} {
		t.Run(name, func(t *testing.T) {
			server, _ := newServerProvider(t, serverFeatures(1))
			arrived, release := make(chan struct{}), make(chan struct{})
			recorder := &recordingServer{status: func(n int) int {
				if n != 2 {
					return 0
				}
				close(arrived)
				<-release
				return http.StatusForbidden
			}}
			ts := recorder.start(t, NewHandler(server))
			provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL + "/features", SendContext: true}, false, time.Hour)
			provider.WithWaitForData(3 * time.Second)
			require.NoError(t, provider.init(t, "ling", map[string]any{"country": "th"}))

			results := make(chan error, 3)
			go func() { results <- provider.init(t, "ling", map[string]any{"country": "nz"}) }()
			<-arrived
			for _, country := range countries {
				go func() { results <- provider.init(t, "ling", map[string]any{"country": country}) }()
				require.Eventually(t, func() bool {
					sent := provider.ContextAttributes()["country"]
					return len(sent) == 1 && sent[0] == country
				}, time.Second, time.Millisecond)
				time.Sleep(20 * time.Millisecond) // for the client to have been told
			}
			close(release)
			for range len(countries) + 1 {
				assert.NoError(t, <-results)
			}
			assert.False(t, provider.edge().Stopped())
			seen := recorder.seen()
			require.Len(t, seen, 3)
			assert.Contains(t, seen[2].url, "country="+countries[len(countries)-1])
		})
	}
}

// The snapshot protocol's snapshot-client-if-none-match: only the client's own is sent, however the application's is written.
func TestTheApplicationsIfNoneMatchIsNeverSent(t *testing.T) {
	server, _ := newServerProvider(t, serverFeatures(1))
	recorder := &recordingServer{}
	ts := recorder.start(t, NewHandler(server))
	provider := newSnapshotProvider(t, core.SnapshotOptions{URL: ts.URL, Headers: map[string]string{
		"if-none-match": `"chago"`, "IF-None-Match": "*", "X-Gateway": "kwong",
	}}, false, time.Hour)
	require.NoError(t, provider.init(t, "ling", nil))
	require.NoError(t, provider.edge().request(true))
	seen := recorder.seen()
	require.Len(t, seen, 2)
	assert.Empty(t, seen[0].header.Values("If-None-Match"))
	assert.Len(t, seen[1].header.Values("If-None-Match"), 1)
	assert.NotContains(t, seen[1].ifNoneMatch, "chago")
	assert.Equal(t, "kwong", seen[1].header.Get("X-Gateway"))
}

// The protocol's urls-in-logs: the URL's query, user and password are in no log line, error or event.
func TestTheSnapshotClientNeverLogsAURL(t *testing.T) {
	never := make(chan struct{})
	defer close(never)
	for name, answer := range map[string]http.HandlerFunc{
		"dropped": func(w http.ResponseWriter, _ *http.Request) {
			connection, _, _ := w.(http.Hijacker).Hijack()
			_ = connection.Close()
		},
		"redirected": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/?token=hunter2", http.StatusFound)
		},
		"status text": func(w http.ResponseWriter, r *http.Request) {
			connection, _, _ := w.(http.Hijacker).Hijack()
			_, _ = io.WriteString(connection, "HTTP/1.1 503 "+r.URL.String()+" hunter2\r\nContent-Type: text/hunter2\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = connection.Close()
		},
		"rejected":   func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "hunter2", 403) },
		"failed":     func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "hunter2", 500) },
		"unreadable": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hunter2") },
		"timed out":  func(w http.ResponseWriter, _ *http.Request) { <-never },
	} {
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(answer)
			provider := newSnapshotProvider(t, core.SnapshotOptions{
				URL:         "http://kwong:hunter2@" + ts.Listener.Addr().String() + "/snapshot?token=hunter2",
				SendContext: true, RequestTimeout: 50 * time.Millisecond,
			}, true, 0)
			var logged bytes.Buffer
			provider.Logger.SetOutput(&logged)
			provider.Logger.SetLevel(logrus.TraceLevel)
			provider.WithWaitForData(300 * time.Millisecond)
			start := time.Now()
			err := provider.init(t, "ling", map[string]any{"email": "hunter2"})
			require.Error(t, err)
			assert.Less(t, time.Since(start), 250*time.Millisecond, "with an interval of 0, Init fails with the only request")
			assert.NotContains(t, err.Error(), "hunter2")
			assert.NotContains(t, logged.String(), "hunter2")
			assert.Contains(t, logged.String(), "/snapshot", "the server is still named")
			if name == "status text" {
				assert.Contains(t, logged.String(), "503")
			}
			for len(provider.EventChannel()) > 0 {
				assert.NotContains(t, fmt.Sprint(<-provider.EventChannel()), "hunter2")
			}
		})
	}
	config := core.NewConfig("", "", nil)
	config.Snapshot = &core.SnapshotOptions{URL: "http://kwong:hunter2@bad host/"}
	config.ActiveRest(0)
	_, err := NewClient(config, core.NewClientFeatureHubRepository(config.Logger))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "hunter2")
}
