package sidecar

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// proxyEntity mirrors a single sidecar entity into hago's entity model and
// state machine. Fields outside idMu are guarded by Base's attribute lock
// (via entity.Apply / entity.CalculateState).
type proxyEntity struct {
	entity.Base

	rt     *EntryRuntime
	domain string

	idMu      sync.Mutex
	sidecarID string

	connected        bool
	sidecarAvailable bool
	sidecarState     string
	rawAttrs         *pyval.Dict
	extra            *pyval.Dict
	regName          *string
}

func newProxyEntity(rt *EntryRuntime, sidecarID, domain, uniqueID string, dev *registry.DeviceEntry, devInfo *registry.DeviceInfo, reg *sidecarEntityReg) *proxyEntity {
	e := &proxyEntity{
		rt:        rt,
		domain:    domain,
		sidecarID: sidecarID,
		rawAttrs:  pyval.NewDict(),
		extra:     pyval.NewDict(),
	}
	e.SetEntityID(sidecarID)
	e.Attr.UniqueID = &uniqueID
	e.Attr.ShouldPoll = entity.Set(false)
	e.Attr.HasEntityName = entity.Set(false)
	if devInfo != nil {
		e.Attr.DeviceInfo = devInfo
	} else if dev != nil {
		e.SetDeviceEntry(dev)
	}
	if reg != nil {
		e.regName = regEffectiveName(reg)
		if e.regName != nil {
			e.Attr.Name = entity.Str(*e.regName)
		}
		if reg.Icon != nil && *reg.Icon != "" {
			e.Attr.Icon = entity.Str(*reg.Icon)
		}
		if reg.DeviceClass != nil && *reg.DeviceClass != "" {
			e.Attr.DeviceClass = entity.Str(*reg.DeviceClass)
		}
		if reg.EntityCategory != nil && *reg.EntityCategory != "" {
			e.Attr.EntityCategory = entity.Str(*reg.EntityCategory)
		}
	}
	return e
}

func (e *proxyEntity) SidecarID() string {
	e.idMu.Lock()
	defer e.idMu.Unlock()
	return e.sidecarID
}

func (e *proxyEntity) setSidecarID(id string) {
	e.idMu.Lock()
	e.sidecarID = id
	e.idMu.Unlock()
}

// ShouldPoll implements entity.Entity.
func (e *proxyEntity) ShouldPoll() bool { return false }

// Available implements entity.Entity.
func (e *proxyEntity) Available() bool { return e.connected && e.sidecarAvailable }

// State implements entity.Entity.
func (e *proxyEntity) State() any {
	if e.sidecarState == "" || e.sidecarState == "unknown" {
		return nil
	}
	return e.sidecarState
}

// ExtraStateAttributes implements entity.Entity.
func (e *proxyEntity) ExtraStateAttributes() *pyval.Dict { return e.extra }

// EntityIDChanged implements entity.IDChanged so renames in hago's entity
// registry keep the bidirectional entity ID map in sync.
func (e *proxyEntity) EntityIDChanged(oldEntityID string) {
	e.rt.onHagoEntityRenamed(e.SidecarID(), oldEntityID, e.EntityID())
}

// ProxyEntityService implements entity.ServiceProxy so native entity service
// calls targeting sidecar entities forward seamlessly to the sidecar.
func (e *proxyEntity) ProxyEntityService(ctx context.Context, targets []entity.Entity, call *core.ServiceCall) (*pyval.Dict, error) {
	sidecarIDs := make([]string, 0, len(targets))
	for _, t := range targets {
		if pe, ok := t.(*proxyEntity); ok {
			sidecarIDs = append(sidecarIDs, pe.SidecarID())
		}
	}
	return e.rt.callSidecarEntityService(ctx, call.Domain, call.Service, call.Data, sidecarIDs, call.ReturnResponse)
}

func (e *proxyEntity) setDisconnected() {
	entity.Apply(e, func() {
		e.connected = false
	})
}

func (e *proxyEntity) updateFromReg(reg *sidecarEntityReg) {
	if reg == nil {
		return
	}
	entity.Apply(e, func() {
		e.regName = regEffectiveName(reg)
		e.syncDerivedAttrsLocked()
	})
}

func (e *proxyEntity) applySnapshotOrDiff(state *string, replaceAttrs *pyval.Dict, addAttrs *pyval.Dict, removeAttrs []string, markConnected bool, write bool) {
	fn := func() {
		if markConnected {
			e.connected = true
		}
		if state != nil {
			s := *state
			if s == entity.StateUnavailable {
				e.sidecarAvailable = false
				e.sidecarState = ""
			} else {
				e.sidecarAvailable = true
				e.sidecarState = s
			}
		}
		if replaceAttrs != nil {
			e.rawAttrs = pyval.NewDict()
			copySidecarAttrs(e.rawAttrs, replaceAttrs)
		}
		if addAttrs != nil {
			copySidecarAttrs(e.rawAttrs, addAttrs)
		}
		for _, k := range removeAttrs {
			e.rawAttrs.Delete(k)
		}
		if replaceAttrs != nil || addAttrs != nil || len(removeAttrs) > 0 {
			e.syncDerivedAttrsLocked()
		}
	}
	if write && e.Added() {
		entity.Apply(e, fn)
	} else {
		e.Mutate(fn)
	}
}

func copySidecarAttrs(dst, src *pyval.Dict) {
	if src == nil {
		return
	}
	for i := range src.Len() {
		k, v := src.At(i)
		ks, ok := k.(string)
		if !ok || ks == entity.AttrRestored {
			continue
		}
		_ = dst.Set(ks, v)
	}
}

func (e *proxyEntity) syncDerivedAttrsLocked() {
	e.extra = pyval.NewDict()
	var (
		hasName, hasDC, hasIcon, hasUOM bool
		hasSF, hasPic, hasAttr          bool
	)
	e.Attr.AssumedState = false

	for i := range e.rawAttrs.Len() {
		k, v := e.rawAttrs.At(i)
		ks, ok := k.(string)
		if !ok {
			continue
		}
		switch ks {
		case entity.AttrFriendlyName:
			if s, ok := v.(string); ok && s != "" {
				e.Attr.Name = entity.Str(s)
				hasName = true
			}
		case entity.AttrDeviceClass:
			if s, ok := v.(string); ok && s != "" {
				e.Attr.DeviceClass = entity.Str(s)
				hasDC = true
			}
		case entity.AttrIcon:
			if s, ok := v.(string); ok && s != "" {
				e.Attr.Icon = entity.Str(s)
				hasIcon = true
			}
		case entity.AttrUnitOfMeasurement:
			if s, ok := v.(string); ok && s != "" {
				e.Attr.UnitOfMeasurement = entity.Str(s)
				hasUOM = true
			}
		case entity.AttrSupportedFeatures:
			if sf, ok := asInt64(v); ok {
				e.Attr.SupportedFeatures = new(sf)
				hasSF = true
			}
		case entity.AttrEntityPicture:
			if s, ok := v.(string); ok && s != "" {
				rewritten := e.rewriteEntityPicture(s)
				e.Attr.EntityPicture = &rewritten
				hasPic = true
			}
		case entity.AttrAttribution:
			if s, ok := v.(string); ok && s != "" {
				e.Attr.Attribution = new(s)
				hasAttr = true
			}
		case entity.AttrAssumedState:
			e.Attr.AssumedState = (v == true)
		default:
			_ = e.extra.Set(ks, v)
		}
	}

	if !hasName {
		if e.regName != nil && *e.regName != "" {
			e.Attr.Name = entity.Str(*e.regName)
		} else {
			e.Attr.Name = entity.Opt[*string]{}
		}
	}
	if !hasDC {
		e.Attr.DeviceClass = entity.Opt[*string]{}
	}
	if !hasIcon {
		e.Attr.Icon = entity.Opt[*string]{}
	}
	if !hasUOM {
		e.Attr.UnitOfMeasurement = entity.Opt[*string]{}
	}
	if !hasSF {
		e.Attr.SupportedFeatures = nil
	}
	if !hasPic {
		e.Attr.EntityPicture = nil
	}
	if !hasAttr {
		e.Attr.Attribution = nil
	}
}

func (e *proxyEntity) rewriteEntityPicture(pic string) string {
	sidecarID := e.SidecarID()
	hagoID := e.EntityID()
	if sidecarID == "" || hagoID == "" || sidecarID == hagoID {
		return pic
	}
	for _, prefix := range []string{
		"/api/camera_proxy/",
		"/api/camera_proxy_stream/",
		"/api/image_proxy/",
		"/api/media_player_proxy/",
	} {
		if rest, ok := strings.CutPrefix(pic, prefix+sidecarID); ok {
			if rest == "" || rest[0] == '?' || rest[0] == '/' {
				return prefix + hagoID + rest
			}
		}
	}
	return pic
}

func regEffectiveName(reg *sidecarEntityReg) *string {
	if reg == nil {
		return nil
	}
	if reg.Name != nil && strings.TrimSpace(*reg.Name) != "" {
		return reg.Name
	}
	if reg.OriginalName != nil && strings.TrimSpace(*reg.OriginalName) != "" {
		return reg.OriginalName
	}
	return nil
}

func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	default:
		return 0, false
	}
}

func sidecarUniqueID(sidecarID string, reg *sidecarEntityReg) string {
	if reg != nil && reg.Platform != "" && reg.UniqueID != "" {
		return fmt.Sprintf("%s:%s:%s", Domain, reg.Platform, reg.UniqueID)
	}
	return fmt.Sprintf("%s:state:%s", Domain, sidecarID)
}
