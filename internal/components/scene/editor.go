package scene

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// ConfigPath is SCENE_CONFIG_PATH.
const ConfigPath = "scenes.yaml"

// RegisterEditor is components/config/scene.py: the scene editor's view
// of scenes.yaml.
//
// shortcut: the view exists only when scene is set up (HA's config
// component always serves it).
func (in *Integration) RegisterEditor(srv *httpapi.Server, reg *registry.EntityRegistry) error {
	return configedit.Register(srv, in.m.Hass(), in.Editor(reg))
}

// Editor is the editor view; reg gets the removals of deleted items.
func (in *Integration) Editor(reg *registry.EntityRegistry) *configedit.View {
	h := in.m.Hass()
	return &configedit.View{
		Component: Domain, ConfigType: "config", Path: ConfigPath, IDBased: true, KeySchema: schema.String,
		Validate: func(_ string, data any) error { return ValidateEntry(data) },
		Write:    writeValue,
		Hook: func(ctx context.Context, action, key string) {
			if action != configedit.ActionDelete {
				_, _ = h.Services.Call(ctx, Domain, ServiceReload, pyval.NewDict(), core.CallOptions{Blocking: true})
				return
			}
			if reg == nil {
				return
			}
			if id := reg.GetEntityID(Domain, HassDomain, key); id != "" {
				reg.Remove(id)
			}
		},
	}
}

// writeValue is EditSceneConfigView._write_value: the scene with key
// replaces the one with that id (or is appended), with id, name and
// entities first; scenes without an id get one.
func writeValue(data any, key string, value any) any {
	nv, _ := value.(*pyval.Dict)
	if nv == nil {
		nv = pyval.NewDict()
	}
	updated := pyval.DictOf("id", key)
	for _, k := range []string{"name", "entities"} {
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
