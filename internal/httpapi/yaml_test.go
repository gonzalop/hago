package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

type logLines struct {
	mu    sync.Mutex
	lines [][2]string
}

func (l *logLines) Enabled(context.Context, slog.Level) bool { return true }
func (l *logLines) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *logLines) WithGroup(string) slog.Handler            { return l }
func (l *logLines) Handle(_ context.Context, r slog.Record) error {
	if r.Level < slog.LevelInfo {
		return nil
	}
	lv := map[slog.Level]string{slog.LevelInfo: "INFO", slog.LevelWarn: "WARNING", slog.LevelError: "ERROR"}[r.Level]
	l.mu.Lock()
	l.lines = append(l.lines, [2]string{lv, r.Message})
	l.mu.Unlock()
	return nil
}

// sub is v as JSON with <config> replaced by dir.
func sub(t *testing.T, v any, dir string) string {
	t.Helper()
	out, err := pyval.JSONDumps(v, pyval.JSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(out, "<config>", dir)
}

// The http: YAML migration matches HA's async_load_config
// (testdata/golden/http/yaml.json, tools/golden/http_config_cases.py).
func TestYAMLMigrationGolden(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/http/yaml.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []map[string]any
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	ordered, err := pyval.FromJSON(b) // the expected values, in HA's key order
	if err != nil {
		t.Fatal(err)
	}
	for n, c := range cases {
		golden := ordered.(*pyval.List).Items[n].(*pyval.Dict)
		t.Run(c["name"].(string), func(t *testing.T) {
			dir := t.TempDir()
			clock := core.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
			logs := &logLines{}
			h := core.New(core.Options{ConfigDir: dir, Clock: clock, Timers: clock, Log: slog.New(logs)})
			if c["cert"] == true {
				if err := os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if st, ok := golden.GetStr("store"); ok {
				b := []byte(sub(t, st, dir))
				path := filepath.Join(dir, storage.Dir, ConfigStorageKey)
				_ = os.MkdirAll(filepath.Dir(path), 0o755)
				if err := os.WriteFile(path, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			reg := registry.New(h, registry.Options{})
			if err := reg.Load(); err != nil {
				t.Fatal(err)
			}
			ids, _ := c["pre_issues"].([]any)
			for _, id := range ids {
				_, _ = reg.Issues.GetOrCreate(Domain, id.(string), registry.IssueCreate{
					Severity: registry.SeverityWarning, TranslationKey: id.(string)})
			}
			var yaml *pyval.Dict
			if y, ok := golden.GetStr("yaml"); ok {
				py, err := pyval.FromJSON([]byte(sub(t, y, dir)))
				if err != nil {
					t.Fatal(err)
				}
				v, err := ConfigSchema(func(string) {}, func(any) string { return "" })(pyval.DictOf(Domain, py))
				if err != nil {
					t.Fatal(err)
				}
				yaml = v.(*pyval.Dict)
			}
			if c["remove_cert"] == true {
				_ = os.Remove(filepath.Join(dir, "cert.pem"))
			}
			s, err := LoadConfigStore(h)
			if err != nil {
				t.Fatal(err)
			}
			logs.lines = nil
			conf := s.LoadConfig(yaml, false, reg.Issues)
			s.CancelRevert()

			unsub := func(v any) string { return strings.ReplaceAll(pyval.Repr(v), dir, "<config>") }
			want := func(k string) string {
				v, _ := golden.GetStr(k)
				return pyval.Repr(v)
			}
			if got := unsub(conf); got != want("conf") {
				t.Errorf("conf\n got %s\nwant %s", got, want("conf"))
			}
			var stored any
			if raw, err := os.ReadFile(filepath.Join(dir, storage.Dir, ConfigStorageKey)); err == nil {
				if stored, err = pyval.FromJSON(raw); err != nil {
					t.Fatal(err)
				}
			}
			if got := unsub(stored); got != want("stored") {
				t.Errorf("stored\n got %s\nwant %s", got, want("stored"))
			}
			issues := pyval.NewList()
			list := reg.Issues.List()
			slices.SortFunc(list, func(a, b *registry.IssueEntry) int { return strings.Compare(a.IssueID, b.IssueID) })
			for _, i := range list {
				if i.Domain != Domain {
					continue
				}
				var breaks any
				if i.BreaksInHAVersion != nil {
					breaks = *i.BreaksInHAVersion
				}
				issues.Items = append(issues.Items, pyval.DictOf("issue_id", i.IssueID, "breaks_in_ha_version", breaks,
					"is_fixable", i.IsFixable != nil && *i.IsFixable, "severity", *i.Severity, "translation_key", *i.TranslationKey))
			}
			if got := unsub(issues); got != want("issues") {
				t.Errorf("issues\n got %s\nwant %s", got, want("issues"))
			}
			gotLogs := pyval.NewList()
			for _, l := range logs.lines {
				gotLogs.Items = append(gotLogs.Items, pyval.NewList(l[0], l[1]))
			}
			if got := unsub(gotLogs); got != want("logs") {
				t.Errorf("logs\n got %s\nwant %s", got, want("logs"))
			}
		})
	}
}
