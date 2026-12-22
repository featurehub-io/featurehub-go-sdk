package strategies

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.SEMANTIC_VERSION: SemVer 2.0.0 versions, and node-semver ranges for INCLUDES and
// EXCLUDES.
func TestSemanticVersion(t *testing.T) {
	for _, c := range []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalEquals, []interface{}{"1.0.0", "2.0.0"}, "1.0.0", true},
		{ConditionalEquals, []interface{}{"1.0.0", "2.0.0"}, "3.0.0", false},
		{ConditionalEquals, []interface{}{"1.2"}, "1.2", true},
		{ConditionalEquals, []interface{}{"2.0"}, "2.0.0", true}, // a missing part is 0
		{ConditionalEquals, []interface{}{2.0}, "v2.0.0", true},
		{ConditionalEquals, []interface{}{"1.2"}, "1.2.3", false},
		{ConditionalEquals, []interface{}{"1.2.3"}, "1.2.3-beta", false},
		{ConditionalEquals, []interface{}{"1.2.3+b1"}, "1.2.3+b2", true},
		// none of the values, not any one unequal
		{ConditionalNotEquals, []interface{}{"1.10.0", "1.2.0"}, "1.10.0", false},
		{ConditionalNotEquals, []interface{}{"1.10.0", "1.2.0"}, "1.3.0", true},
		{ConditionalNotEquals, []interface{}{"x.y"}, "1.3.0", true}, // a value that is not a version is ignored
		{ConditionalNotEquals, []interface{}{"1.2.3"}, "x.y", false},
		{ConditionalExcludes, []interface{}{"1.2.3"}, "x.y", false},
		{ConditionalLess, []interface{}{"3.0.0", "2.0.0"}, "10.0.0", false},
		{ConditionalLess, []interface{}{"5.0.0", "4.0.0"}, "4.5.0", true},
		{ConditionalLess, []interface{}{"1.2.3"}, "1.2.3-beta", true},
		{ConditionalLessEquals, []interface{}{"5.0.0", "4.0.0"}, "5.0.0", true},
		{ConditionalGreater, []interface{}{"1.2"}, "1.2.3-beta", true},
		{ConditionalGreater, []interface{}{"1.2.3-beta.2"}, "1.2.3-beta.10", true},
		{ConditionalGreater, []interface{}{"1.9.0"}, "1.10.0", true},
		{ConditionalGreater, []interface{}{"5.0.0", "4.0.0"}, "3.2.0", false},
		{ConditionalGreaterEquals, []interface{}{"2.0.0"}, "2.0", true},
		{ConditionalIncludes, []interface{}{"2.3", "1.2.3"}, "1.2.3", true},
		{ConditionalIncludes, []interface{}{"^1.2.0"}, "1.3.0", true},
		{ConditionalIncludes, []interface{}{"^1.2.0"}, "1.2.3-beta.1", false},
		{ConditionalIncludes, []interface{}{">=1.2.3-beta.2"}, "1.2.3-beta.10", true},
		{ConditionalIncludes, []interface{}{">=1.2.3-beta.2"}, "2.0.0-rc.1", false},
		{ConditionalIncludes, []interface{}{"1.2"}, "1.2.3", true},
		{ConditionalIncludes, []interface{}{"not a range", "~1.2"}, "1.2.9", true},
		{ConditionalExcludes, []interface{}{"1.x || >=3.0.0"}, "2.0.0", true},
		{ConditionalExcludes, []interface{}{"5.0.0", "1.x || >=3.0.0"}, "1.4.0", false},
		{ConditionalExcludes, []interface{}{"not a range"}, "1.4.0", true},
		{ConditionalExcludes, []interface{}{}, "1.4.0", true},
		{ConditionalStartsWith, []interface{}{"1.2"}, "1.2.5", false},
		{ConditionalEndsWith, []interface{}{"2.5"}, "1.2.5", false},
		{ConditionalRegex, []interface{}{"1\\..*"}, "1.2.5", false},
	} {
		result, err := SemanticVersion(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

func TestParseSemver(t *testing.T) {
	for _, valid := range []string{"2", "2.0", "v1.2.3", "1.2.3-beta.1+b.01", "0.0.0-0", "9007199254740991.0.0"} {
		_, ok := parseSemver(valid)
		assert.True(t, ok, "%q is a version", valid)
	}
	for _, invalid := range []string{
		"", "1.2.3.4", "01.2.3", "1.2.03", "01", " 1.2.3", "1.2.3 ", "1.2.3\n", "1.2.x", "x.y", "=1.2.3", "1.2-beta", "1.2.3-01",
		"1.2.3-", "9007199254740992.0.0", "1.2.3-" + strings.Repeat("a", 256),
	} {
		_, ok := parseSemver(invalid)
		assert.False(t, ok, "%q is not a version", invalid)
	}
	// SemVer 2.0.0 section 11's own example, in order
	ordered := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0"}
	for i := range ordered {
		for j := range ordered {
			a, _ := parseSemver(ordered[i])
			b, _ := parseSemver(ordered[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			assert.Equal(t, want, a.compare(b), "%s against %s", ordered[i], ordered[j])
		}
	}
}

// Each form of range, with versions inside and outside it, as node-semver 7.8.6 has them:
func TestSemverRanges(t *testing.T) {
	for _, c := range []struct{ text, inside, outside string }{
		{"1.2.3", "1.2.3", "1.2.4 1.2.3-beta"},
		{"=v1.2.3", "1.2.3", "1.2.4"},
		{"", "0.0.0 9.9.9", "1.0.0-beta"},
		{"*", "0.0.0 9.9.9", "1.0.0-beta"},
		{"1", "1.0.0 1.9.9", "0.9.9 2.0.0 2.0.0-0"},
		{"1.X", "1.0.0 1.9.9", "2.0.0"},
		{"1.2.*", "1.2.0 1.2.9", "1.3.0"},
		{">1", "2.0.0", "1.9.9 2.0.0-rc.1"},
		{">1.2", "1.3.0", "1.2.9"},
		{">=1.2", "1.2.0", "1.1.9"},
		{"<1.2", "1.1.9", "1.2.0 1.2.0-beta"},
		{"<=1.2", "1.2.9", "1.3.0"},
		{"<=1", "1.9.9", "2.0.0"},
		{"> 1.2.3   <\t2", "1.2.4 1.9.9", "1.2.3 2.0.0"},
		{"~1", "1.9.9", "2.0.0"},
		{"~1.2", "1.2.9", "1.3.0"},
		{"~> 1.2.3", "1.2.3 1.2.9", "1.2.2 1.3.0"},
		{"~1.2.3-beta.2", "1.2.3-beta.3 1.2.3 1.2.4", "1.2.3-beta.1 1.2.4-beta.3 1.3.0"},
		{"^ 1.2.3", "1.2.3 1.9.9", "1.2.2 2.0.0 2.0.0-0"},
		{"^1.x", "1.0.0 1.9.9", "2.0.0"},
		{"^0.2.3", "0.2.3 0.2.9", "0.2.2 0.3.0"},
		{"^0.0.3", "0.0.3", "0.0.4"},
		{"^0.0", "0.0.9", "0.1.0"},
		{"1.2.3 - 2.3.4", "1.2.3 2.3.4", "1.2.2 2.3.5"},
		{"1.2 - 2.3", "1.2.0 2.3.9", "1.1.9 2.4.0"},
		{"1.x || >=3.0.0 <3.2.0", "1.5.0 3.1.0", "2.0.0 3.2.0"},
		{">*", "", "0.0.0 1.0.0 0.0.0-0"},
		{">* || 1.2.3", "1.2.3", "1.2.4"},
		{"* || 1.2.3-beta", "1.0.0", "1.2.3-beta"}, // any version is the whole range, dropping the named pre-release
		{"^1.2.3+b1", "1.3.0", "2.0.0"},
	} {
		r, err := parseSemverRange(c.text)
		if !assert.NoError(t, err, "%q", c.text) {
			continue
		}
		for versions, want := range map[string]bool{c.inside: true, c.outside: false} {
			for _, text := range strings.Fields(versions) {
				version, ok := parseSemver(text)
				assert.True(t, ok, text)
				assert.Equal(t, want, r.contains(version), "%s in %q", text, c.text)
			}
		}
	}
	for _, invalid := range []string{"x.y", "ormkorn", "01.2.3", "1.2.3.4", "1.x.3", ">", "1.2.3 | 2", "1.2.3beta", "^9007199254740991", "99999999999999999999.x"} {
		_, err := parseSemverRange(invalid)
		assert.Error(t, err, "%q is not a range", invalid)
		_, ok := cachedSemverRange(invalid)
		assert.False(t, ok, invalid)
		_, ok = cachedSemverRange(invalid)
		assert.False(t, ok, "%q again, from the cache", invalid)
	}
}
