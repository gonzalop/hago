package mobileapp

import (
	"context"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type mobileBinarySensor struct {
	binarysensor.Entity
	entity.Restore
	sensorCommon
}

func newMobileBinarySensor(m *MobileApp, rt *entryRuntime, entry *configentries.Entry, cfg *pyval.Dict) *mobileBinarySensor {
	b := &mobileBinarySensor{
		sensorCommon: newSensorCommon(m, rt, entry, attrSensorTypeBinary, cfg),
	}
	b.updateFromConfig()
	return b
}

func (b *mobileBinarySensor) AddedToHass(_ context.Context) error {
	b.Mutate(func() {
		b.applyPendingUpdate()
		if st, _ := b.cfg.GetStr(attrSensorState); st == nil || pyval.Str(st) == entity.StateUnknown {
			if last := b.LastState(); last != nil {
				b.restoreBaseState(last)
				_ = b.cfg.Set(attrSensorState, last.State == entity.StateOn)
			}
		}
		b.updateFromConfig()
	})
	b.rt.registerEntity(attrSensorTypeBinary, b.uniqueID, b)
	b.Mutate(func() {
		b.applyPendingUpdate()
		b.updateFromConfig()
	})
	return nil
}

func (b *mobileBinarySensor) WillRemoveFromHass(_ context.Context) error {
	b.rt.unregisterEntity(attrSensorTypeBinary, b.uniqueID, b)
	return nil
}

func (b *mobileBinarySensor) handleUpdate() {
	b.Mutate(func() {
		b.applyPendingUpdate()
		b.updateFromConfig()
	})
	entity.WriteState(b)
}

func (b *mobileBinarySensor) updateFromConfig() {
	applyCommonBaseAttrs(&b.Base, b.cfg, b.entry)
	st, ok := b.cfg.GetStr(attrSensorState)
	if !ok || st == nil {
		b.AttrIsOn = nil
		return
	}
	if bv, isBool := st.(bool); isBool {
		b.AttrIsOn = new(bv)
		return
	}
	b.AttrIsOn = nil
}
