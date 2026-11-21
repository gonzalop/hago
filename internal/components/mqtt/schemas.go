package mqtt

// This file is HA's components/mqtt/schemas.py and config.py, and the
// validators of util.py the platforms use.

import (
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// const.py defaults.
const (
	availabilityAll        = "all"
	availabilityAny        = "any"
	availabilityLatest     = "latest"
	defaultPayloadAvail    = "online"
	defaultPayloadNotAvail = "offline"
	defaultEncoding        = "utf-8"
	payloadNone            = "None"
	maxLengthState         = 255
)

// entityPlatforms is ENTITY_PLATFORMS.
var entityPlatforms = platforms

// supportedComponents is SUPPORTED_COMPONENTS, in HA's order (the
// discovery subscriptions follow it).
var supportedComponents = []string{
	"alarm_control_panel", "binary_sensor", "button", "camera", "climate", "cover", "date", "datetime",
	"device_automation", "device_tracker", "event", "fan", "humidifier", "image", "infrared", "lawn_mower",
	"light", "lock", "notify", "number", "scene", "siren", "select", "sensor", "switch", "tag", "text", "time",
	"update", "vacuum", "valve", "water_heater",
}

// sharedOptions is SHARED_OPTIONS: device discovery options a component
// inherits unless it sets them.
var sharedOptions = []string{
	"availability", "availability_mode", "availability_template", "availability_topic", "command_topic",
	"encoding", "message_expiry_interval", "payload_available", "payload_not_available", "state_topic", "qos",
}

// tmpl is a validated template option (cv.template): the source, compiled
// once to check it.
type tmpl struct {
	src    string
	static bool
	// renders counts async_render_with_possible_json_value calls, for
	// Template.__repr__.
	renders atomic.Int64
}

// String is Template.__repr__.
func (t *tmpl) String() string {
	return fmt.Sprintf("Template<template=(%s) renders=%d>", t.src, t.renders.Load())
}

// templateV is cv.template.
func templateV(env *template.Env) schema.Validator {
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return nil, schema.Errorf("template value is None")
		case *pyval.List, *pyval.Dict:
			return nil, schema.Errorf("template value should be a string")
		case *tmpl:
			return v, nil
		}
		src := pyval.Str(v)
		t := &tmpl{src: strings.TrimSpace(src), static: !template.IsTemplateString(src)}
		if !t.static && env != nil {
			if _, err := env.Compile(t.src); err != nil {
				return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
			}
		}
		return t, nil
	}
}

// validEncoding is valid_encoding.
//
// shortcut: only the codecs hago decodes are known (utf-8, ascii and
// latin-1 under their usual names); HA takes any Python codec.
func validEncoding(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	enc := s.(string)
	if enc == "" || codec(enc) != "" {
		return enc, nil
	}
	return nil, schema.Errorf("Unknown payload encoding '" + enc + "'")
}

// codec normalizes a Python codec name to utf-8, ascii or latin-1, "" when
// unknown.
func codec(name string) string {
	n := strings.ReplaceAll(strings.ToLower(name), "-", "_")
	switch n {
	case "utf_8", "utf8", "u8", "utf", "cp65001":
		return "utf-8"
	case "ascii", "us_ascii", "646":
		return "ascii"
	case "latin_1", "latin1", "latin", "l1", "iso_8859_1", "iso8859_1", "8859", "cp819":
		return "latin-1"
	}
	return ""
}

// decode is bytes.decode(encoding); ok is false on a decode error.
func decode(b []byte, encoding string) (string, bool) {
	switch codec(encoding) {
	case "ascii":
		for _, c := range b {
			if c >= 0x80 {
				return "", false
			}
		}
		return string(b), true
	case "latin-1":
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r), true
	}
	if !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

// entityCategories is ENTITY_CATEGORIES_SCHEMA.
var entityCategories = schema.CoerceEnum("EntityCategory", "config", "diagnostic")

// entityCategoryWithoutConfig is entity_category_without_config.
func entityCategoryWithoutConfig(v any) (any, error) {
	out, err := entityCategories(v)
	if err != nil {
		return nil, err
	}
	if out == "config" {
		return nil, schema.Errorf("Entity category 'config' is not supported by this platform. Valid options are: diagnostic")
	}
	return out, nil
}

// configurationURL is cv.configuration_url.
func configurationURL(v any) (any, error) {
	s := strings.TrimSpace(pyval.Str(v))
	if u, err := url.Parse(s); err == nil && u.Scheme == "homeassistant" {
		return s, nil
	}
	return schema.URL(v)
}

// validMessageExpiryInterval is valid_message_expiry_interval.
func validMessageExpiryInterval(v any) (any, error) {
	if _, ok := v.(int64); ok {
		return schema.PositiveInt(v)
	}
	out, err := schema.All(schema.TimePeriodDict, positivePeriod)(v)
	if err != nil {
		return nil, err
	}
	return int64(out.(pyval.TimeDelta).Duration().Seconds()), nil
}

func positivePeriod(v any) (any, error) {
	if td, ok := v.(pyval.TimeDelta); ok && td.Duration() < 0 {
		return nil, schema.Errorf("Time period should be positive")
	}
	return v, nil
}

func f(k schema.Key, v schema.Validator) schema.Field { return schema.F(k, v) }

var (
	optional = schema.Optional
	def      = schema.Default
	str      = schema.String
)

// availabilitySchema is _MQTT_AVAILABILITY_SCHEMA.
func availabilityFields(env *template.Env) []schema.Field {
	item := schema.NewDict(schema.PreventExtra,
		f(schema.Required("topic"), validSubscribeTopic),
		f(def("payload_available", defaultPayloadAvail), str),
		f(def("payload_not_available", defaultPayloadNotAvail), str),
		f(optional("value_template"), templateV(env)),
	)
	return []schema.Field{
		f(schema.Exclusive("availability_topic", "availability"), validSubscribeTopic),
		f(optional("availability_template"), templateV(env)),
		f(def("payload_available", defaultPayloadAvail), str),
		f(def("payload_not_available", defaultPayloadNotAvail), str),
		f(def("availability_mode", availabilityLatest), schema.All(str, schema.InStr(availabilityAll, availabilityAny, availabilityLatest))),
		f(schema.Exclusive("availability", "availability"), schema.All(schema.EnsureList, schema.ListOf(item.Validate))),
	}
}

// deviceInfoFields is _MQTT_DEVICE_INFO_SCHEMA_BASE.
var deviceInfoFields = []schema.Field{
	f(schema.Default("identifiers", pyval.NewList()), schema.All(schema.EnsureList, schema.ListOf(str))),
	f(schema.Default("connections", pyval.NewList()), schema.All(schema.EnsureList,
		schema.ListOf(schema.All(schema.Length(2, 2), schema.ListOf(str))))),
	f(optional("manufacturer"), str),
	f(optional("model"), str),
	f(optional("model_id"), str),
	f(optional("name"), str),
	f(optional("hw_version"), str),
	f(optional("serial_number"), str),
	f(optional("sw_version"), str),
	f(optional("via_device"), str),
	f(optional("suggested_area"), str),
	f(optional("configuration_url"), configurationURL),
}

// deviceInfoSchema is MQTT_DEVICE_INFO_SCHEMA; withChild adds child_device
// (MQTT_ENTITY_DEVICE_INFO_SCHEMA).
func deviceInfoSchema(withChild bool, log *slog.Logger) schema.Validator {
	fields := slices.Clone(deviceInfoFields)
	if withChild {
		fields = append(fields, f(optional("child_device"), childDeviceSchema.Validate))
	}
	d := schema.NewDict(schema.PreventExtra, fields...)
	return schema.All(dropViaHub, d.Validate, hasIdentifier, removeSelfVia(log))
}

// dropViaHub is cv.removed("via_hub", raise_if_present=False).
//
// shortcut: the deprecation warning is not logged.
func dropViaHub(v any) (any, error) {
	if d, ok := v.(*pyval.Dict); ok {
		if _, has := d.GetStr("via_hub"); has {
			d = d.Copy()
			d.Delete("via_hub")
			return d, nil
		}
	}
	return v, nil
}

// childDeviceSchema is MQTT_ENTITY_CHILD_DEVICE_INFO_SCHEMA.
var childDeviceSchema = schema.NewDict(schema.PreventExtra,
	f(schema.Required("identifiers"), schema.All(schema.EnsureList, schema.ListOf(str), schema.Length(1, -1))),
	f(optional("name"), str),
)

// hasIdentifier is validate_device_has_at_least_one_identifier.
func hasIdentifier(v any) (any, error) {
	d := v.(*pyval.Dict)
	if listLen(d, "identifiers") > 0 || listLen(d, "connections") > 0 {
		return v, nil
	}
	return nil, schema.Errorf("Device must have at least one identifying value in 'identifiers' and/or 'connections'")
}

// removeSelfVia is remove_self_referencing_via_device.
func removeSelfVia(log *slog.Logger) schema.Validator {
	return func(v any) (any, error) {
		d := v.(*pyval.Dict)
		via, ok := d.GetStr("via_device")
		if !ok || !slices.Contains(strList(d, "identifiers"), via.(string)) {
			return v, nil
		}
		log.Warn("The device with identifiers " + pyval.Repr(must(d.GetStr("identifiers"))) + " has via_device '" + via.(string) +
			"' that references the device itself, the via_device is ignored. A device can not be its own via device, " +
			"update the device configuration to remove or correct via_device")
		d = d.Copy()
		d.Delete("via_device")
		return d, nil
	}
}

// originSchema is MQTT_ORIGIN_INFO_SCHEMA.
var originSchema = schema.NewDict(schema.PreventExtra,
	f(schema.Required("name"), str),
	f(optional("sw_version"), str),
	f(optional("support_url"), configurationURL),
).Validate

// entityCommonFields is MQTT_ENTITY_COMMON_SCHEMA.
func entityCommonFields(env *template.Env, log *slog.Logger) []schema.Field {
	return append(availabilityFields(env),
		f(optional("device"), deviceInfoSchema(true, log)),
		f(optional("entity_picture"), schema.URL),
		f(optional("origin"), originSchema),
		f(def("enabled_by_default", true), schema.Boolean),
		f(optional("entity_category"), entityCategories),
		f(optional("icon"), schema.Icon),
		f(optional("json_attributes_topic"), validSubscribeTopic),
		f(optional("json_attributes_template"), templateV(env)),
		f(optional("default_entity_id"), str),
		f(optional("message_expiry_interval"), validMessageExpiryInterval),
		f(optional("unique_id"), str),
		f(def("visible_by_default", true), schema.Boolean),
	)
}

// roFields is MQTT_RO_SCHEMA (with SCHEMA_BASE).
func roFields(env *template.Env) []schema.Field {
	return []schema.Field{
		f(def("qos", int64(0)), validQoS),
		f(def("encoding", defaultEncoding), validEncoding),
		f(optional("group"), schema.All(schema.EnsureList, schema.ListOf(str))),
		f(schema.Required("state_topic"), validSubscribeTopic),
		f(optional("value_template"), templateV(env)),
	}
}

// childDeviceHasUniqueID is validate_child_device_has_unique_id.
func childDeviceHasUniqueID(v any) (any, error) {
	d := v.(*pyval.Dict)
	if dev, ok := d.GetStr("device"); ok {
		if _, child := dev.(*pyval.Dict).GetStr("child_device"); child {
			if _, ok := d.GetStr("unique_id"); !ok {
				return nil, schema.Errorf("'unique_id' is required when a 'child_device' is configured")
			}
		}
	}
	return v, nil
}

// componentSchema is _COMPONENT_CONFIG_SCHEMA (child is
// _CHILD_DEVICE_COMPONENT_CONFIG_SCHEMA).
func componentSchema(child bool) schema.Validator {
	allowed := supportedComponents
	if child {
		allowed = entityPlatforms
	}
	return schema.All(schema.NewDict(schema.AllowExtra, f(schema.Required("platform"), schema.InStr(allowed...))).Validate,
		func(v any) (any, error) {
			d := v.(*pyval.Dict)
			p, _ := d.GetStr("platform")
			if slices.Contains(entityPlatforms, p.(string)) && d.Len() > 1 {
				if _, ok := d.GetStr("unique_id"); !ok {
					return nil, schema.Prepend(schema.Errorf("required key not provided"), "unique_id")
				}
				if _, err := str(must(d.GetStr("unique_id"))); err != nil {
					return nil, schema.Prepend(err, "unique_id")
				}
			}
			return v, nil
		})
}

// deviceDiscoverySchema is DEVICE_DISCOVERY_SCHEMA.
func deviceDiscoverySchema(env *template.Env, log *slog.Logger) schema.Validator {
	child := schema.NewDict(schema.PreventExtra, append(slices.Clone(childDeviceSchema.Fields),
		f(schema.Required("components"), schema.StrKeyed(componentSchema(true))))...)
	fields := append(availabilityFields(env),
		f(schema.Required("device"), deviceInfoSchema(false, log)),
		f(optional("components"), schema.StrKeyed(componentSchema(false))),
		f(optional("child_devices"), schema.ListOf(child.Validate)),
		f(schema.Required("origin"), originSchema),
		f(optional("state_topic"), validSubscribeTopic),
		f(optional("command_topic"), validPublishTopic),
		f(optional("message_expiry_interval"), validMessageExpiryInterval),
		f(optional("qos"), validQoS),
		f(optional("encoding"), validEncoding),
	)
	return schema.All(schema.NewDict(schema.PreventExtra, fields...).Validate, validateDeviceComponents)
}

// validateDeviceComponents is validate_device_discovery_components.
func validateDeviceComponents(v any) (any, error) {
	d := v.(*pyval.Dict)
	comps, hasComps := d.GetStr("components")
	children, hasChildren := d.GetStr("child_devices")
	if !hasComps && !hasChildren {
		return nil, schema.Errorf("At least one of 'components' or 'child_devices' is required")
	}
	var ids, childIDs []string
	if hasComps {
		for _, k := range comps.(*pyval.Dict).Keys() {
			ids = append(ids, k.(string))
		}
	}
	if hasChildren {
		for _, c := range children.(*pyval.List).Items {
			cd := c.(*pyval.Dict)
			for _, k := range must(cd.GetStr("components")).(*pyval.Dict).Keys() {
				ids = append(ids, k.(string))
			}
			childIDs = append(childIDs, strList(cd, "identifiers")...)
		}
	}
	if dup := duplicates(ids); len(dup) > 0 {
		return nil, schema.Errorf("Duplicate component IDs: " + strings.Join(dup, ", "))
	}
	if dup := duplicates(childIDs); len(dup) > 0 {
		return nil, schema.Errorf("Duplicate child device identifiers: " + strings.Join(dup, ", "))
	}
	own := strList(must(d.GetStr("device")).(*pyval.Dict), "identifiers")
	var shared []string
	for _, id := range childIDs {
		if slices.Contains(own, id) && !slices.Contains(shared, id) {
			shared = append(shared, id)
		}
	}
	if len(shared) > 0 {
		sort.Strings(shared)
		return nil, schema.Errorf("Child device identifiers must differ from the device identifiers: " + strings.Join(shared, ", "))
	}
	return v, nil
}

func duplicates(values []string) []string {
	n := map[string]int{}
	for _, v := range values {
		n[v]++
	}
	var out []string
	for v, c := range n {
		if c > 1 {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func listLen(d *pyval.Dict, key string) int {
	if v, ok := d.GetStr(key); ok {
		if l, ok := v.(*pyval.List); ok {
			return len(l.Items)
		}
	}
	return 0
}

func strList(d *pyval.Dict, key string) []string {
	v, _ := d.GetStr(key)
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, len(l.Items))
	for i, x := range l.Items {
		out[i] = pyval.Str(x)
	}
	return out
}
