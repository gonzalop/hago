package logger

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestLoggerWSLevelsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	setupEnv := func() (*core.Hass, *coreconfig.Config, *auth.Manager, *wsapi.API, *Logger) {
		h := core.New(core.Options{ConfigDir: dir, Log: log})
		am, err := auth.New(h, auth.Options{})
		if err != nil {
			t.Fatal(err)
		}
		cs, err := httpapi.LoadConfigStore(h)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := httpapi.ParseServerConfig(cs.Default())
		if err != nil {
			t.Fatal(err)
		}
		cfg := coreconfig.New(h, coreconfig.Options{})
		ws, err := wsapi.Setup(h, wsapi.Options{
			Auth:   am,
			HTTP:   httpapi.NewServer(h, sc, httpapi.Options{}),
			Config: cfg,
			Log:    log,
		})
		if err != nil {
			t.Fatal(err)
		}
		lg := Setup(h, cfg, Options{Auth: am, WS: ws})
		return h, cfg, am, ws, lg
	}

	_, _, am, ws, lg := setupEnv()
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("User", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}

	call := func(u *auth.User, msg *pyval.Dict) *pyval.Dict {
		t.Helper()
		ch := make(chan *pyval.Dict, 4)
		conn := ws.LocalConn(u, func(b []byte) {
			if v, err := pyval.FromJSON(b); err == nil {
				if d, ok := v.(*pyval.Dict); ok {
					ch <- d
				}
			}
		})
		defer conn.CancelSubscriptions()
		wantID, _ := msg.GetStr("id")
		conn.Handle(msg)
		select {
		case d := <-ch:
			if id, _ := d.GetStr("id"); id == wantID {
				return d
			}
			t.Fatalf("unexpected msg id: %v", d)
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout waiting for id=%v", wantID)
		}
		return nil
	}

	// Non-admin rejected.
	res := call(user, pyval.DictOf("id", int64(1), "type", "logger/log_level", "module", "foo.bar", "level", "DEBUG", "persistence", "none"))
	if ok, _ := res.GetStr("success"); ok != false {
		t.Fatalf("expected non-admin log_level to fail, got %v", res)
	}

	// Module log level (permanent).
	res = call(admin, pyval.DictOf("id", int64(2), "type", "logger/log_level", "module", "foo.bar", "level", "DEBUG", "persistence", "permanent"))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("logger/log_level failed: %v", res)
	}
	if got := lg.effective("foo.bar"); got != 10 {
		t.Fatalf("foo.bar effective = %d, want 10 (DEBUG)", got)
	}

	// Integration log level (once) + unknown integration error.
	res = call(admin, pyval.DictOf("id", int64(3), "type", "logger/integration_log_level", "integration", "no_such_domain_xyz", "level", "DEBUG", "persistence", "none"))
	if ok, _ := res.GetStr("success"); ok != false {
		t.Fatalf("expected unknown integration to fail, got %v", res)
	}
	res = call(admin, pyval.DictOf("id", int64(4), "type", "logger/integration_log_level", "integration", "sun", "level", "DEBUG", "persistence", "once"))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("logger/integration_log_level(sun) failed: %v", res)
	}
	if got := lg.effective("homeassistant.components.sun"); got != 10 {
		t.Fatalf("sun effective = %d, want 10 (DEBUG)", got)
	}

	// Restart: both permanent (foo.bar) and once (sun) apply on first reload.
	_, _, _, _, lg2 := setupEnv()
	if got := lg2.effective("foo.bar"); got != 10 {
		t.Fatalf("reloaded foo.bar = %d, want 10", got)
	}
	if got := lg2.effective("homeassistant.components.sun"); got != 10 {
		t.Fatalf("reloaded once sun = %d, want 10", got)
	}

	// Second restart: permanent (foo.bar) still applies, once (sun) was cleared.
	_, _, _, _, lg3 := setupEnv()
	if got := lg3.effective("foo.bar"); got != 10 {
		t.Fatalf("second reload foo.bar = %d, want 10", got)
	}
	if got := lg3.effective("homeassistant.components.sun"); got != levelInfo {
		t.Fatalf("second reload sun = %d, want %d (INFO)", got, levelInfo)
	}
}

func TestLoggerLogInfoUnloadedDomainNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	cfg := coreconfig.New(h, coreconfig.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{
		Auth:   am,
		HTTP:   httpapi.NewServer(h, sc, httpapi.Options{}),
		Config: cfg,
		Log:    log,
	})
	if err != nil {
		t.Fatal(err)
	}
	Setup(h, cfg, Options{Auth: am, WS: ws})

	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}

	call := func(u *auth.User, msg *pyval.Dict) *pyval.Dict {
		t.Helper()
		ch := make(chan *pyval.Dict, 4)
		conn := ws.LocalConn(u, func(b []byte) {
			if v, err := pyval.FromJSON(b); err == nil {
				if d, ok := v.(*pyval.Dict); ok {
					ch <- d
				}
			}
		})
		defer conn.CancelSubscriptions()
		conn.Handle(msg)
		select {
		case d := <-ch:
			return d
		case <-time.After(2 * time.Second):
			t.Fatalf("timeout/deadlock waiting for %v", msg)
			return nil
		}
	}

	// Set log level for an unloaded metadata domain ("sun"), then call logger/log_info.
	resp := call(admin, pyval.DictOf(
		"id", int64(1),
		"type", "logger/integration_log_level",
		"integration", "sun",
		"level", "DEBUG",
		"persistence", "once",
	))
	if ok, _ := resp.GetStr("success"); ok != true {
		t.Fatalf("integration_log_level failed: %v", resp)
	}

	info := call(admin, pyval.DictOf("id", int64(2), "type", "logger/log_info"))
	if ok, _ := info.GetStr("success"); ok != true {
		t.Fatalf("logger/log_info failed: %v", info)
	}
}
