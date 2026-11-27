package httpws

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestHTTPConfigConfigure(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientID := "http://test"
	rt, err := am.CreateRefreshToken(admin, auth.RefreshTokenCreate{ClientID: &clientID})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := am.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatal(err)
	}

	store, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{}, 4)
	store.SetRestart(func() { restarted <- struct{}{} })
	waitRestart := func() {
		t.Helper()
		select {
		case <-restarted:
		case <-time.After(2 * time.Second):
			t.Fatal("expected restart callback")
		}
	}

	srv := httpapi.NewServer(h, &httpapi.ServerConfig{ServerHost: []string{"127.0.0.1"}, ServerPort: 8123}, httpapi.Options{Auth: am.HTTPAuth()})
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: srv, Log: h.Log})
	if err != nil {
		t.Fatal(err)
	}
	Register(ws, store, srv, h)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ctx := context.Background()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()

	readMsg := func() map[string]any {
		t.Helper()
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	send := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}

	_ = readMsg()
	send(map[string]any{"type": "auth", "access_token": tok})
	if got := readMsg(); got["type"] != "auth_ok" {
		t.Fatalf("auth = %v", got)
	}

	// Rejected before HA is running.
	send(map[string]any{"id": 1, "type": "http/config/configure", "config": nil})
	res := readMsg()
	if res["success"] != false || res["error"].(map[string]any)["code"] != errNotRunning {
		t.Fatalf("not_running: got %v", res)
	}

	h.Start()
	h.BlockTillDone()

	// Rejected when use_x_forwarded_for is true without trusted_proxies.
	send(map[string]any{
		"id": 2, "type": "http/config/configure",
		"config": map[string]any{"use_x_forwarded_for": true},
	})
	res = readMsg()
	if res["success"] != false {
		t.Fatalf("expected validation error for missing trusted_proxies, got %v", res)
	}

	// Rejected when hosts overlap wildcard + concrete IP.
	send(map[string]any{
		"id": 3, "type": "http/config/configure",
		"config": map[string]any{
			"server_host": []string{"0.0.0.0", "127.0.0.1"},
			"server_port": 8123,
		},
	})
	res = readMsg()
	if res["success"] != false || res["error"].(map[string]any)["code"] != errBindFailed {
		t.Fatalf("bind_failed: got %v", res)
	}

	// Valid change on same port stages pending and triggers restart.
	send(map[string]any{
		"id": 4, "type": "http/config/configure",
		"config": map[string]any{
			"server_host":         []string{"127.0.0.1"},
			"server_port":         8123,
			"use_x_forwarded_for": true,
			"trusted_proxies":     []string{"127.0.0.1/32"},
		},
	})
	res = readMsg()
	if res["success"] != true || res["result"].(map[string]any)["restart"] != true {
		t.Fatalf("configure valid: res=%v", res)
	}
	waitRestart()

	// Repeating the same config does not trigger another restart.
	send(map[string]any{
		"id": 5, "type": "http/config/configure",
		"config": map[string]any{
			"server_host":         []string{"127.0.0.1"},
			"server_port":         8123,
			"use_x_forwarded_for": true,
			"trusted_proxies":     []string{"127.0.0.1/32"},
		},
	})
	res = readMsg()
	if res["success"] != true || res["result"].(map[string]any)["restart"] != false || len(restarted) != 0 {
		t.Fatalf("configure repeat: res=%v pending_restarts=%d", res, len(restarted))
	}

	// Clearing pending with config: null triggers restart.
	send(map[string]any{"id": 6, "type": "http/config/configure", "config": nil})
	res = readMsg()
	if res["success"] != true || res["result"].(map[string]any)["restart"] != true {
		t.Fatalf("configure clear: res=%v", res)
	}
	waitRestart()
}
