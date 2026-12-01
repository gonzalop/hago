package mobileapp

import (
	"context"
	"fmt"
	"sync"

	"github.com/gonzalop/hago/internal/components/devicetracker"
	"github.com/gonzalop/hago/internal/components/zone"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	attrLocationName     = "location_name"
	attrGPS              = "gps"
	attrAltitude         = "altitude"
	attrCourse           = "course"
	attrSpeed            = "speed"
	attrVerticalAccuracy = "vertical_accuracy"
	attrRawGPS           = "raw_gps"
	attrRawGPSAccuracy   = "raw_gps_accuracy"
)

var trackerAttrKeys = []string{
	attrAltitude,
	attrCourse,
	attrSpeed,
	attrVerticalAccuracy,
}

var gpsValidator = func(v any) (any, error) {
	l, err := schema.EnsureList(v)
	if err != nil {
		return nil, err
	}
	list := l.(*pyval.List)
	if len(list.Items) != 2 {
		return nil, schema.Errorf("GPS coordinates must be a 2-element list")
	}
	lat, err := schema.CoerceFloat(list.Items[0])
	if err != nil {
		return nil, err
	}
	lon, err := schema.CoerceFloat(list.Items[1])
	if err != nil {
		return nil, err
	}
	latF, _ := lat.(float64)
	lonF, _ := lon.(float64)
	if latF < -90 || latF > 90 || lonF < -180 || lonF > 180 {
		return nil, schema.Errorf("invalid GPS coordinates")
	}
	return pyval.NewList(latF, lonF), nil
}

var zoneEntityIDsValidator = schema.All(
	schema.EnsureList,
	schema.ListOf(func(v any) (any, error) {
		s, err := schema.String(v)
		if err != nil {
			return nil, err
		}
		str := s.(string)
		if len(str) <= len(zone.Domain)+1 || str[:len(zone.Domain)+1] != zone.Domain+"." {
			return nil, schema.Errorf(fmt.Sprintf("expected zone entity_id, got %q", str))
		}
		return str, nil
	}),
)

var locationUpdateSchema = schema.All(
	schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional(attrLocationName), schema.String),
		schema.F(schema.Optional(attrGPS), gpsValidator),
		schema.F(schema.Optional(devicetracker.AttrGPSAccuracy), schema.PositiveFloat),
		schema.F(schema.Optional("battery"), schema.PositiveInt),
		schema.F(schema.Optional(attrSpeed), schema.PositiveInt),
		schema.F(schema.Optional(attrAltitude), schema.CoerceFloat),
		schema.F(schema.Optional(attrCourse), schema.PositiveInt),
		schema.F(schema.Optional(attrVerticalAccuracy), schema.PositiveInt),
		schema.F(schema.Optional(devicetracker.AttrInZones), zoneEntityIDsValidator),
		schema.F(schema.Optional(attrRawGPS), gpsValidator),
		schema.F(schema.Optional(attrRawGPSAccuracy), schema.PositiveFloat),
	).Validate,
	func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected dictionary")
		}
		if _, hasGPS := d.GetStr(attrGPS); hasGPS {
			if _, hasAcc := d.GetStr(devicetracker.AttrGPSAccuracy); !hasAcc {
				return nil, schema.Errorf("gps requires gps_accuracy")
			}
		}
		return d, nil
	},
)

type mobileTracker struct {
	devicetracker.TrackerEntity
	entity.Restore

	rt    *entryRuntime
	entry *configentries.Entry

	mu   sync.Mutex
	data *pyval.Dict
}

func newMobileTracker(rt *entryRuntime, entry *configentries.Entry) *mobileTracker {
	reg := entry.Data()
	t := &mobileTracker{
		rt:    rt,
		entry: entry,
		data:  pyval.NewDict(),
	}
	t.Attr.UniqueID = new(strField(reg, attrDeviceID))
	t.Attr.Name = entity.Set(optStrField(reg, attrDeviceName))
	t.Attr.DeviceInfo = deviceInfoFromRegistration(reg)
	t.Attr.ShouldPoll = entity.Set(false)
	t.AttrSourceType = devicetracker.SourceGPS
	return t
}

func (t *mobileTracker) AddedToHass(_ context.Context) error {
	defer t.rt.setTracker(t)
	if extra := t.LastExtraData(); extra != nil {
		if d := extra.AsDict(); d != nil {
			if raw, ok := d.GetStr("data"); ok {
				if validated, err := locationUpdateSchema(raw); err == nil {
					if vd, ok := validated.(*pyval.Dict); ok {
						t.mu.Lock()
						t.data = vd.Copy()
						t.mu.Unlock()
						return nil
					}
				}
			}
		}
	}
	if last := t.LastState(); last != nil && last.Attributes != nil {
		restored := pyval.NewDict()
		lat, hasLat := last.Attributes.GetStr(devicetracker.AttrLatitude)
		lon, hasLon := last.Attributes.GetStr(devicetracker.AttrLongitude)
		if hasLat && hasLon && lat != nil && lon != nil {
			_ = restored.Set(attrGPS, pyval.NewList(lat, lon))
		}
		if acc, ok := last.Attributes.GetStr(devicetracker.AttrGPSAccuracy); ok && acc != nil {
			_ = restored.Set(devicetracker.AttrGPSAccuracy, acc)
		}
		if bat, ok := last.Attributes.GetStr(devicetracker.AttrBatteryLevel); ok && bat != nil {
			_ = restored.Set("battery", bat)
		}
		for _, k := range trackerAttrKeys {
			if v, ok := last.Attributes.GetStr(k); ok && v != nil {
				_ = restored.Set(k, v)
			}
		}
		t.mu.Lock()
		t.data = restored
		t.mu.Unlock()
	}
	return nil
}

func (t *mobileTracker) WillRemoveFromHass(_ context.Context) error {
	t.rt.setTracker(nil)
	return nil
}

func (t *mobileTracker) updateData(d *pyval.Dict) {
	t.mu.Lock()
	t.data = d.Copy()
	t.mu.Unlock()
	entity.WriteState(t)
}

type trackerExtraStoredData struct {
	data *pyval.Dict
}

func (d *trackerExtraStoredData) AsDict() *pyval.Dict {
	return pyval.DictOf("data", d.data)
}

func (t *mobileTracker) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	t.mu.Lock()
	cp := t.data.Copy()
	t.mu.Unlock()
	return &trackerExtraStoredData{data: cp}, nil
}

func (t *mobileTracker) SourceType() string { return devicetracker.SourceGPS }

func (t *mobileTracker) BatteryLevel() any {
	t.mu.Lock()
	v, _ := t.data.GetStr("battery")
	t.mu.Unlock()
	return v
}

func (t *mobileTracker) InZones() []string {
	t.mu.Lock()
	raw, ok := t.data.GetStr(devicetracker.AttrInZones)
	t.mu.Unlock()
	if !ok || raw == nil {
		return nil
	}
	l, ok := raw.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		out = append(out, pyval.Str(it))
	}
	return out
}

func (t *mobileTracker) LocationAccuracy() any {
	t.mu.Lock()
	v, ok := t.data.GetStr(devicetracker.AttrGPSAccuracy)
	t.mu.Unlock()
	if !ok || v == nil {
		return 0
	}
	return v
}

func (t *mobileTracker) Latitude() any {
	t.mu.Lock()
	raw, _ := t.data.GetStr(attrGPS)
	t.mu.Unlock()
	if l, ok := raw.(*pyval.List); ok && len(l.Items) >= 2 {
		return l.Items[0]
	}
	return nil
}

func (t *mobileTracker) Longitude() any {
	t.mu.Lock()
	raw, _ := t.data.GetStr(attrGPS)
	t.mu.Unlock()
	if l, ok := raw.(*pyval.List); ok && len(l.Items) >= 2 {
		return l.Items[1]
	}
	return nil
}

func (t *mobileTracker) LocationName() *string {
	t.mu.Lock()
	_, hasInZones := t.data.GetStr(devicetracker.AttrInZones)
	rawName, ok := t.data.GetStr(attrLocationName)
	t.mu.Unlock()
	if hasInZones || !ok || rawName == nil {
		return nil
	}
	name := pyval.Str(rawName)
	if name == "" {
		return nil
	}
	if name == "home" {
		home := devicetracker.StateHome
		return &home
	}
	if h := t.Hass(); h != nil {
		if st := h.States.Get(zone.Domain + "." + name); st != nil {
			n := st.Name()
			return &n
		}
	}
	return &name
}

func (t *mobileTracker) StateAttributes() *pyval.Dict {
	attrs := t.TrackerEntity.StateAttributes()
	t.mu.Lock()
	for _, k := range trackerAttrKeys {
		if v, ok := t.data.GetStr(k); ok && v != nil {
			_ = attrs.Set(k, v)
		}
	}
	t.mu.Unlock()
	return attrs
}
