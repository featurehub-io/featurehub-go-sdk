package streamingclient

import (
	"os"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
)

// TestMain turns the short-connection rule off (10s for applications), so tests can end and reconnect streams at
// once; withShortConnectionThreshold sets it for the tests of the rule.
func TestMain(m *testing.M) {
	limits.ShortConnectionThreshold = 0
	os.Exit(m.Run())
}

// withShortConnectionThreshold sets the short-connection threshold for one test (for the clients it makes):
func withShortConnectionThreshold(t *testing.T, threshold time.Duration) {
	lowered := limits.ShortConnectionThreshold
	limits.ShortConnectionThreshold = threshold
	t.Cleanup(func() { limits.ShortConnectionThreshold = lowered })
}
