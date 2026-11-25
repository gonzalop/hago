package wyzeapi

import (
	"context"
	"fmt"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

func (h *hub) setupSensors(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	locks := append([]wyze.Lock(nil), h.locks...)
	cams := append([]wyze.Camera(nil), h.cameras...)
	aps := append([]wyze.AirPurifier(nil), h.airPurifiers...)
	irrs := append([]wyze.Irrigation(nil), h.irrigations...)
	h.mu.Unlock()

	var ents []entity.Entity

	for _, lk := range locks {
		lb := newWyzeLockBatterySensor(lk, "lock_battery")
		h.addLockListener(lk.MAC, lb.applyLock)
		ents = append(ents, lb)

		kb := newWyzeLockBatterySensor(lk, "keypad_battery")
		h.addLockListener(lk.MAC, kb.applyLock)
		ents = append(ents, kb)
	}

	for _, cam := range cams {
		if !camerasWithBatteries[cam.ProductModel] {
			continue
		}
		cb := newWyzeCameraBatterySensor(cam)
		h.addCameraListener(cam.MAC, cb.applyCamera)
		ents = append(ents, cb)
	}

	for _, ap := range aps {
		aqi := newWyzeAirPurifierAQISensor(ap, false)
		h.addAirPurifierListener(ap.MAC, aqi.applyAirPurifier)
		ents = append(ents, aqi)

		maxAQI := newWyzeAirPurifierAQISensor(ap, true)
		h.addAirPurifierListener(ap.MAC, maxAQI.applyAirPurifier)
		ents = append(ents, maxAQI)
	}

	for _, irr := range irrs {
		rssi := newWyzeIrrigationSensor(irr, "rssi")
		ip := newWyzeIrrigationSensor(irr, "ip")
		ssid := newWyzeIrrigationSensor(irr, "ssid")
		h.addIrrigationListener(irr.MAC, rssi.applyIrrigation)
		h.addIrrigationListener(irr.MAC, ip.applyIrrigation)
		h.addIrrigationListener(irr.MAC, ssid.applyIrrigation)
		ents = append(ents, rssi, ip, ssid)
	}

	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

// --- Lock & Keypad Battery Sensor ---

type wyzeLockBatterySensor struct {
	sensor.Entity
	batteryType string
	dev         wyze.Lock
}

func newWyzeLockBatterySensor(lk wyze.Lock, batteryType string) *wyzeLockBatterySensor {
	s := &wyzeLockBatterySensor{batteryType: batteryType, dev: lk}
	uid := lk.Nickname + "." + batteryType
	label := "Lock Battery"
	if batteryType == "keypad_battery" {
		label = "Keypad Battery"
		s.Attr.RegistryEnabledDefault = entity.Set(false)
	}
	name := lk.Nickname + " " + label
	cls := "battery"
	unit := "%"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.DeviceClass = entity.Set(&cls)
	s.AttrNativeUnitOfMeasurement = entity.Set(&unit)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(false)
	s.Attr.DeviceInfo = standardDeviceInfo(lk.MAC, lk.Nickname, "", true)
	s.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf(
		"attribution", Attribution,
		"device model", lk.ProductModel+"."+batteryType,
	))
	return s
}

func (s *wyzeLockBatterySensor) applyLock(lk wyze.Lock) {
	s.Mutate(func() {
		s.dev = lk
		var raw any
		if s.batteryType == "lock_battery" {
			raw = lk.Raw["power"]
		} else if kp, ok := lk.Raw["keypad"].(map[string]any); ok {
			raw = kp["power"]
		}
		if raw != nil && fmt.Sprint(raw) != "" && fmt.Sprint(raw) != "0" {
			s.Attr.Available = entity.Set(true)
			s.AttrNativeValue = fmt.Sprint(raw)
		}
	})
	writeStateIfAdded(s)
}

// --- Camera Battery Sensor ---

type wyzeCameraBatterySensor struct {
	sensor.Entity
	dev wyze.Camera
}

func newWyzeCameraBatterySensor(cam wyze.Camera) *wyzeCameraBatterySensor {
	s := &wyzeCameraBatterySensor{dev: cam}
	uid := cam.Nickname + ".battery"
	name := cam.Nickname + " Battery"
	cls := "battery"
	unit := "%"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.DeviceClass = entity.Set(&cls)
	s.AttrNativeUnitOfMeasurement = entity.Set(&unit)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(true)
	s.Attr.DeviceInfo = standardDeviceInfo(cam.MAC, cam.Nickname, cam.ProductModel, true)
	s.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf(
		"attribution", Attribution,
		"device model", cam.ProductModel+".battery",
	))
	if v, ok := cam.DeviceParams["electricity"]; ok && v != nil {
		s.AttrNativeValue = fmt.Sprint(v)
	}
	return s
}

func (s *wyzeCameraBatterySensor) applyCamera(cam wyze.Camera) {
	s.Mutate(func() {
		s.dev = cam
		if v, ok := cam.DeviceParams["electricity"]; ok && v != nil {
			s.AttrNativeValue = fmt.Sprint(v)
		} else {
			s.AttrNativeValue = nil
		}
	})
	writeStateIfAdded(s)
}

// --- Air Purifier AQI / Hourly Max AQI Sensor ---

type wyzeAirPurifierAQISensor struct {
	sensor.Entity
	hourlyMax bool
	dev       wyze.AirPurifier
}

func newWyzeAirPurifierAQISensor(ap wyze.AirPurifier, hourlyMax bool) *wyzeAirPurifierAQISensor {
	s := &wyzeAirPurifierAQISensor{hourlyMax: hourlyMax, dev: ap}
	uid := ap.MAC + "-aqi"
	name := "Current AQI"
	if hourlyMax {
		uid = ap.MAC + "-hourly-max-aqi"
		name = "Hourly Max AQI"
	}
	attr := Attribution
	cls := "aqi"
	sc := "measurement"
	prec := 0
	s.Attr.UniqueID = &uid
	s.Attr.HasEntityName = entity.Set(true)
	s.Attr.Name = entity.Set(&name)
	s.Attr.Attribution = &attr
	s.Attr.DeviceClass = entity.Set(&cls)
	s.AttrStateClass = entity.Set(&sc)
	s.AttrSuggestedDisplayPrecision = entity.Set(&prec)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(ap.Available)
	s.Attr.DeviceInfo = airPurifierDeviceInfo(ap)
	s.syncLocked(ap)
	return s
}

func (s *wyzeAirPurifierAQISensor) syncLocked(ap wyze.AirPurifier) {
	s.Attr.Available = entity.Set(ap.Available)
	extras := pyval.DictOf(
		"attribution", Attribution,
		"device model", ap.ProductModel,
	)
	if s.hourlyMax {
		if ap.MaxHourlyAQI != nil {
			s.AttrNativeValue = int64(*ap.MaxHourlyAQI)
		} else {
			s.AttrNativeValue = nil
		}
		if ap.MaxHourlyAQIStartTime > 0 {
			start := time.Unix(ap.MaxHourlyAQIStartTime, 0).UTC()
			_ = extras.Set("hour_start", start.Format(time.RFC3339))
			_ = extras.Set("hour_end", start.Add(time.Hour).Format(time.RFC3339))
		}
		if ap.MaxHourlyAQIEndTime > 0 {
			_ = extras.Set("sampled_until", time.Unix(ap.MaxHourlyAQIEndTime, 0).UTC().Format(time.RFC3339))
		}
	} else {
		if ap.AQI != nil {
			s.AttrNativeValue = int64(*ap.AQI)
		} else {
			s.AttrNativeValue = nil
		}
	}
	s.Attr.ExtraStateAttributes = entity.Set(extras)
}

func (s *wyzeAirPurifierAQISensor) applyAirPurifier(ap wyze.AirPurifier) {
	s.Mutate(func() {
		s.dev = ap
		s.syncLocked(ap)
	})
	writeStateIfAdded(s)
}

// --- Irrigation Diagnostic Sensors (RSSI, IP, SSID) ---

type wyzeIrrigationSensor struct {
	sensor.Entity
	kind string
	dev  wyze.Irrigation
}

func newWyzeIrrigationSensor(irr wyze.Irrigation, kind string) *wyzeIrrigationSensor {
	s := &wyzeIrrigationSensor{kind: kind, dev: irr}
	uid := irr.MAC + "-" + kind
	cat := "diagnostic"
	s.Attr.UniqueID = &uid
	s.Attr.HasEntityName = entity.Set(true)
	s.Attr.EntityCategory = entity.Set(&cat)
	s.Attr.RegistryEnabledDefault = entity.Set(false)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(true)
	s.Attr.DeviceInfo = irrigationDeviceInfo(irr)

	var name string
	switch kind {
	case "rssi":
		name = "RSSI"
		unit := "dBm"
		s.AttrNativeUnitOfMeasurement = entity.Set(&unit)
	case "ip":
		name = "IP Address"
	case "ssid":
		name = "SSID"
	}
	s.Attr.Name = entity.Set(&name)
	s.syncLocked(irr)
	return s
}

func (s *wyzeIrrigationSensor) syncLocked(irr wyze.Irrigation) {
	switch s.kind {
	case "rssi":
		s.AttrNativeValue = int64(irr.RSSI)
	case "ip":
		s.AttrNativeValue = irr.IP
	case "ssid":
		s.AttrNativeValue = irr.SSID
	}
}

func (s *wyzeIrrigationSensor) applyIrrigation(irr wyze.Irrigation) {
	s.Mutate(func() {
		s.dev = irr
		s.syncLocked(irr)
	})
	writeStateIfAdded(s)
}
