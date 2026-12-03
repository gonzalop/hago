package config

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/pyval"
)

func load(t *testing.T, yaml string) (*Config, string, error) {
	t.Helper()
	dir := t.TempDir()
	if yaml != "" {
		if err := os.WriteFile(filepath.Join(dir, YAMLFile), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	c, err := Load(dir, slog.New(slog.NewJSONHandler(&b, nil)))
	return c, b.String(), err
}

func TestLoad(t *testing.T) {
	c, _, err := load(t, "")
	if err != nil || c.Data.Len() != 0 {
		t.Fatalf("missing file: %v %v", c, err)
	}
	if _, _, err := load(t, "- a\n"); err == nil ||
		err.Error() != "The configuration file configuration.yaml does not contain a dictionary" {
		t.Fatalf("list: %v", err)
	}
}

// TestGolden replays testdata/golden/config/cases.json
// (tools/golden/run.sh config).
func TestGolden(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/config/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, YAML, Config string
		Logs               []string
		Annotations        []struct {
			Path []any
			Line int
		}
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			c, logs, err := load(t, tc.YAML)
			if err != nil {
				t.Fatal(err)
			}
			if got := pyval.Repr(c.Data); got != tc.Config {
				t.Errorf("config\n got %s\nwant %s", got, tc.Config)
			}
			var msgs []string
			for line := range strings.Lines(logs) {
				var rec struct{ Msg string }
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatal(err)
				}
				msgs = append(msgs, rec.Msg)
			}
			if !slices.Equal(msgs, tc.Logs) {
				t.Errorf("logs\n got %q\nwant %q", msgs, tc.Logs)
			}
			for _, a := range tc.Annotations {
				for i, seg := range a.Path {
					if f, ok := seg.(float64); ok {
						a.Path[i] = int64(f)
					}
				}
				p, _ := c.findAnnotation(a.Path)
				if p.Line != a.Line {
					t.Errorf("find_annotation(%v) line = %d, want %d", a.Path, p.Line, a.Line)
				}
			}
		})
	}
}

func TestLoadMissingInclude(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, YAMLFile), []byte("group: !include nope.yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(dir, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatalf("loaded %v, want the include error", c.Data)
	}
}

func TestEnsureExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh")
	created, err := EnsureExists(dir, compat.PinnedVersion)
	if err != nil || !created {
		t.Fatalf("EnsureExists(fresh) = (%v, %v), want (true, nil)", created, err)
	}
	c, err := Load(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Load default config: %v", err)
	}
	if _, ok := c.Data.GetStr("default_config"); !ok {
		t.Fatalf("default_config missing from default configuration.yaml")
	}
	created2, err := EnsureExists(dir, compat.PinnedVersion)
	if err != nil || created2 {
		t.Fatalf("second EnsureExists = (%v, %v), want (false, nil)", created2, err)
	}
}
