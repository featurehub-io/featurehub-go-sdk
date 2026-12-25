package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/memprovider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	require.NoError(t, openfeature.SetProviderAndWait(memprovider.NewInMemoryProvider(nil)))
	features = openfeature.NewDefaultClient()
	return newRouter(http.NotFoundHandler())
}

func do(server http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	return response
}

// A browser asks before it sends a POST, PUT or DELETE from another origin:
func TestEveryPathAnswersAPreflight(t *testing.T) {
	server := newTestServer(t)
	for _, path := range []string{"/todo/ling", "/todo/ling/1", "/todo/ling/1/resolve", "/features"} {
		response := do(server, http.MethodOptions, path, "", "Origin", "http://localhost:3000", "Access-Control-Request-Method", "PUT")
		assert.Equal(t, http.StatusOK, response.Code, path)
		assert.Equal(t, "*", response.Header().Get("Access-Control-Allow-Origin"), path)
		assert.Contains(t, response.Header().Get("Access-Control-Allow-Methods"), "PUT", path)
	}
	assert.Equal(t, "*", do(server, http.MethodGet, "/nowhere", "").Header().Get("Access-Control-Allow-Origin"))
}

// Many requests for users with no todos at once (run with -race: a map written by a reader crashes the process):
func TestListingDoesNotChangeTheStore(t *testing.T) {
	server := newTestServer(t)
	var requests sync.WaitGroup
	for i := range 20 {
		requests.Go(func() {
			assert.Equal(t, "[]", strings.TrimSpace(do(server, http.MethodGet, "/todo/tofu-"+string(rune('a'+i)), "").Body.String()))
		})
	}
	requests.Wait()
	assert.Empty(t, store)
}

func TestReadiness(t *testing.T) {
	for state, status := range map[openfeature.State]int{
		openfeature.ReadyState: http.StatusOK, openfeature.StaleState: http.StatusOK,
		openfeature.NotReadyState: http.StatusInternalServerError, openfeature.ErrorState: http.StatusInternalServerError, openfeature.FatalState: http.StatusInternalServerError,
	} {
		assert.Equal(t, status, readiness(state), state)
	}
}
