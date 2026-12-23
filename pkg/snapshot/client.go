package snapshot

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/core"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/models"
	"github.com/sirupsen/logrus"
)

// Client is an edge client that gets the features from a snapshot server (see NewHandler) rather than from
// FeatureHub: it polls the server (ActiveRest), or refreshes when features are read and the last response is older
// than the interval (PassiveRest).
//
//   - With SendContext, the evaluation context given to Init is sent as query parameters (a list being a repeated
//     parameter), added to any already in the URL, so the server evaluates the features for it.
//   - Each response is loaded as a full set of features. Its ETag is sent back as If-None-Match (for the same
//     URL), so the server can answer 304 Not Modified while the features are unchanged.
//   - A 4xx response (other than 429) means the server has rejected the request: the client stops for
//     good, and reports it as a fatal error. Other errors are logged, and a later request retries.
type Client struct {
	config     *core.Config
	options    core.SnapshotOptions
	repository interfaces.InternalRepository
	logger     *logrus.Logger
	httpClient *http.Client
	url        *url.URL
	active     bool          // polling on a timer, rather than refreshing on read
	interval   time.Duration // the poll interval, and how long a response is fresh

	ctx    context.Context // cancelled by Close, which aborts a request in progress
	cancel context.CancelFunc

	requestMu   sync.Mutex // one request at a time
	mu          sync.Mutex // guards the fields below
	etag        string     // the ETag of the last features loaded
	etagURL     string     // the request URL etag belongs to
	changes     int        // counts context changes: an ETag from before one is not sent
	etagChanges int        // changes when etag's request was made
	context     string     // the context (its header) last asked for
	loaded      bool       // that context's features have been loaded
	nextAllowed time.Time  // before this, an unforced request does nothing
	started     bool       // Connect has been called
	finished    int        // how many requests have finished for the context they were made for, whatever they came to
	before      int        // finished, when the context last changed
	timer       *time.Timer

	stopped    atomic.Bool
	stopReason atomic.Pointer[error]
}

// NewClient makes a snapshot client for config (whose Snapshot options must be set) and its repository.
func NewClient(config *core.Config, repository interfaces.InternalRepository) (*Client, error) {
	if config.Snapshot == nil {
		return nil, errors.NewErrBadConfig("the config has no snapshot options")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	// a fragment is never sent, and the query's invalid characters are encoded, as url.Parse refuses some
	snapshotURL, _, _ := strings.Cut(config.Snapshot.URL, "#")
	if base, query, ok := strings.Cut(snapshotURL, "?"); ok {
		snapshotURL = base + "?" + models.CleanQuery(query)
	}
	parsed, err := url.Parse(snapshotURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, errors.NewErrBadConfig(fmt.Sprintf("invalid snapshot URL %q", config.Snapshot.URL))
	}

	httpClient := config.Snapshot.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	logger := config.Logger
	if logger == nil {
		logger = logrus.StandardLogger()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		config:     config,
		options:    *config.Snapshot,
		repository: repository,
		logger:     logger,
		httpClient: httpClient,
		url:        parsed,
		active:     config.EdgeType() == models.EdgeActiveRest,
		interval:   config.Timeout(),
		ctx:        ctx,
		cancel:     cancel,
	}, nil
}

// Connect makes the first request (in the background if the repository already has features), and in polling
// mode schedules the next one.
func (c *Client) Connect() {
	c.mu.Lock()
	if c.started || c.stopped.Load() {
		c.mu.Unlock()
		return
	}
	c.started = true
	seen := c.before
	c.mu.Unlock()

	first := func() {
		// unless a read or a context change has got in first
		if err := c.requestAfter(seen); err != nil {
			c.logger.WithError(err).Error("featurehub: could not fetch the feature snapshot")
		}
		c.scheduleNext()
	}
	if c.repository.IsReady() {
		go first()
	} else {
		first()
	}
}

// Poll refreshes the features if the last response is older than the interval (passive mode only; polling mode
// polls on its own). It does nothing while a request is in progress.
func (c *Client) Poll() error {
	if c.active || c.stopped.Load() || c.interval <= 0 {
		return nil // an interval of 0 polls once (Connect's request), and never refreshes
	}
	go func() {
		if err := c.requestUnlessBusy(); err != nil {
			c.logger.WithError(err).Error("featurehub: could not refresh the feature snapshot")
		}
	}()
	return nil
}

// ContextChange fetches the features for the new context (the config's ContextAttributes, whose x-featurehub header
// is given) straight away, and forgets the ETag: only a full set answers a context change, not a 304. Asked for the
// current context again, it does nothing if its features have been loaded, waits for its request if that is in
// progress, and makes a new one if it failed. Before Connect it requests nothing, as Connect's first request uses the
// context.
func (c *Client) ContextChange(header string) {
	if !c.options.SendContext {
		return
	}
	c.mu.Lock()
	if c.context != header {
		c.context, c.loaded = header, false
		c.before = c.finished
		c.changes++
	}
	wanted, seen := c.started && !c.loaded, c.finished
	c.mu.Unlock()
	if !wanted {
		return
	}
	go func() {
		if err := c.requestAfter(seen); err != nil {
			c.logger.WithError(err).Error("featurehub: could not fetch the feature snapshot for the new context")
		}
	}()
}

// Close stops the client for good, aborting a request in progress.
func (c *Client) Close() {
	c.stop(errors.ErrClientClosed)
}

// Stopped reports whether the client has stopped for good (closed, or the server rejected its requests).
func (c *Client) Stopped() bool {
	return c.stopped.Load()
}

// StopReason returns why the client stopped, or nil if it has not.
func (c *Client) StopReason() error {
	if reason := c.stopReason.Load(); reason != nil {
		return *reason
	}
	return nil
}

// stop stops the client, and reports whether this was the first stop (whose reason is kept):
func (c *Client) stop(reason error) bool {
	first := c.stopReason.CompareAndSwap(nil, &reason)
	c.stopped.Store(true)
	c.cancel()
	c.mu.Lock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
	return first
}

// scheduleNext schedules the next poll (polling mode) the full interval after this one finished, whether it
// succeeded or failed, so a failure never becomes a tight retry loop. Each poll is scheduled once the previous one
// has finished and is forced, so none is skipped as still fresh.
func (c *Client) scheduleNext() {
	if !c.active || c.stopped.Load() || c.interval <= 0 {
		return // an interval of 0 polls once (Connect's request)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timer = time.AfterFunc(c.interval, func() {
		if err := c.request(true); err != nil {
			c.logger.WithError(err).Error("featurehub: could not fetch the feature snapshot")
		}
		c.scheduleNext()
	})
}

// RequestURL is the URL requested: the snapshot URL, with the context's attributes as query parameters if
// SendContext is set and there are any (the snapshot protocol's client.request.url_construction). They are sorted by
// name, after the URL's own parameters, and each replaces a parameter of the same name in the URL. Every FeatureHub SDK
// builds the same URL, so a cache in front of the snapshot server keeps one copy.
func (c *Client) RequestURL() string {
	requestURL, _ := c.requestFor()
	return requestURL
}

// requestFor is the URL to request for the current context, and the context's x-featurehub header (recorded with
// the features it gets, "" if no context is sent):
func (c *Client) requestFor() (string, string) {
	if !c.options.SendContext {
		return c.url.String(), ""
	}
	attributes := c.config.ContextAttributes()
	return c.requestURLFor(attributes), models.HeaderFromAttributes(attributes)
}

// requestURLFor is the URL to request for a context's attributes (see RequestURL):
func (c *Client) requestURLFor(attributes map[string][]string) string {
	names := make(map[string]string, len(attributes)) // encoded name to name
	for name, values := range attributes {
		if len(values) > 0 {
			names[models.EncodeQueryComponent(name)] = name
		}
	}
	if len(names) == 0 {
		return c.url.String()
	}

	parts := models.QueryWithout(c.url.RawQuery, func(name string) bool {
		_, replaced := attributes[name]
		return replaced
	})
	for _, encoded := range slices.Sorted(maps.Keys(names)) {
		for _, value := range attributes[names[encoded]] {
			parts = append(parts, encoded+"="+models.EncodeQueryComponent(value))
		}
	}
	withContext := *c.url
	withContext.RawQuery = strings.Join(parts, "&")
	return withContext.String()
}

// requestUnlessBusy makes an unforced request, unless one is already in progress:
func (c *Client) requestUnlessBusy() error {
	if !c.requestMu.TryLock() {
		return nil
	}
	defer c.requestMu.Unlock()
	return c.requestLocked(false)
}

// request fetches the features, unless the last response is still fresh and force is false. A forced request
// waits for one in progress.
func (c *Client) request(force bool) error {
	c.requestMu.Lock()
	defer c.requestMu.Unlock()
	return c.requestLocked(force)
}

// requestAfter makes a forced request for a caller that decided to when seen requests had finished, unless one for the
// current context has finished since, whatever it came to: callers asking together share one request, and its failure.
func (c *Client) requestAfter(seen int) error {
	c.requestMu.Lock()
	defer c.requestMu.Unlock()
	c.mu.Lock()
	shared := c.loaded || c.finished != seen
	c.mu.Unlock()
	if shared {
		return nil
	}
	return c.requestLocked(true)
}

// requestLocked makes a request, unless the last response is still fresh and force is false. requestMu must be held.
func (c *Client) requestLocked(force bool) error {
	if c.stopped.Load() {
		return nil
	}
	started := time.Now()
	// read before the context is, so that a change in between is seen as one made since (and this request's response as
	// answering nobody who asked for the new context)
	c.mu.Lock()
	changes := c.changes
	c.mu.Unlock()
	requestURL, header := c.requestFor()

	c.mu.Lock()
	if !force && started.Before(c.nextAllowed) {
		c.mu.Unlock()
		return nil
	}
	etag := ""
	if c.etagURL == requestURL && c.etagChanges == changes {
		etag = c.etag
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.changes == changes { // (one for a context that has since changed answers nobody)
			c.finished++
		}
		c.mu.Unlock()
	}()

	ctx := c.ctx
	if c.options.RequestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.options.RequestTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return c.failed(err)
	}
	req.Header.Set("Accept", "application/json")
	for name, value := range c.options.Headers {
		req.Header.Set(name, value)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if c.stopped.Load() {
			return nil // closed while waiting
		}
		return c.failed(fmt.Errorf("fetching features from %s: %w", requestURL, err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return c.failed(fmt.Errorf("reading features from %s: %w", requestURL, err))
	}

	// the context changed while waiting: these features are for the old one
	if c.RequestURL() != requestURL || c.stopped.Load() {
		return nil
	}

	switch status := resp.StatusCode; {
	case status == http.StatusNotModified:
		c.fresh(started)
		return nil
	case status == http.StatusOK:
		snapshot, err := models.DecodeFeatureSnapshot(body)
		if err != nil {
			return c.failed(fmt.Errorf("features from %s: %w", requestURL, err))
		}
		c.mu.Lock()
		// the server's ETag, else the body's sha quoted, else none (no If-None-Match): the client computes no sha
		c.etag = resp.Header.Get("ETag")
		if c.etag == "" && snapshot.SHA != "" {
			c.etag = models.ETag(snapshot.SHA)
		}
		c.etagURL, c.etagChanges = requestURL, changes
		c.mu.Unlock()
		c.fresh(started)
		interfaces.ProcessFeaturesFor(c.repository, header, snapshot.Features)
		c.mu.Lock()
		if c.context == header {
			c.loaded = true
		}
		c.mu.Unlock()
		return nil
	case status >= 400 && status < 500 && status != http.StatusTooManyRequests: // your own server may rate-limit
		reason := errors.NewStopReason(errors.ErrKeyRejected, fmt.Sprintf("status %d", status))
		if c.stop(reason) {
			c.config.ReportStopped(reason, fmt.Sprintf("%s rejected the request; no further requests will be made", c.url.Redacted()),
				map[string]interface{}{"status": status})
		}
		return nil
	default:
		return c.failed(fmt.Errorf("fetching features from %s gave %d", requestURL, status))
	}
}

// fresh records a successful response: no unforced request until the interval after it started.
func (c *Client) fresh(started time.Time) {
	c.mu.Lock()
	c.nextAllowed = started.Add(c.interval)
	c.mu.Unlock()
}

// failed records a failed request, so no unforced request is made until the interval has passed, and returns err.
func (c *Client) failed(err error) error {
	c.mu.Lock()
	c.nextAllowed = time.Now().Add(c.interval)
	c.mu.Unlock()
	return err
}
