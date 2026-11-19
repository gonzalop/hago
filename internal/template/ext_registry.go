package template

import (
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// ConfigEntry is what templates read from a config entry.
type ConfigEntry struct {
	EntryID            string
	Domain             string
	Title              string
	State              string
	Source             string
	DisabledBy         *string
	PrefDisablePolling bool
}

// regKey is a registry lookup key. Only a str can match; other values find
// nothing, and unhashable ones raise TypeError as the dict lookup does.
func regKey(v any) (string, bool, error) {
	if s, ok := v.(string); ok {
		return s, true, nil
	}
	_, err := pyval.Key(v)
	return "", false, err
}

// isEntityID is cv.entity_id succeeding on a value the entity registry can
// then find (only a str can be found).
func isEntityID(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && core.ValidEntityID(strings.ToLower(s))
}

func nstr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func strList(ss []string) *pyval.List {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return pyval.NewList(out...)
}

// regs is the registry lookups of the extensions.
type regs struct {
	h *Hass
	r *registry.Registries
}

func (x regs) area(v any) (*registry.AreaEntry, error) {
	k, ok, err := regKey(v)
	if !ok {
		return nil, err
	}
	return x.r.Areas.Get(k), nil
}

func (x regs) device(v any) (*registry.DeviceEntry, error) {
	k, ok, err := regKey(v)
	if !ok {
		return nil, err
	}
	return x.r.Devices.Resolve(k), nil
}

func (x regs) entity(v any) (*registry.EntityEntry, error) {
	k, ok, err := regKey(v)
	if !ok {
		return nil, err
	}
	return x.r.Entities.Get(k), nil
}

func (x regs) floor(v any) (*registry.FloorEntry, error) {
	k, ok, err := regKey(v)
	if !ok {
		return nil, err
	}
	return x.r.Floors.Get(k), nil
}

func (x regs) label(v any) (*registry.LabelEntry, error) {
	k, ok, err := regKey(v)
	if !ok {
		return nil, err
	}
	return x.r.Labels.Get(k), nil
}

// effectiveArea is dr.async_get_effective_area_id.
func (x regs) effectiveArea(d *registry.DeviceEntry) *string { return x.r.Devices.EffectiveAreaID(d) }

// resolveAreaID is helpers.resolve_area_id.
func (x regs) resolveAreaID(v any) (*string, error) {
	s := pyval.Str(v)
	if a := x.r.Areas.GetByName(s); a != nil {
		return &a.ID, nil
	}
	if l := x.r.Areas.GetByAlias(s); len(l) > 0 {
		return &l[0].ID, nil
	}
	if id, ok := isEntityID(v); ok {
		if e := x.r.Entities.Get(id); e != nil {
			if e.AreaID != nil && *e.AreaID != "" {
				return e.AreaID, nil
			}
			if e.DeviceID != nil {
				if d := x.r.Devices.Resolve(*e.DeviceID); d != nil {
					return x.effectiveArea(d), nil
				}
			}
		}
	}
	d, err := x.device(v)
	if d == nil {
		return nil, err
	}
	return x.effectiveArea(d), nil
}

func (x regs) areaName(v any) (any, error) {
	a, err := x.area(v)
	if err != nil || a != nil {
		if a != nil {
			return a.Name, nil
		}
		return nil, err
	}
	name := func(id string) any {
		if a := x.r.Areas.Get(id); a != nil {
			return a.Name
		}
		return nil
	}
	if id, ok := isEntityID(v); ok {
		if e := x.r.Entities.Get(id); e != nil {
			if e.AreaID != nil && *e.AreaID != "" {
				return name(*e.AreaID), nil
			}
			if e.DeviceID != nil && *e.DeviceID != "" {
				if d := x.r.Devices.Resolve(*e.DeviceID); d != nil {
					if aid := x.effectiveArea(d); aid != nil && *aid != "" {
						return name(*aid), nil
					}
				}
			}
		}
	}
	d, err := x.device(v)
	if d == nil {
		return nil, err
	}
	if aid := x.effectiveArea(d); aid != nil && *aid != "" {
		return name(*aid), nil
	}
	return nil, nil
}

// areaIDOrName is the area id when v is one, else the id of the area v
// names (area_entities / area_devices).
func (x regs) areaIDOrName(v any) (*string, error) {
	n, err := x.areaName(v)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return x.resolveAreaID(v)
	}
	s := v.(string) // only a str names an area
	return &s, nil
}

// areaEntities are the entities of an area, directly or through a device
// in the area.
func (x regs) areaEntities(areaID string) []string {
	var out []string
	for _, e := range x.r.Entities.ForArea(areaID) {
		out = append(out, e.EntityID)
	}
	for _, d := range x.r.Devices.EntriesForArea(areaID) {
		for _, e := range x.r.Entities.ForDevice(d.ID, false) {
			if e.AreaID == nil {
				out = append(out, e.EntityID)
			}
		}
	}
	return out
}

func (x regs) floorID(v any) (any, error) {
	s := pyval.Str(v)
	if f := x.r.Floors.GetByName(s); f != nil {
		return f.FloorID, nil
	}
	if l := x.r.Floors.GetByAlias(s); len(l) > 0 {
		return l[0].FloorID, nil
	}
	aid, err := x.resolveAreaID(v)
	if err != nil || aid == nil || *aid == "" {
		return nil, err
	}
	if a := x.r.Areas.Get(*aid); a != nil {
		return nstr(a.FloorID), nil
	}
	return nil, nil
}

func (x regs) floorName(v any) (any, error) {
	f, err := x.floor(v)
	if err != nil || f != nil {
		if f != nil {
			return f.Name, nil
		}
		return nil, err
	}
	aid, err := x.resolveAreaID(v)
	if err != nil || aid == nil || *aid == "" {
		return nil, err
	}
	if a := x.r.Areas.Get(*aid); a != nil && a.FloorID != nil && *a.FloorID != "" {
		if f := x.r.Floors.Get(*a.FloorID); f != nil {
			return f.Name, nil
		}
	}
	return nil, nil
}

func (x regs) floorAreas(v any) ([]string, error) {
	n, err := x.floorName(v)
	if err != nil {
		return nil, err
	}
	id := v
	if n == nil {
		if id, err = x.floorID(v); err != nil || id == nil {
			return nil, err
		}
	}
	fid, ok := id.(string)
	if !ok {
		return nil, nil
	}
	var out []string
	for _, a := range x.r.Areas.ForFloor(fid) {
		if a.ID != "" {
			out = append(out, a.ID)
		}
	}
	return out, nil
}

func (x regs) labelName(v any) (any, error) {
	l, err := x.label(v)
	if l == nil {
		return nil, err
	}
	return l.Name, nil
}

// labelIDOrName is the label id when v is one, else the id of the label
// named v.
func (x regs) labelIDOrName(v any) (string, bool, error) {
	n, err := x.labelName(v)
	if err != nil {
		return "", false, err
	}
	if n != nil {
		return v.(string), true, nil
	}
	if l := x.r.Labels.GetByName(pyval.Str(v)); l != nil {
		return l.LabelID, true, nil
	}
	return "", false, nil
}

// deviceID is device_id: the device of an entity, else the device with
// that name.
func (x regs) deviceID(v any) (any, error) {
	e, err := x.entity(v)
	if err != nil {
		return nil, err
	}
	if e != nil {
		return nstr(e.DeviceID), nil
	}
	s := pyval.Str(v)
	for _, d := range append(x.r.Devices.List(), x.r.Devices.ListChildren()...) {
		if n := d.DisplayName(); n != "" && n == s {
			return d.ID, nil
		}
	}
	return nil, nil
}

func (x regs) deviceName(v any) (any, error) {
	d, err := x.device(v)
	if err != nil {
		return nil, err
	}
	if d != nil {
		return displayName(d), nil
	}
	if id, ok := isEntityID(v); ok {
		if e := x.r.Entities.Get(id); e != nil && e.DeviceID != nil && *e.DeviceID != "" {
			if d := x.r.Devices.Resolve(*e.DeviceID); d != nil {
				return displayName(d), nil
			}
		}
	}
	return nil, nil
}

// displayName is name_by_user or name.
func displayName(d *registry.DeviceEntry) any {
	if d.NameByUser != nil && *d.NameByUser != "" {
		return *d.NameByUser
	}
	return nstr(d.Name)
}

func pairSet(pairs [][2]string) *pyval.Set {
	s, _ := pyval.NewSet()
	for _, p := range pairs {
		_ = s.Add(pyval.Tuple{p[0], p[1]})
	}
	return s
}

func strSet(ss []string) *pyval.Set {
	s, _ := pyval.NewSet()
	for _, v := range ss {
		_ = s.Add(v)
	}
	return s
}

func utcTime(d *registry.DeviceEntry, which string) any {
	switch which {
	case "created_at":
		return pyval.FromInstant(d.CreatedAt, pyval.UTC)
	case "modified_at":
		return pyval.FromInstant(d.ModifiedAt, pyval.UTC)
	}
	if d.SplitAt == nil {
		return nil
	}
	return pyval.FromInstant(*d.SplitAt, pyval.UTC)
}

// childDeviceAttrs are the public attributes of a ChildDeviceEntry.
var childDeviceAttrs = map[string]bool{"area_id": true, "config_entries": true, "config_entries_subentries": true,
	"config_entry_id": true, "config_subentry_id": true, "created_at": true, "dict_repr": true, "disabled": true,
	"disabled_by": true, "id": true, "identifiers": true, "is_composite_device": true, "json_repr": true,
	"labels": true, "modified_at": true, "name": true, "name_by_user": true, "next_name_part": true,
	"parent_device_id": true, "primary_config_entry": true, "as_storage_fragment": true}

// deviceEntries are the deprecated config_entries attributes.
func deviceEntries(d *registry.DeviceEntry, name string) any {
	composite := d.Composite
	if composite == nil {
		composite = []registry.CompositeEntry{{ConfigEntryID: d.ConfigEntryID, Subentries: []*string{d.ConfigSubentryID}}}
	}
	switch name {
	case "config_entries":
		s, _ := pyval.NewSet()
		for _, c := range composite {
			_ = s.Add(c.ConfigEntryID)
		}
		return s
	case "config_entries_subentries":
		out := pyval.NewDict()
		for _, c := range composite {
			s, _ := pyval.NewSet()
			for _, sub := range c.Subentries {
				_ = s.Add(nstr(sub))
			}
			_ = out.Set(c.ConfigEntryID, s)
		}
		return out
	}
	return d.ConfigEntryID // primary_config_entry
}

// deviceAttr is getattr(device, name) for the public attributes; ok is
// false when the device has no such attribute.
func deviceAttr(d *registry.DeviceEntry, name string) (any, bool, error) {
	if d.IsChild() && !childDeviceAttrs[name] {
		return nil, false, nil
	}
	switch name {
	case "area_id":
		return nstr(d.AreaID), true, nil
	case "config_entry_id":
		return d.ConfigEntryID, true, nil
	case "config_subentry_id":
		return nstr(d.ConfigSubentryID), true, nil
	case "configuration_url":
		return nstr(d.ConfigurationURL), true, nil
	case "connections":
		return pairSet(d.Connections), true, nil
	case "created_at", "modified_at", "split_at":
		return utcTime(d, name), true, nil
	case "disabled_by":
		return nstr(d.DisabledBy), true, nil
	case "disabled":
		return d.Disabled(), true, nil
	case "entry_type":
		return nstr(d.EntryType), true, nil
	case "hw_version":
		return nstr(d.HWVersion), true, nil
	case "id":
		return d.ID, true, nil
	case "identifiers":
		return pairSet(d.Identifiers), true, nil
	case "labels":
		return strSet(d.Labels), true, nil
	case "composite_device_id":
		return nstr(d.CompositeDeviceID), true, nil
	case "composite_primary_config_entry":
		return nstr(d.CompositePrimaryConfigEntry), true, nil
	case "has_composite_identifiers":
		return d.HasCompositeIdentifiers, true, nil
	case "is_composite_device":
		return d.IsComposite(), true, nil
	case "manufacturer":
		return nstr(d.Manufacturer), true, nil
	case "model":
		return nstr(d.Model), true, nil
	case "model_id":
		return nstr(d.ModelID), true, nil
	case "name_by_user":
		return nstr(d.NameByUser), true, nil
	case "name":
		return nstr(d.Name), true, nil
	case "next_name_part":
		return nstr(d.NextNamePart()), true, nil
	case "parent_device_id":
		return d.ParentDeviceID, true, nil
	case "serial_number":
		return nstr(d.SerialNumber), true, nil
	case "sw_version":
		return nstr(d.SWVersion), true, nil
	case "via_device_id":
		return nstr(d.ViaDeviceID), true, nil
	case "dict_repr":
		return d.DictRepr(), true, nil
	case "config_entries", "config_entries_subentries", "primary_config_entry":
		return deviceEntries(d, name), true, nil
	case "json_repr", "as_storage_fragment":
		return nil, true, templateError("device attribute '%s' is not supported", name)
	}
	return nil, false, nil
}

// registerRegistries is the area, floor, label, device, entity, config
// entry and issue extensions.
func registerRegistries(e *Env, h *Hass) {
	if h.Registries == nil {
		return
	}
	x := regs{h: h, r: h.Registries}
	// one is a function of one argument, named param.
	one := func(name, param string, fn func(v any) (any, error)) hostFn {
		return func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{param}, pyval.Required)
			if err != nil {
				return nil, err
			}
			return fn(a[0])
		}
	}
	list := func(ss []string, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		return strList(ss), nil
	}

	// Areas.
	e.define("areas", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if _, err := bind("areas", args, kwargs, nil); err != nil {
			return nil, err
		}
		var ids []string
		for _, a := range x.r.Areas.List() {
			ids = append(ids, a.ID)
		}
		return strList(ids), nil
	}, true, false, false)
	e.defineHass("area_id", one("area_id", "lookup_value", func(v any) (any, error) {
		id, err := x.resolveAreaID(v)
		if id == nil {
			return nil, err
		}
		return *id, nil
	}), true, true, false)
	e.defineHass("area_name", one("area_name", "lookup_value", x.areaName), true, true, false)
	e.define("area_entities", one("area_entities", "area_id_or_name", func(v any) (any, error) {
		id, err := x.areaIDOrName(v)
		if err != nil || id == nil {
			return list(nil, err)
		}
		return list(x.areaEntities(*id), nil)
	}), true, true, false)
	e.define("area_devices", one("area_devices", "area_id_or_name", func(v any) (any, error) {
		id, err := x.areaIDOrName(v)
		if err != nil || id == nil {
			return list(nil, err)
		}
		var out []string
		for _, d := range x.r.Devices.EntriesForArea(*id) {
			out = append(out, d.ID)
		}
		return list(out, nil)
	}), true, true, false)

	// Floors.
	e.define("floors", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if _, err := bind("floors", args, kwargs, nil); err != nil {
			return nil, err
		}
		var ids []string
		for _, f := range x.r.Floors.List() {
			ids = append(ids, f.FloorID)
		}
		return strList(ids), nil
	}, true, false, false)
	e.defineHass("floor_id", one("floor_id", "lookup_value", x.floorID), true, true, false)
	e.defineHass("floor_name", one("floor_name", "lookup_value", x.floorName), true, true, false)
	e.define("floor_areas", one("floor_areas", "floor_id_or_name", func(v any) (any, error) { return list(x.floorAreas(v)) }), true, true, false)
	e.define("floor_entities", one("floor_entities", "floor_id_or_name", func(v any) (any, error) {
		areas, err := x.floorAreas(v)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, a := range areas {
			out = append(out, x.areaEntities(a)...)
		}
		return strList(out), nil
	}), true, true, false)

	// Labels.
	e.define("labels", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("labels", args, kwargs, []string{"lookup_value"}, nil)
		if err != nil {
			return nil, err
		}
		if a[0] == nil {
			var ids []string
			for _, l := range x.r.Labels.List() {
				ids = append(ids, l.LabelID)
			}
			return strList(ids), nil
		}
		s := pyval.Str(a[0])
		if id, ok := isEntityID(s); ok {
			if en := x.r.Entities.Get(id); en != nil {
				return strList(en.Labels), nil
			}
		}
		if d := x.r.Devices.Resolve(s); d != nil {
			return strList(d.Labels), nil
		}
		if ar := x.r.Areas.Get(s); ar != nil {
			return strList(ar.Labels), nil
		}
		return strList(nil), nil
	}, true, true, false)
	e.defineHass("label_id", one("label_id", "lookup_value", func(v any) (any, error) {
		if l := x.r.Labels.GetByName(pyval.Str(v)); l != nil {
			return l.LabelID, nil
		}
		return nil, nil
	}), true, true, false)
	e.defineHass("label_name", one("label_name", "lookup_value", x.labelName), true, true, false)
	e.define("label_description", one("label_description", "lookup_value", func(v any) (any, error) {
		l, err := x.label(v)
		if l == nil {
			return nil, err
		}
		return nstr(l.Description), nil
	}), true, true, false)
	labelFn := func(name string, ids func(label string) []string) {
		e.define(name, one(name, "label_id_or_name", func(v any) (any, error) {
			id, ok, err := x.labelIDOrName(v)
			if !ok {
				return list(nil, err)
			}
			return list(ids(id), nil)
		}), true, true, false)
	}
	labelFn("label_areas", func(id string) (out []string) {
		for _, a := range x.r.Areas.ForLabel(id) {
			out = append(out, a.ID)
		}
		return out
	})
	labelFn("label_devices", func(id string) (out []string) {
		for _, d := range x.r.Devices.ForLabel(id) {
			out = append(out, d.ID)
		}
		return out
	})
	labelFn("label_entities", func(id string) (out []string) {
		for _, en := range x.r.Entities.ForLabel(id) {
			out = append(out, en.EntityID)
		}
		return out
	})

	// Devices.
	e.define("device_entities", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("device_entities", args, kwargs, []string{"_device_id"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		k, ok, err := regKey(a[0])
		if !ok {
			return list(nil, err)
		}
		var out []string
		for _, en := range x.r.Entities.ForDevice(k, false) {
			out = append(out, en.EntityID)
		}
		return strList(out), nil
	}, true, true, false)
	e.defineHass("device_id", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("device_id", args, kwargs, []string{"entity_id_or_device_name"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		return x.deviceID(a[0])
	}, true, true, false)
	e.defineHass("device_name", one("device_name", "lookup_value", x.deviceName), true, true, false)
	var warnMu sync.Mutex
	warned := map[string]bool{}
	replacements := map[string]string{"config_entries": "'config_entry_id'",
		"config_entries_subentries": "'config_entry_id' and 'config_subentry_id'", "primary_config_entry": "'config_entry_id'"}
	devAttr := func(v, name any) (any, error) {
		id, ok := v.(string)
		if !ok {
			return nil, templateError("Must provide a device or entity ID")
		}
		var d *registry.DeviceEntry
		if strings.Contains(id, ".") {
			did, err := x.deviceID(id)
			if err != nil {
				return nil, err
			}
			if s, ok := did.(string); ok {
				d = x.r.Devices.Resolve(s)
			}
		} else {
			d = x.r.Devices.Resolve(id)
		}
		if d == nil {
			return nil, nil
		}
		attr, ok := name.(string)
		if !ok {
			if _, err := pyval.Key(name); err != nil {
				return nil, err
			}
			return nil, pyval.Errorf("AttributeError", "'%s' object has no attribute 'startswith'", pyval.TypeName(name))
		}
		if repl, ok := replacements[attr]; ok && !d.IsComposite() {
			warnMu.Lock()
			first := !warned[attr]
			warned[attr] = true
			warnMu.Unlock()
			if first {
				e.logWarn("A template reads device attribute '" + attr + "', which is deprecated and will stop working in Home Assistant 2027.10; use " + repl + " instead")
			}
		}
		if strings.HasPrefix(attr, "_") {
			return nil, nil
		}
		out, _, err := deviceAttr(d, attr)
		return out, err
	}
	e.defineHass("device_attr", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("device_attr", args, kwargs, []string{"device_or_entity_id", "attr_name"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		return devAttr(a[0], a[1])
	}, true, true, false)
	e.defineHass("is_device_attr", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("is_device_attr", args, kwargs, []string{"device_or_entity_id", "attr_name", "attr_value"},
			pyval.Required, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		v, err := devAttr(a[0], a[1])
		if err != nil {
			return nil, err
		}
		return pyval.Equal(v, a[2]), nil
	}, true, false, true)

	// Entities.
	e.defineHass("entity_name", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if len(args) > 1 {
			return nil, pyval.TypeError("EntityExtension.entity_name() takes 2 positional arguments but %d were given", len(args)+1)
		}
		a, err := bind("entity_name", args, kwargs, []string{"entity_id", "fallback"}, pyval.Required, false)
		if err != nil {
			return nil, err
		}
		en, err := x.entity(a[0])
		if err != nil {
			return nil, err
		}
		if en != nil {
			name := en.EntityName()
			if np := en.NextNamePart(); name == "" && pyval.Truthy(a[1]) && np != nil && *np == "device" && en.DeviceID != nil {
				if d := x.r.Devices.Resolve(*en.DeviceID); d != nil {
					return displayName(d), nil
				}
			}
			return name, nil
		}
		id, err := entityIDArg(a[0])
		if err != nil {
			return nil, err
		}
		if st := h.States.Get(id); st != nil {
			return st.Name(), nil
		}
		return nil, nil
	}, true, true, false)
	e.defineHass("is_hidden_entity", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("is_hidden_entity", args, kwargs, []string{"entity_id"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		en, err := x.entity(a[0])
		return en != nil && en.Hidden(), err
	}, true, false, true)

	// Config entries.
	entries := func() []ConfigEntry {
		if h.ConfigEntries == nil {
			return nil
		}
		return h.ConfigEntries()
	}
	e.define("integration_entities", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("integration_entities", args, kwargs, []string{"entry_name"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		if !pyval.Truthy(a[0]) {
			return strList(nil), nil
		}
		var out []string
		for _, c := range entries() {
			if pyval.Equal(c.Title, a[0]) {
				for _, en := range x.r.Entities.ForConfigEntry(c.EntryID) {
					out = append(out, en.EntityID)
				}
			}
		}
		if domain, ok := a[0].(string); ok && out == nil && h.IntegrationEntities != nil {
			out = h.IntegrationEntities(domain)
		}
		return strList(out), nil
	}, true, true, false)
	e.define("config_entry_id", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("config_entry_id", args, kwargs, []string{"entity_id"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		en, err := x.entity(a[0])
		if en == nil {
			return nil, err
		}
		return nstr(en.ConfigEntryID), nil
	}, true, true, false)
	e.define("config_entry_attr", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("config_entry_attr", args, kwargs, []string{"config_entry_id", "attr_name"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		id, ok := a[0].(string)
		if !ok {
			return nil, templateError("Must provide a config entry ID")
		}
		attr, _ := a[1].(string)
		switch attr {
		case "domain", "title", "state", "source", "disabled_by", "pref_disable_polling":
		default:
			return nil, templateError("Invalid config entry attribute")
		}
		for _, c := range entries() {
			if c.EntryID != id {
				continue
			}
			switch attr {
			case "domain":
				return c.Domain, nil
			case "title":
				return c.Title, nil
			case "state":
				return c.State, nil
			case "source":
				return c.Source, nil
			case "disabled_by":
				return nstr(c.DisabledBy), nil
			}
			return c.PrefDisablePolling, nil
		}
		return nil, nil
	}, true, true, false)

	// Issues.
	e.define("issues", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if _, err := bind("issues", args, kwargs, nil); err != nil {
			return nil, err
		}
		out := pyval.NewDict()
		for _, is := range x.r.Issues.List() {
			if is.Active && !x.r.Issues.IsHidden(is) {
				_ = out.Set(pyval.Tuple{is.Domain, is.IssueID}, is.ToJSON())
			}
		}
		return out, nil
	}, true, false, false)
	e.define("issue", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("issue", args, kwargs, []string{"domain", "issue_id"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		d, okD, err := regKey(a[0])
		if err != nil {
			return nil, err
		}
		id, okI, err := regKey(a[1])
		if err != nil || !okD || !okI {
			return nil, err
		}
		if is := x.r.Issues.Get(d, id); is != nil {
			return is.ToJSON(), nil
		}
		return nil, nil
	}, true, true, false)
}
