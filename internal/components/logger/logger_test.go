package logger

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

func setup(t *testing.T, o Options) (*core.Hass, *auth.Manager, *Logger) {
	t.Helper()
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	cfg := coreconfig.New(h, coreconfig.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: httpapi.NewServer(h, conf, httpapi.Options{}), Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	o.Auth, o.WS = am, ws
	l := Setup(h, cfg, o)
	h.Start()
	return h, am, l
}

func TestServices(t *testing.T) {
	level := new(slog.LevelVar)
	h, am, l := setup(t, Options{Level: level})
	if _, err := am.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil); err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("User", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(service string, data *pyval.Dict, ctx *core.Context) error {
		_, err := h.Services.Call(context.Background(), Domain, service, data, core.CallOptions{Blocking: true, Context: ctx})
		return err
	}

	if err := call("set_level", pyval.DictOf("homeassistant.components", "Debug"), nil); err != nil {
		t.Fatal(err)
	}
	if err := call("set_default_level", pyval.DictOf("level", "warning"), nil); err != nil {
		t.Fatal(err)
	}
	if got := l.effective("homeassistant.components.light"); got != 10 {
		t.Errorf("light level %d, want 10 (DEBUG from its parent)", got)
	}
	if got := l.effective("other"); got != 30 {
		t.Errorf("other level %d, want 30 (WARNING from the root)", got)
	}
	if level.Level() != slog.LevelWarn {
		t.Errorf("log level %v, want WARN", level.Level())
	}
	if err := call("set_default_level", pyval.DictOf("level", "loud"), nil); err == nil {
		t.Error("set_default_level accepted level loud")
	}
	var unauth *core.Unauthorized
	if err := call("set_level", pyval.DictOf("x", "info"), core.NewContext(user.ID, "")); !errors.As(err, &unauth) {
		t.Errorf("non-admin set_level: %v, want Unauthorized", err)
	}
}

// The logger: YAML sets the default level, the per-logger levels (a
// NOTSET one counts as CRITICAL, as async_get_levels makes it) and the
// filters, and raises renamed_loggers for the old httpx names.
func TestYAML(t *testing.T) {
	conf, err := ConfigSchema(pyval.DictOf(Domain, pyval.DictOf(
		"default", "warning",
		"logs", pyval.DictOf("a.b", "debug", "c", "notset", "httpx", "info"),
		"filters", pyval.DictOf("httpcore.x", pyval.NewList("^drop")))))
	if err != nil {
		t.Fatal(err)
	}
	level := new(slog.LevelVar)
	var got map[string][]*pyre.Regexp
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	_, _, l := setup(t, Options{Level: level, YAML: conf.(*pyval.Dict), Issues: reg.Issues,
		SetFilters: func(f map[string][]*pyre.Regexp) { got = f }})
	if l.effective("a.b.c") != 10 || l.effective("c") != 50 || l.effective("other") != 30 || level.Level() != slog.LevelWarn {
		t.Errorf("levels a.b.c %d c %d other %d, output %v", l.effective("a.b.c"), l.effective("c"), l.effective("other"), level.Level())
	}
	if len(got["httpcore.x"]) != 1 || len(got) != 1 {
		t.Errorf("filters %v", got)
	}
	i := reg.Issues.Get(Domain, "renamed_loggers")
	if i == nil || pyval.Repr(i.TranslationPlaceholders) != "{'loggers': '- `httpcore.x` → `httpcore2.x`\\n- `httpx` → `httpx2`'}" {
		t.Fatalf("issue %+v", i)
	}
}
