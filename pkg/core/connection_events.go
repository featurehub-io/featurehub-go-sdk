package core

import (
	"fmt"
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
	listeners map[int]models.ConnectionEventListener
	next      int
}

// has reports whether event has happened:
func (e *connectionEvents) has(event models.ConnectionEvent) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, happened := range e.happened {
		if happened == event {
			return true
		}
	}
	return false
}

// resetConnectionEvents forgets what has happened, when a new connection starts. The listeners stay, and are told of its own
// end. restore undoes it, when the new connection could not be made, unless something has happened since (it then returns
// false). It returns the function that tells the listeners added in between, which were told nothing.
func (r *ClientFeatureHubRepository) resetConnectionEvents() (restore func() (tell func(), restored bool)) {
	e := &r.connection
	e.mu.Lock()
	defer e.mu.Unlock()
	happened, firstNew := e.happened, e.next
	e.happened = nil
	e.resets++

	return func() (func(), bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if len(e.happened) > 0 {
			return nil, false
		}
		e.happened = happened
		e.resets--
		resets := e.resets
		var added []models.ConnectionEventListener
		for i := firstNew; i < e.next; i++ {
			if listener, ok := e.listeners[i]; ok {
				added = append(added, listener)
			}
		}
		return func() {
			for _, listener := range added {
				for _, event := range happened {
					r.tell(listener, event, resets)
				}
			}
		}, true
	}
}

// tell tells listener of an event of the connection that resets counted, unless that has been replaced since: a listener
// told late (after another that made a new connection, say) is told nothing that is no longer true (the protocol's
// transport.replaced_connection.nothing_from_the_old_one).
func (r *ClientFeatureHubRepository) tell(listener models.ConnectionEventListener, event models.ConnectionEvent, resets int) {
	r.connection.mu.Lock()
	replaced := r.connection.resets != resets
	r.connection.mu.Unlock()
	if !replaced {
		r.tellConnectionEvent(listener, event)
	}
}

// markConnectionEvent records event, and returns the function that tells the listeners, which does nothing if it had
// already happened.
func (r *ClientFeatureHubRepository) markConnectionEvent(event models.ConnectionEvent) func() {
	e := &r.connection
	e.mu.Lock()
	for _, happened := range e.happened {
		if happened == event {
			e.mu.Unlock()
			return func() {}
		}
	}
	e.happened = append(e.happened, event)
	resets := e.resets
	listeners := make([]models.ConnectionEventListener, 0, len(e.listeners))
	for i := 0; i < e.next; i++ {
		if listener, ok := e.listeners[i]; ok {
			listeners = append(listeners, listener)
		}
	}
	e.mu.Unlock()

	return func() {
		for _, listener := range listeners {
			r.tell(listener, event, resets)
		}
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
// EnvironmentStale), so a listener added late misses nothing. It returns a function that removes the listener.
func (r *ClientFeatureHubRepository) AddConnectionEventListener(listener models.ConnectionEventListener) func() {
	e := &r.connection
	e.mu.Lock()
	if e.listeners == nil {
		e.listeners = map[int]models.ConnectionEventListener{}
	}
	id := e.next
	e.next++
	e.listeners[id] = listener
	resets := e.resets
	var past []models.ConnectionEvent
	for _, event := range []models.ConnectionEvent{models.ConnectionFailed, models.EnvironmentStale} {
		for _, happened := range e.happened {
			if happened == event {
				past = append(past, event)
			}
		}
	}
	e.mu.Unlock()

	for _, event := range past {
		r.tell(listener, event, resets)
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
// the provider's OpenFeature event (PROVIDER_ERROR or PROVIDER_STALE) is emitted. It returns a function that removes
// the listener; on a shut-down provider the listener is never called.
func (c *Config) AddConnectionEventListener(listener models.ConnectionEventListener) func() {
	repository := c.repo()
	if repository == nil {
		return func() {}
	}
	return repository.AddConnectionEventListener(listener)
}
