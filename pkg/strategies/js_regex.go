package strategies

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	// JavaScript's words are ASCII for \b and \B, as for \w; regexp2's boundaries are Unicode's
	regexWordBoundary    = `(?:(?<=[0-9A-Za-z_])(?![0-9A-Za-z_])|(?<![0-9A-Za-z_])(?=[0-9A-Za-z_]))`
	regexNotWordBoundary = `(?:(?<=[0-9A-Za-z_])(?=[0-9A-Za-z_])|(?<![0-9A-Za-z_])(?![0-9A-Za-z_]))`
	regexAnyButNewline   = `[^\n\r\u2028\u2029]`

	// regexEscapes are the letters that have a meaning after a backslash in a JavaScript pattern without flags; any
	// other letter is itself (\z is z)
	regexEscapes = "dDwWsSfnrtvcxu"
)

// regexGroup is what may follow "(?" in JavaScript: a non-capturing group (with modifiers or not), a lookahead or
// lookbehind, or a named group. regexp2 has others: comments, atomic groups, conditionals and inline options.
var regexGroup = regexp.MustCompile(`^(?:[ims]*(?:-[ims]*)?:|[=!]|<[=!]|<[\pL_$][\pL\pN_$]*>)`)

// translateRegex rewrites a JavaScript pattern (without flags) as one that regexp2's ECMAScript mode reads the same
// way (rollout-strategies.yaml matchers.regex), and reports whether it can be a valid one. One difference is left:
// regexp2 matches code points, so "." is a whole emoji, where JavaScript without flags needs "..".
func translateRegex(pattern string) (string, bool) {
	named := strings.Contains(pattern, "(?<") && regexNamedGroup.MatchString(pattern)
	var out strings.Builder
	runes := []rune(pattern)
	var groups []bool // the open groups: whether each is a lookbehind
	quantified := func(i int) bool { return regexQuantifier.MatchString(string(runes[i:])) }
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch {
		case c == '\\':
			i++
			if i == len(runes) {
				return "", false
			}
			escaped := runes[i]
			letter := escaped >= 'a' && escaped <= 'z' || escaped >= 'A' && escaped <= 'Z' || escaped == '_'
			switch {
			case (escaped == 'b' || escaped == 'B') && quantified(i+1):
				return "", false // JavaScript has nothing to repeat
			case escaped == 'b':
				out.WriteString(regexWordBoundary)
			case escaped == 'B':
				out.WriteString(regexNotWordBoundary)
			case !letter, strings.ContainsRune(regexEscapes, escaped), escaped == 'k' && named:
				out.WriteRune('\\')
				out.WriteRune(escaped)
			default:
				out.WriteRune(escaped)
			}
		case c == '[':
			rest := string(runes[i+1 : min(i+3, len(runes))])
			switch {
			case strings.HasPrefix(rest, "]"): // nothing
				out.WriteString(`(?!)`)
				i++
			case rest == "^]": // anything
				out.WriteString(`[\s\S]`)
				i += 2
			default:
				class, end := translateClass(runes, i+1)
				if end == len(runes) {
					return "", false
				}
				out.WriteString(class)
				i = end
			}
		case (c == '^' || c == '$') && quantified(i+1):
			return "", false
		case c == '.':
			out.WriteString(regexAnyButNewline)
		case c == '(':
			rest := string(runes[i+1:])
			if strings.HasPrefix(rest, "?") && !regexGroup.MatchString(rest[1:]) {
				return "", false
			}
			groups = append(groups, strings.HasPrefix(rest, "?<=") || strings.HasPrefix(rest, "?<!"))
			out.WriteRune(c)
		case c == ')' && len(groups) > 0:
			if groups[len(groups)-1] && quantified(i+1) {
				return "", false // a lookbehind can't be repeated
			}
			groups = groups[:len(groups)-1]
			out.WriteRune(c)
		default:
			out.WriteRune(c)
		}
	}
	return out.String(), true
}

// regexNamedGroup finds a named group: \k only refers to one in a pattern that has any (otherwise it is k).
var regexNamedGroup = regexp.MustCompile(`\(\?<[\pL_$]`)

// regexQuantifier finds a quantifier at the start:
var regexQuantifier = regexp.MustCompile(`^(?:[*+?]|\{\d+(?:,\d*)?\})`)

// translateClass rewrites the class whose content starts at i (after its "["), and returns where its "]" is (the
// length of the pattern if it has none). Every character is written by its code, so none has a meaning of its own to
// regexp2, and a "-" is a range only where JavaScript reads one: not beside a set such as \d ([\d-a-c] is \d, -, a, -
// and c).
func translateClass(runes []rune, i int) (string, int) {
	var out strings.Builder
	out.WriteRune('[')
	if i < len(runes) && runes[i] == '^' {
		out.WriteRune('^')
		i++
	}
	for i < len(runes) && runes[i] != ']' {
		first, firstIsSet, next := classAtom(runes, i)
		i = next
		out.WriteString(first)
		if i+1 >= len(runes) || runes[i] != '-' || runes[i+1] == ']' {
			continue
		}
		last, lastIsSet, next := classAtom(runes, i+1)
		i = next
		if firstIsSet || lastIsSet {
			out.WriteString(classCharacter('-'))
		} else {
			out.WriteRune('-')
		}
		out.WriteString(last)
	}
	out.WriteRune(']')
	return out.String(), i
}

// classAtom reads the character or set (\d, \W, ...) of a class at i, and returns it as regexp2 reads it, whether it
// is a set, and where the next one starts:
func classAtom(runes []rune, i int) (string, bool, int) {
	c := runes[i]
	i++
	if c != '\\' || i == len(runes) {
		return classCharacter(c), false, i
	}
	c = runes[i]
	i++
	switch c {
	case 'd', 'D', 'w', 'W', 's', 'S':
		return `\` + string(c), true, i
	case 'b':
		return classCharacter('\b'), false, i
	case 'f':
		return classCharacter('\f'), false, i
	case 'n':
		return classCharacter('\n'), false, i
	case 'r':
		return classCharacter('\r'), false, i
	case 't':
		return classCharacter('\t'), false, i
	case 'v':
		return classCharacter('\v'), false, i
	case 'c':
		if i < len(runes) && runes[i] < unicode.MaxASCII && (runes[i] == '_' || unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i])) {
			return classCharacter(runes[i] % 32), false, i + 1
		}
		return classCharacter('\\'), false, i - 1 // a backslash, then a c
	case 'x', 'u':
		digits := map[rune]int{'x': 2, 'u': 4}[c]
		if i+digits <= len(runes) {
			if code, err := strconv.ParseUint(string(runes[i:i+digits]), 16, 32); err == nil {
				return classCharacter(rune(code)), false, i + digits
			}
		}
	}
	if c >= '0' && c <= '7' { // octal, up to \377
		code := c - '0'
		for n := 1; n < 3 && i < len(runes) && runes[i] >= '0' && runes[i] <= '7' && code*8+runes[i]-'0' <= 0o377; n++ {
			code = code*8 + runes[i] - '0'
			i++
		}
		return classCharacter(code), false, i
	}
	return classCharacter(c), false, i // any other escaped character is itself
}

func classCharacter(c rune) string {
	if c > 0xffff {
		return string(c)
	}
	return fmt.Sprintf(`\u%04x`, c)
}
