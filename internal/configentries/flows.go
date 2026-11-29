package configentries

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/ulid"
)

// Flow sources besides user, ignore, system and import.
const (
	SourceReauth      = "reauth"
	SourceReconfigure = "reconfigure"
	SourceDiscovery   = "discovery"
)

// EventFlowDiscovered is fired when a discovery flow stays in progress.
const EventFlowDiscovered = "config_entry_discovered"

// DiscoveryKey builds a DiscoveryKey dict for a discovery flow context.
func DiscoveryKey(domain string, key any, version int) *pyval.Dict {
	return pyval.DictOf("domain", domain, "key", key, "version", int64(version))
}

// DefaultDiscoveryUniqueID marks a discovery flow without a unique id.
const DefaultDiscoveryUniqueID = "default_discovery_unique_id"

const haDomain = "homeassistant"

// discoverySources are DISCOVERY_SOURCES.
var discoverySources = map[string]bool{
	"bluetooth": true, "dhcp": true, SourceDiscovery: true, "hardware": true, "hassio": true, "homekit": true,
	SourceImport: true, "integration_discovery": true, "mqtt": true, "ssdp": true, SourceSystem: true, "usb": true,
	"zeroconf": true,
}

// Flow types of a result's next_flow (FlowType).
const (
	FlowTypeConfig     = "config_flow"
	FlowTypeOptions    = "options_flow"
	FlowTypeSubentries = "config_subentries_flow"
)

// flows are the three flow managers and their bookkeeping.
type flows struct {
	config, options, subentries *flow.Manager

	mu         sync.Mutex
	subs       []*func(change, flowID string)
	reauthKept map[string]bool
	pending    []pendingFlow
	dispatcher bool // a start listener is queued
}

type pendingFlow struct {
	domain    string
	ctx, data *pyval.Dict
}

func (m *Manager) initFlows() {
	m.fl.config = flow.NewManager(flow.Options{Hass: m.hass, Hooks: configHooks{m}, Log: m.log})
	m.fl.options = flow.NewManager(flow.Options{Hass: m.hass, Hooks: optionsHooks{m}, Log: m.log})
	m.fl.subentries = flow.NewManager(flow.Options{Hass: m.hass, Hooks: subentryHooks{m}, Log: m.log})
	m.fl.reauthKept = map[string]bool{}
}

// Flows is the config flow manager (hass.config_entries.flow); start
// flows with InitFlow.
func (m *Manager) Flows() *flow.Manager { return m.fl.config }

// OptionsFlows is hass.config_entries.options, handlers being entry ids.
func (m *Manager) OptionsFlows() *flow.Manager { return m.fl.options }

// SubentryFlows is hass.config_entries.subentries, handlers being
// [2]string{entry_id, subentry_type}.
func (m *Manager) SubentryFlows() *flow.Manager { return m.fl.subentries }

// FlowDomains are the domains with a config flow handler.
func (m *Manager) FlowDomains() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for d, i := range m.integrations {
		if i.Flow != nil && i.Flow.New != nil {
			out = append(out, d)
		}
	}
	return out
}

// SubscribeFlows is async_subscribe_flow: fn hears "added" and "removed"
// for flows not started by the user (discovery and reauth).
func (m *Manager) SubscribeFlows(fn func(change, flowID string)) (remove func()) {
	p := &fn
	m.fl.mu.Lock()
	m.fl.subs = append(m.fl.subs, p)
	m.fl.mu.Unlock()
	return func() {
		m.fl.mu.Lock()
		m.fl.subs = deleteFunc(m.fl.subs, p)
		m.fl.mu.Unlock()
	}
}

func (m *Manager) notifyFlows(change, flowID string) {
	m.fl.mu.Lock()
	subs := slices.Clone(m.fl.subs)
	m.fl.mu.Unlock()
	for _, fn := range subs {
		(*fn)(change, flowID)
	}
}

func ctxStr(ctx *pyval.Dict, k string) (string, bool) {
	v, ok := ctx.GetStr(k)
	s, isStr := v.(string)
	return s, ok && isStr
}

func (m *Manager) hasEntries(domain string, includeIgnore bool) bool {
	return len(m.Entries(domain, includeIgnore, true)) > 0
}

func (m *Manager) singleConfigEntry(domain string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.integration(domain)
	return i != nil && i.SingleConfigEntry
}

// InitFlow is ConfigEntriesFlowManager.async_init: ctx needs a source.
func (m *Manager) InitFlow(handler string, ctx, data *pyval.Dict) (*flow.Result, error) {
	source, ok := "", false
	if ctx != nil {
		source, ok = ctxStr(ctx, "source")
	}
	if !ok {
		return nil, errors.New("'Context not set or doesn't have a source set'")
	}
	if source == SourceReauth || source == SourceReconfigure {
		if _, has := ctx.GetStr("entry_id"); !has {
			return nil, &core.HomeAssistantError{Msg: "Cannot initialize a " + source + " flow without a link to the config entry"}
		}
	}
	flowID := ulid.At(m.hass.Now())
	if source != SourceIgnore && source != SourceReauth && source != SourceReconfigure &&
		(m.hasEntries(handler, false) || (m.hasEntries(handler, true) && source != SourceUser)) &&
		m.singleConfigEntry(handler) {
		return flow.BareAbort(flowID, handler, "single_instance_allowed", new(haDomain)), nil
	}
	r, err := m.fl.config.InitWith(flow.InitOptions{ID: flowID}, handler, ctx, data)
	if err != nil {
		return nil, err
	}
	if r.Type.NotComplete() && discoverySources[source] {
		_ = m.hass.Bus.Fire(EventFlowDiscovered, nil, core.OriginLocal, nil)
	}
	if r.Type.NotComplete() && (discoverySources[source] || source == SourceReauth) {
		m.notifyFlows("added", flowID)
	}
	return r, nil
}

// CreateDiscoveryFlow is discovery_flow.async_create_flow: the flow
// starts in the background, once the instance is running.
func (m *Manager) CreateDiscoveryFlow(domain string, ctx, data *pyval.Dict) {
	m.fl.mu.Lock()
	if m.fl.dispatcher || m.hass.State() != core.StateRunning {
		if !m.fl.dispatcher {
			m.fl.dispatcher = true
			m.hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
				m.fl.mu.Lock()
				pending := m.fl.pending
				m.fl.pending = nil
				m.fl.mu.Unlock()
				for _, p := range pending {
					m.initDiscoveryFlow(p.domain, p.ctx, p.data)
				}
			})
		}
		if m.hass.State() != core.StateRunning {
			m.fl.pending = append(m.fl.pending, pendingFlow{domain, ctx, data})
			m.fl.mu.Unlock()
			return
		}
	}
	m.fl.mu.Unlock()
	m.initDiscoveryFlow(domain, ctx, data)
}

func (m *Manager) initDiscoveryFlow(domain string, ctx, data *pyval.Dict) {
	if m.hasMatchingDiscoveryFlow(domain, ctx, data) || m.hass.State() == core.StateStopping {
		return
	}
	m.goTrack(func() {
		if _, err := m.InitFlow(domain, ctx, data); err != nil {
			m.ownLog().Error("Error doing job: discovery flow "+domain, "error", err)
		}
	})
}

// hasMatchingDiscoveryFlow is async_has_matching_discovery_flow.
func (m *Manager) hasMatchingDiscoveryFlow(domain string, ctx, data *pyval.Dict) bool {
	for _, i := range m.fl.config.ProgressByHandler(domain, true, ctx) {
		if f := m.fl.config.Flow(i.FlowID); f != nil && pyval.Equal(dictOrNone(f.InitData), dictOrNone(data)) {
			return true
		}
	}
	return false
}

// DismissDiscoveryFlows aborts in-progress discovery flows matching fn,
// skipping flows marked dismiss_protected by user interaction.
func (m *Manager) DismissDiscoveryFlows(fn func(*flow.Flow) bool) {
	for _, info := range m.fl.config.Progress(false) {
		f := m.fl.config.Flow(info.FlowID)
		if f == nil || !discoverySources[f.Source()] {
			continue
		}
		if prot, _ := f.ContextValue("dismiss_protected"); prot == true {
			continue
		}
		if fn(f) {
			_ = m.fl.config.Abort(f.ID)
		}
	}
}

// configHooks are ConfigEntriesFlowManager's.
type configHooks struct{ m *Manager }

func (h configHooks) BeforeConfigure(f *flow.Flow) {
	if discoverySources[f.Source()] {
		f.SetContext("dismiss_protected", true)
	}
}

func (h configHooks) CreateFlow(f *flow.Flow, ctx, _ *pyval.Dict) (flow.Handler, error) {
	m := h.m
	m.mu.Lock()
	integ := m.integration(f.Handler.(string))
	m.mu.Unlock()
	if integ == nil || integ.Flow == nil || integ.Flow.New == nil {
		return nil, &flow.UnknownHandler{}
	}
	source, ok := ctxStr(ctx, "source")
	if !ok {
		return nil, errors.New("'Context not set or doesn't have a source set'")
	}
	f.InitStep = source
	cf := &ConfigFlow{Flow: f, m: m, Version: integ.Flow.Version, MinorVersion: integ.Flow.MinorVersion}
	if cf.Version == 0 {
		cf.Version = 1
	}
	if cf.MinorVersion == 0 {
		cf.MinorVersion = 1
	}
	f.Owner = cf
	cf.handler = &configHandler{impl: integ.Flow.New(cf), cf: cf}
	return cf.handler, nil
}

func (h configHooks) Removed(f *flow.Flow) {
	m := h.m
	if f.Source() == SourceReauth {
		m.fl.mu.Lock()
		kept := m.fl.reauthKept[f.ID]
		delete(m.fl.reauthKept, f.ID)
		m.fl.mu.Unlock()
		if v, ok := f.ContextValue("entry_id"); !kept && ok && v != nil {
			if r := m.env.Registries; r != nil {
				r.Issues.Delete(haDomain, reauthIssueID(f.Handler.(string), pyval.Str(v)))
			}
		}
	}
	if s := f.Source(); f.Current() != nil && (discoverySources[s] || s == SourceReauth) {
		m.notifyFlows("removed", f.ID)
	}
}

func reauthIssueID(domain, entryID string) string {
	return "config_entry_reauth_" + domain + "_" + entryID
}

// validateNextFlow is _async_validate_next_flow.
func (m *Manager) validateNextFlow(r *flow.Result) error {
	v, ok := r.ExtraValue("next_flow")
	if !ok || v == nil {
		return nil
	}
	t, _ := v.(pyval.Tuple)
	typ, _ := t[0].(string)
	id, _ := t[1].(string)
	var fm *flow.Manager
	switch typ {
	case FlowTypeConfig:
		fm = m.fl.config
	case FlowTypeOptions:
		fm = m.fl.options
	case FlowTypeSubentries:
		fm = m.fl.subentries
	default:
		return &core.HomeAssistantError{Msg: "Invalid flow type: " + typ}
	}
	_, err := fm.Get(id)
	return err
}

// pendingEntry is what CreateEntry hands FinishFlow.
type pendingEntry struct {
	options    *pyval.Dict
	subentries []Subentry
}

func (h configHooks) FinishFlow(f *flow.Flow, r *flow.Result) (*flow.Result, error) {
	m := h.m
	cf := f.Owner.(*ConfigFlow)
	domain := f.Handler.(string)
	if r.Type != flow.CreateEntry {
		if dk, dkDomain, ok := flowDiscoveryKey(f); ok {
			if uid, hasUID := cf.UniqueID(); hasUID {
				if entry := m.EntryForUniqueID(domain, uid); entry != nil {
					m.appendDiscoveryKey(entry, dkDomain, dk)
				}
			}
		}
		return r, m.validateNextFlow(r)
	}
	single := m.singleConfigEntry(domain)
	if m.hasEntries(domain, false) && single && f.Source() != SourceIgnore {
		return flow.BareAbort(f.ID, domain, "single_instance_allowed", new(haDomain)), nil
	}
	uid, hasUID := cf.UniqueID()
	for _, p := range m.fl.config.ProgressByHandler(domain, false, nil) {
		if p.FlowID == f.ID {
			continue
		}
		pu, _ := ctxStr(p.Context, "unique_id")
		if (hasUID && uid != "" && pu == uid) || pu == DefaultDiscoveryUniqueID || single {
			_ = m.fl.config.Abort(p.FlowID)
		}
	}
	var existing *Entry
	if hasUID {
		if uid == DefaultDiscoveryUniqueID {
			_, _ = cf.SetUniqueID(nil, true)
			hasUID = false
		} else {
			existing = m.EntryForUniqueID(domain, uid)
		}
	}
	if existing != nil && existing.Source() != SourceIgnore {
		m.ownLog().Warn(fmt.Sprintf("Detected that integration '%s' creates a config entry when another entry with the same unique ID exists. This will stop working in Home Assistant 2026.3, please %s", domain, reportIssue(domain)))
	}
	bg := context.Background()
	if existing != nil {
		if st, _ := existing.State(); st.Recoverable() {
			if _, err := m.Unload(bg, existing.EntryID); err != nil {
				return nil, err
			}
		}
	}
	pe, _ := r.Value.(*pendingEntry)
	if pe == nil {
		pe = &pendingEntry{}
	}
	n := NewEntry{Domain: domain, Title: pyval.Str(orEmpty(r.Title)), Source: f.Source(), Data: r.Data,
		Options: pe.options, Subentries: pe.subentries, Version: cf.Version, MinorVersion: cf.MinorVersion}
	if dk, dkDomain, ok := flowDiscoveryKey(f); ok {
		n.DiscoveryKeys = pyval.DictOf(dkDomain, pyval.NewList(dk.Copy()))
	}
	if hasUID {
		n.UniqueID = &uid
	}
	if existing != nil {
		if _, err := m.removeKeepingRegistries(bg, existing.EntryID); err != nil {
			return nil, err
		}
	}
	e, err := m.Add(bg, n)
	if err != nil && e == nil {
		return nil, err
	}
	if existing != nil {
		m.cleanUp(existing)
	}
	r.Value = e
	r.SetExtra("result", e.JSON())
	if existing == nil {
		if oc, ok := cf.handler.impl.(interface {
			OnCreateEntry(*flow.Result) (*flow.Result, error)
		}); ok {
			if r, err = oc.OnCreateEntry(r); err != nil {
				return nil, err
			}
		}
		if err := m.validateNextFlow(r); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func orEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func flowDiscoveryKey(f *flow.Flow) (*pyval.Dict, string, bool) {
	v, ok := f.ContextValue("discovery_key")
	if !ok {
		return nil, "", false
	}
	dk, ok := v.(*pyval.Dict)
	if !ok {
		return nil, "", false
	}
	domain, ok := ctxStr(dk, "domain")
	if !ok || domain == "" {
		return nil, "", false
	}
	return dk, domain, true
}

func (m *Manager) appendDiscoveryKey(e *Entry, dkDomain string, dk *pyval.Dict) {
	cur := e.DiscoveryKeys()
	var items []any
	if v, ok := cur.GetStr(dkDomain); ok {
		if l, ok := v.(*pyval.List); ok {
			items = append(items, l.Items...)
		}
	}
	for _, existing := range items {
		if pyval.Equal(existing, dk) {
			return
		}
	}
	items = append(items, dk.Copy())
	if len(items) > 10 {
		items = items[len(items)-10:]
	}
	_ = cur.Set(dkDomain, pyval.NewList(items...))
	_, _ = m.Update(e, Update{DiscoveryKeys: cur})
}

// configHandler adds ConfigFlow's default steps to an integration's.
type configHandler struct {
	impl flow.Handler
	cf   *ConfigFlow
}

func (h *configHandler) Step(id string) flow.StepFunc {
	if s := h.impl.Step(id); s != nil {
		return s
	}
	switch id {
	case SourceUser:
		return func(*pyval.Dict) (*flow.Result, error) { return h.cf.Abort("not_implemented", nil, nil), nil }
	case SourceIgnore:
		return h.cf.stepIgnore
	}
	return nil
}

func (h *configHandler) ClassName() string { return flow.ClassName(h.impl) }

// SetupPreview implements flow.PreviewSetter.
func (h *configHandler) SetupPreview() {
	if ps, ok := h.impl.(flow.PreviewSetter); ok {
		ps.SetupPreview()
	}
}

func (h *configHandler) Remove() {
	if r, ok := h.impl.(flow.Remover); ok {
		r.Remove()
	}
}

// ConfigFlow is a config flow in progress with ConfigFlow's helpers; an
// integration's Flow.New gets it before the first step.
type ConfigFlow struct {
	*flow.Flow
	m *Manager
	// Version and MinorVersion are VERSION and MINOR_VERSION.
	Version, MinorVersion int

	handler *configHandler
}

// ConfigEntries is the entries manager.
func (cf *ConfigFlow) ConfigEntries() *Manager { return cf.m }

func (cf *ConfigFlow) domain() string { return cf.Handler.(string) }

// UniqueID is the context's unique id; ok is false when unset or None.
func (cf *ConfigFlow) UniqueID() (string, bool) {
	v, _ := cf.ContextValue("unique_id")
	s, ok := v.(string)
	return s, ok
}

// InProgress is _async_in_progress: the domain's other flows.
func (cf *ConfigFlow) InProgress(includeUninitialized bool, match *pyval.Dict) []flow.Info {
	var out []flow.Info
	for _, i := range cf.m.fl.config.ProgressByHandler(cf.domain(), includeUninitialized, match) {
		if i.FlowID != cf.ID {
			out = append(out, i)
		}
	}
	return out
}

// SetUniqueID is async_set_unique_id (nil clears it): the entry with the
// same unique id, or an already_in_progress *flow.AbortFlow.
func (cf *ConfigFlow) SetUniqueID(uid *string, raiseOnProgress bool) (*Entry, error) {
	if uid == nil {
		cf.SetContext("unique_id", nil)
		return nil, nil
	}
	if raiseOnProgress {
		for _, i := range cf.InProgress(true, pyval.DictOf("unique_id", *uid)) {
			if i.Source() != SourceReauth {
				return nil, &flow.AbortFlow{Reason: "already_in_progress", TranslationDomain: new(haDomain)}
			}
		}
	}
	cf.SetContext("unique_id", *uid)
	if *uid != DefaultDiscoveryUniqueID {
		for _, i := range cf.InProgress(true, pyval.DictOf("unique_id", DefaultDiscoveryUniqueID)) {
			_ = cf.m.fl.config.Abort(i.FlowID)
		}
	}
	return cf.m.EntryForUniqueID(cf.domain(), *uid), nil
}

// reportUpdateListener is report_usage for a reload asked of an entry
// with update listeners (an error for integrations that ship with HA).
func (m *Manager) reportUpdateListener(domain string) error {
	what := "has an update listener and should use it for scheduling a reload"
	m.ownLog().Warn(fmt.Sprintf("Detected that integration '%s' %s. Please %s", domain, what, reportIssue(domain)))
	return fmt.Errorf("Detected that integration '%s' %s. Please %s", domain, what, reportIssue(domain))
}

func (e *Entry) hasUpdateListeners() bool {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return len(e.updateListeners) > 0
}

// AbortIfUniqueIDConfigured is _abort_if_unique_id_configured: an
// already_configured *flow.AbortFlow when an entry has the unique id,
// after merging updates into its data (and reloading it when changed and
// reloadOnUpdate).
func (cf *ConfigFlow) AbortIfUniqueIDConfigured(updates *pyval.Dict, reloadOnUpdate bool) error {
	uid, ok := cf.UniqueID()
	if !ok {
		return nil
	}
	e := cf.m.EntryForUniqueID(cf.domain(), uid)
	if e == nil {
		return nil
	}
	reload := false
	st, _ := e.State()
	if updates != nil {
		data := e.Data().Copy()
		for i := range updates.Len() {
			k, v := updates.At(i)
			_ = data.Set(k, v)
		}
		changed, err := cf.m.Update(e, Update{Data: data})
		if err != nil {
			return err
		}
		if changed && reloadOnUpdate && (st == Loaded || st == SetupRetry) {
			reload = true
			if e.hasUpdateListeners() {
				if err := cf.m.reportUpdateListener(cf.domain()); err != nil {
					return err
				}
			}
		}
	}
	if !reload && discoverySources[cf.Source()] && st == SetupRetry {
		reload = true
	}
	if e.Source() == SourceIgnore && cf.Source() == SourceUser {
		return nil
	}
	if reload {
		_ = cf.m.ScheduleReload(e.EntryID)
	}
	return &flow.AbortFlow{Reason: "already_configured"}
}

// AbortIfUniqueIDMismatch is _abort_if_unique_id_mismatch (reason
// "unique_id_mismatch" when "").
func (cf *ConfigFlow) AbortIfUniqueIDMismatch(reason string) error {
	if reason == "" {
		reason = "unique_id_mismatch"
	}
	var e *Entry
	var err error
	switch cf.Source() {
	case SourceReauth:
		e, err = cf.ReauthEntry()
	case SourceReconfigure:
		e, err = cf.ReconfigureEntry()
	default:
		return nil
	}
	if err != nil {
		return err
	}
	uid, ok := cf.UniqueID()
	var mine any
	if ok {
		mine = uid
	}
	if !pyval.Equal(e.UniqueID(), mine) {
		return &flow.AbortFlow{Reason: reason}
	}
	return nil
}

// abortEntriesMatch is _async_abort_entries_match.
func abortEntriesMatch(entries []*Entry, match *pyval.Dict) error {
	if match == nil {
		if len(entries) > 0 {
			return &flow.AbortFlow{Reason: "already_configured"}
		}
		return nil
	}
	for _, e := range entries {
		opts, data := e.Options(), e.Data()
		all := true
		for i := range match.Len() {
			k, v := match.At(i)
			ov, inOpts := opts.Get(k)
			dv, inData := data.Get(k)
			if !(inOpts && pyval.Equal(ov, v)) && !(inData && pyval.Equal(dv, v)) {
				all = false
				break
			}
		}
		if all {
			return &flow.AbortFlow{Reason: "already_configured"}
		}
	}
	return nil
}

// AbortEntriesMatch is _async_abort_entries_match: already_configured
// when another entry (not the one this flow updates) has every item of
// match in its data or options (nil: any entry).
func (cf *ConfigFlow) AbortEntriesMatch(match *pyval.Dict) error {
	own, _ := cf.ContextValue("entry_id")
	var others []*Entry
	for _, e := range cf.m.Entries(cf.domain(), false, true) {
		if !pyval.Equal(e.EntryID, own) {
			others = append(others, e)
		}
	}
	return abortEntriesMatch(others, match)
}

// CurrentEntries is _async_current_entries: ignored entries are left out
// of user flows unless includeIgnore says otherwise.
func (cf *ConfigFlow) CurrentEntries(includeIgnore *bool) []*Entry {
	inc := cf.Source() != SourceUser
	if includeIgnore != nil {
		inc = *includeIgnore
	}
	return cf.m.Entries(cf.domain(), inc, true)
}

// CurrentIDs is _async_current_ids.
func (cf *ConfigFlow) CurrentIDs(includeIgnore bool) []any {
	var out []any
	for _, e := range cf.m.Entries(cf.domain(), includeIgnore, true) {
		if !slices.ContainsFunc(out, func(x any) bool { return pyval.Equal(x, e.UniqueID()) }) {
			out = append(out, e.UniqueID())
		}
	}
	return out
}

func (cf *ConfigFlow) stepIgnore(input *pyval.Dict) (*flow.Result, error) {
	uid, _ := input.GetStr("unique_id")
	var p *string
	if s, ok := uid.(string); ok {
		p = &s
	}
	if _, err := cf.SetUniqueID(p, false); err != nil {
		return nil, err
	}
	title, _ := input.GetStr("title")
	return cf.CreateEntry(ConfigEntryOpts{Title: pyval.Str(title), Data: pyval.NewDict()})
}

// ShowForm is ConfigFlow.async_show_form: a reauth form's placeholders
// get the entry title as "name".
func (cf *ConfigFlow) ShowForm(o flow.FormOpts) *flow.Result {
	if cf.Source() == SourceReauth {
		if _, has := cf.ContextValue("entry_id"); has {
			p := pyval.NewDict()
			if o.Placeholders != nil {
				p = o.Placeholders.Copy()
			}
			if v, _ := p.GetStr("name"); v == nil {
				if e, err := cf.ReauthEntry(); err == nil {
					_ = p.Set("name", e.Title())
				}
			}
			o.Placeholders = p
		}
	}
	return cf.Flow.ShowForm(o)
}

// AbortNext is async_abort with next_flow, a config flow in progress.
func (cf *ConfigFlow) AbortNext(reason string, placeholders *pyval.Dict, translationDomain *string, nextFlowID string) (*flow.Result, error) {
	r := cf.Abort(reason, placeholders, translationDomain)
	if err := cf.setNextFlow(r, nextFlowID); err != nil {
		return nil, err
	}
	return r, nil
}

func (cf *ConfigFlow) setNextFlow(r *flow.Result, id string) error {
	if id == "" {
		return nil
	}
	if _, err := cf.m.fl.config.Get(id); err != nil {
		return err
	}
	r.SetExtra("next_flow", pyval.Tuple{FlowTypeConfig, id})
	return nil
}

// ConfigEntryOpts are ConfigFlow.async_create_entry's arguments.
type ConfigEntryOpts struct {
	Title        string
	Data         *pyval.Dict
	Description  *string
	Placeholders *pyval.Dict
	// NextFlow is a config flow in progress the frontend continues with.
	NextFlow   string
	Options    *pyval.Dict
	Subentries []Subentry
}

// CreateEntry is ConfigFlow.async_create_entry.
func (cf *ConfigFlow) CreateEntry(o ConfigEntryOpts) (*flow.Result, error) {
	if s := cf.Source(); s == SourceReauth || s == SourceReconfigure {
		return nil, &core.HomeAssistantError{Msg: "Creates a new entry in a '" + s + "' flow, when it is expected to update an existing entry and abort"}
	}
	r := cf.Flow.CreateEntry(flow.EntryOpts{Title: &o.Title, Data: o.Data, Description: o.Description, Placeholders: o.Placeholders})
	r.SetExtra("minor_version", int64(cf.MinorVersion))
	if err := cf.setNextFlow(r, o.NextFlow); err != nil {
		return nil, err
	}
	opts := o.Options
	if opts == nil {
		opts = pyval.NewDict()
	}
	r.SetExtra("options", opts)
	subs := pyval.NewList()
	for _, s := range o.Subentries {
		subs.Items = append(subs.Items, pyval.DictOf("data", dictOrEmpty(s.Data), "subentry_type", s.Type, "title", s.Title, "unique_id", pyval.Ptr(s.UniqueID)))
	}
	r.SetExtra("subentries", subs)
	r.SetExtra("version", int64(cf.Version))
	r.Value = &pendingEntry{options: opts, subentries: o.Subentries}
	return r, nil
}

func dictOrEmpty(d *pyval.Dict) *pyval.Dict {
	if d == nil {
		return pyval.NewDict()
	}
	return d
}

// EntryChanges are async_update_and_abort's changes: Data replaces the
// data, DataUpdates merges into it; Reason defaults to reauth_successful
// or reconfigure_successful.
type EntryChanges struct {
	UniqueID    *any
	Title       *string
	Data        *pyval.Dict
	DataUpdates *pyval.Dict
	Options     *pyval.Dict
	Reason      string
}

func (cf *ConfigFlow) update(e *Entry, c EntryChanges) (bool, error) {
	data := c.Data
	if c.DataUpdates != nil {
		if data != nil {
			return false, errors.New("Cannot set both data and data_updates")
		}
		data = e.Data().Copy()
		for i := range c.DataUpdates.Len() {
			k, v := c.DataUpdates.At(i)
			_ = data.Set(k, v)
		}
	}
	return cf.m.Update(e, Update{UniqueID: c.UniqueID, Title: c.Title, Data: data, Options: c.Options})
}

func (cf *ConfigFlow) updatedAbort(reason string) *flow.Result {
	if reason != "" {
		return cf.Abort(reason, nil, nil)
	}
	reason = "reauth_successful"
	if cf.Source() == SourceReconfigure {
		reason = "reconfigure_successful"
	}
	return cf.Abort(reason, nil, new(haDomain))
}

// UpdateAndAbort is async_update_and_abort.
func (cf *ConfigFlow) UpdateAndAbort(e *Entry, c EntryChanges) (*flow.Result, error) {
	if _, err := cf.update(e, c); err != nil {
		return nil, err
	}
	return cf.updatedAbort(c.Reason), nil
}

// UpdateReloadAndAbort is async_update_reload_and_abort.
func (cf *ConfigFlow) UpdateReloadAndAbort(e *Entry, c EntryChanges, reloadEvenIfUnchanged bool) (*flow.Result, error) {
	changed, err := cf.update(e, c)
	if err != nil {
		return nil, err
	}
	if reloadEvenIfUnchanged || changed {
		if e.hasUpdateListeners() {
			if err := cf.m.reportUpdateListener(cf.domain()); err != nil {
				return nil, err
			}
		}
		_ = cf.m.ScheduleReload(e.EntryID)
	}
	return cf.updatedAbort(c.Reason), nil
}

func (cf *ConfigFlow) linkedEntry(source string) (*Entry, error) {
	if s := cf.Source(); s != source {
		return nil, fmt.Errorf("Source is %s, expected %s", s, source)
	}
	id, _ := cf.ContextValue("entry_id")
	return cf.m.known(pyval.Str(id))
}

// ReauthEntry is _get_reauth_entry.
func (cf *ConfigFlow) ReauthEntry() (*Entry, error) { return cf.linkedEntry(SourceReauth) }

// ReconfigureEntry is _get_reconfigure_entry.
func (cf *ConfigFlow) ReconfigureEntry() (*Entry, error) { return cf.linkedEntry(SourceReconfigure) }

// optionsHooks are OptionsFlowManager's.
type optionsHooks struct{ m *Manager }

// OptionsFlow is an options flow in progress (OptionsFlow); handlers
// with AutomaticReload set are OptionsFlowWithReload.
type OptionsFlow struct {
	*flow.Flow
	m               *Manager
	AutomaticReload bool
}

// Entry is config_entry.
func (of *OptionsFlow) Entry() (*Entry, error) { return of.m.known(of.Handler.(string)) }

// AbortEntriesMatch is OptionsFlow._async_abort_entries_match: other
// entries of the domain, ignored ones left out.
func (of *OptionsFlow) AbortEntriesMatch(match *pyval.Dict) error {
	own, err := of.Entry()
	if err != nil {
		return err
	}
	var others []*Entry
	for _, e := range of.m.Entries(own.Domain, true, true) {
		if e != own && e.Source() != SourceIgnore {
			others = append(others, e)
		}
	}
	return abortEntriesMatch(others, match)
}

func (m *Manager) flowOf(e *Entry) *Flow {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.integration(e.Domain); i != nil {
		return i.Flow
	}
	return nil
}

func (h optionsHooks) CreateFlow(f *flow.Flow, _, _ *pyval.Dict) (flow.Handler, error) {
	e, err := h.m.known(f.Handler.(string))
	if err != nil {
		return nil, err
	}
	fl := h.m.flowOf(e)
	if fl == nil || fl.New == nil || fl.Options == nil {
		return nil, &flow.UnknownHandler{}
	}
	of := &OptionsFlow{Flow: f, m: h.m}
	f.Owner = of
	return fl.Options(of), nil
}

func (optionsHooks) Removed(*flow.Flow) {}

func (h optionsHooks) FinishFlow(f *flow.Flow, r *flow.Result) (*flow.Result, error) {
	if r.Type != flow.CreateEntry {
		return r, nil
	}
	of := f.Owner.(*OptionsFlow)
	e, err := of.Entry()
	if err != nil {
		return nil, err
	}
	if r.Data != nil {
		if of.AutomaticReload && e.hasUpdateListeners() {
			return nil, errors.New("Config entry update listeners should not be used with OptionsFlowWithReload")
		}
		changed, err := h.m.Update(e, Update{Options: r.Data})
		if err != nil {
			return nil, err
		}
		if changed && of.AutomaticReload {
			_ = h.m.ScheduleReload(e.EntryID)
		}
	}
	return r, nil
}

// subentryHooks are ConfigSubentryFlowManager's.
type subentryHooks struct{ m *Manager }

// SubentryFlow is a subentry flow in progress (ConfigSubentryFlow).
type SubentryFlow struct {
	*flow.Flow
	m *Manager
}

func (sf *SubentryFlow) key() [2]string { return sf.Handler.([2]string) }

// Entry is _get_entry.
func (sf *SubentryFlow) Entry() (*Entry, error) { return sf.m.known(sf.key()[0]) }

// SubentryType is _subentry_type.
func (sf *SubentryFlow) SubentryType() string { return sf.key()[1] }

// ReconfigureSubentry is _get_reconfigure_subentry.
func (sf *SubentryFlow) ReconfigureSubentry() (*Subentry, error) {
	if s := sf.Source(); s != SourceReconfigure {
		return nil, fmt.Errorf("Source is %s, expected %s", s, SourceReconfigure)
	}
	e, err := sf.Entry()
	if err != nil {
		return nil, err
	}
	id, _ := sf.ContextValue("subentry_id")
	for _, s := range e.Subentries() {
		if s.ID == pyval.Str(id) {
			return &s, nil
		}
	}
	return nil, &UnknownSubentryError{pyval.Str(id)}
}

// CreateEntry is ConfigSubentryFlow.async_create_entry (user flows
// only); uniqueID may be nil.
func (sf *SubentryFlow) CreateEntry(title string, data *pyval.Dict, uniqueID *string) (*flow.Result, error) {
	if s := sf.Source(); s != SourceUser {
		return nil, fmt.Errorf("Source is %s, expected %s", s, SourceUser)
	}
	r := sf.Flow.CreateEntry(flow.EntryOpts{Title: &title, Data: data})
	r.SetExtra("unique_id", pyval.Ptr(uniqueID))
	return r, nil
}

// SubentryChanges are a subentry's async_update_and_abort changes.
type SubentryChanges struct {
	UniqueID    **string
	Title       *string
	Data        *pyval.Dict
	DataUpdates *pyval.Dict
	Reason      string
}

func (sf *SubentryFlow) update(e *Entry, s *Subentry, c SubentryChanges) (bool, error) {
	data := c.Data
	if c.DataUpdates != nil {
		if data != nil {
			return false, errors.New("Cannot set both data and data_updates")
		}
		data = s.Data.Copy()
		for i := range c.DataUpdates.Len() {
			k, v := c.DataUpdates.At(i)
			_ = data.Set(k, v)
		}
	}
	return sf.m.UpdateSubentry(e, s.ID, SubentryUpdate{Data: data, Title: c.Title, UniqueID: c.UniqueID})
}

func (sf *SubentryFlow) updatedAbort(reason string) *flow.Result {
	if reason != "" {
		return sf.Abort(reason, nil, nil)
	}
	return sf.Abort("reconfigure_successful", nil, new(haDomain))
}

// UpdateAndAbort is ConfigSubentryFlow.async_update_and_abort.
func (sf *SubentryFlow) UpdateAndAbort(e *Entry, s *Subentry, c SubentryChanges) (*flow.Result, error) {
	if _, err := sf.update(e, s, c); err != nil {
		return nil, err
	}
	return sf.updatedAbort(c.Reason), nil
}

// UpdateReloadAndAbort is ConfigSubentryFlow.async_update_reload_and_abort.
func (sf *SubentryFlow) UpdateReloadAndAbort(e *Entry, s *Subentry, c SubentryChanges, reloadEvenIfUnchanged bool) (*flow.Result, error) {
	changed, err := sf.update(e, s, c)
	if err != nil {
		return nil, err
	}
	if reloadEvenIfUnchanged || changed {
		if e.hasUpdateListeners() {
			return nil, errors.New("Cannot update and reload entry with update listeners")
		}
		_ = sf.m.ScheduleReload(e.EntryID)
	}
	return sf.updatedAbort(c.Reason), nil
}

func (h subentryHooks) CreateFlow(f *flow.Flow, ctx, _ *pyval.Dict) (flow.Handler, error) {
	source, ok := ctxStr(ctx, "source")
	if !ok {
		return nil, errors.New("'Context not set or doesn't have a source set'")
	}
	key, ok := f.Handler.([2]string)
	if !ok {
		return nil, &flow.UnknownHandler{}
	}
	e, err := h.m.known(key[0])
	if err != nil {
		return nil, err
	}
	fl := h.m.flowOf(e)
	if fl == nil || fl.New == nil {
		return nil, &flow.UnknownHandler{}
	}
	for _, t := range fl.SubentryTypes {
		if t.Type == key[1] && t.New != nil {
			f.InitStep = source
			sf := &SubentryFlow{Flow: f, m: h.m}
			f.Owner = sf
			return t.New(sf), nil
		}
	}
	return nil, &flow.UnknownHandler{Msg: "Config entry '" + e.Domain + "' does not support subentry '" + key[1] + "'"}
}

func (subentryHooks) Removed(*flow.Flow) {}

func (h subentryHooks) FinishFlow(f *flow.Flow, r *flow.Result) (*flow.Result, error) {
	if r.Type != flow.CreateEntry {
		return r, nil
	}
	sf := f.Owner.(*SubentryFlow)
	e := h.m.Entry(sf.key()[0])
	if e == nil {
		return nil, &UnknownEntryError{sf.key()[0]}
	}
	var uid *string
	if v, _ := r.ExtraValue("unique_id"); v != nil {
		s, ok := v.(string)
		if !ok {
			return nil, &core.HomeAssistantError{Msg: "unique_id must be a string"}
		}
		uid = &s
	}
	if _, err := h.m.AddSubentry(e, Subentry{Type: sf.SubentryType(), Title: orEmpty(r.Title), UniqueID: uid, Data: dictOrEmpty(r.Data)}); err != nil {
		return nil, err
	}
	return r, nil
}

// AddSubentry is async_add_subentry: an already_configured
// *flow.AbortFlow when another subentry has the unique id.
func (m *Manager) AddSubentry(e *Entry, s Subentry) (bool, error) {
	m.mu.Lock()
	subs := slices.Clone(e.subentries)
	m.mu.Unlock()
	if s.UniqueID != nil {
		for _, o := range subs {
			if o.UniqueID != nil && *o.UniqueID == *s.UniqueID {
				return false, &flow.AbortFlow{Reason: "already_configured"}
			}
		}
	}
	if s.ID == "" {
		s.ID = ulid.At(m.hass.Now())
	}
	subs = append(subs, &s)
	return m.Update(e, Update{subentries: &subs})
}

// activeFlows is async_get_active_flows: the entry's config flows of the
// sources.
func (e *Entry) activeFlows(sources ...string) []flow.Info {
	var out []flow.Info
	for _, i := range e.m.fl.config.ProgressByHandler(e.Domain, true, pyval.DictOf("entry_id", e.EntryID)) {
		if slices.Contains(sources, i.Source()) {
			out = append(out, i)
		}
	}
	return out
}

// StartReauth is async_start_reauth: unless a reauth or reconfigure flow
// runs for the entry, start one in the background, with ctx and data
// merged over the entry's, and raise the config_entry_reauth issue while
// it waits for the user.
func (e *Entry) StartReauth(ctx, data *pyval.Dict) {
	if len(e.activeFlows(SourceReconfigure, SourceReauth)) > 0 {
		return
	}
	// HA's task starts eagerly, taking the reauth lock at once: a reload
	// finishing meanwhile keeps the issue the flow will update.
	e.reauthBusy.Add(1)
	e.m.goTrack(func() {
		defer e.reauthBusy.Add(-1)
		e.initReauth(ctx, data)
	})
}

// StartReauthIfAvailable is async_start_reauth_if_available: only when
// the integration's flow has a reauth step.
func (e *Entry) StartReauthIfAvailable(ctx, data *pyval.Dict) {
	fl := e.m.flowOf(e)
	if fl == nil || fl.New == nil || fl.New(&ConfigFlow{m: e.m}).Step(SourceReauth) == nil {
		return
	}
	e.StartReauth(ctx, data)
}

func merged(a, b *pyval.Dict) *pyval.Dict {
	out := a.Copy()
	if b != nil {
		for i := range b.Len() {
			k, v := b.At(i)
			_ = out.Set(k, v)
		}
	}
	return out
}

func (e *Entry) initReauth(ctx, data *pyval.Dict) {
	e.reauthMu.Lock()
	if len(e.activeFlows(SourceReconfigure, SourceReauth)) > 0 {
		e.reauthMu.Unlock()
		return
	}
	title := e.Title()
	c := merged(pyval.DictOf("source", SourceReauth, "entry_id", e.EntryID,
		"title_placeholders", pyval.DictOf("name", title), "unique_id", e.UniqueID()), ctx)
	r, err := e.m.InitFlow(e.Domain, c, merged(e.Data(), data))
	e.reauthMu.Unlock()
	if err != nil {
		e.m.ownLog().Error(fmt.Sprintf("Error doing job: config entry reauth %s %s %s", title, e.Domain, e.EntryID), "error", err)
		return
	}
	if !r.Type.NotComplete() {
		return
	}
	if reg := e.m.env.Registries; reg != nil {
		_, _ = reg.Issues.GetOrCreate(haDomain, reauthIssueID(e.Domain, e.EntryID), registry.IssueCreate{
			ConfigEntryID: &e.EntryID, Data: pyval.DictOf("flow_id", r.FlowID), IssueDomain: &e.Domain,
			Severity: "error", TranslationKey: "config_entry_reauth", TranslationPlaceholders: pyval.DictOf("name", title),
		})
	}
}

// deleteStaleReauthIssue is _async_delete_stale_reauth_issue.
func (e *Entry) deleteStaleReauthIssue() {
	if e.DisabledBy() != nil || e.reauthBusy.Load() > 0 || len(e.activeFlows(SourceReauth)) > 0 {
		return
	}
	if r := e.m.env.Registries; r != nil {
		r.Issues.Delete(haDomain, reauthIssueID(e.Domain, e.EntryID))
	}
}

// abortReauthFlows is _abort_reauth_flows: the entry's reauth flows go,
// their issue stays.
func (m *Manager) abortReauthFlows(domain, entryID string) {
	for _, i := range m.fl.config.ProgressByHandler(domain, false, pyval.DictOf("entry_id", entryID, "source", SourceReauth)) {
		m.fl.mu.Lock()
		m.fl.reauthKept[i.FlowID] = true
		m.fl.mu.Unlock()
		_ = m.fl.config.Abort(i.FlowID)
	}
}
