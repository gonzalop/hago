package logger

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/systemlog"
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
	if level.Level() != slog.LevelDebug {
		t.Errorf("log level %v, want DEBUG (lowest override)", level.Level())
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
	if l.effective("a.b.c") != 10 || l.effective("c") != 50 || l.effective("other") != 30 || level.Level() != slog.LevelDebug {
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

func TestPerLoggerLevelFiltering(t *testing.T) {
	conf, err := ConfigSchema(pyval.DictOf(Domain, pyval.DictOf(
		"default", "warning",
		"logs", pyval.DictOf(
			"homeassistant.components.mqtt", "debug",
			"homeassistant.components.noisy", "error",
		),
	)))
	if err != nil {
		t.Fatal(err)
	}
	level := new(slog.LevelVar)
	h, _, l := setup(t, Options{Level: level, YAML: conf.(*pyval.Dict)})

	var buf bytes.Buffer
	store := systemlog.NewStore()
	store.SetLevelPolicy(l)
	log := slog.New(systemlog.NewHandler(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: level}), store))

	// Default WARNING drops INFO, keeps WARN.
	log.Info("default-info-drop")
	log.Warn("default-warn-keep")

	// Per-logger DEBUG override emits DEBUG for exact logger and its child (via With and inline).
	log.With("logger", "homeassistant.components.mqtt").Debug("mqtt-debug-keep")
	log.Debug("mqtt-child-debug-keep", "logger", "homeassistant.components.mqtt.client")
	log.With("component", "mqtt").Debug("mqtt-component-debug-keep")

	// Per-logger ERROR override suppresses WARN, keeps ERROR.
	log.With("logger", "homeassistant.components.noisy").Warn("noisy-warn-drop")
	log.With("logger", "homeassistant.components.noisy").Error("noisy-error-keep")

	out := buf.String()
	for _, want := range []string{"default-warn-keep", "mqtt-debug-keep", "mqtt-child-debug-keep", "mqtt-component-debug-keep", "noisy-error-keep"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in log output:\n%s", want, out)
		}
	}
	for _, drop := range []string{"default-info-drop", "noisy-warn-drop"} {
		if strings.Contains(out, drop) {
			t.Errorf("did not expect %q in log output:\n%s", drop, out)
		}
	}

	// Dynamic logger.set_level takes effect immediately.
	if _, err := h.Services.Call(context.Background(), Domain, "set_level",
		pyval.DictOf("homeassistant.components.noisy", "info"),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	log.With("logger", "homeassistant.components.noisy").Info("noisy-info-after-set-level")
	if !strings.Contains(buf.String(), "noisy-info-after-set-level") {
		t.Errorf("expected dynamic set_level to allow info, got:\n%s", buf.String())
	}

	// Inner handler's own Enabled threshold is always respected (e.g. a WARN-only sink).
	var warnOnly bytes.Buffer
	warnLog := slog.New(systemlog.NewHandler(slog.NewTextHandler(&warnOnly, &slog.HandlerOptions{Level: slog.LevelWarn}), store))
	warnLog.With("logger", "homeassistant.components.mqtt").Debug("mqtt-debug-blocked-by-sink")
	warnLog.With("logger", "homeassistant.components.mqtt").Info("mqtt-info-blocked-by-sink")
	warnLog.With("logger", "homeassistant.components.mqtt").Warn("mqtt-warn-allowed-by-sink")
	if strings.Contains(warnOnly.String(), "blocked-by-sink") || !strings.Contains(warnOnly.String(), "mqtt-warn-allowed-by-sink") {
		t.Errorf("warn-only sink got unexpected output:\n%s", warnOnly.String())
	}
}
