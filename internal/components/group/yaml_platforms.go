package group

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// yamlPlatformDefaults maps each supported YAML `<domain>: - platform: group`
// domain to its DEFAULT_NAME in HA Core.
//
// shortcut: calendar group is not wired yet and media_player base platform is
// not ported; notify: - platform: group is a legacy notify platform (not supported).
var yamlPlatformDefaults = map[string]string{
	binarysensor.Domain: "Binary Sensor Group",
	button.Domain:       "Button group",
	cover.Domain:        "Cover Group",
	event.Domain:        "Event group",
	fan.Domain:          "Fan Group",
	light.Domain:        "Light Group",
	lock.Domain:         "Lock Group",
	sensor.Domain:       "Sensor Group",
	switchcomp.Domain:   "Switch Group",
	valve.Domain:        "Valve Group",
}

// HasPlatform reports whether group provides a supported YAML entity platform
// for domain.
func HasPlatform(domain string) bool {
	_, ok := yamlPlatformDefaults[domain]
	return ok
}

// IsLegacyPlatform reports whether domain is a known group platform in HA Core
// that hago deliberately does not support in YAML (e.g. legacy notify).
func IsLegacyPlatform(domain string) bool {
	return domain == notify.Domain || domain == "calendar" || domain == "media_player"
}

// entitiesDomainValidator is cv.entities_domain(domains).
func entitiesDomainValidator(domains ...string) schema.Validator {
	return func(v any) (any, error) {
		var raw []string
		switch x := v.(type) {
		case string:
			for part := range strings.SplitSeq(x, ",") {
				if p := strings.TrimSpace(part); p != "" {
					raw = append(raw, p)
				}
			}
		case *pyval.List:
			for _, item := range x.Items {
				s, err := schema.String(item)
				if err != nil {
					return nil, err
				}
				raw = append(raw, s.(string))
			}
		default:
			return nil, schema.Errorf("expected a list of entity IDs")
		}
		items := make([]any, 0, len(raw))
		for _, id := range raw {
			low := strings.ToLower(strings.TrimSpace(id))
			if !core.ValidEntityID(low) {
				return nil, schema.Errorf(fmt.Sprintf("Entity ID %s is an invalid entity ID", low))
			}
			dom, _, _ := core.SplitEntityID(low)
			if !slices.Contains(domains, dom) {
				return nil, schema.Errorf(fmt.Sprintf("Entity ID %s does not belong to domain %s", low, strings.Join(domains, ", ")))
			}
			items = append(items, low)
		}
		return pyval.NewList(items...), nil
	}
}

// ValidatePlatform validates a `<domain>: - platform: group` YAML entry.
func ValidatePlatform(domain string, cfg *pyval.Dict) (*pyval.Dict, error) {
	defName, ok := yamlPlatformDefaults[domain]
	if !ok {
		return nil, schema.Errorf("unsupported group platform: " + domain)
	}
	allowed := []string{domain}
	if domain == sensor.Domain {
		allowed = []string{sensor.Domain, number.Domain, "input_number"}
	}
	fields := []schema.Field{
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
		schema.F(schema.Required(confEntities), entitiesDomainValidator(allowed...)),
		schema.F(schema.Default("name", defName), schema.String),
		schema.F(schema.Optional("unique_id"), schema.String),
	}
	switch domain {
	case binarysensor.Domain:
		fields = append(fields,
			schema.F(schema.Optional("device_class"), binarysensor.DeviceClassesSchema),
			schema.F(schema.Optional(confAll), schema.Boolean),
		)
	case light.Domain, switchcomp.Domain:
		fields = append(fields, schema.F(schema.Optional(confAll), schema.Boolean))
	case sensor.Domain:
		typeVals := make([]any, len(sensorTypes))
		for i, t := range sensorTypes {
			typeVals[i] = t
		}
		fields = append(fields,
			schema.F(schema.Required(confType), schema.All(schema.String, schema.In(typeVals...))),
			schema.F(schema.Default(confIgnoreNonNumeric, false), schema.Boolean),
			schema.F(schema.Optional("unit_of_measurement"), schema.Str),
			schema.F(schema.Optional("device_class"), sensor.DeviceClassesSchema),
			schema.F(schema.Optional("state_class"), sensor.StateClassesSchema),
		)
	}
	v, err := schema.NewDict(schema.PreventExtra, fields...).Validate(cfg)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// AddPlatform sets up a validated `<domain>: - platform: group` YAML entry.
func AddPlatform(ctx context.Context, m *entity.Manager, domain string, cfg *pyval.Dict) error {
	hass := m.Hass()
	nameRaw, _ := cfg.GetStr("name")
	name, _ := nameRaw.(string)
	var uid *string
	if uRaw, ok := cfg.GetStr("unique_id"); ok {
		if s, ok := uRaw.(string); ok && s != "" {
			uid = &s
		}
	}
	var ns *string
	if nsRaw, ok := cfg.GetStr("entity_namespace"); ok {
		if s, ok := nsRaw.(string); ok && s != "" {
			ns = &s
		}
	}
	entsRaw, _ := cfg.GetStr(confEntities)
	ids := pyval.Strings(entsRaw)
	allRaw, _ := cfg.GetStr(confAll)
	isAll := allRaw == true

	var ent entity.Entity
	switch domain {
	case binarysensor.Domain:
		var dc *string
		if dcRaw, ok := cfg.GetStr("device_class"); ok {
			if s, ok := dcRaw.(string); ok && s != "" {
				dc = &s
			}
		}
		ent = newBinarySensorGroup(hass, uid, name, dc, ids, isAll)
	case button.Domain:
		ent = newButtonGroup(hass, uid, name, ids)
	case cover.Domain:
		ent = newCoverGroup(hass, uid, name, ids)
	case event.Domain:
		ent = newEventGroup(hass, uid, name, ids)
	case fan.Domain:
		ent = newFanGroup(hass, uid, name, ids)
	case light.Domain:
		ent = newLightGroup(hass, uid, name, ids, isAll)
	case lock.Domain:
		ent = newLockGroup(hass, uid, name, ids)
	case sensor.Domain:
		ignRaw, _ := cfg.GetStr(confIgnoreNonNumeric)
		typRaw, _ := cfg.GetStr(confType)
		typ, _ := typRaw.(string)
		sg := newSensorGroup(hass, m.Registries().Issues, uid, name, ids, pyval.Truthy(ignRaw), typ)
		if uomRaw, ok := cfg.GetStr("unit_of_measurement"); ok {
			if s, ok := uomRaw.(string); ok {
				sg.AttrNativeUnitOfMeasurement = entity.Set(&s)
			}
		}
		if dcRaw, ok := cfg.GetStr("device_class"); ok {
			if s, ok := dcRaw.(string); ok {
				sg.Attr.DeviceClass = entity.Set(&s)
			}
		}
		if scRaw, ok := cfg.GetStr("state_class"); ok {
			if s, ok := scRaw.(string); ok {
				sg.AttrStateClass = entity.Set(&s)
			}
		}
		ent = sg
	case switchcomp.Domain:
		ent = newSwitchGroup(hass, uid, name, ids, isAll)
	case valve.Domain:
		ent = newValveGroup(hass, uid, name, ids)
	default:
		return fmt.Errorf("unsupported group platform: %s", domain)
	}

	comp := m.Component(domain)
	if comp == nil {
		return fmt.Errorf("component %s not set up", domain)
	}
	plat := comp.YAMLPlatform(Domain, 0, ns, nil)
	return plat.AddEntities(ctx, []entity.Entity{ent}, false, nil)
}
