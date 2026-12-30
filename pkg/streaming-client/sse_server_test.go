package streamingclient

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/require"
)

// sseServer records each connection's Last-Event-ID header and hands the connection to onConnect.
type sseServer struct {
	mu           sync.Mutex
	lastEventIDs []string
	headers      []http.Header
	urls         []string
	// status, if set, gives the HTTP status for each connection (numbered from 1). Connections given a status
	// other than 200 are answered with just that status, and onConnect is not called.
	status func(connection int) int
}

func (s *sseServer) connections() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lastEventIDs...)
}

// requestHeaders returns each connection's request headers:
func (s *sseServer) requestHeaders() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]http.Header(nil), s.headers...)
}

// requestURIs returns each connection's path and query:
func (s *sseServer) requestURIs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.urls...)
}

func (s *sseServer) start(t *testing.T, onConnect func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request)) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.lastEventIDs = append(s.lastEventIDs, r.Header.Get("Last-Event-ID"))
		s.headers = append(s.headers, r.Header.Clone())
		s.urls = append(s.urls, r.URL.RequestURI())
		connection := len(s.lastEventIDs)
		s.mu.Unlock()

		if s.status != nil {
			if status := s.status(connection); status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		f.Flush()

		onConnect(connection, w, f, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// newSSETestClient connects a real StreamingClient to serverURL. configure, if given, can change the config
// before the client is made. The client is closed when the test ends.
// boolFeature reads a BOOLEAN feature straight from the repository, or false if it is missing:
func boolFeature(repo *core.ClientFeatureHubRepository, key string) bool {
	_, _, value, err := repo.GetInternalBoolean(context.Background(), key)
	return err == nil && value
}

// recordFatalErrors watches config's provider events, and sends the message of the first PROVIDER_ERROR event
// (how a fatal error is reported) to called:
func recordFatalErrors(t *testing.T, config *core.Config, called chan string) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case event := <-config.EventChannel():
				if event.EventType == openfeature.ProviderError {
					select {
					case called <- event.Message:
					default:
					}
				}
			case <-done:
				return
			}
		}
	}()
}

func newSSETestClient(t *testing.T, serverURL string, configure func(config *core.Config)) (*StreamingClient, *core.ClientFeatureHubRepository) {
	t.Helper()
	config := core.NewConfig(serverURL, "default/env/*key", nil)
	config.Logger.SetOutput(new(bytes.Buffer))
	if configure != nil {
		configure(config)
	}

	repo := core.NewClientFeatureHubRepository(config.Logger)
	require.NoError(t, config.SetRepository(repo))

	client, err := NewStreamingClient(config, repo)
	require.NoError(t, err)
	client.Connect()
	t.Cleanup(client.Close)

	return client, repo
}
