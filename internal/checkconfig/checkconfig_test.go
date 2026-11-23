package checkconfig

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

type goldenCase struct {
	Name       string          `json:"name"`
	YAML       *string         `json:"yaml"`
	Errors     json.RawMessage `json:"errors"`
	Warnings   json.RawMessage `json:"warnings"`
	Components []string        `json:"components"`
	Logs       []string        `json:"logs"`
	// Core is the validated homeassistant section, null when invalid.
	Core json.RawMessage `json:"core"`
	// Sections are the validated frontend, lovelace, http, logger and
	// system_log sections, and the entity domains' platform entries.
	Sections map[string]json.RawMessage `json:"sections"`
}

// differs are the cases hago does not match, and why.
var differs = map[string]string{
	// The script's mocks load with load_yaml, not load_yaml_dict, so the
	// check crashes on a non-dict file; hago reports it like the
	// homeassistant.check_config service would, and loads an empty
	// file as empty (as config.Load does).
	"empty":    "script mock crash",
	"not_dict": "script mock crash",
	// cv.deprecated raises TypeError on a non-mapping section, which the
	// script reports as a general error; hago reports the schema error.
	"recorder_not_dict": "cv.deprecated crash",
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	// The recorder writes a timedelta as its str().
	timedelta := func(v any) (any, error) {
		if d, ok := v.(pyval.TimeDelta); ok {
			return pyval.Str(d), nil
		}
		return nil, fmt.Errorf("%T is not JSON serializable", v)
	}
	s, err := pyval.JSONDumps(v, pyval.JSONOptions{Indent: -1, Default: timedelta})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fromJSON(t *testing.T, raw json.RawMessage) *pyval.Dict {
	t.Helper()
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyval.Dict)
}

// TestGolden replays testdata/golden/checkconfig/cases.json
// (tools/golden/check_config_cases.py). The errors HA only logs are
// warnings in hago; hago's own "not supported" warnings are left out.
func TestGolden(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/checkconfig/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []goldenCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if why, ok := differs[c.Name]; ok {
				t.Skip(why)
			}
			dir := t.TempDir()
			if c.YAML != nil {
				if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(*c.YAML), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			r := Check(dir, log)
			var warnings []Item
			var logged []string
			for _, w := range r.Warnings {
				w.Message = strings.ReplaceAll(w.Message, dir, "<config>")
				switch {
				case strings.Contains(w.Message, "hago does not support"):
				case slices.Contains(c.Logs, w.Message):
					logged = append(logged, w.Message)
				default:
					warnings = append(warnings, w)
				}
			}
			if !slices.Equal(logged, c.Logs) {
				t.Errorf("logged errors:\n got %q\nwant %q", logged, c.Logs)
			}
			r.Warnings = warnings
			// HA checks the domains in set order: compare them sorted.
			errs, warns := r.Grouped()
			if got, want := dumps(t, sortedKeys(errs)), dumps(t, sortedKeys(fromJSON(t, c.Errors))); got != want {
				t.Errorf("errors:\n got %s\nwant %s", got, want)
			}
			if got, want := dumps(t, sortedKeys(warns)), dumps(t, sortedKeys(fromJSON(t, c.Warnings))); got != want {
				t.Errorf("warnings:\n got %s\nwant %s", got, want)
			}
			var comps []string
			for i := range r.Components.Len() {
				k, _ := r.Components.At(i)
				comps = append(comps, k.(string))
			}
			slices.Sort(comps)
			slices.Sort(c.Components)
			if !slices.Equal(comps, c.Components) {
				t.Errorf("components: got %q, want %q", comps, c.Components)
			}
			core, _ := r.Components.GetStr("homeassistant")
			want, err := pyval.FromJSON(c.Core)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := dumps(t, core), dumps(t, want); got != want {
				t.Errorf("core:\n got %s\nwant %s", got, want)
			}
			for _, d := range []string{"frontend", "lovelace", "http", "logger", "system_log", "sensor", "binary_sensor", "switch", "light", "cover", "text", "recorder"} {
				got, _ := r.Components.GetStr(d)
				want, err := pyval.FromJSON(c.Sections[d])
				if c.Sections[d] == nil {
					want, err = nil, nil
				}
				if err != nil {
					t.Fatal(err)
				}
				if got, want := dumps(t, got), dumps(t, want); got != want {
					t.Errorf("%s:\n got %s\nwant %s", d, got, want)
				}
			}
		})
	}
}

// sortedKeys returns d with its keys sorted.
func sortedKeys(d *pyval.Dict) *pyval.Dict {
	keys := make([]string, 0, d.Len())
	for i := range d.Len() {
		k, _ := d.At(i)
		keys = append(keys, k.(string))
	}
	slices.Sort(keys)
	out := pyval.NewDict()
	for _, k := range keys {
		v, _ := d.GetStr(k)
		_ = out.Set(k, v)
	}
	return out
}
