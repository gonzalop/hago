package mobileapp

import (
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func deviceInfoFromRegistration(reg *pyval.Dict) *registry.DeviceInfo {
	if reg == nil {
		return nil
	}
	devID := strField(reg, attrDeviceID)
	if devID == "" {
		return nil
	}
	return &registry.DeviceInfo{
		Identifiers:  [][2]string{{Domain, devID}},
		Manufacturer: registry.Set(optStrField(reg, attrManufacturer)),
		Model:        registry.Set(optStrField(reg, attrModel)),
		Name:         registry.Set(optStrField(reg, attrDeviceName)),
		SWVersion:    registry.Set(optStrField(reg, attrOSVersion)),
	}
}

type sensorCommon struct {
	m        *MobileApp
	rt       *entryRuntime
	entry    *configentries.Entry
	uniqueID string
	typ      string
	cfg      *pyval.Dict
}

func newSensorCommon(m *MobileApp, rt *entryRuntime, entry *configentries.Entry, typ string, cfg *pyval.Dict) sensorCommon {
	return sensorCommon{
		m:        m,
		rt:       rt,
		entry:    entry,
		uniqueID: strField(cfg, attrSensorUniqueID),
		typ:      typ,
		cfg:      cfg.Copy(),
	}
}

func applyCommonBaseAttrs(b *entity.Base, cfg *pyval.Dict, entry *configentries.Entry) {
	b.Attr.UniqueID = new(strField(cfg, attrSensorUniqueID))
	b.Attr.Name = entity.Set(optStrField(cfg, attrSensorName))
	b.Attr.DeviceInfo = deviceInfoFromRegistration(entry.Data())
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.RegistryEnabledDefault = entity.Set(!cfg.BoolOr(attrSensorDisabled, false))
	updateCommonDynamicAttrs(b, cfg)
}

func updateCommonDynamicAttrs(b *entity.Base, cfg *pyval.Dict) {
	b.Attr.DeviceClass = entity.Set(optStrField(cfg, attrSensorDeviceClass))
	b.Attr.Icon = entity.Set(optStrField(cfg, attrSensorIcon))
	b.Attr.EntityCategory = entity.Set(optStrField(cfg, attrSensorEntityCategory))
	if attrs, ok := cfg.GetStr(attrSensorAttributes); ok {
		if d, ok := attrs.(*pyval.Dict); ok {
			b.Attr.ExtraStateAttributes = entity.Set(d.Copy())
		} else {
			b.Attr.ExtraStateAttributes = entity.Set[*pyval.Dict](nil)
		}
	} else {
		b.Attr.ExtraStateAttributes = entity.Set[*pyval.Dict](nil)
	}
	st, _ := cfg.GetStr(attrSensorState)
	b.Attr.Available = entity.Set(pyval.Str(st) != entity.StateUnavailable)
}

func (c *sensorCommon) applyPendingUpdate() {
	upd := c.m.popPendingUpdate(c.typ, c.uniqueID)
	if upd == nil {
		return
	}
	for i := range upd.Len() {
		k, v := upd.At(i)
		_ = c.cfg.Set(k, v)
	}
}

func (c *sensorCommon) restoreBaseState(last *core.State) {
	if last == nil {
		return
	}
	merged := pyval.NewDict()
	if last.Attributes != nil {
		for i := range last.Attributes.Len() {
			k, v := last.Attributes.At(i)
			_ = merged.Set(k, v)
		}
	}
	if cur, ok := c.cfg.GetStr(attrSensorAttributes); ok {
		if d, ok := cur.(*pyval.Dict); ok {
			for i := range d.Len() {
				k, v := d.At(i)
				_ = merged.Set(k, v)
			}
		}
	}
	_ = c.cfg.Set(attrSensorAttributes, merged)
	if last.Attributes != nil {
		if icon, ok := last.Attributes.GetStr(attrSensorIcon); ok && icon != nil {
			_ = c.cfg.Set(attrSensorIcon, icon)
		}
	}
}

func configFromRegistryEntry(e *registry.EntityEntry) *pyval.Dict {
	var origName any
	if e.OriginalName != nil {
		origName = *e.OriginalName
	}
	cfg := pyval.DictOf(
		attrSensorAttributes, pyval.NewDict(),
		attrSensorName, origName,
		attrSensorState, nil,
		attrSensorType, e.Domain(),
		attrSensorUniqueID, e.UniqueID,
	)
	if dc := e.DeviceClass; dc != nil {
		_ = cfg.Set(attrSensorDeviceClass, *dc)
	} else if odc := e.OriginalDeviceClass; odc != nil {
		_ = cfg.Set(attrSensorDeviceClass, *odc)
	}
	if e.OriginalIcon != nil {
		_ = cfg.Set(attrSensorIcon, *e.OriginalIcon)
	}
	if e.UnitOfMeasurement != nil {
		_ = cfg.Set(attrSensorUOM, *e.UnitOfMeasurement)
	}
	if e.EntityCategory != nil {
		_ = cfg.Set(attrSensorEntityCategory, *e.EntityCategory)
	}
	if e.Capabilities != nil {
		if sc, ok := e.Capabilities.GetStr(attrSensorStateClass); ok && sc != nil {
			_ = cfg.Set(attrSensorStateClass, sc)
		}
	}
	return cfg
}
