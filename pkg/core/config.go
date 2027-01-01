package core

import (
	"context"
	goerrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
)

const defaultLogLevel = logrus.InfoLevel

// DefaultSSEReadTimeout is how long a streaming connection may go without data before reconnecting. FeatureHub
// Edge may hold a connection open with nothing to send (when the Last-Event-ID is current) for up to 5 minutes
// before sending "bye", so the default is longer than that (the protocol's
// featurehub_edge.streaming.last_event_id.quiet_connections).
const DefaultSSEReadTimeout = 6 * time.Minute

// QuietConnectionLimit is how long FeatureHub Edge may keep a streaming connection open with nothing to send. A
// read timeout of this or less drops healthy connections, so one is logged as a warning.
const QuietConnectionLimit = 5 * time.Minute

// DefaultSSEConnectTimeout is how long opening a streaming connection may take (until the response headers
// arrive) before the attempt fails.
const DefaultSSEConnectTimeout = 30 * time.Second

// DefaultCloseTimeout is the longest Shutdown waits for interceptors being closed, or for another Close, to finish.
const DefaultCloseTimeout = 5 * time.Second

// eventBufferSize is how many provider events can wait for OpenFeature to read them before more are dropped:
const eventBufferSize = 256

// Config is a FeatureHub OpenFeature provider and its configuration (see interfaces.FeatureHubConfig). Make one
// with client.New, set its options, and register it with OpenFeature, which calls Init and Shutdown.
type Config struct {
	LogLevel logrus.Level // Logging level (default is "info")
	// Logger is what the SDK logs to. It can be called with a lock held, or before a request or retry is made, so a hook or writer
	// of its own must not use the SDK, or wait for another goroutine that does, and one that blocks holds the SDK up.
	Logger            *logrus.Logger
	SDKKey            string                    // SDK key (copied from the UI), in the format "{namedCache}/environmentID/APIKey"
	additionalSDKKeys []string                  // extra SDK keys appended to polling requests
	ServerAddress     string                    // FeatureHub API endpoint
	WaitForData       *time.Duration            // if set, how long a repository will wait before aborting connection attempt
	repoMu            sync.Mutex                // makes setting, creating and discarding state take turns; taken after edgeMu, never before
	state             atomic.Pointer[repoState] // the repository, set once (nil before first use and once closed)
	closeDone         chan struct{}             // made by the first Shutdown (under edgeMu) and closed when it has finished
	closeTimeout      time.Duration             // the longest Shutdown waits for work in progress; DefaultCloseTimeout if zero or less
	EdgeProvider      EdgeProviderFunc
	requestedEdgeType atomic.Value      // models.EdgeType, written under edgeMu but read lock-free by feature reads
	timeout           atomic.Int64      // the polling interval (a time.Duration)
	sseReadTimeout    time.Duration     // how long a streaming connection may go without receiving data before reconnecting
	sseConnectTimeout time.Duration     // how long opening a streaming connection may take
	modeInCode        bool              // Streaming, ActiveRest or PassiveRest was called, so the environment's mode is not used
	environmentError  error             // why the mode or interval from the environment can't be used, if it can't
	reconnectPolicy   ReconnectPolicy   // how a streaming connection reconnects
	headers           map[string]string // extra headers sent to FeatureHub with every request
	edgeMu            sync.Mutex        // guards client, and makes Init, Shutdown and the edge type changes take turns
	client            interfaces.EdgeClient
	closed            atomic.Bool
	events            chan openfeature.Event              // provider events, read by OpenFeature (EventChannel)
	readyMu           sync.Mutex                          // guards announceReady, and closing ready
	ready             chan struct{}                       // closed when the repository first has features
	announceReady     bool                                // an Init gave up waiting, so becoming ready is announced with an event
	announceContext   bool                                // the same for an Init that gave up waiting for its context's features
	contextAttributes atomic.Pointer[map[string][]string] // the active context, for a source that is sent it (nil if none)
	context           singleContext                       // the one active context, for a source that is sent it
	user              atomic.Pointer[string]              // the one user's key ("" is anonymous), for a source that is sent the context (nil: not known yet)
	initialised       bool                                // an Init has started, for a source that is sent the context: guarded by edgeMu
	running           atomic.Bool                         // it has been initialised and has features to serve
	succeeded         atomic.Bool                         // an Init has succeeded, or its features have arrived since (running can be true before)
	failed            atomic.Bool                         // the source rejected the provider before it had features: evaluations are PROVIDER_FATAL
	stopMu            sync.Mutex                          // makes ending a connection and reporting that it stopped take turns; taken after edgeMu, never before
	eventsMu          sync.Mutex                          // guards the fields below, and keeps events in order
	initsRunning      int                                 // Inits in progress
	settling          int                                 // Inits that returned less than afterInitDelay ago
	heldEvents        []openfeature.Event                 // events waiting for Init's result to be recorded (see emitAfterInit)
	stale             *openfeature.Event                  // the PROVIDER_STALE, once the source has stopped for good
	replacedEnd       *openfeature.Event                  // how the connection a new one replaced had ended, until the new one's features arrive
	replacedBy        int                                 // the connection of that new one
	// Snapshot, if set, makes the provider get its features from a snapshot server (your own server re-serving
	// FeatureHub's features, see the snapshot package) instead of from FeatureHub: ServerAddress and SDKKey must
	// then be empty. Set it before the provider is registered.
	Snapshot *SnapshotOptions
}

// SnapshotOptions configures a provider that gets its features from a snapshot server (the featuresUrl of the
// feature snapshot protocol) rather than from FeatureHub. It polls (ActiveRest) or refreshes on read (PassiveRest),
// at the interval given to those; streaming is not supported.
type SnapshotOptions struct {
	// URL is the snapshot server's endpoint, which may already have query parameters.
	URL string
	// SendContext sends the evaluation context given to Init as query parameters, so the server evaluates the
	// features for it. The provider is then for one user and one context, never more, as with a server-evaluated key.
	// Otherwise no context is sent, the server
	// must serve the features with their strategies (snapshot.WithStrategiesWithoutContext), and they are evaluated here for
	// each evaluation's context.
	SendContext bool
	// Headers are sent with every request (e.g. authentication).
	Headers map[string]string
	// RequestTimeout limits each whole request; zero is no limit.
	RequestTimeout time.Duration
	// HTTPClient is the client requests are made with; nil is http.DefaultClient.
	// Give headers in Headers, not in its transport: an If-None-Match a transport adds can't be left out, and could
	// pin the provider to an old snapshot.
	HTTPClient *http.Client
}

// NewConfig returns a configured Config:
func NewConfig(serverAddress, sdkKey string, edgeProvider EdgeProviderFunc) *Config {
	// Make a Logger:
	logger := logrus.New()
	logger.SetLevel(defaultLogLevel)

	// the mode and interval, unless they are set in code (see modeFromEnvironment)
	defaultEdge, timeout, environmentError := modeFromEnvironment(logger)
	if limits.TestPolling {
		logger.Warn("FEATUREHUB_TEST_POLLING is on: the 5 second minimum polling interval is off. Only use it in tests")
	}

	config := &Config{
		LogLevel:          defaultLogLevel,
		Logger:            logger,
		SDKKey:            sdkKey,
		ServerAddress:     serverAddress,
		EdgeProvider:      edgeProvider,
		sseReadTimeout:    EnvOrDefaultDuration(EnvSSEReadTimeout, DefaultSSEReadTimeout),
		sseConnectTimeout: EnvOrDefaultDuration(EnvSSEConnectTimeout, DefaultSSEConnectTimeout),
		reconnectPolicy:   DefaultReconnectPolicy(),
		environmentError:  environmentError,
		events:            make(chan openfeature.Event, eventBufferSize),
		ready:             make(chan struct{}),
	}
	config.reconnectPolicy.NetworkErrorDelay = EnvOrDefaultDuration(EnvSSEInitialRetryDelay, DefaultReconnectNetworkErrorDelay)
	config.reconnectPolicy.MaxDelay = EnvOrDefaultDuration(EnvSSEMaxRetryDelay, DefaultSSEMaxRetryDelay)
	config.reconnectPolicy.Multiplier = envOrDefaultMultiplier(EnvSSEBackoffMultiplier, DefaultReconnectMultiplier)
	config.requestedEdgeType.Store(defaultEdge)
	config.timeout.Store(int64(timeout))
	return config
}

// modeFromEnvironment is the mode and polling interval FEATUREHUB_CONNECT_TYPE and FEATUREHUB_CONNECT_INTERVAL
// choose (the protocol's providers.environment_variables.mode_selection), used unless the mode is set in code:
//   - FEATUREHUB_CONNECT_TYPE=active or passive: active or passive polling, at FEATUREHUB_CONNECT_INTERVAL, which
//     is then required (there is no default interval)
//   - FEATUREHUB_CONNECT_TYPE=streaming: streaming (FEATUREHUB_CONNECT_INTERVAL is not used)
//   - only FEATUREHUB_CONNECT_INTERVAL: active polling at that interval
//   - neither: streaming
//
// The error, if not nil, is why they can't be used (an unknown type, an interval that isn't a duration, or polling
// without an interval): Validate returns it unless the mode is set in code. An interval between 0 and 5s fails
// Validate as one set in code does.
func modeFromEnvironment(logger *logrus.Logger) (models.EdgeType, time.Duration, error) {
	connectType, typeSet := envSetting(EnvConnectType)
	rawInterval, intervalSet := envSetting(EnvConnectInterval)

	interval := func() (time.Duration, error) {
		if !intervalSet {
			return 0, nil
		}
		value, err := ParseDuration(rawInterval)
		if err != nil {
			return 0, errors.NewErrBadConfig(fmt.Sprintf("%s: %v", EnvConnectInterval, err))
		}
		return value, nil
	}

	if !typeSet {
		if !intervalSet {
			return models.EdgeStreaming, 0, nil
		}
		value, err := interval()
		return models.EdgeActiveRest, value, err
	}

	var edgeType models.EdgeType
	switch strings.ToLower(connectType) {
	case "streaming":
		if intervalSet {
			logger.Warnf("%s is not used when streaming (%s=%s)", EnvConnectInterval, EnvConnectType, connectType)
		}
		return models.EdgeStreaming, 0, nil
	case "active":
		edgeType = models.EdgeActiveRest
	case "passive":
		edgeType = models.EdgePassiveRest
	default:
		return models.EdgeStreaming, 0, errors.NewErrBadConfig(fmt.Sprintf("%s=%q: it must be active, passive or streaming", EnvConnectType, connectType))
	}
	if !intervalSet {
		return edgeType, 0, errors.NewErrBadConfig(fmt.Sprintf("%s=%s requires a polling interval: set %s, or call ActiveRest or PassiveRest with one", EnvConnectType, connectType, EnvConnectInterval))
	}
	value, err := interval()
	return edgeType, value, err
}

// repoState is a config's repository. It is never changed once published:
type repoState struct {
	repository *ClientFeatureHubRepository
}

// pollIfPassive is called for each evaluation, of an unknown key too, and while there are no features (or none for the
// evaluation's context): nothing else would ask again after a failed request. In passive REST mode it asks the edge
// client to poll, which it only does once the cache has expired (after a failure too), so the features stay fresh
// without the host polling. It runs on its own goroutine, so a feature read never waits for edgeMu. A failure is only
// logged: the features held are used.
func (c *Config) pollIfPassive() {
	// a lock-free fast path, so reads outside passive mode never take edgeMu; passiveEdgeClient checks again under
	// the lock, as the edge type may change in between
	if c.EdgeType() != models.EdgePassiveRest {
		return
	}
	go func() {
		if client := c.passiveEdgeClient(); client != nil {
			// (a client that has stopped has said why, and would fail on every read)
			if err := client.Poll(); err != nil && !client.Stopped() {
				c.Logger.WithError(err).Warn("could not refresh the features, so those held are used")
			}
		}
	}()
}

// SetRepository gives the config the repository to use, which must be done before anything else uses the config
// (which creates one). A config has one repository for its lifetime: setting a different one when it already has
// one returns ErrRepositoryAlreadySet, and setting one on a closed config returns ErrConfigClosed.
func (c *Config) SetRepository(repository *ClientFeatureHubRepository) error {
	if repository == nil {
		return errors.NewErrBadConfig("repository is nil")
	}
	if err := c.setRepository(repository); err != nil {
		return err
	}
	if repository.IsReady() { // it had features already, so it won't say when it first has
		c.featuresReady()
	}
	return nil
}

func (c *Config) setRepository(repository *ClientFeatureHubRepository) error {
	c.repoMu.Lock()
	defer c.repoMu.Unlock()
	if c.closed.Load() {
		return errors.NewErrConfigClosed()
	}
	if state := c.state.Load(); state != nil {
		if state.repository == repository {
			return nil
		}
		return errors.NewErrRepositoryAlreadySet()
	}
	c.useRepository(repository)
	return nil
}

// useRepository publishes the repository, telling it to report readiness and changes as provider events. repoMu
// must be held:
func (c *Config) useRepository(repository *ClientFeatureHubRepository) *repoState {
	repository.setListener(&repositoryListener{ready: c.featuresReady, changed: c.featuresChanged, contextFeatures: c.contextFeatures})
	state := &repoState{repository: repository}
	c.state.Store(state)
	return state
}

// repo returns the repository, creating it on first use, or nil if the config is closed. Reading it takes no
// lock. Callers use the returned value, which stays usable even if Close runs meanwhile:
func (c *Config) repo() *ClientFeatureHubRepository {
	if state := c.state.Load(); state != nil {
		return state.repository
	}
	if c.closed.Load() {
		return nil
	}

	c.repoMu.Lock()
	defer c.repoMu.Unlock()
	// Close sets closed before it takes repoMu, so a repository made here is always discarded and closed by it
	if c.closed.Load() {
		return nil
	}
	state := c.state.Load()
	if state == nil {
		state = c.useRepository(NewClientFeatureHubRepository(c.Logger))
	}
	return state.repository
}

// passiveEdgeClient returns the edge client if it is a passive-REST one, or nil. The edge type and client are
// read together under edgeMu, so a concurrent change of edge type cannot pair the old type with the new client:
func (c *Config) passiveEdgeClient() interfaces.EdgeClient {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()
	if c.EdgeType() != models.EdgePassiveRest {
		return nil
	}
	return c.client
}

// takeEdge discards the edge client, and returns what closes it, for up to timeout. Nothing it reports from now on counts. edgeMu
// must be held, and must not be when it is closed: an application's own may use the provider as it closes, or wait for a goroutine
// that does (the protocol's connection_events.no_locks).
func (c *Config) takeEdge(timeout time.Duration) func() {
	client := c.client
	if client == nil {
		return func() {}
	}
	c.client = nil
	if state := c.state.Load(); state != nil {
		c.stopMu.Lock()
		state.repository.newConnection()
		c.stopMu.Unlock()
	}
	return func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			closeSafely(c.Logger, "a connection", client.Close)
		}()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			c.Logger.WithField("timeout", timeout).Warn("a connection was still closing when the timeout ran out")
		}
	}
}

// closeSafely closes something the application may have supplied. A panic is logged, so that the rest are still closed (the
// protocol's connection_events.closing); only its type is, as its text could have anything in it.
func closeSafely(logger *logrus.Logger, what string, closing func()) {
	defer func() {
		if recovered := recover(); recovered != nil && logger != nil {
			logger.Errorf("%s panicked as it was closed (%T)", what, recovered)
		}
	}()
	closing()
}

// Shutdown (called by OpenFeature when the provider is replaced or shut down) closes the edge client, releases all
// interceptors, nils all internal references, and marks the config as closed: it cannot be initialised again.
// Idempotent: a Shutdown while another is running waits for it to finish. Interceptors are closed without any lock held, so their Close may call back into the
// config (which is then closed). Every wait is bounded by CloseTimeout (logged when it runs out), so
// an interceptor whose Close hangs, or calls Shutdown itself, delays Shutdown by at most that long. An Init or an evaluation
// that is waiting for features stops waiting. If an edge provider is still making a connection when the wait runs out, the rest
// is done, and that connection closed, once it has been made.
func (c *Config) Shutdown() {
	timeout := c.CloseTimeout()
	c.closed.Store(true)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	if !c.lockEdge(nil, timer.C) {
		c.Logger.WithField("timeout", timeout).Warn("a connection was still being made when Shutdown's timeout ran out: it will be closed once it has been made")
		go func() {
			c.edgeMu.Lock()
			c.shutdown(timeout)
		}()
		return
	}
	c.shutdown(timeout)
}

// shutdown closes the config, or waits for another Shutdown that is doing so. edgeMu must be held, and is released:
func (c *Config) shutdown(timeout time.Duration) {
	if c.closeDone != nil {
		done := c.closeDone
		c.edgeMu.Unlock()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			c.Logger.WithField("timeout", timeout).Warn("another Shutdown was still running when the timeout ran out")
		}
		return
	}
	done := make(chan struct{})
	c.closeDone = done
	defer close(done)
	closeClient := c.takeEdge(timeout)

	c.repoMu.Lock()
	state := c.state.Swap(nil)
	c.repoMu.Unlock()
	c.edgeMu.Unlock()
	c.context.arrived() // wakes the evaluations waiting for a context's features
	closeClient()

	if state != nil {
		state.repository.closeWithin(timeout)
	}
}

// PassiveRest polls when a feature is read and the last poll is older than interval. An interval of 0 polls once
// (when the provider is registered) and never again; otherwise it must be at least MinPollingInterval (5s), or
// validation fails.
func (c *Config) PassiveRest(interval time.Duration) *Config {
	c.edgeMu.Lock()
	closeOld := c.takeEdge(c.CloseTimeout())
	defer func() {
		c.edgeMu.Unlock()
		closeOld()
	}()
	c.modeInCode = true
	c.requestedEdgeType.Store(models.EdgePassiveRest)
	c.timeout.Store(int64(interval))
	return c
}

// ActiveRest polls on a timer: each poll the full interval after the previous one finished. An interval of 0 polls
// once (when the provider is registered) and never again; otherwise it must be at least MinPollingInterval (5s), or
// validation fails.
func (c *Config) ActiveRest(timeout time.Duration) *Config {
	c.edgeMu.Lock()
	closeOld := c.takeEdge(c.CloseTimeout())
	defer func() {
		c.edgeMu.Unlock()
		closeOld()
	}()
	c.modeInCode = true
	c.requestedEdgeType.Store(models.EdgeActiveRest)
	c.timeout.Store(int64(timeout))
	return c
}

func (c *Config) Streaming() *Config {
	c.edgeMu.Lock()
	closeOld := c.takeEdge(c.CloseTimeout())
	defer func() {
		c.edgeMu.Unlock()
		closeOld()
	}()
	c.modeInCode = true
	c.requestedEdgeType.Store(models.EdgeStreaming)
	c.timeout.Store(0)
	return c
}

func (c *Config) EdgeType() models.EdgeType {
	edgeType, _ := c.requestedEdgeType.Load().(models.EdgeType)
	return edgeType
}

// stopError is the error for an edge client that has stopped for good, or nil if the stop leaves the provider
// usable: the server told it to stop (236, edge.stale) after it had the features, so it is stale, not failed.
func (c *Config) stopError(client interfaces.EdgeClient) error {
	reason := client.StopReason()
	if goerrors.Is(reason, errors.ErrServerRequestedStop) {
		if repository := c.repo(); repository != nil && repository.IsReady() {
			return nil
		}
	}
	return errors.NewErrEdgeStopped(reason)
}

// connect makes and connects the edge client, or sends the context (nil for a source that isn't sent it) to an existing
// one. It returns ErrEdgeStopped if the client has stopped for good, ErrAnotherUser for a context that is not the
// user's, and ErrConfigClosed if the config is shut down meanwhile:
func (c *Config) connect(sent *sentContext) error {
	client, connection, err := c.edgeClientFor(sent)
	if client == nil || err != nil {
		return err
	}
	// It may be replaced as it is made or connects, and has then been closed. That says nothing about the one that replaced it,
	// which Init waits for instead (the protocol's connection_events.superseded):
	superseded := func() bool {
		repository := c.repo()
		return repository != nil && !repository.isConnection(connection)
	}
	if superseded() {
		return nil
	}

	// Connect runs without edgeMu, as it can wait for data. Another goroutine (e.g. OpenFeature replacing the
	// provider) may shut the config down meanwhile:
	client.Connect()

	if c.closed.Load() {
		return errors.NewErrConfigClosed()
	}
	if superseded() {
		return nil
	}
	// the client may have stopped while connecting (e.g. a rejected first poll, or edge.stale)
	if client.Stopped() {
		return c.stopError(client)
	}

	return nil
}

// edgeClientFor returns a new edge client that needs connecting (and its connection), or nil if there is already a client (which is
// sent the context). It returns ErrEdgeStopped if the client has stopped. Streaming(), ActiveRest() and
// PassiveRest() discard the client, so the next connect makes a new one:
func (c *Config) edgeClientFor(sent *sentContext) (interfaces.EdgeClient, int, error) {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()

	if c.closed.Load() {
		return nil, 0, errors.NewErrConfigClosed()
	}
	sameContext := false
	if sent != nil {
		// a context with no user key is nobody's while the user isn't known (it doesn't say who the user is), and another
		// user's once one with a key is, if the provider isn't running as its earlier Init failed (the protocol's
		// one_user_enforced.afterwards.no_user_key)
		if user := c.user.Load(); sent.user == "" && user != nil && *user != "" && (!c.initialised || c.running.Load()) {
			// before the first Init the user is known if a flag has been read for them (from a repository the application
			// supplied): the provider is theirs from the start, with that context (known_before_initialisation). One that is
			// running, and whose connection was closed, still is too (already_running). (An anonymous user has no key either,
			// so a context without one is theirs, and is used.)
			sent = &sentContext{header: c.context.activeHeader(), attributes: c.ContextAttributes(), user: *user}
		}
		if (sent.user != "" || c.user.Load() != nil) && !c.isUser(sent.user) {
			return nil, 0, errors.ErrAnotherUser
		}
		c.initialised = true
		overtaken := sent.call != 0 && sent.call < c.context.activeCall
		if overtaken {
			// The user's context has been changed since this Init was called (it may even have given up waiting, before it got
			// here): the newer one stays, and an edge client there is has been told of it (requests.changed_by_a_listener)
			if c.client != nil && !c.client.Stopped() {
				return nil, 0, nil
			}
			sent = &sentContext{header: c.context.activeHeader(), attributes: c.ContextAttributes()}
		} else if sent.header == "" {
			// one with nothing in it doesn't replace an anonymous user's (when the connection has been replaced, say)
			sent = &sentContext{header: c.context.activeHeader(), attributes: c.ContextAttributes()}
		}
		active := c.context.active.Load()
		sameContext = active != nil && *active == sent.header
		c.setActiveContext(sent)
		if !overtaken {
			c.context.asked.Store(false)
		}
		if sent.call != 0 {
			c.context.activeCall, c.context.initCall = sent.call, sent.call
		}
	}

	// An existing edge client is already connected, so it is not connected again. One that has stopped for good
	// stays stopped: an error, unless the server told it to stop after it had the features (stale):
	if c.client != nil {
		if c.client.Stopped() {
			return nil, 0, c.stopError(c.client)
		}
		// (one that has answered for this context isn't told it again)
		if sent != nil && !(sameContext && c.answered(sent.header)) {
			c.client.ContextChange(sent.header)
		}
		if sent == nil {
			c.askAgain()
		}
		return nil, 0, nil
	}

	// closed was checked under edgeMu, which Close needs, so the repository is never nil here
	repository := c.repo()
	connection, undo := c.newConnection(repository)
	client, err := c.EdgeProvider(c, &connectionRepository{ClientFeatureHubRepository: repository, connection: connection})
	if err == nil && client == nil {
		err = errors.NewErrBadConfig("the edge provider returned no edge client")
	}
	if err != nil {
		undo()
		return nil, 0, err
	}
	c.client = client
	if c.closed.Load() { // a Shutdown that is waiting for edgeMu, or gave up waiting, closes it
		return nil, 0, errors.NewErrConfigClosed()
	}

	// the client may be stopped before it connects (e.g. the server rejected the SDK key on the first request, or
	// answered with a 236 and the features)
	if client.Stopped() {
		return nil, 0, c.stopError(client)
	}

	c.noLongerFatal()

	if sent != nil {
		client.ContextChange(sent.header)
	}
	return client, connection, nil
}

// answered reports whether the features held are for a context, and came from the current connection (or it isn't known where
// they came from):
func (c *Config) answered(header string) bool {
	repository := c.repo()
	if repository == nil || !repository.IsReady() || !repository.featuresFor(header) {
		return false
	}
	connection := repository.featuresBroughtBy()
	return connection == 0 || repository.isConnection(connection)
}

// noLongerFatal reports an ordinary error for a provider that was fatal, as its connection was rejected before it had any
// features, once that connection has been replaced: OpenFeature gives a fatal provider no evaluations, and with passive polling
// only an evaluation asks again once a request has failed (the protocol's transport.replaced_connection.starts_afresh). It is
// told at once, even while an Init runs: if OpenFeature reads it after it has recorded that Init's success, the READY that
// contextFeatures sends for the replacement follows it.
func (c *Config) noLongerFatal() {
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	// (not if the new connection has already ended, or brought its features)
	if c.replacedEnd == nil || c.replacedEnd.EventType != openfeature.ProviderError {
		return
	}
	c.send(openfeature.Event{
		EventType: openfeature.ProviderError,
		ProviderEventDetails: openfeature.ProviderEventDetails{
			Message:   "The connection that was rejected has been replaced, and the new one has no features yet",
			ErrorCode: openfeature.GeneralCode,
		},
	})
}

// isRunning reports whether the provider is running and has a connection: an Init has succeeded, or the features it gave up
// waiting for have arrived. It is until it is shut down, even once its updates have stopped for good, unless its connection has
// been closed and Init is to make another. It waits no longer than Init may for a connection that is being made, by
// another Init: this one then has nothing to do.
// It asks again if that is needed (askAgain), and returns ErrAnotherUser for a context (nil for a source that isn't sent it) with a
// user key that isn't the provider's user's.
func (c *Config) isRunning(ctx context.Context, start time.Time, sent *sentContext) (bool, error) {
	if !c.running.Load() {
		return false, nil
	}
	var deadline <-chan time.Time
	if c.WaitForData != nil {
		timer := time.NewTimer(*c.WaitForData - time.Since(start))
		defer timer.Stop()
		deadline = timer.C
	}
	if !c.lockEdge(ctx.Done(), deadline) {
		// (if none has succeeded, this one may not rely on a connection that may yet fail)
		if !c.succeeded.Load() {
			return false, nil
		}
		return true, c.checkUser(sent)
	}
	defer c.edgeMu.Unlock()
	if c.client == nil {
		return false, nil
	}
	if err := c.checkUser(sent); err != nil {
		return true, err
	}
	c.askAgain()
	return true, nil
}

// checkUser returns ErrAnotherUser for a context with a user key that isn't the provider's user's:
func (c *Config) checkUser(sent *sentContext) error {
	if sent != nil && sent.user != "" && !c.isUser(sent.user) {
		return errors.ErrAnotherUser
	}
	return nil
}

// askAgain asks once more for the features of the active context (if the source is sent it), if the connection has brought none and
// its last request failed: with an interval of 0 nothing else does (the protocol's context_changed.initialised_again). edgeMu must
// be held.
func (c *Config) askAgain() {
	repository := c.repo()
	if repository == nil || c.client.Stopped() || repository.isConnection(repository.featuresBroughtBy()) {
		return // stopped for good, or it has brought its features, whatever it reported after them
	}
	if c.onlyRequestFailed(c.client) != nil {
		c.client.ContextChange(c.context.activeHeader())
	}
}

// newConnection forgets how an earlier edge client stopped (it was rejected, or the environment was stale), as a new one
// starts afresh (the protocol's transport.replaced_connection.starts_afresh), and returns the new one's connection (see
// connectionRepository). Nothing the earlier one still brings or reports counts from here on. The provider is as up to date
// as it was until the new one's features arrive, which contextFeatures announces. If the new one can't be made, undo puts
// everything back.
func (c *Config) newConnection(repository *ClientFeatureHubRepository) (connection int, undo func()) {
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	failed := c.failed.Swap(false)
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	stale, replacedEnd := c.stale, c.replacedEnd
	switch {
	case stale != nil:
		c.replacedEnd = stale
	case failed:
		c.replacedEnd = &openfeature.Event{EventType: openfeature.ProviderError}
	}
	c.stale = nil
	replacing := c.replacedEnd
	// If Init has given up waiting for this connection to be made, nothing would say again that the provider is STALE, so what
	// says so is kept.
	initialising := c.initsRunning > 0
	var dropped []openfeature.Event
	drop := func(event openfeature.Event) bool {
		ofItsEnd := event.EventType == openfeature.ProviderStale && initialising || event.EventType == openfeature.ProviderError
		if ofItsEnd {
			dropped = append(dropped, event)
		}
		return ofItsEnd
	}
	// what OpenFeature has not read yet goes too. (Every event is sent under eventsMu, so there is room to put the others back.)
	for range len(c.events) {
		select {
		case event := <-c.events:
			if !drop(event) {
				c.events <- event
			}
		default:
		}
	}
	c.heldEvents = slices.DeleteFunc(c.heldEvents, drop)
	restore := repository.resetConnectionEvents()
	c.replacedBy = repository.newConnection()

	return c.replacedBy, func() {
		c.stopMu.Lock()
		defer c.stopMu.Unlock()
		tell, restored := restore()
		if !restored {
			return // it reported an end of its own before it failed
		}
		go tell() // edgeMu is held, and a listener may call the config
		c.failed.Store(failed)
		c.eventsMu.Lock()
		defer c.eventsMu.Unlock()
		brought := repository.IsReady() && repository.featuresBroughtBy() == c.replacedBy
		announced := replacing != nil && c.replacedEnd == nil
		c.stale, c.replacedEnd = stale, replacedEnd
		// it may have brought features before it failed, but nothing will bring those up to date
		c.dropHeldReady()
		for _, event := range dropped {
			c.sendAfterInit(event) // (Init may have given up waiting, long ago)
		}
		switch {
		case brought && stale == nil:
			c.failed.Store(false)
			c.replacedEnd = nil
			c.stale = &openfeature.Event{
				EventType:            openfeature.ProviderStale,
				ProviderEventDetails: openfeature.ProviderEventDetails{Message: "The connection that brought these features could not be made, so they will not be updated"},
			}
			c.sendAfterInit(*c.stale)
		case announced && replacing.EventType == openfeature.ProviderStale && !slices.ContainsFunc(dropped, isStale):
			c.sendAfterInit(*replacing)
		}
	}
}

// Validate can be called to check various config options:
func (c *Config) Validate() error {

	// LogLevel shouldn't be empty:
	if c.LogLevel == 0 {
		c.LogLevel = logrus.InfoLevel
	}

	// the mode and interval from the environment, if the mode isn't set in code
	if !c.modeInCode && c.environmentError != nil {
		return c.environmentError
	}

	if c.Snapshot != nil {
		return c.validateSnapshot()
	}

	// SDKKey shouldn't be empty:
	if len(c.SDKKey) == 0 {
		return errors.NewErrBadConfig("SDKKey is required")
	}

	// SDKKey should be 3 strings delimited with a slash:
	if len(strings.Split(c.SDKKey, "/")) < 2 {
		return errors.NewErrBadConfig("Invalid SDKKey format")
	}
	if err := c.validateAdditionalKeys(); err != nil {
		return err
	}

	// ServerAddress shouldn't be empty:
	if len(c.ServerAddress) == 0 {
		return errors.NewErrBadConfig("ServerAddress is required")
	}
	if safe.EscapedHost(c.ServerAddress) {
		return errors.NewErrBadConfig("ServerAddress is not a valid URL")
	}

	if c.EdgeType() != models.EdgeStreaming {
		return validatePollingInterval(c.Timeout())
	}

	// the streaming client sends no context, so a server-evaluated key would get features evaluated for no one
	// (the protocol's featurehub_edge.streaming.server_evaluated): it must poll
	if !c.ClientEvaluated() {
		return errors.NewErrBadConfig(fmt.Sprintf("a server-evaluated SDK key (one without a \"*\") can't be streamed: call ActiveRest(interval) or PassiveRest(interval), or set %s or %s", EnvConnectType, EnvConnectInterval))
	}

	return nil
}

// validateAdditionalKeys checks the keys added with WithSDKKey, which are only used when polling, and are all evaluated in
// the same place as the first. (No message has a key in it.)
func (c *Config) validateAdditionalKeys() error {
	if len(c.additionalSDKKeys) == 0 {
		return nil
	}
	if c.EdgeType() == models.EdgeStreaming {
		return errors.NewErrBadConfig("several SDK keys (WithSDKKey) can't be streamed, as a stream has one environment: call ActiveRest(interval) or PassiveRest(interval)")
	}
	for i, key := range c.additionalSDKKeys {
		if len(strings.Split(key, "/")) < 2 {
			return errors.NewErrBadConfig(fmt.Sprintf("Invalid SDKKey format (additional key %d)", i+1))
		}
		if strings.Contains(key, "*") != strings.Contains(c.SDKKey, "*") {
			return errors.NewErrBadConfig("the SDK keys must all be client-evaluated (with a \"*\") or all server-evaluated")
		}
	}
	return nil
}

// MinPollingInterval is the shortest polling interval allowed (ActiveRest, PassiveRest, and a snapshot's), other
// than 0, which polls once. A shorter one fails validation (unless FEATUREHUB_TEST_POLLING=true, for test processes
// only), and a FeatureHub pollInterval shorter than it is ignored.
const MinPollingInterval = 5 * time.Second

// validatePollingInterval checks a polling interval: 0 (poll once, deliberately) or at least MinPollingInterval.
func validatePollingInterval(interval time.Duration) error {
	switch {
	case interval < 0:
		return errors.NewErrBadConfig("the polling interval can't be negative (0 polls once)")
	case interval > 0 && interval < limits.PollingInterval && !limits.TestPolling:
		return errors.NewErrBadConfig(fmt.Sprintf("the polling interval %s is too short: it must be at least %s (or 0, to poll once)", interval, limits.PollingInterval))
	}
	return nil
}

// ReportStopped is used by edge clients when they stop for good, other than by being closed: the server rejected
// the SDK key or server address, sent an error or failure event, or told the client to stop (a 236 status, or
// edge.stale). It logs it and emits an event:
//   - PROVIDER_STALE if the provider already has features (the first connection succeeded): it keeps serving the
//     features it has, but they will not be updated again
//   - otherwise, for an error, PROVIDER_ERROR with the PROVIDER_FATAL code (Init then fails with a PROVIDER_FATAL
//     error too); a stop the server asked for (236, edge.stale) is only logged, as Init fails without features
//
// The event's metadata has the details and the error. It never blocks the caller (so it may be called under edgeMu)
// and never stops the process. An edge client should use ReportStoppedFrom, as this can't tell whether it has been replaced.
func (c *Config) ReportStopped(reason error, message string, details map[string]interface{}) {
	c.reportStopped(nil, reason, message, details)
}

// ReportStoppedFrom is ReportStopped for an edge client, with the repository it was given. It is ignored if the edge client
// has been replaced since (by Streaming, ActiveRest or PassiveRest), as its end says nothing about the one that replaced it.
func (c *Config) ReportStoppedFrom(repository interfaces.InternalRepository, reason error, message string, details map[string]interface{}) {
	var from *contextReceiver
	if connection, ok := repository.(*connectionRepository); ok {
		from = connection.from()
	}
	c.reportStopped(from, reason, message, details)
}

// reportStopped is ReportStoppedFrom, where from is the edge client's connection, or nil if it isn't known:
func (c *Config) reportStopped(from *contextReceiver, reason error, message string, details map[string]interface{}) {
	logger := c.Logger
	if logger == nil {
		logger = logrus.StandardLogger()
	}

	metadata := make(map[string]any, len(details)+1)
	for k, v := range details {
		metadata[k] = v
	}
	if reason != nil {
		metadata["error"] = reason.Error()
	}

	repository := c.repo()
	// The connection's listeners are told last, on a goroutine of their own, so that nothing waits for one to finish: not a lock
	// the caller holds, nor its request, nor an Init waiting for the connection (the protocol's connection_events.no_locks)
	tell := func() {}
	defer func() { tell() }()
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	if from != nil && !from.Current() {
		logger.WithError(reason).Debug("Ignoring the end of a connection that has been replaced")
		return
	}
	// the connection event follows the provider's own event (repository.connection_events.order)
	if repository != nil {
		event := models.ConnectionFailed
		if goerrors.Is(reason, errors.ErrServerRequestedStop) {
			event = models.EnvironmentStale
		}
		tell = repository.markConnectionEvent(event)
	}

	if repository != nil && repository.IsReady() {
		// logged once, as a warning: for a server stop (236, edge.stale) Edge is working as intended (the protocol's
		// repository.environment_stale)
		logMessage := message
		if goerrors.Is(reason, errors.ErrServerRequestedStop) {
			logMessage += " - the environment is stale"
		}
		logger.WithError(reason).WithFields(details).Warn(logMessage + " - the features already received will continue to be served, but will not be updated again")
		event := openfeature.Event{
			EventType:            openfeature.ProviderStale,
			ProviderEventDetails: openfeature.ProviderEventDetails{Message: message, EventMetadata: metadata},
		}
		c.eventsMu.Lock()
		defer c.eventsMu.Unlock()
		// a connection that replaced a stopped one, and has stopped too before it had features: the provider is STALE still, and
		// has said so since the last Init (see initStarted), so it doesn't again
		stillStale := c.replacedEnd != nil && c.replacedEnd.EventType == openfeature.ProviderStale && c.initsRunning == 0
		c.stale, c.replacedEnd = &event, nil
		// a READY still held is no longer so
		c.dropHeldReady()
		if !stillStale {
			c.sendAfterInit(event)
		}
		return
	}

	if goerrors.Is(reason, errors.ErrServerRequestedStop) {
		// not an error: Init fails, as there are no features
		logger.WithError(reason).WithFields(details).Warn(message + " - no features were received")
		return
	}
	c.failed.Store(true)
	logger.WithError(reason).WithFields(details).Error(message)
	c.eventsMu.Lock()
	c.replacedEnd = nil
	c.eventsMu.Unlock()
	c.emit(openfeature.Event{
		EventType: openfeature.ProviderError,
		ProviderEventDetails: openfeature.ProviderEventDetails{
			Message:       message,
			ErrorCode:     openfeature.ProviderFatalCode,
			EventMetadata: metadata,
		},
	})
}

// WithLogLevel sets how much the SDK logs (info by default): the level of the config's Logger.
func (c *Config) WithLogLevel(logLevel logrus.Level) interfaces.FeatureHubConfig {
	c.LogLevel = logLevel
	if c.Logger != nil {
		c.Logger.SetLevel(logLevel)
	}
	return c
}

// WithSSEReadTimeout sets how long a streaming (SSE) connection may go without receiving any data before
// the client drops it and reconnects (sending the Last-Event-ID). The server keeps an idle connection open
// and sends "bye" before closing it, so this should be longer than the server's connection time.
// It can also be set with the FEATUREHUB_SSE_READ_TIMEOUT environment variable (e.g. "10m"). It should be more
// than 5 minutes (QuietConnectionLimit), as FeatureHub Edge may send nothing for that long; a shorter one is logged
// as a warning when the stream starts. A value of zero (or less) means DefaultSSEReadTimeout (6 minutes) is used;
// the timeout cannot be turned off.
// It must be set before Connect: a connected streaming client keeps the value it started with.
func (c *Config) WithSSEReadTimeout(value time.Duration) interfaces.FeatureHubConfig {
	c.sseReadTimeout = value
	return c
}

// SSEReadTimeout returns the streaming read timeout, or DefaultSSEReadTimeout if it is zero or less:
func (c *Config) SSEReadTimeout() time.Duration {
	if c.sseReadTimeout <= 0 {
		return DefaultSSEReadTimeout
	}
	return c.sseReadTimeout
}

// WithSSEConnectTimeout sets how long opening a streaming (SSE) connection may take, until the server's response
// headers arrive, before the attempt fails and is retried (DefaultSSEConnectTimeout, 30s, by default). It can also
// be set with the FEATUREHUB_SSE_CONNECT_TIMEOUT environment variable. Zero or less means the default. It must be
// set before Connect.
func (c *Config) WithSSEConnectTimeout(value time.Duration) interfaces.FeatureHubConfig {
	c.sseConnectTimeout = value
	return c
}

// SSEConnectTimeout returns the streaming connect timeout, or DefaultSSEConnectTimeout if it is zero or less:
func (c *Config) SSEConnectTimeout() time.Duration {
	if c.sseConnectTimeout <= 0 {
		return DefaultSSEConnectTimeout
	}
	return c.sseConnectTimeout
}

// WithCloseTimeout sets the longest Shutdown waits for the connection or interceptors being closed, or for another
// Shutdown, to finish before carrying on, and Streaming, ActiveRest and PassiveRest for the connection they replace (DefaultCloseTimeout, 5s, by default). Zero or less means the default.
func (c *Config) WithCloseTimeout(value time.Duration) interfaces.FeatureHubConfig {
	c.closeTimeout = value
	return c
}

// CloseTimeout returns the longest Shutdown waits for work in progress, or DefaultCloseTimeout if zero or less:
func (c *Config) CloseTimeout() time.Duration {
	if c.closeTimeout <= 0 {
		return DefaultCloseTimeout
	}
	return c.closeTimeout
}

// WithSSEMaxRetryDelay sets the longest a streaming (SSE) connection waits before reconnecting: the reconnect
// policy's MaxDelay (see WithReconnectPolicy). It can also be set with the FEATUREHUB_SSE_MAX_RETRY_DELAY
// environment variable (e.g. "2m"); FEATUREHUB_SSE_INITIAL_RETRY_DELAY and FEATUREHUB_SSE_BACKOFF_MULTIPLIER set the
// policy's NetworkErrorDelay and Multiplier. A value of zero (or less) means DefaultSSEMaxRetryDelay (5 minutes) is used.
// It must be set before Connect: a connected streaming client keeps the policy it started with.
func (c *Config) WithSSEMaxRetryDelay(value time.Duration) interfaces.FeatureHubConfig {
	c.reconnectPolicy.MaxDelay = value
	return c
}

// SSEMaxRetryDelay returns the longest streaming reconnect delay, or DefaultSSEMaxRetryDelay if it is zero or less:
func (c *Config) SSEMaxRetryDelay() time.Duration {
	return c.ReconnectPolicy().MaxDelay
}

// WithReconnectPolicy sets how a streaming (SSE) connection reconnects after it fails or ends: the delays, how
// they grow, the most attempts, and which statuses are retried (see ReconnectPolicy; start from
// DefaultReconnectPolicy). Unset (zero) delays and multiplier are the defaults. It must be set before Connect: a
// connected streaming client keeps the policy it started with.
func (c *Config) WithReconnectPolicy(policy ReconnectPolicy) interfaces.FeatureHubConfig {
	c.reconnectPolicy = policy
	return c
}

// ReconnectPolicy returns the streaming reconnect policy, with the defaults for anything unset. A config made
// without NewConfig has DefaultReconnectPolicy, without jitter.
func (c *Config) ReconnectPolicy() ReconnectPolicy {
	return c.reconnectPolicy.normalised()
}

// WithHeader adds a header sent to FeatureHub with every request: each poll, and each streaming connection and
// reconnection (for example for an API gateway or a proxy in front of FeatureHub, extra authentication, or
// tracing). The SDK's own protocol headers, x-featurehub, If-None-Match and Last-Event-ID (in any case), are never
// sent from here, whether or not the SDK sends its own. Set it before the provider is registered. (A snapshot provider's headers are SnapshotOptions.Headers.)
func (c *Config) WithHeader(name, value string) interfaces.FeatureHubConfig {
	headers := make(map[string]string, len(c.headers)+1)
	for n, v := range c.headers {
		headers[n] = v
	}
	headers[name] = value
	c.headers = headers
	return c
}

// Headers returns a copy of the extra headers sent to FeatureHub with every request (see WithHeader):
func (c *Config) Headers() map[string]string {
	headers := make(map[string]string, len(c.headers))
	for n, v := range c.headers {
		headers[n] = v
	}
	return headers
}

// WithWaitForData sets the longest Init waits for the first features. If they have not arrived by then, Init
// fails (the provider is in OpenFeature's ERROR state) and the provider emits PROVIDER_READY when they do. Without
// it, Init waits until its context is done. For a provider that sends the context it is also how long a resolution waits for a
// changed context's features, from when that context's turn comes: one that has to wait for an earlier context first can
// take longer (DefaultContextChangeWait if it isn't set).
func (c *Config) WithWaitForData(value time.Duration) interfaces.FeatureHubConfig {
	c.WaitForData = &value
	return c
}

func (c *Config) AddValueInterceptor(valueInterceptor interfaces.FeatureValueInterceptor) {
	repository := c.repo()
	if repository == nil {
		return
	}
	repository.AddValueInterceptor(valueInterceptor)
}

// EnvironmentID extracts the environment ID from the SDKKey.
// The key is either "namedCache/environmentID/apiKey" or "environmentID/apiKey".
func (c *Config) EnvironmentID() string {
	parts := strings.Split(c.SDKKey, "/")
	if len(parts) >= 3 {
		return parts[1]
	}
	if len(parts) == 2 {
		return parts[0]
	}
	return ""
}

// ClientEvaluated reports whether this SDK key is a client-evaluated key.
// Client-evaluated keys contain a "*" and cause the SDK to evaluate rollout
// strategies locally. Server-evaluated keys do not contain "*" and rely on
// the server to evaluate strategies per-request.
func (c *Config) ClientEvaluated() bool {
	if c.Snapshot != nil {
		return !c.Snapshot.SendContext
	}
	return strings.Contains(c.SDKKey, "*")
}

// validateSnapshot checks a snapshot provider's options:
func (c *Config) validateSnapshot() error {
	switch {
	case c.Snapshot.URL == "":
		return errors.NewErrBadConfig("the snapshot URL is required")
	case safe.EscapedHost(c.Snapshot.URL):
		return errors.NewErrBadConfig("the snapshot URL is not a valid URL")
	case c.ServerAddress != "" || c.SDKKey != "" || len(c.additionalSDKKeys) != 0:
		return errors.NewErrBadConfig("a snapshot URL can't be used with a server address or SDK key")
	case c.EdgeType() == models.EdgeStreaming:
		return errors.NewErrBadConfig(fmt.Sprintf("a snapshot can't be streamed: call ActiveRest(interval) or PassiveRest(interval), or set %s (and %s=passive for passive polling)", EnvConnectInterval, EnvConnectType))
	}
	return validatePollingInterval(c.Timeout())
}

// ContextAttributes is the active evaluation context, as attributes (name to the strings sent for it), for a source
// that is sent the context (a server-evaluated key, or a snapshot with SendContext); nil otherwise. It is the
// context given to Init until a resolution for another context changes it (see the provider's resolutions).
func (c *Config) ContextAttributes() map[string][]string {
	if attributes := c.contextAttributes.Load(); attributes != nil {
		return *attributes
	}
	return nil
}

// FeatureSnapshot is a snapshot of the features the provider holds, with its sha and ETag, for a
// snapshot server to pass on to its own clients (see the snapshot package; the protocol's server.snapshot_api; Go
// is a single-package SDK, so this is on the provider: placement.packaging.single). context is an OpenFeature
// evaluation context in map form; nil and empty are the same, no context.
//   - With a context, each feature's strategies are applied to it, as FeatureHub does for a
//     server-evaluated key: the features have their value for the context, no strategies, and v the id of the
//     strategy that matched. includeStrategies makes no difference.
//   - With no context and includeStrategies false, the features are evaluated in the same way for an empty
//     context.
//   - With no context and includeStrategies true, the features are as FeatureHub delivered them, rollout
//     strategies included, for clients that evaluate them themselves. This exposes every strategy and its values,
//     so only serve it to trusted clients.
//
// The sha is models.SnapshotSHA (the features, the form and the context's header) and the ETag that sha in quotes
// (models.ETag). The ETag has no clock part (the protocol's encoding.etag.not_time_aware): a DATE or DATETIME
// attribute the context doesn't supply is compared with the current time, so an evaluated value can change as
// time passes with no change to the ETag, and a client holding it keeps the old value until the features next
// change. A client that evaluates the features itself (such as a snapshot provider without SendContext) sends no
// context, so it needs includeStrategies: evaluated for an empty context, it would get every feature's default
// value, whatever its own context. Value interceptors are not applied. It returns errors.ErrNoFeatures before the
// provider has features (or once it is shut down), and an *errors.ErrInvalidContext for a context FeatureHub can't
// represent.
func (c *Config) FeatureSnapshot(context map[string]any, includeStrategies bool) (*models.FeatureSnapshot, error) {
	return c.snapshotOf(context, includeStrategies, true)
}

// SnapshotETag is the ETag FeatureSnapshot would give for the same arguments, without evaluating the features:
// for a snapshot server's If-None-Match check.
func (c *Config) SnapshotETag(context map[string]any, includeStrategies bool) (string, error) {
	snapshot, err := c.snapshotOf(context, includeStrategies, false)
	if err != nil {
		return "", err
	}
	return snapshot.ETag, nil
}

// snapshotOf makes the snapshot (its features only if withFeatures) from one consistent view of the features:
func (c *Config) snapshotOf(context map[string]any, includeStrategies bool, withFeatures bool) (*models.FeatureSnapshot, error) {
	repository := c.repo()
	if repository == nil || !repository.IsReady() {
		return nil, errors.ErrNoFeatures
	}
	set := repository.features.Load()
	evaluated := len(context) != 0 || !includeStrategies
	var fhContext *models.Context
	header := ""
	if evaluated {
		var err error
		if fhContext, err = mapEvaluationContext("", context); err != nil {
			return nil, err
		}
		header = models.HeaderFromAttributes(fhContext.WireAttributes())
	}
	list := make([]*models.FeatureState, 0, len(set.features))
	for _, feature := range set.features {
		list = append(list, feature)
	}
	sha := models.SnapshotSHA(list, evaluated, header)
	snapshot := &models.FeatureSnapshot{SHA: sha, ETag: models.ETag(sha)}
	if withFeatures {
		snapshot.Features = featureSnapshot(set, fhContext)
	}
	return snapshot, nil
}

// FeaturesSHA is the SHA of the features the provider holds (their ids and versions: the protocol's encoding.sha),
// or errors.ErrNoFeatures before it has any (or once it is shut down). It is not a snapshot's sha or ETag (see
// FeatureSnapshot and SnapshotETag), which also cover the snapshot's form and context.
func (c *Config) FeaturesSHA() (string, error) {
	repository := c.repo()
	if repository == nil || !repository.IsReady() {
		return "", errors.ErrNoFeatures
	}
	return repository.sha(), nil
}

// FeaturesURL is the streaming (SSE) URL: <host>/features/<key>?contextSha=0&sdk_version=2, after any query
// parameters the server address carries (the protocol's featurehub_edge.query_parameters). contextSha is always 0,
// as the streaming client sends no context.
func (c *Config) FeaturesURL() string {
	params := models.EdgeParameters("0")
	return models.NewEdgeHost(c.ServerAddress).URL("/features/"+c.SDKKey, params...)
}

// WithSDKKey adds an additional SDK key to the config. Additional keys are appended
// as extra apiKey= query parameters in polling requests, enabling multi-environment polling. They can't be streamed, and
// must be client-evaluated if the first key is, server-evaluated if it is: otherwise validation fails.
func (c *Config) WithSDKKey(key string) interfaces.FeatureHubConfig {
	c.additionalSDKKeys = append(c.additionalSDKKeys, key)
	return c
}

// PollingFeaturesURL is the polling URL up to its API keys: <host>/features?apiKey=<key>[&apiKey=<key>...], after
// any query parameters the server address carries, with every SDK key (the primary, then the additional ones) as
// a separate apiKey parameter. The polling client adds contextSha and sdk_version to it, in that order (the
// protocol's featurehub_edge.query_parameters).
func (c *Config) PollingFeaturesURL() string {
	host := models.NewEdgeHost(c.ServerAddress)
	// encoded as the JavaScript and Dart SDKs do, so they all send the same URL (default%2Fenv%2Fkey*abc)
	for _, key := range append([]string{c.SDKKey}, c.additionalSDKKeys...) {
		host.Query = append(host.Query, "apiKey="+models.EncodeQueryComponent(key))
	}
	return host.URL("/features")
}

// Timeout returns the polling interval configured via ActiveRest or PassiveRest:
func (c *Config) Timeout() time.Duration {
	return time.Duration(c.timeout.Load())
}
