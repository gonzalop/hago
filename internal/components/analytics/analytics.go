// Package analytics is the analytics component's preferences: what the
// owner chose at onboarding and on the analytics settings page.
package analytics

import (
	"context"
	"sync"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "analytics"

// prefKeys are the preferences, in the order HA reports them.
var prefKeys = []string{"base", "diagnostics", "usage", "statistics", "snapshots"}

var preferenceFields = []schema.Field{
	schema.F(schema.Optional("base"), schema.Bool),
	schema.F(schema.Optional("snapshots"), schema.Bool),
	schema.F(schema.Optional("diagnostics"), schema.Bool),
	schema.F(schema.Optional("statistics"), schema.Bool),
	schema.F(schema.Optional("usage"), schema.Bool),
}

// Analytics holds the stored analytics data (AnalyticsData).
type Analytics struct {
	store *storage.Store

	mu   sync.Mutex
	data *pyval.Dict
}

// preferences is Analytics.preferences: every key, false by default.
func (a *Analytics) preferences() *pyval.Dict {
	p, _ := a.data.GetStr("preferences")
	stored, _ := p.(*pyval.Dict)
	out := pyval.NewDict()
	for _, k := range prefKeys {
		v := any(false)
		if stored != nil {
			if x, ok := stored.GetStr(k); ok {
				v = x
			}
		}
		_ = out.Set(k, v)
	}
	return out
}

func (a *Analytics) savePreferences(upd *pyval.Dict) (*pyval.Dict, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := a.data.GetStr("preferences")
	stored, _ := p.(*pyval.Dict)
	if stored == nil {
		stored = pyval.NewDict()
	}
	stored = stored.Copy()
	for i := range upd.Len() {
		k, v := upd.At(i)
		_ = stored.Set(k, v)
	}
	data := a.data.Copy()
	_ = data.Set("preferences", stored)
	_ = data.Set("onboarded", true)
	if err := a.store.Save(data); err != nil {
		return nil, err
	}
	a.data = data
	return a.preferences(), nil
}

// Setup loads core.analytics and registers analytics and
// analytics/preferences.
//
// shortcut: hago never sends analytics; the preferences are only stored,
// so the onboarding and settings pages work. No uuid is generated, as it
// is only created on a first send.
//
// Like HA, a system flow creates the analytics config entry once the
// instance runs, unless it exists.
func Setup(h *core.Hass, ws *wsapi.API, ce *configentries.Manager) (*Analytics, error) {
	a := &Analytics{store: storage.New(h, 1, 1, "core.analytics", storage.Options{})}
	v, err := a.store.Load()
	if err != nil {
		return nil, err
	}
	a.data, _ = v.(*pyval.Dict)
	if a.data == nil {
		a.data = pyval.DictOf("onboarded", false, "preferences", pyval.NewDict(), "uuid", nil,
			"submission_identifier", nil, "snapshot_submission_time", nil)
	}
	ws.Register(&wsapi.Command{Type: "analytics", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		a.mu.Lock()
		onboarded, _ := a.data.GetStr("onboarded")
		res := pyval.DictOf("preferences", a.preferences(), "onboarded", pyval.Truthy(onboarded))
		a.mu.Unlock()
		c.SendResult(m.ID, res)
		return nil
	}})
	prefs := schema.NewDict(schema.PreventExtra, preferenceFields...)
	ws.Register(&wsapi.Command{Type: "analytics/preferences", Admin: true, Async: true, Fields: []schema.Field{
		schema.F(schema.Default("preferences", pyval.NewDict()), prefs.Validate),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		upd, _ := m.Get("preferences").(*pyval.Dict)
		res, err := a.savePreferences(upd)
		if err != nil {
			return err
		}
		c.SendResult(m.ID, pyval.DictOf("preferences", res))
		return nil
	}})
	_, _ = h.Bus.Listen("labs_updated", func(ev *core.Event) {
		enabled, _ := ev.Data.GetStr("enabled")
		_, _ = a.savePreferences(pyval.DictOf("snapshots", enabled == true))
	}, func(d *pyval.Dict) bool {
		dom, _ := d.GetStr("domain")
		key, _ := d.GetStr("preview_feature")
		return dom == Domain && key == "snapshots"
	})
	if ce != nil {
		ce.Register(&configentries.Integration{Domain: Domain, SingleConfigEntry: true,
			Flow:  &configentries.Flow{Version: 1, MinorVersion: 1, New: newFlow},
			Setup: func(context.Context, *configentries.Entry) error { return nil }})
		ce.CreateDiscoveryFlow(Domain, pyval.DictOf("source", configentries.SourceSystem), pyval.NewDict())
	}
	return a, nil
}

// newFlow is AnalyticsConfigFlow: the system step creates the entry.
func newFlow(cf *configentries.ConfigFlow) flow.Handler {
	return flow.Steps{configentries.SourceSystem: func(*pyval.Dict) (*flow.Result, error) {
		return cf.CreateEntry(configentries.ConfigEntryOpts{Title: "Analytics", Data: pyval.NewDict()})
	}}
}
