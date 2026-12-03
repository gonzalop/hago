package wsapi

import (
	"errors"
	"sort"
	"strconv"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
)

// subscribeAllowlist is SUBSCRIBE_ALLOWLIST: events without sensitive
// data that non-admins may subscribe to (state_changed is filtered per
// entity).
var subscribeAllowlist = map[string]bool{
	"area_registry_updated": true, "component_loaded": true, "core_config_updated": true,
	"device_registry_updated": true, "entity_registry_updated": true, "repairs_issue_registry_updated": true,
	"lovelace_updated": true, "panels_updated": true, "recorder_5min_statistics_generated": true,
	"recorder_hourly_statistics_generated": true, "service_registered": true, "service_removed": true,
	"shopping_list_updated": true, core.EventStateChanged: true, "themes_updated": true,
	"label_registry_updated": true, "labs_updated": true, "category_registry_updated": true,
	"floor_registry_updated": true,
}

func (a *API) registerCore() {
	str := schema.Str
	for _, c := range []*Command{
		{Type: "ping", Handler: handlePing},
		{Type: "supported_features", Fields: []schema.Field{
			schema.F(schema.Required("features"), featuresValidator)}, Handler: handleSupportedFeatures},
		{Type: "subscribe_events", Fields: []schema.Field{
			schema.F(schema.Default("event_type", core.MatchAll), str)}, Handler: handleSubscribeEvents},
		{Type: "unsubscribe_events", Fields: []schema.Field{
			schema.F(schema.Required("subscription"), schema.PositiveInt)}, Handler: handleUnsubscribeEvents},
		{Type: "fire_event", Admin: true, Fields: []schema.Field{
			schema.F(schema.Required("event_type"), str),
			schema.F(schema.Optional("event_data"), schema.IsDict)}, Handler: handleFireEvent},
		{Type: "call_service", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("domain"), str),
			schema.F(schema.Required("service"), str),
			schema.F(schema.Optional("target"), entity.EntityServiceFields),
			schema.F(schema.Optional("service_data"), schema.IsDict),
			schema.F(schema.Default("return_response", false), schema.Bool)}, Handler: handleCallService},
		{Type: "get_states", Handler: handleGetStates},
		{Type: "subscribe_entities", Fields: append([]schema.Field{
			schema.F(schema.Optional("entity_ids"), entity.EntityIDs)}, entityfilter.IncludeExcludeFields...),
			Handler: handleSubscribeEntities},
		{Type: "get_config", Handler: a.handleGetConfig},
		{Type: "get_services", Async: true, Handler: handleGetServices},
		{Type: "entity/source", Handler: a.handleEntitySource},
		{Type: "extract_from_target", Fields: []schema.Field{
			schema.F(schema.Required("target"), entity.TargetFields),
			schema.F(schema.Default("expand_group", false), schema.Bool),
			schema.F(schema.Default("primary_entities_only", true), schema.Bool)}, Handler: a.handleExtractFromTarget},
		{Type: "explain_target", Fields: []schema.Field{
			schema.F(schema.Required("target"), entity.EntityServiceFields),
			schema.F(schema.Default("expand_group", true), schema.Bool),
			schema.F(schema.Default("primary_entities_only", true), schema.Bool)}, Handler: a.handleExplainTarget},
		{Type: "get_triggers_for_target", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("target"), entity.TargetFields),
			schema.F(schema.Default("expand_group", true), schema.Bool)}, Handler: a.handleGetTriggersForTarget},
		{Type: "get_conditions_for_target", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("target"), entity.TargetFields),
			schema.F(schema.Default("expand_group", true), schema.Bool)}, Handler: a.handleGetConditionsForTarget},
		{Type: "get_services_for_target", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("target"), entity.TargetFields),
			schema.F(schema.Default("expand_group", true), schema.Bool)}, Handler: a.handleGetServicesForTarget},
		{Type: "render_template", Async: true, Fields: renderTemplateCommand, Handler: a.handleRenderTemplate},
		{Type: "slugify", Fields: []schema.Field{schema.F(schema.Required("text"), str)}, Handler: handleSlugify},
		{Type: "manifest/list", Async: true, Fields: []schema.Field{
			schema.F(schema.Optional("integrations"), schema.ListOf(str))}, Handler: a.handleManifestList},
		{Type: "manifest/get", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("integration"), str)}, Handler: a.handleManifestGet},
		{Type: "integration/setup_info", Handler: handleSetupInfo},
		{Type: "integration/descriptions", Admin: true, Async: true, Handler: a.handleIntegrationDescriptions},
		{Type: "integration/wait", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("domain"), str)}, Handler: a.handleIntegrationWait},
		{Type: "subscribe_bootstrap_integrations", Handler: handleSubscribeBootstrapIntegrations},
		{Type: "subscribe_bootstrap_progress", Handler: a.handleSubscribeBootstrapProgress},
		{Type: "subscribe_system_state", Admin: true, Handler: handleSubscribeSystemState},
		{Type: "dismiss_system_state", Admin: true, Handler: handleDismissSystemState},
		{Type: "trigger_platforms/subscribe", Async: true, Handler: a.handleSubscribeTriggerPlatforms},
		{Type: "condition_platforms/subscribe", Async: true, Handler: a.handleSubscribeConditionPlatforms},
	} {
		a.Register(c)
	}
}

// featuresValidator is {str: int}.
func featuresValidator(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("expected dict")
	}
	for i := range d.Len() {
		k, val := d.At(i)
		if _, ok := val.(int64); !ok {
			return nil, &schema.Invalid{Msg: "expected int", Path: []any{k}}
		}
	}
	return d, nil
}

func handlePing(c *Conn, m *Msg) error {
	c.Send(pyval.DictOf("id", m.ID, "type", "pong"))
	return nil
}

func handleSupportedFeatures(c *Conn, m *Msg) error {
	f, _ := m.Get("features").(*pyval.Dict)
	c.setSupportedFeatures(f)
	c.SendResult(m.ID, nil)
	return nil
}

// canRead reports whether the user may read an entity's state.
func canRead(u *auth.User, entityID string) bool {
	if u.IsAdmin() {
		return true
	}
	p := u.Permissions()
	return p.AccessAllEntities(auth.PolicyRead) || p.CheckEntity(entityID, auth.PolicyRead)
}

func handleSubscribeEvents(c *Conn, m *Msg) error {
	typ := m.Str("event_type")
	if !subscribeAllowlist[typ] && !c.User.IsAdmin() {
		c.Log.Error("Refusing to allow " + c.description() + " to subscribe to event " + typ)
		return &core.Unauthorized{UserID: c.User.ID}
	}
	id := m.ID
	fwd := func(ev *core.Event) { c.Send(cachedEventJSON(id, ev)) }
	if typ == core.EventStateChanged {
		fwd = func(ev *core.Event) {
			eid, _ := ev.Data.GetStr("entity_id")
			s, _ := eid.(string)
			if canRead(c.User, s) {
				c.Send(cachedEventJSON(id, ev))
			}
		}
	}
	unsub, err := c.Hass.Bus.Listen(typ, fwd, nil)
	if err != nil {
		return &core.HomeAssistantError{Msg: err.Error()}
	}
	c.Subscribe(id, unsub)
	c.SendResult(id, nil)
	return nil
}

func handleUnsubscribeEvents(c *Conn, m *Msg) error {
	if c.Unsubscribe(m.Get("subscription")) {
		c.SendResult(m.ID, nil)
	} else {
		c.SendError(m.ID, ErrNotFound, "Subscription not found.")
	}
	return nil
}

func handleFireEvent(c *Conn, m *Msg) error {
	ctx := c.Context()
	data, _ := m.Get("event_data").(*pyval.Dict)
	if err := c.Hass.Bus.Fire(m.Str("event_type"), data, core.OriginLocal, ctx); err != nil {
		return err
	}
	c.SendResult(m.ID, pyval.DictOf("context", ctx))
	return nil
}

func handleCallService(c *Conn, m *Msg) error {
	domain, service := m.Str("domain"), m.Str("service")
	ctx := c.Context()
	data, _ := m.Get("service_data").(*pyval.Dict)
	target, _ := m.Get("target").(*pyval.Dict)
	rr, _ := m.Get("return_response").(bool)
	resp, err := c.Hass.Services.Call(c.RunContext(), domain, service, data,
		core.CallOptions{Blocking: true, Context: ctx, Target: target, ReturnResponse: rr})
	if err == nil {
		res := pyval.DictOf("context", ctx)
		if rr {
			_ = res.Set("response", resp)
		}
		c.SendResult(m.ID, res)
		return nil
	}
	var snf *core.ServiceNotFound
	var sv *core.ServiceValidationError
	var iv *schema.Invalid
	switch {
	case errors.As(err, &snf) && snf.Domain == domain && snf.Service == service:
		_, tr := HAError(err)
		c.SendErrorTr(m.ID, ErrNotFound, "Service "+domain+"."+service+" not found.", tr)
	case errors.As(err, &snf):
		// Upstream HA Core swaps child and caller in the fallback message string.
		c.SendErrorTr(m.ID, ErrHomeAssistantError,
			"Service "+snf.Domain+"."+snf.Service+" called service "+domain+"."+service+" which was not found.",
			&core.Translation{Domain: Domain, Key: "child_service_not_found", Placeholders: map[string]string{
				"domain": domain, "service": service, "child_domain": snf.Domain, "child_service": snf.Service},
				Order: []string{"domain", "service", "child_domain", "child_service"}})
	case errors.As(err, &iv):
		c.SendError(m.ID, ErrInvalidFormat, iv.Error())
	case errors.As(err, &sv):
		c.Log.Error(sv.Error())
		_, tr := HAError(err)
		c.SendErrorTr(m.ID, ErrServiceValidationError, "Validation error: "+sv.Error(), tr)
	default:
		if ok, tr := HAError(err); ok {
			c.Log.Error("Error during service call to " + domain + "." + service + ": " + err.Error())
			c.SendErrorTr(m.ID, ErrHomeAssistantError, err.Error(), tr)
			return nil
		}
		c.Log.Error("Unexpected exception", "err", err)
		c.SendError(m.ID, ErrUnknownError, err.Error())
	}
	return nil
}

// allowedStates is _async_get_allowed_states.
func allowedStates(c *Conn) []*core.State {
	all := c.Hass.States.All()
	u := c.User
	if u.IsAdmin() || u.Permissions().AccessAllEntities(auth.PolicyRead) {
		return all
	}
	out := all[:0:0]
	for _, s := range all {
		if u.Permissions().CheckEntity(s.EntityID, auth.PolicyRead) {
			out = append(out, s)
		}
	}
	return out
}

func handleGetStates(c *Conn, m *Msg) error {
	buf := []byte{'['}
	n := 0
	for _, s := range allowedStates(c) {
		b, err := s.JSON()
		if err != nil {
			c.Log.Error("Unable to serialize to JSON. Bad data found", "entity_id", s.EntityID, "err", err)
			continue
		}
		if n > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
		n++
	}
	c.Send(resultJSON(m.ID, append(buf, ']')))
	return nil
}

func handleSubscribeEntities(c *Conn, m *Msg) error {
	var ids map[string]bool
	if l, ok := m.Get("entity_ids").(*pyval.List); ok && len(l.Items) > 0 {
		ids = map[string]bool{}
		for _, x := range l.Items {
			ids[x.(string)] = true
		}
	}
	filter := entityfilter.FromIncludeExclude(m.Data)
	if filter.Empty() {
		filter = nil
	}
	wanted := func(id string) bool {
		return (ids == nil || ids[id]) && (filter == nil || filter.Match(id))
	}
	id := m.ID
	// Changes that happen while the initial states are being sent are held
	// back and sent after them, so the client never sees a diff for an
	// entity it does not know yet. A held diff may already be part of the
	// initial states; applying it again changes nothing.
	var mu sync.Mutex
	var held [][]byte
	ready := false
	unsub, _ := c.Hass.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		eid, _ := ev.Data.GetStr("entity_id")
		s, _ := eid.(string)
		if !wanted(s) || !canRead(c.User, s) {
			return
		}
		b := stateDiffJSON(id, ev)
		mu.Lock()
		defer mu.Unlock()
		if !ready {
			held = append(held, b)
			return
		}
		c.Send(b)
	}, nil)
	c.Subscribe(id, unsub)
	c.SendResult(id, nil)

	buf := append([]byte(`{"id":`), pyval.Str(id)...)
	buf = append(buf, `,"type":"event","event":{"a":{`...)
	n := 0
	for _, s := range allowedStates(c) {
		if !wanted(s.EntityID) {
			continue
		}
		b, err := compressedStateJSON(s)
		if err != nil {
			c.Log.Error("Unable to serialize to JSON. Bad data found", "entity_id", s.EntityID, "err", err)
			continue
		}
		if n > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
		n++
	}
	c.Send(append(buf, "}}}"...))
	mu.Lock()
	ready = true
	for _, b := range held {
		c.Send(b)
	}
	held = nil
	mu.Unlock()
	return nil
}

// stateDiffJSON is cached_state_diff_message.
func stateDiffJSON(id int64, ev *core.Event) []byte {
	body, err := pyval.Orjson(pyval.DictOf("type", "event", "event", stateDiffEvent(ev)))
	if err != nil {
		return invalidJSONMessage(id)
	}
	b := make([]byte, 0, len(body)+28)
	b = append(b, body[:len(body)-1]...)
	b = append(b, `,"id":`...)
	b = strconv.AppendInt(b, id, 10)
	return append(b, '}')
}

func (a *API) handleGetConfig(c *Conn, m *Msg) error {
	conf := a.config.AsDict()
	if c.User.LocalOnly() {
		conf.Delete("external_url")
	}
	c.SendResult(m.ID, conf)
	return nil
}

func handleGetServices(c *Conn, m *Msg) error {
	c.Send(resultJSON(m.ID, serviceDescriptionsJSON(c.Hass)))
	return nil
}

// servicesYAMLCache holds loaded services.yaml per domain; the embedded
// files never change. Values are read-only.
var servicesYAMLCache sync.Map

// ServicesYAML returns the parsed and validated services.yaml dictionary for domain.
func ServicesYAML(domain string) *pyval.Dict {
	return servicesYAML(domain)
}

func servicesYAML(domain string) *pyval.Dict {
	if v, ok := servicesYAMLCache.Load(domain); ok {
		return v.(*pyval.Dict)
	}
	yml, _, _ := metadata.YAML(domain, "services.yaml")
	d, _ := yml.(*pyval.Dict)
	if d != nil {
		// As in HA, a file that does not validate describes nothing.
		d, _ = loadServices(d)
	}
	servicesYAMLCache.Store(domain, d)
	return d
}

// serviceDescriptionsJSON is async_get_all_service_descriptions as JSON.
func serviceDescriptionsJSON(h *core.Hass) []byte {
	b, _ := pyval.Orjson(ServiceDescriptions(h))
	return b
}

// ServiceDescriptions is async_get_all_descriptions: the services of each
// domain, in registration order, with their services.yaml descriptions.
func ServiceDescriptions(h *core.Hass) *pyval.Dict {
	out := pyval.NewDict()
	for _, ds := range h.Services.Ordered() {
		domainYAML := servicesYAML(ds.Domain)
		d := pyval.NewDict()
		for i, name := range ds.Names {
			if set := h.Services.Description(ds.Domain, name); set != nil {
				_ = d.Set(name, set)
				continue
			}
			var y *pyval.Dict
			if domainYAML != nil {
				v, _ := domainYAML.GetStr(name)
				y, _ = v.(*pyval.Dict)
			}
			fields := any(pyval.NewDict())
			desc := pyval.NewDict()
			if y != nil {
				if f, ok := y.GetStr("fields"); ok {
					fields = f
				}
			}
			_ = desc.Set("fields", fields)
			for _, k := range []string{"description", "name", "target"} {
				if y == nil {
					break
				}
				if v, ok := y.GetStr(k); ok {
					_ = desc.Set(k, v)
				}
			}
			if r := ds.Services[i].SupportsResponse; r != core.ResponseNone && r != "" {
				_ = desc.Set("response", pyval.DictOf("optional", r == core.ResponseOptional))
			}
			_ = d.Set(name, desc)
		}
		_ = out.Set(ds.Domain, d)
	}
	return out
}

func (a *API) handleEntitySource(c *Conn, m *Msg) error {
	out := pyval.NewDict()
	if a.entities != nil {
		ids, srcs := a.entities.Sources()
		all := c.User.Permissions().AccessAllEntities(auth.PolicyRead)
		for _, id := range ids {
			if all || c.User.Permissions().CheckEntity(id, auth.PolicyRead) {
				_ = out.Set(id, pyval.DictOf("domain", srcs[id].Domain))
			}
		}
	}
	c.SendResult(m.ID, out)
	return nil
}

func (a *API) handleExtractFromTarget(c *Conn, m *Msg) error {
	target, _ := m.Get("target").(*pyval.Dict)
	eg, _ := m.Get("expand_group").(bool)
	po, _ := m.Get("primary_entities_only").(bool)
	sel := a.entities.ExtractReferenced(entity.NewTargetSelection(target), eg, po)
	list := func(s entity.IDSet) *pyval.List {
		ids := make([]string, 0, len(s))
		for id := range s {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		l := pyval.NewList()
		for _, id := range ids {
			l.Items = append(l.Items, id)
		}
		return l
	}
	allowedEntities := make(entity.IDSet, len(sel.All()))
	for id := range sel.All() {
		if canRead(c.User, id) {
			allowedEntities[id] = struct{}{}
		}
	}
	c.SendResult(m.ID, pyval.DictOf(
		"referenced_entities", list(allowedEntities),
		"referenced_devices", list(sel.ReferencedDevices),
		"referenced_areas", list(sel.ReferencedAreas),
		"missing_devices", list(sel.MissingDevices),
		"missing_areas", list(sel.MissingAreas),
		"missing_floors", list(sel.MissingFloors),
		"missing_labels", list(sel.MissingLabels),
	))
	return nil
}

func (a *API) handleExplainTarget(c *Conn, m *Msg) error {
	target, _ := m.Get("target").(*pyval.Dict)
	eg, _ := m.Get("expand_group").(bool)
	po, _ := m.Get("primary_entities_only").(bool)
	exp := a.entities.ExplainTarget(entity.NewTargetSelection(target), eg, po)

	sortedList := func(s entity.IDSet) *pyval.List {
		ids := make([]string, 0, len(s))
		for id := range s {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		l := pyval.NewList()
		for _, id := range ids {
			l.Items = append(l.Items, id)
		}
		return l
	}
	permittedEntities := func(s entity.IDSet) *pyval.List {
		ids := make([]string, 0, len(s))
		for id := range s {
			if c.User.Permissions().CheckEntity(id, auth.PolicyRead) {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		l := pyval.NewList()
		for _, id := range ids {
			l.Items = append(l.Items, id)
		}
		return l
	}

	includes := pyval.NewList()
	for _, inc := range exp.Includes {
		includes.Items = append(includes.Items, pyval.DictOf(
			"type", inc.Type,
			"id", inc.ID,
			"entities", permittedEntities(inc.Entities),
			"referenced_areas", sortedList(inc.ReferencedAreas),
			"referenced_devices", sortedList(inc.ReferencedDevices),
		))
	}
	excludes := pyval.NewList()
	for _, ex := range exp.Excludes {
		removed := pyval.NewList()
		for _, r := range ex.Removed {
			ents := permittedEntities(r.Entities)
			if len(ents.Items) > 0 {
				removed.Items = append(removed.Items, pyval.DictOf(
					"type", r.Type,
					"id", r.ID,
					"entities", ents,
				))
			}
		}
		excludes.Items = append(excludes.Items, pyval.DictOf(
			"type", ex.Type,
			"id", ex.ID,
			"removed", removed,
		))
	}
	c.SendResult(m.ID, pyval.DictOf("includes", includes, "excludes", excludes))
	return nil
}

func handleSlugify(c *Conn, m *Msg) error {
	c.SendResult(m.ID, pyval.DictOf("slug", slug.Slugify(m.Str("text"), "_")))
	return nil
}

// manifest returns an embedded manifest as Integration.manifest.
func manifest(domain string) (*pyval.Dict, bool) {
	b, ok := metadata.File(domain, "manifest.json")
	if !ok {
		return nil, false
	}
	v, err := pyval.FromJSON(b)
	d, _ := v.(*pyval.Dict)
	if err != nil || d == nil {
		return nil, false
	}
	_ = d.Set("is_built_in", true)
	_ = d.Set("overwrites_built_in", false)
	return d, true
}

func (a *API) handleManifestList(c *Conn, m *Msg) error {
	var domains []string
	if l, ok := m.Get("integrations").(*pyval.List); ok && len(l.Items) > 0 {
		for _, x := range l.Items {
			domains = append(domains, x.(string))
		}
	} else {
		domains = a.config.Components().All()
	}
	out := pyval.NewList()
	for _, d := range domains {
		if mf, ok := manifest(d); ok {
			out.Items = append(out.Items, mf)
			continue
		}
		if a.manifestFallback != nil {
			if mf, ok, err := a.manifestFallback(c.RunContext(), d); err == nil && ok && mf != nil {
				out.Items = append(out.Items, mf)
				continue
			}
		}
		c.Log.Error("Unable to get manifest for integration " + d + ": Integration '" + d + "' not found.")
	}
	c.SendResult(m.ID, out)
	return nil
}

func (a *API) handleManifestGet(c *Conn, m *Msg) error {
	domain := m.Str("integration")
	mf, ok := manifest(domain)
	if !ok && a.manifestFallback != nil {
		var err error
		mf, ok, err = a.manifestFallback(c.RunContext(), domain)
		if err != nil {
			c.Log.Debug("Sidecar manifest fallback failed", "domain", domain, "error", err)
			ok = false
		}
	}
	if !ok || mf == nil {
		c.SendError(m.ID, ErrNotFound, "Integration not found")
		return nil
	}
	c.SendResult(m.ID, mf)
	return nil
}

func handleSetupInfo(c *Conn, m *Msg) error {
	// shortcut: hago records no per-integration setup timings yet.
	c.SendResult(m.ID, pyval.NewList())
	return nil
}

// integrationDescriptions is async_get_integration_descriptions:
// {"core": generated/integrations.json, "custom": {"integration": {}, "helper": {}}}.
var integrationDescriptions = sync.OnceValues(func() (any, error) {
	coreFlows, err := pyval.FromJSON(metadata.IntegrationDescriptions())
	if err != nil {
		return nil, err
	}
	if coreDict, ok := coreFlows.(*pyval.Dict); ok {
		if intVal, ok := coreDict.GetStr("integration"); ok {
			if intDict, ok := intVal.(*pyval.Dict); ok {
				_ = intDict.Set("sidecar", pyval.DictOf(
					"name", "Home Assistant Sidecar",
					"integration_type", "hub",
					"config_flow", true,
					"iot_class", "local_push",
					"single_config_entry", true,
				))
				_ = intDict.Set("tuya_local", pyval.DictOf(
					"name", "Tuya Local",
					"integration_type", "device",
					"config_flow", true,
					"iot_class", "local_push",
				))
				_ = intDict.Set("wyzeapi", pyval.DictOf(
					"name", "Wyze",
					"integration_type", "hub",
					"config_flow", true,
					"iot_class", "cloud_polling",
				))
			}
		}
	}
	return pyval.DictOf(
		"core", coreFlows,
		"custom", pyval.DictOf(
			"integration", pyval.NewDict(),
			"helper", pyval.NewDict(),
		),
	), nil
})

// handleIntegrationDescriptions is handle_integration_descriptions.
func (a *API) handleIntegrationDescriptions(c *Conn, m *Msg) error {
	v, err := integrationDescriptions()
	if err != nil {
		return err
	}
	base, ok := v.(*pyval.Dict)
	if !ok {
		c.SendResult(m.ID, v)
		return nil
	}
	coreFlows, _ := base.GetStr("core")
	customFlows, _ := base.GetStr("custom")
	if a.customIntegrationDescriptions != nil {
		if custom, cerr := a.customIntegrationDescriptions(c.RunContext()); cerr == nil && custom != nil {
			customFlows = custom
		}
	}
	if a.nativeFlowDomains != nil {
		if coreDict, ok := coreFlows.(*pyval.Dict); ok {
			doms := a.nativeFlowDomains()
			native := make(map[string]bool, len(doms))
			for _, d := range doms {
				native[d] = true
			}
			hasSidecar := a.hasSidecar != nil && a.hasSidecar()
			coreFlows = filterIntegrationDescriptions(coreDict, native, !hasSidecar)
		}
	}
	c.SendResult(m.ID, pyval.DictOf("core", coreFlows, "custom", customFlows))
	return nil
}

// filterIntegrationDescriptions adapts HA's generated integrations.json for
// hago's Add Integration UI.
//
// Intentional deviation from upstream Home Assistant:
//  1. Always adds a "hago" brand entry grouping every native integration with a
//     config flow so users can find native integrations by searching "hago"
//     even when a sidecar is connected (the unmodified upstream frontend does
//     not allow adding custom "Browse by" categories from the backend).
//  2. When filterToNative is true (no active sidecar), filters core.integration
//     and core.helper down to domains hago actually handles natively so the
//     Add Integration dialog doesn't list ~3,000 upstream integrations that
//     would fail when clicked.
func filterIntegrationDescriptions(coreDict *pyval.Dict, native map[string]bool, filterToNative bool) *pyval.Dict {
	out := coreDict.Copy()
	hagoNative := pyval.NewDict()

	if intDict, ok := coreDict.DictOK("integration"); ok {
		var dst *pyval.Dict
		if filterToNative {
			dst = pyval.NewDict()
		} else {
			dst = intDict.Copy()
		}
		for i := range intDict.Len() {
			k, val := intDict.At(i)
			ks, ok := k.(string)
			if !ok {
				continue
			}
			entry, ok := val.(*pyval.Dict)
			if !ok {
				continue
			}
			if sub, hasSub := entry.DictOK("integrations"); hasSub {
				var keptSub *pyval.Dict
				if filterToNative {
					keptSub = pyval.NewDict()
				}
				for j := range sub.Len() {
					sk, sval := sub.At(j)
					sks, ok := sk.(string)
					if !ok || !native[sks] {
						continue
					}
					subEntry, ok := sval.(*pyval.Dict)
					if !ok {
						continue
					}
					if subEntry.BoolOr("config_flow", false) {
						_ = hagoNative.Set(sks, subEntry)
					}
					if filterToNative {
						_ = keptSub.Set(sks, subEntry)
					}
				}
				if filterToNative && keptSub.Len() > 0 {
					brand := entry.Copy()
					_ = brand.Set("integrations", keptSub)
					_ = dst.Set(ks, brand)
				}
				continue
			}

			if native[ks] {
				if entry.BoolOr("config_flow", false) {
					_ = hagoNative.Set(ks, entry)
				}
				if filterToNative {
					_ = dst.Set(ks, entry)
				}
				continue
			}
			if filterToNative {
				if sb, ok := entry.StrOK("supported_by"); ok && native[sb] {
					_ = dst.Set(ks, entry)
				}
			}
		}
		if hagoNative.Len() > 0 {
			_ = dst.Set("hago", pyval.DictOf(
				"name", "hago (Native)",
				"integrations", hagoNative,
			))
		}
		_ = out.Set("integration", dst)
	}

	if filterToNative {
		if helperDict, ok := coreDict.DictOK("helper"); ok {
			dst := pyval.NewDict()
			for i := range helperDict.Len() {
				k, val := helperDict.At(i)
				ks, ok := k.(string)
				if !ok {
					continue
				}
				entry, ok := val.(*pyval.Dict)
				if !ok {
					continue
				}
				// Storage helpers (counter, input_*, schedule, timer) have
				// config_flow=false and are native in hago; config-flow helpers
				// are kept only if registered natively.
				if !entry.BoolOr("config_flow", false) || native[ks] {
					_ = dst.Set(ks, entry)
				}
			}
			_ = out.Set("helper", dst)
		}
	}

	return out
}

func (a *API) handleIntegrationWait(c *Conn, m *Msg) error {
	// Integrations are set up before the HTTP server starts.
	c.SendResult(m.ID, pyval.DictOf("integration_loaded", a.config.Components().Has(m.Str("domain"))))
	return nil
}

func handleSubscribeBootstrapIntegrations(c *Conn, m *Msg) error {
	// Bootstrap is over before clients can connect: nothing will be sent.
	c.Subscribe(m.ID, func() {})
	c.SendResult(m.ID, nil)
	return nil
}

func (a *API) handleSubscribeBootstrapProgress(c *Conn, m *Msg) error {
	c.SendResult(m.ID, nil)
	c.Subscribe(m.ID, func() {})
	if a.progress != nil {
		c.SendEvent(m.ID, a.progress())
	}
	return nil
}

// systemState is SystemState().as_dict(): nothing in hago asks for a
// restart or reboot yet.
func handleSubscribeSystemState(c *Conn, m *Msg) error {
	unsub := c.Hass.SubscribeSystemState(func(st core.SystemState) {
		c.SendEvent(m.ID, st.AsDict())
	})
	c.Subscribe(m.ID, unsub)
	c.SendResult(m.ID, nil)
	c.SendEvent(m.ID, c.Hass.SystemState().AsDict())
	return nil
}

func handleDismissSystemState(c *Conn, m *Msg) error {
	c.Hass.DismissSystemState()
	c.SendResult(m.ID, nil)
	return nil
}

var (
	triggerYAMLCache   sync.Map // domain -> *pyval.Dict
	conditionYAMLCache sync.Map // domain -> *pyval.Dict
)

func platformDescriptionsYAML(cache *sync.Map, domain, file string) *pyval.Dict {
	if v, ok := cache.Load(domain); ok {
		return v.(*pyval.Dict)
	}
	yml, _, _ := metadata.YAML(domain, file)
	d, _ := yml.(*pyval.Dict)
	if d != nil {
		d, _ = loadDescriptions(d)
	}
	cache.Store(domain, d)
	return d
}

// TriggerDescriptions returns trigger descriptions from embedded triggers.yaml
// for all loaded components (helpers/trigger/descriptions.py).
func (a *API) TriggerDescriptions() *pyval.Dict {
	return a.collectDescriptions(&triggerYAMLCache, "triggers.yaml")
}

// ConditionDescriptions returns condition descriptions from embedded
// conditions.yaml for all loaded components (helpers/condition/descriptions.py).
func (a *API) ConditionDescriptions() *pyval.Dict {
	return a.collectDescriptions(&conditionYAMLCache, "conditions.yaml")
}

func (a *API) collectDescriptions(cache *sync.Map, file string) *pyval.Dict {
	out := pyval.NewDict()
	if a.config == nil {
		return out
	}
	seen := map[string]bool{}
	domains := a.config.Components().All()
	for _, d := range domains {
		seen[d] = true
	}
	for _, d := range metadata.VirtualAutomationDomains {
		if !seen[d] {
			seen[d] = true
			domains = append(domains, d)
		}
	}
	sort.Strings(domains)
	for _, dom := range domains {
		d := platformDescriptionsYAML(cache, dom, file)
		if d == nil {
			continue
		}
		for i := range d.Len() {
			k, v := d.At(i)
			entry, ok := v.(*pyval.Dict)
			if !ok || entry == nil {
				continue
			}
			fields := any(pyval.NewDict())
			if f, ok := entry.GetStr("fields"); ok && f != nil {
				fields = f
			}
			desc := pyval.NewDict()
			_ = desc.Set("fields", fields)
			if target, ok := entry.GetStr("target"); ok && target != nil {
				_ = desc.Set("target", target)
			}
			absKey := dom + "." + pyval.Str(k)
			if pyval.Str(k) == "_" {
				absKey = dom
			}
			_ = out.Set(absKey, desc)
		}
	}
	return out
}

func (a *API) handleSubscribeTriggerPlatforms(c *Conn, m *Msg) error {
	c.Subscribe(m.ID, func() {})
	c.SendResult(m.ID, nil)
	c.SendEvent(m.ID, a.TriggerDescriptions())
	return nil
}

func (a *API) handleSubscribeConditionPlatforms(c *Conn, m *Msg) error {
	c.Subscribe(m.ID, func() {})
	c.SendResult(m.ID, nil)
	c.SendEvent(m.ID, a.ConditionDescriptions())
	return nil
}
