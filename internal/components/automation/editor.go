package automation

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// ConfigPath is AUTOMATION_CONFIG_PATH.
const ConfigPath = "automations.yaml"

// RegisterEditor is components/config/automation.py: the automation
// editor's view of automations.yaml.
//
// shortcut: the view exists only when automation is set up (HA's config
// component always serves it).
func (a *Automations) RegisterEditor(srv *httpapi.Server, reg *registry.EntityRegistry) error {
	return configedit.Register(srv, a.m.Hass(), a.Editor(reg))
}

// Editor is the editor view; reg gets the removals of deleted items.
func (a *Automations) Editor(reg *registry.EntityRegistry) *configedit.View {
	return &configedit.View{
		Component: Domain, ConfigType: "config", Path: ConfigPath, IDBased: true, StructuredErrors: true, KeySchema: schema.String,
		Validate: func(_ string, data any) error { return ValidateItem(a.engine, a.bp, data) },
		Write:    writeValue,
		Hook: func(ctx context.Context, action, key string) {
			if action != configedit.ActionDelete {
				_ = a.Reload(ctx, key)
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

// orderedKeys are the keys EditAutomationConfigView writes first.
var orderedKeys = []string{"alias", "description", "triggers", "trigger", "conditions", "condition", "actions", "action"}

// writeValue is EditAutomationConfigView._write_value: the automation
// with the key replaces the one with that id (or is appended), with id
// and the main keys first; automations without an id get one.
func writeValue(data any, key string, value any) any {
	nv, _ := value.(*pyval.Dict)
	if nv == nil {
		nv = pyval.NewDict()
	}
	updated := pyval.DictOf("id", key)
	for _, k := range orderedKeys {
		if x, ok := nv.GetStr(k); ok {
			_ = updated.Set(k, x)
		}
	}
	for i := range nv.Len() {
		k, x := nv.At(i)
		_ = updated.Set(k, x)
	}
	l := data.(*pyval.List)
	found := false
	for i, x := range l.Items {
		cur, ok := x.(*pyval.Dict)
		if !ok {
			continue
		}
		id, has := cur.GetStr("id")
		if !has {
			var b [16]byte
			_, _ = rand.Read(b[:])
			_ = cur.Set("id", hex.EncodeToString(b[:]))
		} else if id == key {
			l.Items[i] = updated
			found = true
		}
	}
	if !found {
		l.Items = append(l.Items, updated)
	}
	return l
}
