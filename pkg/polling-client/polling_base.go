package pollingclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/sirupsen/logrus"
)

// FeaturesFunc is called with the parsed response from a successful poll, and the x-featurehub header (the
// context, "" for none) it was requested with. It is only called while that header is still the current one.
type FeaturesFunc func(environments []*models.FeatureEnvironmentCollection, header string)

// PollingService is the interface for the low-level HTTP polling mechanism.
type PollingService interface {
	Frequency() time.Duration
	Poll() error
	Stop()
	Stopped() bool
	AttributeHeader(header string)
	Busy() bool
	AwaitingFirstPollResult() bool
}

// HTTPError carries an HTTP status code from a failed poll response, allowing
// callers to distinguish fatal (4xx) from transient errors. Its message is the status's standard text, never the server's.
type HTTPError struct {
	StatusCode int
	Message    string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
}

// SafeText marks the error's text as safe to log:
func (e *HTTPError) SafeText() {}

// PollingBase implements PollingService and handles the low-level HTTP GET polling.
// Concurrent calls to Poll() while a poll is already in flight will coalesce:
// they block and share the result of the single in-flight request.
//
// Hooks (Preload, Postload, Postdecode) are function fields that can be
// replaced to intercept or short-circuit the poll lifecycle.
type PollingBase struct {
	// Preload is called before the HTTP request is sent.
	// Return true to abort the poll without error.
	Preload func(req *http.Request, url string) bool

	// Postload is called immediately after receiving the HTTP response.
	// Return true to abort further processing without error.
	Postload func(resp *http.Response) bool

	// Postdecode is called after the response body has been decoded into environments.
	// Return true to suppress the callback (features will not be delivered to the repository).
	Postdecode func(environments []*models.FeatureEnvironmentCollection) bool

	// beforeStop, if set, is called before an answer that would stop polling for good (a 4xx, a 236, or no environments) is
	// checked against the current header: it waits for a change of context that has begun, but not reached AttributeHeader.
	beforeStop func()

	url        string
	frequency  time.Duration // the polling interval: configured, unless FeatureHub's pollInterval replaced it
	configured time.Duration // the polling interval set in the config
	callback   FeaturesFunc
	logger     *logrus.Logger
	client     *http.Client

	// applyMu makes AttributeHeader wait while a response is checked against the current header and delivered, so
	// that a response for a context is never delivered after the context has changed
	applyMu                 sync.Mutex
	mu                      sync.Mutex
	stopped                 bool
	header                  string
	cancel                  context.CancelFunc // cancels the last request made
	changes                 int                // counts changes of the header: an answer for one is only used if there has been none since
	extraHeaders            map[string]string
	shaHeader               string
	etag                    string
	busy                    bool
	awaitingFirstPollResult bool
	waiters                 []chan error
	finished                int   // how many polls have finished, whatever they came to (see PollAfter)
	lastErr                 error // what the last of them came to
	failure                 error // lastErr, until the header changes or the request is wanted again (see Retry)
}

var _ PollingService = (*PollingBase)(nil)

func newPollingBase(
	url string,
	frequency time.Duration,
	requestTimeout time.Duration,
	callback FeaturesFunc,
	logger *logrus.Logger,
) *PollingBase {
	pb := &PollingBase{
		url:                     url,
		frequency:               frequency,
		configured:              frequency,
		callback:                callback,
		shaHeader:               "0",
		awaitingFirstPollResult: true,
		client:                  &http.Client{Timeout: requestTimeout},
		logger:                  logger,
	}
	pb.Preload = func(_ *http.Request, _ string) bool { return false }
	pb.Postload = func(_ *http.Response) bool { return false }
	pb.Postdecode = func(_ []*models.FeatureEnvironmentCollection) bool { return false }
	return pb
}

// Frequency returns the current polling frequency (FeatureHub's pollInterval may replace the configured one).
func (b *PollingBase) Frequency() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.frequency
}

// Stopped reports whether Stop has been called.
func (b *PollingBase) Stopped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopped
}

// Busy reports whether a poll is currently in flight.
func (b *PollingBase) Busy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.busy
}

// AwaitingFirstPollResult reports whether no poll has successfully completed yet.
func (b *PollingBase) AwaitingFirstPollResult() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.awaitingFirstPollResult
}

// ExtraHeaders sets the headers sent with every poll (see core.Config.WithHeader). The SDK's own x-featurehub and
// if-none-match headers win over extra headers of the same name.
func (b *PollingBase) ExtraHeaders(headers map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.extraHeaders = headers
}

// AttributeHeader sets the x-featurehub context header and recomputes its SHA-256
// hash, as lowercase hex (used as the contextSha query parameter).
//
// A new header drops the ETag, which belongs to the context it was received for (otherwise the server would
// answer the new context's first poll with a 304), and a poll in flight for the old header is repeated for the new
// one rather than delivered, and cancelled so that the new one needn't wait for it. Whatever its answer, a rejection of the old context doesn't stop the new one's.
func (b *PollingBase) AttributeHeader(header string) {
	b.applyMu.Lock()
	defer b.applyMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if header != b.header {
		b.etag = ""
		b.changes++
		b.failure = nil
		if b.cancel != nil {
			b.cancel()
		}
	}
	b.header = header
	b.shaHeader = models.ContextSHA(header) // lowercase hex, as every FeatureHub SDK sends it
}

// Stop marks the poller as stopped and unblocks any waiting callers with an error.
func (b *PollingBase) Stop() {
	b.mu.Lock()
	b.stopped = true
	b.busy = false
	waiters := b.waiters
	b.waiters = nil
	b.mu.Unlock()

	for _, ch := range waiters {
		ch <- fmt.Errorf("polling stopped")
		close(ch)
	}
}

// Poll performs a single HTTP GET poll. If a poll is already in flight, the caller
// blocks and receives the same result when the in-flight request completes.
func (b *PollingBase) Poll() error {
	_, err := b.poll(nil)
	return err
}

// Finished is how many polls have finished, for PollAfter.
func (b *PollingBase) Finished() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.finished
}

// Retry is Finished for a caller that wants the features of the current header again: until the poll it goes on to make
// (with PollAfter) or share has finished, the last one's failure is no longer current (see Failure).
func (b *PollingBase) Retry() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failure = nil
	return b.finished
}

// Failure is why the last poll for the current header failed, or nil if it did not, or another is wanted.
func (b *PollingBase) Failure() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failure
}

// PollAfter is Poll for a caller that decided to poll when seen polls had finished: if another has finished since, it
// shares that one's result, as if it had joined it in flight, so callers starting together make one request however
// they are scheduled. (A poll only finishes for the header that is current, so it is for the caller's or a later one.)
// It reports whether it made the request itself.
func (b *PollingBase) PollAfter(seen int) (bool, error) {
	return b.poll(&seen)
}

// poll is Poll, or PollAfter if seen is set:
func (b *PollingBase) poll(seen *int) (bool, error) {
	b.mu.Lock()

	if b.busy {
		ch := make(chan error, 1)
		b.waiters = append(b.waiters, ch)
		b.mu.Unlock()
		return false, <-ch
	}

	if b.stopped {
		b.mu.Unlock()
		return false, nil
	}

	if seen != nil && b.finished != *seen {
		defer b.mu.Unlock()
		return false, b.lastErr
	}

	b.busy = true
	b.mu.Unlock()

	// A poll whose context changed while it was in flight is made again for the new context, whatever it came to (a
	// rejection was the old context's): the change's own poll joined this one, so nothing
	// else would fetch it. The changes are checked as busy is cleared, so a change is either seen here or polls itself.
	var err error
	for {
		var changes int
		changes, err = b.doPoll()
		b.mu.Lock()
		if b.stopped || b.changes == changes {
			break
		}
		b.mu.Unlock()
		b.logger.Debug("The context changed while polling: polling again for the new one")
	}

	b.busy = false
	b.awaitingFirstPollResult = false
	b.finished++
	b.lastErr, b.failure = err, err
	waiters := b.waiters
	b.waiters = nil
	b.mu.Unlock()

	for _, ch := range waiters {
		ch <- err
		close(ch)
	}

	return true, err
}

// doPoll makes one request, and returns how often the header had changed when it was made:
func (b *PollingBase) doPoll() (int, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.mu.Lock()
	b.cancel = cancel
	request := pollRequest{ctx: ctx, header: b.header, shaHeader: b.shaHeader, etag: b.etag, extraHeaders: b.extraHeaders, changes: b.changes}
	b.mu.Unlock()
	// one whose transport can't be cancelled is abandoned: whatever its answer, it is for an earlier context, and ignored
	answer := make(chan error, 1)
	go func() { answer <- b.pollFor(request) }()
	select {
	case err := <-answer:
		return request.changes, err
	case <-ctx.Done():
		return request.changes, ctx.Err()
	}
}

// pollRequest is what a request is made with:
type pollRequest struct {
	ctx                     context.Context // done once the context has changed
	header, shaHeader, etag string
	extraHeaders            map[string]string
	changes                 int
}

// pollFor makes a request, and applies its answer if the header has not changed since. No error it returns, nor
// anything it logs, has the URL's query, user or password, the key, or the server's own text.
func (b *PollingBase) pollFor(request pollRequest) error {
	// contextSha and sdk_version follow the API keys, in that order (the base URL already has ?apiKey=...)
	pollURL := b.url
	params := models.EdgeParameters(request.shaHeader)
	for i := 0; i+1 < len(params); i += 2 {
		pollURL += "&" + models.EncodeQueryComponent(params[i]) + "=" + models.EncodeQueryComponent(params[i+1])
	}

	req, err := http.NewRequestWithContext(request.ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return safe.Error(err)
	}

	for name, value := range request.extraHeaders {
		if !models.ProtocolHeader(name) {
			req.Header.Set(name, value)
		}
	}
	// the SDK's own headers win over extra headers of the same name
	if request.header != "" {
		req.Header.Set("x-featurehub", request.header)
	}
	if request.etag != "" {
		req.Header.Set("if-none-match", request.etag)
	}

	if b.Preload(req, pollURL) {
		return nil
	}

	b.logger.WithField("url", safe.URL(pollURL)).Trace("Polling FeatureHub server")

	resp, err := b.client.Do(req)
	// if we have an error, we have no Body is the assumption
	if err != nil {
		return safe.Error(err)
	}
	defer resp.Body.Close()

	if b.Postload(resp) {
		return nil
	}

	if resp.StatusCode == http.StatusNotModified {
		return nil
	}

	// 236 = server signals no further updates will occur (equivalent to SSE edge.stale)
	stale := resp.StatusCode == 236

	if resp.StatusCode != http.StatusOK && !stale {
		if isFatalStatus(resp.StatusCode) {
			b.awaitHeader()
		}
		return &HTTPError{
			StatusCode: resp.StatusCode,
			Message:    http.StatusText(resp.StatusCode),
		}
	}

	// A 236 whose features can't be read (an empty body included) is an ordinary failure, not a stop: they would never be
	// asked for again.
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return safe.Error(err)
	}
	var environments []*models.FeatureEnvironmentCollection
	if err := json.Unmarshal(body, &environments); err != nil {
		return safe.Error(err)
	}

	suppressed := b.Postdecode(environments)
	if stale || len(environments) == 0 {
		b.awaitHeader()
	}

	// applied only if the context is still the one it was requested for (Poll then polls again), and nothing has stopped
	// polling. The ETag is only kept with the features: a 304 for features that were never delivered would lose them.
	b.applyMu.Lock()
	defer b.applyMu.Unlock()
	// a 236 with no features is just the stop; an empty list on a normal response means there is nothing to poll
	deliver := !suppressed && (!stale || len(environments) > 0)
	b.mu.Lock()
	current := b.changes == request.changes && !b.stopped
	if current && deliver {
		b.etag = resp.Header.Get("ETag")
	}
	if current && stale {
		b.stopped = true
	}
	b.mu.Unlock()
	if !current {
		return nil
	}

	// only a 200 or 236 body may change the interval (never Cache-Control, which is for HTTP caches): the smallest
	// of the environments' pollIntervals, or the configured interval again when there is none
	b.applyPollInterval(environments)
	if deliver {
		b.callback(environments, request.header)
	}
	return nil
}

// awaitHeader calls beforeStop:
func (b *PollingBase) awaitHeader() {
	if b.beforeStop != nil {
		b.beforeStop()
	}
}

// applyPollInterval sets the polling frequency from a 200 or 236 response's environments (the protocol's
// featurehub_edge.polling.poll_interval): the smallest pollInterval of at least 5 seconds (1 in test mode), or the
// configured interval when none is. Cache-Control max-age is never read.
func (b *PollingBase) applyPollInterval(environments []*models.FeatureEnvironmentCollection) {
	frequency := b.configured
	if interval, ok := models.ServerPollInterval(environments, limits.ServerPollIntervalFloor()); ok {
		frequency = interval
	}
	b.mu.Lock()
	changed := b.frequency != frequency
	b.frequency = frequency
	b.mu.Unlock()
	if changed {
		b.logger.WithField("frequency", frequency).Debug("The polling interval changed (FeatureHub's pollInterval)")
	}
}
