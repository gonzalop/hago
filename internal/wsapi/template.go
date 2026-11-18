package wsapi

import (
	"log/slog"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

var renderTemplateCommand = []schema.Field{
	schema.F(schema.Required("template"), schema.Str),
	schema.F(schema.Optional("entity_ids"), entity.EntityIDs),
	schema.F(schema.Optional("variables"), dictValidator),
	schema.F(schema.Optional("timeout"), schema.CoerceFloat),
	schema.F(schema.Default("strict", false), schema.Bool),
	schema.F(schema.Default("report_errors", false), schema.Bool),
}

// templates returns the environment templates render in: the hass clock,
// time zone, states, location and registries.
// shortcut: built here until a second user (template entities) needs it.
func (a *API) templates() *template.Env {
	a.tplOnce.Do(func() {
		h := &template.Hass{States: a.hass.States, Location: a.config.Location, Units: a.config.Units}
		if m := a.entities; m != nil {
			h.EntityOptions = func(id string) *pyval.Dict {
				if e := m.Registries().Entities.Get(id); e != nil {
					return e.Options
				}
				return nil
			}
			h.EntityDomain = func(id string) string {
				s, _ := m.Source(id)
				return s.Domain
			}
		}
		e := template.NewHassEnv(h)
		e.Now = a.hass.Now
		e.Zone = func() *pyval.TZInfo {
			if z, err := pyval.ZoneInfo(a.config.TimeZone()); err == nil {
				return z
			}
			return pyval.UTC
		}
		a.tpl = e
	})
	return a.tpl
}

// handleRenderTemplate is handle_render_template: it sends the template's
// result now and whenever it changes.
func (a *API) handleRenderTemplate(c *Conn, m *Msg) error {
	id, src := m.ID, m.Str("template")
	report, _ := m.Get("report_errors").(bool)
	strict, _ := m.Get("strict").(bool)
	var vars map[string]any
	if d, ok := m.Get("variables").(*pyval.Dict); ok {
		vars = make(map[string]any, d.Len())
		for i := range d.Len() {
			k, v := d.At(i)
			if s, ok := k.(string); ok {
				vars[s] = v
			}
		}
	}
	o := template.RenderOptions{Strict: strict}
	if report {
		o.Log = func(level slog.Level, msg string) {
			name := "WARNING"
			if level >= slog.LevelError {
				name = "ERROR"
			}
			c.SendEvent(id, pyval.DictOf("error", msg, "level", name))
		}
	}
	env := a.templates()
	// shortcut: with a timeout HA compiles the template with a thread-safe
	// log_fn, so its undefined-value events arrive one loop step later
	// than here; the events are the same, only their order differs.
	if timeout, _ := m.Get("timeout").(float64); timeout != 0 &&
		env.WillTimeout(src, vars, o, time.Duration(timeout*float64(time.Second))) {
		c.SendError(id, ErrTemplateError, "Exceeded maximum execution time of "+pyval.Repr(timeout)+"s")
		return nil
	}
	t := env.Track(a.hass, src, vars, o, func(_ *core.Event, r template.TrackResult) {
		if err, ok := r.Result.(*template.Error); ok {
			if report {
				c.SendEvent(id, pyval.DictOf("error", err.Error(), "level", "ERROR"))
			}
			return
		}
		c.SendEvent(id, pyval.DictOf("result", r.Result, "listeners", r.Listeners))
	})
	c.Subscribe(id, t.Remove)
	c.SendResult(id, nil)
	t.Refresh()
	return nil
}
