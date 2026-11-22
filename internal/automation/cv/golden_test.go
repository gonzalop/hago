package cv

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// SchemaCase is a case of testdata/golden/script/schema.json.
type SchemaCase struct {
	Name, YAML   string
	Static, Full *Result
}

// Result is a validated value or str() of the error.
type Result struct {
	Value json.RawMessage
	Error string
}

// LoadSchemaCases reads the schema golden (tools/golden/run.sh script).
func LoadSchemaCases(t *testing.T, path string) []SchemaCase {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []SchemaCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

// ParseYAML loads a case's YAML as Home Assistant does (None when empty).
func ParseYAML(t *testing.T, src string) any {
	t.Helper()
	if src == "" {
		return nil
	}
	v, err := (&hayaml.Loader{}).Parse("case.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	out, err := hayaml.ToPy(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Enc encodes a validated value as script_cases.py's enc does.
func Enc(v any) any {
	switch x := v.(type) {
	case *Template:
		return pyval.DictOf("!template", x.Src)
	case *ScriptVariables:
		return pyval.DictOf("!vars", Enc(x.Vars))
	case pyval.TimeDelta:
		return pyval.DictOf("!timedelta", x.TotalSeconds())
	case pyval.Time:
		return pyval.DictOf("!time", x.PyStr())
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			_ = out.Set(pyval.Str(k), Enc(item))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, Enc(item))
		}
		return out
	}
	return v
}

// Compare reports the difference between a result and the golden one.
func Compare(t *testing.T, where string, got any, err error, want *Result) {
	t.Helper()
	if want.Error != "" || err != nil {
		gotErr := ""
		if err != nil {
			gotErr = err.Error()
		}
		if gotErr != want.Error {
			t.Errorf("%s: error %q, want %q", where, gotErr, want.Error)
		}
		return
	}
	w, perr := pyval.FromJSON(want.Value)
	if perr != nil {
		t.Fatal(perr)
	}
	if g := pyval.Repr(Enc(got)); g != pyval.Repr(w) {
		t.Errorf("%s:\n got %s\nwant %s", where, g, pyval.Repr(w))
	}
}

func TestSchemaGolden(t *testing.T) {
	v := New(template.NewHAEnv())
	for _, c := range LoadSchemaCases(t, "../../../testdata/golden/script/schema.json") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := v.Script(ParseYAML(t, c.YAML))
			Compare(t, "static", got, err, c.Static)
		})
	}
}
