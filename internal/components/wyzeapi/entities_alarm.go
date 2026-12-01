package wyzeapi

import (
	"context"
	"fmt"
	"sync"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

func (h *hub) setupAlarmControlPanels(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	hmsID := h.hmsID
	h.mu.Unlock()

	if hmsID == "" {
		return nil
	}
	e := newWyzeHomeMonitoring(h, hmsID)
	h.mu.Lock()
	h.hmsEnt = e
	h.mu.Unlock()
	return p.AddEntities(ctx, []entity.Entity{e}, false, nil)
}

type wyzeHomeMonitoring struct {
	alarmcontrolpanel.Entity
	hub       *hub
	hmsID     string
	mu        sync.Mutex
	outOfSync bool
}

func newWyzeHomeMonitoring(h *hub, hmsID string) *wyzeHomeMonitoring {
	a := &wyzeHomeMonitoring{hub: h, hmsID: hmsID}
	uid := hmsID
	feat := alarmcontrolpanel.FeatureArmHome | alarmcontrolpanel.FeatureArmAway
	state := alarmcontrolpanel.StateDisarmed
	attr := Attribution

	a.Attr.UniqueID = &uid
	a.Attr.HasEntityName = entity.Set(true)
	a.Attr.Name = entity.Set[*string](nil)
	a.Attr.ShouldPoll = entity.Set(false)
	a.Attr.Available = entity.Set(true)
	a.Attr.SupportedFeatures = &feat
	a.Attr.Attribution = &attr
	a.Attr.DeviceInfo = standardDeviceInfo(hmsID, "Wyze Home Monitoring System", "HMS", false)
	a.AttrAlarmState = &state
	a.AttrCodeArmRequired = entity.Set(false)

	extras := pyval.NewDict()
	_ = extras.Set("mac", hmsID)
	a.Attr.ExtraStateAttributes = entity.Set(extras)
	return a
}

func (a *wyzeHomeMonitoring) applyMode(mode wyze.HMSMode) {
	a.mu.Lock()
	if a.outOfSync {
		a.outOfSync = false
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	var state string
	switch mode {
	case wyze.HMSModeAway:
		state = alarmcontrolpanel.StateArmedAway
	case wyze.HMSModeHome:
		state = alarmcontrolpanel.StateArmedHome
	case wyze.HMSModeDisarmed, wyze.HMSModeChanging:
		state = alarmcontrolpanel.StateDisarmed
	default:
		return
	}
	a.Mutate(func() {
		a.AttrAlarmState = &state
	})
	writeStateIfAdded(a)
}

func (a *wyzeHomeMonitoring) AlarmDisarm(ctx context.Context, _ *string) error {
	if err := a.hub.client.SetHMSMode(ctx, a.hmsID, wyze.HMSModeDisarmed); err != nil {
		return fmt.Errorf("wyzeapi: disarm HMS: %w", err)
	}
	a.mu.Lock()
	a.outOfSync = true
	a.mu.Unlock()
	state := alarmcontrolpanel.StateDisarmed
	a.Mutate(func() {
		a.AttrAlarmState = &state
	})
	writeStateIfAdded(a)
	return nil
}

func (a *wyzeHomeMonitoring) AlarmArmHome(ctx context.Context, _ *string) error {
	if err := a.hub.client.SetHMSMode(ctx, a.hmsID, wyze.HMSModeHome); err != nil {
		return fmt.Errorf("wyzeapi: arm home HMS: %w", err)
	}
	a.mu.Lock()
	a.outOfSync = true
	a.mu.Unlock()
	state := alarmcontrolpanel.StateArmedHome
	a.Mutate(func() {
		a.AttrAlarmState = &state
	})
	writeStateIfAdded(a)
	return nil
}

func (a *wyzeHomeMonitoring) AlarmArmAway(ctx context.Context, _ *string) error {
	if err := a.hub.client.SetHMSMode(ctx, a.hmsID, wyze.HMSModeAway); err != nil {
		return fmt.Errorf("wyzeapi: arm away HMS: %w", err)
	}
	a.mu.Lock()
	a.outOfSync = true
	a.mu.Unlock()
	state := alarmcontrolpanel.StateArmedAway
	a.Mutate(func() {
		a.AttrAlarmState = &state
	})
	writeStateIfAdded(a)
	return nil
}
