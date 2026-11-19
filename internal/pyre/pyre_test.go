package pyre

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type goldenFile struct {
	Compile []struct {
		Pattern string  `json:"pattern"`
		Flags   Flag    `json:"flags"`
		Error   *string `json:"error"`
		Cases   []struct {
			Value   string `json:"value"`
			Match   []any  `json:"match"`
			Search  []any  `json:"search"`
			FindAll []any  `json:"findall"`
			Sub     string `json:"sub"`
		} `json:"cases"`
	} `json:"compile"`
	Sub []struct {
		Pattern string  `json:"pattern"`
		Repl    string  `json:"repl"`
		Value   string  `json:"value"`
		Count   int     `json:"count"`
		Result  *string `json:"result"`
		Error   *string `json:"error"`
	} `json:"sub"`
}

// unsupported are valid Python patterns hago rejects (see parse.go).
var unsupported = map[string]bool{
	`(?ai)(k)\1`: true, `a{3000000000}`: true,
}

// divergent are patterns whose results differ from Python's.
var divergent = map[string]bool{}

func TestTimeout(t *testing.T) {
	old := matchTimeout
	matchTimeout = 10 * time.Millisecond
	defer func() { matchTimeout = old }()
	re, err := compilePattern(`(a+)+$`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := re.Search(strings.Repeat("a", 40) + "b"); err == nil {
		t.Fatal("catastrophic backtracking did not time out")
	}
}

func matchJSON(m *Match) []any {
	if m == nil {
		return nil
	}
	s, e := m.Span(0)
	groups := []any{}
	for g := 1; g < len(m.spans)/2; g++ {
		if v, ok := m.Group(g); ok {
			groups = append(groups, v)
		} else {
			groups = append(groups, nil)
		}
	}
	return []any{float64(s), float64(e), groups}
}

// findallJSON is re.findall's shape: strings for zero or one group,
// lists (tuples) of group strings otherwise.
func findallJSON(re *Regexp, ms []*Match) []any {
	out := []any{}
	for _, m := range ms {
		switch re.Groups {
		case 0:
			v, _ := m.Group(0)
			out = append(out, v)
		case 1:
			v, _ := m.Group(1)
			out = append(out, v)
		default:
			t := []any{}
			for g := 1; g <= re.Groups; g++ {
				v, _ := m.Group(g)
				t = append(t, v)
			}
			out = append(out, t)
		}
	}
	return out
}

func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/pyre/re.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range g.Compile {
		re, err := Compile(c.Pattern, c.Flags)
		if c.Error != nil {
			if err == nil {
				t.Errorf("%q/%d: Python rejects it (%s), hago compiled %s", c.Pattern, c.Flags, *c.Error, re.expr)
			} else if pyError(err) != *c.Error {
				t.Errorf("%q/%d: error %q, want %q", c.Pattern, c.Flags, err, *c.Error)
			}
			continue
		}
		var ue *UnsupportedError
		if errors.As(err, &ue) && unsupported[c.Pattern] {
			seen[c.Pattern] = true
			continue
		}
		if err != nil {
			t.Errorf("%q/%d: unexpected error %v", c.Pattern, c.Flags, err)
			continue
		}
		if unsupported[c.Pattern] {
			t.Errorf("%q: listed as unsupported but compiled", c.Pattern)
		}
		if divergent[c.Pattern] {
			seen[c.Pattern] = true
			continue
		}
		bad := 0
		for _, v := range c.Cases {
			check := func(what string, got, want any) {
				if bad < 3 && !reflect.DeepEqual(got, want) {
					bad++
					t.Errorf("%q/%d %s(%q): got %v, want %v (regexp2 %s)", c.Pattern, c.Flags, what, v.Value, got, want, re.expr)
				}
			}
			m, err := re.Match(v.Value)
			if err != nil {
				t.Fatal(err)
			}
			check("match", matchJSON(m), v.Match)
			s, err := re.Search(v.Value)
			if err != nil {
				t.Fatal(err)
			}
			check("search", matchJSON(s), v.Search)
			ms, err := re.FindAll(v.Value, 0)
			if err != nil {
				t.Fatal(err)
			}
			check("findall", findallJSON(re, ms), v.FindAll)
			sub, err := re.Sub(`<\g<0>>`, v.Value, 0)
			if err != nil {
				t.Fatal(err)
			}
			check("sub", sub, v.Sub)
		}
	}
	for p := range unsupported {
		if !seen[p] {
			t.Errorf("%q: listed as unsupported but not in the golden", p)
		}
	}
	for p := range divergent {
		if !seen[p] {
			t.Errorf("%q: listed as divergent but not in the golden", p)
		}
	}
	for _, c := range g.Sub {
		re, err := Compile(c.Pattern, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := re.Sub(c.Repl, c.Value, c.Count)
		switch {
		case c.Error != nil:
			if err == nil {
				t.Errorf("sub(%q, %q, %q): got %q, want error %s", c.Pattern, c.Repl, c.Value, got, *c.Error)
			} else if msg := pyError(err); msg != *c.Error {
				t.Errorf("sub(%q, %q, %q): error %q, want %q", c.Pattern, c.Repl, c.Value, msg, *c.Error)
			}
		case err != nil:
			t.Errorf("sub(%q, %q, %q): unexpected error %v", c.Pattern, c.Repl, c.Value, err)
		case got != *c.Result:
			t.Errorf("sub(%q, %q, %q, %d): got %q, want %q", c.Pattern, c.Repl, c.Value, c.Count, got, *c.Result)
		}
	}
}

// pyError is the error as Python prints "Class: message".
func pyError(err error) string {
	if _, ok := errors.AsType[*Error](err); ok {
		return "PatternError: " + err.Error()
	}
	return err.Error()
}
