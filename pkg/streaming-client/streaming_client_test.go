package streamingclient

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/launchdarkly/eventsource"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStream stands in for an *eventsource.Stream. Use its Close as the client's cancelRequest: it closes the
// events channel, as the real stream does when the request is cancelled.
type fakeStream struct {
	events    chan eventsource.Event
	closeOnce sync.Once
}

func newFakeStream(size int) *fakeStream {
	return &fakeStream{events: make(chan eventsource.Event, size)}
}

func (s *fakeStream) Close() {
	s.closeOnce.Do(func() { close(s.events) })
}

// newTestStreamingClient builds a StreamingClient with a buffered fake stream,
// bypassing the real SSE connection.
func newTestStreamingClient(t *testing.T) (*StreamingClient, *logrus.Logger) {
	t.Helper()
	logger := logrus.New()
	logger.SetLevel(logrus.TraceLevel)
	logger.SetOutput(new(bytes.Buffer))

	repo := core.NewClientFeatureHubRepository(logger)
	stream := newFakeStream(8)
	client := &StreamingClient{
		cancelRequest: stream.Close,
		events:        stream.events,
		config:        testConfig(logger),
		logger:        logger,
		repository:    repo,
		policy:        quickReconnects,
	}
	return client, logger
}

// quickReconnects is a reconnect policy whose delays are as short as allowed (core.MinReconnectDelay), so tests
// of retried errors don't wait long:
var quickReconnects = core.ReconnectPolicy{NetworkErrorDelay: time.Millisecond, StatusDelay: time.Millisecond, Multiplier: 1, MaxDelay: time.Millisecond}

// testConfig returns a config (with an event channel, as NewConfig makes) that logs to logger:
func testConfig(logger *logrus.Logger) *core.Config {
	config := core.NewConfig("http://localhost", "default/env/*key", nil)
	config.Logger = logger
	return config
}

// testEvent implements the simple "Event" interface from launchdarkly/eventsource:
type testEvent struct {
	data  string
	event string
	id    string
}

func (e *testEvent) Data() string  { return e.data }
func (e *testEvent) Event() string { return e.event }
func (e *testEvent) Id() string    { return e.id }

func TestStreamingClient(t *testing.T) {
	timeout := time.Hour
	logger := logrus.New()
	logger.SetLevel(logrus.TraceLevel)
	logBuffer := new(bytes.Buffer)
	logger.SetOutput(logBuffer)

	// Make a test config (with an incorrect server address):
	config := &core.Config{
		LogLevel:      logrus.FatalLevel,
		Logger:        logger,
		SDKKey:        "environment-id/my-secret-api-key",
		ServerAddress: "http://streams.test:8086",
		WaitForData:   &timeout,
	}

	// Making a client doesn't connect it, so a hostname that doesn't exist is not an error yet:
	client, err := NewStreamingClient(config, core.NewClientFeatureHubRepository(logger))
	require.NoError(t, err)
	assert.Implements(t, new(interfaces.EdgeClient), client)
	assert.False(t, client.Stopped())
	client.Close()
}

func TestCloseSetsFlagsAndClosesChannels(t *testing.T) {
	client, _ := newTestStreamingClient(t)

	assert.False(t, client.stopped.Load())
	assert.False(t, client.isRunning.Load())

	client.isRunning.Store(true)
	client.Close()

	assert.True(t, client.stopped.Load())
	assert.False(t, client.isRunning.Load())

	// The stream should be closed, closing the events channel — a receive returns immediately.
	select {
	case _, ok := <-client.events:
		assert.False(t, ok, "Events channel should be closed")
	default:
		t.Fatal("Events channel was not closed")
	}
}

func TestConnectAfterCloseIsNoOp(t *testing.T) {
	client, _ := newTestStreamingClient(t)

	client.stopped.Store(true)

	client.Connect()

	assert.False(t, client.isRunning.Load(), "Connect on a stopped client must not set isRunning")
}

func TestCloseStopsEventHandlerGoroutine(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.isRunning.Store(true)

	done := make(chan struct{})
	go func() {
		client.handleEvents()
		close(done)
	}()

	client.Close()

	select {
	case <-done:
		// goroutine exited as expected
	case <-time.After(time.Second):
		t.Fatal("handleEvents goroutine did not exit after Close")
	}
}

func TestStreamErrorReconnectsUntilClosed(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.isRunning.Store(true)

	assert.False(t, client.handleStreamError(eventsource.ErrReadTimeout).CloseNow, "a running client should reconnect")

	client.Close()

	assert.True(t, client.handleStreamError(eventsource.ErrReadTimeout).CloseNow, "a closed client must not reconnect")
}

func TestCloseStopsRealStream(t *testing.T) {
	server := &sseServer{}
	opened, released := make(chan struct{}), make(chan struct{})
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		close(opened)
		<-r.Context().Done()
		close(released)
	})

	client, _ := newSSETestClient(t, ts.URL, nil)
	client.Connect() // a second Connect doesn't open a second stream
	<-opened

	client.Close()

	select {
	case <-released:
		assert.Len(t, server.connections(), 1)
	case <-time.After(2 * time.Second):
		t.Fatal("the eventsource stream did not stop after Close")
	}
}

func TestFailureEventStopsClientAndCallsFatalErrorHandler(t *testing.T) {
	client, _ := newTestStreamingClient(t)

	called := make(chan map[string]interface{}, 1)
	client.WithFatalErrorHandler(func(err error, message string, d map[string]interface{}) {
		called <- d
	})

	client.handleEvent(&testEvent{event: string(models.FHFailure), data: "bad key"})

	select {
	case details := <-called:
		assert.Equal(t, map[string]interface{}{"event": "failure"}, details, "without the event's data, which can be anything")
	case <-time.After(2 * time.Second):
		t.Fatal("the custom fatal error handler must be called for a failure event")
	}
	assert.True(t, client.Stopped(), "a failure event stops the client for good")
}

func TestErrorEventIsIgnored(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.isRunning.Store(true)

	client.handleEvent(&testEvent{event: string(models.SSEError), data: "something"})

	assert.False(t, client.Stopped(), "the protocol ignores error events")
	assert.True(t, client.isRunning.Load())
}

func TestConfigReportsAFailureEvent(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprint(w, "event: error\ndata: ignored\n\nevent: failure\ndata: bad key\n\n")
		f.Flush()
		<-r.Context().Done()
	})

	called := make(chan string, 1)
	newSSETestClient(t, ts.URL, func(config *core.Config) {
		recordFatalErrors(t, config, called)
	})

	select {
	case message := <-called:
		assert.Equal(t, "Failure from FeatureHub server, stopping", message)
	case <-time.After(3 * time.Second):
		t.Fatal("the fatal error handler set on the config was not called")
	}
}

// recordFatalErrorHandler returns a fatal error handler, for the client's own override, that sends the first
// message it receives to called:
func recordFatalErrorHandler(called chan string) interfaces.ErrorFunc {
	return func(err error, message string, details map[string]interface{}) {
		select {
		case called <- message:
		default:
		}
	}
}

func TestFatalErrorWithoutClientHandlerIsAProviderEvent(t *testing.T) {
	client, _ := newTestStreamingClient(t)

	// the client has no handler of its own, so the config reports the error as a PROVIDER_ERROR event
	called := make(chan string, 1)
	recordFatalErrors(t, client.config, called)

	assert.NotPanics(t, func() {
		client.handleEvent(&testEvent{event: string(models.FHFailure), data: "bad key"})
	})

	select {
	case message := <-called:
		assert.Equal(t, "Failure from FeatureHub server, stopping", message)
	case <-time.After(2 * time.Second):
		t.Fatal("the handler added to the config after the client was made was not called")
	}
}

func TestStreamErrorReconnectsOnServerError(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.isRunning.Store(true)

	result := client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusServiceUnavailable})

	assert.False(t, result.CloseNow, "a temporary server error should be retried")
	assert.False(t, client.stopped.Load())
}

func TestStreamErrorStatusesAreClassified(t *testing.T) {
	for status, retried := range map[int]bool{
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
		http.StatusTooManyRequests:     false, // FeatureHub's APIs never retry a 4xx
		http.StatusRequestTimeout:      false,
		http.StatusGone:                false,
		http.StatusFound:               true, // not a valid SSE response: temporary, as for a 5xx
		http.StatusNoContent:           true,
		http.StatusSwitchingProtocols:  true,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			client, _ := newTestStreamingClient(t)
			client.isRunning.Store(true)

			result := client.handleStreamError(eventsource.SubscriptionError{Code: status})

			assert.Equal(t, !retried, result.CloseNow)
			assert.Equal(t, !retried, client.Stopped())
			if !retried {
				assert.ErrorIs(t, client.StopReason(), errors.ErrKeyRejected)
			}
		})
	}

	// no status (a network error, a timeout, the stream ending) is temporary
	client, _ := newTestStreamingClient(t)
	client.isRunning.Store(true)
	assert.False(t, client.handleStreamError(io.EOF).CloseNow)
	assert.False(t, client.handleStreamError(eventsource.ErrReadTimeout).CloseNow)
}

func TestStreamErrorRejectedRequestStopsClientAndCallsFatalHandler(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			client, _ := newTestStreamingClient(t)
			client.isRunning.Store(true)

			called := make(chan string, 1)
			client.WithFatalErrorHandler(recordFatalErrorHandler(called))

			result := client.handleStreamError(eventsource.SubscriptionError{Code: status})

			assert.True(t, result.CloseNow)
			assert.True(t, client.stopped.Load())
			select {
			case message := <-called:
				assert.Contains(t, message, "rejected the SDK key")
			case <-time.After(2 * time.Second):
				t.Fatal("the fatal error handler was not called")
			}
		})
	}
}

func TestEdgeStaleAfterTheFeaturesStopsTheRealStreamAndMakesTheProviderStale(t *testing.T) {
	server := &sseServer{}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprint(w, "retry: 10\nid: 1\nevent: features\ndata: [{\"id\":\"1\",\"key\":\"flag\",\"type\":\"BOOLEAN\",\"value\":true,\"version\":1}]\n\n")
		fmt.Fprint(w, "event: config\ndata: {\"edge.stale\":true}\n\n")
		f.Flush()
		<-r.Context().Done()
	})

	var config *core.Config
	client, repo := newSSETestClient(t, ts.URL, func(c *core.Config) { config = c })

	require.Eventually(t, client.stopped.Load, 3*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, client.StopReason(), errors.ErrServerRequestedStop)
	select {
	case event := <-config.EventChannel():
		assert.Equal(t, openfeature.ProviderStale, event.EventType)
	case <-time.After(2 * time.Second):
		t.Fatal("the provider was not made stale")
	}

	// no reconnects after edge.stale
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, server.connections(), 1)
	assert.True(t, boolFeature(repo, "flag"), "existing data is still served")
}

func TestReconnectAnswered404CallsFatalHandlerAndStopsRealStream(t *testing.T) {
	server := &sseServer{status: func(connection int) int {
		if connection > 1 {
			return http.StatusNotFound
		}
		return http.StatusOK
	}}
	ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
		fmt.Fprint(w, "retry: 10\n\n")
		f.Flush()
	})

	called := make(chan string, 1)
	client, _ := newSSETestClient(t, ts.URL, func(config *core.Config) {
		recordFatalErrors(t, config, called)
	})

	select {
	case message := <-called:
		assert.Contains(t, message, "rejected the SDK key")
	case <-time.After(3 * time.Second):
		t.Fatal("the fatal error handler was not called for a 404")
	}

	assert.True(t, client.stopped.Load())
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, server.connections(), 2)
}

func TestEdgeStaleStopsClientPermanently(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.isRunning.Store(true)

	client.events <- &testEvent{event: string(models.FHConfig), data: `{"edge.stale":true}`}

	done := make(chan struct{})
	go func() {
		client.handleEvents()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("handleEvents did not exit after edge.stale")
	}

	assert.True(t, client.stopped.Load())
	assert.False(t, client.isRunning.Load())

	// the stream has been shut down
	_, ok := <-client.events
	assert.False(t, ok, "Events channel should be closed")

	client.Connect()
	assert.False(t, client.isRunning.Load(), "a client stopped by edge.stale cannot be connected again")
	assert.True(t, client.handleStreamError(eventsource.ErrReadTimeout).CloseNow, "and it must not reconnect")
}

func TestFirstConnectionRejectedStopsTheClient(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := &sseServer{status: func(connection int) int { return status }}
			ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {})

			called := make(chan string, 1)
			config := core.NewConfig(ts.URL, "default/env/*key", nil)
			config.Logger.SetOutput(new(bytes.Buffer))
			recordFatalErrors(t, config, called)
			repo := core.NewClientFeatureHubRepository(config.Logger)
			require.NoError(t, config.SetRepository(repo))

			client, err := NewStreamingClient(config, repo)
			require.NoError(t, err)
			client.Connect()
			require.Eventually(t, client.Stopped, 2*time.Second, 5*time.Millisecond)

			client.Connect() // it stays stopped
			assert.False(t, client.isRunning.Load())
			assert.Len(t, server.connections(), 1)

			assert.Contains(t, client.StopReason().Error(), fmt.Sprint(status))
			select {
			case message := <-called:
				assert.Contains(t, message, "rejected the SDK key")
			case <-time.After(2 * time.Second):
				t.Fatal("the fatal error handler was not called")
			}
		})
	}
}

func TestFirstConnectionServerErrorIsRetried(t *testing.T) {
	policy := core.DefaultReconnectPolicy()
	policy.StatusDelay = 10 * time.Millisecond
	start := func(t *testing.T, failures, maxAttempts int) (*sseServer, *StreamingClient, *core.ClientFeatureHubRepository) {
		server := &sseServer{status: func(connection int) int {
			if connection <= failures {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}}
		ts := server.start(t, func(connection int, w http.ResponseWriter, f http.Flusher, r *http.Request) {
			_, _ = fmt.Fprint(w, "event: features\ndata: [{\"id\":\"1\",\"key\":\"fiona\",\"type\":\"BOOLEAN\",\"value\":true,\"version\":1}]\n\n")
			f.Flush()
			<-r.Context().Done()
		})
		client, repo := newSSETestClient(t, ts.URL, func(config *core.Config) {
			policy.MaxAttempts = maxAttempts
			config.WithReconnectPolicy(policy)
		})
		return server, client, repo
	}

	t.Run("until it connects", func(t *testing.T) {
		_, client, repo := start(t, 3, 0)
		assert.Eventually(t, func() bool { return boolFeature(repo, "fiona") }, 2*time.Second, 5*time.Millisecond)
		assert.False(t, client.Stopped())
	})
	t.Run("up to MaxAttempts", func(t *testing.T) {
		server, client, _ := start(t, 100, 2)
		require.Eventually(t, client.Stopped, 2*time.Second, 5*time.Millisecond)
		assert.ErrorIs(t, client.StopReason(), errors.ErrReconnectGaveUp)
		assert.Len(t, server.connections(), 3)
	})
}

func TestDefaultFatalErrorHandlerOnlyLogs(t *testing.T) {
	client, logger := newTestStreamingClient(t)
	logs := new(bytes.Buffer)
	logger.SetOutput(logs)
	exited := false
	logger.ExitFunc = func(int) { exited = true }

	client.handleEvent(&testEvent{event: string(models.FHFailure), data: "bad key"})

	assert.False(t, exited, "the default handler must not exit the host process")
	assert.Contains(t, logs.String(), "Failure from FeatureHub server")
}

func TestFatalErrorHandlerCanBeSetWhileErrorsAreReported(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.config.Logger = client.logger

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			client.reportFatalError(nil, "error", nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			client.WithFatalErrorHandler(func(error, string, map[string]interface{}) {})
		}
	}()
	wg.Wait() // the race detector reports any unsynchronised access
}

func TestFailureEventStopsClientEvenWithData(t *testing.T) {
	for _, eventName := range []models.Event{models.FHFailure} {
		t.Run(string(eventName), func(t *testing.T) {
			client, _ := newTestStreamingClient(t)
			called := make(chan string, 1)
			client.WithFatalErrorHandler(recordFatalErrorHandler(called))
			client.isRunning.Store(true)

			client.events <- &testEvent{event: string(models.FHFeatures), data: `[{"id":"1","key":"flag","type":"BOOLEAN","value":true,"version":1}]`}
			client.events <- &testEvent{event: string(eventName), data: "went wrong"}

			done := make(chan struct{})
			go func() {
				client.handleEvents()
				close(done)
			}()

			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("handleEvents did not exit")
			}

			assert.True(t, client.repository.IsReady())
			assert.True(t, client.Stopped(), "the client disconnects and never retries")
			assert.True(t, client.handleStreamError(eventsource.ErrReadTimeout).CloseNow)
			select {
			case message := <-called:
				assert.Contains(t, message, "stopping")
			case <-time.After(2 * time.Second):
				t.Fatal("the fatal error handler was not called")
			}
		})
	}
}

func TestConnectStopsWaitingForDataWhenClientStops(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	wait := 5 * time.Second
	client.config.WaitForData = &wait

	client.events <- &testEvent{event: string(models.FHConfig), data: `{"edge.stale":true}`}

	start := time.Now()
	client.Connect()

	assert.Less(t, time.Since(start), time.Second, "Connect must not wait out WaitForData once the client has stopped")
	assert.True(t, client.Stopped())
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHeaderTimeoutTransportFailsWhenServerDoesNotAnswer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // never send the headers
	}))
	t.Cleanup(ts.Close)

	client := &http.Client{Transport: headerTimeoutTransport{timeout: 100 * time.Millisecond}}

	start := time.Now()
	_, err := client.Get(ts.URL)

	assert.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestHeaderTimeoutTransportDoesNotLimitTheBody(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond) // well past the header timeout
		fmt.Fprint(w, "late data")
	}))
	t.Cleanup(ts.Close)

	client := &http.Client{Transport: headerTimeoutTransport{timeout: 100 * time.Millisecond}}

	resp, err := client.Get(ts.URL)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "late data", string(body))
	assert.NoError(t, resp.Body.Close())
}

func TestStreamHTTPClientUsesTheCurrentDefaultTransport(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })

	// replaced after the shared client was made, as a host adding tracing might
	http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}},
			Body: io.NopCloser(strings.NewReader("mocked")), Request: r}, nil
	})

	resp, err := sseHTTPClient(core.DefaultSSEConnectTimeout, nil, nil).Get("http://featurehub.example/features")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, "mocked", string(body))
}

func TestStopReasonExplainsWhyTheClientStopped(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	assert.Nil(t, client.StopReason())

	client.handleStreamError(eventsource.SubscriptionError{Code: http.StatusUnauthorized, Message: "Unauthorized"})
	assert.Contains(t, client.StopReason().Error(), "401")

	// a later Close does not replace the reason
	client.Close()
	assert.Contains(t, client.StopReason().Error(), "401")
}

func TestStopReasonForClose(t *testing.T) {
	client, _ := newTestStreamingClient(t)
	client.Close()
	assert.ErrorIs(t, client.StopReason(), errors.ErrClientClosed)
}
