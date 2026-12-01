package templatecomp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/template"
)

// entityTemplate is EntityTemplate: a template the entity tracks, by
// option.
type entityTemplate struct {
	option      string
	attribute   string
	t           *Template
	validator   schema.Validator
	onUpdate    func(any)
	set         func(any)
	noneOnError bool
}

// templateAttribute is _TemplateAttribute: one consumer of a template's
// results. The handlers run with the attribute lock held.
type templateAttribute struct {
	attribute   string
	t           *Template
	validator   schema.Validator
	onUpdate    func(any) // a validated result, nil, or a *template.Error
	set         func(any) // _default_update's setattr
	noneOnError bool
}

// templateGroup is the entry of _template_attrs: the attributes that share
// a template (Templates are equal by source).
type templateGroup struct {
	t     *Template
	attrs []*templateAttribute
}

// common is TemplateEntity with AbstractTemplateEntity: the template
// machinery shared by the platforms. Its fields after construction are
// guarded by mu, except the Attr-like ones (available, icon, picture,
// name, extra), which are guarded by the entity's attribute lock.
type common struct {
	self entity.Entity
	b    *entity.Base
	hass *core.Hass // the entity's, also for previews (no platform)
	env  *template.Env
	conf *pyval.Dict
	log  logger

	idFormat string // the domain, for async_generate_entity_id

	templates     []*entityTemplate
	attrTemplates *pyval.Dict // name -> *Template
	attrsTemplate *Template
	availability  *Template
	blocked       []string
	runVars       *scriptVariables
	assumedState  bool
	stateOption   string
	scripts       map[string]*script.Script // _action_scripts
	assumed       map[string]func(any)      // _assumed_attributes: option -> setattr
	blueprintPath string

	// Guarded by the attribute lock.
	available bool
	icon      *string
	picture   *string
	name      *string
	extra     *pyval.Dict

	// preview is _preview_callback: a state, its attributes and the
	// listeners, or an error message.
	preview func(state string, attrs, listeners *pyval.Dict, err string)

	mu           sync.Mutex
	groups       []*templateGroup
	tracked      []*templateGroup // groups in tracker order
	tracker      *template.Tracker
	trackerGen   uint64
	removed      bool
	cleanupSet   bool
	selfRefCount int
	writing      bool
	renderStates []*core.State

	// Trigger-based entity state (nil coord means state-based).
	coord              *coordinator
	condFunc           *condition.ConditionsChecker
	renderedEntityVars map[string]any
	staticRendered     map[string]string
	rendered           map[string]any
	stateRenderErr     bool
	skipRendered       map[string]bool
	onUnavailable      func()
}

// logger is the hass log, for the messages HA's loggers print.
type logger interface {
	Error(msg string, args ...any)
	Warn(msg string, args ...any)
}

// init is AbstractTemplateEntity.__init__, TemplateEntity.__init__ and
// TriggerEntity.__init__. optimistic is _optimistic_entity, stateOption
// _state_option, coord nil for state-based entities.
func (c *common) init(self entity.Entity, env *template.Env, h *core.Hass, conf *pyval.Dict, domain string, blocked []string, optimistic bool, stateOption string, coord *coordinator) {
	c.self, c.b, c.hass, c.env, c.conf, c.log, c.idFormat, c.coord = self, self.EntityBase(), h, env, conf, h.Log, domain, coord
	c.blocked, c.stateOption, c.available = blocked, stateOption, true
	c.extra = pyval.NewDict()
	if v, _ := conf.GetStr("attributes"); v != nil {
		switch x := v.(type) {
		case *pyval.Dict:
			if x.Len() > 0 {
				c.attrTemplates = x
			}
		case *Template:
			c.attrsTemplate = x
		}
	}
	if optimistic {
		opt, has := conf.GetStr("optimistic")
		state, _ := conf.GetStr(stateOption)
		assumed := state == nil
		c.assumedState = opt == true || (!has && assumed)
	}
	if v, _ := conf.GetStr("default_entity_id"); v != nil {
		_, objectID, _ := cutDot(v.(string))
		c.b.SetEntityID(generateEntityID(h, domain, objectID))
	}
	if v, _ := conf.GetStr("variables"); v != nil {
		c.runVars = v.(*scriptVariables)
	}
	c.availability, _ = c.confTemplate("availability")
	attrs := []struct {
		option, attribute string
		validator         schema.Validator
		set               func(any)
	}{
		{"icon", "_attr_icon", schema.Any(whitespace, schema.Icon), func(v any) { c.icon = optStr(v) }},
		{"picture", "_attr_entity_picture", schema.String, func(v any) { c.picture = optStr(v) }},
		{"name", "_attr_name", schema.String, func(v any) { c.name = optStr(v) }},
	}
	if coord != nil {
		c.staticRendered = map[string]string{}
		c.rendered = map[string]any{}
		if c.availability != nil && c.availability.static() {
			c.staticRendered["availability"] = c.availability.Src
		}
		for _, o := range attrs {
			t, ok := c.confTemplate(o.option)
			if !ok {
				continue
			}
			if t.static() {
				c.staticRendered[o.option] = t.Src
				o.set(t.Src)
			} else {
				c.addTemplate(o.option, o.attribute, o.validator, nil, o.set, false, true)
			}
		}
		return
	}
	c.addTemplate("availability", "_attr_available", nil, c.updateAvailable, func(v any) {
		c.available = v == nil || template.ResultAsBoolean(v)
	}, false, true)
	// shortcut: the dummy this of the early renders is an unknown state of
	// unknown.unknown, without HA's entity_id None and name "<None>".
	vars := c.renderVariables(env.StateFromEntityID("unknown.unknown"))
	for _, o := range attrs {
		t := c.addTemplate(o.option, o.attribute, o.validator, nil, o.set, false, o.option != "name")
		if t == nil {
			continue
		}
		t.renders.Add(1)
		if res, _, err := env.RenderHA(t.Src, vars, template.RenderOptions{}); err == nil {
			o.set(res)
		}
	}
}

func cutDot(s string) (string, string, bool) {
	for i := range len(s) {
		if s[i] == '.' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func optStr(v any) *string {
	if v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

// generateEntityID is async_generate_entity_id.
func generateEntityID(h *core.Hass, domain, name string) string {
	preferred := domain + "." + slug.Slugify(name, "_")
	id := preferred
	for tries := 2; h.States.Get(id) != nil; tries++ {
		id = fmt.Sprintf("%s_%d", preferred, tries)
	}
	return id
}

func (c *common) confTemplate(option string) (*Template, bool) {
	v, _ := c.conf.GetStr(option)
	t, ok := v.(*Template)
	return t, ok
}

// addTemplate is add_template. set is the attribute's setattr.
func (c *common) addTemplate(option, attribute string, validator schema.Validator, onUpdate, set func(any), noneOnError, addIfStatic bool) *Template {
	t, ok := c.confTemplate(option)
	if !ok {
		return nil
	}
	if addIfStatic || !t.static() {
		et := &entityTemplate{option, attribute, t, validator, onUpdate, set, noneOnError}
		if i := slices.IndexFunc(c.templates, func(x *entityTemplate) bool { return x.option == option }); i >= 0 {
			c.templates[i] = et
		} else {
			c.templates = append(c.templates, et)
		}
	}
	return t
}

// setupTemplate is TemplateEntity.setup_template.
func (c *common) setupTemplate(option, attribute string, validator schema.Validator, set func(any)) {
	c.addTemplate(option, attribute, validator, nil, set, true, true)
}

// setupStateTemplate is setup_state_template: onUpdate (or set, when nil)
// receives the validated result; set receives nil after an error.
func (c *common) setupStateTemplate(attribute string, validator func(any) any, onUpdate, set func(any)) {
	if onUpdate == nil {
		onUpdate = set
	}
	c.addTemplate(c.stateOption, attribute, nil, func(res any) {
		if _, isErr := res.(*template.Error); isErr {
			set(nil)
			if c.availability == nil {
				c.available = false
			}
			return
		}
		if c.availability == nil && !c.available {
			c.available = true
		}
		if validator != nil {
			res = validator(res)
		}
		onUpdate(res)
	}, set, false, true)
}

// updateAvailable is _update_available.
func (c *common) updateAvailable(res any) {
	if _, isErr := res.(*template.Error); isErr {
		c.available = true
		return
	}
	c.available = template.ResultAsBoolean(res)
}

// renderVariables is the variables of a render: this plus the rendered
// script variables (_render_script_variables).
func (c *common) renderVariables(this any) map[string]any {
	vars := map[string]any{"this": this}
	if c.runVars == nil {
		return vars
	}
	for i := range c.runVars.vars.Len() {
		k, v := c.runVars.vars.At(i)
		key := k.(string)
		if _, ok := vars[key]; ok {
			continue
		}
		vars[key] = c.renderComplex(v, vars)
	}
	return vars
}

// renderComplex is template.render_complex. A render error is the value
// HA would raise; it renders as the error.
// shortcut: HA raises the TemplateError out of the entity setup.
func (c *common) renderComplex(v any, vars map[string]any) any {
	switch x := v.(type) {
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, c.renderComplex(item, vars))
		}
		return out
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			_ = out.Set(c.renderComplex(k, vars), c.renderComplex(item, vars))
		}
		return out
	case *Template:
		x.renders.Add(1)
		res, _, err := c.env.RenderHA(x.Src, vars, template.RenderOptions{ParseResult: true})
		if err != nil {
			return err
		}
		return res
	}
	return v
}

// addTemplateAttribute is add_template_attribute.
func (c *common) addTemplateAttribute(a *templateAttribute) {
	for _, g := range c.groups {
		if g.t.Src == a.t.Src {
			g.attrs = append(g.attrs, a)
			return
		}
	}
	c.groups = append(c.groups, &templateGroup{t: a.t, attrs: []*templateAttribute{a}})
}

// setupTemplates is _async_setup_templates.
func (c *common) setupTemplates() {
	c.groups = nil
	if c.attrTemplates != nil {
		for i := range c.attrTemplates.Len() {
			k, v := c.attrTemplates.At(i)
			key := k.(string)
			set := func(res any) {
				if _, isErr := res.(*template.Error); isErr {
					res = nil
				}
				_ = c.extra.Set(key, res)
			}
			c.addTemplateAttribute(&templateAttribute{attribute: key, t: v.(*Template), onUpdate: set, set: set})
		}
	} else if t := c.attrsTemplate; t != nil {
		update := func(res any) {
			if _, isErr := res.(*template.Error); isErr {
				c.extra = pyval.NewDict()
				return
			}
			d, ok := res.(*pyval.Dict)
			var err error
			if !ok {
				err = schema.Errorf("expected dict")
			} else {
				var v any
				if v, err = validateAttributes(c.b.EntityID(), c.blocked)(d); err == nil {
					c.extra = v.(*pyval.Dict)
					return
				}
			}
			c.logValidationError(res, t, "attributes", err)
			c.extra = pyval.NewDict()
		}
		c.addTemplateAttribute(&templateAttribute{attribute: "attributes", t: t, onUpdate: update})
	}
	for _, et := range c.templates {
		c.addTemplateAttribute(&templateAttribute{attribute: et.attribute, t: et.t, validator: et.validator,
			onUpdate: et.onUpdate, set: et.set, noneOnError: et.noneOnError})
	}
}

// handleResult is _TemplateAttribute.handle_result.
func (c *common) handleResult(a *templateAttribute, res any) {
	onUpdate := a.onUpdate
	if onUpdate == nil {
		onUpdate = func(v any) {
			if _, isErr := v.(*template.Error); isErr {
				v = nil
			}
			a.set(v)
		}
	}
	if err, isErr := res.(*template.Error); isErr {
		c.log.Error(fmt.Sprintf("TemplateError('%s') while processing template '%s' for attribute '%s' in entity '%s'",
			err.Error(), a.t, a.attribute, c.b.EntityID()))
		if a.noneOnError {
			a.set(nil)
		} else {
			onUpdate(res)
		}
		return
	}
	if a.validator == nil {
		onUpdate(res)
		return
	}
	v, err := a.validator(res)
	if err != nil {
		c.logValidationError(res, a.t, a.attribute, err)
		onUpdate(nil)
		return
	}
	onUpdate(v)
}

// logValidationError is log_validation_error.
func (c *common) logValidationError(res any, t *Template, attribute string, err error) {
	msg := err.Error()
	if iv, ok := errors.AsType[*schema.Invalid](err); ok {
		msg = iv.Msg
	}
	c.log.Error(fmt.Sprintf("Error validating template result '%s' from template '%s' for attribute '%s' in entity %s validation message '%s'",
		pyval.Str(res), t, attribute, c.b.EntityID(), msg))
}

// logResultError is log_validation_result_error.
func (c *common) logResultError(attribute string, value any, expected string) {
	id := c.b.EntityID()
	domain, _, _ := cutDot(id)
	c.log.Error(fmt.Sprintf("Received invalid %s %s: %s for entity %s, %s", domain, attribute, pyval.Str(value), id, expected))
}

// addedToHass is TemplateEntity.async_added_to_hass and
// TriggerEntity.async_added_to_hass.
func (c *common) addedToHass() {
	if len(c.scripts) > 0 {
		c.b.OnRemove(func() {
			for _, s := range c.scripts {
				s.Unload(context.Background())
			}
		})
	}
	if c.coord != nil {
		if v, ok := c.conf.GetStr("conditions"); ok && v != nil {
			if conds, ok := v.(*pyval.List); ok {
				cc, err := script.Shared(c.hass).Cond.ConditionsFromConfig(conds, func(msg string) {
					c.log.Warn(msg)
				}, "template "+c.idFormat+" entity")
				if err != nil {
					c.log.Error("Invalid condition: " + err.Error())
				} else {
					c.condFunc = cc
					c.b.OnRemove(cc.Unload)
				}
			}
		}
		c.coord.addEntity(c)
		c.b.OnRemove(func() { c.coord.removeEntity(c) })
		if data := c.coord.getData(); data != nil {
			c.processData(context.Background(), data)
		} else {
			c.restoreLastState()
		}
		return
	}
	c.mu.Lock()
	c.b.Mutate(c.setupTemplates)
	c.mu.Unlock()
	h := c.hass
	if s := h.State(); s == core.StateStarting || s == core.StateRunning {
		c.startup()
	} else {
		unsub := h.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) { c.startup() })
		c.b.OnRemove(unsub)
	}
	c.restoreLastState()
}

// stateRestorer is the platform part of async_restore_last_state. Its
// methods run with the attribute lock held.
type stateRestorer interface {
	// restoredSet reports whether a _restore_state_properties attribute
	// is not None.
	restoredSet() bool
	// restoreLastStateState is restore_last_state_state.
	restoreLastStateState(last *core.State) bool
}

// extraRestorer is a platform with _restore_state_extra_data.
type extraRestorer interface {
	// extraFromDict is _restore_state_extra_data.from_dict; nil is None.
	extraFromDict(d *pyval.Dict) any
	// restoreExtraData is restore_extra_data.
	restoreExtraData(extra any)
}

type conditionalExtraRestorer interface {
	hasExtra() bool
}

// restoreLastState is async_restore_last_state.
func (c *common) restoreLastState() {
	r, ok := c.self.(stateRestorer)
	if !ok {
		return
	}
	last := c.b.LastState()
	if last == nil {
		return
	}
	x, hasExtra := c.self.(extraRestorer)
	if cer, ok := c.self.(conditionalExtraRestorer); ok && !cer.hasExtra() {
		hasExtra = false
	}
	var extra any
	if hasExtra {
		d := c.b.LastExtraData()
		if d == nil {
			return
		}
		if extra = x.extraFromDict(d.AsDict()); extra == nil {
			return
		}
	}
	if last.State == core.StateUnknown || last.State == entity.StateUnavailable {
		return
	}
	c.b.Mutate(func() {
		if r.restoredSet() || !r.restoreLastStateState(last) {
			return
		}
		c.restoreLastStateAttributes(last)
		if hasExtra {
			x.restoreExtraData(extra)
		}
	})
}

// restoreLastStateAttributes is restore_last_state_attributes.
func (c *common) restoreLastStateAttributes(last *core.State) {
	for _, a := range []struct {
		conf, attr string
		field      **string
	}{{"icon", "icon", &c.icon}, {"name", "friendly_name", &c.name}, {"picture", "entity_picture", &c.picture}} {
		if _, ok := c.conf.GetStr(a.conf); !ok {
			continue
		}
		if v, ok := last.Attributes.GetStr(a.attr); ok {
			*a.field = optStr(v)
		}
	}
	c.extra = pyval.NewDict()
	if c.attrTemplates == nil {
		return
	}
	for _, k := range c.attrTemplates.Keys() {
		if v, ok := last.Attributes.Get(k); ok {
			_ = c.extra.Set(k, v)
		}
	}
}

// startup is _async_template_startup.
func (c *common) startup() {
	c.mu.Lock()
	if c.removed {
		c.mu.Unlock()
		return
	}
	c.trackerGen++
	gen := c.trackerGen
	vars := c.renderVariables(c.env.StateFromEntityID(c.thisID()))
	var tts []template.TrackTemplate
	c.tracked = nil
	super := false
	for _, g := range c.groups {
		t := g.t
		tt := template.TrackTemplate{Src: t.Src, Vars: vars, OnRender: t.renderedToInfo, Repr: t.String}
		if slices.ContainsFunc(g.attrs, func(a *templateAttribute) bool { return a.attribute == "_attr_available" }) {
			super = true
			tts = slices.Insert(tts, 0, tt)
			c.tracked = slices.Insert(c.tracked, 0, g)
		} else {
			tts = append(tts, tt)
			c.tracked = append(c.tracked, g)
		}
	}
	if !c.cleanupSet {
		c.cleanupSet = true
		c.b.OnRemove(c.removeTracker)
	}
	c.mu.Unlock()
	var o template.RenderOptions
	if c.preview != nil {
		// suppress_preview_errors: the results carry the error.
		o.Log = func(slog.Level, string) {}
	}
	tr := c.env.TrackTemplates(c.hass, tts, super, o, c.handleResults)
	c.mu.Lock()
	if c.removed || c.trackerGen != gen {
		c.mu.Unlock()
		tr.Remove()
		return
	}
	prev := c.tracker
	c.tracker = tr
	c.mu.Unlock()
	if prev != nil {
		prev.Remove()
	}
	tr.Refresh()
}

func (c *common) removeTracker() {
	c.mu.Lock()
	c.removed = true
	tr := c.tracker
	c.tracker = nil
	c.mu.Unlock()
	if tr != nil {
		tr.Remove()
	}
}

// handleResults is _handle_results.
func (c *common) handleResults(ev *core.Event, updates []template.TrackResult) {
	if ev != nil {
		c.b.SetContext(ev.Context)
	}
	c.mu.Lock()
	id := c.b.EntityID()
	if ev != nil && entityIDOf(ev) == id {
		newState, _ := ev.Data.GetStr("new_state")
		st, _ := newState.(*core.State)
		switch {
		case c.writing:
			c.addRenderState(st)
			c.selfRefCount++
		case st != nil && slices.Contains(c.renderStates, st):
			c.selfRefCount++
		default:
			c.selfRefCount = 1
		}
	} else {
		c.selfRefCount = 0
	}
	if c.selfRefCount > len(c.groups) {
		for _, u := range updates {
			c.log.Warn(fmt.Sprintf("Template loop detected while processing event: %s, skipping template render for Template[%s]",
				eventRepr(ev), c.tracked[u.Index].t.Src))
		}
		c.mu.Unlock()
		return
	}
	var errs []*template.Error
	c.b.Mutate(func() {
		for _, u := range updates {
			for _, a := range c.tracked[u.Index].attrs {
				c.handleResult(a, u.Result)
			}
			if err, ok := u.Result.(*template.Error); ok {
				errs = append(errs, err)
			}
		}
	})
	c.mu.Unlock()
	switch {
	case c.preview == nil:
		c.writeRenderState()
	case len(errs) > 0:
		c.preview("", nil, nil, errs[len(errs)-1].Error())
	default:
		c.previewUpdate()
	}
}

// thisID is the entity id of the this variable (_get_this_variable): a
// preview has none, so its registry entry's or one made from the name.
func (c *common) thisID() string {
	if c.preview == nil {
		return c.b.EntityID()
	}
	if e := c.b.RegistryEntry(); e != nil {
		return e.EntityID
	}
	name := "preview"
	c.b.Mutate(func() {
		if c.name != nil && *c.name != "" {
			name = *c.name
		}
	})
	return generateEntityID(c.hass, c.idFormat, name)
}

// previewUpdate is _async_preview_update.
func (c *common) previewUpdate() {
	c.mu.Lock()
	tr := c.tracker
	c.mu.Unlock()
	if tr == nil {
		c.preview("", nil, nil, "Preview not ready")
		return
	}
	state, attrs := entity.CalculateState(c.self)
	if n := utf8.RuneCountInString(state); n > core.MaxLengthState {
		c.preview("", nil, nil, (&core.InvalidStateError{Len: n}).Error())
		return
	}
	c.preview(state, attrs, tr.Listeners(), "")
}

// StartPreview is async_start_preview; cancel stops it.
func (c *common) StartPreview(cb func(state string, attrs, listeners *pyval.Dict, err string)) (cancel func()) {
	c.preview = cb
	c.mu.Lock()
	c.b.Mutate(c.setupTemplates)
	c.mu.Unlock()
	c.startup()
	return c.b.CallOnRemove
}

func entityIDOf(ev *core.Event) string {
	v, _ := ev.Data.GetStr("entity_id")
	s, _ := v.(string)
	return s
}

// eventRepr approximates Event.__repr__.
func eventRepr(ev *core.Event) string {
	if ev == nil {
		return "None"
	}
	return "<Event " + ev.Type + "[" + string(ev.Origin)[:1] + "]: " + pyval.Str(ev.Data) + ">"
}

// writeRenderState is _async_write_render_state; a preview gets the
// state instead (the delayed binary sensor states).
func (c *common) writeRenderState() {
	if c.preview != nil {
		c.previewUpdate()
		return
	}
	c.mu.Lock()
	prev := c.writing
	c.writing = true
	c.mu.Unlock()
	entity.WriteState(c.self)
	c.mu.Lock()
	c.writing = prev
	c.addRenderState(c.hass.States.Get(c.b.EntityID()))
	c.mu.Unlock()
}

// addRenderState is _add_render_state; mu is held.
func (c *common) addRenderState(st *core.State) {
	if st == nil || slices.Contains(c.renderStates, st) {
		return
	}
	c.renderStates = append(c.renderStates, st)
	if n := len(c.groups) + 1; len(c.renderStates) > n {
		c.renderStates = c.renderStates[len(c.renderStates)-n:]
	}
}

// entityIDChanged is async_entity_id_changed: state-based templates track
// again because their this was bound to the old entity id.
func (c *common) entityIDChanged() {
	entity.WriteState(c.self)
	if c.coord != nil {
		return
	}
	c.mu.Lock()
	if c.removed {
		c.mu.Unlock()
		return
	}
	tr := c.tracker
	c.tracker = nil
	c.mu.Unlock()
	if tr == nil {
		return
	}
	tr.Remove()
	c.startup()
}

// processData is TriggerEntity._process_data.
func (c *common) processData(ctx context.Context, data *triggerData) {
	id := c.b.EntityID()
	coordVars := data.runVars
	renderedEntityVars := coordVars
	if c.runVars != nil {
		evars, err := c.runVars.simpleRender(c.env, coordVars)
		if err != nil {
			c.log.Error("Error rendering variables for " + id + ": " + err.Error())
			return
		}
		renderedEntityVars = make(map[string]any, len(coordVars)+len(evars))
		maps.Copy(renderedEntityVars, coordVars)
		maps.Copy(renderedEntityVars, evars)
	}
	c.mu.Lock()
	c.renderedEntityVars = renderedEntityVars
	c.mu.Unlock()

	vars := make(map[string]any, len(renderedEntityVars)+1)
	maps.Copy(vars, renderedEntityVars)
	vars["this"] = c.env.StateFromEntityID(id)

	if c.condFunc != nil {
		pass, err := c.condFunc.Check(ctx, vars)
		if err != nil || !pass {
			return
		}
	}

	c.b.SetContext(data.hctx)

	if !c.renderTriggerAvailability(id, vars) {
		entity.WriteState(c.self)
		return
	}

	var writeState bool
	c.b.Mutate(func() {
		c.renderTriggerTemplates(id, vars)
		writeState = c.handleRenderedResults()
		if len(c.rendered) > 0 {
			writeState = true
		}
	})
	if writeState && c.b.Added() {
		c.writeRenderState()
	}
}

func (c *common) logTriggeredTemplateError(id string, err error, key, attr string) {
	target := ""
	switch {
	case key != "":
		target = " " + key
	case attr != "":
		target = " attributes." + attr
	}
	c.log.Error(fmt.Sprintf("Error rendering%s template for %s: %s", target, id, err.Error()))
}

func (c *common) resetStaticAttr(opt string) {
	v, ok := c.staticRendered[opt]
	var ptr *string
	if ok {
		s := v
		ptr = &s
	}
	switch opt {
	case "icon":
		c.icon = ptr
	case "picture":
		c.picture = ptr
	case "name":
		c.name = ptr
	}
}

func (c *common) renderTriggerAvailability(id string, vars map[string]any) bool {
	if c.availability == nil {
		return true
	}
	res, _, err := c.env.RenderHA(c.availability.Src, vars, template.RenderOptions{ParseResult: true, Strict: true})
	if err != nil {
		c.b.Mutate(func() { c.available = true })
		c.logTriggeredTemplateError(id, err, "availability", "")
		return true
	}
	avail := template.ResultAsBoolean(res)
	c.b.Mutate(func() {
		if res == false {
			c.rendered = map[string]any{}
			for k, v := range c.staticRendered {
				c.rendered[k] = v
			}
			c.resetStaticAttr("icon")
			c.resetStaticAttr("picture")
			if c.name == nil {
				c.resetStaticAttr("name")
			}
		}
		c.available = avail
		if !avail && c.onUnavailable != nil {
			c.onUnavailable()
		}
	})
	return avail
}

// renderTriggerTemplates runs with the entity attribute lock held.
func (c *common) renderTriggerTemplates(id string, vars map[string]any) {
	c.stateRenderErr = false
	rendered := make(map[string]any, len(c.staticRendered)+len(c.templates))
	for k, v := range c.staticRendered {
		rendered[k] = v
	}

	if c.stateOption != "" {
		for _, et := range c.templates {
			if et.option != c.stateOption {
				continue
			}
			res, _, err := c.env.RenderHA(et.t.Src, vars, template.RenderOptions{ParseResult: true})
			if err != nil {
				c.logTriggeredTemplateError(id, err, c.stateOption, "")
				c.rendered = rendered
				c.resetStaticAttr("icon")
				c.resetStaticAttr("picture")
				c.resetStaticAttr("name")
				c.stateRenderErr = true
				return
			}
			rendered[c.stateOption] = res
			break
		}
	}

	for _, et := range c.templates {
		if et.option == c.stateOption || et.option == "availability" {
			continue
		}
		res, _, err := c.env.RenderHA(et.t.Src, vars, template.RenderOptions{ParseResult: true})
		if err != nil {
			c.logTriggeredTemplateError(id, err, et.option, "")
			c.resetStaticAttr(et.option)
			continue
		}
		rendered[et.option] = res
	}

	if c.attrTemplates != nil {
		attrVars := maps.Clone(vars)
		attrs := pyval.NewDict()
		for i := range c.attrTemplates.Len() {
			k, v := c.attrTemplates.At(i)
			attr := k.(string)
			t := v.(*Template)
			val, _, err := c.env.RenderHA(t.Src, attrVars, template.RenderOptions{ParseResult: true})
			if err != nil {
				c.logTriggeredTemplateError(id, err, "", attr)
				continue
			}
			_ = attrs.Set(attr, val)
			attrVars[attr] = val
		}
		c.extra = attrs
	} else if c.attrsTemplate != nil {
		validated := pyval.NewDict()
		res, _, err := c.env.RenderHA(c.attrsTemplate.Src, vars, template.RenderOptions{ParseResult: true})
		if err != nil {
			c.logTriggeredTemplateError(id, err, "", "attributes")
		} else if d, ok := res.(*pyval.Dict); !ok {
			c.logValidationError(res, c.attrsTemplate, "attributes", schema.Errorf("expected dict"))
		} else if v, verr := validateAttributes(id, c.blocked)(d); verr != nil {
			c.logValidationError(res, c.attrsTemplate, "attributes", verr)
		} else {
			validated = v.(*pyval.Dict)
		}
		c.extra = validated
	}

	c.rendered = rendered
}

// handleRenderedResults runs with the entity attribute lock held.
func (c *common) handleRenderedResults() bool {
	if c.stateRenderErr {
		return true
	}
	writeState := false
	for _, et := range c.templates {
		if et.option == "availability" || c.skipRendered[et.option] {
			continue
		}
		res, ok := c.rendered[et.option]
		if !ok {
			writeState = true
			continue
		}
		val := res
		if et.validator != nil {
			v, err := et.validator(res)
			if err != nil {
				c.logValidationError(res, et.t, et.attribute, err)
				val = nil
			} else {
				val = v
			}
		}
		if et.onUpdate != nil {
			et.onUpdate(val)
		} else {
			et.set(val)
		}
		writeState = true
	}
	return writeState
}

// The entity properties TemplateEntity sets; they run with the attribute
// lock held.

func (c *common) Available() bool           { return !c.stateRenderErr && c.available }
func (c *common) Icon() *string             { return c.icon }
func (c *common) EntityPicture() *string    { return c.picture }
func (c *common) Name() entity.Opt[*string] { return entity.Set(c.name) }
func (c *common) ExtraStateAttributes() *pyval.Dict {
	return c.extra
}
func (c *common) AssumedState() bool { return c.assumedState }

// UniqueID is the unique id with the section prefix.
func uniqueID(conf *pyval.Dict, prefix any) *string {
	v, _ := conf.GetStr("unique_id")
	id, _ := v.(string)
	if id == "" {
		return nil
	}
	if p, _ := prefix.(string); p != "" {
		id = p + "-" + id
	}
	return &id
}

// number is tcv.number with no bounds, returning a float.
func (c *common) number(attribute string, res any) any {
	return c.numberIn(attribute, res, nil, nil, false)
}

// numberIn is tcv.number; asInt is return_type int.
func (c *common) numberIn(attribute string, res any, minimum, maximum *float64, asInt bool) any {
	msg := "expected a number"
	switch {
	case minimum != nil && maximum != nil:
		msg += fmt.Sprintf(" between %.1f and %.1f", *minimum, *maximum)
	case minimum != nil:
		msg += fmt.Sprintf(" greater than or equal to %.1f", *minimum)
	case maximum != nil:
		msg += fmt.Sprintf(" less than or equal to %.1f", *maximum)
	}
	if res == nil {
		return nil
	}
	if _, ok := res.(bool); ok {
		c.logResultError(attribute, res, msg)
		return nil
	}
	v, err := schema.CoerceFloat(res)
	if err != nil {
		c.logResultError(attribute, res, msg)
		return nil
	}
	f := v.(float64)
	if asInt {
		f = math.Trunc(f)
	}
	if (minimum != nil && f < *minimum) || (maximum != nil && f > *maximum) {
		c.logResultError(attribute, res, msg)
		return nil
	}
	if asInt {
		return int64(f)
	}
	return f
}

// boolean is tcv.boolean.
func (c *common) boolean(attribute string, res any) any {
	if res == nil {
		return nil
	}
	if b, ok := res.(bool); ok {
		return b
	}
	if v, err := schema.Boolean(res); err == nil {
		return v
	}
	c.logResultError(attribute, res, "expected one of "+strings.Join(slices.Concat(resultOn, resultOff), ", "))
	return nil
}

// resultOn and resultOff are RESULT_ON and RESULT_OFF.
var resultOn, resultOff = []string{"1", "true", "yes", "on", "enable"}, []string{"0", "false", "no", "off", "disable"}

// addAssumed is add_assumed_attribute without optimistic_option: set
// receives the optimistic values of option.
func (c *common) addAssumed(option, action string, set func(any)) {
	c.addAssumedOpt(option, action, "", set)
}

// addAssumedOpt is add_assumed_attribute; optimisticOption "" is None.
func (c *common) addAssumedOpt(option, action, optimisticOption string, set func(any)) {
	if _, ok := c.conf.GetStr(action); !ok {
		return
	}
	override := false
	if optimisticOption != "" {
		v, _ := c.conf.GetStr(optimisticOption)
		override = pyval.Truthy(v)
	}
	if _, ok := c.conf.GetStr(option); ok && !override {
		return
	}
	if c.assumed == nil {
		c.assumed = map[string]func(any){}
	}
	c.assumed[option] = set
}

// updateAssumed is update_assumed_attribute; the attribute lock is held.
func (c *common) updateAssumed(option string, v any) bool {
	set, ok := c.assumed[option]
	if ok {
		set(v)
	}
	return ok
}

// numberV is tcv.number as a template validator.
func (c *common) numberV(attribute string) schema.Validator {
	return func(v any) (any, error) { return c.number(attribute, v), nil }
}

// addScripts is add_script for each action option of conf that is set
// (an empty one too).
func (c *common) addScripts(conf *pyval.Dict, keys ...string) map[string]*script.Script {
	m := map[string]*script.Script{}
	name := "None"
	if c.name != nil {
		name = *c.name
	} else if c.coord != nil {
		if def := defaultNames[c.idFormat]; def != "" {
			name = def
		}
	}
	e := script.Shared(c.hass)
	for _, k := range keys {
		v, ok := conf.GetStr(k)
		if !ok || v == nil {
			continue
		}
		m[k] = e.New(v.(*pyval.List), name+" "+k, Domain, script.Options{})
	}
	return m
}

// hasScript reports whether the action of option key is configured.
func (c *common) hasScript(key string) bool {
	_, ok := c.scripts[key]
	return ok
}

// runScript is async_run_script for the action of option key, if any,
// with run variables vars (nil for none).
func (c *common) runScript(ctx context.Context, key string, vars *pyval.Dict) error {
	s := c.scripts[key]
	if s == nil {
		return nil
	}
	this := c.env.StateFromEntityID(c.thisID())
	run := pyval.DictOf("this", this)
	if c.coord != nil {
		for k, v := range c.coord.triggerVariables() {
			_ = run.Set(k, v)
		}
		c.mu.Lock()
		evars := c.renderedEntityVars
		c.mu.Unlock()
		for k, v := range evars {
			_ = run.Set(k, v)
		}
	} else {
		rendered := c.renderVariables(this)
		if c.runVars != nil {
			for i := range c.runVars.vars.Len() {
				k, _ := c.runVars.vars.At(i)
				_ = run.Set(k, rendered[k.(string)])
			}
		}
	}
	if vars != nil {
		for i := range vars.Len() {
			k, x := vars.At(i)
			_ = run.Set(k, x)
		}
	}
	_, err := s.Run(ctx, run, c.b.Context(), nil)
	return err
}

// WillRemoveFromHass is async_will_remove_from_hass: the scripts are
// unloaded (on their own goroutine: lifecycle hooks must not block).
func (c *common) WillRemoveFromHass(ctx context.Context) {
	if len(c.scripts) == 0 {
		return
	}
	scripts := c.scripts
	c.hass.Go(context.WithoutCancel(ctx), func(ctx context.Context) {
		for _, s := range scripts {
			s.Unload(ctx)
		}
	})
}

type withBlueprint interface {
	setBlueprintPath(string)
	referencedBlueprint() string
}

func (c *common) setBlueprintPath(p string)   { c.blueprintPath = p }
func (c *common) referencedBlueprint() string { return c.blueprintPath }
