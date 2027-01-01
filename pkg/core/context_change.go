package core

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/open-feature/go-sdk/openfeature"
)

// DefaultContextChangeWait is the longest a resolution waits for a new context's features when WithWaitForData is
// not set (see awaitContext).
const DefaultContextChangeWait = 10 * time.Second

// singleContext is the one active context of a provider that sends the context (a server-evaluated key, or a
// snapshot with SendContext): the source evaluates the features for one context at a time, so the repository
// holds one context's features (the protocol's providers.context_change.single_context).
type singleContext struct {
	active atomic.Pointer[string] // the x-featurehub header of the active context (nil: none yet)
	asked  atomic.Bool            // a resolution made it the active one, rather than an Init

	calls      atomic.Int64 // numbers the calls that give a context (sentContext.call)
	activeCall int64        // the latest call to have made its context the active one (guarded by edgeMu)
	initCall   int64        // the latest Init to have done so (guarded by edgeMu)

	mu     sync.Mutex    // guards turn and signal
	turn   chan struct{} // holds a token while a resolution changes the context or waits for its features
	signal chan struct{} // closed (and replaced) when a context's features arrive
}

// activeHeader is the x-featurehub header of the active context, or "" if there is none. It takes no lock.
func (s *singleContext) activeHeader() string {
	if header := s.active.Load(); header != nil {
		return *header
	}
	return ""
}

// channels returns the turn and the current signal, making them on first use:
func (s *singleContext) channels() (chan struct{}, chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn == nil {
		s.turn = make(chan struct{}, 1)
	}
	if s.signal == nil {
		s.signal = make(chan struct{})
	}
	return s.turn, s.signal
}

// arrived wakes the resolutions waiting for a context's features:
func (s *singleContext) arrived() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.signal != nil {
		close(s.signal)
	}
	s.signal = make(chan struct{})
}

// sentContext is an evaluation context, for a source that is sent it:
type sentContext struct {
	header     string              // its x-featurehub header
	attributes map[string][]string // its attributes (models.Context.WireAttributes)
	user       string              // its user key, "" for an anonymous user
	call       int64               // which call gave it, in the order they were made: an older one doesn't replace a newer one's
}

func newSentContext(fhContext *models.Context) *sentContext {
	attributes := fhContext.WireAttributes()
	return &sentContext{header: models.HeaderFromAttributes(attributes), attributes: attributes, user: fhContext.Userkey}
}

// isUser reports whether a user key ("" for an anonymous user) is the provider's user's, for a provider that sends the
// context: it is for one user (the protocol's single_context.one_user_enforced). The first to be asked about is the user.
// It takes no lock.
func (c *Config) isUser(key string) bool {
	if c.user.Load() == nil && c.user.CompareAndSwap(nil, &key) {
		return true
	}
	return *c.user.Load() == key
}

// setActiveContext makes a context the active one: the one sent to the
// source. edgeMu must be held until the edge client has been told of it (ContextChange), so that when several contexts are
// asked for at once the active one is the one the edge client was last told of. The repository is told first, so that
// the features held are known to be the previous context's before a resolution can ask for the new one's.
func (c *Config) setActiveContext(sent *sentContext) {
	if repository := c.repo(); repository != nil {
		repository.contextChanged(sent.header)
	}
	c.contextAttributes.Store(&sent.attributes)
	c.context.active.Store(&sent.header)
}

// AwaitContextChange waits for a change of context that has begun to be told to the edge client (EdgeClient.ContextChange).
// It is for edge clients: a rejection (or a stale environment) that arrives as the context changes was for the previous one
// and must be ignored, and until the edge client has been told it can't see that. It must not be called from a method the
// config calls (an EdgeProviderFunc, ContextChange or Close).
func (c *Config) AwaitContextChange() {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()
}

// onlyRequestFailed is why the features awaited will not come, or nil if they still may: with a polling interval of 0
// the only request for them has failed, and nothing asks again.
func (c *Config) onlyRequestFailed(client interfaces.EdgeClient) error {
	reporter, ok := client.(interfaces.RequestReporter)
	if !ok || c.Timeout() != 0 || c.EdgeType() == models.EdgeStreaming {
		return nil
	}
	if err := reporter.RequestFailed(); err != nil {
		return fmt.Errorf("the request for the features failed, and with a polling interval of 0 there is no other: %w", err)
	}
	return nil
}

// contextWait is the longest a resolution waits for its context's features: WaitForData, or
// DefaultContextChangeWait if it isn't set.
func (c *Config) contextWait() time.Duration {
	if c.WaitForData != nil && *c.WaitForData > 0 {
		return *c.WaitForData
	}
	return DefaultContextChangeWait
}

// awaitContext makes sure the features held are those of the resolution's context (its x-featurehub header and
// attributes), for a provider that sends the context (the protocol's providers.context_change.single_context; Go
// is an asynchronous SDK, as its OpenFeature SDK gives each resolution its context). It returns the
// features to resolve from, or the failure to return:
//   - When the active context is the resolution's and the features held are its features, it returns at once,
//     taking no lock (the usual case: every resolution with the context given to Init).
//   - Otherwise resolutions take turns. One for another context starts a change: it becomes the active context,
//     and the edge client is asked for its features. It, and every resolution queued after it whatever its
//     context, waits for the active context's features, up to contextWait (from when it started waiting). If they
//     have not arrived by then, it is PROVIDER_NOT_READY; the next resolution for that context waits again,
//     without asking the source again (but for passive polling's usual refresh, once an interval, for as long as it
//     waits), and one for yet another context starts a new change.
//   - With a polling interval of 0 nothing asks again, so once the request has failed it, and any later one for that
//     context, is PROVIDER_NOT_READY at once. Shutdown ends the wait too.
//   - If an Init makes another context the active one meanwhile, this one's features won't arrive: it is
//     PROVIDER_NOT_READY at once.
//   - If the connection is replaced meanwhile (Streaming, ActiveRest or PassiveRest, then Init), the wait carries on with
//     the new one.
//   - Once the source has stopped for good, nothing can be fetched: a change only records the context, and only
//     the context the features held belong to resolves; any other is PROVIDER_NOT_READY.
//
// No resolution is ever answered from another context's features, as long as the edge client says which context
// its features are for (interfaces.ProcessFeaturesFor, as the polling and snapshot clients do). Features it doesn't
// say this of (ProcessFeatures) are taken to be the active context's.
func (c *Config) awaitContext(ctx context.Context, repository *ClientFeatureHubRepository, sent *sentContext) (*featureSet, *resolution) {
	header := sent.header
	if set := repository.readyFor(header); set != nil && c.context.activeHeader() == header {
		return set, nil
	}

	sent.call = c.context.calls.Add(1)
	timer := time.NewTimer(c.contextWait())
	defer timer.Stop()
	turn, _ := c.context.channels()
	select {
	case turn <- struct{}{}:
	case <-timer.C:
		return nil, notReadyForContext("")
	case <-ctx.Done():
		return nil, notReadyForContext(ctx.Err().Error())
	}
	defer func() { <-turn }()

	// (a connection may be being made, by an application's edge provider that is slow)
	if !c.lockEdge(ctx.Done(), timer.C) {
		if ctx.Err() != nil {
			return nil, notReadyForContext(ctx.Err().Error())
		}
		return nil, notReadyForContext("")
	}
	client, stopped := c.changeContext(sent)
	ticker := time.NewTicker(stopCheckInterval)
	defer ticker.Stop()
	for {
		_, signal := c.context.channels()
		if c.closed.Load() {
			return nil, notReadyForContext(shutDownMessage)
		}
		if set := repository.readyFor(header); set != nil {
			return set, nil
		}
		if c.context.activeHeader() != header {
			return nil, notReadyForContext("another context has replaced it")
		}
		if c.failed.Load() {
			r := failure(openfeature.NewProviderFatalResolutionError(rejectedMessage), nil)
			return nil, &r
		}
		if stopped {
			r := failure(openfeature.NewProviderNotReadyResolutionError(
				"FeatureHub has stopped sending features, so none can be fetched for this evaluation context"), nil)
			return nil, &r
		}
		if err := c.onlyRequestFailed(client); err != nil {
			return nil, notReadyForContext(err.Error())
		}
		c.pollIfPassive() // the request may have failed, and nothing else asks again (it does so at most once an interval)
		select {
		case <-signal:
		case <-ticker.C:
			// it may have been replaced, and the new one asked for the same context
			if current, known := c.tryEdgeClient(); known {
				client, stopped = current, current == nil || current.Stopped()
			}
		case <-timer.C:
			return nil, notReadyForContext("")
		case <-ctx.Done():
			return nil, notReadyForContext(ctx.Err().Error())
		}
	}
}

// changeContext makes a resolution's context the active one, if it isn't already, and asks the edge client for its
// features unless it has stopped. An Init called since the resolution was has a newer context, which stays (the protocol's
// requests.changed_by_a_listener); resolutions take turns, so they need no such check among themselves. It returns the client (nil if there is none), and whether it has stopped. edgeMu must be
// held, and is released.
func (c *Config) changeContext(sent *sentContext) (interfaces.EdgeClient, bool) {
	defer c.edgeMu.Unlock()
	stopped := c.client == nil || c.client.Stopped()
	if c.context.initCall > sent.call {
		return c.client, stopped
	}
	c.context.activeCall = max(c.context.activeCall, sent.call)
	if c.context.activeHeader() == sent.header {
		return c.client, stopped
	}
	c.setActiveContext(sent)
	c.context.asked.Store(true)
	if !stopped {
		c.client.ContextChange(sent.header)
	}
	return c.client, stopped
}

// notReadyForContext is the failure of a resolution whose context's features have not arrived in time:
func notReadyForContext(why string) *resolution {
	message := "the features for this evaluation context have not arrived yet"
	if why != "" {
		message += ": " + why
	}
	r := failure(openfeature.NewProviderNotReadyResolutionError(message), nil)
	return &r
}

// tryEdgeClient is the edge client (nil if there is none), or false if a connection is being made or closed just now: whoever is
// waiting for features then looks again later, so that it never waits longer than it may.
func (c *Config) tryEdgeClient() (interfaces.EdgeClient, bool) {
	if !c.edgeMu.TryLock() {
		return nil, false
	}
	defer c.edgeMu.Unlock()
	return c.client, true
}

// lockEdge locks edgeMu, or returns false if done or deadline comes first (either may be nil):
func (c *Config) lockEdge(done <-chan struct{}, deadline <-chan time.Time) bool {
	if c.edgeMu.TryLock() {
		return true
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if c.edgeMu.TryLock() {
				return true
			}
		case <-done:
			return false
		case <-deadline:
			return false
		}
	}
}
