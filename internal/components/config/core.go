package config

import (
	"net/http"
	"slices"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// inSet is probatio.In over a set, with msg.
func inSet(set map[string]bool, msg string) schema.Validator {
	return func(v any) (any, error) {
		if s, ok := v.(string); ok && set[s] {
			return s, nil
		}
		return nil, schema.Errorf(msg)
	}
}

// unitSystem is unit_system.validate_unit_system.
func unitSystem(v any) (any, error) {
	s, _ := schema.Lower(v)
	if s == "imperial" {
		s = "us_customary"
	}
	if s != "metric" && s != "us_customary" {
		return nil, schema.Errorf("expected 'metric' or 'us_customary'")
	}
	return s, nil
}

var (
	urlOrNone   = schema.Any(schema.URLNoPath, schema.Literal(nil))
	coreUpdKeys = []schema.Field{
		schema.F(schema.Optional("country"), inSet(metadata.Countries, "invalid ISO 3166 formatted country")),
		schema.F(schema.Optional("currency"), inSet(coreconfig.ActiveCurrencies, "invalid ISO 4217 formatted currency")),
		schema.F(schema.Optional("elevation"), schema.CoerceInt),
		schema.F(schema.Optional("external_url"), urlOrNone),
		schema.F(schema.Optional("internal_url"), urlOrNone),
		schema.F(schema.Optional("language"), inSet(metadata.Languages, "invalid RFC 5646 formatted language")),
		schema.F(schema.Optional("latitude"), schema.Latitude),
		schema.F(schema.Optional("location_name"), schema.Str),
		schema.F(schema.Optional("longitude"), schema.Longitude),
		schema.F(schema.Optional("radius"), schema.PositiveInt),
		schema.F(schema.Optional("time_zone"), schema.Str),
		schema.F(schema.Optional("update_units"), schema.Bool),
		schema.F(schema.Optional("unit_system"), unitSystem),
	}
)

// registerCore registers config/core/update and config/core/detect.
//
// shortcut: detect never asks the Home Assistant location service and
// returns no suggestions.
func (c *Component) registerCore(ws *wsapi.API, cfg *coreconfig.Config) {
	ws.Register(&wsapi.Command{Type: "config/core/update", Admin: true, Async: true, Fields: coreUpdKeys,
		Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			kw := pyval.NewDict()
			for i := range m.Data.Len() {
				if k, v := m.Data.At(i); !slices.Contains([]any{"id", "type", "update_units"}, k) {
					_ = kw.Set(k, v)
				}
			}
			if err := cfg.Update(kw); err != nil {
				conn.SendError(m.ID, "invalid_info", err.Error())
				return nil
			}
			if b, _ := m.Get("update_units").(bool); b {
				sensor.UpdateSuggestedUnits(c.reg.Entities)
			}
			conn.SendResult(m.ID, nil)
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "config/core/detect", Admin: true, Async: true,
		Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, pyval.NewDict())
			return nil
		}})
}

// registerCheckConfig is CheckConfigView.
func registerCheckConfig(srv *httpapi.Server, check func() (string, string)) error {
	orNone := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	return srv.RegisterView(&httpapi.View{URL: "/api/config/core/check_config", Name: "api:config:core:check_config",
		Methods: map[string]httpapi.HandlerFunc{"POST": func(w http.ResponseWriter, r *http.Request) error {
			if u, _ := httpapi.Info(r).User.(*auth.User); u == nil || !u.IsAdmin() {
				return &core.Unauthorized{}
			}
			var errs, warns string
			if check != nil {
				errs, warns = check()
			}
			state := "valid"
			if errs != "" {
				state = "invalid"
			}
			return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("result", state, "errors", orNone(errs), "warnings", orNone(warns)))
		}}})
}
