package shellcommand

import (
	"errors"
	"strings"
)

// ShlexSplit splits s using POSIX shell-like syntax, matching Python's
// shlex.split(s): whitespace separates tokens, single quotes preserve all
// characters literally, double quotes allow backslash escapes for \, ", $, `
// and newline, and backslashes outside quotes escape the next character.
func ShlexSplit(s string) ([]string, error) {
	return shlexSplit(s)
}

// shlexSplit splits s using POSIX shell-like syntax, matching Python's
// shlex.split(s): whitespace separates tokens, single quotes preserve all
// characters literally, double quotes allow backslash escapes for \, ", $, `
// and newline, and backslashes outside quotes escape the next character.
func shlexSplit(s string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	hasToken := false

	const (
		stateNormal = iota
		stateSingle
		stateDouble
	)
	state := stateNormal

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch state {
		case stateNormal:
			switch c {
			case ' ', '\t', '\n', '\r':
				if hasToken {
					tokens = append(tokens, cur.String())
					cur.Reset()
					hasToken = false
				}
			case '\'':
				state = stateSingle
				hasToken = true
			case '"':
				state = stateDouble
				hasToken = true
			case '\\':
				hasToken = true
				if i+1 >= len(s) {
					return nil, errors.New("no escaped character")
				}
				i++
				if s[i] != '\n' {
					cur.WriteByte(s[i])
				}
			default:
				cur.WriteByte(c)
				hasToken = true
			}
		case stateSingle:
			if c == '\'' {
				state = stateNormal
			} else {
				cur.WriteByte(c)
			}
		case stateDouble:
			switch c {
			case '"':
				state = stateNormal
			case '\\':
				if i+1 >= len(s) {
					return nil, errors.New("no closing quotation")
				}
				next := s[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					i++
					if next != '\n' {
						cur.WriteByte(next)
					}
				} else {
					cur.WriteByte('\\')
				}
			default:
				cur.WriteByte(c)
			}
		}
	}

	if state != stateNormal {
		return nil, errors.New("no closing quotation")
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}
