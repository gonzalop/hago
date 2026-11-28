package tasmota

import (
	"context"
	"log/slog"
	"maps"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

var tasmotaPlatforms = []string{
	binarysensor.Domain,
	cover.Domain,
	fan.Domain,
	light.Domain,
	sensor.Domain,
	switchcomp.Domain,
}

// Options configures the Tasmota integration in bootstrap or tests.
type Options struct {
	Hass          *core.Hass
	MQTT          *mqtt.MQTT
	Registries    *registry.Registries
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

type entryRuntime struct {
	mu        sync.Mutex
	platforms map[string]*entity.Platform
	disc      *discovery
}

// Register wires the Tasmota config flow, discovery, platforms, and
// setup/unload hooks.
func Register(o Options) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries

	var mu sync.Mutex
	runtimes := map[string]*entryRuntime{}

	platformSetup := func(domain string) configentries.PlatformSetup {
		return func(_ context.Context, entry *configentries.Entry, p *entity.Platform) error {
			mu.Lock()
			rt := runtimes[entry.EntryID]
			mu.Unlock()
			if rt != nil {
				rt.mu.Lock()
				rt.platforms[domain] = p
				rt.mu.Unlock()
			}
			return nil
		}
	}

	platforms := make(map[string]configentries.PlatformSetup, len(tasmotaPlatforms))
	for _, dom := range tasmotaPlatforms {
		platforms[dom] = platformSetup(dom)
	}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &tasmotaFlow{
					cf:     cf,
					prefix: DefaultPrefix,
				}
			},
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			if o.MQTT == nil {
				return &core.ConfigEntryNotReady{Msg: "MQTT integration is not available"}
			}
			rt := &entryRuntime{
				platforms: map[string]*entity.Platform{},
			}
			mu.Lock()
			runtimes[entry.EntryID] = rt
			mu.Unlock()

			if err := ce.ForwardSetups(ctx, entry, tasmotaPlatforms); err != nil {
				mu.Lock()
				delete(runtimes, entry.EntryID)
				mu.Unlock()
				return err
			}

			prefix := DefaultPrefix
			if data := entry.Data(); data != nil {
				if v, ok := data.GetStr(ConfDiscoveryPrefix); ok {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						prefix = strings.TrimSuffix(strings.TrimSpace(s), "/#")
					}
				}
			}

			rt.mu.Lock()
			plats := make(map[string]*entity.Platform, len(rt.platforms))
			maps.Copy(plats, rt.platforms)
			rt.mu.Unlock()

			disc := newDiscovery(ctx, o.Hass, o.MQTT, o.Registries, entry, prefix, plats, o.Log)
			if err := disc.start(); err != nil {
				ce.UnloadPlatforms(ctx, entry, tasmotaPlatforms)
				mu.Lock()
				delete(runtimes, entry.EntryID)
				mu.Unlock()
				return &core.ConfigEntryNotReady{Msg: err.Error()}
			}
			rt.mu.Lock()
			rt.disc = disc
			rt.mu.Unlock()
			return nil
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			mu.Lock()
			rt := runtimes[entry.EntryID]
			delete(runtimes, entry.EntryID)
			mu.Unlock()
			if rt != nil {
				rt.mu.Lock()
				disc := rt.disc
				rt.disc = nil
				rt.mu.Unlock()
				if disc != nil {
					disc.stop()
				}
			}
			ce.UnloadPlatforms(ctx, entry, tasmotaPlatforms)
			return nil
		},
		RemoveDevice: func(ctx context.Context, entry *configentries.Entry, deviceID string) (bool, error) {
			if o.Registries == nil || o.Registries.Devices == nil {
				return false, nil
			}
			dev := o.Registries.Devices.Get(deviceID)
			if dev == nil {
				return false, nil
			}
			mu.Lock()
			rt := runtimes[entry.EntryID]
			mu.Unlock()
			if rt != nil {
				rt.mu.Lock()
				disc := rt.disc
				rt.mu.Unlock()
				if disc != nil {
					for _, conn := range dev.Connections {
						if conn[0] == "mac" {
							disc.clearDiscoveryTopic(ctx, conn[1])
						}
					}
				}
			}
			return true, nil
		},
		Platforms: platforms,
	})
}

// --- Config Flow ---

type tasmotaFlow struct {
	cf     *configentries.ConfigFlow
	prefix string
}

func (f *tasmotaFlow) Step(stepID string) flow.StepFunc {
	switch stepID {
	case "user":
		return f.stepUser
	case "mqtt":
		return f.stepMQTT
	case "config":
		return f.stepConfig
	case "confirm":
		return f.stepConfirm
	default:
		return nil
	}
}

func (f *tasmotaFlow) stepMQTT(input *pyval.Dict) (*flow.Result, error) {
	if len(f.cf.InProgress(false, nil)) > 0 || len(f.cf.CurrentEntries(nil)) > 0 {
		dom := "homeassistant"
		return f.cf.Abort("single_instance_allowed", nil, &dom), nil
	}
	uid := Domain
	if _, err := f.cf.SetUniqueID(&uid, false); err != nil {
		return nil, err
	}
	var topic, payload string
	if input != nil {
		if v, ok := input.GetStr("topic"); ok {
			topic, _ = v.(string)
		}
		if v, ok := input.GetStr("payload"); ok {
			switch p := v.(type) {
			case string:
				payload = p
			case []byte:
				payload = string(p)
			}
		}
	}
	if !strings.HasSuffix(topic, "/config") || payload == "" {
		return f.cf.Abort("invalid_discovery_info", nil, nil), nil
	}
	f.prefix = DefaultPrefix
	return f.stepConfirm(nil)
}

func (f *tasmotaFlow) stepUser(_ *pyval.Dict) (*flow.Result, error) {
	if len(f.cf.CurrentEntries(nil)) > 0 {
		dom := "homeassistant"
		return f.cf.Abort("single_instance_allowed", nil, &dom), nil
	}
	return f.stepConfig(nil)
}

func (f *tasmotaFlow) stepConfig(input *pyval.Dict) (*flow.Result, error) {
	errs := pyval.NewDict()
	if input != nil {
		raw, _ := input.GetStr(ConfDiscoveryPrefix)
		prefix, _ := raw.(string)
		prefix = strings.TrimSuffix(strings.TrimSpace(prefix), "/#")
		if !validDiscoveryPrefix(prefix) {
			_ = errs.Set("base", "invalid_discovery_topic")
		} else {
			data := pyval.NewDict()
			_ = data.Set(ConfDiscoveryPrefix, prefix)
			return f.cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: "Tasmota",
				Data:  data,
			})
		}
	}

	s := form.New(
		form.Field{Key: schema.Optional(ConfDiscoveryPrefix).WithDefault(f.prefix), Value: form.Str},
	)
	return f.cf.ShowForm(flow.FormOpts{
		StepID: "config",
		Schema: s,
		Errors: errs,
	}), nil
}

func (f *tasmotaFlow) stepConfirm(input *pyval.Dict) (*flow.Result, error) {
	if input != nil {
		data := pyval.NewDict()
		_ = data.Set(ConfDiscoveryPrefix, f.prefix)
		return f.cf.CreateEntry(configentries.ConfigEntryOpts{
			Title: "Tasmota",
			Data:  data,
		})
	}
	return f.cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
}

func validDiscoveryPrefix(prefix string) bool {
	if prefix == "" {
		return false
	}
	if strings.ContainsAny(prefix, "+#\x00") {
		return false
	}
	if len(prefix) > 65530 {
		return false
	}
	return true
}
