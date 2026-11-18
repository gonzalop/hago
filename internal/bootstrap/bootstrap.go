// Package bootstrap brings an instance up from a config dir and down again
// (homeassistant.bootstrap, reduced to what hago has so far).
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/registry"
)

// VersionFile is the config dir's version marker (config.VERSION_FILE).
const VersionFile = ".HA_VERSION"

// Instance is a running hago core.
type Instance struct {
	Hass       *core.Hass
	Config     *coreconfig.Config
	Registries *registry.Registries
	Entities   *entity.Manager
	// InstanceID is the core.uuid instance id.
	InstanceID string
	// HTTP is the HTTP server (nil unless Options.HTTP) and HTTPConfig its
	// config store.
	HTTP       *httpapi.Server
	HTTPConfig *httpapi.ConfigStore
}

// Options configure Start.
type Options struct {
	ConfigDir string
	Log       *slog.Logger
	// Setup runs after the registries, core config and restore state are
	// loaded and before the instance starts: components and their
	// platforms are set up here.
	Setup func(*Instance) error
	// HTTP binds the HTTP server before Setup (so components can register
	// views) and serves once the instance has started.
	HTTP bool
}

// Start loads the config dir and starts the instance. The config dir is
// created if missing.
func Start(o Options) (*Instance, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if err := os.MkdirAll(o.ConfigDir, 0o755); err != nil {
		return nil, err
	}
	h := core.New(core.Options{ConfigDir: o.ConfigDir, Log: o.Log})
	reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion})
	if err := reg.Load(); err != nil {
		return nil, err
	}
	cfg := coreconfig.New(h, coreconfig.Options{Issues: reg.Issues})
	if err := cfg.Load(); err != nil {
		return nil, err
	}
	cfg.RaiseIssues()
	id, err := coreconfig.InstanceID(h)
	if err != nil {
		return nil, err
	}
	m := entity.NewManager(h, reg, entity.Options{Log: o.Log})
	if err := m.LoadRestoreState(false); err != nil {
		return nil, err
	}
	// Only stamp the dir once hago has shown it can read it.
	if err := upgradeVersionFile(h); err != nil {
		return nil, err
	}
	in := &Instance{Hass: h, Config: cfg, Registries: reg, Entities: m, InstanceID: id}
	if o.HTTP {
		srv, store, err := httpapi.Setup(h, httpapi.Options{Log: o.Log, Issues: reg.Issues, Config: cfg})
		if err != nil {
			return nil, err
		}
		in.HTTP, in.HTTPConfig = srv, store
	}
	if o.Setup != nil {
		if err := o.Setup(in); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
	}
	h.Start()
	if in.HTTP != nil {
		in.HTTP.Start()
	}
	return in, nil
}

// Stop runs the shutdown stages; storage is flushed at final write.
func (in *Instance) Stop(ctx context.Context) { in.Hass.Stop(ctx) }

// upgradeVersionFile is config.process_ha_config_upgrade without the
// pre-0.92 migrations: it records the pinned release in .HA_VERSION.
func upgradeVersionFile(h *core.Hass) error {
	path := filepath.Join(h.ConfigDir, VersionFile)
	prev := "0.7.7"
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		prev, _, _ = strings.Cut(string(b), "\n")
		prev = strings.TrimSpace(prev)
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if prev == compat.HAVersion {
		return nil
	}
	h.Log.Info(fmt.Sprintf("Upgrading configuration directory from %s to %s", prev, compat.HAVersion))
	return os.WriteFile(path, []byte(compat.HAVersion), 0o644)
}
