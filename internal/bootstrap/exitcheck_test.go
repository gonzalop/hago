package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// exitResult is tools/golden/exitcheck.py's output.
type exitResult struct {
	Time  string
	Check struct {
		Errors, Warnings json.RawMessage
		Logs             []string
	}
	States map[string]struct {
		State      string
		Attributes json.RawMessage
	}
	Logs      [][3]string
	Templates []struct {
		Template string
		Result   json.RawMessage
		Error    *string
	}
}

// exitDomains are the integrations the recorder sets up (DOMAINS).
var exitDomains = []string{"zone", "person", "input_boolean", "input_button", "input_number", "input_text", "input_select",
	"input_datetime", "counter", "timer", "schedule", "tag", "group", "template"}

// exitNoise are log lines of HA's environment, whatever the config.
var exitNoise = regexp.MustCompile(`zlib_ng and isal are not available`)

// exitCopySkip are the config dir entries the recorder does not copy.
var exitCopySkip = regexp.MustCompile(`^(\.ssh|\.cache|deps|tts|www)$|\.bin$|\.log`)

// TestExitCheck is the stage 3 exit check: hago on a config dir against
// what the pinned HA made of it (tools/golden/exitcheck.py): the
// check_config verdict, the states after start and the config's templates
// rendered as the template dev tool does. HAGO_EXITCHECK=<dir>:<result
// json> checks another config dir (tools/golden/exitcheck.sh).
func TestExitCheck(t *testing.T) {
	src, golden := "../../testdata/exitcheck/config", "../../testdata/golden/exitcheck/result.json"
	if v := os.Getenv("HAGO_EXITCHECK"); v != "" {
		src, golden, _ = strings.Cut(v, ":")
	}
	raw, err := os.ReadFile(golden)
	if os.IsNotExist(err) && os.Getenv("HAGO_EXITCHECK") == "" {
		t.Skip("no exit check golden recorded")
	}
	if err != nil {
		t.Fatal(err)
	}
	var want exitResult
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, want.Time)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "config")
	copyConfig(t, src, dir)

	t.Run("check", func(t *testing.T) { exitCheckConfig(t, dir, want) })

	dir = filepath.Join(t.TempDir(), "config")
	copyConfig(t, src, dir)
	listenLocal(t, dir)
	logs := &exitLogs{}
	clk := core.NewManualClock(at)
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(logs), Clock: clk, Timers: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())

	t.Run("states", func(t *testing.T) { exitStates(t, in, want) })
	t.Run("templates", func(t *testing.T) { exitTemplates(t, in, want) })
	t.Run("logs", func(t *testing.T) {
		var wantLogs []string
		for _, l := range want.Logs {
			if !exitNoise.MatchString(l[2]) {
				wantLogs = append(wantLogs, l[0]+" "+l[2])
			}
		}
		var got []string
		for _, l := range logs.take(dir) {
			if !strings.Contains(l, "hago does not support") {
				got = append(got, l)
			}
		}
		slices.Sort(got)
		slices.Sort(wantLogs)
		for _, d := range listDiff(got, wantLogs) {
			t.Error(d)
		}
	})
}

// exitCheckConfig compares check_config's errors and warnings, leaving out
// hago's "not supported" warnings.
func exitCheckConfig(t *testing.T, dir string, want exitResult) {
	r := checkconfig.Check(dir, slog.New(slog.DiscardHandler))
	var warnings []checkconfig.Item
	for _, w := range r.Warnings {
		w.Message = strings.ReplaceAll(w.Message, dir, "<config>")
		// hago's own warnings, and the errors HA only logs.
		if !strings.Contains(w.Message, "hago does not support") && !slices.Contains(want.Check.Logs, w.Message) {
			warnings = append(warnings, w)
		}
	}
	r.Warnings = warnings
	errs, warns := r.Grouped()
	for _, c := range []struct {
		name     string
		got      any
		wantJSON json.RawMessage
	}{{"errors", errs, want.Check.Errors}, {"warnings", warns, want.Check.Warnings}} {
		w, err := pyval.FromJSON(c.wantJSON)
		if err != nil {
			t.Fatal(err)
		}
		if g, w := sortedRepr(c.got), sortedRepr(w); g != w {
			t.Errorf("%s:\n got %s\nwant %s", c.name, g, w)
		}
	}
}

// sortedRepr is the repr of a dict with its keys sorted (HA checks the
// domains in set order).
func sortedRepr(v any) string {
	d, ok := v.(*pyval.Dict)
	if !ok || d == nil {
		return pyval.Repr(pyval.NewDict())
	}
	var keys []string
	for i := range d.Len() {
		k, _ := d.At(i)
		keys = append(keys, pyval.Str(k))
	}
	slices.Sort(keys)
	out := pyval.NewDict()
	for _, k := range keys {
		v, _ := d.GetStr(k)
		_ = out.Set(k, v)
	}
	return pyval.Repr(out)
}

func exitStates(t *testing.T, in *Instance, want exitResult) {
	got := map[string]*core.State{}
	for _, st := range in.Hass.States.All() {
		got[st.EntityID] = st
	}
	var ids []string
	for id := range want.States {
		ids = append(ids, id)
	}
	for id := range got {
		if _, ok := want.States[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		// HA sets the config entries of the integrations it sets up up
		// too (UI helpers such as group or template ones); hago has config
		// entries in stage 4.
		if e := in.Registries.Entities.Get(id); e != nil && e.ConfigEntryID != nil && slices.Contains(exitDomains, e.Platform) {
			continue
		}
		w, inHA := want.States[id]
		g, inHago := got[id]
		switch {
		case !inHago:
			t.Errorf("%s: missing (HA: %s)", id, w.State)
			continue
		case !inHA:
			t.Errorf("%s: extra (%s)", id, g.State)
			continue
		}
		if g.State != w.State {
			t.Errorf("%s: state %q, want %q", id, g.State, w.State)
		}
		gj, err := pyval.JSONDumps(g.Attributes, pyval.JSONOptions{Indent: -1, Orjson: true})
		if err != nil {
			t.Fatal(err)
		}
		gv, _ := pyval.FromJSON([]byte(gj))
		wv, _ := pyval.FromJSON(w.Attributes)
		if pyval.Repr(gv) != pyval.Repr(wv) {
			t.Errorf("%s: attributes\n got %s\nwant %s", id, pyval.Repr(gv), pyval.Repr(wv))
		}
	}
}

func exitTemplates(t *testing.T, in *Instance, want exitResult) {
	env := template.NewProductionEnv(in.Hass, in.Config, in.Entities)
	for _, w := range want.Templates {
		info, _ := env.RenderToInfo(w.Template, nil, template.RenderOptions{ParseResult: true})
		if info.Err != nil {
			msg := info.Err.Error()
			if _, ok := info.Err.(*template.Error); ok {
				msg = "TemplateError: " + msg
			}
			if w.Error == nil || msg != *w.Error {
				t.Errorf("%q: error %q, want %s", w.Template, msg, deref(w.Error, string(w.Result)))
			}
			continue
		}
		if w.Error != nil {
			t.Errorf("%q: result %s, want error %q", w.Template, pyval.Repr(info.Result), *w.Error)
			continue
		}
		gj, err := pyval.JSONDumps(info.Result, pyval.JSONOptions{Indent: -1, Orjson: true})
		if err != nil {
			t.Errorf("%q: %v", w.Template, err)
			continue
		}
		gv, _ := pyval.FromJSON([]byte(gj))
		wv, _ := pyval.FromJSON(w.Result)
		if pyval.Repr(gv) != pyval.Repr(wv) {
			t.Errorf("%q: result %s, want %s", w.Template, pyval.Repr(gv), pyval.Repr(wv))
		}
	}
}

func deref(s *string, def string) string {
	if s == nil {
		return def
	}
	return fmt.Sprintf("%q", *s)
}

// listDiff reports the lines of got not in want and the reverse (both
// sorted).
func listDiff(got, want []string) []string {
	var out []string
	i, j := 0, 0
	for i < len(got) || j < len(want) {
		switch {
		case j == len(want) || (i < len(got) && got[i] < want[j]):
			out = append(out, "extra: "+got[i])
			i++
		case i == len(got) || want[j] < got[i]:
			out = append(out, "missing: "+want[j])
			j++
		default:
			i, j = i+1, j+1
		}
	}
	return out
}

// copyConfig copies a config dir as the recorder does.
func copyConfig(t *testing.T, src, dst string) {
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel != "." && exitCopySkip.MatchString(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		case !d.Type().IsRegular():
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		o, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(o, f); err != nil {
			o.Close()
			return err
		}
		return o.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
}

// listenLocal points the copy's HTTP server at a free local port.
func listenLocal(t *testing.T, dir string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	sd := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(sd, "http"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}

// exitLogs collects WARNING+ lines as "LEVEL message".
type exitLogs struct {
	mu    sync.Mutex
	lines []string
}

func (l *exitLogs) Enabled(_ context.Context, lv slog.Level) bool { return lv >= slog.LevelWarn }
func (l *exitLogs) Handle(_ context.Context, r slog.Record) error {
	lv := "WARNING"
	if r.Level >= slog.LevelError {
		lv = "ERROR"
	}
	l.mu.Lock()
	l.lines = append(l.lines, lv+" "+r.Message)
	l.mu.Unlock()
	return nil
}
func (l *exitLogs) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *exitLogs) WithGroup(string) slog.Handler      { return l }

func (l *exitLogs) take(dir string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.lines))
	for i, s := range l.lines {
		out[i] = strings.ReplaceAll(s, dir, "<config>")
	}
	return out
}
