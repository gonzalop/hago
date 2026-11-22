package condition

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Elevation() float64           { return 0 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

func parseYAML(t *testing.T, src string) any {
	t.Helper()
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

// enc is script_cases.py's enc.
func enc(v any) any {
	switch x := v.(type) {
	case *cv.Template:
		return pyval.DictOf("!template", x.Src)
	case pyval.TimeDelta:
		return pyval.DictOf("!timedelta", x.TotalSeconds())
	case pyval.Time:
		return pyval.DictOf("!time", x.PyStr())
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			_ = out.Set(pyval.Str(k), enc(item))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, enc(item))
		}
		return out
	}
	return v
}

func fromJSON(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// ErrString is str() of an error as the recorder writes it: an Invalid's
// message, else "<class>: <message>".
func errString(err error) string {
	switch e := err.(type) {
	case *schema.Invalid:
		return e.Error()
	case Error:
		return ClassName(e) + ": " + e.Error()
	case *core.HomeAssistantError:
		return "HomeAssistantError: " + e.Msg
	case *core.InvalidDeviceAutomationConfig:
		return "InvalidDeviceAutomationConfig: " + e.Msg
	}
	return err.Error()
}

var start = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func TestConditionsGolden(t *testing.T) {
	var cases []struct {
		Name, YAML      string
		States          json.RawMessage
		Validated       json.RawMessage
		Error           string
		FromConfigError string `json:"from_config_error"`
		Steps           []struct {
			Step   json.RawMessage
			Result json.RawMessage
			Error  string
		}
	}
	raw, err := os.ReadFile("../../../testdata/golden/script/conditions.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			clock := core.NewManualClock(start)
			h := core.New(core.Options{Clock: clock})
			v := cv.New(template.NewProductionEnv(h, testConfig{}, nil))
			e := &Env{Hass: h, Config: func() Config { return testConfig{} }}
			setAll := func(states any) {
				d := states.(*pyval.Dict)
				for i := range d.Len() {
					id, x := d.At(i)
					pair := x.(*pyval.List).Items
					attrs, _ := pair[1].(*pyval.Dict)
					if err := h.States.Set(id.(string), pair[0].(string), attrs, core.SetOptions{}); err != nil {
						t.Fatal(err)
					}
				}
			}
			setAll(fromJSON(t, c.States))
			static, err := v.Condition(parseYAML(t, c.YAML))
			var validated *pyval.Dict
			if err == nil {
				validated, err = e.Validate(static.(*pyval.Dict))
			}
			if err != nil {
				if got := errString(err); got != c.Error {
					t.Fatalf("validation error %q, want %q", got, c.Error)
				}
				return
			}
			if c.Error != "" {
				t.Fatalf("validated, want error %q", c.Error)
			}
			if got, want := pyval.Repr(enc(validated)), pyval.Repr(fromJSON(t, c.Validated)); got != want {
				t.Errorf("validated %s, want %s", got, want)
			}
			ch, err := e.FromConfig(validated)
			if err != nil {
				if got := errString(err); got != c.FromConfigError {
					t.Fatalf("from_config error %q, want %q", got, c.FromConfigError)
				}
				return
			}
			if c.FromConfigError != "" {
				t.Fatalf("made a checker, want %q", c.FromConfigError)
			}
			for n, st := range c.Steps {
				step := fromJSON(t, st.Step).(*pyval.Dict)
				if x, ok := step.GetStr("set"); ok {
					setAll(x)
				}
				if x, ok := step.GetStr("advance"); ok {
					f, _ := pyval.AsFloat(x)
					clock.Advance(time.Duration(f * float64(time.Second)))
				}
				if x, ok := step.GetStr("at"); ok {
					at, err := time.Parse(time.RFC3339, x.(string))
					if err != nil {
						t.Fatal(err)
					}
					clock.Advance(at.Sub(clock.Now()))
				}
				check, ok := step.GetStr("check")
				if !ok {
					continue
				}
				var vars map[string]any
				if d, ok := check.(*pyval.Dict); ok {
					vars = map[string]any{}
					for i := range d.Len() {
						k, x := d.At(i)
						vars[k.(string)] = x
					}
				}
				r, err := ch.Check(context.Background(), vars)
				if err != nil {
					if got := errString(err); got != st.Error {
						t.Errorf("step %d: error %q, want %q", n, got, st.Error)
					}
					continue
				}
				if st.Error != "" {
					t.Errorf("step %d: %s, want error %q", n, r.PyRepr(), st.Error)
					continue
				}
				if got, w := r.PyRepr(), pyval.Repr(fromJSON(t, st.Result)); got != w {
					t.Errorf("step %d: %s, want %s", n, got, w)
				}
			}
		})
	}
}
