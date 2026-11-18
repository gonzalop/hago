package config

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Validators shared by the registry commands.
var (
	str = schema.Str
	// strOrNone is probatio.Any(str, None).
	strOrNone = orNone(schema.Str)
	strList   = schema.ListOf(schema.Str)
)

// orNone is probatio.Any(v, None): a failed type check reads
// "expected <type> or None".
func orNone(v schema.Validator) schema.Validator {
	return func(x any) (any, error) {
		if x == nil {
			return nil, nil
		}
		out, err := v(x)
		var iv *schema.Invalid
		if errors.As(err, &iv) && len(iv.Path) == 0 && strings.HasPrefix(iv.Msg, "expected ") {
			return nil, schema.Errorf(iv.Msg + " or None")
		}
		return out, err
	}
}

// listValidator is probatio's bare list type check.
func listValidator(v any) (any, error) {
	if _, ok := v.(*pyval.List); !ok {
		return nil, schema.Errorf("expected list")
	}
	return v, nil
}

// icon is cv.icon.
func icon(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(s.(string), ":") {
		return nil, schema.Errorf(`Icons should be specified in the form "prefix:name"`)
	}
	return s, nil
}

var colorHex = regexp.MustCompile(`(?i)^#[0-9A-F]{6}$`)

// labelThemeColors is SUPPORTED_LABEL_THEME_COLORS.
var labelThemeColors = []string{"primary", "accent", "disabled", "red", "pink", "purple", "deep-purple", "indigo",
	"blue", "light-blue", "cyan", "teal", "green", "light-green", "lime", "yellow", "amber", "orange", "deep-orange",
	"brown", "light-grey", "grey", "dark-grey", "blue-grey", "black", "white"}

// labelColor is Any(cv.color_hex, In(SUPPORTED_LABEL_THEME_COLORS), None).
func labelColor(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if s := pyval.Str(v); colorHex.MatchString(s) {
		return s, nil
	}
	if s, ok := v.(string); ok {
		if slices.Contains(labelThemeColors, s) {
			return s, nil
		}
	}
	return nil, schema.Errorf("Color should be in the format #RRGGBB")
}

func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func strsList(xs []string) *pyval.List {
	l := pyval.NewList()
	for _, x := range xs {
		l.Items = append(l.Items, x)
	}
	return l
}

// optStr maps a message key to an Opt: unset when absent, None or a
// string.
func optStr(m *wsapi.Msg, key string) registry.Opt[*string] {
	if !m.Has(key) {
		return registry.Opt[*string]{}
	}
	if v := m.Get(key); v != nil {
		return registry.Str(v.(string))
	}
	return registry.Null()
}

// aliases is the set of stripped, non-empty aliases (first-seen order).
func aliases(v any) []string {
	var out []string
	seen := map[string]bool{}
	for _, x := range strs(v) {
		if s := strings.TrimSpace(x); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// existingLabels is set(labels) minus async_get_missing_label_ids.
func (c *Component) existingLabels(v any) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, l := range strs(v) {
		if !seen[l] && c.reg.Labels.Get(l) != nil {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// regError reports a registry ValueError as invalid_info; other errors go
// to the default handling.
func regError(conn *wsapi.Conn, id int64, err error, code string) error {
	var re *registry.Error
	if errors.As(err, &re) && re.Kind == "ValueError" {
		conn.SendError(id, code, err.Error())
		return nil
	}
	return err
}

func isKeyError(err error) bool {
	var re *registry.Error
	return errors.As(err, &re) && re.Kind == "KeyError"
}

func areaJSON(e *registry.AreaEntry) *pyval.Dict {
	return pyval.DictOf(
		"aliases", strsList(e.Aliases), "area_id", e.ID, "floor_id", nullable(e.FloorID),
		"humidity_entity_id", nullable(e.HumidityEntityID), "icon", nullable(e.Icon),
		"labels", strsList(e.Labels), "name", e.Name, "picture", nullable(e.Picture),
		"temperature_entity_id", nullable(e.TemperatureEntityID),
		"created_at", core.Timestamp(e.CreatedAt), "modified_at", core.Timestamp(e.ModifiedAt),
	)
}

func floorJSON(e *registry.FloorEntry) *pyval.Dict {
	var level any
	if e.Level != nil {
		level = *e.Level
	}
	return pyval.DictOf(
		"aliases", strsList(e.Aliases), "created_at", core.Timestamp(e.CreatedAt), "floor_id", e.FloorID,
		"icon", nullable(e.Icon), "level", level, "name", e.Name, "modified_at", core.Timestamp(e.ModifiedAt),
	)
}

func labelJSON(e *registry.LabelEntry) *pyval.Dict {
	return pyval.DictOf(
		"color", nullable(e.Color), "created_at", core.Timestamp(e.CreatedAt), "description", nullable(e.Description),
		"icon", nullable(e.Icon), "label_id", e.LabelID, "name", e.Name, "modified_at", core.Timestamp(e.ModifiedAt),
	)
}

func categoryJSON(e *registry.CategoryEntry) *pyval.Dict {
	return pyval.DictOf(
		"category_id", e.CategoryID, "created_at", core.Timestamp(e.CreatedAt), "icon", nullable(e.Icon),
		"modified_at", core.Timestamp(e.ModifiedAt), "name", e.Name,
	)
}

func list[T any](items []T, f func(T) *pyval.Dict) *pyval.List {
	l := pyval.NewList()
	for _, it := range items {
		l.Items = append(l.Items, f(it))
	}
	return l
}

func ptr(m *wsapi.Msg, key string) *string {
	if v, ok := m.Get(key).(string); ok {
		return &v
	}
	return nil
}

func (c *Component) registerRegistries(ws *wsapi.API) {
	F, Opt, Req := schema.F, schema.Optional, schema.Required
	cmds := []*wsapi.Command{
		{Type: "config/area_registry/list", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, list(c.reg.Areas.List(), areaJSON))
			return nil
		}},
		{Type: "config/area_registry/create", Admin: true, Fields: []schema.Field{
			F(Opt("aliases"), listValidator), F(Opt("floor_id"), str), F(Opt("humidity_entity_id"), strOrNone),
			F(Opt("icon"), str), F(Opt("labels"), strList), F(Req("name"), str), F(Opt("picture"), strOrNone),
			F(Opt("temperature_entity_id"), strOrNone),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			o := registry.AreaCreate{FloorID: ptr(m, "floor_id"), HumidityEntityID: ptr(m, "humidity_entity_id"),
				Icon: ptr(m, "icon"), Picture: ptr(m, "picture"), TemperatureEntityID: ptr(m, "temperature_entity_id")}
			if m.Has("aliases") {
				o.Aliases = aliases(m.Get("aliases"))
			}
			if m.Has("labels") {
				o.Labels = c.existingLabels(m.Get("labels"))
			}
			e, err := c.reg.Areas.Create(m.Str("name"), o)
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, areaJSON(e))
			return nil
		}},
		{Type: "config/area_registry/delete", Admin: true, Fields: []schema.Field{F(Req("area_id"), str)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				if err := c.reg.Areas.Delete(m.Str("area_id")); isKeyError(err) {
					conn.SendError(m.ID, "invalid_info", "Area ID doesn't exist")
				} else if err != nil {
					return err
				} else {
					conn.SendResult(m.ID, "success")
				}
				return nil
			}},
		{Type: "config/area_registry/update", Admin: true, Fields: []schema.Field{
			F(Opt("aliases"), listValidator), F(Req("area_id"), str), F(Opt("floor_id"), strOrNone),
			F(Opt("humidity_entity_id"), strOrNone), F(Opt("icon"), strOrNone), F(Opt("labels"), strList),
			F(Opt("name"), str), F(Opt("picture"), strOrNone), F(Opt("temperature_entity_id"), strOrNone),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			u := registry.AreaUpdate{FloorID: optStr(m, "floor_id"), HumidityEntityID: optStr(m, "humidity_entity_id"),
				Icon: optStr(m, "icon"), Picture: optStr(m, "picture"), TemperatureEntityID: optStr(m, "temperature_entity_id")}
			if m.Has("aliases") {
				u.Aliases = registry.Set(aliases(m.Get("aliases")))
			}
			if m.Has("labels") {
				u.Labels = registry.Set(c.existingLabels(m.Get("labels")))
			}
			if m.Has("name") {
				u.Name = registry.Set(m.Str("name"))
			}
			e, err := c.reg.Areas.Update(m.Str("area_id"), u)
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, areaJSON(e))
			return nil
		}},
		{Type: "config/area_registry/reorder", Admin: true, Fields: []schema.Field{F(Req("area_ids"), strList)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				if err := c.reg.Areas.Reorder(strs(m.Get("area_ids"))); err != nil {
					return regError(conn, m.ID, err, wsapi.ErrInvalidFormat)
				}
				conn.SendResult(m.ID, nil)
				return nil
			}},

		{Type: "config/floor_registry/list", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, list(c.reg.Floors.List(), floorJSON))
			return nil
		}},
		{Type: "config/floor_registry/create", Admin: true, Fields: []schema.Field{
			F(Req("name"), str), F(Opt("aliases"), listValidator), F(Opt("icon"), strOrNone), F(Opt("level"), orNone(schema.Int)),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			o := registry.FloorCreate{Icon: ptr(m, "icon")}
			if lv, ok := m.Get("level").(int64); ok {
				o.Level = &lv
			}
			if m.Has("aliases") {
				o.Aliases = aliases(m.Get("aliases"))
			}
			e, err := c.reg.Floors.Create(m.Str("name"), o)
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, floorJSON(e))
			return nil
		}},
		{Type: "config/floor_registry/delete", Admin: true, Fields: []schema.Field{F(Req("floor_id"), str)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				if err := c.reg.Floors.Delete(m.Str("floor_id")); isKeyError(err) {
					conn.SendError(m.ID, "invalid_info", "Floor ID doesn't exist")
				} else if err != nil {
					return err
				} else {
					conn.SendResult(m.ID, nil)
				}
				return nil
			}},
		{Type: "config/floor_registry/update", Admin: true, Fields: []schema.Field{
			F(Req("floor_id"), str), F(Opt("aliases"), listValidator), F(Opt("icon"), strOrNone),
			F(Opt("level"), orNone(schema.Int)), F(Opt("name"), str),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			u := registry.FloorUpdate{Icon: optStr(m, "icon")}
			if m.Has("aliases") {
				u.Aliases = registry.Set(aliases(m.Get("aliases")))
			}
			if m.Has("level") {
				var lv *int64
				if v, ok := m.Get("level").(int64); ok {
					lv = &v
				}
				u.Level = registry.Set(lv)
			}
			if m.Has("name") {
				u.Name = registry.Set(m.Str("name"))
			}
			e, err := c.reg.Floors.Update(m.Str("floor_id"), u)
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, floorJSON(e))
			return nil
		}},
		{Type: "config/floor_registry/reorder", Admin: true, Fields: []schema.Field{F(Req("floor_ids"), strList)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				if err := c.reg.Floors.Reorder(strs(m.Get("floor_ids"))); err != nil {
					return regError(conn, m.ID, err, wsapi.ErrInvalidFormat)
				}
				conn.SendResult(m.ID, nil)
				return nil
			}},

		{Type: "config/label_registry/list", Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, list(c.reg.Labels.List(), labelJSON))
			return nil
		}},
		{Type: "config/label_registry/create", Admin: true, Fields: []schema.Field{
			F(Req("name"), str), F(Opt("color"), labelColor), F(Opt("description"), strOrNone), F(Opt("icon"), orNone(icon)),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			e, err := c.reg.Labels.Create(m.Str("name"), registry.LabelCreate{
				Color: ptr(m, "color"), Description: ptr(m, "description"), Icon: ptr(m, "icon")})
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, labelJSON(e))
			return nil
		}},
		{Type: "config/label_registry/delete", Admin: true, Fields: []schema.Field{F(Req("label_id"), str)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				if err := c.reg.Labels.Delete(m.Str("label_id")); isKeyError(err) {
					conn.SendError(m.ID, "invalid_info", "Label ID doesn't exist")
				} else if err != nil {
					return err
				} else {
					conn.SendResult(m.ID, nil)
				}
				return nil
			}},
		{Type: "config/label_registry/update", Admin: true, Fields: []schema.Field{
			F(Req("label_id"), str), F(Opt("color"), labelColor), F(Opt("description"), strOrNone),
			F(Opt("icon"), orNone(icon)), F(Opt("name"), str),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			u := registry.LabelUpdate{Color: optStr(m, "color"), Description: optStr(m, "description"), Icon: optStr(m, "icon")}
			if m.Has("name") {
				u.Name = registry.Set(m.Str("name"))
			}
			e, err := c.reg.Labels.Update(m.Str("label_id"), u)
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, labelJSON(e))
			return nil
		}},

		{Type: "config/category_registry/list", Fields: []schema.Field{F(Req("scope"), str)},
			Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
				conn.SendResult(m.ID, list(c.reg.Categories.List(m.Str("scope")), categoryJSON))
				return nil
			}},
		{Type: "config/category_registry/create", Admin: true, Fields: []schema.Field{
			F(Req("scope"), str), F(Req("name"), str), F(Opt("icon"), orNone(icon)),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			e, err := c.reg.Categories.Create(m.Str("scope"), m.Str("name"), ptr(m, "icon"))
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, categoryJSON(e))
			return nil
		}},
		{Type: "config/category_registry/delete", Admin: true, Fields: []schema.Field{
			F(Req("scope"), str), F(Req("category_id"), str),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			if err := c.reg.Categories.Delete(m.Str("scope"), m.Str("category_id")); isKeyError(err) {
				conn.SendError(m.ID, "invalid_info", "Category ID doesn't exist")
			} else if err != nil {
				return err
			} else {
				conn.SendResult(m.ID, nil)
			}
			return nil
		}},
		{Type: "config/category_registry/update", Admin: true, Fields: []schema.Field{
			F(Req("scope"), str), F(Req("category_id"), str), F(Opt("name"), str), F(Opt("icon"), orNone(icon)),
		}, Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			u := registry.CategoryUpdate{Icon: optStr(m, "icon")}
			if m.Has("name") {
				u.Name = registry.Set(m.Str("name"))
			}
			e, err := c.reg.Categories.Update(m.Str("scope"), m.Str("category_id"), u)
			if isKeyError(err) {
				conn.SendError(m.ID, "invalid_info", "Category ID doesn't exist")
				return nil
			}
			if err != nil {
				return regError(conn, m.ID, err, "invalid_info")
			}
			conn.SendResult(m.ID, categoryJSON(e))
			return nil
		}},
	}
	for _, cmd := range cmds {
		ws.Register(cmd)
	}
}
