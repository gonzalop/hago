package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func withProxyTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, 10*time.Second)
}

func (s *Sidecar) runtimeForDevice(hagoDeviceID string) (*EntryRuntime, string, bool) {
	if hagoDeviceID == "" {
		return nil, "", false
	}
	for _, rt := range s.activeRuntimes() {
		if sidecarDevID, ok := rt.SidecarDeviceID(hagoDeviceID); ok {
			return rt, sidecarDevID, true
		}
	}
	return nil, "", false
}

// CanProxyDevice reports whether hagoDeviceID is owned by a sidecar config entry.
func (s *Sidecar) CanProxyDevice(hagoDeviceID string) bool {
	if _, _, ok := s.runtimeForDevice(hagoDeviceID); ok {
		return true
	}
	if s.o.Registries == nil || s.o.Registries.Devices == nil || hagoDeviceID == "" {
		return false
	}
	dev := s.o.Registries.Devices.Get(hagoDeviceID)
	if dev == nil {
		return false
	}
	for _, ident := range dev.Identifiers {
		if len(ident) == 2 && ident[0] == Domain && ident[1] != "" {
			return true
		}
	}
	return false
}

// ListDeviceAutomations forwards device_automation/<kind>/list for a sidecar-owned device.
func (s *Sidecar) ListDeviceAutomations(ctx context.Context, kind, hagoDeviceID string) (*pyval.List, bool, error) {
	rt, sidecarDevID, ok := s.runtimeForDevice(hagoDeviceID)
	if !ok {
		return nil, false, nil
	}
	rpcCtx, cancel := withProxyTimeout(ctx)
	defer cancel()

	raw, err := rt.client.Call(rpcCtx, "device_automation/"+kind+"/list", map[string]any{
		"device_id": sidecarDevID,
	})
	if err != nil {
		return nil, true, mapWSProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, true, &core.HomeAssistantError{Msg: "invalid sidecar device_automation list response"}
	}
	list, _ := val.(*pyval.List)
	if list == nil {
		return pyval.NewList(), true, nil
	}
	out := pyval.NewList()
	for _, item := range list.Items {
		d, ok := item.(*pyval.Dict)
		if !ok || d == nil {
			continue
		}
		if eid := strFromDict(d, "entity_id"); eid != "" && !rt.isSidecarEntityAllowed(eid) {
			continue
		}
		rewritten := rt.rewriteEventDictSidecarToHago(d)
		out.Items = append(out.Items, rewritten)
	}
	return out, true, nil
}

func (rt *EntryRuntime) isSidecarEntityAllowed(sidecarID string) bool {
	if _, mapped := rt.sidecarToHagoID(sidecarID); mapped {
		return true
	}
	rt.syncMu.Lock()
	reg := rt.sidecarReg[sidecarID]
	rt.syncMu.Unlock()
	if reg != nil && reg.DisabledBy != nil {
		return false
	}
	dom, _, _ := strings.Cut(sidecarID, ".")
	plat := ""
	if reg != nil {
		plat = reg.Platform
	}
	return rt.filter.AllowEntity(dom, plat)
}

func (rt *EntryRuntime) sidecarToHagoID(sidecarID string) (string, bool) {
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	id, ok := rt.sidecarToHago[sidecarID]
	return id, ok
}

// DeviceAutomationCapabilities forwards device_automation/<kind>/capabilities for a sidecar-owned device.
func (s *Sidecar) DeviceAutomationCapabilities(ctx context.Context, kind string, cfg *pyval.Dict) (*pyval.Dict, bool, error) {
	devID := strFromDict(cfg, "device_id")
	rt, _, ok := s.runtimeForDevice(devID)
	if !ok {
		return nil, false, nil
	}
	rewritten := rt.rewriteAutomationConfigHagoToSidecar(cfg)
	argMap, err := pyvalDictToMap(rewritten)
	if err != nil {
		return nil, true, err
	}

	rpcCtx, cancel := withProxyTimeout(ctx)
	defer cancel()

	raw, err := rt.client.Call(rpcCtx, "device_automation/"+kind+"/capabilities", map[string]any{
		kind: argMap,
	})
	if err != nil {
		return nil, true, mapWSProxyError(err)
	}
	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, true, &core.HomeAssistantError{Msg: "invalid sidecar device_automation capabilities response"}
	}
	d, _ := val.(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	return d, true, nil
}

// ValidateDeviceAction validates a non-native device action targeting a sidecar device.
func (s *Sidecar) ValidateDeviceAction(ctx context.Context, cfg *pyval.Dict) (*pyval.Dict, bool, error) {
	devID := strFromDict(cfg, "device_id")
	rt, _, ok := s.runtimeForDevice(devID)
	if !ok {
		return nil, false, nil
	}
	rewritten := rt.rewriteAutomationConfigHagoToSidecar(cfg)
	actMap, err := pyvalDictToMap(rewritten)
	if err != nil {
		return nil, true, err
	}

	rpcCtx, cancel := withProxyTimeout(ctx)
	defer cancel()

	raw, err := rt.client.Call(rpcCtx, "validate_config", map[string]any{
		"actions": []any{actMap},
	})
	if err != nil {
		// If sidecar isn't reachable yet (e.g. startup order), fall back gracefully.
		if errors.Is(err, context.DeadlineExceeded) {
			return cfg, true, nil
		}
		return nil, true, mapSidecarServiceError(err, "", "")
	}
	var resp struct {
		Actions *struct {
			Valid bool   `json:"valid"`
			Error string `json:"error"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(raw, &resp); err == nil && resp.Actions != nil && !resp.Actions.Valid {
		msg := resp.Actions.Error
		if msg == "" {
			msg = "Invalid sidecar device action"
		}
		return nil, true, &core.InvalidDeviceAutomationConfig{Msg: msg}
	}
	return cfg, true, nil
}

// CallDeviceAction executes a sidecar device action via execute_script.
func (s *Sidecar) CallDeviceAction(ctx context.Context, cfg *pyval.Dict, vars map[string]any, _ *core.Context) (bool, error) {
	devID := strFromDict(cfg, "device_id")
	rt, _, ok := s.runtimeForDevice(devID)
	if !ok {
		return false, nil
	}
	rewritten := rt.rewriteAutomationConfigHagoToSidecar(cfg)
	actMap, err := pyvalDictToMap(rewritten)
	if err != nil {
		return true, err
	}

	args := map[string]any{
		"sequence": []any{actMap},
	}
	if len(vars) > 0 {
		if safeVars := encodeScriptVars(vars); len(safeVars) > 0 {
			args["variables"] = safeVars
		}
	}

	rpcCtx, cancel := withProxyTimeout(ctx)
	defer cancel()

	if _, err := rt.client.Call(rpcCtx, "execute_script", args); err != nil {
		return true, mapSidecarServiceError(err, "", "")
	}
	return true, nil
}

func pyvalDictToMap(d *pyval.Dict) (map[string]any, error) {
	raw, err := pyval.Orjson(d)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func encodeScriptVars(vars map[string]any) map[string]any {
	out := make(map[string]any, len(vars))
	for k, v := range vars {
		raw, err := pyval.Orjson(v)
		if err != nil {
			continue
		}
		var dec any
		if err := json.Unmarshal(raw, &dec); err != nil {
			continue
		}
		out[k] = dec
	}
	return out
}
