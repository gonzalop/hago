package automation

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
)

// automation.reload is an admin service (async_register_admin_service):
// a non-admin user gets Unauthorized, an admin or a call without a user
// reloads.
func TestReloadIsAdmin(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte("automation: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	engine := script.Shared(h)
	engine.SetCV(acv.New(template.NewProductionEnv(h, testConfig{}, m)))
	engine.SetEntities(reg.Entities)
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("User", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(context.Background(), Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load, Auth: am}); err != nil {
		t.Fatal(err)
	}
	reloaded := 0
	h.Bus.Listen(EventAutomationReloaded, func(*core.Event) { reloaded++ }, nil)
	call := func(c *core.Context) error {
		_, err := h.Services.Call(context.Background(), Domain, "reload", nil, core.CallOptions{Blocking: true, Context: c})
		return err
	}

	var unauth *core.Unauthorized
	if err := call(core.NewContext(user.ID, "")); !errors.As(err, &unauth) {
		t.Errorf("non-admin reload: %v, want Unauthorized", err)
	}
	if reloaded != 0 {
		t.Errorf("non-admin reload fired %d automation_reloaded events", reloaded)
	}
	if err := call(core.NewContext(admin.ID, "")); err != nil {
		t.Errorf("admin reload: %v", err)
	}
	if err := call(nil); err != nil {
		t.Errorf("reload without a user: %v", err)
	}
	if reloaded != 2 {
		t.Errorf("%d automation_reloaded events, want 2", reloaded)
	}
}
