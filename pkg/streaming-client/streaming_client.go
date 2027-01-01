package streamingclient

import (
	"bytes"
	"context"
	goerrors "errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/launchdarkly/eventsource"
	"github.com/sirupsen/logrus"
)

// StreamingClient implements the client interface by subscribing to server-side events:
type StreamingClient struct {
	events            chan eventsource.Event // events received from the SSE stream (set by run), closed when the stream ends
	config            *core.Config
	fatalErrorHandler atomic.Pointer[interfaces.ErrorFunc] // if set with WithFatalErrorHandler, also told of errors that stop the client
	isRunning         atomic.Bool
	stopped           atomic.Bool
	stopReason        atomic.Pointer[error] // why the client stopped, set by the first stop
	// cancelRequest cancels the context of the SSE request. This is the only way the stream is shut down: the
	// eventsource library watches the request context and, when it is cancelled, closes the stream (so it will
	// not reconnect), aborts any connection or reconnect in progress, and closes the events channel.
	cancelRequest context.CancelFunc
	request       *http.Request   // the SSE request, sent by run
	done          <-chan struct{} // closed when the request is cancelled (nil: never), ending a reconnect wait
	logger        *logrus.Logger
	repository    interfaces.InternalRepository
	policy        core.ReconnectPolicy // how the stream reconnects (see handleStreamError)
	attempts      atomic.Int32         // consecutive failed connections since one last delivered a FeatureHub event
	tracker       *connectionTracker   // follows each connection, for the short-connection rule
	eventID       eventID              // the Last-Event-ID the next connection sends
	serverRetry   atomic.Int64         // the server's SSE retry: delay (a time.Duration), zero if it sent none
}

// headerTimeoutTransport limits how long a request waits for the response headers, and then lets the body (the
// long-lived stream) run without a limit. It sends each request through whatever http.DefaultTransport is at the
// time, so a transport the host has replaced (e.g. to add tracing, or a mock in tests) is always used, and all
// streaming clients share its connection pool.
type headerTimeoutTransport struct {
	timeout time.Duration
}

func (t headerTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(t.timeout, cancel)

	resp, err := http.DefaultTransport.RoundTrip(req.WithContext(ctx))

	if !timer.Stop() {
		// the timer fired, so the request has been (or is about to be) cancelled
		if err == nil {
			resp.Body.Close()
		}
		cancel()
		message := fmt.Sprintf("no response from %s within %s", safe.URL(req.URL.String()), t.timeout)
		if err != nil && !goerrors.Is(err, context.Canceled) {
			// keep the transport's own error (e.g. a DNS failure) if it is not just the cancellation
			own := safe.Error(err)
			return nil, safe.New(message+": "+own.Error(), context.DeadlineExceeded, own)
		}
		return nil, safe.New(message, context.DeadlineExceeded)
	}
	if err != nil {
		cancel()
		return nil, err
	}

	// the request's context must stay alive while the body is read, and is released when the body is closed
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// cancelOnClose cancels a request's context when its response body is closed:
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// eventStreamTransport turns a 200 response with a Content-Type other than text/event-stream into an error (one with
// none is the stream), so it is retried with a backoff like a network error. Without it, a gateway, proxy or captive portal
// answering with an HTML page would look like a stream that opens and ends at once. tracker (if set) is told when
// each request is sent, when its stream opens and ends, and of each FeatureHub event it delivers (see eventWatcher
// and connectionTracker).
//
// eventID (if set) supplies the request's Last-Event-ID, in place of the library's own: the library keeps every
// event's id, whether or not the event could be read.
type eventStreamTransport struct {
	next    http.RoundTripper
	tracker *connectionTracker
	eventID *eventID
}

func (t eventStreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.eventID != nil {
		req = req.Clone(req.Context()) // the library reuses its request's headers
		req.Header.Del("Last-Event-ID")
		if id := t.eventID.last(); id != "" {
			req.Header.Set("Last-Event-ID", id)
		}
	}
	if t.tracker != nil {
		// the short-connection threshold runs from the request, so a server slow to answer can't make a long
		// connection look short
		t.tracker.requestSent()
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	// a 200 with no Content-Type is taken as the stream; only one with another type is a failed connection (the
	// protocol's featurehub_edge.streaming.not_an_event_stream)
	contentType := resp.Header.Get("Content-Type")
	if mediaType, _, parseErr := mime.ParseMediaType(contentType); contentType != "" && (parseErr != nil || mediaType != "text/event-stream") {
		resp.Body.Close()
		return nil, safe.New(safe.URL(req.URL.String()) + " answered with something that is not an event stream (by its Content-Type)")
	}
	if t.tracker != nil {
		t.tracker.streamOpened()
		resp.Body = &eventWatcher{ReadCloser: resp.Body, tracker: t.tracker}
	}
	return resp, nil
}

// healthyEvents are the FeatureHub events that show a connection is working, resetting the count of consecutive
// failed connections (once the connection has lasted the short-connection threshold). bye is one: Edge sends it
// whenever it closes a connection itself, including one that delivered nothing else because the Last-Event-ID was
// current. Not error or failure, so a server that answers and then drops the connection still backs off.
var healthyEvents = map[string]bool{
	string(models.SSEAck): true, string(models.FHFeatures): true, string(models.FHFeature): true,
	string(models.FHDeleteFeature): true, string(models.FHConfig): true, string(models.SSEBye): true,
}

// eventWatcher tells the tracker of each "event:" line naming a healthyEvents event as the stream is read, and
// when the stream ends. It watches the body rather than the events the library delivers because the library
// reports the stream ending on its own goroutine, possibly before the events before it have been handled: the body
// is read before either.
type eventWatcher struct {
	io.ReadCloser
	tracker *connectionTracker
	line    []byte // the start of the current line (only the start is needed)
}

// maxWatchedLine is as much of a line as eventWatcher keeps: enough for "event: delete_feature".
const maxWatchedLine = 64

func (w *eventWatcher) Read(p []byte) (int, error) {
	n, err := w.ReadCloser.Read(p)
	for _, b := range p[:n] {
		if b == '\n' || b == '\r' {
			w.endLine()
		} else if len(w.line) < maxWatchedLine {
			w.line = append(w.line, b)
		}
	}
	if err != nil {
		w.tracker.bodyEnded()
	}
	return n, err
}

func (w *eventWatcher) Close() error {
	w.tracker.bodyEnded()
	return w.ReadCloser.Close()
}

func (w *eventWatcher) endLine() {
	if name, ok := bytes.CutPrefix(w.line, []byte("event:")); ok && healthyEvents[string(bytes.TrimPrefix(name, []byte(" ")))] {
		w.tracker.healthy()
	}
	w.line = w.line[:0]
}

// sseHTTPClient is the HTTP client of a streaming client. It has no overall timeout (the stream is long lived),
// only a limit on waiting for the response headers (connectTimeout: the read timeout only applies once the
// response has started, so without it a server that accepts the connection but never answers would block Connect
// forever); it only accepts an event stream, tells tracker (if set) about each connection, and sends eventID (if set):
func sseHTTPClient(connectTimeout time.Duration, tracker *connectionTracker, eventID *eventID) *http.Client {
	return &http.Client{Transport: eventStreamTransport{next: headerTimeoutTransport{timeout: connectTimeout}, tracker: tracker, eventID: eventID}}
}

// eventsourceLogger sends the eventsource library's connection messages (e.g. reconnects) to the debug log. Their errors
// can quote the URL, API key included, so they are described by safeError, and other text is left out:
type eventsourceLogger struct {
	logger *logrus.Logger
}

func (l eventsourceLogger) Println(v ...interface{}) { l.logger.Debugln(safeArguments(v)...) }
func (l eventsourceLogger) Printf(format string, v ...interface{}) {
	l.logger.Debugf(format, safeArguments(v)...)
}

func safeArguments(arguments []interface{}) []interface{} {
	described := make([]interface{}, len(arguments))
	for i, argument := range arguments {
		switch value := argument.(type) {
		case error:
			described[i] = safeError(value)
		case int, int64, float64, bool, time.Duration:
			described[i] = value
		default:
			described[i] = "(left out)"
		}
	}
	return described
}

// safeError describes a stream's error for a log line or an event, without the URL or the server's answer, which a
// SubscriptionError holds:
func safeError(err error) error {
	if subscriptionErr, ok := goerrors.AsType[eventsource.SubscriptionError](err); ok && subscriptionErr.Code != 0 {
		return safe.New(safe.Status(subscriptionErr.Code))
	}
	if goerrors.Is(err, eventsource.ErrReadTimeout) {
		return safe.New("nothing arrived within the read timeout")
	}
	return safe.Error(err)
}

// New wraps NewStreamingClient (as the default / only implementation):
func New(config *core.Config, repository interfaces.InternalRepository) (*StreamingClient, error) {
	return NewStreamingClient(config, repository)
}

// NewStreamingClient prepares a new StreamingClient with given config. It makes no request: Connect starts the
// connection.
func NewStreamingClient(config *core.Config, repository interfaces.InternalRepository) (*StreamingClient, error) {

	// Check for nil config:
	if config == nil {
		return nil, errors.NewErrBadConfig("Nil config provided")
	}

	// Get the config to self-validate:
	if err := config.Validate(); err != nil {
		return nil, err
	}

	// Set this logger in the models package (they use a global to keep the API simple):
	SetLogger(config.Logger)

	// Put this into a new StreamingClient:
	client := &StreamingClient{
		config:     config,
		logger:     config.Logger,
		repository: repository,
		policy:     config.ReconnectPolicy(),
	}
	client.tracker = newConnectionTracker(func() { client.attempts.Store(0) }, client.logger)

	if readTimeout := config.SSEReadTimeout(); readTimeout <= core.QuietConnectionLimit {
		client.logger.WithField("read_timeout", readTimeout).Warnf("The streaming read timeout should be more than %s: "+
			"FeatureHub may send nothing for that long, so quiet connections will time out and back off", core.QuietConnectionLimit)
	}

	// Prepare a custom HTTP request. Cancelling its context (see cancelRequest) shuts the stream down:
	requestContext, cancelRequest := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(requestContext, "GET", config.FeaturesURL(), nil)
	if err != nil {
		cancelRequest()
		client.logger.WithError(safe.Error(err)).Error("Error preparing request")
		return nil, errors.NewErrBadConfig("the FeatureHub server address or SDK key can't make a URL: " + safe.Error(err).Error())
	}
	client.cancelRequest = cancelRequest
	client.done = requestContext.Done()
	client.request = req
	// the extra headers go with every connection and reconnection (the library reuses this request)
	for name, value := range config.Headers() {
		if !models.ProtocolHeader(name) { // x-featurehub and Last-Event-ID are the SDK's own
			req.Header.Set(name, value)
		}
	}

	return client, nil
}

// run subscribes to the stream, and then handles its events until it ends. The first connection is retried under the
// reconnect policy as any other is (see handleStreamError), so an outage when the application starts is recovered from;
// it is made here, on its own goroutine, so neither Connect nor Close waits for a server that doesn't answer.
//
// The read timeout means a dead connection is detected and reconnected (with the Last-Event-ID) rather than blocking
// forever. The reconnect policy's delay is waited in handleStreamError, so the library's own delay is zero (or the
// server's retry: delay, which handleStreamError allows for).
func (c *StreamingClient) run() {
	if c.request != nil {
		stream, err := eventsource.SubscribeWithRequestAndOptions(c.request,
			eventsource.StreamOptionHTTPClient(sseHTTPClient(c.config.SSEConnectTimeout(), c.tracker, &c.eventID)),
			eventsource.StreamOptionReadTimeout(c.config.SSEReadTimeout()),
			eventsource.StreamOptionInitialRetry(0),
			eventsource.StreamOptionCanRetryFirstConnection(-1), // for as long as the policy does
			eventsource.StreamOptionErrorHandler(c.handleStreamError),
			eventsource.StreamOptionLogger(eventsourceLogger{logger: c.logger}),
		)
		if err != nil {
			// the client has been stopped: closed, or by handleStreamError, which has reported it
			c.logger.WithError(safeError(err)).Debug("The streaming client stopped before it connected")
			return
		}
		c.events = stream.Events
	}
	c.handleEvents()
}

// streaming client does not support server evaluated SSE
func (c *StreamingClient) ContextChange(header string) {
	// empty
}

// reportFatalError reports an error that has stopped the client: to the config (which marks the provider stale,
// or fatal if it has no features yet), and to the handler set on this client, if any (on its own goroutine, so it
// never runs inside Connect). The SDK never stops the host process:
func (c *StreamingClient) reportFatalError(err error, message string, details map[string]interface{}) {
	if override := c.fatalErrorHandler.Load(); override != nil {
		go (*override)(err, message, details)
	}
	c.reportServerStop(err, message, details)
}

// reportServerStop tells the config that the client has stopped for good (see Config.ReportStoppedFrom):
func (c *StreamingClient) reportServerStop(reason error, message string, details map[string]interface{}) {
	if c.config != nil {
		c.config.ReportStoppedFrom(c.repository, reason, message, details)
	} else {
		c.logger.WithError(reason).WithFields(details).Warn(message)
	}
}

// Poll - does nothing, its only used for PassiveRest
func (c *StreamingClient) Poll() error { return nil }

// Connect starts the connection and the handling of its events, and waits for the first features if WaitForData is set:
func (c *StreamingClient) Connect() {
	if c.stopped.Load() {
		c.logger.Warn("StreamingClient has been closed and cannot be restarted")
		return
	}

	// Connect, and handle incoming events (once: a client has one stream):
	if c.isRunning.CompareAndSwap(false, true) {
		c.logger.WithField("server_address", safe.URL(c.config.ServerAddress)).Info("Subscribing to FeatureHub server")
		go c.run()
	}

	// Block until we have some data:
	if c.config.WaitForData != nil {
		deadline := time.Now().Add(*c.config.WaitForData)
		for !c.repository.IsReady() && !c.stopped.Load() && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// Close shuts down the SSE connection and event handlers. A closed client cannot be connected again. The
// client also closes itself if the server tells it to stop (edge.stale), rejects the key or
// server address, or sends an error or failure event.
func (c *StreamingClient) Close() {
	c.stop(errors.ErrClientClosed)
}

// stop stops the client for good, and reports whether this was the first stop. The reason given by the first
// stop is kept, for StopReason. It is stored before stopped is set, so a client seen as stopped has its reason:
func (c *StreamingClient) stop(reason error) bool {
	c.isRunning.Store(false)
	first := c.stopReason.CompareAndSwap(nil, &reason)
	c.stopped.Store(true)
	if c.cancelRequest != nil {
		// the eventsource library closes the stream and releases the connection when the request is cancelled
		c.cancelRequest()
	}
	return first
}

// Stopped reports whether the client has stopped for good: it was closed, the server told it to stop, the
// server rejected the SDK key or server address, or the server sent an error. A stopped client cannot be
// connected again.
func (c *StreamingClient) Stopped() bool {
	return c.stopped.Load()
}

// StopReason returns why the client stopped, or nil if it has not:
func (c *StreamingClient) StopReason() error {
	if reason := c.stopReason.Load(); reason != nil {
		return *reason
	}
	return nil
}

// WithFatalErrorHandler configures an error handler which will be called for asynchronous fatal errors:
func (c *StreamingClient) WithFatalErrorHandler(fatalErrorFunc interfaces.ErrorFunc) *StreamingClient {
	c.fatalErrorHandler.Store(&fatalErrorFunc)
	return c
}
