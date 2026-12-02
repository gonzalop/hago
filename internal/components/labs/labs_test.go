package labs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestLabsUpdateCreateBackup(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	cfg := coreconfig.New(h, coreconfig.Options{})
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
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: srv, Log: h.Log})
	if err != nil {
		t.Fatal(err)
	}

	l, err := Setup(h, cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.order) == 0 {
		l.features["demo.feat"] = &feature{domain: "demo", key: "feat", urls: pyval.NewDict()}
		l.order = []string{"demo.feat"}
	}
	f := l.features[l.order[0]]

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

	_ = readMsg() // auth_required
	send(map[string]any{"type": "auth", "access_token": tok})
	if got := readMsg(); got["type"] != "auth_ok" {
		t.Fatalf("auth = %v", got)
	}

	// Backup error aborts enabling the feature.
	backups := 0
	backupErr := errors.New("disk full")
	l.SetCreateBackup(func(context.Context) error {
		backups++
		return backupErr
	})
	send(map[string]any{
		"id": 1, "type": "labs/update",
		"domain": f.domain, "preview_feature": f.key,
		"enabled": true, "create_backup": true,
	})
	res := readMsg()
	if res["success"] != false {
		t.Fatalf("expected failure when backup fails, got %v", res)
	}
	if backups != 1 || l.Enabled(f.domain, f.key) {
		t.Fatalf("backups=%d enabled=%v, want 1 and false", backups, l.Enabled(f.domain, f.key))
	}

	// Backup succeeds -> feature is enabled.
	backupErr = nil
	send(map[string]any{
		"id": 2, "type": "labs/update",
		"domain": f.domain, "preview_feature": f.key,
		"enabled": true, "create_backup": true,
	})
	res = readMsg()
	if res["success"] != true {
		t.Fatalf("expected success, got %v", res)
	}
	if backups != 2 || !l.Enabled(f.domain, f.key) {
		t.Fatalf("backups=%d enabled=%v, want 2 and true", backups, l.Enabled(f.domain, f.key))
	}

	// Disabling with create_backup: true does not trigger a backup.
	send(map[string]any{
		"id": 3, "type": "labs/update",
		"domain": f.domain, "preview_feature": f.key,
		"enabled": false, "create_backup": true,
	})
	res = readMsg()
	if res["success"] != true {
		t.Fatalf("expected success, got %v", res)
	}
	if backups != 2 || l.Enabled(f.domain, f.key) {
		t.Fatalf("backups=%d enabled=%v, want 2 and false", backups, l.Enabled(f.domain, f.key))
	}

	// Re-enabling the same feature must not duplicate entries in persisted storeData.
	send(map[string]any{
		"id": 4, "type": "labs/update",
		"domain": f.domain, "preview_feature": f.key,
		"enabled": true,
	})
	res = readMsg()
	if res["success"] != true {
		t.Fatalf("expected re-enable success, got %v", res)
	}
	if got, _ := l.storeData().GetStr("preview_feature_status"); len(got.(*pyval.List).Items) != 1 {
		t.Fatalf("storeData entries = %d, want 1", len(got.(*pyval.List).Items))
	}
}
