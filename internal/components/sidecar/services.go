package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

type mirroredService struct {
	domain  string
	name    string
	coreSvc *core.Service
	target  atomic.Pointer[serviceTargetSpec]
}

type serviceTargetSpec struct {
	hasEntityTarget bool
	hasDeviceTarget bool
	entityDomains   map[string]bool
}

type sidecarServiceEvent struct {
	Domain  string `json:"domain"`
	Service string `json:"service"`
}

var serviceTargetFieldKeys = map[string]bool{
	entity.KeyEntityID: true,
	entity.KeyDeviceID: true,
	entity.KeyAreaID:   true,
	entity.KeyFloorID:  true,
	entity.KeyLabelID:  true,
	entity.KeyExclude:  true,
}

func serviceKey(domain, service string) string {
	return strings.ToLower(domain) + "." + strings.ToLower(service)
}

func (rt *EntryRuntime) hasDomainEntities(domain string) bool {
	prefix := strings.ToLower(domain) + "."
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	for sidecarID := range rt.sidecarToHago {
		if strings.HasPrefix(sidecarID, prefix) {
			return true
		}
	}
	return false
}

func (rt *EntryRuntime) snapshotMappedEntities() (hagoIDs []string, byHago map[string]string) {
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	byHago = make(map[string]string, len(rt.hagoToSidecar))
	hagoIDs = make([]string, 0, len(rt.hagoToSidecar))
	for hagoID, sidecarID := range rt.hagoToSidecar {
		byHago[hagoID] = sidecarID
		hagoIDs = append(hagoIDs, hagoID)
	}
	slices.Sort(hagoIDs)
	return hagoIDs, byHago
}

func (s serviceTargetSpec) allowsIndirectDomain(svcDomain, entDomain string, svcHasOwnEntities bool) bool {
	if len(s.entityDomains) > 0 {
		return s.entityDomains[entDomain]
	}
	if !s.hasEntityTarget && s.hasDeviceTarget {
		return false
	}
	if svcHasOwnEntities {
		return entDomain == svcDomain
	}
	return true
}

func extractTargetSpec(desc *pyval.Dict) serviceTargetSpec {
	var spec serviceTargetSpec
	if desc == nil {
		return spec
	}
	rawTarget, ok := desc.GetStr("target")
	if !ok {
		return spec
	}
	targetDict, ok := rawTarget.(*pyval.Dict)
	if !ok || targetDict == nil {
		return spec
	}
	if _, ok := targetDict.GetStr("device"); ok {
		spec.hasDeviceTarget = true
	}
	if entRaw, ok := targetDict.GetStr("entity"); ok && entRaw != nil {
		spec.hasEntityTarget = true
		addDomain := func(d string) {
			d = strings.TrimSpace(strings.ToLower(d))
			if d == "" {
				return
			}
			if spec.entityDomains == nil {
				spec.entityDomains = make(map[string]bool)
			}
			spec.entityDomains[d] = true
		}
		collectDomains := func(item any) {
			d, ok := item.(*pyval.Dict)
			if !ok || d == nil {
				return
			}
			domVal, ok := d.GetStr("domain")
			if !ok || domVal == nil {
				return
			}
			switch v := domVal.(type) {
			case string:
				addDomain(v)
			case *pyval.List:
				for _, it := range v.Items {
					if str, ok := it.(string); ok {
						addDomain(str)
					}
				}
			}
		}
		switch v := entRaw.(type) {
		case *pyval.Dict:
			collectDomains(v)
		case *pyval.List:
			for _, it := range v.Items {
				collectDomains(it)
			}
		}
	}
	return spec
}

func parseSupportsResponse(desc *pyval.Dict) core.SupportsResponse {
	if desc == nil {
		return core.ResponseNone
	}
	raw, ok := desc.GetStr("response")
	if !ok || raw == nil {
		return core.ResponseNone
	}
	d, ok := raw.(*pyval.Dict)
	if !ok || d == nil {
		return core.ResponseNone
	}
	if opt, _ := d.GetStr("optional"); opt == true {
		return core.ResponseOptional
	}
	return core.ResponseOnly
}

func stripTargetFields(data *pyval.Dict) *pyval.Dict {
	if data == nil {
		return nil
	}
	out := pyval.NewDict()
	for i := range data.Len() {
		k, v := data.At(i)
		if ks, ok := k.(string); ok && serviceTargetFieldKeys[ks] {
			continue
		}
		_ = out.Set(k, v)
	}
	return out
}

func (rt *EntryRuntime) callSidecarEntityService(ctx context.Context, domain, service string, data *pyval.Dict, sidecarEntityIDs []string, returnResponse bool) (*pyval.Dict, error) {
	if len(sidecarEntityIDs) == 0 {
		return nil, nil
	}
	target := map[string]any{
		"entity_id": sidecarEntityIDs,
	}
	return rt.callSidecarWS(ctx, domain, service, stripTargetFields(data), target, returnResponse, true)
}

func (rt *EntryRuntime) callMirroredService(ctx context.Context, ms *mirroredService, call *core.ServiceCall) (*pyval.Dict, error) {
	sel := entity.NewTargetSelection(call.Data)
	svcData := stripTargetFields(call.Data)

	if !sel.HasAnyTarget() {
		return rt.callSidecarWS(ctx, ms.domain, ms.name, svcData, nil, call.ReturnResponse, true)
	}

	var targetEntityIDs []string
	var targetDeviceIDs []string
	seenEntities := make(map[string]bool)
	addSidecarEntity := func(sidecarID string) {
		if sidecarID != "" && !seenEntities[sidecarID] {
			seenEntities[sidecarID] = true
			targetEntityIDs = append(targetEntityIDs, sidecarID)
		}
	}

	var targetSpec serviceTargetSpec
	if p := ms.target.Load(); p != nil {
		targetSpec = *p
	}
	hasDomEntities := rt.hasDomainEntities(ms.domain)
	if v, _ := call.Data.GetStr(entity.KeyEntityID); v == entity.MatchAll {
		excluded := rt.s.o.Entities.ExtractExcluded(sel, true)
		hagoIDs, byHago := rt.snapshotMappedEntities()
		for _, hagoID := range hagoIDs {
			if _, ex := excluded[hagoID]; ex {
				continue
			}
			entDomain, _, _ := strings.Cut(hagoID, ".")
			if targetSpec.allowsIndirectDomain(ms.domain, entDomain, hasDomEntities) {
				addSidecarEntity(byHago[hagoID])
			}
		}
	} else {
		ref := rt.s.o.Entities.ExtractReferenced(sel, true, true)
		explicit := slices.Collect(func(yield func(string) bool) {
			for id := range ref.Referenced {
				if !yield(id) {
					return
				}
			}
		})
		slices.Sort(explicit)
		for _, hagoID := range explicit {
			if sidecarID, ok := rt.SidecarEntityID(hagoID); ok {
				addSidecarEntity(sidecarID)
			}
		}

		indirect := slices.Collect(func(yield func(string) bool) {
			for id := range ref.IndirectlyReferenced {
				if !yield(id) {
					return
				}
			}
		})
		slices.Sort(indirect)
		for _, hagoID := range indirect {
			if sidecarID, ok := rt.SidecarEntityID(hagoID); ok {
				entDomain, _, _ := strings.Cut(hagoID, ".")
				if targetSpec.allowsIndirectDomain(ms.domain, entDomain, hasDomEntities) {
					addSidecarEntity(sidecarID)
				}
			}
		}

		if len(targetEntityIDs) == 0 && (targetSpec.hasDeviceTarget || (!targetSpec.hasEntityTarget && len(sel.DeviceIDs) > 0)) {
			devSrc := sel.DeviceIDs
			if len(devSrc) == 0 {
				devSrc = ref.ReferencedDevices
			}
			devs := slices.Collect(func(yield func(string) bool) {
				for id := range devSrc {
					if !yield(id) {
						return
					}
				}
			})
			slices.Sort(devs)
			for _, hagoDevID := range devs {
				if sidecarDevID, ok := rt.SidecarDeviceID(hagoDevID); ok {
					targetDeviceIDs = append(targetDeviceIDs, sidecarDevID)
				}
			}
		}
	}

	if len(targetEntityIDs) == 0 && len(targetDeviceIDs) == 0 {
		if call.ReturnResponse {
			return nil, &core.HomeAssistantError{Msg: "Service call requested response data but did not match any entities"}
		}
		return nil, nil
	}

	wsTarget := make(map[string]any, 2)
	if len(targetEntityIDs) > 0 {
		wsTarget["entity_id"] = targetEntityIDs
	}
	if len(targetDeviceIDs) > 0 {
		wsTarget["device_id"] = targetDeviceIDs
	}
	return rt.callSidecarWS(ctx, ms.domain, ms.name, svcData, wsTarget, call.ReturnResponse, true)
}

func (rt *EntryRuntime) callSidecarWS(ctx context.Context, domain, service string, svcData *pyval.Dict, target map[string]any, returnResponse, remapResponseEntityIDs bool) (*pyval.Dict, error) {
	args := map[string]any{
		"domain":  domain,
		"service": service,
	}
	if svcData != nil && svcData.Len() > 0 {
		b, err := pyval.Orjson(svcData)
		if err != nil {
			return nil, fmt.Errorf("sidecar: marshal service_data for %s.%s: %w", domain, service, err)
		}
		args["service_data"] = json.RawMessage(b)
	}
	if len(target) > 0 {
		args["target"] = target
	}
	if returnResponse {
		args["return_response"] = true
	}

	raw, err := rt.client.Call(ctx, "call_service", args)
	if err != nil {
		return nil, mapSidecarServiceError(err, domain, service)
	}
	if !returnResponse {
		return nil, nil
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}

	var res struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("sidecar: decode call_service response for %s.%s: %w", domain, service, err)
	}
	if len(res.Response) == 0 || string(res.Response) == "null" {
		return nil, nil
	}

	val, err := pyval.FromJSON(res.Response)
	if err != nil {
		return nil, fmt.Errorf("sidecar: decode service response payload for %s.%s: %w", domain, service, err)
	}
	respDict, ok := val.(*pyval.Dict)
	if !ok || respDict == nil {
		return nil, nil
	}
	if !remapResponseEntityIDs {
		return respDict, nil
	}
	out := pyval.NewDict()
	for i := range respDict.Len() {
		k, v := respDict.At(i)
		if ks, ok := k.(string); ok {
			_ = out.Set(rt.HagoEntityID(ks), v)
		} else {
			_ = out.Set(k, v)
		}
	}
	return out, nil
}

func mapSidecarServiceError(err error, domain, service string) error {
	if err == nil {
		return nil
	}
	if he, ok := errors.AsType[*client.HAError](err); ok {
		switch he.Code {
		case "service_validation_error":
			return &core.ServiceValidationError{
				TranslationDomain: he.TranslationDomain,
				TranslationKey:    he.TranslationKey,
				Placeholders:      he.TranslationPlaceholders,
				Message:           he.Message,
			}
		case "invalid_format":
			return &schema.Invalid{Msg: he.Message}
		case "not_found":
			return &core.ServiceNotFound{Domain: domain, Service: service}
		case "unauthorized":
			return &core.Unauthorized{}
		default:
			if he.TranslationKey != "" {
				return he
			}
			if he.Message != "" {
				return &core.HomeAssistantError{Msg: he.Message}
			}
			return &core.HomeAssistantError{Msg: he.Error()}
		}
	}
	return &core.HomeAssistantError{Msg: err.Error()}
}

func (rt *EntryRuntime) syncServices(ctx context.Context) error {
	if rt.s.o.Hass == nil || rt.s.o.Hass.Services == nil {
		return nil
	}
	raw, err := rt.client.Call(ctx, "get_services", nil)
	if err != nil {
		var he *client.HAError
		if errors.As(err, &he) && he.Code == "unknown_command" {
			return nil
		}
		return fmt.Errorf("get_services: %w", err)
	}
	var domains map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &domains); err != nil {
		return fmt.Errorf("decode get_services: %w", err)
	}

	rt.syncMu.Lock()
	defer rt.syncMu.Unlock()
	if rt.runCtx.Err() != nil {
		return nil
	}
	rt.reconcileServicesLocked(domains)
	return nil
}

func (rt *EntryRuntime) reconcileServicesLocked(domains map[string]map[string]json.RawMessage) {
	if rt.s.o.Hass == nil || rt.s.o.Hass.Services == nil {
		return
	}
	reg := rt.s.o.Hass.Services
	seen := make(map[string]bool)

	domNames := make([]string, 0, len(domains))
	for d := range domains {
		domNames = append(domNames, d)
	}
	slices.Sort(domNames)

	for _, dom := range domNames {
		if !rt.filter.AllowServiceDomain(dom) {
			continue
		}
		svcs := domains[dom]
		svcNames := make([]string, 0, len(svcs))
		for n := range svcs {
			svcNames = append(svcNames, n)
		}
		slices.Sort(svcNames)

		for _, name := range svcNames {
			key := serviceKey(dom, name)
			existing := rt.mirroredServices[key]
			// Never overwrite services registered natively by hago.
			if existing == nil && reg.Has(dom, name) {
				continue
			}

			var desc *pyval.Dict
			if rawDesc := svcs[name]; len(rawDesc) > 0 && string(rawDesc) != "null" {
				if v, err := pyval.FromJSON(rawDesc); err == nil {
					desc, _ = v.(*pyval.Dict)
				}
			}
			supportsResp := parseSupportsResponse(desc)
			targetSpec := extractTargetSpec(desc)

			if existing != nil && existing.coreSvc.SupportsResponse == supportsResp {
				spec := targetSpec
				existing.target.Store(&spec)
				if desc != nil {
					reg.SetDescription(dom, name, desc)
				}
				seen[key] = true
				continue
			}

			ms := &mirroredService{
				domain: dom,
				name:   name,
			}
			spec := targetSpec
			ms.target.Store(&spec)
			ms.coreSvc = &core.Service{
				SupportsResponse: supportsResp,
				Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
					return rt.callMirroredService(ctx, ms, call)
				},
			}
			reg.Register(dom, name, ms.coreSvc)
			if desc != nil {
				reg.SetDescription(dom, name, desc)
			}
			rt.mirroredServices[key] = ms
			seen[key] = true
		}
	}

	for key, ms := range rt.mirroredServices {
		if !seen[key] {
			reg.RemoveIfMatch(ms.domain, ms.name, ms.coreSvc)
			delete(rt.mirroredServices, key)
		}
	}
}

func unwrapSubscribedEvent(expectedType string, raw json.RawMessage) (json.RawMessage, bool) {
	var env struct {
		EventType string          `json:"event_type"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && (env.EventType != "" || len(env.Data) > 0) {
		if env.EventType != "" && env.EventType != expectedType {
			return nil, false
		}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			return env.Data, true
		}
	}
	return raw, true
}

func (rt *EntryRuntime) handleServiceEvent(evType string, raw json.RawMessage) {
	if rt.runCtx.Err() != nil {
		return
	}
	payload, ok := unwrapSubscribedEvent(evType, raw)
	if !ok {
		return
	}
	var ev sidecarServiceEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}
	if !rt.filter.AllowServiceDomain(ev.Domain) {
		return
	}
	switch evType {
	case core.EventServiceRegistered:
		if err := rt.syncServices(rt.runCtx); err != nil && rt.runCtx.Err() == nil {
			rt.s.log.Warn("sidecar: sync services after service_registered failed", "domain", ev.Domain, "service", ev.Service, "error", err)
		}
	case core.EventServiceRemoved:
		rt.syncMu.Lock()
		key := serviceKey(ev.Domain, ev.Service)
		if ms := rt.mirroredServices[key]; ms != nil {
			if rt.s.o.Hass != nil && rt.s.o.Hass.Services != nil {
				rt.s.o.Hass.Services.RemoveIfMatch(ms.domain, ms.name, ms.coreSvc)
			}
			delete(rt.mirroredServices, key)
		}
		rt.syncMu.Unlock()
	}
}

func (rt *EntryRuntime) removeAllMirroredServicesLocked() {
	if rt.s.o.Hass != nil && rt.s.o.Hass.Services != nil {
		for _, ms := range rt.mirroredServices {
			rt.s.o.Hass.Services.RemoveIfMatch(ms.domain, ms.name, ms.coreSvc)
		}
	}
	rt.mirroredServices = make(map[string]*mirroredService)
}
