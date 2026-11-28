package config

import (
	"context"
	"strings"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/wsapi"
)

// reloadAfterUpdateDelay is config_entries.RELOAD_AFTER_UPDATE_DELAY.
const reloadAfterUpdateDelay = 30

// entityCategoryIndex is ENTITY_CATEGORY_VALUE_TO_INDEX.
var entityCategoryIndex = map[string]int64{"config": 0, "diagnostic": 1}

const entityCategoriesJSON = `{"0":"config","1":"diagnostic"}`

func dictOrEmpty(d *pyval.Dict) *pyval.Dict {
	if d == nil {
		return pyval.NewDict()
	}
	return d
}

func dictOrNone(d *pyval.Dict) any {
	if d == nil {
		return nil
	}
	return d
}

// entityPartial is EntityEntry.as_partial_dict.
func entityPartial(e *registry.EntityEntry) *pyval.Dict {
	orig := e.OriginalName
	if e.OriginalNameUnprefixed != nil {
		orig = e.OriginalNameUnprefixed
	}
	return pyval.DictOf(
		"area_id", nullable(e.AreaID), "categories", dictOrEmpty(e.Categories),
		"config_entry_id", nullable(e.ConfigEntryID), "config_subentry_id", nullable(e.ConfigSubentryID),
		"created_at", core.Timestamp(e.CreatedAt), "device_id", nullable(e.DeviceID),
		"disabled_by", nullable(e.DisabledBy), "entity_category", nullable(e.EntityCategory),
		"entity_id", e.EntityID, "hidden_by", nullable(e.HiddenBy), "icon", nullable(e.Icon), "id", e.ID,
		"labels", strsList(e.Labels), "modified_at", core.Timestamp(e.ModifiedAt), "name", nullable(e.Name),
		"next_name_part", nullable(e.NextNamePart()), "options", dictOrEmpty(e.Options), "original_name", nullable(orig),
		"platform", e.Platform, "translation_key", nullable(e.TranslationKey), "unique_id", e.UniqueID,
	)
}

// entityExtended is EntityEntry.extended_dict.
func entityExtended(e *registry.EntityEntry) *pyval.Dict {
	d := entityPartial(e)
	al := pyval.NewList()
	for _, a := range e.Aliases {
		al.Items = append(al.Items, nullable(a))
	}
	_ = d.Set("aliases", al)
	_ = d.Set("capabilities", dictOrNone(e.Capabilities))
	_ = d.Set("device_class", nullable(e.DeviceClass))
	_ = d.Set("original_device_class", nullable(e.OriginalDeviceClass))
	_ = d.Set("original_icon", nullable(e.OriginalIcon))
	return d
}

// entityDisplay is EntityEntry._as_display_dict.
func entityDisplay(e *registry.EntityEntry) *pyval.Dict {
	d := pyval.DictOf("ei", e.EntityID, "pl", e.Platform)
	for _, kv := range []struct {
		key string
		val *string
	}{{"ai", e.AreaID}} {
		if kv.val != nil {
			_ = d.Set(kv.key, *kv.val)
		}
	}
	_ = d.Set("lb", strsList(e.Labels))
	for _, kv := range []struct {
		key string
		val *string
	}{{"di", e.DeviceID}, {"np", e.NextNamePart()}, {"ic", e.Icon}, {"tk", e.TranslationKey}} {
		if kv.val != nil {
			_ = d.Set(kv.key, *kv.val)
		}
	}
	if e.EntityCategory != nil {
		if i, ok := entityCategoryIndex[*e.EntityCategory]; ok {
			_ = d.Set("ec", i)
		}
	}
	if e.HiddenBy != nil {
		_ = d.Set("hb", true)
	}
	if n := e.EntityName(); n != "" {
		_ = d.Set("en", n)
	}
	if e.Domain() == "sensor" && e.Options != nil {
		if so, ok := e.Options.GetStr("sensor"); ok {
			if sd, ok := so.(*pyval.Dict); ok && sd.Len() > 0 {
				p, _ := sd.GetStr("display_precision")
				if p == nil {
					p, _ = sd.GetStr("suggested_display_precision")
				}
				if p != nil {
					_ = d.Set("dp", p)
				}
			}
		}
	}
	return d
}

// rawList joins entries' JSON into a list without re-encoding each.
func rawList[T any](items []T, f func(T) *pyval.Dict, keep func(T) bool) pyval.RawJSON {
	b := []byte{'['}
	n := 0
	for _, it := range items {
		if keep != nil && !keep(it) {
			continue
		}
		j, err := pyval.Orjson(f(it))
		if err != nil {
			continue
		}
		if n > 0 {
			b = append(b, ',')
		}
		b = append(b, j...)
		n++
	}
	return pyval.RawJSON(append(b, ']'))
}

// oneOf accepts None or one value, failing with msg.
func oneOf(value, msg string) schema.Validator {
	return func(v any) (any, error) {
		if v == nil || v == value {
			return v, nil
		}
		return nil, schema.Errorf(msg)
	}
}

// slugKeys is cv.schema_with_slug_keys(Any(str, None)).
func slugKeys(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("expected dictionary")
	}
	for i := range d.Len() {
		k, val := d.At(i)
		if err := slugCheck(k); err != nil {
			return nil, err
		}
		if _, ok := k.(string); !ok {
			return nil, &schema.Invalid{Msg: "expected str", Path: []any{k}}
		}
		if _, err := strOrNone(val); err != nil {
			return nil, &schema.Invalid{Msg: err.Error(), Path: []any{k}}
		}
	}
	return d, nil
}

// slugCheck is cv.slug.
func slugCheck(v any) error {
	if v == nil {
		return schema.Errorf("Slug should not be None")
	}
	s := pyval.Str(v)
	if slg := slug.Slugify(s, "_"); slg != s {
		return schema.Errorf("invalid slug " + s + " (try " + slg + ")")
	}
	return nil
}

// entityNameParts is the entity_id_parts validator.
func entityNameParts(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return nil, schema.Errorf("expected list")
	}
	seen := map[string]bool{}
	for i, x := range l.Items {
		s, _ := x.(string)
		switch s {
		case "area", "device", "entity", "floor", "parent_device":
		default:
			return nil, &schema.Invalid{Msg: "expected EntityNamePart or one of 'area', 'device', 'entity', 'floor', 'parent_device'", Path: []any{i}}
		}
		if seen[s] {
			return nil, schema.Errorf("not a valid value") // Unique() inside Any(None, ...)
		}
		seen[s] = true
	}
	for _, need := range []string{"entity", "device"} {
		if !seen[need] {
			return nil, schema.Errorf("not a valid value")
		}
	}
	return l, nil
}

// entityIDParts is settings.entity_id_parts: None until set.
func entityIDParts(parts []string) any {
	if parts == nil {
		return nil
	}
	return strsList(parts)
}

// rawResultList is the hand-built result message of the device and entity
// registry lists, spaces included.
func rawResultList(id int64, items pyval.RawJSON) []byte {
	return []byte(`{"id":` + pyval.Str(id) + `,"type": "result","success":true,"result": ` + string(items) + `}`)
}

func (c *Component) compositeSplits() (map[string][]*registry.DeviceEntry, []string) {
	splits := map[string][]*registry.DeviceEntry{}
	var order []string
	for _, d := range c.reg.Devices.List() {
		if d.CompositeDeviceID == nil {
			continue
		}
		id := *d.CompositeDeviceID
		if _, ok := splits[id]; !ok {
			order = append(order, id)
		}
		splits[id] = append(splits[id], d)
	}
	return splits, order
}

func (c *Component) isComposite(id string) bool {
	splits, _ := c.compositeSplits()
	_, ok := splits[id]
	return ok && c.reg.Devices.Get(id) == nil
}

func (c *Component) registerDeviceEntity(ws *wsapi.API) {
	F, Opt, Req := schema.F, schema.Optional, schema.Required
	dr, er := c.reg.Devices, c.reg.Entities
	cmds := []*wsapi.Command{
		{Type: "config/device_registry/list", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			all := append(dr.List(), dr.ListChildren()...)
			conn.Send(rawResultList(m.ID, rawList(all, (*registry.DeviceEntry).DictRepr, nil)))
			return nil
		}},
		{Type: "config/device_registry/list_composite_splits", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			splits, order := c.compositeSplits()
			out := pyval.NewDict()
			for _, id := range order {
				ids := pyval.NewList()
				var primary any
				for _, d := range splits[id] {
					ids.Items = append(ids.Items, d.ID)
					if primary == nil && d.CompositePrimaryConfigEntry != nil && d.ConfigEntryID == *d.CompositePrimaryConfigEntry {
						primary = d.ID
					}
				}
				_ = out.Set(id, pyval.DictOf("split_ids", ids, "primary_id", primary))
			}
			conn.SendResult(m.ID, out)
			return nil
		}},
		{Type: "config/device_registry/list_linked_devices", Fields: []schema.Field{F(Req("device_id"), str)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				id := m.Str("device_id")
				d := dr.Get(id)
				if d == nil {
					conn.SendError(m.ID, wsapi.ErrNotFound, "Device not found")
					return nil
				}
				linked := pyval.NewList()
				if !d.IsChild() {
					for _, o := range dr.GetDevices(d.Identifiers, d.Connections, nil) {
						if o.ID != id {
							linked.Items = append(linked.Items, o.ID)
						}
					}
				}
				conn.SendResult(m.ID, pyval.DictOf("linked_devices", linked))
				return nil
			}},
		{Type: "config/device_registry/update", Admin: true, Fields: []schema.Field{
			F(Opt("area_id"), strOrNone), F(Req("device_id"), str), F(Opt("disabled_by"), oneOf("user", "expected 'user' or None")),
			F(Opt("labels"), strList), F(Opt("name_by_user"), strOrNone),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			id := m.Str("device_id")
			if c.isComposite(id) {
				conn.SendError(m.ID, wsapi.ErrNotAllowed, "Cannot update a composite device")
				return nil
			}
			d := dr.Get(id)
			if d == nil {
				conn.SendError(m.ID, wsapi.ErrNotFound, "Device not found")
				return nil
			}
			var labels registry.Opt[[]string]
			if m.Has("labels") {
				labels = registry.Set(c.existingLabels(m.Get("labels")))
			}
			var e *registry.DeviceEntry
			var err error
			if d.IsChild() {
				e, err = dr.UpdateChildDevice(id, registry.ChildDeviceUpdate{AreaID: optStr(m, "area_id"),
					DisabledBy: optStr(m, "disabled_by"), Labels: labels, NameByUser: optStr(m, "name_by_user")})
			} else {
				e, err = dr.UpdateDevice(id, registry.DeviceUpdate{AreaID: optStr(m, "area_id"),
					DisabledBy: optStr(m, "disabled_by"), Labels: labels, NameByUser: optStr(m, "name_by_user")})
			}
			if err != nil {
				return err
			}
			conn.SendResult(m.ID, e.DictRepr())
			return nil
		}},
		{Type: "config/device_registry/remove", Admin: true, Async: true, Fields: []schema.Field{F(Req("device_id"), str)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error { return c.removeDevice(conn, m, nil) }},
		{Type: "config/device_registry/remove_config_entry", Admin: true, Async: true, Fields: []schema.Field{
			F(Req("config_entry_id"), str), F(Req("device_id"), str),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.Log.Warn("The websocket command config/device_registry/remove_config_entry is deprecated and will be removed in Home Assistant 2027.9; use config/device_registry/remove instead")
			ce := m.Str("config_entry_id")
			return c.removeDevice(conn, m, &ce)
		}},

		{Type: "config/entity_registry/list", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.Send(rawResultList(m.ID, rawList(er.List(), entityPartial, nil)))
			return nil
		}},
		{Type: "config/entity_registry/list_for_display", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, pyval.DictOf("entity_categories", pyval.RawJSON(entityCategoriesJSON),
				"entities", rawList(er.List(), entityDisplay, func(e *registry.EntityEntry) bool { return e.DisabledBy == nil })))
			return nil
		}},
		{Type: "config/entity_registry/get", Fields: []schema.Field{F(Req("entity_id"), entity.ID)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				e := er.Get(m.Str("entity_id"))
				if e == nil || e.EntityID != m.Str("entity_id") {
					conn.SendError(m.ID, wsapi.ErrNotFound, "Entity not found")
					return nil
				}
				conn.SendResult(m.ID, entityExtended(e))
				return nil
			}},
		{Type: "config/entity_registry/get_entries", Fields: []schema.Field{F(Req("entity_ids"), entity.EntityIDs)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				out := pyval.NewDict()
				for _, id := range strs(m.Get("entity_ids")) {
					var v any
					if e := er.Get(id); e != nil && e.EntityID == id {
						v = entityExtended(e)
					}
					_ = out.Set(id, v)
				}
				conn.SendResult(m.ID, out)
				return nil
			}},
		{Type: "config/entity_registry/update", Admin: true, Fields: []schema.Field{
			F(Req("entity_id"), entity.ID), F(Opt("aliases"), schema.ListOf(strOrNone)),
			F(Opt("area_id"), strOrNone), F(Opt("categories"), slugKeys), F(Opt("device_class"), strOrNone),
			F(Opt("icon"), strOrNone), F(Opt("labels"), strList), F(Opt("name"), strOrNone),
			F(Opt("new_entity_id"), str), F(Opt("disabled_by"), oneOf("user", "not a valid value")),
			F(Opt("hidden_by"), oneOf("user", "not a valid value")),
			F(schema.Inclusive("options_domain", "entity_option"), str),
			F(schema.Inclusive("options", "entity_option"), orNone(dictValidator)),
		}, Handler: c.updateEntity},
		{Type: "config/entity_registry/remove", Admin: true, Fields: []schema.Field{F(Req("entity_id"), entity.ID)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				if e := er.Get(m.Str("entity_id")); e == nil || e.EntityID != m.Str("entity_id") {
					conn.SendError(m.ID, wsapi.ErrNotFound, "Entity not found")
					return nil
				}
				er.Remove(m.Str("entity_id"))
				conn.SendResult(m.ID, nil)
				return nil
			}},
		{Type: "config/entity_registry/get_automatic_entity_ids", Fields: []schema.Field{
			F(Req("entity_ids"), entity.EntityIDs), F(Opt("overrides"), overridesValidator),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			overrides, _ := m.Get("overrides").(*pyval.Dict)
			out := pyval.NewDict()
			var reserved []string
			for _, id := range strs(m.Get("entity_ids")) {
				e := er.Get(id)
				if e == nil || e.EntityID != id {
					_ = out.Set(id, nil)
					continue
				}
				var area, name registry.Opt[*string]
				if overrides != nil {
					if ov, ok := overrides.GetStr(id); ok {
						od := ov.(*pyval.Dict)
						area, name = optFromDict(od, "area_id"), optFromDict(od, "name")
					}
				}
				newID, err := er.RegenerateEntityID(e, area, name, reserved)
				if err != nil {
					return err
				}
				_ = out.Set(id, newID)
				reserved = append(reserved, newID)
			}
			conn.SendResult(m.ID, out)
			return nil
		}},
		{Type: "config/entity_registry/settings/get", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, pyval.DictOf("entity_id_parts", entityIDParts(er.EntityIDParts())))
			return nil
		}},
		{Type: "config/entity_registry/settings/update", Admin: true, Fields: []schema.Field{
			F(Opt("entity_id_parts"), entityNameParts),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			if m.Has("entity_id_parts") {
				er.UpdateSettings(strs(m.Get("entity_id_parts")))
			}
			conn.SendResult(m.ID, pyval.DictOf("entity_id_parts", entityIDParts(er.EntityIDParts())))
			return nil
		}},
	}
	for _, cmd := range cmds {
		ws.Register(cmd)
	}
}

// dictValidator is probatio's bare dict type check.
func dictValidator(v any) (any, error) {
	if _, ok := v.(*pyval.Dict); !ok {
		return nil, schema.Errorf("expected dict")
	}
	return v, nil
}

var overrideFields = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("area_id"), strOrNone), schema.F(schema.Optional("name"), strOrNone)).Validate

// overridesValidator is {cv.entity_id: {area_id, name}}.
func overridesValidator(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("expected dict")
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, val := d.At(i)
		id, err := entity.ID(k)
		if err != nil {
			return nil, schema.Errorf("extra keys not allowed")
		}
		ov, err := overrideFields(val)
		if err != nil {
			return nil, err
		}
		_ = out.Set(id, ov)
	}
	return out, nil
}

func optFromDict(d *pyval.Dict, key string) registry.Opt[*string] {
	v, ok := d.GetStr(key)
	if !ok {
		return registry.Opt[*string]{}
	}
	if s, ok := v.(string); ok {
		return registry.Str(s)
	}
	return registry.Null()
}

// updateEntity is websocket_update_entity.
func (c *Component) updateEntity(conn *wsapi.Conn, m *wsapi.Msg) error {
	er := c.reg.Entities
	id := m.Str("entity_id")
	e := er.Get(id)
	if e == nil || e.EntityID != id {
		conn.SendError(m.ID, wsapi.ErrNotFound, "Entity not found")
		return nil
	}
	u := registry.EntityUpdate{AreaID: optStr(m, "area_id"), DeviceClass: optStr(m, "device_class"),
		DisabledBy: optStr(m, "disabled_by"), HiddenBy: optStr(m, "hidden_by"), Icon: optStr(m, "icon"),
		Name: optStr(m, "name")}
	changed := u.AreaID.IsSet() || u.DeviceClass.IsSet() || u.DisabledBy.IsSet() || u.HiddenBy.IsSet() ||
		u.Icon.IsSet() || u.Name.IsSet()
	if m.Has("new_entity_id") {
		u.NewEntityID, changed = registry.Set(m.Str("new_entity_id")), true
	}
	if m.Has("aliases") {
		var al []*string
		for _, a := range m.Get("aliases").(*pyval.List).Items {
			if a == nil {
				al = append(al, nil) // COMPUTED_NAME
			} else if s := strings.TrimSpace(a.(string)); s != "" {
				al = append(al, &s)
			}
		}
		u.Aliases, changed = registry.Set(al), true
	}
	if m.Has("labels") {
		u.Labels, changed = registry.Set(c.existingLabels(m.Get("labels"))), true
	}
	if m.Has("categories") {
		cats := dictOrEmpty(e.Categories).Copy()
		upd := m.Get("categories").(*pyval.Dict)
		for i := range upd.Len() {
			scope, cat := upd.At(i)
			if _, has := cats.Get(scope); has && cat == nil {
				cats.Delete(scope)
			} else if cat != nil {
				_ = cats.Set(scope, cat)
			}
		}
		u.Categories, changed = registry.Set(cats), true
	}
	wasDisabled := e.DisabledBy != nil
	var err error
	if changed {
		if e, err = er.UpdateEntity(id, u); err != nil {
			return regError(conn, m.ID, err, "invalid_info")
		}
	}
	if m.Has("new_entity_id") {
		id = m.Str("new_entity_id")
	}
	if m.Has("options_domain") {
		opts, _ := m.Get("options").(*pyval.Dict)
		if e, err = er.UpdateEntityOptions(id, m.Str("options_domain"), opts); err != nil {
			return regError(conn, m.ID, err, "invalid_info")
		}
	}
	res := pyval.DictOf("entity_entry", entityExtended(e))
	if wasDisabled && e.DisabledBy == nil {
		if e.ConfigEntryID == nil {
			_ = res.Set("require_restart", true)
		} else {
			requireRestart := false
			if c.entries != nil {
				if entry := c.entries.Entry(*e.ConfigEntryID); entry != nil {
					if !entry.SupportsUnload() {
						requireRestart = true
					} else if st, _ := entry.State(); st == configentries.Loaded {
						_ = c.entries.ScheduleReload(*e.ConfigEntryID)
					}
				}
			}
			if requireRestart {
				_ = res.Set("require_restart", true)
			} else {
				_ = res.Set("reload_delay", int64(reloadAfterUpdateDelay))
			}
		}
	}
	conn.SendResult(m.ID, res)
	return nil
}

// removeDevice is _async_remove_device.
func (c *Component) removeDevice(conn *wsapi.Conn, m *wsapi.Msg, expectedEntry *string) error {
	id := m.Str("device_id")
	if c.isComposite(id) {
		return &core.HomeAssistantError{Msg: "Cannot remove a composite device"}
	}
	d := c.reg.Devices.Get(id)
	if d == nil {
		return &core.HomeAssistantError{Msg: "Unknown device"}
	}
	if expectedEntry != nil && *expectedEntry != d.ConfigEntryID {
		return &core.HomeAssistantError{Msg: "Config entry not in device"}
	}
	if c.entries == nil {
		return &core.HomeAssistantError{Msg: "Unknown config entry"}
	}
	if err := c.entries.RemoveConfigEntryDevice(context.Background(), d.ConfigEntryID, id); err != nil {
		return err
	}
	// The integration might have removed the device already.
	if c.reg.Devices.Get(id) != nil {
		if err := c.reg.Devices.RemoveDevice(id); err != nil {
			return err
		}
	}
	conn.SendResult(m.ID, nil)
	return nil
}
