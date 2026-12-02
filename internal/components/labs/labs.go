// Package labs is the labs component: preview features that users opt
// into, stored in .storage/core.labs.
package labs

import (
	"context"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "labs"

const eventLabsUpdated = "labs_updated"

// feature is LabPreviewFeature.
type feature struct {
	domain, key string
	urls        *pyval.Dict // feedback_url, learn_more_url, report_issue_url
}

func (f *feature) dict(enabled bool) *pyval.Dict {
	get := func(k string) any {
		v, _ := f.urls.GetStr(k)
		return v
	}
	return pyval.DictOf("preview_feature", f.key, "domain", f.domain, "enabled", enabled, "is_built_in", true,
		"feedback_url", get("feedback_url"), "learn_more_url", get("learn_more_url"), "report_issue_url", get("report_issue_url"))
}

// Labs is the set-up component.
type Labs struct {
	hass   *core.Hass
	config *coreconfig.Config
	store  *storage.Store

	features map[string]*feature // "domain.key"
	order    []string

	mu           sync.Mutex
	enabled      map[[2]string]bool
	eorder       [][2]string
	createBackup func(context.Context) error
}

// SetCreateBackup installs the callback used when labs/update is called
// with create_backup: true and enabled: true.
func (l *Labs) SetCreateBackup(fn func(context.Context) error) {
	l.mu.Lock()
	l.createBackup = fn
	l.mu.Unlock()
}

// Setup loads the store and registers the commands (async_setup).
func Setup(h *core.Hass, cfg *coreconfig.Config, ws *wsapi.API) (*Labs, error) {
	l := &Labs{hass: h, config: cfg, features: map[string]*feature{}, enabled: map[[2]string]bool{},
		store: storage.New(h, 1, 1, "core.labs", storage.Options{Private: true})}
	if b, ok := metadata.File("_core", "labs.json"); ok {
		v, err := pyval.FromJSON(b)
		if err != nil {
			return nil, err
		}
		all := v.(*pyval.Dict)
		for i := range all.Len() {
			d, fs := all.At(i)
			fd := fs.(*pyval.Dict)
			for j := range fd.Len() {
				k, urls := fd.At(j)
				f := &feature{domain: d.(string), key: k.(string), urls: urls.(*pyval.Dict)}
				l.features[f.domain+"."+f.key] = f
				l.order = append(l.order, f.domain+"."+f.key)
			}
		}
	}
	v, err := l.store.Load()
	if err != nil {
		return nil, err
	}
	stale := false
	if d, ok := v.(*pyval.Dict); ok {
		s, _ := d.GetStr("preview_feature_status")
		if lst, ok := s.(*pyval.List); ok {
			for _, it := range lst.Items {
				id, _ := it.(*pyval.Dict)
				if id == nil {
					continue
				}
				dom, _ := id.GetStr("domain")
				key, _ := id.GetStr("preview_feature")
				k := [2]string{pyval.Str(dom), pyval.Str(key)}
				if l.features[k[0]+"."+k[1]] == nil {
					stale = true
					continue
				}
				if !l.enabled[k] {
					l.enabled[k] = true
					l.eorder = append(l.eorder, k)
				}
			}
		}
	}
	if stale && len(l.features) > 0 {
		if err := l.store.Save(l.storeData()); err != nil {
			return nil, err
		}
	}
	l.registerWS(ws)
	return l, nil
}

func (l *Labs) storeData() *pyval.Dict {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := pyval.NewList()
	for _, k := range l.eorder {
		if l.enabled[k] {
			out.Items = append(out.Items, pyval.DictOf("domain", k[0], "preview_feature", k[1]))
		}
	}
	return pyval.DictOf("preview_feature_status", out)
}

// Enabled is async_is_preview_feature_enabled.
func (l *Labs) Enabled(domain, key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.enabled[[2]string{domain, key}]
}

func (l *Labs) update(domain, key string, on bool) error {
	k := [2]string{domain, key}
	l.mu.Lock()
	if on && !l.enabled[k] && !slices.Contains(l.eorder, k) {
		l.eorder = append(l.eorder, k)
	}
	l.enabled[k] = on
	l.mu.Unlock()
	if err := l.store.Save(l.storeData()); err != nil {
		return err
	}
	return l.hass.Bus.Fire(eventLabsUpdated, pyval.DictOf("domain", domain, "preview_feature", key, "enabled", on),
		core.OriginLocal, nil)
}

func (l *Labs) registerWS(ws *wsapi.API) {
	str := schema.Str
	notFound := func(c *wsapi.Conn, m *wsapi.Msg) (*feature, bool) {
		id := m.Str("domain") + "." + m.Str("preview_feature")
		f := l.features[id]
		if f == nil {
			c.SendError(m.ID, wsapi.ErrNotFound, "Preview feature "+id+" not found")
		}
		return f, f != nil
	}
	ws.Register(&wsapi.Command{Type: "labs/list", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		out := pyval.NewList()
		for _, id := range l.order {
			f := l.features[id]
			if l.config.Components().Has(f.domain) {
				out.Items = append(out.Items, f.dict(l.Enabled(f.domain, f.key)))
			}
		}
		c.SendResult(m.ID, pyval.DictOf("features", out))
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "labs/update", Admin: true, Async: true, Fields: []schema.Field{
		schema.F(schema.Required("domain"), str), schema.F(schema.Required("preview_feature"), str),
		schema.F(schema.Required("enabled"), schema.Bool), schema.F(schema.Default("create_backup", false), schema.Bool),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		if _, ok := notFound(c, m); !ok {
			return nil
		}
		enabled := m.Get("enabled").(bool)
		if m.Get("create_backup").(bool) && enabled {
			l.mu.Lock()
			cb := l.createBackup
			l.mu.Unlock()
			if cb == nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, "Error creating backup: backup is not available")
				return nil
			}
			if err := cb(context.Background()); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, "Error creating backup: "+err.Error())
				return nil
			}
		}
		if err := l.update(m.Str("domain"), m.Str("preview_feature"), enabled); err != nil {
			return err
		}
		c.SendResult(m.ID, nil)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "labs/subscribe", Async: true, Fields: []schema.Field{
		schema.F(schema.Required("domain"), str), schema.F(schema.Required("preview_feature"), str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		f, ok := notFound(c, m)
		if !ok {
			return nil
		}
		unsub, err := l.hass.Bus.Listen(eventLabsUpdated, func(ev *core.Event) {
			on, _ := ev.Data.GetStr("enabled")
			c.SendEvent(m.ID, f.dict(on == true))
		}, func(d *pyval.Dict) bool {
			dom, _ := d.GetStr("domain")
			key, _ := d.GetStr("preview_feature")
			return dom == f.domain && key == f.key
		})
		if err != nil {
			return err
		}
		c.Subscribe(m.ID, unsub)
		c.SendResult(m.ID, nil)
		c.SendEvent(m.ID, f.dict(l.Enabled(f.domain, f.key)))
		return nil
	}})
}
