package systemlog

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestSubscribeRawLog(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	hlog := slog.New(NewHandler(slog.NewTextHandler(io.Discard, nil), store))
	h := core.New(core.Options{ConfigDir: dir, Log: hlog})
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
	ws, err := wsapi.Setup(h, wsapi.Options{
		Auth:   am,
		HTTP:   httpapi.NewServer(h, sc, httpapi.Options{}),
		Config: coreconfig.New(h, coreconfig.Options{}),
		Log:    hlog,
	})
	if err != nil {
		t.Fatal(err)
	}
	Setup(h, store, ws, nil)

	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Emit a backlog line before subscribing.
	hlog.Info("backlog sun line", "logger", "homeassistant.components.sun")
	hlog.Info("backlog other line", "logger", "homeassistant.components.mqtt")

	ch := make(chan *pyval.Dict, 16)
	conn := ws.LocalConn(admin, func(b []byte) {
		if v, err := pyval.FromJSON(b); err == nil {
			if d, ok := v.(*pyval.Dict); ok {
				ch <- d
			}
		}
	})
	defer conn.CancelSubscriptions()

	// Subscribe filtered to "sun".
	conn.Handle(pyval.DictOf("id", int64(1), "type", "system_log/subscribe_raw", "integration", "sun"))

	var gotResult, gotBacklog bool
	deadline := time.After(3 * time.Second)
	for !(gotResult && gotBacklog) {
		select {
		case msg := <-ch:
			typ, _ := msg.GetStr("type")
			switch typ {
			case "result":
				if ok, _ := msg.GetStr("success"); ok != true {
					t.Fatalf("subscribe_raw failed: %v", msg)
				}
				gotResult = true
			case "event":
				ev, _ := msg.GetStr("event")
				lines := ev.(*pyval.List)
				if len(lines.Items) != 1 || !strings.Contains(lines.Items[0].(string), "backlog sun line") {
					t.Fatalf("unexpected filtered backlog: %v", lines)
				}
				gotBacklog = true
			}
		case <-deadline:
			t.Fatal("timeout waiting for subscribe_raw result and backlog")
		}
	}

	// Live log from unrelated integration should be filtered out; sun should arrive.
	hlog.Warn("live mqtt ignored", "logger", "homeassistant.components.mqtt")
	hlog.Warn("live sun line", "logger", "homeassistant.components.sun")

	select {
	case msg := <-ch:
		ev, _ := msg.GetStr("event")
		lines := ev.(*pyval.List)
		if len(lines.Items) != 1 || !strings.Contains(lines.Items[0].(string), "live sun line") {
			t.Fatalf("unexpected live event: %v", lines)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for live sun log event")
	}

	// Unknown integration returns not_found.
	conn.Handle(pyval.DictOf("id", int64(2), "type", "system_log/subscribe_raw", "integration", "no_such_domain_xyz"))
	select {
	case msg := <-ch:
		if ok, _ := msg.GetStr("success"); ok != false {
			t.Fatalf("expected not_found error, got %v", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for not_found response")
	}
}
