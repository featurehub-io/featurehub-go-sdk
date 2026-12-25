package interceptors

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An alias inside its own anchor is a bad entry, skipped like any other, and other aliases still work.
func TestAnAliasInsideItsOwnAnchorIsSkipped(t *testing.T) {
	file := filepath.Join(t.TempDir(), "features.yaml")
	require.NoError(t, os.WriteFile(file, []byte(`flagValues:
  itself: &x
    - *x
  nested: &y
    menu:
      dish: *y
  opened: &date 2024-01-02
  days: [*date, *date]
  dish: tofu
`), 0o600))
	assert.Equal(t, map[string]interface{}{
		"opened": "2024-01-02",
		"days":   `["2024-01-02","2024-01-02"]`,
		"dish":   "tofu",
	}, loadLocalYaml(logrus.New(), file))
}
