package client

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/updater"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requestURLs is an unchanged copy of the protocol's specs/fixtures/request_urls.json (featurehub-sdk-docs): the exact
// URL of every request, the same for every FeatureHub SDK so that they share a CDN's cache.
//
//go:embed testdata/request_urls.json
var requestURLs []byte

// The protocol's request-urls.fixture check, comparing the URL built for every entry, and the request target a real server gets. (There is
// no browser_stream in Go, and no streaming with a server-evaluated key.)
func TestTheRequestURLsOfTheFixture(t *testing.T) {
	const edge, app = "https://edge.example.com", "https://my.app"
	var fixture struct {
		Edge []struct {
			Name       string
			Host       string
			APIKeys    []string `json:"api_keys"`
			Context    map[string][]string
			Header     *string `json:"x_featurehub"`
			Poll       string
			Stream     string
			FeatureKey string `json:"feature_key"`
			Update     string
		}
		Snapshot []struct {
			Name    string
			URL     string
			Context map[string][]string
			Request string
		}
	}
	require.NoError(t, json.Unmarshal(requestURLs, &fixture))
	require.NotEmpty(t, fixture.Edge)
	require.NotEmpty(t, fixture.Snapshot)

	const features = `[{"id":"1","key":"pastry","version":1,"type":"STRING","value":"kwong"}]`
	server, requests := newRecordingEdge(t, `[{"id":"ling","features":`+features+`}]`, features)
	initWith := func(t *testing.T, config *core.Config, values map[string][]string) {
		attributes := map[string]any{}
		for name, value := range values {
			attributes[name] = value
		}
		config.Logger.SetOutput(io.Discard)
		t.Cleanup(config.Shutdown)
		config.WithWaitForData(2 * time.Second)
		require.NoError(t, config.Init(openfeature.NewTargetlessEvaluationContext(attributes)))
	}

	for _, entry := range fixture.Edge {
		t.Run("edge/"+entry.Name, func(t *testing.T) {
			built := New(entry.Host, entry.APIKeys[0])
			for _, key := range entry.APIKeys[1:] {
				built.WithSDKKey(key)
			}
			beforeContextSha, _, _ := strings.Cut(entry.Poll, "&contextSha=")
			assert.Equal(t, beforeContextSha, built.PollingFeaturesURL())
			if entry.Stream != "" && built.ClientEvaluated() {
				assert.Equal(t, entry.Stream, built.FeaturesURL())
			}
			if entry.Update != "" {
				update, err := NewFeatureUpdater(entry.Host, entry.APIKeys[0])
				require.NoError(t, err)
				assert.Equal(t, entry.Update, update.URL(entry.FeatureKey))
			}
			if !strings.HasPrefix(entry.Host, edge) {
				return // (it is about the server's name, which the test server can't have)
			}

			host := strings.Replace(entry.Host, edge, server.URL, 1)
			polling := New(host, entry.APIKeys[0]).ActiveRest(0)
			for _, key := range entry.APIKeys[1:] {
				polling.WithSDKKey(key)
			}
			initWith(t, polling, entry.Context)
			request := <-requests
			assert.Equal(t, strings.TrimPrefix(entry.Poll, edge), request.uri)
			if entry.Header == nil {
				assert.Empty(t, request.header.Values("x-featurehub"))
			} else {
				assert.Equal(t, *entry.Header, request.header.Get("x-featurehub"))
			}

			if entry.Stream != "" && polling.ClientEvaluated() {
				initWith(t, New(host, entry.APIKeys[0]).Streaming(), entry.Context)
				assert.Equal(t, strings.TrimPrefix(entry.Stream, edge), (<-requests).uri)
			}
			if entry.Update != "" {
				update, err := NewFeatureUpdater(host, entry.APIKeys[0])
				require.NoError(t, err)
				require.Equal(t, updater.Applied, update.Update(t.Context(), entry.FeatureKey, updater.Lock(true)).Outcome)
				request := <-requests
				assert.Equal(t, http.MethodPut, request.method)
				assert.Equal(t, strings.TrimPrefix(entry.Update, edge), request.uri)
			}
		})
	}

	for _, entry := range fixture.Snapshot {
		t.Run("snapshot/"+entry.Name, func(t *testing.T) {
			snapshots, requests := newRecordingSnapshots(t, features)
			config := NewSnapshot(core.SnapshotOptions{URL: strings.Replace(entry.URL, app, snapshots.URL, 1), SendContext: true}).ActiveRest(0)
			initWith(t, config, entry.Context)
			assert.Equal(t, strings.TrimPrefix(entry.Request, app), (<-requests).uri)
		})
	}
}

// newRecordingSnapshots answers every request with features, and gives each to the channel:
func newRecordingSnapshots(t *testing.T, features string) (*httptest.Server, <-chan edgeRequest) {
	requests := make(chan edgeRequest, 100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- edgeRequest{r.Method, r.RequestURI, r.Header.Clone()}
		_, _ = io.WriteString(w, features)
	}))
	t.Cleanup(server.Close)
	return server, requests
}

// Without a context the snapshot URL is sent as it is, but for a fragment and the characters a query can't have:
func TestTheSnapshotURLWithoutAContext(t *testing.T) {
	for _, sendContext := range []bool{false, true} {
		server, requests := newRecordingSnapshots(t, `[]`)
		config := NewSnapshot(core.SnapshotOptions{URL: server.URL + "/shop/?q=char siu\x01\n&&%7e=100%&#top?x", SendContext: sendContext}).ActiveRest(0)
		config.Logger.SetOutput(io.Discard)
		t.Cleanup(config.Shutdown)
		config.WithWaitForData(2 * time.Second)
		require.NoError(t, config.Init(openfeature.EvaluationContext{}))
		assert.Equal(t, "/shop/?q=char%20siu%01&&%7e=100%25&", (<-requests).uri)
	}
}

// The protocol's request-urls.path-escapes: escapes in the host's path arrive as they were given, whatever their case.
func TestEscapesInTheHostsPathAreSentAsGiven(t *testing.T) {
	const features = `[{"id":"1","key":"pastry","version":1,"type":"STRING","value":"kwong"}]`
	server, requests := newRecordingEdge(t, `[{"id":"ling","features":`+features+`}]`, features)
	host := server.URL + "/a%7eb%7E%2d"
	for name, provider := range map[string]*core.Config{
		"polling":   New(host, "default/env/key").PassiveRest(0),
		"streaming": New(host, "default/env/key*").Streaming(),
	} {
		provider.Logger.SetOutput(io.Discard)
		t.Cleanup(provider.Shutdown)
		provider.WithWaitForData(2 * time.Second)
		require.NoError(t, provider.Init(openfeature.EvaluationContext{}), name)
		assert.True(t, strings.HasPrefix((<-requests).uri, "/a%7eb%7E%2d/features"), name)
	}
	update, err := NewFeatureUpdater(host, "default/env/key")
	require.NoError(t, err)
	require.Equal(t, updater.Applied, update.Update(t.Context(), "pastry", updater.SetValue("kwong")).Outcome)
	assert.True(t, strings.HasPrefix((<-requests).uri, "/a%7eb%7E%2d/features/"))

	snapshots, requests := newRecordingSnapshots(t, features)
	provider := NewSnapshot(core.SnapshotOptions{URL: snapshots.URL + "/a%7eb%7E%2d"}).ActiveRest(0)
	provider.Logger.SetOutput(io.Discard)
	t.Cleanup(provider.Shutdown)
	require.NoError(t, provider.Init(openfeature.EvaluationContext{}))
	assert.Equal(t, "/a%7eb%7E%2d", (<-requests).uri)
}
