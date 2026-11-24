package zwavejs

import (
	"context"
	"strconv"

	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	humidityControlModeOff        = 0
	humidityControlModeHumidify   = 1
	humidityControlModeDehumidify = 2
	humidityControlModeAuto       = 3

	humidityControlSetpointHumidifier   = 1
	humidityControlSetpointDehumidifier = 2
)

type humidifierDesc struct {
	key          string
	deviceClass  string
	onMode       int
	inverseMode  int
	setpointType int
}

var (
	humidifierEntityDesc = humidifierDesc{
		key:          "humidifier",
		deviceClass:  humidifier.DeviceClassHumidifier,
		onMode:       humidityControlModeHumidify,
		inverseMode:  humidityControlModeDehumidify,
		setpointType: humidityControlSetpointHumidifier,
	}
	dehumidifierEntityDesc = humidifierDesc{
		key:          "dehumidifier",
		deviceClass:  humidifier.DeviceClassDehumidifier,
		onMode:       humidityControlModeDehumidify,
		inverseMode:  humidityControlModeHumidify,
		setpointType: humidityControlSetpointDehumidifier,
	}
)

type zwaveHumidifier struct {
	humidifier.Entity
	zwaveBase
	desc     humidifierDesc
	setpoint *client.Value
}

func buildHumidifierEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	var entities []entity.Entity
	states := info.PrimaryValue.Metadata.States
	if _, ok := states[strconv.Itoa(humidityControlModeHumidify)]; ok {
		entities = append(entities, newZWaveHumidifier(rt, info, humidifierEntityDesc))
	}
	if _, ok := states[strconv.Itoa(humidityControlModeDehumidify)]; ok {
		entities = append(entities, newZWaveHumidifier(rt, info, dehumidifierEntityDesc))
	}
	return entities
}

func newZWaveHumidifier(rt *EntryRuntime, info *DiscoveryInfo, desc humidifierDesc) *zwaveHumidifier {
	e := &zwaveHumidifier{desc: desc}
	e.initBase(&e.Base, rt, info)
	e.Attr.DeviceClass = entity.Str(desc.deviceClass)

	baseName := e.generateName(nameOpts{})
	e.Attr.Name = entity.Str(baseName + " " + desc.key)
	if e.Attr.UniqueID != nil {
		uid := *e.Attr.UniqueID + "_" + desc.key
		e.Attr.UniqueID = &uid
	}

	cc := client.CCHumidityControlSetpoint
	pk := client.IntKey(desc.setpointType)
	e.setpoint = e.getZWaveValue(client.StringKey("setpoint"), &cc, nil, &pk, true, false)
	return e
}

func (e *zwaveHumidifier) Available() bool { return e.available() }

func (e *zwaveHumidifier) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveHumidifier) IsOn() *bool {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	mode, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	on := mode == e.desc.onMode || mode == humidityControlModeAuto
	return &on
}

func (e *zwaveHumidifier) supportsInverseMode() bool {
	pv := e.primaryValue()
	if pv == nil {
		return false
	}
	_, ok := pv.Metadata.States[strconv.Itoa(e.desc.inverseMode)]
	return ok
}

func (e *zwaveHumidifier) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	mode, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	var newMode int
	switch mode {
	case humidityControlModeOff:
		newMode = e.desc.onMode
	case e.desc.inverseMode:
		newMode = humidityControlModeAuto
	default:
		return nil
	}
	return e.setValue(ctx, pv, newMode, nil)
}

func (e *zwaveHumidifier) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	mode, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	var newMode int
	switch mode {
	case humidityControlModeAuto:
		if e.supportsInverseMode() {
			newMode = e.desc.inverseMode
		} else {
			newMode = humidityControlModeOff
		}
	case e.desc.onMode:
		newMode = humidityControlModeOff
	default:
		return nil
	}
	return e.setValue(ctx, pv, newMode, nil)
}

func (e *zwaveHumidifier) TargetHumidity() any {
	sp := e.freshValue(e.setpoint)
	if sp == nil || sp.Value == nil {
		return nil
	}
	v, ok := toInt(sp.Value)
	if !ok {
		return nil
	}
	return int64(v)
}

func (e *zwaveHumidifier) SetHumidity(ctx context.Context, humidity int64) error {
	sp := e.freshValue(e.setpoint)
	if sp == nil {
		return nil
	}
	return e.setValue(ctx, sp, int(humidity), nil)
}

func (e *zwaveHumidifier) MinHumidity() any {
	sp := e.freshValue(e.setpoint)
	if sp != nil && sp.Metadata.Min != nil && *sp.Metadata.Min != 0 {
		return *sp.Metadata.Min
	}
	return float64(humidifier.DefaultMinHumidity)
}

func (e *zwaveHumidifier) MaxHumidity() any {
	sp := e.freshValue(e.setpoint)
	if sp != nil && sp.Metadata.Max != nil && *sp.Metadata.Max != 0 {
		return *sp.Metadata.Max
	}
	return float64(humidifier.DefaultMaxHumidity)
}
