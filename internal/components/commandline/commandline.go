package commandline

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

var componentSetup = map[string]func(*entity.Manager) *entity.Component{
	binarysensor.Domain: binarysensor.Setup,
	cover.Domain:        cover.Setup,
	notify.Domain:       notify.Setup,
	sensor.Domain:       sensor.Setup,
	switchcomp.Domain:   switchcomp.Setup,
}

// Options configures Setup.
type Options struct {
	Entities  *entity.Manager
	Auth      *auth.Manager
	Templates *template.Env
	Config    *config.Config
	Load      func() (*config.Config, error)
	Offline   bool
	Log       *slog.Logger
}

type trackedEntity struct {
	plat *entity.Platform
	ent  entity.Entity
}

// Integration manages command_line platforms, entities, and notify services.
type Integration struct {
	o          Options
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	reloadMu   sync.Mutex
	mu         sync.Mutex
	Components []string
	tracked    []trackedEntity
	notifySvcs []string
}

// Setup validates command_line: from YAML, loads configured platforms, and
// registers command_line.reload.
func Setup(ctx context.Context, o Options) (*Integration, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ictx, icancel := context.WithCancel(context.Background())
	in := &Integration{
		o:      o,
		ctx:    ictx,
		cancel: icancel,
	}

	if HasConfig(o.Config) {
		items, err := in.parseConfig(o.Config)
		if err != nil {
			icancel()
			return nil, fmt.Errorf("command_line: invalid config: %w", err)
		}
		if err := in.loadEntries(ctx, items); err != nil {
			icancel()
			return nil, err
		}
	}

	if o.Auth != nil {
		o.Auth.RegisterAdminService(Domain, ServiceReload, nil, func(_ *core.ServiceCall) error {
			in.Reload(context.Background())
			return nil
		})
	} else if o.Entities != nil && o.Entities.Hass() != nil {
		o.Entities.Hass().Services.Register(Domain, ServiceReload, &core.Service{
			Handler: func(rctx context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
				in.Reload(rctx)
				return nil, nil
			},
		})
	}
	return in, nil
}

// Stop cancels all background polling goroutines and waits for them to exit.
func (in *Integration) Stop() {
	in.cancel()
	in.wg.Wait()
}

// Reload re-reads configuration.yaml, removes previously loaded command_line
// entities and notify services, and loads the new configuration.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("command_line: reload failed to load config", "error", err)
		return
	}
	var items []*pyval.Dict
	if HasConfig(cfg) {
		items, err = in.parseConfig(cfg)
		if err != nil {
			in.o.Log.Error("command_line: reload invalid config", "error", err)
			return
		}
	}

	in.mu.Lock()
	oldTracked := in.tracked
	in.tracked = nil
	oldNotify := in.notifySvcs
	in.notifySvcs = nil
	in.mu.Unlock()

	for _, te := range oldTracked {
		te.plat.RemoveEntity(ctx, te.ent.EntityBase().EntityID())
	}
	if in.o.Entities != nil && in.o.Entities.Hass() != nil {
		for _, svc := range oldNotify {
			in.o.Entities.Hass().Services.Remove(notify.Domain, svc)
		}
	}

	if len(items) > 0 {
		if err := in.loadEntries(ctx, items); err != nil {
			in.o.Log.Error("command_line: reload failed to load entries", "error", err)
		}
	}
}

func (in *Integration) parseConfig(cfg *config.Config) ([]*pyval.Dict, error) {
	v, err := ConfigSchema(in.o.Templates)(cfg.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	raw, ok := d.GetStr(Domain)
	if !ok || raw == nil {
		return nil, nil
	}
	list, ok := raw.(*pyval.List)
	if !ok {
		return nil, nil
	}
	out := make([]*pyval.Dict, 0, len(list.Items))
	for _, item := range list.Items {
		if m, ok := item.(*pyval.Dict); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (in *Integration) platform(domain string) *entity.Platform {
	c := in.o.Entities.Component(domain)
	in.mu.Lock()
	if c == nil {
		c = componentSetup[domain](in.o.Entities)
		if !slices.Contains(in.Components, domain) {
			in.Components = append(in.Components, domain)
		}
	}
	if full := Domain + "." + domain; !slices.Contains(in.Components, full) {
		in.Components = append(in.Components, full)
	}
	in.mu.Unlock()
	return c.YAMLPlatform(Domain, 0, nil, nil)
}

func (in *Integration) recordEntity(plat *entity.Platform, ent entity.Entity) {
	in.mu.Lock()
	in.tracked = append(in.tracked, trackedEntity{plat: plat, ent: ent})
	in.mu.Unlock()
}

func (in *Integration) loadEntries(ctx context.Context, items []*pyval.Dict) error {
	for _, entry := range items {
		for i := range entry.Len() {
			k, v := entry.At(i)
			domain := pyval.Str(k)
			conf, ok := v.(*pyval.Dict)
			if !ok {
				continue
			}
			switch domain {
			case sensor.Domain:
				plat := in.platform(sensor.Domain)
				ent := newSensor(in.ctx, &in.wg, conf, in.o.Templates, in.o.Log, in.o.Offline)
				if err := plat.AddEntities(ctx, []entity.Entity{ent}, false, nil); err != nil {
					return err
				}
				in.recordEntity(plat, ent)

			case binarysensor.Domain:
				plat := in.platform(binarysensor.Domain)
				ent := newBinarySensor(in.ctx, &in.wg, conf, in.o.Templates, in.o.Log, in.o.Offline)
				if err := plat.AddEntities(ctx, []entity.Entity{ent}, false, nil); err != nil {
					return err
				}
				in.recordEntity(plat, ent)

			case switchcomp.Domain:
				plat := in.platform(switchcomp.Domain)
				ent := newSwitch(in.ctx, &in.wg, conf, in.o.Templates, in.o.Log, in.o.Offline)
				if err := plat.AddEntities(ctx, []entity.Entity{ent}, false, nil); err != nil {
					return err
				}
				in.recordEntity(plat, ent)

			case cover.Domain:
				plat := in.platform(cover.Domain)
				ent := newCover(in.ctx, &in.wg, conf, in.o.Templates, in.o.Log, in.o.Offline)
				if err := plat.AddEntities(ctx, []entity.Entity{ent}, false, nil); err != nil {
					return err
				}
				in.recordEntity(plat, ent)

			case notify.Domain:
				_ = in.platform(notify.Domain)
				svcName := registerNotify(in.o.Entities.Hass(), in.o.Templates, conf, in.o.Log, in.o.Offline)
				in.mu.Lock()
				in.notifySvcs = append(in.notifySvcs, svcName)
				in.mu.Unlock()
			}
		}
	}
	return nil
}
