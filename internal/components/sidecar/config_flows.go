package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
)

type wsProxyError struct {
	code string
	msg  string
}

func (e *wsProxyError) Error() string             { return e.msg }
func (e *wsProxyError) HAError() (string, string) { return e.code, e.msg }

func mapWSProxyError(err error) error {
	if he, ok := errors.AsType[*client.HAError](err); ok {
		return &wsProxyError{code: he.Code, msg: he.Message}
	}
	return err
}

func isUnknownCommandErr(err error) bool {
	he, ok := errors.AsType[*client.HAError](err)
	return ok && he.Code == "unknown_command"
}

type restProxyError struct {
	status int
	body   []byte
	msg    string
}

func (e *restProxyError) Error() string             { return e.msg }
func (e *restProxyError) HTTPStatus() (int, []byte) { return e.status, e.body }

func mapRESTProxyError(err error) error {
	if he, ok := errors.AsType[*client.HTTPStatusError](err); ok {
		return &restProxyError{status: he.StatusCode, body: []byte(he.Body), msg: he.Error()}
	}
	return err
}

type sidecarEntrySub struct {
	filter []string
	fn     func(change configentries.Change, entry *pyval.Dict)
}

type sidecarFlowSub struct {
	fn func(change, flowID string, flow *pyval.Dict)
}

func dictToMap(d *pyval.Dict) (map[string]any, error) {
	if d == nil {
		return nil, nil
	}
	raw, err := pyval.Orjson(d)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func entryDictKey(d *pyval.Dict) string {
	raw, err := pyval.Orjson(d)
	if err != nil {
		return ""
	}
	return string(raw)
}

func isUserStartedFlow(f *pyval.Dict) bool {
	ctxVal, ok := f.GetStr("context")
	if !ok {
		return false
	}
	ctxDict, _ := ctxVal.(*pyval.Dict)
	if ctxDict == nil {
		return false
	}
	src := strFromDict(ctxDict, "source")
	return src == configentries.SourceUser || src == configentries.SourceReconfigure
}

func (rt *EntryRuntime) integrationType(ctx context.Context, domain string) (string, bool) {
	if t, known := metadata.IntegrationType(domain); known {
		return t, true
	}
	if mf, ok, err := rt.manifest(ctx, domain); err == nil && ok && mf != nil {
		if t := strFromDict(mf, "integration_type"); t != "" {
			return t, true
		}
		return "hub", true
	}
	return "", false
}

func (rt *EntryRuntime) entryMatchesFilter(ctx context.Context, entry *pyval.Dict, filter []string, domain string) bool {
	if entry == nil {
		return false
	}
	dom := strFromDict(entry, "domain")
	if !rt.filter.AllowDomain(dom) {
		return false
	}
	if domain != "" && dom != domain {
		return false
	}
	if len(filter) == 0 {
		return true
	}
	notHelper := !(len(filter) == 1 && filter[0] == "helper")
	t, known := rt.integrationType(ctx, dom)
	if known {
		return slices.Contains(filter, t)
	}
	return notHelper
}

func (rt *EntryRuntime) syncConfigEntriesAndFlows(syncCtx context.Context) error {
	// Fetch initial config entries if supported, then subscribe for updates.
	if raw, err := rt.client.Call(syncCtx, "config_entries/get", nil); err != nil {
		if !isUnknownCommandErr(err) {
			rt.s.log.Warn("sidecar: config_entries/get failed", "error", err)
		}
	} else {
		if val, err := pyval.FromJSON(raw); err == nil {
			if list, ok := val.(*pyval.List); ok {
				var entries []*pyval.Dict
				for _, item := range list.Items {
					if d, ok := item.(*pyval.Dict); ok {
						entries = append(entries, d)
					}
				}
				rt.applyEntrySnapshot(entries)
			}
		}
	}

	sub, err := rt.client.Subscribe(syncCtx, "config_entries/subscribe", nil, func(raw json.RawMessage) {
		rt.handleConfigEntryEvent(raw)
	})
	if err != nil {
		if !isUnknownCommandErr(err) {
			rt.s.log.Warn("sidecar: config_entries/subscribe failed", "error", err)
		}
	} else {
		rt.syncMu.Lock()
		rt.subs = append(rt.subs, sub)
		rt.syncMu.Unlock()
	}

	// Fetch initial non-user discovery/reauth flows, then subscribe to flow events.
	if raw, err := rt.client.Call(syncCtx, "config_entries/flow/progress", nil); err != nil {
		if !isUnknownCommandErr(err) {
			rt.s.log.Warn("sidecar: config_entries/flow/progress failed", "error", err)
		}
	} else {
		if val, err := pyval.FromJSON(raw); err == nil {
			if list, ok := val.(*pyval.List); ok {
				var flows []*pyval.Dict
				for _, item := range list.Items {
					if d, ok := item.(*pyval.Dict); ok {
						flows = append(flows, d)
					}
				}
				rt.applyFlowSnapshot(flows)
			}
		}
	}

	flowSub, err := rt.client.Subscribe(syncCtx, "config_entries/flow/subscribe", nil, func(raw json.RawMessage) {
		rt.handleFlowProgressEvent(raw)
	})
	if err != nil {
		if !isUnknownCommandErr(err) {
			rt.s.log.Warn("sidecar: config_entries/flow/subscribe failed", "error", err)
		}
	} else {
		rt.syncMu.Lock()
		rt.subs = append(rt.subs, flowSub)
		rt.syncMu.Unlock()
	}
	return nil
}

func (rt *EntryRuntime) clearConfigEntriesAndFlows() {
	type entryEv struct {
		change configentries.Change
		entry  *pyval.Dict
	}
	type flowEv struct {
		change string
		flowID string
		flow   *pyval.Dict
	}

	rt.cfgMu.Lock()
	var eEvents []entryEv
	for _, e := range rt.sidecarEntries {
		eEvents = append(eEvents, entryEv{change: configentries.Removed, entry: e.Copy()})
	}
	rt.sidecarEntries = make(map[string]*pyval.Dict)
	rt.sidecarEntrySig = make(map[string]string)

	var fEvents []flowEv
	for fid := range rt.sidecarFlows {
		fEvents = append(fEvents, flowEv{change: "removed", flowID: fid})
	}
	rt.sidecarFlows = make(map[string]*pyval.Dict)
	rt.sidecarFlowSig = make(map[string]string)
	rt.flowOwners = make(map[string]string)
	rt.cfgMu.Unlock()

	for _, ev := range eEvents {
		rt.notifyEntrySubscribers(ev.change, ev.entry)
	}
	for _, ev := range fEvents {
		rt.s.notifyFlowSubscribers(ev.change, ev.flowID, ev.flow)
	}
}

func (rt *EntryRuntime) applyEntrySnapshot(entries []*pyval.Dict) {
	type entryEv struct {
		change configentries.Change
		entry  *pyval.Dict
	}

	next := make(map[string]*pyval.Dict, len(entries))
	nextSig := make(map[string]string, len(entries))
	for _, e := range entries {
		id := strFromDict(e, "entry_id")
		dom := strFromDict(e, "domain")
		if id == "" || !rt.filter.AllowDomain(dom) {
			continue
		}
		cp := e.Copy()
		next[id] = cp
		nextSig[id] = entryDictKey(cp)
	}

	rt.cfgMu.Lock()
	if rt.sidecarEntries == nil {
		rt.sidecarEntries = make(map[string]*pyval.Dict)
	}
	if rt.sidecarEntrySig == nil {
		rt.sidecarEntrySig = make(map[string]string)
	}
	var events []entryEv
	for id, oldEntry := range rt.sidecarEntries {
		if _, ok := next[id]; !ok {
			events = append(events, entryEv{change: configentries.Removed, entry: oldEntry.Copy()})
		}
	}
	for id, newEntry := range next {
		oldSig, existed := rt.sidecarEntrySig[id]
		if !existed {
			events = append(events, entryEv{change: configentries.Added, entry: newEntry.Copy()})
		} else if oldSig != nextSig[id] {
			events = append(events, entryEv{change: configentries.Updated, entry: newEntry.Copy()})
		}
	}
	rt.sidecarEntries = next
	rt.sidecarEntrySig = nextSig
	rt.cfgMu.Unlock()

	for _, ev := range events {
		rt.notifyEntrySubscribers(ev.change, ev.entry)
	}
	if len(events) > 0 {
		go func() {
			ctx, cancel := context.WithTimeout(rt.runCtx, flowValidateTimeout)
			defer cancel()
			_ = rt.reconcileForwardedEvents(ctx)
		}()
	}
}

func (rt *EntryRuntime) handleConfigEntryEvent(raw json.RawMessage) {
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return
	}
	list, ok := val.(*pyval.List)
	if !ok {
		return
	}
	if len(list.Items) == 0 {
		return
	}

	// HA sends initial snapshot with type: null on all elements.
	allNil := true
	for _, item := range list.Items {
		d, _ := item.(*pyval.Dict)
		if d == nil {
			allNil = false
			break
		}
		t, _ := d.GetStr("type")
		if t != nil {
			allNil = false
			break
		}
	}
	if allNil {
		var entries []*pyval.Dict
		for _, item := range list.Items {
			d := item.(*pyval.Dict)
			if ev, ok := d.GetStr("entry"); ok {
				if ed, ok := ev.(*pyval.Dict); ok {
					entries = append(entries, ed)
				}
			}
		}
		rt.applyEntrySnapshot(entries)
		return
	}

	type entryEv struct {
		change configentries.Change
		entry  *pyval.Dict
	}
	var events []entryEv

	rt.cfgMu.Lock()
	if rt.sidecarEntries == nil {
		rt.sidecarEntries = make(map[string]*pyval.Dict)
	}
	if rt.sidecarEntrySig == nil {
		rt.sidecarEntrySig = make(map[string]string)
	}
	for _, item := range list.Items {
		d, _ := item.(*pyval.Dict)
		if d == nil {
			continue
		}
		typ := strFromDict(d, "type")
		ev, _ := d.GetStr("entry")
		ed, _ := ev.(*pyval.Dict)
		if ed == nil {
			continue
		}
		id := strFromDict(ed, "entry_id")
		dom := strFromDict(ed, "domain")
		if id == "" || !rt.filter.AllowDomain(dom) {
			continue
		}
		switch configentries.Change(typ) {
		case configentries.Removed:
			if _, existed := rt.sidecarEntries[id]; existed {
				delete(rt.sidecarEntries, id)
				delete(rt.sidecarEntrySig, id)
				events = append(events, entryEv{change: configentries.Removed, entry: ed.Copy()})
			}
		case configentries.Added, configentries.Updated:
			cp := ed.Copy()
			sig := entryDictKey(cp)
			rt.sidecarEntries[id] = cp
			rt.sidecarEntrySig[id] = sig
			events = append(events, entryEv{change: configentries.Change(typ), entry: cp.Copy()})
		}
	}
	rt.cfgMu.Unlock()

	for _, ev := range events {
		rt.notifyEntrySubscribers(ev.change, ev.entry)
	}
	if len(events) > 0 {
		go func() {
			ctx, cancel := context.WithTimeout(rt.runCtx, flowValidateTimeout)
			defer cancel()
			_ = rt.reconcileForwardedEvents(ctx)
		}()
	}
}

func (rt *EntryRuntime) upsertSidecarEntry(ed *pyval.Dict) {
	if ed == nil {
		return
	}
	id := strFromDict(ed, "entry_id")
	dom := strFromDict(ed, "domain")
	if id == "" || !rt.filter.AllowDomain(dom) {
		return
	}
	cp := ed.Copy()
	sig := entryDictKey(cp)

	rt.cfgMu.Lock()
	if rt.sidecarEntries == nil {
		rt.sidecarEntries = make(map[string]*pyval.Dict)
	}
	if rt.sidecarEntrySig == nil {
		rt.sidecarEntrySig = make(map[string]string)
	}
	oldSig, existed := rt.sidecarEntrySig[id]
	rt.sidecarEntries[id] = cp
	rt.sidecarEntrySig[id] = sig
	rt.cfgMu.Unlock()

	if !existed {
		rt.notifyEntrySubscribers(configentries.Added, cp.Copy())
	} else if oldSig != sig {
		rt.notifyEntrySubscribers(configentries.Updated, cp.Copy())
	}
}

func (rt *EntryRuntime) removeLocalSidecarEntry(id string) {
	rt.cfgMu.Lock()
	old, existed := rt.sidecarEntries[id]
	delete(rt.sidecarEntries, id)
	delete(rt.sidecarEntrySig, id)
	rt.cfgMu.Unlock()

	if existed && old != nil {
		rt.notifyEntrySubscribers(configentries.Removed, old.Copy())
	}
}

func (rt *EntryRuntime) applyFlowSnapshot(flows []*pyval.Dict) {
	type flowEv struct {
		change string
		flowID string
		flow   *pyval.Dict
	}

	next := make(map[string]*pyval.Dict, len(flows))
	nextSig := make(map[string]string, len(flows))
	for _, f := range flows {
		if f == nil || isUserStartedFlow(f) {
			continue
		}
		fid := strFromDict(f, "flow_id")
		handler := strFromDict(f, "handler")
		if fid == "" || !rt.filter.AllowDomain(handler) {
			continue
		}
		cp := f.Copy()
		next[fid] = cp
		nextSig[fid] = entryDictKey(cp)
	}

	rt.cfgMu.Lock()
	if rt.sidecarFlows == nil {
		rt.sidecarFlows = make(map[string]*pyval.Dict)
	}
	if rt.sidecarFlowSig == nil {
		rt.sidecarFlowSig = make(map[string]string)
	}
	if rt.flowOwners == nil {
		rt.flowOwners = make(map[string]string)
	}
	var events []flowEv
	for fid := range rt.sidecarFlows {
		if _, ok := next[fid]; !ok {
			events = append(events, flowEv{change: "removed", flowID: fid})
			delete(rt.flowOwners, fid)
		}
	}
	for fid, newFlow := range next {
		oldSig, existed := rt.sidecarFlowSig[fid]
		rt.flowOwners[fid] = "flow"
		if !existed || oldSig != nextSig[fid] {
			events = append(events, flowEv{change: "added", flowID: fid, flow: newFlow.Copy()})
		}
	}
	rt.sidecarFlows = next
	rt.sidecarFlowSig = nextSig
	rt.cfgMu.Unlock()

	for _, ev := range events {
		rt.s.notifyFlowSubscribers(ev.change, ev.flowID, ev.flow)
	}
}

func (rt *EntryRuntime) handleFlowProgressEvent(raw json.RawMessage) {
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return
	}
	list, ok := val.(*pyval.List)
	if !ok || len(list.Items) == 0 {
		return
	}

	allNil := true
	for _, item := range list.Items {
		d, _ := item.(*pyval.Dict)
		if d == nil {
			allNil = false
			break
		}
		t, _ := d.GetStr("type")
		if t != nil {
			allNil = false
			break
		}
	}
	if allNil {
		var flows []*pyval.Dict
		for _, item := range list.Items {
			d := item.(*pyval.Dict)
			if fv, ok := d.GetStr("flow"); ok {
				if fd, ok := fv.(*pyval.Dict); ok {
					flows = append(flows, fd)
				}
			}
		}
		rt.applyFlowSnapshot(flows)
		return
	}

	type flowEv struct {
		change string
		flowID string
		flow   *pyval.Dict
	}
	var events []flowEv

	rt.cfgMu.Lock()
	if rt.sidecarFlows == nil {
		rt.sidecarFlows = make(map[string]*pyval.Dict)
	}
	if rt.sidecarFlowSig == nil {
		rt.sidecarFlowSig = make(map[string]string)
	}
	if rt.flowOwners == nil {
		rt.flowOwners = make(map[string]string)
	}
	for _, item := range list.Items {
		d, _ := item.(*pyval.Dict)
		if d == nil {
			continue
		}
		typ := strFromDict(d, "type")
		fid := strFromDict(d, "flow_id")
		if fid == "" {
			continue
		}
		switch typ {
		case "removed":
			_, existed := rt.sidecarFlows[fid]
			delete(rt.sidecarFlows, fid)
			delete(rt.sidecarFlowSig, fid)
			delete(rt.flowOwners, fid)
			if existed {
				events = append(events, flowEv{change: "removed", flowID: fid})
			}
		case "added":
			fv, _ := d.GetStr("flow")
			fd, _ := fv.(*pyval.Dict)
			if fd == nil || isUserStartedFlow(fd) {
				continue
			}
			handler := strFromDict(fd, "handler")
			if !rt.filter.AllowDomain(handler) {
				continue
			}
			cp := fd.Copy()
			rt.sidecarFlows[fid] = cp
			rt.sidecarFlowSig[fid] = entryDictKey(cp)
			rt.flowOwners[fid] = "flow"
			events = append(events, flowEv{change: "added", flowID: fid, flow: cp.Copy()})
		}
	}
	rt.cfgMu.Unlock()

	for _, ev := range events {
		rt.s.notifyFlowSubscribers(ev.change, ev.flowID, ev.flow)
	}
}

func (rt *EntryRuntime) notifyEntrySubscribers(change configentries.Change, entry *pyval.Dict) {
	if entry == nil {
		return
	}
	rt.s.cfgSubMu.Lock()
	subs := append([]*sidecarEntrySub(nil), rt.s.entrySubs...)
	rt.s.cfgSubMu.Unlock()

	for _, sub := range subs {
		if len(sub.filter) > 0 && !rt.entryMatchesFilter(rt.runCtx, entry, sub.filter, "") {
			continue
		}
		sub.fn(change, entry.Copy())
	}
}

func (s *Sidecar) notifyFlowSubscribers(change, flowID string, flow *pyval.Dict) {
	s.cfgSubMu.Lock()
	subs := append([]*sidecarFlowSub(nil), s.flowSubs...)
	s.cfgSubMu.Unlock()

	for _, sub := range subs {
		var cp *pyval.Dict
		if flow != nil {
			cp = flow.Copy()
		}
		sub.fn(change, flowID, cp)
	}
}

// SubscribeEntries subscribes to virtual sidecar config entry changes matching typeFilter.
func (s *Sidecar) SubscribeEntries(_ context.Context, typeFilter []string, fn func(change configentries.Change, entry *pyval.Dict)) func() {
	sub := &sidecarEntrySub{filter: append([]string(nil), typeFilter...), fn: fn}
	s.cfgSubMu.Lock()
	s.entrySubs = append(s.entrySubs, sub)
	s.cfgSubMu.Unlock()

	return func() {
		s.cfgSubMu.Lock()
		defer s.cfgSubMu.Unlock()
		for i, cur := range s.entrySubs {
			if cur == sub {
				s.entrySubs = append(s.entrySubs[:i], s.entrySubs[i+1:]...)
				break
			}
		}
	}
}

// SubscribeFlows subscribes to non-user sidecar flow additions and removals.
func (s *Sidecar) SubscribeFlows(fn func(change, flowID string, flow *pyval.Dict)) func() {
	sub := &sidecarFlowSub{fn: fn}
	s.cfgSubMu.Lock()
	s.flowSubs = append(s.flowSubs, sub)
	s.cfgSubMu.Unlock()

	return func() {
		s.cfgSubMu.Lock()
		defer s.cfgSubMu.Unlock()
		for i, cur := range s.flowSubs {
			if cur == sub {
				s.flowSubs = append(s.flowSubs[:i], s.flowSubs[i+1:]...)
				break
			}
		}
	}
}

// FlowDomains returns sorted config flow handler domains from active sidecar instances.
func (s *Sidecar) FlowDomains(ctx context.Context, typ string) []string {
	path := "/api/config/config_entries/flow_handlers"
	if typ != "" {
		path += "?type=" + url.QueryEscape(typ)
	}
	seen := make(map[string]bool)
	var out []string
	for _, rt := range s.activeRuntimes() {
		raw, err := rt.client.Get(ctx, path)
		if err != nil {
			s.log.Debug("sidecar: flow_handlers failed", "error", err)
			continue
		}
		var handlers []string
		if err := json.Unmarshal(raw, &handlers); err != nil {
			continue
		}
		for _, d := range handlers {
			if !rt.filter.AllowDomain(d) || seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Sidecar) runtimeForEntry(entryID string) *EntryRuntime {
	for _, rt := range s.activeRuntimes() {
		rt.cfgMu.RLock()
		_, ok := rt.sidecarEntries[entryID]
		rt.cfgMu.RUnlock()
		if ok {
			return rt
		}
	}
	return nil
}

func (s *Sidecar) runtimeForFlow(flowID string) *EntryRuntime {
	for _, rt := range s.activeRuntimes() {
		rt.cfgMu.RLock()
		_, inFlows := rt.sidecarFlows[flowID]
		_, inOwners := rt.flowOwners[flowID]
		rt.cfgMu.RUnlock()
		if inFlows || inOwners {
			return rt
		}
	}
	return nil
}

// HasEntry reports whether entryID is a virtual config entry hosted by an active sidecar.
func (s *Sidecar) HasEntry(entryID string) bool {
	return s.runtimeForEntry(entryID) != nil
}

// HasFlow reports whether flowID is tracked as belonging to an active sidecar.
func (s *Sidecar) HasFlow(flowID string) bool {
	return s.runtimeForFlow(flowID) != nil
}

// CanProxyFlowDomain reports whether at least one active sidecar allows flows for domain.
func (s *Sidecar) CanProxyFlowDomain(domain string) bool {
	for _, rt := range s.activeRuntimes() {
		if rt.filter.AllowDomain(domain) {
			return true
		}
	}
	return false
}

// MatchingEntries returns filtered virtual config entries across active sidecars.
func (s *Sidecar) MatchingEntries(ctx context.Context, typeFilter []string, domain string) (*pyval.List, error) {
	out := pyval.NewList()
	for _, rt := range s.activeRuntimes() {
		rt.cfgMu.RLock()
		snapshot := make([]*pyval.Dict, 0, len(rt.sidecarEntries))
		for _, e := range rt.sidecarEntries {
			snapshot = append(snapshot, e.Copy())
		}
		rt.cfgMu.RUnlock()

		sort.Slice(snapshot, func(i, j int) bool {
			di, dj := strFromDict(snapshot[i], "domain"), strFromDict(snapshot[j], "domain")
			if di != dj {
				return di < dj
			}
			return strFromDict(snapshot[i], "entry_id") < strFromDict(snapshot[j], "entry_id")
		})
		for _, e := range snapshot {
			if rt.entryMatchesFilter(ctx, e, typeFilter, domain) {
				out.Items = append(out.Items, e)
			}
		}
	}
	return out, nil
}

// GetEntry returns a single sidecar config entry via config_entries/get_single.
func (s *Sidecar) GetEntry(ctx context.Context, entryID string) (*pyval.Dict, error) {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return nil, &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	raw, err := rt.client.Call(ctx, "config_entries/get_single", map[string]any{"entry_id": entryID})
	if err != nil {
		if isUnknownCommandErr(err) {
			rt.cfgMu.RLock()
			cached := rt.sidecarEntries[entryID]
			rt.cfgMu.RUnlock()
			if cached != nil {
				return pyval.DictOf("config_entry", cached.Copy()), nil
			}
		}
		return nil, mapWSProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	res, _ := val.(*pyval.Dict)
	if res == nil {
		return nil, &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	if ceVal, ok := res.GetStr("config_entry"); ok {
		if ceDict, ok := ceVal.(*pyval.Dict); ok {
			rt.upsertSidecarEntry(ceDict)
		}
	}
	return res, nil
}

// UpdateEntry forwards config_entries/update for a sidecar config entry.
func (s *Sidecar) UpdateEntry(ctx context.Context, args *pyval.Dict) (*pyval.Dict, error) {
	entryID := strFromDict(args, "entry_id")
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return nil, &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	m, err := dictToMap(args)
	if err != nil {
		return nil, err
	}
	raw, err := rt.client.Call(ctx, "config_entries/update", m)
	if err != nil {
		return nil, mapWSProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	res, _ := val.(*pyval.Dict)
	if res != nil {
		if ceVal, ok := res.GetStr("config_entry"); ok {
			if ceDict, ok := ceVal.(*pyval.Dict); ok {
				rt.upsertSidecarEntry(ceDict)
			}
		}
	}
	return res, nil
}

// DisableEntry forwards config_entries/disable for a sidecar config entry.
func (s *Sidecar) DisableEntry(ctx context.Context, entryID string, disabledBy any) (*pyval.Dict, error) {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return nil, &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	raw, err := rt.client.Call(ctx, "config_entries/disable", map[string]any{
		"entry_id":    entryID,
		"disabled_by": disabledBy,
	})
	if err != nil {
		return nil, mapWSProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	res, _ := val.(*pyval.Dict)
	return res, nil
}

// RemoveEntry forwards DELETE /api/config/config_entries/entry/{entry_id} for a sidecar entry.
func (s *Sidecar) RemoveEntry(ctx context.Context, entryID string) (*pyval.Dict, error) {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return nil, &restProxyError{status: http.StatusNotFound, body: []byte("Invalid entry specified"), msg: "Invalid entry specified"}
	}
	raw, err := rt.client.Delete(ctx, "/api/config/config_entries/entry/"+url.PathEscape(entryID))
	if err != nil {
		return nil, mapRESTProxyError(err)
	}
	rt.removeLocalSidecarEntry(entryID)
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	res, _ := val.(*pyval.Dict)
	if res == nil {
		res = pyval.DictOf("require_restart", false)
	}
	return res, nil
}

// ReloadEntry forwards POST /api/config/config_entries/entry/{entry_id}/reload for a sidecar entry.
func (s *Sidecar) ReloadEntry(ctx context.Context, entryID string) (*pyval.Dict, error) {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return nil, &restProxyError{status: http.StatusNotFound, body: []byte("Invalid entry specified"), msg: "Invalid entry specified"}
	}
	raw, err := rt.client.Post(ctx, "/api/config/config_entries/entry/"+url.PathEscape(entryID)+"/reload", nil)
	if err != nil {
		return nil, mapRESTProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	res, _ := val.(*pyval.Dict)
	if res == nil {
		res = pyval.DictOf("require_restart", false)
	}
	return res, nil
}

// ListSubentries forwards config_entries/subentries/list for a sidecar config entry.
func (s *Sidecar) ListSubentries(ctx context.Context, entryID string) (*pyval.List, error) {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return nil, &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	raw, err := rt.client.Call(ctx, "config_entries/subentries/list", map[string]any{"entry_id": entryID})
	if err != nil {
		return nil, mapWSProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	list, _ := val.(*pyval.List)
	if list == nil {
		list = pyval.NewList()
	}
	return list, nil
}

// UpdateSubentry forwards config_entries/subentries/update for a sidecar config entry.
func (s *Sidecar) UpdateSubentry(ctx context.Context, entryID, subentryID string, title *string) error {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	args := map[string]any{"entry_id": entryID, "subentry_id": subentryID}
	if title != nil {
		args["title"] = *title
	}
	_, err := rt.client.Call(ctx, "config_entries/subentries/update", args)
	return mapWSProxyError(err)
}

// RemoveSubentry forwards config_entries/subentries/delete for a sidecar config entry.
func (s *Sidecar) RemoveSubentry(ctx context.Context, entryID, subentryID string) error {
	rt := s.runtimeForEntry(entryID)
	if rt == nil {
		return &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	_, err := rt.client.Call(ctx, "config_entries/subentries/delete", map[string]any{
		"entry_id":    entryID,
		"subentry_id": subentryID,
	})
	return mapWSProxyError(err)
}

// ProgressFlows returns non-user discovery/reauth flows from active sidecars.
func (s *Sidecar) ProgressFlows(_ context.Context) []*pyval.Dict {
	var out []*pyval.Dict
	for _, rt := range s.activeRuntimes() {
		rt.cfgMu.RLock()
		snapshot := make([]*pyval.Dict, 0, len(rt.sidecarFlows))
		for _, f := range rt.sidecarFlows {
			snapshot = append(snapshot, f.Copy())
		}
		rt.cfgMu.RUnlock()
		sort.Slice(snapshot, func(i, j int) bool {
			return strFromDict(snapshot[i], "flow_id") < strFromDict(snapshot[j], "flow_id")
		})
		out = append(out, snapshot...)
	}
	return out
}

// IgnoreFlow forwards config_entries/ignore_flow for a sidecar discovery flow.
func (s *Sidecar) IgnoreFlow(ctx context.Context, flowID, title string) error {
	rt := s.runtimeForFlow(flowID)
	if rt == nil {
		return &wsProxyError{code: "not_found", msg: "Config entry not found"}
	}
	_, err := rt.client.Call(ctx, "config_entries/ignore_flow", map[string]any{
		"flow_id": flowID,
		"title":   title,
	})
	if err != nil {
		return mapWSProxyError(err)
	}
	rt.cfgMu.Lock()
	_, existed := rt.sidecarFlows[flowID]
	delete(rt.sidecarFlows, flowID)
	delete(rt.sidecarFlowSig, flowID)
	delete(rt.flowOwners, flowID)
	rt.cfgMu.Unlock()
	if existed {
		s.notifyFlowSubscribers("removed", flowID, nil)
	}
	return nil
}

func flowBasePath(kind string) string {
	switch kind {
	case "options":
		return "/api/config/config_entries/options/flow"
	case "subentries":
		return "/api/config/config_entries/subentries/flow"
	default:
		return "/api/config/config_entries/flow"
	}
}

// InitFlow proxies POST /api/config/config_entries/{flow,options/flow,subentries/flow} to a sidecar.
func (s *Sidecar) InitFlow(ctx context.Context, kind string, data *pyval.Dict) (int, []byte, error) {
	var rt *EntryRuntime
	if kind == "options" {
		rt = s.runtimeForEntry(strFromDict(data, "handler"))
	} else if kind == "subentries" {
		if h, ok := data.GetStr("handler"); ok {
			if l, ok := h.(*pyval.List); ok && len(l.Items) > 0 {
				if eid, ok := l.Items[0].(string); ok {
					rt = s.runtimeForEntry(eid)
				}
			}
		}
	} else if eid := strFromDict(data, "entry_id"); eid != "" {
		rt = s.runtimeForEntry(eid)
	} else {
		domain := strFromDict(data, "handler")
		for _, cand := range s.activeRuntimes() {
			if cand.filter.AllowDomain(domain) {
				rt = cand
				break
			}
		}
	}
	if rt == nil {
		return http.StatusNotFound, nil, &restProxyError{
			status: http.StatusNotFound,
			body:   []byte("Invalid handler specified"),
			msg:    "Invalid handler specified",
		}
	}
	return rt.doFlowHTTP(ctx, kind, http.MethodPost, flowBasePath(kind), "", data)
}

// StepFlow proxies GET/POST/DELETE for a flow_id under config/options/subentry flows.
func (s *Sidecar) StepFlow(ctx context.Context, kind, flowID, method string, data *pyval.Dict) (int, []byte, error) {
	rt := s.runtimeForFlow(flowID)
	if rt == nil {
		rts := s.activeRuntimes()
		if len(rts) == 0 {
			return http.StatusNotFound, nil, nil
		}
		rt = rts[0]
	}
	path := flowBasePath(kind) + "/" + url.PathEscape(flowID)
	return rt.doFlowHTTP(ctx, kind, method, path, flowID, data)
}

func (rt *EntryRuntime) doFlowHTTP(ctx context.Context, kind, method, path, flowID string, data *pyval.Dict) (int, []byte, error) {
	var bodyReader io.Reader
	var headers http.Header
	if data != nil {
		rawBody, err := pyval.Orjson(data)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(rawBody)
		headers = http.Header{"Content-Type": {"application/json"}}
	}

	resp, err := rt.client.DoRaw(ctx, method, path, headers, bodyReader)
	if err != nil {
		return 0, nil, mapRESTProxyError(err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return 0, nil, readErr
	}

	if method == http.MethodDelete {
		if flowID != "" {
			rt.cfgMu.Lock()
			_, existed := rt.sidecarFlows[flowID]
			delete(rt.sidecarFlows, flowID)
			delete(rt.sidecarFlowSig, flowID)
			delete(rt.flowOwners, flowID)
			rt.cfgMu.Unlock()
			if existed {
				rt.s.notifyFlowSubscribers("removed", flowID, nil)
			}
		}
		return resp.StatusCode, raw, nil
	}

	if val, err := pyval.FromJSON(raw); err == nil {
		if res, ok := val.(*pyval.Dict); ok {
			resFlowID := strFromDict(res, "flow_id")
			if resFlowID == "" {
				resFlowID = flowID
			}
			resType := strFromDict(res, "type")
			switch resType {
			case "create_entry", "abort":
				if resFlowID != "" {
					rt.cfgMu.Lock()
					_, existed := rt.sidecarFlows[resFlowID]
					delete(rt.sidecarFlows, resFlowID)
					delete(rt.sidecarFlowSig, resFlowID)
					delete(rt.flowOwners, resFlowID)
					rt.cfgMu.Unlock()
					if existed {
						rt.s.notifyFlowSubscribers("removed", resFlowID, nil)
					}
				}
				if kind == "flow" && resType == "create_entry" {
					if rVal, ok := res.GetStr("result"); ok {
						if rDict, ok := rVal.(*pyval.Dict); ok {
							rt.upsertSidecarEntry(rDict)
						}
					}
				}
			default:
				if resFlowID != "" {
					rt.cfgMu.Lock()
					if rt.flowOwners == nil {
						rt.flowOwners = make(map[string]string)
					}
					rt.flowOwners[resFlowID] = kind
					rt.cfgMu.Unlock()
				}
			}
		}
	}

	return resp.StatusCode, raw, nil
}
