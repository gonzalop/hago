// Package rest implements Home Assistant's RESTful integration
// (homeassistant/components/rest): top-level rest: coordinators with sensor
// and binary_sensor sub-entities, YAML platforms (sensor, binary_sensor,
// switch, notify), and the rest.reload service.
//
// shortcut: ssl_cipher_list is accepted for schema parity but Go's stdlib TLS
// defaults are used.
// shortcut: HTTP Digest Auth implements MD5 and SHA-256 auth qop; auth-int is
// not implemented.
// shortcut: response encoding supports UTF-8 and ISO-8859-1/Latin-1; other
// charsets are decoded as UTF-8.
package rest

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Domain is the rest integration domain.
const Domain = "rest"

// Defaults matching homeassistant/components/rest/const.py and data.py.
const (
	DefaultMethod           = "GET"
	DefaultVerifySSL        = true
	DefaultSSLCipherList    = "python_default"
	DefaultForceUpdate      = false
	DefaultEncoding         = "UTF-8"
	DefaultTimeout          = 10
	DefaultScanInterval     = 30 * time.Second
	DefaultSensorName       = "REST Sensor"
	DefaultBinarySensorName = "REST Binary Sensor"
	DefaultSwitchName       = "REST Switch"
	DefaultSwitchMethod     = "post"
	DefaultSwitchBodyOn     = "ON"
	DefaultSwitchBodyOff    = "OFF"
	DefaultNotifyMsgParam   = "message"
)

var (
	restMethods     = []any{"POST", "GET"}
	authMethods     = []any{"basic", "digest"}
	sslCipherLists  = []any{"python_default", "modern", "intermediate"}
	switchMethods   = []any{"post", "put", "patch"}
	notifyMethods   = []any{"POST", "GET", "POST_JSON"}
	supportedDomSet = map[string]bool{
		sensor.Domain:       true,
		binarysensor.Domain: true,
		switchcomp.Domain:   true,
		notify.Domain:       true,
	}
)

// HasPlatform reports whether the rest integration provides a YAML platform
// for domain.
func HasPlatform(domain string) bool { return supportedDomSet[domain] }

// HasConfig reports whether c has a rest: section.
func HasConfig(c *config.Config) bool {
	if c == nil || c.Data == nil {
		return false
	}
	_, ok := c.Data.GetStr(Domain)
	return ok
}

// templateValidator is cv.template: validates a Jinja template string and
// returns the string source.
func templateValidator(env *template.Env) schema.Validator {
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return nil, schema.Errorf("template value is None")
		case *pyval.List, *pyval.Dict:
			return nil, schema.Errorf("template value should be a string")
		}
		s := pyval.Str(v)
		if template.IsTemplateString(s) {
			if _, err := env.Compile(s); err != nil {
				return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
			}
		}
		return s, nil
	}
}

// templateComplex is cv.template_complex: validates templates recursively in
// dicts and lists.
func templateComplex(env *template.Env) schema.Validator {
	tv := templateValidator(env)
	var walk schema.Validator
	walk = func(v any) (any, error) {
		switch x := v.(type) {
		case *pyval.List:
			out := pyval.NewList()
			for _, it := range x.Items {
				nv, err := walk(it)
				if err != nil {
					return nil, err
				}
				out.Items = append(out.Items, nv)
			}
			return out, nil
		case *pyval.Dict:
			out := pyval.NewDict()
			for i := range x.Len() {
				k, val := x.At(i)
				nv, err := walk(val)
				if err != nil {
					return nil, err
				}
				_ = out.Set(k, nv)
			}
			return out, nil
		default:
			return tv(v)
		}
	}
	return walk
}

// ensureListCSV is cv.ensure_list_csv.
func ensureListCSV(v any) (any, error) {
	if s, ok := v.(string); ok {
		out := pyval.NewList()
		for part := range strings.SplitSeq(s, ",") {
			out.Items = append(out.Items, strings.TrimSpace(part))
		}
		return out, nil
	}
	return schema.EnsureList(v)
}

// atLeastOne requires at least one of keys to be present in a dict.
func atLeastOne(keys ...string) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a dictionary")
		}
		for _, k := range keys {
			if _, has := d.GetStr(k); has {
				return d, nil
			}
		}
		return nil, schema.Errorf("must contain at least one of " + strings.Join(keys, ", "))
	}
}

func resourceFields(tv schema.Validator) []schema.Field {
	return []schema.Field{
		schema.F(schema.Exclusive("resource", "resource"), schema.URL),
		schema.F(schema.Exclusive("resource_template", "resource"), tv),
		schema.F(schema.Optional("authentication"), schema.In(authMethods...)),
		schema.F(schema.Optional("headers"), schema.StrKeyed(tv)),
		schema.F(schema.Optional("params"), schema.StrKeyed(tv)),
		schema.F(schema.Default("method", DefaultMethod), schema.In(restMethods...)),
		schema.F(schema.Optional("username"), schema.String),
		schema.F(schema.Optional("password"), schema.String),
		schema.F(schema.Exclusive("payload", "payload"), schema.String),
		schema.F(schema.Exclusive("payload_template", "payload"), tv),
		schema.F(schema.Default("verify_ssl", DefaultVerifySSL), schema.Boolean),
		schema.F(schema.Default("ssl_cipher_list", DefaultSSLCipherList), schema.In(sslCipherLists...)),
		schema.F(schema.Default("timeout", int64(DefaultTimeout)), schema.PositiveInt),
		schema.F(schema.Default("encoding", DefaultEncoding), schema.String),
	}
}

func templateEntityBaseFields(tv schema.Validator) []schema.Field {
	return []schema.Field{
		schema.F(schema.Optional("name"), tv),
		schema.F(schema.Optional("unique_id"), schema.String),
		schema.F(schema.Optional("icon"), tv),
		schema.F(schema.Optional("picture"), tv),
		schema.F(schema.Optional("default_entity_id"), schema.String),
	}
}

func sensorFields(tv schema.Validator) []schema.Field {
	f := slices.Clone(templateEntityBaseFields(tv))
	return append(f,
		schema.F(schema.Optional("device_class"), sensor.DeviceClassesSchema),
		schema.F(schema.Optional("state_class"), sensor.StateClassesSchema),
		schema.F(schema.Optional("unit_of_measurement"), schema.String),
		schema.F(schema.Optional("suggested_display_precision"), schema.PositiveInt),
		schema.F(schema.Default("json_attributes", pyval.NewList()), ensureListCSV),
		schema.F(schema.Optional("json_attributes_path"), schema.String),
		schema.F(schema.Optional("value_template"), tv),
		schema.F(schema.Default("force_update", DefaultForceUpdate), schema.Boolean),
		schema.F(schema.Optional("availability"), tv),
	)
}

func binarySensorFields(tv schema.Validator) []schema.Field {
	f := slices.Clone(templateEntityBaseFields(tv))
	return append(f,
		schema.F(schema.Optional("device_class"), binarysensor.DeviceClassesSchema),
		schema.F(schema.Optional("value_template"), tv),
		schema.F(schema.Default("force_update", DefaultForceUpdate), schema.Boolean),
		schema.F(schema.Optional("availability"), tv),
	)
}

// ConfigSchema returns CONFIG_SCHEMA for the top-level rest: section.
func ConfigSchema(env *template.Env) schema.Validator {
	tv := templateValidator(env)
	sensorItem := schema.NewDict(schema.PreventExtra, sensorFields(tv)...).Schema()
	binarySensorItem := schema.NewDict(schema.PreventExtra, binarySensorFields(tv)...).Schema()

	combinedFields := []schema.Field{
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
	}
	combinedFields = append(combinedFields, resourceFields(tv)...)
	combinedFields = append(combinedFields,
		schema.F(schema.Optional(sensor.Domain), schema.All(schema.EnsureList, schema.ListOf(sensorItem))),
		schema.F(schema.Optional(binarysensor.Domain), schema.All(schema.EnsureList, schema.ListOf(binarySensorItem))),
	)
	combined := schema.NewDict(schema.PreventExtra, combinedFields...).Schema()
	return schema.NewDict(schema.AllowExtra,
		schema.F(schema.Optional(Domain), schema.All(
			schema.EnsureList,
			schema.RemoveFalsy,
			schema.ListOf(combined),
		)),
	).Schema()
}

// Check validates the top-level rest: section for check_config.
func Check(env *template.Env, c *config.Config) (any, error) {
	v, err := ConfigSchema(env)(c.Data)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)
	rv, _ := d.GetStr(Domain)
	return rv, nil
}

func platformBaseFields() []schema.Field {
	return []schema.Field{
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
	}
}

// ValidatePlatform validates a YAML platform entry (sensor, binary_sensor,
// switch, notify) with platform: rest.
func ValidatePlatform(env *template.Env, domain string, cfg *pyval.Dict) (*pyval.Dict, error) {
	tv := templateValidator(env)
	var validator schema.Validator
	switch domain {
	case sensor.Domain:
		fields := append(platformBaseFields(), resourceFields(tv)...)
		fields = append(fields, sensorFields(tv)...)
		validator = schema.All(
			schema.NewDict(schema.PreventExtra, fields...).Schema(),
			atLeastOne("resource", "resource_template"),
		)
	case binarysensor.Domain:
		fields := append(platformBaseFields(), resourceFields(tv)...)
		fields = append(fields, binarySensorFields(tv)...)
		validator = schema.All(
			schema.NewDict(schema.PreventExtra, fields...).Schema(),
			atLeastOne("resource", "resource_template"),
		)
	case switchcomp.Domain:
		fields := append(platformBaseFields(), templateEntityBaseFields(tv)...)
		fields = append(fields,
			schema.F(schema.Required("resource"), schema.URL),
			schema.F(schema.Optional("state_resource"), schema.URL),
			schema.F(schema.Optional("headers"), schema.StrKeyed(tv)),
			schema.F(schema.Optional("params"), schema.StrKeyed(tv)),
			schema.F(schema.Default("body_off", DefaultSwitchBodyOff), tv),
			schema.F(schema.Default("body_on", DefaultSwitchBodyOn), tv),
			schema.F(schema.Optional("is_on_template"), tv),
			schema.F(schema.Default("method", DefaultSwitchMethod), schema.All(schema.Lower, schema.In(switchMethods...))),
			schema.F(schema.Optional("device_class"), switchcomp.DeviceClassesSchema),
			schema.F(schema.Default("timeout", int64(DefaultTimeout)), schema.PositiveInt),
			schema.F(schema.Inclusive("username", "authentication"), schema.String),
			schema.F(schema.Inclusive("password", "authentication"), schema.String),
			schema.F(schema.Default("verify_ssl", DefaultVerifySSL), schema.Boolean),
			schema.F(schema.Optional("availability"), tv),
		)
		validator = schema.NewDict(schema.PreventExtra, fields...).Schema()
	case notify.Domain:
		tc := templateComplex(env)
		fields := append(platformBaseFields(),
			schema.F(schema.Required("resource"), schema.URL),
			schema.F(schema.Default("message_param_name", DefaultNotifyMsgParam), schema.String),
			schema.F(schema.Default("method", DefaultMethod), schema.In(notifyMethods...)),
			schema.F(schema.Optional("headers"), schema.StrMap),
			schema.F(schema.Optional("params"), schema.StrMap),
			schema.F(schema.Optional("name"), schema.String),
			schema.F(schema.Optional("target_param_name"), schema.String),
			schema.F(schema.Optional("title_param_name"), schema.String),
			schema.F(schema.Optional("data"), schema.All(schema.Mapping, tc)),
			schema.F(schema.Optional("data_template"), schema.All(schema.Mapping, tc)),
			schema.F(schema.Optional("authentication"), schema.In(authMethods...)),
			schema.F(schema.Optional("username"), schema.String),
			schema.F(schema.Optional("password"), schema.String),
			schema.F(schema.Default("verify_ssl", DefaultVerifySSL), schema.Boolean),
		)
		validator = schema.NewDict(schema.PreventExtra, fields...).Schema()
	default:
		return nil, schema.Errorf(fmt.Sprintf("unsupported rest platform %q", domain))
	}
	v, err := validator(cfg)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}
