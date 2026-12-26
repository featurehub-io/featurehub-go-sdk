package interceptors

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func yamlOverride(t *testing.T, yaml string) (func(key string) (any, bool), *bytes.Buffer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "features.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	logger, logged := logrus.New(), &bytes.Buffer{}
	logger.SetOutput(logged)
	interceptor := NewLocalYamlValueInterceptor(logger, path)
	return func(key string) (any, bool) { return interceptor.Intercept(t.Context(), key, nil, nil) }, logged
}

// A date is the text written in the file, not a time in quotes, and an empty value is no value, not the text "null":
func TestDatesAndEmptyValues(t *testing.T) {
	read, _ := yamlOverride(t, `
flagValues:
  day: 2026-12-25
  moment: 2026-12-25T10:00:00Z
  nested: {from: 2026-12-25, days: [2026-12-26]}
  empty:
  nothing: null
  text: "null"
  anchored: &a 2026-01-01
  alias: *a
`)
	for key, want := range map[string]any{
		"day": "2026-12-25", "moment": "2026-12-25T10:00:00Z", "nested": `{"days":["2026-12-26"],"from":"2026-12-25"}`,
		"empty": nil, "nothing": nil, "text": "null", "anchored": "2026-01-01", "alias": "2026-01-01",
	} {
		value, matched := read(key)
		assert.True(t, matched, key)
		assert.Equal(t, want, value, key)
	}
}

func TestAParseErrorDoesNotLogTheFilesValues(t *testing.T) {
	_, logged := yamlOverride(t, "flagValues: hunter2")
	assert.NotEmpty(t, logged.String())
	assert.NotContains(t, logged.String(), "hunter2")
}

// The protocol's errors-in-logs: a parser's message can quote the file, which none of these may have in the log, whether or
// not the parser accepts them.
func TestAnUnreadableFileIsNotQuotedInTheLog(t *testing.T) {
	for name, yaml := range map[string]string{
		"undefined alias":        "flagValues:\n  chago: *always-wonder\n",
		"nested undefined alias": "flagValues:\n  chago: [1, {b: *always-wonder}]\n",
		"same key twice":         "flagValues:\n  always-wonder: 1\n  always-wonder: 2\n",
		"nested key twice":       "flagValues:\n  chago: {always-wonder: 1, always-wonder: 2}\n",
		"unclosed quote":         "flagValues:\n  chago: \"always-wonder\n",
		"unknown tag":            "flagValues:\n  chago: !always-wonder 1\n",
		"only text":              "always-wonder",
		"text as flagValues":     "flagValues: always-wonder",
		"wrong tag":              "flagValues:\n  chago: !!int always-wonder\n",
		"bad merge":              "flagValues:\n  chago: {<<: always-wonder}\n",
		"bad key":                "flagValues:\n  \"http://isaan/?always-wonder\": !!int x\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, logged := yamlOverride(t, yaml)
			assert.NotContains(t, logged.String(), "always-wonder")
			if name != "unknown tag" {
				assert.NotEmpty(t, logged.String())
			}
		})
	}
}
