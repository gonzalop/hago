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
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestServices(t *testing.T) {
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
	level := new(slog.LevelVar)
	l := Setup(h, cfg, Options{Auth: am, WS: ws, Level: level})
	h.Start()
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
