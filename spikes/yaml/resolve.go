package hayaml

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// YAML 1.1 tags as PyYAML's Resolver assigns them to plain scalars.
const (
	tagStr       = "!!str"
	tagBool      = "!!bool"
	tagInt       = "!!int"
	tagFloat     = "!!float"
	tagNull      = "!!null"
	tagTimestamp = "!!timestamp"
	tagMerge     = "!!merge"
	tagValue     = "!!value"
	tagBinary    = "!!binary"
)

// The implicit resolvers of yaml/resolver.py (PyYAML 6.0.3), in registration
// order. They are copied verbatim (re.X whitespace removed); do not "fix" them:
// 1e3, 1.5e3, 0o10, 08, y/n and 0:30 being strings is HA-visible behaviour.
var implicitResolvers = []struct {
	tag string
	re  *regexp.Regexp
}{
	{tagBool, regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)},
	{tagFloat, regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?` +
		`|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?` +
		`|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*` +
		`|[-+]?\.(?:inf|Inf|INF)` +
		`|\.(?:nan|NaN|NAN))$`)},
	{tagInt, regexp.MustCompile(`^(?:[-+]?0b[0-1_]+` +
		`|[-+]?0[0-7_]+` +
		`|[-+]?(?:0|[1-9][0-9_]*)` +
		`|[-+]?0x[0-9a-fA-F_]+` +
		`|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)},
	{tagMerge, regexp.MustCompile(`^(?:<<)$`)},
	{tagNull, regexp.MustCompile(`^(?:~|null|Null|NULL|)$`)},
	{tagTimestamp, regexp.MustCompile(`^(?:[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]` +
		`|[0-9][0-9][0-9][0-9]-[0-9][0-9]?-[0-9][0-9]?` +
		`(?:[Tt]|[ \t]+)[0-9][0-9]?` +
		`:[0-9][0-9]:[0-9][0-9](?:\.[0-9]*)?` +
		`(?:[ \t]*(?:Z|[-+][0-9][0-9]?(?::[0-9][0-9])?))?)$`)},
	{tagValue, regexp.MustCompile(`^(?:=)$`)},
}

// The constructor's timestamp regexp (yaml/constructor.py); it is laxer than
// the resolver's and is what an explicit !!timestamp goes through.
var timestampRe = regexp.MustCompile(`^([0-9][0-9][0-9][0-9])-([0-9][0-9]?)-([0-9][0-9]?)` +
	`(?:(?:[Tt]|[ \t]+)([0-9][0-9]?):([0-9][0-9]):([0-9][0-9])(?:\.([0-9]*))?` +
	`(?:[ \t]*(Z|([-+])([0-9][0-9]?)(?::([0-9][0-9]))?))?)?$`)

// ResolvePlain returns the tag PyYAML's SafeLoader assigns to a plain
// (unquoted, untagged) scalar.
func ResolvePlain(text string) string {
	for _, r := range implicitResolvers {
		if r.re.MatchString(text) {
			return r.tag
		}
	}
	return tagStr
}

// construct builds a scalar Value from its tag and text the way
// yaml/constructor.py SafeConstructor does.
func construct(tag, text string) (*Value, error) {
	switch tag {
	case tagStr:
		return &Value{Kind: String, S: text}, nil
	case tagNull:
		return &Value{Kind: Null}, nil
	case tagBool:
		switch strings.ToLower(text) {
		case "yes", "true", "on":
			return &Value{Kind: Bool, B: true}, nil
		case "no", "false", "off":
			return &Value{Kind: Bool, B: false}, nil
		}
		return nil, fmt.Errorf("invalid boolean %q", text)
	case tagInt:
		return constructInt(text)
	case tagFloat:
		return constructFloat(text)
	case tagTimestamp:
		return constructTimestamp(text)
	case tagBinary:
		clean := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, text)
		b, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			return nil, fmt.Errorf("failed to decode base64 data: %w", err)
		}
		return &Value{Kind: Bytes, S: string(b)}, nil
	}
	return nil, fmt.Errorf("could not determine a constructor for the tag %q", longTag(tag))
}

func longTag(tag string) string {
	if rest, ok := strings.CutPrefix(tag, "!!"); ok {
		return "tag:yaml.org,2002:" + rest
	}
	return tag
}

func constructInt(text string) (*Value, error) {
	s := strings.ReplaceAll(text, "_", "")
	if s == "" {
		return nil, errors.New("invalid int ''")
	}
	neg := s[0] == '-'
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	n := new(big.Int)
	ok := true
	switch {
	case s == "0":
	case strings.HasPrefix(s, "0b"):
		_, ok = n.SetString(s[2:], 2)
	case strings.HasPrefix(s, "0x"):
		_, ok = n.SetString(s[2:], 16)
	case strings.HasPrefix(s, "0"):
		_, ok = n.SetString(s, 8)
	case strings.Contains(s, ":"):
		// Sexagesimal: 1:30 is 90.
		sixty := big.NewInt(60)
		for part := range strings.SplitSeq(s, ":") {
			d, pok := new(big.Int).SetString(part, 10)
			if !pok {
				ok = false
				break
			}
			n.Mul(n, sixty).Add(n, d)
		}
	default:
		_, ok = n.SetString(s, 10)
	}
	// big.Int.SetString accepts a sign and underscores that int() would not
	// see here (they were stripped above), so only digits can remain.
	if !ok || strings.ContainsAny(s, "+-") {
		return nil, fmt.Errorf("invalid int %q", text)
	}
	if neg {
		n.Neg(n)
	}
	if n.IsInt64() {
		return &Value{Kind: Int, I: n.Int64()}, nil
	}
	return &Value{Kind: Int, Big: n}, nil
}

// pyFloat mirrors Python's float(str) for the inputs that reach it.
func pyFloat(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "xXpP_") { // Go-only syntaxes
		return 0, fmt.Errorf("could not convert string to float: %q", s)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, fmt.Errorf("could not convert string to float: %q", s)
	}
	return f, nil // on ErrRange f is already ±Inf or 0, as in Python
}

func constructFloat(text string) (*Value, error) {
	s := strings.ToLower(strings.ReplaceAll(text, "_", ""))
	if s == "" {
		return nil, errors.New("invalid float ''")
	}
	sign := 1.0
	if s[0] == '-' {
		sign = -1
	}
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	var f float64
	switch {
	case s == ".inf":
		f = math.Inf(1)
	case s == ".nan":
		return &Value{Kind: Float, F: math.NaN()}, nil
	case strings.Contains(s, ":"):
		for part := range strings.SplitSeq(s, ":") {
			d, err := pyFloat(part)
			if err != nil {
				return nil, err
			}
			f = f*60 + d
		}
	default:
		var err error
		if f, err = pyFloat(s); err != nil {
			return nil, err
		}
	}
	return &Value{Kind: Float, F: sign * f}, nil
}

func constructTimestamp(text string) (*Value, error) {
	m := timestampRe.FindStringSubmatch(text)
	if m == nil {
		return nil, fmt.Errorf("invalid timestamp %q", text)
	}
	atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
	year, month, day := atoi(m[1]), atoi(m[2]), atoi(m[3])
	if m[4] == "" {
		t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if t.Year() != year || int(t.Month()) != month || t.Day() != day || year == 0 {
			return nil, fmt.Errorf("invalid date %q", text)
		}
		return &Value{Kind: Date, T: t}, nil
	}
	hour, minute, second := atoi(m[4]), atoi(m[5]), atoi(m[6])
	micro := 0
	if frac := m[7]; frac != "" {
		if len(frac) > 6 {
			frac = frac[:6] // truncated, not rounded
		}
		micro = atoi(frac + strings.Repeat("0", 6-len(frac)))
	}
	loc, naive := time.UTC, true
	switch {
	case m[9] != "":
		off := atoi(m[10])*3600 + atoi(m[11])*60
		if m[9] == "-" {
			off = -off
		}
		if off <= -86400 || off >= 86400 {
			return nil, fmt.Errorf("invalid UTC offset in %q", text)
		}
		loc, naive = time.FixedZone("", off), false
	case m[8] != "":
		naive = false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, micro*1000, loc)
	if year == 0 || t.Year() != year || int(t.Month()) != month || t.Day() != day ||
		t.Hour() != hour || t.Minute() != minute || t.Second() != second {
		return nil, fmt.Errorf("invalid timestamp %q", text) // datetime() raises ValueError
	}
	return &Value{Kind: DateTime, T: t, Naive: naive}, nil
}
