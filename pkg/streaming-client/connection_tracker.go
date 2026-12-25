package streamingclient

import (
	"sync"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
	"github.com/sirupsen/logrus"
)

// connectionTracker follows each streaming connection from when its request is sent, so that a short connection
// (one that ends less than limits.ShortConnectionThreshold after its request) is a failure: the reset of the count
// of failed attempts that a FeatureHub event earns (attempt_reset) is only made once the connection has lasted the
// threshold - at once for an event after that, or when it is reached for an earlier one - and is dropped if the
// connection ends before then (the protocol's featurehub_edge.streaming.last_event_id.short_connections).
type connectionTracker struct {
	threshold time.Duration
	reset     func() // resets the count of failed attempts
	logger    *logrus.Logger

	mu         sync.Mutex
	generation uint64      // counts connections, so a timer for an earlier one does nothing
	started    time.Time   // when the current connection's request was sent
	opened     bool        // the current connection's response was an event stream
	ended      bool        // the current connection has ended
	resetTimer *time.Timer // the reset due once the current connection reaches the threshold, if any
	short      int         // consecutive short connections
	warned     bool        // the short connections have been warned about (until a connection lasts)
}

func newConnectionTracker(reset func(), logger *logrus.Logger) *connectionTracker {
	return &connectionTracker{threshold: limits.ShortConnectionThreshold, reset: reset, logger: logger}
}

// requestSent starts a connection: its request is being sent.
func (t *connectionTracker) requestSent() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopTimer()
	t.generation++
	t.started = time.Now()
	t.opened = false
	t.ended = false
}

// streamOpened records that the connection's response is an event stream.
func (t *connectionTracker) streamOpened() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.opened = true
}

// healthy is called for each FeatureHub event that shows the connection works: it resets the count of failed
// attempts if the connection has lasted the threshold, or makes the reset due when it does.
func (t *connectionTracker) healthy() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return
	}
	remaining := t.threshold - time.Since(t.started)
	if remaining <= 0 {
		t.reset()
		return
	}
	if t.resetTimer != nil {
		return // already due
	}
	generation := t.generation
	t.resetTimer = time.AfterFunc(remaining, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.generation == generation && !t.ended {
			t.resetTimer = nil
			t.reset()
		}
	})
}

// bodyEnded is called when the connection's stream can no longer be read: a reset that is due is dropped.
func (t *connectionTracker) bodyEnded() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ended = true
	t.stopTimer()
}

// connectionEnded is called when the connection has ended (before the next one is made), and reports whether it
// was a short one. Short connections in a row are logged as a warning, once until a connection lasts.
func (t *connectionTracker) connectionEnded() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ended = true
	t.stopTimer()
	if !t.opened {
		return false // it failed to connect: a failure anyway, but not a stream that ended early
	}
	t.opened = false
	lasted := time.Since(t.started)
	if lasted >= t.threshold {
		t.short = 0
		t.warned = false
		return false
	}
	t.short++
	if t.short >= limits.ShortConnectionWarningAfter && !t.warned {
		t.warned = true
		t.logger.WithField("connections", t.short).Warnf("%d streaming connections in a row ended within %s of their request. "+
			"FeatureHub Edge does not end them that soon: something in front of it (a CDN, cache or proxy) is ending or "+
			"replaying its event streams. Event streams must not be cached; the connection backs off meanwhile.",
			t.short, t.threshold)
	}
	return true
}

// stopTimer drops a reset that is due. t.mu must be held.
func (t *connectionTracker) stopTimer() {
	if t.resetTimer != nil {
		t.resetTimer.Stop()
		t.resetTimer = nil
	}
}
