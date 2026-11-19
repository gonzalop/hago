package awesomeversion

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
)

type golden struct {
	Versions []map[string]any `json:"versions"`
	Compare  []struct {
		A, B               string
		EQ, LT, GT, LE, GE any
	} `json:"compare"`
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func verOrNil(v *Version) any {
	if v == nil {
		return nil
	}
	return v.String()
}

func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/awesomeversion/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for _, want := range g.Versions {
		v := New(want["in"].(string))
		sections := []any{}
		for i := range 4 {
			n, _ := v.Section(i)
			f, _ := n.Float64()
			sections = append(sections, f)
		}
		got := map[string]any{
			"in": want["in"], "str": v.String(), "raw": v.Raw(), "repr": v.Repr(),
			"string": v.Str(), "strategy": string(v.Strategy()), "prefix": strOrNil(v.Prefix()),
			"modifier": strOrNil(v.Modifier()), "modifier_type": strOrNil(v.ModifierType()),
			"sections": float64(v.Sections()), "major": verOrNil(v.Major()), "minor": verOrNil(v.Minor()),
			"patch": verOrNil(v.Patch()), "alpha": v.Alpha(), "beta": v.Beta(), "dev": v.Dev(),
			"release_candidate": v.ReleaseCandidate(), "valid": v.Valid(), "simple": v.Simple(),
			"section": sections,
		}
		for k, w := range want {
			if !reflect.DeepEqual(got[k], w) {
				t.Errorf("%q.%s = %#v, want %#v", want["in"], k, got[k], w)
			}
		}
	}
	res := func(ok bool, err error) any {
		if err != nil {
			return "AwesomeVersionCompareException: " + err.Error()
		}
		return ok
	}
	for _, c := range g.Compare {
		a, b := New(c.A), New(c.B)
		for _, x := range []struct {
			op        string
			got, want any
		}{
			{"==", a.Equal(b), c.EQ},
			{"<", res(a.Less(b)), c.LT},
			{">", res(a.Greater(b)), c.GT},
			{"<=", res(a.LessEqual(b)), c.LE},
			{">=", res(a.GreaterEqual(b)), c.GE},
		} {
			if fmt.Sprint(x.got) != fmt.Sprint(x.want) {
				t.Errorf("%q %s %q = %v, want %v", c.A, x.op, c.B, x.got, x.want)
			}
		}
	}
}
