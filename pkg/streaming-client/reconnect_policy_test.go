package streamingclient

import (
	"bytes"
	"fmt"
	"github.com/sirupsen/logrus"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/launchdarkly/eventsource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReconnectWaitsThePolicyDelay(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.policy = core.ReconnectPolicy{NetworkErrorDelay: 120 * time.Millisecond, StatusDelay: 400 * time.Millisecond, Multiplier: 1, MaxDelay: time.Second}

	start := time.Now()
	assert.False(t, client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusServiceUnavailable}).CloseNow)
	assert.GreaterOrEqual(t, time.Since(start), 400*time.Millisecond, "a status waits the status delay")

	start = time.Now()
	assert.False(t, client.handleStreamError(io.EOF).CloseNow)
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, 120*time.Millisecond)
	assert.Less(t, elapsed, 400*time.Millisecond, "a network error waits the shorter network-error delay")
}

func TestNoPolicyMakesATightReconnectLoop(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.policy = core.ReconnectPolicy{NetworkErrorDelay: time.Nanosecond, StatusDelay: time.Nanosecond, Multiplier: 1, MaxDelay: time.Nanosecond, Jitter: 1}
	client.serverRetry.Store(int64(time.Millisecond)) // retry: 1 (the library waits 1ms itself)

	start := time.Now()
	assert.False(t, client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusBadGateway}).CloseNow)
	assert.False(t, client.handleStreamError(io.EOF).CloseNow)
	assert.GreaterOrEqual(t, time.Since(start)+2*time.Millisecond, 2*core.MinReconnectDelay, "every wait is at least the minimum")
}

func TestReconnectWaitAllowsForTheServerRetryTheLibraryWaits(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.policy = core.ReconnectPolicy{NetworkErrorDelay: time.Hour, Multiplier: 1, MaxDelay: time.Hour}
	client.serverRetry.Store(int64(time.Hour)) // the library waits this itself

	start := time.Now()
	assert.False(t, client.handleStreamError(io.EOF).CloseNow)
	assert.Less(t, time.Since(start), time.Second, "the server's retry: replaces the delay, and the library waits it")
}

func TestCloseEndsAReconnectWait(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	done := make(chan struct{})
	client.done = done
	client.policy = core.ReconnectPolicy{StatusDelay: time.Hour, MaxDelay: time.Hour}

	time.AfterFunc(50*time.Millisecond, func() { close(done) })
	start := time.Now()
	assert.True(t, client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusBadGateway}).CloseNow)
	assert.Less(t, time.Since(start), time.Second)
}

func TestRunningOutOfAttemptsStopsForGood(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.policy.MaxAttempts = 2
	called := make(chan string, 1)
	client.WithFatalErrorHandler(recordFatalErrorHandler(called))

	assert.False(t, client.handleStreamError(io.EOF).CloseNow)
	assert.False(t, client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusBadGateway}).CloseNow)
	assert.True(t, client.handleStreamError(io.EOF).CloseNow, "the third consecutive failure is one attempt too many")

	assert.True(t, client.Stopped())
	assert.ErrorIs(t, client.StopReason(), errors.ErrReconnectGaveUp)
	select {
	case message := <-called:
		assert.Contains(t, message, "Could not reconnect")
	case <-time.After(2 * time.Second):
		t.Fatal("the fatal error handler was not called")
	}
}

func TestAStatusThePolicyDoesNotRetryStopsForGood(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.policy.ShouldRetryStatus = func(status int) bool {
		return status != http.StatusServiceUnavailable && status != http.StatusUnauthorized
	}

	assert.False(t, client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusBadGateway}).CloseNow)
	assert.True(t, client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusServiceUnavailable}).CloseNow)
	assert.ErrorIs(t, client.StopReason(), errors.ErrReconnectGaveUp)

	rejected, _ := newTestStreamingClient(t)
	rejected.policy.ShouldRetryStatus = client.policy.ShouldRetryStatus
	assert.True(t, rejected.handleStreamError(eventsource.SubscriptionError{Code: http.StatusUnauthorized}).CloseNow)
	assert.ErrorIs(t, rejected.StopReason(), errors.ErrKeyRejected)

	// a policy may retry a 4xx
	retries4xx, _ := newTestStreamingClient(t)
	retries4xx.policy.ShouldRetryStatus = func(int) bool { return true }
	assert.False(t, retries4xx.handleStreamError(eventsource.SubscriptionError{Code: http.StatusTooManyRequests}).CloseNow)
	assert.False(t, retries4xx.Stopped())
}

// the attempts count consecutive failures, so a connection delivering a FeatureHub event starts them again:
func TestAConnectionDeliveringAnEventResetsTheAttempts(t *testing.T) {
	// the first connection opens (NewStreamingClient doesn't retry a first connection), and then every third: the
	// others are 502s
	server := &sseServer{status: func(connection int) int {
		if connection == 1 || connection%3 == 0 {
			return http.StatusOK
		}
		return http.StatusBadGateway
	}}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprint(w, "event: ack\ndata: {}\n\n") // then the server ends the stream
		f.Flush()
	})
	client, _ := newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.WithReconnectPolicy(core.ReconnectPolicy{NetworkErrorDelay: time.Millisecond, StatusDelay: time.Millisecond, Multiplier: 1,
			MaxDelay: time.Millisecond, MaxAttempts: 3})
	})

	// each run of failures is at most 3 attempts (the end of the stream, then two 502s) before one opens again
	assert.Eventually(t, func() bool { return len(server.connections()) >= 12 }, 5*time.Second, 10*time.Millisecond)
	assert.False(t, client.Stopped(), "never more than MaxAttempts failures in a row")
	assert.Nil(t, client.StopReason())
}

// a server (or a proxy in front of it) that answers and drops the connection straight away, with no events, is
// not a working connection: the attempts are not reset, so MaxAttempts still stops it
func TestAConnectionThatDropsAtOnceStillUsesUpTheAttempts(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(int, http.ResponseWriter, http.Flusher, *http.Request) {})
	client, _ := newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.WithReconnectPolicy(core.ReconnectPolicy{NetworkErrorDelay: time.Millisecond, Multiplier: 1, MaxDelay: time.Millisecond, MaxAttempts: 3})
	})

	require.Eventually(t, client.Stopped, 5*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, client.StopReason(), errors.ErrReconnectGaveUp)
	assert.Len(t, server.connections(), 4, "the first connection and 3 attempts")
}

// The protocol's streaming-attempt-reset and streaming-last-event-id checks: Edge holds a connection whose
// Last-Event-ID is current, sends nothing, then bye and closes it. That is a connection that worked, however often it
// happens: the attempts reset, the client never stops, and the features stay as they were.
func TestQuietConnectionsEndingWithByeNeverStop(t *testing.T) {
	withShortConnectionThreshold(t, 30*time.Millisecond)
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, _ *http.Request) {
		if connection == 1 {
			fmt.Fprint(w, `id: 7`+"\n"+`event: features`+"\n"+`data: [{"id":"juad","key":"juad","version":1,"type":"BOOLEAN","value":true}]`+"\n\n")
			f.Flush()
		}
		time.Sleep(50 * time.Millisecond) // silent for longer than the threshold
		fmt.Fprint(w, "event: bye\ndata: {}\n\n")
		f.Flush()
	})
	client, repo := newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.WithReconnectPolicy(core.ReconnectPolicy{NetworkErrorDelay: time.Millisecond, Multiplier: 1, MaxDelay: time.Millisecond, MaxAttempts: 2})
	})

	require.Eventually(t, func() bool { return len(server.connections()) >= 6 }, 5*time.Second, 10*time.Millisecond)
	assert.False(t, client.Stopped(), "a quiet connection that ends with bye is not a failure")
	assert.True(t, repo.IsReady())
	assert.True(t, boolFeature(repo, "juad"), "the features are kept")
	for i, lastEventID := range server.connections()[1:] {
		assert.Equal(t, "7", lastEventID, "reconnection %d resumes from the last id: a bye has none", i+1)
	}
}

// The protocol's streaming-short-connections check: connections that end within the threshold of their request (a
// cache replaying a closed stream) are failures, whatever they delivered, though their features are applied.
func TestShortConnectionsAreFailures(t *testing.T) {
	withShortConnectionThreshold(t, 10*time.Second)
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, _ *http.Request) {
		fmt.Fprint(w, `id: 1`+"\n"+`event: features`+"\n"+`data: [{"id":"tofu","key":"tofu","version":1,"type":"BOOLEAN","value":true}]`+"\n\n")
		fmt.Fprint(w, "event: bye\ndata: {}\n\n")
		f.Flush()
	})
	logs := &lockedBuffer{}
	client, repo := newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.Logger.SetOutput(logs)
		config.WithReconnectPolicy(core.ReconnectPolicy{NetworkErrorDelay: time.Millisecond, Multiplier: 2, MaxDelay: time.Second, MaxAttempts: 3})
	})

	require.Eventually(t, client.Stopped, 5*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, client.StopReason(), errors.ErrReconnectGaveUp)
	assert.Len(t, server.connections(), 4, "the first connection and 3 attempts")
	assert.True(t, boolFeature(repo, "tofu"), "a short connection's features are still applied")
	assert.Equal(t, 1, strings.Count(logs.String(), "streaming connections in a row ended within"), "warned once")
}

// a 200 that isn't an event stream (an HTML page from a gateway or captive portal) is a failed connection:
func TestA200ThatIsNotAnEventStreamIsAFailure(t *testing.T) {
	var connections atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if connections.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: ack\ndata: {}\n\n") // then end, so it reconnects
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>\n\nevent: ack\ndata: {}\n\nsign in</body></html>")
	}))
	t.Cleanup(ts.Close)

	client, _ := newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.WithReconnectPolicy(core.ReconnectPolicy{NetworkErrorDelay: time.Millisecond, Multiplier: 1, MaxDelay: time.Millisecond, MaxAttempts: 2})
	})

	require.Eventually(t, client.Stopped, 5*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, client.StopReason(), errors.ErrReconnectGaveUp)
	assert.Contains(t, client.StopReason().Error(), "not an event stream")
}

func TestExtraHeadersAreSentOnEveryConnection(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprintf(w, "id: %d\nevent: ack\ndata: {}\n\n", connection) // then end the stream, so it reconnects
		f.Flush()
	})
	newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.WithHeader("X-Gateway-Key", "omu&co").WithHeader("traceparent", "ormkorn")
		config.WithReconnectPolicy(quickReconnects)
	})

	require.Eventually(t, func() bool { return len(server.requestHeaders()) >= 3 }, 5*time.Second, 10*time.Millisecond)
	for i, headers := range server.requestHeaders() {
		assert.Equal(t, "omu&co", headers.Get("X-Gateway-Key"), "connection %d", i+1)
		assert.Equal(t, "ormkorn", headers.Get("traceparent"), "connection %d", i+1)
	}
	assert.Equal(t, "2", server.requestHeaders()[2].Get("Last-Event-ID"), "reconnections still resume")
}

// Edge's heartbeat is an ack whose data is a JSON string, not an object, with no id: it is ignored, and leaves the
// Last-Event-ID as it was (the protocol's featurehub_edge.streaming.heartbeat).
func TestTheHeartbeatIsIgnored(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		if connection == 1 {
			fmt.Fprint(w, "id: 28\nevent: features\ndata: [{\"id\":\"f1\",\"key\":\"kwong-pastry\",\"version\":1,\"type\":\"BOOLEAN\",\"value\":true}]\n\n")
			fmt.Fprint(w, "event: ack\ndata: \"❤️\"\n\nevent: ack\ndata: \"❤️\"\n\n")
			return // end the stream, so it reconnects
		}
		f.Flush()
		<-r.Context().Done()
	})
	client, repo := newSSETestClient(t, ts.URL, func(config *core.Config) { config.WithReconnectPolicy(quickReconnects) })

	require.Eventually(t, func() bool { return len(server.connections()) == 2 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "28", server.connections()[1], "the heartbeats have no id")
	assert.True(t, boolFeature(repo, "kwong-pastry"))
	assert.False(t, client.Stopped())
}

// oneByteReader returns its data a byte at a time, so lines are split across reads:
type oneByteReader struct{ data []byte }

func (r *oneByteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}
func (r *oneByteReader) Close() error { return nil }

func TestEventWatcherSeesFeatureHubEvents(t *testing.T) {
	for stream, healthy := range map[string]int{
		"event: ack\ndata: {}\n\n":                                       1,
		"event:features\r\ndata: []\r\n\r\nevent: feature\ndata: {}\n\n": 2,
		"event: bye\ndata: {}\n\nevent: failure\ndata: {}\n\n":           1,
		"event: ack\ndata: \"❤️\"\n\n":                                   1, // the heartbeat
		"event: error\ndata: {}\n\n":                                     0,
		"data: event: ack\n\n: event: ack\n":                             0,
		"event: acknowledged\n\n":                                        0,
		"event: delete_feature\n\nevent: config\n\n":                     2,
	} {
		count := 0
		tracker := &connectionTracker{reset: func() { count++ }}
		tracker.requestSent()
		watcher := &eventWatcher{ReadCloser: &oneByteReader{data: []byte(stream)}, tracker: tracker}
		data, err := io.ReadAll(watcher)
		require.NoError(t, err)
		assert.Equal(t, stream, string(data), "the stream is passed on unchanged")
		assert.Equal(t, healthy, count, stream)
	}
}

// An event in the first part of a connection resets the attempts only once the connection reaches the threshold,
// and not at all if it ends before then:
func TestTheResetWaitsForTheThreshold(t *testing.T) {
	var resets atomic.Int32
	tracker := &connectionTracker{threshold: 40 * time.Millisecond, reset: func() { resets.Add(1) }, logger: logrus.New()}

	tracker.requestSent()
	tracker.streamOpened()
	tracker.healthy()
	assert.Zero(t, resets.Load(), "not yet")
	assert.Eventually(t, func() bool { return resets.Load() == 1 }, time.Second, 5*time.Millisecond)
	tracker.healthy()
	assert.Equal(t, int32(2), resets.Load(), "at once after the threshold")
	assert.False(t, tracker.connectionEnded(), "it lasted")

	tracker.requestSent()
	tracker.streamOpened()
	tracker.healthy()
	assert.True(t, tracker.connectionEnded(), "it was short")
	time.Sleep(60 * time.Millisecond)
	assert.Equal(t, int32(2), resets.Load(), "the due reset was dropped")
}

// The protocol's sdk-version check: every connection and reconnection sends contextSha=0, then sdk_version=2.
func TestEveryConnectionSendsTheSDKVersion(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprintf(w, "id: %d\nevent: ack\ndata: {}\n\n", connection) // then end the stream, so it reconnects
		f.Flush()
	})
	newSSETestClient(t, ts.URL, func(config *core.Config) { config.WithReconnectPolicy(quickReconnects) })

	require.Eventually(t, func() bool { return len(server.requestURIs()) >= 3 }, 5*time.Second, 10*time.Millisecond)
	for i, uri := range server.requestURIs() {
		assert.Equal(t, "/features/default/env/*key?contextSha=0&sdk_version=2", uri, "connection %d", i+1)
	}
}

// lockedBuffer is a log output that can be read while the client is still writing to it:
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A 200 with no Content-Type is the stream (only one with another type is a failed connection):
func TestA200WithNoContentTypeIsTheStream(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil // stop the server sniffing one
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `event: features`+"\n"+`data: [{"id":"uni","key":"uni","version":1,"type":"BOOLEAN","value":true}]`+"\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(ts.Close)

	client, repo := newSSETestClient(t, ts.URL, func(config *core.Config) { config.WithReconnectPolicy(quickReconnects) })

	require.Eventually(t, repo.IsReady, 5*time.Second, 10*time.Millisecond)
	assert.True(t, boolFeature(repo, "uni"))
	assert.False(t, client.Stopped())
}

// An extra Last-Event-ID or x-featurehub is never sent: they are the SDK's own (featurehub_edge.extra_headers):
func TestExtraProtocolHeadersAreNeverSentOnAStream(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprint(w, "event: ack\ndata: {}\n\n")
		f.Flush()
	})
	newSSETestClient(t, ts.URL, func(config *core.Config) {
		config.WithHeader("last-event-id", "99").WithHeader("X-FeatureHub", "userkey=orm").WithHeader("X-Gateway-Key", "uni")
		config.WithReconnectPolicy(quickReconnects)
	})

	require.Eventually(t, func() bool { return len(server.requestHeaders()) >= 1 }, 5*time.Second, 10*time.Millisecond)
	first := server.requestHeaders()[0]
	assert.Empty(t, first.Get("Last-Event-ID"), "the first connection has no event id")
	assert.Empty(t, first.Get("x-featurehub"))
	assert.Equal(t, "uni", first.Get("X-Gateway-Key"))
}
