package sidecar

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
)

var coreLocalEvents = map[string]bool{
	core.EventCallService:             true,
	core.EventComponentLoaded:         true,
	core.EventCoreConfigUpdate:        true,
	core.EventHomeAssistantClose:      true,
	core.EventHomeAssistantStart:      true,
	core.EventHomeAssistantStarted:    true,
	core.EventHomeAssistantStop:       true,
	core.EventHomeAssistantFinalWrite: true,
	core.EventLoggingChanged:          true,
	core.EventLogbookEntry:            true,
	core.EventServiceRegistered:       true,
	core.EventServiceRemoved:          true,
	core.EventStateChanged:            true,
	core.EventStateReported:           true,
	"area_registry_updated":           true,
	"device_registry_updated":         true,
	"entity_registry_updated":         true,
	"floor_registry_updated":          true,
	"label_registry_updated":          true,
	"config_entry_discovered":         true,
	"themes_updated":                  true,
	"panels_updated":                  true,
	"lovelace_updated":                true,
}

func isCoreLocalEvent(evType string) bool {
	return coreLocalEvents[evType]
}

// AcquireEventTrigger registers interest in eventType for an automation or
// template event trigger and returns a cleanup callback that unregisters it.
func (s *Sidecar) AcquireEventTrigger(eventType string) func() {
	evType := strings.TrimSpace(eventType)
	if evType == "" || evType == core.MatchAll || isCoreLocalEvent(evType) {
		return func() {}
	}

	s.evMu.Lock()
	s.triggerEvents[evType]++
	first := s.triggerEvents[evType] == 1
	s.evMu.Unlock()

	if first {
		s.reconcileAllForwardedEvents()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			s.evMu.Lock()
			var removed bool
			if n := s.triggerEvents[evType]; n <= 1 {
				delete(s.triggerEvents, evType)
				removed = n == 1
			} else {
				s.triggerEvents[evType] = n - 1
			}
			s.evMu.Unlock()

			if removed {
				s.reconcileAllForwardedEvents()
			}
		})
	}
}

func (s *Sidecar) dynamicTriggerEvents() []string {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	if len(s.triggerEvents) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.triggerEvents))
	for evType := range s.triggerEvents {
		out = append(out, evType)
	}
	return out
}

func (s *Sidecar) reconcileAllForwardedEvents() {
	for _, rt := range s.activeRuntimes() {
		go func(r *EntryRuntime) {
			if r.runCtx.Err() != nil {
				return
			}
			ctx, cancel := context.WithTimeout(r.runCtx, flowValidateTimeout)
			defer cancel()
			if err := r.reconcileForwardedEvents(ctx); err != nil && r.runCtx.Err() == nil {
				r.s.log.Debug("sidecar: failed to reconcile forwarded events", "error", err)
			}
		}(rt)
	}
}

func (rt *EntryRuntime) clearForwardedEventSubs(ctx context.Context) {
	rt.forwardedSubsMu.Lock()
	subs := rt.forwardedSubs
	rt.forwardedSubs = nil
	rt.forwardedSubsMu.Unlock()

	for _, sub := range subs {
		_ = sub.Unsubscribe(ctx)
	}
}

func (rt *EntryRuntime) desiredForwardedEvents() map[string]bool {
	want := make(map[string]bool)

	for _, ev := range rt.forwardEvents {
		ev = strings.TrimSpace(ev)
		if ev != "" && ev != core.MatchAll {
			want[ev] = true
		}
	}

	proxiedDomains := make(map[string]bool)
	rt.syncMu.Lock()
	for sidecarID, reg := range rt.sidecarReg {
		if reg == nil {
			continue
		}
		dom, _, _ := strings.Cut(sidecarID, ".")
		if !rt.filter.AllowEntity(dom, reg.Platform) {
			continue
		}
		if dom != "" && rt.filter.AllowDomain(dom) {
			proxiedDomains[dom] = true
		}
		if reg.Platform != "" && rt.filter.AllowDomain(reg.Platform) {
			proxiedDomains[reg.Platform] = true
		}
	}
	rt.syncMu.Unlock()

	rt.cfgMu.RLock()
	for _, entry := range rt.sidecarEntries {
		dom := strFromDict(entry, "domain")
		if dom != "" && rt.filter.AllowDomain(dom) {
			proxiedDomains[dom] = true
		}
	}
	rt.cfgMu.RUnlock()

	for dom := range proxiedDomains {
		ev := dom + "_event"
		if len(ev) <= core.MaxLengthEventType {
			want[ev] = true
		}
	}

	for _, ev := range rt.s.dynamicTriggerEvents() {
		if rt.shouldForwardDynamicTrigger(ev) {
			want[ev] = true
		}
	}

	return want
}

func (rt *EntryRuntime) shouldForwardDynamicTrigger(evType string) bool {
	if evType == "" || evType == core.MatchAll || isCoreLocalEvent(evType) {
		return false
	}
	if dom := extractEventDomain(evType); dom != "" && !rt.filter.AllowDomain(dom) {
		return false
	}
	return true
}

func extractEventDomain(evType string) string {
	if dom, _, ok := strings.Cut(evType, "."); ok {
		if isKnownDomain(dom) {
			return dom
		}
		return ""
	}
	if before, ok := strings.CutSuffix(evType, "_event"); ok {
		cand := before
		if cand != "" && isKnownDomain(cand) {
			return cand
		}
	}
	for i := len(evType) - 1; i > 0; i-- {
		if evType[i] == '_' {
			cand := evType[:i]
			if isKnownDomain(cand) {
				return cand
			}
		}
	}
	return ""
}

func isKnownDomain(dom string) bool {
	return metadata.Integration(dom) || defaultExcludedPlatforms[dom]
}

func (rt *EntryRuntime) reconcileForwardedEvents(ctx context.Context) error {
	if rt.runCtx.Err() != nil {
		return nil
	}
	rt.eventReconcileMu.Lock()
	defer rt.eventReconcileMu.Unlock()

	if rt.runCtx.Err() != nil {
		return nil
	}

	want := rt.desiredForwardedEvents()

	rt.forwardedSubsMu.Lock()
	var toRemove []*client.Subscription
	for evType, sub := range rt.forwardedSubs {
		if !want[evType] {
			toRemove = append(toRemove, sub)
			delete(rt.forwardedSubs, evType)
		}
	}
	var toAdd []string
	for evType := range want {
		if rt.forwardedSubs == nil || rt.forwardedSubs[evType] == nil {
			toAdd = append(toAdd, evType)
		}
	}
	rt.forwardedSubsMu.Unlock()

	for _, sub := range toRemove {
		_ = sub.Unsubscribe(ctx)
	}

	for _, evType := range toAdd {
		et := evType
		sub, err := rt.client.Subscribe(ctx, "subscribe_events", map[string]any{"event_type": et}, func(raw json.RawMessage) {
			rt.handleForwardedEvent(et, raw)
		})
		if err != nil {
			return fmt.Errorf("subscribe forwarded event %s: %w", et, err)
		}
		rt.forwardedSubsMu.Lock()
		if rt.runCtx.Err() != nil {
			rt.forwardedSubsMu.Unlock()
			_ = sub.Unsubscribe(context.Background())
			return nil
		}
		if rt.forwardedSubs == nil {
			rt.forwardedSubs = make(map[string]*client.Subscription)
		}
		if prev := rt.forwardedSubs[et]; prev != nil {
			_ = prev.Unsubscribe(ctx)
		}
		rt.forwardedSubs[et] = sub
		rt.forwardedSubsMu.Unlock()
	}
	return nil
}

type sidecarRawEvent struct {
	EventType string          `json:"event_type"`
	Data      json.RawMessage `json:"data"`
	Origin    string          `json:"origin"`
	TimeFired string          `json:"time_fired"`
	Context   *struct {
		ID       string `json:"id"`
		ParentID string `json:"parent_id"`
		UserID   string `json:"user_id"`
	} `json:"context"`
}

func (rt *EntryRuntime) handleForwardedEvent(expectedType string, raw json.RawMessage) {
	if rt.runCtx.Err() != nil || rt.s.o.Hass == nil || rt.s.o.Hass.Bus == nil {
		return
	}
	var ev sidecarRawEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}
	evType := ev.EventType
	if evType == "" {
		evType = expectedType
	}
	if evType == "" || len(evType) > core.MaxLengthEventType {
		return
	}

	var dataDict *pyval.Dict
	if len(ev.Data) > 0 && string(ev.Data) != "null" {
		if v, err := pyval.FromJSON(ev.Data); err == nil {
			if d, ok := v.(*pyval.Dict); ok {
				dataDict = rt.rewriteEventDictSidecarToHago(d)
			}
		}
	}
	if dataDict == nil {
		dataDict = pyval.NewDict()
	}

	var firedAt time.Time
	if ev.TimeFired != "" {
		if t, ok := core.ParseDatetime(ev.TimeFired); ok {
			firedAt = t
		}
	}
	var hctx *core.Context
	if ev.Context != nil && ev.Context.ID != "" {
		hctx = &core.Context{
			ID:       ev.Context.ID,
			UserID:   ev.Context.UserID,
			ParentID: ev.Context.ParentID,
		}
	}
	if err := rt.s.o.Hass.Bus.FireAt(evType, dataDict, core.OriginRemote, hctx, firedAt); err != nil {
		rt.s.log.Debug("sidecar: failed to fire forwarded event", "event_type", evType, "error", err)
	}
}

func (rt *EntryRuntime) rewriteEventDictSidecarToHago(d *pyval.Dict) *pyval.Dict {
	return rewriteDictIDs(d, func(id string) string {
		if mapped, ok := rt.HagoDeviceID(id); ok {
			return mapped
		}
		return id
	}, rt.HagoEntityID)
}

func (rt *EntryRuntime) rewriteAutomationConfigHagoToSidecar(d *pyval.Dict) *pyval.Dict {
	return rewriteDictIDs(d, func(id string) string {
		if mapped, ok := rt.SidecarDeviceID(id); ok {
			return mapped
		}
		return id
	}, func(id string) string {
		if mapped, ok := rt.SidecarEntityID(id); ok {
			return mapped
		}
		return id
	})
}

func rewriteDictIDs(d *pyval.Dict, mapDevice, mapEntity func(string) string) *pyval.Dict {
	if d == nil {
		return nil
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, v := d.At(i)
		ks, _ := k.(string)
		switch ks {
		case "device_id":
			_ = out.Set(k, rewriteIDValue(v, mapDevice))
		case "entity_id":
			_ = out.Set(k, rewriteIDValue(v, mapEntity))
		default:
			_ = out.Set(k, rewriteNestedIDValue(v, mapDevice, mapEntity))
		}
	}
	return out
}

func rewriteNestedIDValue(v any, mapDevice, mapEntity func(string) string) any {
	switch x := v.(type) {
	case *pyval.Dict:
		return rewriteDictIDs(x, mapDevice, mapEntity)
	case *pyval.List:
		out := pyval.NewList()
		out.Items = make([]any, len(x.Items))
		for i, item := range x.Items {
			out.Items[i] = rewriteNestedIDValue(item, mapDevice, mapEntity)
		}
		return out
	default:
		return v
	}
}

func rewriteIDValue(v any, mapFn func(string) string) any {
	switch x := v.(type) {
	case string:
		return mapFn(x)
	case *pyval.List:
		out := pyval.NewList()
		out.Items = make([]any, len(x.Items))
		for i, item := range x.Items {
			if s, ok := item.(string); ok {
				out.Items[i] = mapFn(s)
			} else {
				out.Items[i] = item
			}
		}
		return out
	default:
		return v
	}
}
