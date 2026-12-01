package mobileapp

import (
	"context"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type mobileSensor struct {
	sensor.RestoreEntity
	sensorCommon
}

func newMobileSensor(m *MobileApp, rt *entryRuntime, entry *configentries.Entry, cfg *pyval.Dict) *mobileSensor {
	s := &mobileSensor{
		sensorCommon: newSensorCommon(m, rt, entry, attrSensorTypeSensor, cfg),
	}
	s.updateFromConfig()
	return s
}

func (s *mobileSensor) AddedToHass(_ context.Context) error {
	s.Mutate(func() {
		s.applyPendingUpdate()
		if st, _ := s.cfg.GetStr(attrSensorState); st == nil || pyval.Str(st) == entity.StateUnknown {
			if last := s.LastState(); last != nil {
				s.restoreBaseState(last)
				if extra := s.LastSensorData(); extra != nil {
					_ = s.cfg.Set(attrSensorState, extra.NativeValue)
					if extra.NativeUnitOfMeasurement != nil {
						_ = s.cfg.Set(attrSensorUOM, *extra.NativeUnitOfMeasurement)
					}
				} else {
					_ = s.cfg.Set(attrSensorState, nil)
					rawUID := extractSensorUniqueID(strField(s.entry.Data(), confWebhook), s.uniqueID)
					if dc, ok := s.cfg.GetStr(attrSensorDeviceClass); ok && pyval.Str(dc) == sensor.DeviceClassTemperature && rawUID == "battery_temperature" {
						_ = s.cfg.Set(attrSensorUOM, "\u00b0C")
					}
				}
			}
		}
		s.updateFromConfig()
	})
	s.rt.registerEntity(attrSensorTypeSensor, s.uniqueID, s)
	s.Mutate(func() {
		s.applyPendingUpdate()
		s.updateFromConfig()
	})
	return nil
}

func (s *mobileSensor) WillRemoveFromHass(_ context.Context) error {
	s.rt.unregisterEntity(attrSensorTypeSensor, s.uniqueID, s)
	return nil
}

func (s *mobileSensor) handleUpdate() {
	s.Mutate(func() {
		s.applyPendingUpdate()
		s.updateFromConfig()
	})
	entity.WriteState(s)
}

func (s *mobileSensor) updateFromConfig() {
	applyCommonBaseAttrs(&s.Base, s.cfg, s.entry)
	s.AttrNativeUnitOfMeasurement = entity.Set(optStrField(s.cfg, attrSensorUOM))
	s.AttrStateClass = entity.Set(optStrField(s.cfg, attrSensorStateClass))
	s.AttrNativeValue = s.calculateNativeValue()
}

func (s *mobileSensor) calculateNativeValue() any {
	st, ok := s.cfg.GetStr(attrSensorState)
	if !ok || st == nil || pyval.Str(st) == entity.StateUnknown {
		return nil
	}
	dc := optStrField(s.cfg, attrSensorDeviceClass)
	if dc != nil && (*dc == sensor.DeviceClassDate || *dc == sensor.DeviceClassTimestamp) {
		if rawStr, isStr := st.(string); isStr {
			if dt, ok := dtutil.ParseDatetime(rawStr); ok {
				if *dc == sensor.DeviceClassDate {
					w := dt.Wall()
					return pyval.Date{Year: w.Year(), Month: w.Month(), Day: w.Day()}
				}
				return dt
			}
			if *dc == sensor.DeviceClassDate {
				if d, ok := dtutil.ParseDate(rawStr); ok {
					return d
				}
			}
		}
	}
	return st
}
