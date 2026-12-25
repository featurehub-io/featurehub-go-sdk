package pollingclient

import (
	"os"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/limits"
)

// TestMain lowers the minimum polling interval (5s for applications), so tests can poll every few milliseconds:
func TestMain(m *testing.M) {
	limits.PollingInterval = time.Millisecond
	os.Exit(m.Run())
}
