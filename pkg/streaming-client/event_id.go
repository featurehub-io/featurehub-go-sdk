package streamingclient

import "sync"

// eventID is the id of the last event received, which a reconnection sends as its Last-Event-ID so that Edge only
// sends what has changed since. After an event whose features could not be read there is none, whatever later events
// carry (their ids are past the lost change), until a full set of features has been applied: a reconnection sent no
// id gets every feature (the protocol's featurehub_edge.streaming.last_event_id.unreadable_events).
type eventID struct {
	mu     sync.Mutex // held while an event is handled
	id     string
	unread bool // features have been lost since the last full set
}

// starting is called before an event is applied, and handled (with the event's id, "" if it has none) after it:
func (e *eventID) starting() { e.mu.Lock() }

func (e *eventID) handled(id string, readable bool, fullSet bool) {
	defer e.mu.Unlock()
	switch {
	case !readable:
		e.id, e.unread = "", true
		return
	case fullSet:
		e.unread = false
	}
	if id != "" && !e.unread {
		e.id = id
	}
}

// last is the id to send, "" for none. It waits for an event being applied.
func (e *eventID) last() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.id
}
