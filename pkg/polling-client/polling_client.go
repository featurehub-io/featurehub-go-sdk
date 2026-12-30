package pollingclient

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	fherrors "github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/sirupsen/logrus"
)

var defaultRequestTimeout time.Duration = core.EnvOrDefaultDuration("FEATUREHUB_POLLING_REQ_TIMEOUT", 8*time.Second)

// PollingServiceProvider is a factory for creating a PollingService.
// Replace it (e.g., in tests) to inject a custom or mock implementation.
var PollingServiceProvider func(
	url string,
	frequency time.Duration,
	requestTimeout time.Duration,
	callback FeaturesFunc,
	logger *logrus.Logger,
) PollingService = func(url string, frequency, requestTimeout time.Duration, callback FeaturesFunc, logger *logrus.Logger) PollingService {
	return newPollingBase(url, frequency, requestTimeout, callback, logger)
}

// FeatureHubPollingClient implements interfaces.EdgeClient using periodic HTTP GET requests.
// It supports two modes:
//
//   - Active (EdgeActiveRest): polls on a timer that fires at the configured interval.
//     FeatureHub may replace the interval (shorter or longer) with a pollInterval in its response.
//   - Passive (EdgePassiveRest): polls on-demand via Poll(); subsequent calls return
//     immediately until the cache has expired.
type FeatureHubPollingClient struct {
	config     *core.Config
	repository interfaces.InternalRepository
	polling    PollingService
	logger     *logrus.Logger

	mu                      sync.Mutex
	startable               bool
	active                  bool
	connected               bool // Connect has been called
	currentTimer            *time.Timer
	whenPollingCacheExpires time.Time
	once                    bool  // the interval is 0: poll once, and never again (whatever a pollInterval says)
	stopReason              error // why the client stopped, set by the first stop

	contextMu     sync.Mutex // makes context changes take turns
	context       *string    // the context last asked for with ContextChange (nil: none yet)
	contextLoaded bool       // its features have been delivered
}

var _ interfaces.EdgeClient = (*FeatureHubPollingClient)(nil)

// NewPollingClient creates a FeatureHubPollingClient from the provided config.
// config.EdgeType() must be core.EdgeActiveRest or core.EdgePassiveRest.
func NewPollingClient(config *core.Config, repository interfaces.InternalRepository) (*FeatureHubPollingClient, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}

	active := config.EdgeType() != models.EdgePassiveRest

	c := &FeatureHubPollingClient{
		config:                  config,
		repository:              repository,
		logger:                  config.Logger,
		startable:               true,
		active:                  active,
		whenPollingCacheExpires: time.Now().Add(-time.Millisecond * 100), // expired immediately
		once:                    config.Timeout() == 0,
	}

	c.polling = PollingServiceProvider(
		config.PollingFeaturesURL(),
		config.Timeout(),
		defaultRequestTimeout,
		c.response,
		config.Logger,
	)
	// the extra headers, for a polling service that can send them (a replaced PollingServiceProvider's may not)
	if headers, ok := c.polling.(interface{ ExtraHeaders(map[string]string) }); ok {
		headers.ExtraHeaders(config.Headers())
	}
	if base, ok := c.polling.(*PollingBase); ok {
		base.beforeStop = config.AwaitContextChange
	}

	return c, nil
}

// Connect implements interfaces.EdgeClient. It performs an initial synchronous poll
// and, if in active mode, schedules subsequent polls on a timer.
// It doesn't wait for the features if that fails: Init does, no longer than it should.
func (c *FeatureHubPollingClient) Connect() {
	c.mu.Lock()
	if !c.startable {
		c.mu.Unlock()
		return
	}
	// The first Connect only polls if nothing else has: a context change, or a read, may have got in first
	seen := 0
	if c.connected {
		seen = c.finishedPolls()
	}
	c.connected = true
	if seen == c.finishedPolls() {
		c.claimInterval() // (otherwise no request is made, so the features get no fresher)
	}
	c.mu.Unlock()

	c.pollAfter(seen, nil, nil)
}

// claimInterval takes the interval for a poll about to be made, with passive polling: a read as it finishes, but before
// scheduleNextPoll has set the expiry again, would otherwise make another. With an interval of 0 there is no other poll.
// mu must be held:
func (c *FeatureHubPollingClient) claimInterval() {
	switch {
	case c.active:
	case c.once:
		c.whenPollingCacheExpires = neverExpires
	default:
		c.whenPollingCacheExpires = time.Now().Add(c.polling.Frequency())
	}
}

// Poll triggers an immediate poll, respecting active/passive semantics (and an interval of 0, which polls once):
//   - Active: no-op if a timer is already pending or a poll is in flight.
//   - Passive: no-op if the cache has not yet expired, or a poll is in flight.
func (c *FeatureHubPollingClient) Poll() error {
	c.mu.Lock()

	if !c.startable {
		c.mu.Unlock()
		return fherrors.NewErrBadConfig("polling stopped: the client was closed, or the server rejected the key or told it to stop")
	}

	// An interval of 0: the one poll has been made.
	if c.once && c.whenPollingCacheExpires.Equal(neverExpires) {
		c.mu.Unlock()
		return nil
	}

	// Active: a timer or in-flight poll already covers the next poll.
	if c.active && (c.currentTimer != nil || c.polling.Busy()) {
		c.mu.Unlock()
		return nil
	}

	// Passive: the cache is still fresh, or a poll in flight will refresh it. Otherwise the interval is taken by this
	// poll at once (it sets the expiry again when it finishes), so many reads together make one request.
	if !c.active {
		if c.polling.Busy() || time.Now().Before(c.whenPollingCacheExpires) {
			c.mu.Unlock()
			return nil
		}
		c.claimInterval()
	}
	seen := c.finishedPolls()

	c.mu.Unlock()

	go c.pollAfter(seen, nil, nil)
	return nil
}

// ContextChange updates the x-featurehub context header and triggers an immediate poll.
// Used for server-side feature evaluation when the user's own attributes change. Asked for the current context again, it does
// nothing if its features have arrived; the poll joins its request if that is in flight, and is a new request if it
// failed (the protocol's polling_transport.context_changed.same_context).
func (c *FeatureHubPollingClient) ContextChange(header string) {
	c.contextMu.Lock()
	defer c.contextMu.Unlock()

	c.mu.Lock()
	if c.context == nil || *c.context != header {
		c.context, c.contextLoaded = &header, false
	}
	c.mu.Unlock()
	c.polling.AttributeHeader(header) // (changes nothing for the current header)

	// counted after the header is set, so only a poll for this context can finish after it, and before contextLoaded is
	// read, so a poll that finishes in between is seen by one or the other
	seen := c.finishedPolls()
	if retrying, ok := c.polling.(interface{ Retry() int }); ok {
		seen = retrying.Retry()
	}
	c.mu.Lock()
	wanted := c.startable && !c.contextLoaded
	if wanted {
		c.claimInterval()
	}
	c.mu.Unlock()
	if wanted {
		go c.pollAfter(seen, nil, nil)
	}
}

// RequestFailed implements interfaces.RequestReporter. (A replaced PollingServiceProvider's service may not say.)
func (c *FeatureHubPollingClient) RequestFailed() error {
	if polling, ok := c.polling.(interface{ Failure() error }); ok {
		return polling.Failure()
	}
	return nil
}

// Stopped reports whether the client has stopped for good: it was closed, the server told it to stop (236),
// or the server rejected the API key or server address. A stopped client never polls again.
func (c *FeatureHubPollingClient) Stopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.startable
}

// StopReason returns why the client stopped, or nil if it has not:
func (c *FeatureHubPollingClient) StopReason() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.startable {
		return nil
	}
	if c.stopReason == nil {
		return fherrors.ErrClientClosed
	}
	return c.stopReason
}

// Close stops the polling client and any pending timers.
func (c *FeatureHubPollingClient) Close() {
	c.stopFor(fherrors.ErrClientClosed)
}

// stopFor stops the client for good, and reports whether this was the first stop. The reason given by the first
// stop is kept, for StopReason:
func (c *FeatureHubPollingClient) stopFor(reason error) bool {
	c.mu.Lock()
	first := c.startable
	if first {
		c.startable = false
		c.stopReason = reason
	}
	c.mu.Unlock()
	c.stop()
	return first
}

func (c *FeatureHubPollingClient) stop() {
	c.mu.Lock()
	timer := c.currentTimer
	c.currentTimer = nil
	c.mu.Unlock()

	if timer != nil {
		timer.Stop()
	}
	c.polling.Stop()
}

// neverExpires is a passive cache expiry that never comes: polling once (an interval of 0).
var neverExpires = time.Now().AddDate(1000, 0, 0)

// isFatalStatus reports whether an HTTP status means polling can never succeed: any 4xx (429 included, as
// FeatureHub's APIs never retry one) - a bad or unknown API key, or a server address that points somewhere other
// than FeatureHub.
func isFatalStatus(status int) bool {
	return status >= 400 && status < 500
}

// sharedPolling is a polling service whose callers can share a poll that has just finished (see PollingBase.PollAfter).
// A replaced PollingServiceProvider's may not be one: its callers only share a poll in flight.
type sharedPolling interface {
	Finished() int
	PollAfter(seen int) (bool, error)
}

// finishedPolls is how many polls have finished, to give to pollAfter:
func (c *FeatureHubPollingClient) finishedPolls() int {
	if shared, ok := c.polling.(sharedPolling); ok {
		return shared.Finished()
	}
	return 0
}

// pollFunc performs one poll cycle and schedules the next one if appropriate.
// resolve/reject are optional callbacks for callers that need notification.
func (c *FeatureHubPollingClient) pollFunc(resolve func(), reject func(error)) {
	c.pollAfter(c.finishedPolls(), resolve, reject)
}

// pollAfter is pollFunc, sharing the result of any poll that has finished since seen had:
func (c *FeatureHubPollingClient) pollAfter(seen int, resolve func(), reject func(error)) {
	// Only the caller that made the request schedules the next poll, not those that shared it.
	var pollingBusy bool
	var err error
	if shared, ok := c.polling.(sharedPolling); ok {
		var made bool
		made, err = shared.PollAfter(seen)
		pollingBusy = !made
	} else {
		pollingBusy = c.polling.Busy()
		err = c.polling.Poll()
	}
	if err != nil {
		if httpErr, ok := errors.AsType[*HTTPError](err); ok && isFatalStatus(httpErr.StatusCode) {
			// Fatal: the API key is invalid or not found, or the server address is wrong — stop polling for good.
			message := "The server refused the request (check the server address and API key), stopping polling."
			if httpErr.StatusCode == http.StatusNotFound {
				message = "The API key provided does not exist, stopping polling."
			}
			// a concurrent poll (e.g. from ContextChange) can get the same response; only the first stop reports it
			reason := fherrors.NewStopReason(fherrors.ErrKeyRejected, fmt.Sprintf("status %d: %s", httpErr.StatusCode, httpErr.Message))
			if c.stopFor(reason) {
				c.config.ReportStoppedFrom(c.repository, reason, message, map[string]interface{}{"status": httpErr.StatusCode})
			}

			if reject != nil {
				reject(err)
			}
			return
		}

		if c.Stopped() { // closed while waiting for the answer
			if reject != nil {
				reject(err)
			}
			return
		}

		// Transient error (503, network issue, etc.) — schedule a retry.
		message := "Poll failed, will retry"
		if c.once {
			message = "Poll failed (with a polling interval of 0 it is not retried)"
		}
		c.logger.WithError(safe.Error(err)).Warn(message)
		// we pass the resolve, reject on to the next scheduled poll so we get a callback when
		// it is successful or fails out completey.
		if !pollingBusy {
			c.scheduleNextPoll(resolve, reject)
		}
		return
	}

	// 236: the server has told us to stop (the same as SSE edge.stale). Stop for good - Connect, Poll and
	// ContextChange will no longer poll:
	if c.polling.Stopped() {
		reason := fherrors.NewStopReason(fherrors.ErrServerRequestedStop, "status 236")
		if c.stopFor(reason) {
			c.config.ReportStoppedFrom(c.repository, reason, "The FeatureHub server has requested that we stop polling (236)", map[string]interface{}{"status": 236})
		}

		if resolve != nil {
			resolve()
		}
		return
	}

	// there was no error, everything OK. If the poll wasn't active before we started then
	// we initiated the poll, then we have to now schedule the next one (if appropriate)
	if !pollingBusy {
		c.scheduleNextPoll(nil, nil)
	}

	// signal back that everything is OK
	if resolve != nil {
		resolve()
	}
}

// scheduleNextPoll sets up the timer for the next active poll, or records the passive cache expiry time: the full
// polling interval (or FeatureHub's pollInterval that replaced it) after this poll finished, whether it
// succeeded or failed, so a failure never becomes a tight retry loop.
func (c *FeatureHubPollingClient) scheduleNextPoll(
	resolve func(),
	reject func(error),
) {
	frequency := c.polling.Frequency()

	if c.once {
		// a polling interval of 0 polls once: no timer, and the passive cache never expires (a pollInterval from the
		// server doesn't change that)
		c.mu.Lock()
		c.whenPollingCacheExpires = neverExpires
		c.mu.Unlock()
		return
	}

	if c.active && frequency > 0 {
		c.mu.Lock()
		defer c.mu.Unlock()

		// don't schedule anything once stopped (closed, or stopped by the server - see pollFunc)
		if !c.startable {
			return
		}

		// only ever have one pending timer, otherwise concurrent polls (e.g. from ContextChange) multiply them
		if c.currentTimer != nil {
			c.currentTimer.Stop()
		}

		var timer *time.Timer
		timer = time.AfterFunc(frequency, func() {
			c.mu.Lock()
			if c.currentTimer != timer {
				// this timer was replaced or cancelled
				c.mu.Unlock()
				return
			}
			c.currentTimer = nil
			c.mu.Unlock()
			c.pollFunc(resolve, reject)
		})
		c.currentTimer = timer
	} else if !c.active {
		c.mu.Lock()
		expires := time.Now().Add(frequency)
		c.whenPollingCacheExpires = expires
		c.mu.Unlock()
		c.logger.WithField("expires", expires).Trace("Passive poll: cache expiry set")
	}
}

// response is the callback invoked by PollingBase with a decoded server response.
// It flattens features from all environments and pushes them to the repository.
func (c *FeatureHubPollingClient) response(environments []*models.FeatureEnvironmentCollection, header string) {
	if len(environments) == 0 {
		reason := fherrors.NewStopReason(fherrors.ErrNoEnvironments, "")
		if c.stopFor(reason) {
			c.config.ReportStoppedFrom(c.repository, reason, "No environments returned, stopping polling.", nil)
		}
		return
	}

	var features []*models.FeatureState
	for _, env := range environments {
		if env == nil {
			continue
		}
		for _, f := range env.Features {
			f.EnvironmentID = env.ID
			features = append(features, f)
		}
	}

	interfaces.ProcessFeaturesFor(c.repository, header, features)

	c.mu.Lock()
	if c.context != nil && *c.context == header {
		c.contextLoaded = true
	}
	c.mu.Unlock()
}
