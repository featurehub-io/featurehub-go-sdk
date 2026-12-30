package updater

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type seenRequest struct {
	method, uri string
	header      http.Header
	body        map[string]any
}

// recordingEdge answers every update with status (and Retry-After, if set), and records what it was sent:
func recordingEdge(t *testing.T, status int, retryAfter string) (*httptest.Server, *[]seenRequest) {
	t.Helper()
	var seen []seenRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		seen = append(seen, seenRequest{method: r.Method, uri: r.URL.RequestURI(), header: r.Header.Clone(), body: body})
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, &seen
}

// The protocol's feature-update-request check:
func TestTheUpdateRequest(t *testing.T) {
	server, seen := recordingEdge(t, http.StatusOK, "")
	updater, err := New(server.URL+"/?tenant=omu", "default/lingling/kwong*pastry", WithHeader("X-Gateway", "keep-silent"))
	require.NoError(t, err)

	type dessert struct {
		Name string `json:"name"`
	}
	for _, update := range []Update{
		SetValue(true),
		SetValue(28.5),
		SetValue("char-siu"),
		SetValue(map[string]any{"foo": "bar"}),
		SetValue([]string{"juad", "tofu"}),
		SetValue(dessert{Name: "kwong pastry"}),
		SetValue(`{"foo":"baz"}`),
		Clear(),
		Lock(true),
		Lock(false),
	} {
		assert.True(t, updater.Update(context.Background(), "always wonder/ling", update).Success())
	}

	require.Len(t, *seen, 10)
	for _, request := range *seen {
		assert.Equal(t, http.MethodPut, request.method)
		assert.Equal(t, "/features/default/lingling/kwong*pastry/always%20wonder%2Fling?tenant=omu", request.uri)
		assert.Equal(t, "application/json", request.header.Get("Content-Type"))
		assert.Equal(t, "keep-silent", request.header.Get("X-Gateway"))
		assert.Empty(t, request.header.Get("x-featurehub"))
		assert.NotContains(t, request.uri, "sdk_version")
	}
	bodies := make([]map[string]any, len(*seen))
	for i, request := range *seen {
		bodies[i] = request.body
	}
	assert.Equal(t, []map[string]any{
		{"value": true, "lock": false},
		{"value": 28.5, "lock": false},
		{"value": "char-siu", "lock": false},
		{"value": `{"foo":"bar"}`, "lock": false},
		{"value": `["juad","tofu"]`, "lock": false},
		{"value": `{"name":"kwong pastry"}`, "lock": false},
		{"value": `{"foo":"baz"}`, "lock": false},
		{"updateValue": true, "lock": false},
		{"lock": true},
		{"lock": false},
	}, bodies)
}

// The protocol's feature-update-outcomes check:
func TestTheUpdateOutcomes(t *testing.T) {
	for status, outcome := range map[int]Outcome{
		200: Applied, 201: Applied, 202: Unchanged, 400: Invalid, 403: Forbidden, 404: NotFound, 412: NotPossible,
		503: Unavailable, 500: Failed, 418: Failed, 302: Failed,
	} {
		server, seen := recordingEdge(t, status, "")
		updater, err := New(server.URL, "ling/orm*fwend", WithHTTPClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}))
		require.NoError(t, err)

		result := updater.Update(context.Background(), "uni", SetValue("abu chicken kwong"))

		assert.Equal(t, outcome, result.Outcome, "status %d", status)
		assert.Equal(t, status, result.Status)
		assert.Equal(t, outcome == Applied || outcome == Unchanged, result.Success())
		assert.Len(t, *seen, 1, "never retried")
	}
}

func TestUnavailableSaysWhenToRetry(t *testing.T) {
	server, _ := recordingEdge(t, http.StatusServiceUnavailable, "120")
	updater, err := New(server.URL, "ling/orm*fwend")
	require.NoError(t, err)

	result := updater.Update(context.Background(), "uni", Lock(true))

	assert.Equal(t, Unavailable, result.Outcome)
	assert.Equal(t, 2*time.Minute, result.RetryAfter)

	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	assert.Equal(t, 30*time.Second, retryAfter(now.Add(30*time.Second).Format(http.TimeFormat), now))
	assert.Zero(t, retryAfter("soon", now))
}

func TestANetworkErrorFails(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close() // nothing is listening

	updater, err := New(server.URL, "ling/orm*fwend")
	require.NoError(t, err)

	result := updater.Update(context.Background(), "uni", SetValue(false))

	assert.Equal(t, Failed, result.Outcome)
	assert.Zero(t, result.Status)
	assert.Error(t, result.Err)
}

func TestNewNeedsAHostAndAKey(t *testing.T) {
	_, err := New("", "ling/orm*fwend")
	assert.Error(t, err)
	_, err = New("http://isaan.example", "")
	assert.Error(t, err)
}
