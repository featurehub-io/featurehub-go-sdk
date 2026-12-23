package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/pkg/models"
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

// contextFeatures is called (by the repository) when features fetched for a context have arrived:
func (c *Config) contextFeatures() {
	c.context.arrived()
}

// setActiveContext makes a context (its x-featurehub header and attributes) the active one: the one sent to the
// source. edgeMu must be held until the edge client has been told of it (ContextChange), so that when several contexts are
// asked for at once the active one is the one the edge client was last told of.
func (c *Config) setActiveContext(header string, attributes map[string][]string) {
	c.contextAttributes.Store(&attributes)
	c.context.active.Store(&header)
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
//     without asking the source again (but for passive polling's usual refresh), and one for yet another context starts a new change.
//   - If an Init makes another context the active one meanwhile, this one's features won't arrive: it is
//     PROVIDER_NOT_READY at once.
//   - Once the source has stopped for good, nothing can be fetched: a change only records the context, and only
//     the context the features held belong to resolves; any other is PROVIDER_NOT_READY.
//
// No resolution is ever answered from another context's features, as long as the edge client says which context
// its features are for (interfaces.ProcessFeaturesFor, as the polling and snapshot clients do). Features it doesn't
// say this of (ProcessFeatures) are taken to be the active context's.
func (c *Config) awaitContext(ctx context.Context, repository *ClientFeatureHubRepository, header string, attributes map[string][]string) (*featureSet, *resolution) {
	if set := repository.setFor(header); set != nil && c.context.activeHeader() == header {
		return set, nil
	}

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

	client, stopped, changed := c.changeContext(header, attributes)
	if !changed && !stopped {
		c.pollIfPassive() // its request may have failed, and nothing else asks again (at most once an interval)
	}

	ticker := time.NewTicker(stopCheckInterval)
	defer ticker.Stop()
	for {
		_, signal := c.context.channels()
		if set := repository.setFor(header); set != nil {
			return set, nil
		}
		if c.context.activeHeader() != header {
			return nil, notReadyForContext("another context has replaced it")
		}
		if stopped {
			r := failure(openfeature.NewProviderNotReadyResolutionError(
				"FeatureHub has stopped sending features, so none can be fetched for this evaluation context"), nil)
			return nil, &r
		}
		select {
		case <-signal:
		case <-ticker.C:
			if c.closed.Load() {
				r := failure(openfeature.NewProviderFatalResolutionError("the FeatureHub provider has been shut down"), nil)
				return nil, &r
			}
			stopped = client.Stopped()
		case <-timer.C:
			return nil, notReadyForContext("")
		case <-ctx.Done():
			return nil, notReadyForContext(ctx.Err().Error())
		}
	}
}

// changeContext makes a resolution's context the active one, if it isn't already, and asks the edge client for its
// features unless it has stopped. It returns the client (nil if there is none), whether it has stopped, and whether the
// context changed.
func (c *Config) changeContext(header string, attributes map[string][]string) (interfaces.EdgeClient, bool, bool) {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()
	stopped := c.client == nil || c.client.Stopped()
	if c.context.activeHeader() == header {
		return c.client, stopped, false
	}
	c.setActiveContext(header, attributes)
	if !stopped {
		c.client.ContextChange(header)
	}
	return c.client, stopped, true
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

// currentEdgeClient is the edge client, or nil if there is none:
func (c *Config) currentEdgeClient() interfaces.EdgeClient {
	c.edgeMu.Lock()
	defer c.edgeMu.Unlock()
	return c.client
}

// contextHeader is the x-featurehub header of a resolution's context, and its attributes:
func contextHeader(flatCtx openfeature.FlattenedContext) (string, map[string][]string, error) {
	fhContext, err := mapEvaluationContext("", flatCtx)
	if err != nil {
		return "", nil, err
	}
	attributes := fhContext.WireAttributes()
	return models.HeaderFromAttributes(attributes), attributes, nil
}
