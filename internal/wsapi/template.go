package wsapi

import (
	"log/slog"
	"math"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

const (
	defaultRenderTemplateTimeout = 10 * time.Second
	maxRenderTemplateTimeout     = 60 * time.Second
)

var renderTemplateCommand = []schema.Field{
	schema.F(schema.Required("template"), schema.Str),
	schema.F(schema.Optional("entity_ids"), entity.EntityIDs),
	schema.F(schema.Optional("variables"), schema.IsDict),
	schema.F(schema.Optional("timeout"), schema.CoerceFloat),
	schema.F(schema.Default("strict", false), schema.Bool),
	schema.F(schema.Default("report_errors", false), schema.Bool),
}

// templates returns the environment templates render in: Options.Templates,
// or one built from the hass instance.
func (a *API) templates() *template.Env {
	a.tplOnce.Do(func() {
		if a.tpl != nil {
			return
		}
		var ents template.Entities
		if a.entities != nil {
			ents = a.entities
		}
		a.tpl = template.NewProductionEnv(a.hass, a.config, ents)
	})
	return a.tpl
}

// handleRenderTemplate is handle_render_template: it sends the template's
// result now and whenever it changes.
func (a *API) handleRenderTemplate(c *Conn, m *Msg) error {
	if c.User == nil || (!c.User.IsAdmin() && !c.User.Permissions().AccessAllEntities(auth.PolicyRead)) {
		uid := ""
		if c.User != nil {
			uid = c.User.ID
		}
		return &core.Unauthorized{UserID: uid}
	}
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
	o := template.RenderOptions{
		Strict:  strict,
		Timeout: defaultRenderTemplateTimeout,
	}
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
	if timeout, _ := m.Get("timeout").(float64); timeout > 0 && !math.IsNaN(timeout) && !math.IsInf(timeout, 0) {
		clamped := min(timeout, maxRenderTemplateTimeout.Seconds())
		dur := time.Duration(clamped * float64(time.Second))
		o.Timeout = dur
		if env.WillTimeout(src, vars, o, dur) {
			c.SendError(id, ErrTemplateError, "Exceeded maximum execution time of "+pyval.Repr(timeout)+"s")
			return nil
		}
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
