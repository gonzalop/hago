package script

import (
	"context"

	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// ConfigPath is SCRIPT_CONFIG_PATH.
const ConfigPath = "scripts.yaml"

// RegisterEditor is components/config/script.py: the script editor's
// view of scripts.yaml.
//
// shortcut: the view exists only when script is set up (HA's config
// component always serves it).
func (s *Scripts) RegisterEditor(srv *httpapi.Server, reg *registry.EntityRegistry) error {
	return configedit.Register(srv, s.m.Hass(), s.Editor(reg))
}

// Editor is the editor view; reg gets the removals of deleted items.
func (s *Scripts) Editor(reg *registry.EntityRegistry) *configedit.View {
	h := s.m.Hass()
	return &configedit.View{
		Component: Domain, ConfigType: "config", Path: ConfigPath, StructuredErrors: true, KeySchema: schema.Slug,
		Validate: func(key string, data any) error { return ValidateItem(s.engine, s.bp, key, data) },
		Write: func(data any, key string, value any) any {
			_ = data.(*pyval.Dict).Set(key, value)
			return data
		},
		Hook: func(ctx context.Context, action, key string) {
			if action != configedit.ActionDelete {
				_, _ = h.Services.Call(ctx, Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true})
				return
			}
			if reg == nil {
				return
			}
			if id := reg.GetEntityID(Domain, Domain, key); id != "" {
				reg.Remove(id)
			}
		},
	}
}
