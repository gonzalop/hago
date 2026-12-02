package switchasx

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/siren"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// FlowOptions configures config-entry registration for switch_as_x.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func targetDomainList() *pyval.List {
	items := make([]any, len(TargetDomainOptions))
	for i, d := range TargetDomainOptions {
		items[i] = d
	}
	return pyval.NewList(items...)
}

func configFields() []form.Field {
	return []form.Field{
		{
			Key: schema.Required(ConfEntityID),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", switchcomp.Domain,
			))),
		},
		{
			Key:   schema.Default(ConfInvert, false),
			Value: form.Selector(selector.Must("boolean", pyval.NewDict())),
		},
		{
			Key: schema.Required(ConfTargetDomain),
			Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", targetDomainList(),
				"translation_key", "target_domain",
			))),
		},
	}
}

func optionsFields() []form.Field {
	return []form.Field{
		{
			Key:   schema.Required(ConfInvert),
			Value: form.Selector(selector.Must("boolean", pyval.NewDict())),
		},
	}
}

func resolveEntityID(reg *registry.EntityRegistry, raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("switch_as_x: missing entity_id")
	}
	if reg != nil {
		if entry := reg.Get(raw); entry != nil {
			return entry.EntityID, nil
		}
	}
	if !core.ValidEntityID(raw) {
		return "", fmt.Errorf("switch_as_x: unknown entity %q", raw)
	}
	return raw, nil
}

func wrappedEntityTitle(hass *core.Hass, reg *registry.EntityRegistry, entityID string) string {
	if reg != nil {
		if entry := reg.Get(entityID); entry != nil {
			if n := reg.FullEntityName(entry); n != "" {
				return n
			}
			if entry.Name != nil && *entry.Name != "" {
				return *entry.Name
			}
			if entry.OriginalName != nil && *entry.OriginalName != "" {
				return *entry.OriginalName
			}
		}
	}
	if hass != nil {
		if st := hass.States.Get(entityID); st != nil && st.Attributes != nil {
			if fn, ok := st.Attributes.Value("friendly_name").(string); ok && fn != "" {
				return fn
			}
		}
	}
	return entityID
}

// Register registers the switch_as_x config/options flow and platform setups.
func Register(o FlowOptions) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries
	var regs *registry.Registries
	var reg *registry.EntityRegistry
	if o.Entities != nil {
		regs = o.Entities.Registries()
		if regs != nil {
			reg = regs.Entities
		}
	}

	sf := &configentries.SchemaFlow{
		Class:         "SwitchAsXConfigFlowHandler",
		Version:       1,
		OptionsReload: true,
		Config: map[string]*configentries.SchemaStep{
			"user": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(configFields()...)
				},
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(optionsFields()...)
				},
			},
		},
		Title: func(options *pyval.Dict) string {
			eid, _ := options.Value(ConfEntityID).(string)
			if reg != nil && eid != "" {
				if entry := reg.Get(eid); entry != nil && entry.HiddenBy == nil {
					hider := registry.EntityHiddenIntegration
					_, _ = reg.UpdateEntity(entry.EntityID, registry.EntityUpdate{
						HiddenBy: registry.Set[*string](&hider),
					})
				}
			}
			return wrappedEntityTitle(o.Hass, reg, eid)
		},
	}
	fl := sf.Flow()
	fl.MinorVersion = 3

	makePlatform := func(targetDomain string) configentries.PlatformSetup {
		return func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
			opts := entry.Options()
			raw, _ := opts.Value(ConfEntityID).(string)
			eid, err := resolveEntityID(reg, raw)
			if err != nil {
				return err
			}
			invert, _ := opts.Value(ConfInvert).(bool)
			var ent entity.Entity
			switch targetDomain {
			case cover.Domain:
				ent = newCoverSwitch(o.Hass, regs, entry.Title(), eid, entry.EntryID, invert)
			case fan.Domain:
				ent = newFanSwitch(o.Hass, regs, entry.Title(), eid, entry.EntryID)
			case light.Domain:
				ent = newLightSwitch(o.Hass, regs, entry.Title(), eid, entry.EntryID)
			case lock.Domain:
				ent = newLockSwitch(o.Hass, regs, entry.Title(), eid, entry.EntryID, invert)
			case siren.Domain:
				ent = newSirenSwitch(o.Hass, regs, entry.Title(), eid, entry.EntryID)
			case valve.Domain:
				ent = newValveSwitch(o.Hass, regs, entry.Title(), eid, entry.EntryID, invert)
			default:
				return fmt.Errorf("switch_as_x: unsupported target_domain %q", targetDomain)
			}
			return p.AddEntities(ctx, []entity.Entity{ent}, false, nil)
		}
	}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow:   fl,
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			opts := entry.Options()
			raw, _ := opts.Value(ConfEntityID).(string)
			if _, err := resolveEntityID(reg, raw); err != nil {
				return err
			}
			target, _ := opts.Value(ConfTargetDomain).(string)
			if target == "" {
				return fmt.Errorf("switch_as_x: missing target_domain")
			}
			return ce.ForwardSetups(ctx, entry, []string{target})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			target, _ := entry.Options().Value(ConfTargetDomain).(string)
			if target == "" {
				return nil
			}
			ce.UnloadPlatforms(ctx, entry, []string{target})
			return nil
		},
		Remove: func(_ context.Context, entry *configentries.Entry) error {
			// shortcut: assistant exposed_entities restore on remove is not implemented.
			if reg == nil {
				return nil
			}
			raw, _ := entry.Options().Value(ConfEntityID).(string)
			eid, err := resolveEntityID(reg, raw)
			if err != nil {
				return nil
			}
			if wrapped := reg.Get(eid); wrapped != nil && wrapped.HiddenBy != nil && *wrapped.HiddenBy == registry.EntityHiddenIntegration {
				_, _ = reg.UpdateEntity(wrapped.EntityID, registry.EntityUpdate{
					HiddenBy: registry.Set[*string](nil),
				})
			}
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			cover.Domain: makePlatform(cover.Domain),
			fan.Domain:   makePlatform(fan.Domain),
			light.Domain: makePlatform(light.Domain),
			lock.Domain:  makePlatform(lock.Domain),
			siren.Domain: makePlatform(siren.Domain),
			valve.Domain: makePlatform(valve.Domain),
		},
	})
}
