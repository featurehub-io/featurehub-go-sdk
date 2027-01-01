package core

import (
	"context"
	"encoding/json"
	goerrors "errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
)

// ProviderName is the name of the FeatureHub OpenFeature provider, in its Metadata and events:
const ProviderName = "FeatureHub"

// stopCheckInterval is how often Init checks whether the edge client has stopped, or the config has been shut
// down, while it waits for the first features:
const stopCheckInterval = 50 * time.Millisecond

var _ interfaces.FeatureHubConfig = (*Config)(nil)

// Metadata implements openfeature.FeatureProvider.
func (c *Config) Metadata() openfeature.Metadata {
	return openfeature.Metadata{Name: ProviderName}
}

// Hooks implements openfeature.FeatureProvider. The provider has no hooks of its own.
func (c *Config) Hooks() []openfeature.Hook {
	return nil
}

// EventChannel implements openfeature.EventHandler: OpenFeature reads the provider's events from it.
func (c *Config) EventChannel() <-chan openfeature.Event {
	return c.events
}

// Init implements openfeature.StateHandler: InitWithContext with a background context.
func (c *Config) Init(evaluationContext openfeature.EvaluationContext) error {
	return c.InitWithContext(context.Background(), evaluationContext)
}

// InitWithContext implements openfeature.ContextAwareStateHandler. OpenFeature calls it when the provider is
// registered. It connects to FeatureHub and waits for the first features: until ctx is done, for at most
// WithWaitForData if it is set (connecting included). With a polling interval of 0 it fails as soon as its one request
// has, as nothing asks again. For a server-evaluated SDK key (one without a "*"), the
// evaluation context given (OpenFeature's global context when the provider is registered) is sent to the server,
// which evaluates the features for it. Such a key is for one user, one provider and one context, never more. It is the
// provider's one active context: an evaluation with other attributes for the same user changes it, and
// waits for that context's features (see resolve). A context with another user key is refused, with an INVALID_CONTEXT
// error, and the provider goes on serving its user. One with no user key doesn't say who the user is: the first
// evaluation does. Once the user is known, it is refused as another user's is when Init is called again after it failed.
//
// While a provider is running, whatever its key, Init succeeds, changes nothing and requests nothing (except that with
// an interval of 0 it asks once more, for the user's current context, if the connection has brought no features and its last request failed): the first evaluation with the
// user's changed attributes asks for their features. A provider is running once it has been initialised and has features,
// until it is shut down, even if its updates have stopped for good. If Streaming, ActiveRest or PassiveRest closed its
// connection, only Init makes a new one (evaluations don't), with the user's context if it sends one, and waits for the features as at
// first.
//
// It fails with a PROVIDER_FATAL error if FeatureHub stops the connection for good (e.g. the SDK key is rejected)
// or the config is invalid or shut down (a new provider is then needed). If a new connection of a running provider is
// stopped, or its new settings are invalid, the error is an ordinary one, and the features held go on being served. If the features just have not arrived in time,
// or ctx is cancelled, it fails with an ordinary error, the connection carries on, and the provider emits PROVIDER_READY
// when they do.
func (c *Config) InitWithContext(ctx context.Context, evaluationContext openfeature.EvaluationContext) error {
	start := time.Now()
	defer c.initStarted()()
	if c.closed.Load() {
		return c.initError(errors.NewErrConfigClosed())
	}
	if err := c.Validate(); err != nil {
		return c.initError(err)
	}

	var sent *sentContext
	if !c.ClientEvaluated() {
		fhContext, err := mapEvaluationContext(evaluationContext.TargetingKey(), evaluationContext.Attributes())
		if err != nil {
			return &providerInitError{
				init:  &openfeature.ProviderInitError{ErrorCode: openfeature.InvalidContextCode, Message: err.Error()},
				cause: err,
			}
		}
		sent = newSentContext(fhContext)
		sent.call = c.context.calls.Add(1)
	}
	// a provider that is running (and now registered for another domain, say) carries on as it is, with no request: the
	// next evaluation with the user's changed attributes makes it (the protocol's one_user_enforced.already_running)
	if running, err := c.isRunning(ctx, start, sent); err != nil {
		return c.initError(err)
	} else if running {
		return nil
	}
	if err := c.connectWithin(ctx, start, sent); err != nil {
		return err
	}

	if err := c.waitForData(ctx, start); err != nil {
		return err
	}
	if sent != nil {
		if err := c.waitForContext(ctx, start, sent.header); err != nil {
			return err
		}
	}
	c.running.Store(true)
	if err := c.leftWithNoConnection(ctx, start); err != nil {
		return err
	}
	c.succeeded.Store(true)
	return nil
}

// leftWithNoConnection is the error of an Init whose connection was closed as it was made, with none made since: the provider has
// features, but nothing will update them until another Init makes a connection. That one's features make it READY. (If another
// Init is still making it when this one's time runs out, that is an error too, as it may yet fail. Not for
// a provider an Init has succeeded for before, which carries on with its features: what makes the connection says if it can't be made.)
func (c *Config) leftWithNoConnection(ctx context.Context, start time.Time) error {
	var deadline <-chan time.Time
	if c.WaitForData != nil {
		timer := time.NewTimer(*c.WaitForData - time.Since(start))
		defer timer.Stop()
		deadline = timer.C
	}
	if !c.lockEdge(ctx.Done(), deadline) {
		if c.succeeded.Load() {
			return nil
		}
		c.readyMu.Lock()
		defer c.readyMu.Unlock()
		if repository := c.repo(); repository != nil && repository.isConnection(repository.featuresBroughtBy()) {
			return nil // the new connection has brought its features already
		}
		c.announceContext = true
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return c.notReadyInTime()
	}
	defer c.edgeMu.Unlock()
	switch {
	case c.closed.Load():
		return c.initError(errors.NewErrConfigClosed())
	case c.client != nil:
		return nil
	}
	c.readyMu.Lock()
	c.announceContext = true
	c.readyMu.Unlock()
	return generalError(errors.NewErrEdgeStopped(errors.ErrClientClosed))
}

// connectWithin is connect, waiting no longer than Init may (until ctx is done, or WaitForData from start runs out):
// connecting makes the first request, and a server can accept it and never answer (the protocol's
// providers.initialisation.covers_start). When Init gives up, connecting carries on, and PROVIDER_READY announces the
// features if they arrive.
func (c *Config) connectWithin(ctx context.Context, start time.Time, sent *sentContext) error {
	var deadline <-chan time.Time
	if c.WaitForData != nil {
		timer := time.NewTimer(*c.WaitForData - time.Since(start))
		defer timer.Stop()
		deadline = timer.C
	}

	result := make(chan error)
	abandoned := make(chan struct{})
	go func() {
		err := c.connect(sent)
		select {
		case result <- err:
		case <-abandoned:
			if err != nil && c.Logger != nil {
				c.Logger.WithError(err).Error("connecting failed, after Init had given up waiting for it")
			}
		}
	}()

	select {
	case err := <-result:
		if err != nil {
			return c.initError(err)
		}
		return nil
	case <-ctx.Done():
		close(abandoned)
		return c.gaveUp(ctx.Err())
	case <-deadline:
		close(abandoned)
		return c.gaveUp(c.notReadyInTime())
	}
}

// notReadyInTime is the (GENERAL) error of an Init whose WaitForData ran out:
func (c *Config) notReadyInTime() error {
	return generalError(fmt.Errorf("%s did not become ready within %s", c.source(), *c.WaitForData))
}

// generalError is an Init error that the provider may recover from by itself:
func generalError(cause error) error {
	return &providerInitError{
		init:  &openfeature.ProviderInitError{ErrorCode: openfeature.GeneralCode, Message: cause.Error()},
		cause: cause,
	}
}

// waitForContext waits, after the first features, for the features of the context Init was given, for a source
// that is sent the context: an Init with a new context changes it (the protocol's providers.initialisation: a
// context change still in progress at the deadline is a GENERAL error, not success with another context's
// features). It gives up when ctx is done, WaitForData (from start) runs out, the source stops for good, or the only
// request for them has failed (a polling interval of 0). If the features arrive after that, PROVIDER_READY announces them.
// If another context has been asked for since, this one's features won't arrive, so it waits for that one's.
func (c *Config) waitForContext(ctx context.Context, start time.Time, header string) error {
	var deadline <-chan time.Time
	if c.WaitForData != nil {
		timer := time.NewTimer(*c.WaitForData - time.Since(start))
		defer timer.Stop()
		deadline = timer.C
	}
	ticker := time.NewTicker(stopCheckInterval)
	defer ticker.Stop()

	general := func(why string) error {
		return generalError(fmt.Errorf("the features for the evaluation context Init was given %s", why))
	}
	for {
		repository := c.repo()
		if repository == nil {
			return c.initError(errors.NewErrConfigClosed())
		}
		signal := c.context.arrival()
		if repository.featuresFor(header) || repository.featuresFor(c.context.activeHeader()) {
			return nil
		}
		if client, known := c.tryEdgeClient(); known {
			if client == nil || client.Stopped() {
				if c.closed.Load() {
					return c.initError(errors.NewErrConfigClosed())
				}
				return general("can't be fetched: the source has stopped")
			}
			if err := c.onlyRequestFailed(client); err != nil {
				return c.gaveUpOnContext(repository, general("did not arrive: "+err.Error()))
			}
		}
		c.pollIfPassive()
		select {
		case <-signal:
		case <-ctx.Done():
			return c.gaveUpOnContext(repository, ctx.Err())
		case <-deadline:
			return c.gaveUpOnContext(repository, general(fmt.Sprintf("did not arrive within %s", *c.WaitForData)))
		case <-ticker.C:
		}
	}
}

// gaveUpOnContext is called when Init stops waiting for its context's features. If they have arrived after all it returns
// nil; otherwise it returns err, and their arrival will be announced with a PROVIDER_READY event:
func (c *Config) gaveUpOnContext(repository *ClientFeatureHubRepository, err error) error {
	c.readyMu.Lock()
	defer c.readyMu.Unlock()
	if repository.featuresFor(c.context.activeHeader()) {
		return nil
	}
	c.announceContext = true
	return err
}

// initError makes an Init error that can never be recovered from (the connection was stopped for good, or the
// config is invalid or shut down) a PROVIDER_FATAL one:
func (c *Config) initError(err error) error {
	var stopped *errors.ErrEdgeStopped
	var badConfig *errors.ErrBadConfig
	if (goerrors.As(err, &stopped) || goerrors.As(err, &badConfig)) && c.running.Load() && !c.closed.Load() {
		// a running provider whose new connection was refused, or can't be made with its new settings, goes on serving
		// the features it has, and OpenFeature would answer reads of a fatal one itself (the protocol's
		// one_user_enforced.already_running)
		return &providerInitError{
			init:  &openfeature.ProviderInitError{ErrorCode: openfeature.GeneralCode, Message: err.Error()},
			cause: err,
		}
	}
	var closed *errors.ErrConfigClosed
	if goerrors.As(err, &stopped) || goerrors.As(err, &badConfig) || goerrors.As(err, &closed) {
		return &providerInitError{
			init:  &openfeature.ProviderInitError{ErrorCode: openfeature.ProviderFatalCode, Message: err.Error()},
			cause: err,
		}
	}
	if goerrors.Is(err, errors.ErrAnotherUser) {
		return &providerInitError{
			init:  &openfeature.ProviderInitError{ErrorCode: openfeature.InvalidContextCode, Message: err.Error()},
			cause: err,
		}
	}
	return err
}

// providerInitError is an Init error with an OpenFeature error code. It unwraps to both the
// openfeature.ProviderInitError (which is how OpenFeature finds its code) and the cause, so callers can match the
// cause (e.g. errors.ErrKeyRejected) with errors.Is and errors.As:
type providerInitError struct {
	init  *openfeature.ProviderInitError
	cause error
}

func (e *providerInitError) Error() string {
	return e.cause.Error()
}

func (e *providerInitError) Unwrap() []error {
	return []error{e.init, e.cause}
}

// waitForData waits for the repository to have its first features, the edge client to stop, the config to be
// shut down, ctx to be done, WaitForData (from start) to run out, or the only request to fail (a polling interval of 0):
func (c *Config) waitForData(ctx context.Context, start time.Time) error {
	ready := c.readyChan()

	var deadline <-chan time.Time
	if c.WaitForData != nil {
		timer := time.NewTimer(*c.WaitForData - time.Since(start))
		defer timer.Stop()
		deadline = timer.C
	}
	ticker := time.NewTicker(stopCheckInterval)
	defer ticker.Stop()

	select {
	case <-ready:
		return nil
	default:
	}
	for {
		if c.closed.Load() {
			return c.initError(errors.NewErrConfigClosed())
		}
		if client, known := c.tryEdgeClient(); known {
			if client == nil {
				if c.closed.Load() {
					return c.initError(errors.NewErrConfigClosed())
				}
				// its connection was closed, and only another Init makes a new one
				return c.gaveUp(generalError(errors.NewErrEdgeStopped(errors.ErrClientClosed)))
			}
			if client.Stopped() {
				if err := c.stopError(client); err != nil {
					return c.initError(err)
				}
			}
			if err := c.onlyRequestFailed(client); err != nil {
				return c.gaveUp(generalError(err))
			}
		}
		c.pollIfPassive() // OpenFeature answers reads itself during Init, so they can't ask again after a failure
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return c.gaveUp(ctx.Err())
		case <-deadline:
			return c.gaveUp(c.notReadyInTime())
		case <-ticker.C:
		}
	}
}

// source names where the features come from, for messages: the snapshot URL, or the FeatureHub server (without its query,
// user and password, which can hold secrets):
func (c *Config) source() string {
	if c.Snapshot != nil {
		return safe.URL(c.Snapshot.URL)
	}
	return safe.URL(c.ServerAddress)
}

// gaveUp is called when Init stops waiting for the first features. If they have arrived after all it returns nil;
// otherwise it returns err, and their arrival will be announced with a PROVIDER_READY event:
func (c *Config) gaveUp(err error) error {
	c.readyMu.Lock()
	defer c.readyMu.Unlock()
	select {
	case <-c.ready:
		return nil
	default:
	}
	c.announceReady = true
	return err
}

// readyChan returns the channel closed when the repository first has features:
func (c *Config) readyChan() chan struct{} {
	c.readyMu.Lock()
	defer c.readyMu.Unlock()
	if c.ready == nil {
		c.ready = make(chan struct{})
	}
	return c.ready
}

// featuresReady is called (by the repository) when it first has features. It releases a waiting Init, or emits
// PROVIDER_READY if Init has already given up:
func (c *Config) featuresReady() {
	c.readyMu.Lock()
	if c.ready == nil {
		c.ready = make(chan struct{})
	}
	select {
	case <-c.ready:
	default:
		close(c.ready)
	}
	announce := c.announceReady
	if announce {
		c.running.Store(true)
		c.succeeded.Store(true)
	}
	c.readyMu.Unlock()

	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	if announce && c.replacedEnd == nil { // (otherwise contextFeatures, called next, knows whose features they are)
		c.sendReady()
	}
}

// sendReady emits PROVIDER_READY, which is also the news that a connection replacing a stopped one has its features.
// eventsMu must be held, so that a connection that stops meanwhile is reported after it, or, if it was
// before it, isn't followed by READY:
func (c *Config) sendReady() {
	c.replacedEnd = nil
	if c.stale != nil {
		return
	}
	c.sendAfterInit(openfeature.Event{
		EventType:            openfeature.ProviderReady,
		ProviderEventDetails: openfeature.ProviderEventDetails{Message: "FeatureHub features have arrived"},
	})
}

func isStale(event openfeature.Event) bool { return event.EventType == openfeature.ProviderStale }

// dropHeldReady drops a PROVIDER_READY held until after Init, as it is no longer so. eventsMu must be held:
func (c *Config) dropHeldReady() {
	c.heldEvents = slices.DeleteFunc(c.heldEvents, func(held openfeature.Event) bool { return held.EventType == openfeature.ProviderReady })
}

// contextFeatures is called (by the repository) when a full set of features has arrived. It wakes whatever waits for a
// context's features, and emits PROVIDER_READY if an Init has given up waiting for them, or if they are the first of a
// connection that replaced one that had stopped for good (the protocol's transport.replaced_connection.starts_afresh).
// connection is the one they came from (0 if it isn't known), as news of an earlier one's can be late:
func (c *Config) contextFeatures(connection int) {
	c.readyMu.Lock()
	announce := false
	if repository := c.repo(); c.announceContext && repository != nil && repository.featuresFor(c.context.activeHeader()) {
		announce, c.announceContext = true, false
		c.running.Store(true)
		c.succeeded.Store(true)
	}
	c.readyMu.Unlock()
	c.eventsMu.Lock()
	if c.replacedEnd != nil {
		// whatever Init gave up waiting for, only the replacement's own features make the provider READY
		announce = connection == 0 || connection == c.replacedBy
	}
	if announce {
		c.sendReady()
	}
	c.eventsMu.Unlock()
	c.context.arrived()
}

// featuresChanged is called (by the repository) when features change after it is ready, and emits
// PROVIDER_CONFIGURATION_CHANGED with their keys:
func (c *Config) featuresChanged(keys []string) {
	c.emit(openfeature.Event{
		EventType: openfeature.ProviderConfigChange,
		ProviderEventDetails: openfeature.ProviderEventDetails{
			Message:     "FeatureHub features have changed",
			FlagChanges: keys,
		},
	})
}

// emit sends an event to OpenFeature, unless the config has been shut down. It never blocks: if OpenFeature is
// not reading events (e.g. the provider is not registered) and the buffer is full, the event is dropped. It follows any
// event held until after Init (see emitAfterInit).
func (c *Config) emit(event openfeature.Event) {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	if len(c.heldEvents) > 0 {
		c.hold(event)
		return
	}
	c.send(event)
}

// hold keeps an event until after Init, up to as many as can be waiting to be read. (A longer queue would grow for as
// long as an Init with no limit waits.) eventsMu must be held:
func (c *Config) hold(event openfeature.Event) {
	if len(c.heldEvents) >= eventBufferSize {
		return
	}
	c.heldEvents = append(c.heldEvents, event)
}

// send is emit, now. eventsMu must be held:
func (c *Config) send(event openfeature.Event) {
	if c.closed.Load() {
		return
	}
	event.ProviderName = ProviderName
	select {
	case c.events <- event:
	default:
		if c.Logger != nil {
			c.Logger.WithField("event", event.EventType).Warn("provider event dropped, as OpenFeature is not reading them")
		}
	}
}

// afterInitDelay is how long after Init returns an event that changes the provider's state is held: OpenFeature records
// Init's result (READY, or ERROR) on its own goroutine once Init returns, which would otherwise replace the state of an
// event it had already read from the event channel.
const afterInitDelay = 100 * time.Millisecond

// emitAfterInit emits a PROVIDER_READY or PROVIDER_STALE, or, while an Init is running and until its result has been
// recorded, holds it (see afterInitDelay):
func (c *Config) emitAfterInit(event openfeature.Event) {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	c.sendAfterInit(event)
}

// sendAfterInit is emitAfterInit. eventsMu must be held:
func (c *Config) sendAfterInit(event openfeature.Event) {
	if c.initsRunning > 0 || c.settling > 0 || len(c.heldEvents) > 0 {
		c.hold(event)
		return
	}
	c.send(event)
}

// initStarted records an Init starting, and returns the function to call when it returns. The events held are then
// emitted, once OpenFeature has recorded its result. A provider that has gone stale says so again (it may be registered
// for another domain), as OpenFeature has just made it READY. So does one whose stopped connection has been replaced by one
// that has no features yet:
func (c *Config) initStarted() func() {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	c.initsRunning++
	staleAlready := c.stale != nil
	return func() {
		c.eventsMu.Lock()
		defer c.eventsMu.Unlock()
		c.initsRunning--
		c.settling++
		stale := c.stale
		if !staleAlready || stale == nil {
			stale = c.replacedEnd
		}
		if stale != nil && isStale(*stale) && !slices.ContainsFunc(c.heldEvents, isStale) {
			c.hold(*stale)
		}
		time.AfterFunc(afterInitDelay, func() {
			c.eventsMu.Lock()
			defer c.eventsMu.Unlock()
			c.settling--
			if c.initsRunning > 0 || c.settling > 0 {
				return // the last of them emits the events
			}
			held := c.heldEvents
			c.heldEvents = nil
			for _, event := range held {
				c.send(event)
			}
		})
	}
}

// ShutdownWithContext implements openfeature.ContextAwareStateHandler: Shutdown, returning ctx's error if it is
// done first (Shutdown carries on, bounded by CloseTimeout).
func (c *Config) ShutdownWithContext(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		c.Shutdown()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BooleanEvaluation implements openfeature.FeatureProvider for BOOLEAN features.
func (c *Config) BooleanEvaluation(ctx context.Context, flag string, defaultValue bool, flatCtx openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
	r := c.resolve(ctx, flag, flatCtx, models.TypeBoolean)
	if r.failed() || r.value == nil {
		return openfeature.BoolResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.detail}
	}
	switch v := r.value.(type) {
	case bool:
		return openfeature.BoolResolutionDetail{Value: v, ProviderResolutionDetail: r.detail}
	case string: // interceptors supply strings
		if v == "true" || v == "false" {
			return openfeature.BoolResolutionDetail{Value: v == "true", ProviderResolutionDetail: r.detail}
		}
	}
	return openfeature.BoolResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.mismatch(flag, "has a value that is not a boolean", "boolean")}
}

// StringEvaluation implements openfeature.FeatureProvider for STRING features.
func (c *Config) StringEvaluation(ctx context.Context, flag string, defaultValue string, flatCtx openfeature.FlattenedContext) openfeature.StringResolutionDetail {
	r := c.resolve(ctx, flag, flatCtx, models.TypeString)
	if r.failed() || r.value == nil {
		return openfeature.StringResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.detail}
	}
	if v, ok := r.value.(string); ok {
		return openfeature.StringResolutionDetail{Value: v, ProviderResolutionDetail: r.detail}
	}
	// an interceptor's number or boolean: its string form
	return openfeature.StringResolutionDetail{Value: models.WireValue(r.value), ProviderResolutionDetail: r.detail}
}

// FloatEvaluation implements openfeature.FeatureProvider for NUMBER features.
func (c *Config) FloatEvaluation(ctx context.Context, flag string, defaultValue float64, flatCtx openfeature.FlattenedContext) openfeature.FloatResolutionDetail {
	r := c.resolve(ctx, flag, flatCtx, models.TypeNumber)
	if r.failed() || r.value == nil {
		return openfeature.FloatResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.detail}
	}
	if v, ok := toFloat(r.value); ok {
		return openfeature.FloatResolutionDetail{Value: v, ProviderResolutionDetail: r.detail}
	}
	return openfeature.FloatResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.mismatch(flag, "has a value that is not a number", "float")}
}

// IntEvaluation implements openfeature.FeatureProvider for NUMBER features whose value is a whole number. A
// fractional value is a TYPE_MISMATCH, rather than being rounded.
func (c *Config) IntEvaluation(ctx context.Context, flag string, defaultValue int64, flatCtx openfeature.FlattenedContext) openfeature.IntResolutionDetail {
	r := c.resolve(ctx, flag, flatCtx, models.TypeNumber)
	if r.failed() || r.value == nil {
		return openfeature.IntResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.detail}
	}
	if v, ok := toFloat(r.value); ok && v == math.Trunc(v) && v >= math.MinInt64 && v < math.MaxInt64 {
		return openfeature.IntResolutionDetail{Value: int64(v), ProviderResolutionDetail: r.detail}
	}
	return openfeature.IntResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.mismatch(flag, "has a value that is not an integer", "integer")}
}

// ObjectEvaluation implements openfeature.FeatureProvider for JSON features, whose value must be a JSON object: it
// is decoded into a map[string]any (as encoding/json does). Invalid JSON is a PARSE_ERROR; JSON that is not an
// object is a TYPE_MISMATCH.
func (c *Config) ObjectEvaluation(ctx context.Context, flag string, defaultValue any, flatCtx openfeature.FlattenedContext) openfeature.InterfaceResolutionDetail {
	r := c.resolve(ctx, flag, flatCtx, models.TypeJSON)
	if r.failed() || r.value == nil {
		return openfeature.InterfaceResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.detail}
	}
	decoded := r.value
	if raw, ok := r.value.(string); ok {
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			return openfeature.InterfaceResolutionDetail{
				Value: defaultValue,
				ProviderResolutionDetail: openfeature.ProviderResolutionDetail{
					ResolutionError: openfeature.NewParseErrorResolutionError(fmt.Sprintf("Flag '%s' contains invalid JSON.", flag)),
					Reason:          openfeature.ErrorReason,
					FlagMetadata:    r.detail.FlagMetadata,
				},
			}
		}
	}
	if object, ok := decoded.(map[string]any); ok {
		return openfeature.InterfaceResolutionDetail{Value: object, ProviderResolutionDetail: r.detail}
	}
	return openfeature.InterfaceResolutionDetail{Value: defaultValue, ProviderResolutionDetail: r.mismatch(flag, "is not a JSON object", "object")}
}

// resolution is a feature's raw value for an evaluation, and its resolution details (which hold the error if it
// could not be resolved):
type resolution struct {
	value  any
	detail openfeature.ProviderResolutionDetail
}

func (r resolution) failed() bool {
	return r.detail.Error() != nil
}

// mismatch is a TYPE_MISMATCH for a value that can't be the type asked for. (Its message has no value in it, as that can be
// a secret, or a URL with one.)
func (r resolution) mismatch(flag string, why string, kind string) openfeature.ProviderResolutionDetail {
	return openfeature.ProviderResolutionDetail{
		ResolutionError: openfeature.NewTypeMismatchResolutionError(fmt.Sprintf("Flag '%s' %s and cannot be resolved as %s.", flag, why, kind)),
		Reason:          openfeature.ErrorReason,
		FlagMetadata:    r.detail.FlagMetadata,
	}
}

// resolve finds the value of a feature for an evaluation context, as every FeatureHub provider does (see the
// openfeature-resolution specification). Before evaluating: a provider that has not finished initialising is
// PROVIDER_NOT_READY, one whose source rejected it before it had features (or that has been shut down) is
// PROVIDER_FATAL, and an invalid context is INVALID_CONTEXT. A provider that sends the context (a server-evaluated
// key, or a snapshot with SendContext) is for one user: an evaluation with another user key (or none) is
// INVALID_CONTEXT, and changes nothing. It has one active context: an evaluation with other attributes changes it, and
// waits for its features, or is PROVIDER_NOT_READY if they don't arrive in time (see awaitContext). Then:
//   - a key the repository doesn't have is FLAG_NOT_FOUND, even if an interceptor matches it: interceptors only
//     change the values of features that exist
//   - a feature of another type is TYPE_MISMATCH
//   - a value interceptor's override, checked first, supplies the value (with no strategy)
//   - otherwise, for a feature with rollout strategies, the first strategy that matches the context, or the
//     feature's own value if none does
//   - otherwise the feature's value (with v, the strategy the server applied, for a server-evaluated feature)
//
// The reason is TARGETING_MATCH (with the strategy's id as the variant) when a strategy supplied the value, or SPLIT
// for a percentage strategy matched here; otherwise STATIC. A nil value (no value set) returns the default value,
// with the reason DISABLED (and the strategy that matched, if any, as the variant). The flag metadata is the
// feature's properties, with featureVersion and featureType. Every evaluation (of an unknown key too, or while there
// are no features) asks the edge client to poll in passive REST mode. It takes no lock (see "Feature reads take no lock" in CLAUDE.md).
func (c *Config) resolve(ctx context.Context, flag string, flatCtx openfeature.FlattenedContext, featureType models.FeatureValueType) resolution {
	repository := c.repo()
	switch {
	case repository == nil:
		return failure(openfeature.NewProviderFatalResolutionError(shutDownMessage), nil)
	case c.failed.Load():
		return failure(openfeature.NewProviderFatalResolutionError(rejectedMessage), nil)
	case !repository.IsReady():
		// Even a resolution that fails says who the user is, once the provider has been given a context to start with. One with
		// a changed context asks for its features, below, and waits for them, as any after it for that context does. (The first
		// context's Init has waited for.)
		if !c.ClientEvaluated() && c.context.active.Load() != nil {
			if fhContext, err := mapEvaluationContext("", flatCtx); err == nil {
				if !c.isUser(fhContext.Userkey) {
					return anotherUser()
				}
				if c.context.asked.Load() || newSentContext(fhContext).header != c.context.activeHeader() {
					break
				}
			}
		}
		c.pollIfPassive()
		return failure(openfeature.NewProviderNotReadyResolutionError("FeatureHub provider has not completed initialization."), nil)
	}

	// a source that is sent the context has one active context: the features are only ever those of the
	// evaluation's own context
	features := repository.featureMap
	if !c.ClientEvaluated() {
		fhContext, err := mapEvaluationContext("", flatCtx)
		if err != nil {
			return failure(openfeature.NewInvalidContextResolutionError(err.Error()), nil)
		}
		if !c.isUser(fhContext.Userkey) {
			return anotherUser()
		}
		set, failed := c.awaitContext(ctx, repository, newSentContext(fhContext))
		if failed != nil {
			return *failed
		}
		features = func() map[string]*models.FeatureState { return set.features }
	}

	var fhContext *models.Context
	mapContext := func() error {
		if fhContext != nil {
			return nil
		}
		var err error
		fhContext, err = mapEvaluationContext("", flatCtx)
		return err
	}
	if c.ClientEvaluated() {
		if err := mapContext(); err != nil {
			return failure(openfeature.NewInvalidContextResolutionError(err.Error()), nil)
		}
	}

	c.pollIfPassive() // for a flag that isn't held too: it may be new
	feature, matched, value, _ := repository.getFeatureFrom(features(), ctx, flag)
	if feature == nil {
		return failure(openfeature.NewFlagNotFoundResolutionError(fmt.Sprintf("Flag '%s' was not found in this FeatureHub environment.", flag)), nil)
	}
	if feature.Type != featureType {
		return failure(openfeature.NewTypeMismatchResolutionError(
			fmt.Sprintf("Flag '%s' is of type %s and cannot be resolved as %s.", flag, safe.FeatureType(string(feature.Type)), featureType)), feature)
	}
	if matched {
		return resolved(value, "", false, feature)
	}

	if len(feature.Strategies) > 0 {
		if err := mapContext(); err != nil {
			return failure(openfeature.NewInvalidContextResolutionError(err.Error()), nil)
		}
		if strategy := feature.Strategies.Match(fhContext, feature.ID); strategy != nil {
			return resolved(strategy.Value, strategy.ID, strategy.Percentage != 0, feature)
		}
		return resolved(value, "", false, feature)
	}

	// the server (or a snapshot server) has already applied any strategy, and says which in v
	strategyID := ""
	if feature.StrategyID != nil {
		strategyID = *feature.StrategyID
	}
	return resolved(value, strategyID, false, feature)
}

// rejectedMessage is the error of an evaluation once FeatureHub has rejected the provider before it had features:
const rejectedMessage = "FeatureHub rejected this API key, or the environment no longer exists."

// shutDownMessage is the error of everything asked of a provider that has been shut down:
const shutDownMessage = "the FeatureHub provider has been shut down: create a new provider"

// anotherUser is the failure of a resolution for another user than the provider's, for one that sends the context: no
// request is made, and the provider goes on serving its own user (the protocol's single_context.one_user_enforced).
func anotherUser() resolution {
	return failure(openfeature.NewInvalidContextResolutionError(errors.ErrAnotherUser.Error()), nil)
}

func resolved(value any, strategyID string, split bool, feature *models.FeatureState) resolution {
	reason := openfeature.StaticReason
	switch {
	case value == nil:
		reason = openfeature.DisabledReason
	case strategyID != "" && split:
		reason = openfeature.SplitReason
	case strategyID != "":
		reason = openfeature.TargetingMatchReason
	}
	return resolution{
		value:  value,
		detail: openfeature.ProviderResolutionDetail{Reason: reason, Variant: strategyID, FlagMetadata: flagMetadata(feature)},
	}
}

func failure(err openfeature.ResolutionError, feature *models.FeatureState) resolution {
	return resolution{
		detail: openfeature.ProviderResolutionDetail{ResolutionError: err, Reason: openfeature.ErrorReason, FlagMetadata: flagMetadata(feature)},
	}
}

// flagMetadata is a feature's properties, with its version (featureVersion) and type (featureType), which replace
// any properties of the same names; nil for no feature:
func flagMetadata(feature *models.FeatureState) openfeature.FlagMetadata {
	if feature == nil {
		return nil
	}
	metadata := make(openfeature.FlagMetadata, len(feature.Properties)+2)
	for k, v := range feature.Properties {
		metadata[k] = v
	}
	if feature.Version >= 0 {
		metadata["featureVersion"] = feature.Version
	}
	if feature.Type != "" {
		metadata["featureType"] = string(feature.Type)
	}
	return metadata
}

func toFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(v, 64)
		return f, err == nil
	}
	return 0, false
}
