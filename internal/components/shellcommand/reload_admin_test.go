package shellcommand

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestReloadRequiresAdmin(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("User", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Setup(Options{Hass: h, Auth: am, Log: log}); err != nil {
		t.Fatal(err)
	}

	userCtx := core.NewContext(user.ID, "")
	if _, err := h.Services.Call(context.Background(), Domain, ServiceReload, pyval.NewDict(),
		core.CallOptions{Blocking: true, Context: userCtx}); err == nil {
		t.Fatal("expected non-admin shell_command.reload to fail")
	}

	adminCtx := core.NewContext(admin.ID, "")
	if _, err := h.Services.Call(context.Background(), Domain, ServiceReload, pyval.NewDict(),
		core.CallOptions{Blocking: true, Context: adminCtx}); err != nil {
		t.Fatalf("expected admin shell_command.reload to succeed, got %v", err)
	}
}
