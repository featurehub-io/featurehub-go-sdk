package strategies

import (
	"cmp"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// SemVer 2.0.0 versions and node-semver ranges, for the SEMANTIC_VERSION matcher (rollout-strategies.yaml 2.0.0
// matchers.SEMANTIC_VERSION). The range parsing is a port of node-semver 7.8.6's Range and Comparator with their
// default options (not loose, includePrerelease false): the same patterns and the same rewriting steps, so a range
// means exactly what it means to node-semver. Go's regexp picks the same match as JavaScript for these patterns and
// runs in linear time.

const (
	// semverMaxNumber is the largest major, minor or patch node-semver accepts (Number.MAX_SAFE_INTEGER), and
	// semverMaxLength the longest version:
	semverMaxNumber = 1<<53 - 1
	semverMaxLength = 256

	semverNumeric         = `0|[1-9]\d*`
	semverIdentifier      = `(?:\d*[a-zA-Z-][a-zA-Z0-9-]*|0|[1-9]\d*)`
	semverIdentifierLoose = `(?:\d*[a-zA-Z-][a-zA-Z0-9-]*|\d+)`
	semverPrerelease      = `(?:-(` + semverIdentifier + `(?:\.` + semverIdentifier + `)*))`
	semverBuild           = `(?:\+(?:[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*))`
	semverFull            = `v?(` + semverNumeric + `)\.(` + semverNumeric + `)\.(` + semverNumeric + `)` + semverPrerelease + `?` + semverBuild + `?`
	semverLoose           = `[v= ]*\d+\.\d+\.\d+(?:-?` + semverIdentifierLoose + `(?:\.` + semverIdentifierLoose + `)*)?` + semverBuild + `?`
	semverOperator        = `((?:<|>)?=?)`
	semverXIdentifier     = `(` + semverNumeric + `|x|X|\*)`
	// semverXRange has four groups: major, minor, patch and pre-release
	semverXRange = `[v= ]*` + semverXIdentifier + `(?:\.` + semverXIdentifier + `(?:\.` + semverXIdentifier + semverPrerelease + `?` + semverBuild + `?)?)?`
)

var (
	semverVersionPattern        = regexp.MustCompile(`^` + semverFull + `$`)
	semverPartialPattern        = regexp.MustCompile(`^v?\d+(\.\d+)?$`)
	semverWhitespacePattern     = regexp.MustCompile(`[\s\v\x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+`)
	semverBuildPattern          = regexp.MustCompile(semverBuild)
	semverHyphenPattern         = regexp.MustCompile(`^(` + semverXRange + `) - (` + semverXRange + `)$`)
	semverComparatorTrimPattern = regexp.MustCompile(`( ?)` + semverOperator + ` ?(` + semverLoose + `|` + semverXRange + `)`)
	semverTildeTrimPattern      = regexp.MustCompile(`~>? `)
	semverTildePattern          = regexp.MustCompile(`^~>?` + semverXRange + `$`)
	semverCaretPattern          = regexp.MustCompile(`^\^` + semverXRange + `$`)
	semverXRangePattern         = regexp.MustCompile(`^` + semverOperator + semverXRange + `$`)
	semverStarPattern           = regexp.MustCompile(`[<>]?=?\*`)
	semverComparatorPattern     = regexp.MustCompile(`^` + semverOperator + `(` + semverFull + `)$`)
)

var errInvalidRange = errors.New("invalid semantic version range")

// semver is a SemVer 2.0.0 version (its build metadata, which has no part in its precedence, is dropped):
type semver struct {
	major, minor, patch uint64
	prerelease          []string
}

// parseSemver reads a version as rollout-strategies.yaml defines it: SemVer 2.0.0 with an optional leading "v",
// where a missing minor or patch is 0 ("2" and "2.0" are 2.0.0). Anything else ("1.2.3.4", "01.2.3", " 1.2.3",
// "1.2.x") is not a version.
func parseSemver(text string) (*semver, bool) {
	if parts := semverPartialPattern.FindStringSubmatch(text); parts != nil {
		if parts[1] == "" {
			text += ".0"
		}
		text += ".0"
	}
	return parseFullSemver(text)
}

// parseFullSemver is parseSemver for a version that must have all three parts:
func parseFullSemver(text string) (*semver, bool) {
	if len(text) > semverMaxLength {
		return nil, false
	}
	parts := semverVersionPattern.FindStringSubmatch(text)
	if parts == nil {
		return nil, false
	}
	version := &semver{}
	for i, number := range []*uint64{&version.major, &version.minor, &version.patch} {
		n, err := strconv.ParseUint(parts[i+1], 10, 64)
		if err != nil || n > semverMaxNumber {
			return nil, false
		}
		*number = n
	}
	if parts[4] != "" {
		version.prerelease = strings.Split(parts[4], ".")
	}
	return version, true
}

// compare is SemVer precedence (section 11): -1, 0 or 1.
func (v *semver) compare(other *semver) int {
	if c := cmp.Or(cmp.Compare(v.major, other.major), cmp.Compare(v.minor, other.minor), cmp.Compare(v.patch, other.patch)); c != 0 {
		return c
	}
	// a pre-release is lower than its release:
	if len(v.prerelease) == 0 || len(other.prerelease) == 0 {
		return cmp.Compare(len(other.prerelease), len(v.prerelease))
	}
	for i := 0; i < len(v.prerelease) && i < len(other.prerelease); i++ {
		if c := compareSemverIdentifiers(v.prerelease[i], other.prerelease[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(v.prerelease), len(other.prerelease))
}

// compareSemverIdentifiers compares two pre-release identifiers: numeric ones numerically (they have no leading
// zeros, so a longer one is larger), and lower than any other; the rest by ASCII order.
func compareSemverIdentifiers(a, b string) int {
	aNumeric, bNumeric := isDigits(a), isDigits(b)
	switch {
	case aNumeric && bNumeric:
		return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
	case aNumeric:
		return -1
	case bNumeric:
		return 1
	}
	return strings.Compare(a, b)
}

func isDigits(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}

// semverComparator is an operator ("" for equals) and a version, or any version (a nil version):
type semverComparator struct {
	operator string
	version  *semver
}

// isNullSet reports whether it is <0.0.0-0, which no version satisfies (what node-semver makes of ">*"):
func (c semverComparator) isNullSet() bool {
	return c.operator == "<" && c.version != nil && c.version.compare(&semver{prerelease: []string{"0"}}) == 0
}

func (c semverComparator) test(version *semver) bool {
	if c.version == nil {
		return true
	}
	order := version.compare(c.version)
	switch c.operator {
	case ">":
		return order > 0
	case ">=":
		return order >= 0
	case "<":
		return order < 0
	case "<=":
		return order <= 0
	}
	return order == 0
}

// semverRange is a range's alternatives (joined by ||), each the comparators a version must all satisfy:
type semverRange [][]semverComparator

// contains reports whether the version satisfies the range: all of any one alternative's comparators. A pre-release
// must also be named, as a pre-release of the same major.minor.patch, by one of that alternative's comparators.
func (r semverRange) contains(version *semver) bool {
	return anyOf(r, func(comparators []semverComparator) bool {
		if anyOf(comparators, func(c semverComparator) bool { return !c.test(version) }) {
			return false
		}
		return len(version.prerelease) == 0 || anyOf(comparators, func(c semverComparator) bool {
			return c.version != nil && len(c.version.prerelease) > 0 &&
				c.version.major == version.major && c.version.minor == version.minor && c.version.patch == version.patch
		})
	})
}

// semverRanges caches parsed ranges (nil for one that is invalid), as patterns does REGEX values: strategies hold
// few, and reading one that is stored takes no lock.
var semverRanges sync.Map

// cachedSemverRange is the range text means, and whether it is one:
func cachedSemverRange(text string) (semverRange, bool) {
	cached, ok := semverRanges.Load(text)
	if !ok {
		parsed, err := parseSemverRange(text)
		if err != nil {
			parsed = nil
		}
		cached, _ = semverRanges.LoadOrStore(text, parsed)
	}
	r := cached.(semverRange)
	return r, r != nil
}

// parseSemverRange is node-semver's new Range(text):
func parseSemverRange(text string) (semverRange, error) {
	var alternatives, satisfiable semverRange
	for _, part := range strings.Split(semverWhitespacePattern.ReplaceAllString(text, " "), "||") {
		comparators, err := parseSemverComparators(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		alternatives = append(alternatives, comparators)
		if !comparators[0].isNullSet() {
			satisfiable = append(satisfiable, comparators)
		}
	}
	if len(satisfiable) == 0 {
		return alternatives[:1], nil
	}
	// if any alternative is "any version", node-semver makes that the whole range, which drops the pre-releases
	// the others name:
	for _, comparators := range satisfiable {
		if len(comparators) == 1 && comparators[0].version == nil {
			return semverRange{comparators}, nil
		}
	}
	return satisfiable, nil
}

// parseSemverComparators is node-semver's Range.parseRange: the comparators of one alternative. text has no
// whitespace but single spaces between other characters.
func parseSemverComparators(text string) ([]semverComparator, error) {
	text = semverBuildPattern.ReplaceAllString(text, "")
	text = replaceSubmatch(semverHyphenPattern, text, replaceSemverHyphen)
	text = semverComparatorTrimPattern.ReplaceAllString(text, "${1}${2}${3}") // "> 1.2.3" is ">1.2.3"
	text = semverTildeTrimPattern.ReplaceAllString(text, "~")
	text = strings.ReplaceAll(text, "^ ", "^")

	text = replaceWords(text, func(word string) string { return replaceSubmatch(semverCaretPattern, word, replaceSemverCaret) })
	text = replaceWords(text, func(word string) string { return replaceSubmatch(semverTildePattern, word, replaceSemverTilde) })
	text = replaceWords(text, func(word string) string {
		word = replaceSubmatch(semverXRangePattern, word, replaceSemverXRange)
		// "any version" adds nothing to the other comparators:
		if star := semverStarPattern.FindStringIndex(word); star != nil {
			word = word[:star[0]] + word[star[1]:]
		}
		if word == ">=0.0.0" {
			return ""
		}
		return word
	})

	var comparators []semverComparator
	for _, word := range strings.Fields(text) {
		parts := semverComparatorPattern.FindStringSubmatch(word)
		if parts == nil {
			return nil, errInvalidRange
		}
		version, ok := parseFullSemver(parts[2])
		if !ok {
			return nil, errInvalidRange
		}
		comparators = append(comparators, semverComparator{operator: strings.TrimPrefix(parts[1], "="), version: version})
	}
	for _, comparator := range comparators {
		if comparator.isNullSet() {
			return []semverComparator{comparator}, nil
		}
	}
	if len(comparators) == 0 {
		return []semverComparator{{}}, nil
	}
	return comparators, nil
}

// replaceWords replaces each space-separated word:
func replaceWords(text string, replace func(string) string) string {
	words := strings.Fields(text)
	for i, word := range words {
		words[i] = replace(word)
	}
	return strings.Join(words, " ")
}

// replaceSubmatch is text, or if pattern (which is anchored at both ends) matches it, what replace makes of the
// match and its groups:
func replaceSubmatch(pattern *regexp.Regexp, text string, replace func(groups []string) string) string {
	if groups := pattern.FindStringSubmatch(text); groups != nil {
		return replace(groups)
	}
	return text
}

// isSemverX reports whether a part of a version is missing or a wildcard:
func isSemverX(part string) bool {
	return part == "" || part == "x" || part == "X" || part == "*"
}

// nextSemverNumber is a part plus one. One that is too large is left as it is, which is then rejected as a version.
func nextSemverNumber(part string) string {
	n, err := strconv.ParseUint(part, 10, 64)
	if err != nil {
		return part
	}
	return strconv.FormatUint(n+1, 10)
}

func withSemverPrerelease(version, prerelease string) string {
	if prerelease == "" {
		return version
	}
	return version + "-" + prerelease
}

// replaceSemverTilde: ~1 is 1.x, ~1.2 is 1.2.x, ~1.2.3 is >=1.2.3 <1.3.0-0
func replaceSemverTilde(groups []string) string {
	major, minor, patch, prerelease := groups[1], groups[2], groups[3], groups[4]
	switch {
	case isSemverX(major):
		return ""
	case isSemverX(minor):
		return ">=" + major + ".0.0 <" + nextSemverNumber(major) + ".0.0-0"
	case isSemverX(patch):
		patch, prerelease = "0", ""
	}
	return ">=" + withSemverPrerelease(major+"."+minor+"."+patch, prerelease) + " <" + major + "." + nextSemverNumber(minor) + ".0-0"
}

// replaceSemverCaret: ^1.2.3 is >=1.2.3 <2.0.0-0, ^0.2.3 is >=0.2.3 <0.3.0-0, ^0.0.3 is >=0.0.3 <0.0.4-0
func replaceSemverCaret(groups []string) string {
	major, minor, patch, prerelease := groups[1], groups[2], groups[3], groups[4]
	below := nextSemverNumber(major) + ".0.0-0"
	switch {
	case isSemverX(major):
		return ""
	case isSemverX(minor):
		return ">=" + major + ".0.0 <" + below
	case isSemverX(patch):
		if major == "0" {
			below = major + "." + nextSemverNumber(minor) + ".0-0"
		}
		patch, prerelease = "0", ""
	case major == "0" && minor == "0":
		below = major + "." + minor + "." + nextSemverNumber(patch) + "-0"
	case major == "0":
		below = major + "." + nextSemverNumber(minor) + ".0-0"
	}
	return ">=" + withSemverPrerelease(major+"."+minor+"."+patch, prerelease) + " <" + below
}

// replaceSemverXRange: 1.x is >=1.0.0 <2.0.0-0, >1.2 is >=1.3.0, <=1.2 is <1.3.0-0, * is any version; a comparator
// with all three parts is left as it is
func replaceSemverXRange(groups []string) string {
	operator, major, minor, patch := groups[1], groups[2], groups[3], groups[4]
	if isSemverX(major) && !isSemverX(minor) || isSemverX(minor) && !isSemverX(patch) {
		return groups[0] // a number after a wildcard (1.x.3), which is not a version, so it makes the range invalid
	}
	if !isSemverX(patch) {
		return groups[0]
	}
	if isSemverX(major) {
		if operator == ">" || operator == "<" {
			return "<0.0.0-0" // no version is
		}
		return "*"
	}
	from, next := major+".0.0", nextSemverNumber(major)+".0.0"
	if !isSemverX(minor) {
		from, next = major+"."+minor+".0", major+"."+nextSemverNumber(minor)+".0"
	}
	switch operator {
	case ">":
		return ">=" + next
	case ">=":
		return ">=" + from
	case "<":
		return "<" + from + "-0"
	case "<=":
		return "<" + next + "-0"
	}
	return ">=" + from + " <" + next + "-0"
}

// replaceSemverHyphen: 1.2.3 - 2.3.4 is >=1.2.3 <=2.3.4, 1.2 - 2.3 is >=1.2.0 <2.4.0-0
func replaceSemverHyphen(groups []string) string {
	from, major, minor, patch := groups[1], groups[2], groups[3], groups[4]
	switch {
	case isSemverX(major):
		from = ""
	case isSemverX(minor):
		from = ">=" + major + ".0.0"
	case isSemverX(patch):
		from = ">=" + major + "." + minor + ".0"
	default:
		from = ">=" + from
	}
	to, major, minor, patch, prerelease := groups[6], groups[7], groups[8], groups[9], groups[10]
	switch {
	case isSemverX(major):
		to = ""
	case isSemverX(minor):
		to = "<" + nextSemverNumber(major) + ".0.0-0"
	case isSemverX(patch):
		to = "<" + major + "." + nextSemverNumber(minor) + ".0-0"
	case prerelease != "":
		to = "<=" + major + "." + minor + "." + patch + "-" + prerelease
	default:
		to = "<=" + to
	}
	return strings.TrimSpace(from + " " + to)
}
