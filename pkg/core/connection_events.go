package core

import (
	"fmt"
	"slices"
	"sync"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
)

// connectionEvents are the repository's connection_failed and environment_stale flags and their listeners (the
// protocol's repository.connection_events): each is broadcast once, when it first happens; a listener added later
// is told at once (connection_failed first); a listener that panics is logged, and the others are still told.
type connectionEvents struct {
	mu        sync.Mutex
	happened  []models.ConnectionEvent // in the order they happened, each once
	resets    int                      // counts the connections, to tell an event of one that has been replaced
	listeners map[int]*connectionListener
	next      int
	last      chan struct{} // closed when the listeners have been told of the connection's last event (nil: none yet)
}

// connectionListener is a listener, and the events of the current connection it has been told of (or is being told of):
type connectionListener struct {
	listen models.ConnectionEventListener
	told   []models.ConnectionEvent
}

// has reports whether event has happened:
func (e *connectionEvents) has(event models.ConnectionEvent) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Contains(e.happened, event)
}

// resetConnectionEvents forgets what has happened, when a new connection starts. The listeners stay, and are told of its own
// end. restore undoes it, when the new connection could not be made, unless something has happened since (it then returns
// false). It returns the function that tells the listeners which have not been told: those added in between, and any passed
// over as the connection was being replaced. It must be called, on a goroutine of its own, as later events wait for it.
func (r *ClientFeatureHubRepository) resetConnectionEvents() (restore func() (tell func(), restored bool)) {
	e := &r.connection
	e.mu.Lock()
	defer e.mu.Unlock()
	happened, last := e.happened, e.last
	told := make(map[int][]models.ConnectionEvent, len(e.listeners))
	for id, listener := range e.listeners {
		told[id], listener.told = listener.told, nil
	}
	e.happened = nil
	e.last = nil // the new connection's events don't wait for a listener that is still being told of the old one's
	e.resets++

	return func() (func(), bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if len(e.happened) > 0 {
			return nil, false
		}
		e.happened = happened
		e.resets--
		for id, listener := range e.listeners {
			listener.told = told[id]
		}
		resets, next := e.resets, e.next
		// (in turn: after the events they are still being told of, and before any that happens from now on)
		retold := make(chan struct{})
		e.last = retold
		return func() {
			defer close(retold)
			if last != nil {
				<-last
			}
			for _, event := range happened {
				r.tellAll(event, resets, next)
			}
		}, true
	}
}

// tellAll tells the listeners added before the one numbered next of an event, in the order they were added:
func (r *ClientFeatureHubRepository) tellAll(event models.ConnectionEvent, resets, next int) {
	for id := range next {
		r.tell(id, event, resets)
	}
}

// tell tells a listener of an event of the connection that resets counted, unless it has been told, or removed, or that
// connection has been replaced since: a listener told late (after another that made a new connection, say) is told nothing
// that is no longer true (the protocol's transport.replaced_connection.nothing_from_the_old_one).
func (r *ClientFeatureHubRepository) tell(id int, event models.ConnectionEvent, resets int) {
	e := &r.connection
	e.mu.Lock()
	listener, ok := e.listeners[id]
	if !ok || e.resets != resets || slices.Contains(listener.told, event) {
		e.mu.Unlock()
		return
	}
	listener.told = append(listener.told, event)
	e.mu.Unlock()
	r.tellConnectionEvent(listener.listen, event)
}

// markConnectionEvent records event, and returns the function that tells the listeners, on a goroutine of their own (after they
// have been told of an earlier event of the same connection). It does nothing if the event had already happened.
func (r *ClientFeatureHubRepository) markConnectionEvent(event models.ConnectionEvent) func() {
	e := &r.connection
	e.mu.Lock()
	defer e.mu.Unlock()
	if slices.Contains(e.happened, event) {
		return func() {}
	}
	e.happened = append(e.happened, event)
	resets, next := e.resets, e.next
	earlier, told := e.last, make(chan struct{})
	e.last = told
	return func() {
		go func() {
			defer close(told)
			if earlier != nil {
				<-earlier
			}
			r.tellAll(event, resets, next)
		}()
	}
}

// tellConnectionEvent calls a listener, logging rather than passing on a panic:
func (r *ClientFeatureHubRepository) tellConnectionEvent(listener models.ConnectionEventListener, event models.ConnectionEvent) {
	defer func() {
		if recovered := recover(); recovered != nil && r.logger != nil {
			r.logger.WithField("event", event).Error(fmt.Sprintf("a connection event listener failed: %v", recovered))
		}
	}()
	listener(event)
}

// ConnectionFailed reports whether the source stopped for good with an error (models.ConnectionFailed).
func (r *ClientFeatureHubRepository) ConnectionFailed() bool {
	return r.connection.has(models.ConnectionFailed)
}

// EnvironmentStale reports whether FeatureHub said the environment will not be updated again
// (models.EnvironmentStale).
func (r *ClientFeatureHubRepository) EnvironmentStale() bool {
	return r.connection.has(models.EnvironmentStale)
}

// AddConnectionEventListener adds a listener told when the connection fails for good or the environment goes
// stale, each once. If either has already happened, the listener is told at once (ConnectionFailed first, then
// EnvironmentStale), before this returns, so a listener added late misses nothing (it must not wait for this to return).
// It returns a function that removes the listener.
func (r *ClientFeatureHubRepository) AddConnectionEventListener(listener models.ConnectionEventListener) func() {
	e := &r.connection
	e.mu.Lock()
	if e.listeners == nil {
		e.listeners = map[int]*connectionListener{}
	}
	id := e.next
	e.next++
	e.listeners[id] = &connectionListener{listen: listener}
	resets := e.resets
	var past []models.ConnectionEvent
	for _, event := range []models.ConnectionEvent{models.ConnectionFailed, models.EnvironmentStale} {
		if slices.Contains(e.happened, event) {
			past = append(past, event)
		}
	}
	e.mu.Unlock()

	for _, event := range past {
		r.tell(id, event, resets)
	}
	return func() {
		e.mu.Lock()
		delete(e.listeners, id)
		e.mu.Unlock()
	}
}

// ConnectionFailed reports whether the provider's source stopped for good with an error (the SDK key was rejected,
// FeatureHub sent a failure, or the reconnect policy gave up). False once the provider is shut down.
func (c *Config) ConnectionFailed() bool {
	if repository := c.repo(); repository != nil {
		return repository.ConnectionFailed()
	}
	return false
}

// EnvironmentStale reports whether FeatureHub said the environment will not be updated again (a 236, or
// edge.stale). False once the provider is shut down.
func (c *Config) EnvironmentStale() bool {
	if repository := c.repo(); repository != nil {
		return repository.EnvironmentStale()
	}
	return false
}

// AddConnectionEventListener adds a listener told when the provider's source stops for good: ConnectionFailed or
// EnvironmentStale, each once, and at once if it has already happened (see the repository's). It is called after
// the provider's OpenFeature event (PROVIDER_ERROR or PROVIDER_STALE) is emitted, on a goroutine of its own: nothing in the
// SDK waits for it, so it may use the provider, or wait for another goroutine that does. (What has already happened it is told
// of by this call itself, before it returns, so then it must not wait for that.) It returns a function that removes the
// listener; on a shut-down provider the listener is never called.
func (c *Config) AddConnectionEventListener(listener models.ConnectionEventListener) func() {
	repository := c.repo()
	if repository == nil {
		return func() {}
	}
	return repository.AddConnectionEventListener(listener)
}
