package rest

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// ServiceReload is rest.reload.
const ServiceReload = "reload"

// Options configures Setup.
type Options struct {
	Entities  *entity.Manager
	Templates *template.Env
	Config    *config.Config
	Load      func() (*config.Config, error)
	Log       *slog.Logger
	Offline   bool
}

var componentSetup = map[string]func(*entity.Manager) *entity.Component{
	sensor.Domain:       sensor.Setup,
	binarysensor.Domain: binarysensor.Setup,
	switchcomp.Domain:   switchcomp.Setup,
	notify.Domain:       notify.Setup,
}

type trackedEntity struct {
	plat *entity.Platform
	ent  entity.Entity
}

type switchPoll struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Integration owns the running REST coordinators, entities, and notify services.
type Integration struct {
	o          Options
	ctx        context.Context
	cancel     context.CancelFunc
	Components []string

	reloadMu       sync.Mutex
	mu             sync.Mutex
	coordinators   []*Coordinator
	entities       []trackedEntity
	switchPollers  []switchPoll
	notifyServices []string
}

// Setup initializes the rest integration (top-level rest: section and
// rest.reload service).
func Setup(ctx context.Context, o Options) (*Integration, error) {
	if o.Templates == nil {
		if o.Entities != nil && o.Entities.Hass() != nil {
			o.Templates = template.NewHassEnv(&template.Hass{States: o.Entities.Hass().States})
		} else {
			o.Templates = template.NewHAEnv()
		}
	}
	if o.Log == nil && o.Entities != nil && o.Entities.Hass() != nil {
		o.Log = o.Entities.Hass().Log
	}
	runCtx, cancel := context.WithCancel(context.Background())
	in := &Integration{
		o:      o,
		ctx:    runCtx,
		cancel: cancel,
	}
	if o.Entities != nil && o.Entities.Hass() != nil {
		reloadSchema := schema.NewDict(schema.PreventExtra)
		o.Entities.Hass().Services.Register(Domain, ServiceReload, &core.Service{
			Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
				v, err := reloadSchema.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(sctx context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
				in.Reload(sctx)
				return nil, nil
			},
		})
	}
	if HasConfig(o.Config) {
		if err := in.setupTopLevel(ctx, o.Config); err != nil {
			in.Stop()
			return nil, err
		}
	}
	return in, nil
}

// Stop cancels all background polling goroutines.
func (in *Integration) Stop() {
	in.cancel()
	in.mu.Lock()
	coords := in.coordinators
	pollers := in.switchPollers
	in.coordinators = nil
	in.switchPollers = nil
	in.mu.Unlock()
	for _, c := range coords {
		c.stop()
	}
	for _, p := range pollers {
		p.cancel()
		<-p.done
	}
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

func (in *Integration) setupTopLevel(ctx context.Context, cfg *config.Config) error {
	raw, err := Check(in.o.Templates, cfg)
	if err != nil {
		if in.o.Log != nil {
			in.o.Log.Error(cfg.SchemaError(err, Domain, ""))
		}
		return nil
	}
	list, ok := raw.(*pyval.List)
	if !ok {
		return nil
	}
	for _, item := range list.Items {
		conf, ok := item.(*pyval.Dict)
		if !ok {
			continue
		}
		restData := NewData(dataConfigFromDict(conf))
		interval := scanIntervalFromDict(conf)
		coord := newCoordinator(restData, interval, in.o.Templates, in.o.Log, in.o.Offline)
		if !in.o.Offline {
			_ = coord.Refresh(ctx)
		}
		in.mu.Lock()
		in.coordinators = append(in.coordinators, coord)
		in.mu.Unlock()

		if sv, ok := conf.GetStr(sensor.Domain); ok {
			if sl, ok := sv.(*pyval.List); ok && len(sl.Items) > 0 {
				plat := in.platform(sensor.Domain)
				var ents []entity.Entity
				for _, sc := range sl.Items {
					sd, ok := sc.(*pyval.Dict)
					if !ok {
						continue
					}
					ents = append(ents, newSensor(coord, restData, sd, in.o.Templates, in.o.Log, in.o.Offline))
				}
				if len(ents) > 0 {
					if err := plat.AddEntities(ctx, ents, false, nil); err != nil {
						return err
					}
					in.recordEntities(plat, ents)
				}
			}
		}
		if bv, ok := conf.GetStr(binarysensor.Domain); ok {
			if bl, ok := bv.(*pyval.List); ok && len(bl.Items) > 0 {
				plat := in.platform(binarysensor.Domain)
				var ents []entity.Entity
				for _, bc := range bl.Items {
					bd, ok := bc.(*pyval.Dict)
					if !ok {
						continue
					}
					ents = append(ents, newBinarySensor(coord, restData, bd, in.o.Templates, in.o.Log, in.o.Offline))
				}
				if len(ents) > 0 {
					if err := plat.AddEntities(ctx, ents, false, nil); err != nil {
						return err
					}
					in.recordEntities(plat, ents)
				}
			}
		}
		coord.start(in.ctx)
	}
	return nil
}

// AddPlatform adds a validated YAML platform entry (sensor, binary_sensor,
// switch, or notify with platform: rest).
func (in *Integration) AddPlatform(ctx context.Context, domain string, conf *pyval.Dict) error {
	switch domain {
	case sensor.Domain:
		restData := NewData(dataConfigFromDict(conf))
		coord := newCoordinator(restData, scanIntervalFromDict(conf), in.o.Templates, in.o.Log, in.o.Offline)
		if !in.o.Offline {
			_ = coord.Refresh(ctx)
		}
		in.mu.Lock()
		in.coordinators = append(in.coordinators, coord)
		in.mu.Unlock()
		plat := in.platform(sensor.Domain)
		ent := newSensor(coord, restData, conf, in.o.Templates, in.o.Log, in.o.Offline)
		if err := plat.AddEntities(ctx, []entity.Entity{ent}, false, nil); err != nil {
			return err
		}
		in.recordEntities(plat, []entity.Entity{ent})
		coord.start(in.ctx)
		return nil

	case binarysensor.Domain:
		restData := NewData(dataConfigFromDict(conf))
		coord := newCoordinator(restData, scanIntervalFromDict(conf), in.o.Templates, in.o.Log, in.o.Offline)
		if !in.o.Offline {
			_ = coord.Refresh(ctx)
		}
		in.mu.Lock()
		in.coordinators = append(in.coordinators, coord)
		in.mu.Unlock()
		plat := in.platform(binarysensor.Domain)
		ent := newBinarySensor(coord, restData, conf, in.o.Templates, in.o.Log, in.o.Offline)
		if err := plat.AddEntities(ctx, []entity.Entity{ent}, false, nil); err != nil {
			return err
		}
		in.recordEntities(plat, []entity.Entity{ent})
		coord.start(in.ctx)
		return nil

	case switchcomp.Domain:
		sw := newSwitch(conf, in.o.Templates, in.o.Log, in.o.Offline)
		plat := in.platform(switchcomp.Domain)
		if err := plat.AddEntities(ctx, []entity.Entity{sw}, false, nil); err != nil {
			return err
		}
		in.recordEntities(plat, []entity.Entity{sw})
		if !in.o.Offline {
			_ = sw.Update(ctx)
			interval := scanIntervalFromDict(conf)
			pctx, pcancel := context.WithCancel(in.ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				t := time.NewTicker(interval)
				defer t.Stop()
				for {
					select {
					case <-pctx.Done():
						return
					case <-t.C:
						_ = sw.Update(pctx)
					}
				}
			}()
			in.mu.Lock()
			in.switchPollers = append(in.switchPollers, switchPoll{cancel: pcancel, done: done})
			in.mu.Unlock()
		}
		return nil

	case notify.Domain:
		_ = in.platform(notify.Domain)
		svcName := registerRestNotify(in.o.Entities.Hass(), in.o.Templates, conf, in.o.Offline)
		in.mu.Lock()
		in.notifyServices = append(in.notifyServices, svcName)
		in.mu.Unlock()
		return nil
	}
	return nil
}

func (in *Integration) recordEntities(plat *entity.Platform, ents []entity.Entity) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, e := range ents {
		in.entities = append(in.entities, trackedEntity{plat: plat, ent: e})
	}
}

// Reload reloads rest: and platform: rest entries from configuration.yaml.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		if in.o.Log != nil {
			in.o.Log.Error("Failed to reload rest configuration", "error", err)
		}
		return
	}
	in.mu.Lock()
	coords := in.coordinators
	ents := in.entities
	pollers := in.switchPollers
	notifies := in.notifyServices
	in.coordinators = nil
	in.entities = nil
	in.switchPollers = nil
	in.notifyServices = nil
	in.mu.Unlock()

	for _, c := range coords {
		c.stop()
	}
	for _, p := range pollers {
		p.cancel()
		<-p.done
	}
	for _, te := range ents {
		if id := te.ent.EntityBase().EntityID(); id != "" {
			te.plat.RemoveEntity(ctx, id)
		}
	}
	if in.o.Entities != nil && in.o.Entities.Hass() != nil {
		for _, svc := range notifies {
			in.o.Entities.Hass().Services.Remove(notify.Domain, svc)
		}
	}

	if HasConfig(cfg) {
		_ = in.setupTopLevel(ctx, cfg)
	}
	for _, dom := range []string{sensor.Domain, binarysensor.Domain, switchcomp.Domain, notify.Domain} {
		for _, it := range cfg.PerPlatform(dom) {
			v, err := schema.PlatformSchemaBase.Validate(it.Config)
			if err != nil {
				continue
			}
			d := v.(*pyval.Dict)
			p, _ := d.GetStr("platform")
			if p != Domain {
				continue
			}
			pv, err := ValidatePlatform(in.o.Templates, dom, d)
			if err != nil {
				if in.o.Log != nil {
					in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, dom, ""))
				}
				continue
			}
			_ = in.AddPlatform(ctx, dom, pv)
		}
	}
}
