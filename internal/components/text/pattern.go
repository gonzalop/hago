package text

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Python's re syntax differs from Go's RE2. CompilePattern translates the
// subset with an exact RE2 equivalent and rejects the rest with an error
// (HA would accept those patterns; hago cannot evaluate them):
//
//   - Matching is re.match: anchored at the start only.
//   - \d, \w, \s and their negations are Unicode-aware, as in Python (Go's
//     are ASCII-only); \W and \S are rejected inside a [...] set.
//   - $ (without the m flag) also matches before a trailing newline; it is
//     only accepted at the end of the pattern or before | or ).
//   - \Z becomes \z; \uXXXX, \UXXXXXXXX and \0 octal escapes become \x{}.
//   - {,n} becomes {0,n} and {,} becomes {0,}.
//   - Rejected: lookaround ((?=, (?!, (?<=, (?<!), backreferences (\1,
//     (?P=name)), atomic groups, conditionals, comments, \N{...}, word
//     boundaries \b and \B (ASCII-only in Go), [: inside a set (a POSIX
//     class in Go), the a, L and x flags, and scoped m flags.
//   - Possessive quantifiers and repeats over 1000 fail Go's compile.

// patternCache caches compiled patterns by Python source.
var patternCache sync.Map // string -> *compiledPattern

type compiledPattern struct {
	re  *regexp.Regexp
	err error
}

// CompilePattern compiles a Python regex for re.match semantics.
func CompilePattern(pattern string) (*regexp.Regexp, error) {
	if c, ok := patternCache.Load(pattern); ok {
		cp := c.(*compiledPattern)
		return cp.re, cp.err
	}
	cp := &compiledPattern{}
	var goRe string
	if goRe, cp.err = translatePattern(pattern); cp.err == nil {
		cp.re, cp.err = regexp.Compile(goRe)
	}
	patternCache.Store(pattern, cp)
	return cp.re, cp.err
}

const (
	pyWord     = `\p{L}\p{N}_`
	pySpace    = `\s\v\x{1c}-\x{1f}\x{85}\p{Z}`
	pyDigit    = `\p{Nd}`
	pyNotDigit = `\P{Nd}`
)

type unsupportedError struct {
	what string
	pos  int
}

func (e *unsupportedError) Error() string {
	return fmt.Sprintf("unsupported regex syntax %s at position %d", e.what, e.pos)
}

func isHex(s string) bool {
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// translatePattern returns the Go regexp for a Python pattern.
func translatePattern(p string) (string, error) {
	var out strings.Builder
	multiline := false
	i := 0
	// Global flags, only valid at the start in Python.
	for strings.HasPrefix(p[i:], "(?") {
		end := strings.IndexByte(p[i:], ')')
		flags := ""
		if end > 2 {
			flags = p[i+2 : i+end]
		}
		if flags == "" || strings.Trim(flags, "aiLmsux") != "" {
			break
		}
		var keep strings.Builder
		for _, f := range flags {
			switch f {
			case 'i', 's':
				keep.WriteString(string(f))
			case 'm':
				multiline = true
				keep.WriteString("m")
			case 'u':
			default:
				return "", &unsupportedError{"flag " + string(f), i}
			}
		}
		if keep.String() != "" {
			out.WriteString("(?" + keep.String() + ")")
		}
		i += end + 1
	}
	inClass := false
	classStart := 0
	for i < len(p) {
		c := p[i]
		switch {
		case c == '\\':
			if i+1 >= len(p) {
				return "", &unsupportedError{"trailing backslash", i}
			}
			s, n, err := translateEscape(p, i, inClass)
			if err != nil {
				return "", err
			}
			out.WriteString(s)
			i += n
			continue
		case inClass:
			switch {
			case c == ']' && i > classStart:
				inClass = false
			case c == '[' && i+1 < len(p) && strings.IndexByte(":.=", p[i+1]) >= 0:
				return "", &unsupportedError{"[" + string(p[i+1]) + " in a set", i}
			}
		case c == '[':
			inClass = true
			classStart = i + 1
			if i+1 < len(p) && p[i+1] == '^' {
				classStart++
				out.WriteString("[^")
				i += 2
				continue
			}
		case c == '$' && !multiline:
			if i+1 < len(p) && p[i+1] != '|' && p[i+1] != ')' {
				return "", &unsupportedError{"$ before more pattern", i}
			}
			out.WriteString(`(?:\n?\z)`)
			i++
			continue
		case c == '(' && strings.HasPrefix(p[i:], "(?"):
			rest := p[i+2:]
			switch {
			case strings.HasPrefix(rest, ":"), strings.HasPrefix(rest, "P<"):
			default:
				j := strings.IndexAny(rest, ":)")
				if j <= 0 || strings.Trim(rest[:j], "is-") != "" || rest[j] != ':' {
					what := "(?"
					if rest != "" {
						what += rest[:1]
					}
					return "", &unsupportedError{what, i}
				}
			}
		case c == '{' && strings.HasPrefix(p[i:], "{,"):
			j := strings.IndexByte(p[i:], '}')
			if j == 2 { // {,} is {0,}
				out.WriteString("{0,}")
				i += 3
				continue
			}
			if j > 2 {
				if _, err := strconv.Atoi(p[i+2 : i+j]); err == nil {
					out.WriteString("{0," + p[i+2:i+j] + "}")
					i += j + 1
					continue
				}
			}
		}
		out.WriteByte(c)
		i++
	}
	return `\A(?:` + out.String() + `)`, nil
}

// translateEscape translates the escape at p[i] ('\\'), returning the Go
// text and the number of bytes consumed.
func translateEscape(p string, i int, inClass bool) (string, int, error) {
	c := p[i+1]
	set := func(inside, outside string) (string, int, error) {
		if inClass {
			return inside, 2, nil
		}
		return outside, 2, nil
	}
	switch c {
	case 'd':
		return set(pyDigit, pyDigit)
	case 'D':
		return set(pyNotDigit, pyNotDigit)
	case 'w':
		return set(pyWord, "["+pyWord+"]")
	case 's':
		return set(pySpace, "["+pySpace+"]")
	case 'W', 'S':
		if inClass {
			return "", 0, &unsupportedError{`\` + string(c) + " in a set", i}
		}
		if c == 'W' {
			return "[^" + pyWord + "]", 2, nil
		}
		return "[^" + pySpace + "]", 2, nil
	case 'b':
		if inClass {
			return `\x08`, 2, nil
		}
		return "", 0, &unsupportedError{`\b`, i}
	case 'B', 'N':
		return "", 0, &unsupportedError{`\` + string(c), i}
	case 'A', 'Z', 'z':
		if inClass {
			return "", 0, &unsupportedError{"bad escape \\" + string(c), i}
		}
		if c == 'A' {
			return `\A`, 2, nil
		}
		return `\z`, 2, nil
	case 'a', 'f', 'n', 'r', 't', 'v':
		return p[i : i+2], 2, nil
	case 'x', 'u', 'U':
		n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
		if i+2+n > len(p) || !isHex(p[i+2:i+2+n]) {
			return "", 0, &unsupportedError{"bad escape \\" + string(c), i}
		}
		v, _ := strconv.ParseUint(p[i+2:i+2+n], 16, 32)
		if v > utf8.MaxRune {
			return "", 0, &unsupportedError{"bad escape \\" + string(c), i}
		}
		return fmt.Sprintf(`\x{%x}`, v), 2 + n, nil
	case '0':
		j := i + 2
		for j < len(p) && j < i+4 && p[j] >= '0' && p[j] <= '7' {
			j++
		}
		v, _ := strconv.ParseUint("0"+p[i+2:j], 8, 32)
		return fmt.Sprintf(`\x{%x}`, v), j - i, nil
	}
	if c >= '1' && c <= '9' {
		return "", 0, &unsupportedError{"backreference \\" + string(c), i}
	}
	if c < utf8.RuneSelf {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return "", 0, &unsupportedError{"bad escape \\" + string(c), i}
		}
		// RE2 accepts any escaped ASCII punctuation as a literal.
		return p[i : i+2], 2, nil
	}
	// RE2 rejects escaped non-ASCII; a plain rune is the same literal.
	_, n := utf8.DecodeRuneInString(p[i+1:])
	return p[i+1 : i+1+n], 1 + n, nil
}
