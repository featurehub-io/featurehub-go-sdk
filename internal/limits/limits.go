// Package limits holds the lower limits the SDK enforces on polling, so that no configuration polls a server
// faster than it should. They are variables only so that this module's own tests can lower them; applications
// can't import an internal package, so for them they are fixed (see core.MinPollingInterval).
package limits

import (
	"os"
	"strings"
	"time"
)

// PollingInterval is the shortest polling interval allowed, other than 0 (poll once), unless TestPolling is on. A
// FeatureHub pollInterval below it is ignored.
var PollingInterval = 5 * time.Second

// ShortConnectionThreshold is how long a streaming connection must last, from when its request was sent, to have
// come from FeatureHub Edge working normally: Edge only ends a connection itself at the end of its wait (60
// seconds or more). One that ends sooner, with a bye or without, is a failed attempt (typically a cache in front
// of Edge replaying a closed stream), and nothing it delivered resets the count of failed attempts (the protocol's
// featurehub_edge.streaming.last_event_id.short_connections).
var ShortConnectionThreshold = 10 * time.Second

// ShortConnectionWarningAfter is how many short connections in a row are logged as a warning (once, until a
// connection lasts).
const ShortConnectionWarningAfter = 3

// TestPolling is FEATUREHUB_TEST_POLLING=true (compared case-insensitively after trimming), read once when the SDK
// starts: explicitly for test processes only, never production (the protocol's polling_transport.interval.test_mode).
// It allows any polling interval above 0, and a FeatureHub pollInterval of at least 1 second. It is deliberately not
// documented for applications.
var TestPolling = strings.EqualFold(strings.TrimSpace(os.Getenv("FEATUREHUB_TEST_POLLING")), "true")

// ServerPollIntervalFloor is the shortest FeatureHub pollInterval used (a shorter one is ignored, not raised): the
// minimum polling interval, or 1 second in test mode.
func ServerPollIntervalFloor() time.Duration {
	if TestPolling {
		return time.Second
	}
	return PollingInterval
}
