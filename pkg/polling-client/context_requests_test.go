package pollingclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// the contexts of the client's one user, whose plan may change
	freeHeader = "plan=free,userkey=ling"
	paidHeader = "plan=paid,userkey=ling"
)

// contextServer is FeatureHub for a server-evaluated key: "dessert" is the context's header, always at version 1
// with the same ETag. answer (if set) is called for each request, numbered from 1, and answers it itself if it
// returns true. requests has each one's context and If-None-Match.
type contextServer struct {
	mu       sync.Mutex
	requests []string
	answer   func(n int, w http.ResponseWriter, r *http.Request) bool
}

func (s *contextServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("x-featurehub")
		s.mu.Lock()
		s.requests = append(s.requests, header+" "+r.Header.Get("If-None-Match"))
		n := len(s.requests)
		s.mu.Unlock()
		w.Header().Set("ETag", `"tofu"`)
		if s.answer != nil && s.answer(n, w, r) {
			return
		}
		if r.Header.Get("If-None-Match") == `"tofu"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprintf(w, `[{"id":"env","features":[null,{"id":"f1","key":"dessert","version":1,"type":"STRING","value":%q},{"id":"f2","key":"char-siu","type":"STRING","value":"no version"}]},null]`, header)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *contextServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func dessert(repo *core.ClientFeatureHubRepository) string {
	_, _, value, err := repo.GetInternalString(context.Background(), "dessert", models.TypeString)
	if err != nil || value == nil {
		return ""
	}
	return *value
}

// A response for a context that has changed leaves no ETag behind: with it, the new context's request could get a
// 304, and its features would never arrive.
func TestAnOldContextsETagIsNotSentForTheNewOne(t *testing.T) {
	var client *FeatureHubPollingClient
	server := &contextServer{answer: func(n int, _ http.ResponseWriter, _ *http.Request) bool {
		if n == 1 {
			client.polling.AttributeHeader(paidHeader) // the context changes while the free plan's request is in flight
		}
		return false
	}}
	client, repo := pollingClientFor(t, server.start(t), true, 0)
	client.polling.AttributeHeader(freeHeader)

	require.NoError(t, client.polling.Poll())

	assert.Equal(t, []string{freeHeader + " ", paidHeader + " "}, server.seen())
	assert.Equal(t, paidHeader, dessert(repo))
}

// Whatever the old context's request came to, the new context's is made: its change joined the poll in flight, and
// with an interval of 0 nothing else would ask.
func TestAFailedPollForAnOldContextIsStillRepeatedForTheNewOne(t *testing.T) {
	var client *FeatureHubPollingClient
	server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
		if n > 1 {
			return false
		}
		client.polling.AttributeHeader(paidHeader)
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}}
	client, repo := pollingClientFor(t, server.start(t), true, 0)
	client.polling.AttributeHeader(freeHeader)

	require.NoError(t, client.polling.Poll())
	assert.Equal(t, paidHeader, dessert(repo))
}

// Features that couldn't be read have not been received, so their ETag isn't kept: a 304 would lose them.
func TestAnUnreadableBodyLeavesNoETag(t *testing.T) {
	server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
		if n == 1 {
			fmt.Fprint(w, `[{"id":"env","features":[`)
		}
		return n == 1
	}}
	client, repo := pollingClientFor(t, server.start(t), true, 0)
	client.polling.AttributeHeader(freeHeader)

	require.Error(t, client.polling.Poll())
	require.NoError(t, client.polling.Poll())
	assert.Equal(t, []string{freeHeader + " ", freeHeader + " "}, server.seen())
	assert.Equal(t, freeHeader, dessert(repo))
}

// The protocol's same-context-asked-again check (polling_transport.context_changed.same_context), polling once:
func TestAskingForTheSameContextAgain(t *testing.T) {
	release := make(chan struct{})
	server := &contextServer{answer: func(n int, w http.ResponseWriter, _ *http.Request) bool {
		switch n {
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		case 3:
			<-release
		}
		return false
	}}
	client, repo := pollingClientFor(t, server.start(t), false, 0)
	requests := func(n int) func() bool {
		return func() bool { return len(server.seen()) == n && !client.polling.Busy() }
	}
	client.ContextChange(freeHeader)
	require.Eventually(t, requests(1), 2*time.Second, time.Millisecond)

	// the paid plan's request fails, and nothing asks again by itself
	client.ContextChange(paidHeader)
	require.Eventually(t, requests(2), 2*time.Second, time.Millisecond)
	require.NoError(t, client.Poll())
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, server.seen(), 2)

	// asked again, it is requested again: once, however often it is asked for meanwhile
	client.ContextChange(paidHeader)
	require.Eventually(t, func() bool { return len(server.seen()) == 3 }, 2*time.Second, time.Millisecond)
	client.ContextChange(paidHeader)
	close(release)
	require.Eventually(t, func() bool { return dessert(repo) == paidHeader }, 2*time.Second, time.Millisecond)

	// and once its features are held there is nothing to do
	client.ContextChange(paidHeader)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, []string{freeHeader + " ", paidHeader + " ", paidHeader + " "}, server.seen())
}

// Entries that aren't valid features are left out of a poll's response:
func TestAPollSkipsAFeatureWithoutAVersion(t *testing.T) {
	client, repo := pollingClientFor(t, (&contextServer{}).start(t), true, 0)
	client.polling.AttributeHeader(freeHeader)
	require.NoError(t, client.polling.Poll())
	assert.Equal(t, freeHeader, dessert(repo))
	_, _, _, err := repo.GetFeature(context.Background(), "char-siu")
	assert.Error(t, err)
}
