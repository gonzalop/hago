package zwavejs

import (
	"context"
	"sync"

	switchent "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	targetValueProperty = "targetValue"

	barrierEventSignalingOff = 0
	barrierEventSignalingOn  = 255
)

func buildSwitchEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch info.PlatformHint {
	case "barrier_event_signaling_state":
		return []entity.Entity{newBarrierEventSignalingSwitch(rt, info)}
	case "config_parameter":
		return []entity.Entity{newConfigParameterSwitch(rt, info)}
	case "indicator":
		return []entity.Entity{newIndicatorSwitch(rt, info)}
	default:
		return []entity.Entity{newZWaveSwitch(rt, info)}
	}
}

type zwaveSwitch struct {
	switchent.Entity
	zwaveBase

	targetValue *client.Value
	onVal       any
	offVal      any
}

func newZWaveSwitch(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSwitch {
	e := &zwaveSwitch{
		onVal:  true,
		offVal: false,
	}
	e.initBase(&e.Base, rt, info)
	e.targetValue = e.getZWaveValue(client.StringKey(targetValueProperty), nil, nil, nil, true, false)
	return e
}

func newIndicatorSwitch(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSwitch {
	e := newZWaveSwitch(rt, info)
	e.targetValue = info.PrimaryValue
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	return e
}

func newConfigParameterSwitch(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSwitch {
	e := newZWaveSwitch(rt, info)
	e.targetValue = info.PrimaryValue
	e.onVal = 1
	e.offVal = 0
	e.Attr.EntityCategory = entity.Str("config")
	var extra []string
	if info.PrimaryValue.PropertyKeyName != "" {
		extra = []string{info.PrimaryValue.PropertyKeyName}
	}
	e.Attr.Name = entity.Str(e.generateName(nameOpts{
		alternateValueName: info.PrimaryValue.PropertyName,
		additionalInfo:     extra,
	}))
	return e
}

func (e *zwaveSwitch) Available() bool { return e.available() }

func (e *zwaveSwitch) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveSwitch) IsOn() *bool {
	v := e.primaryValue().Value
	if v == nil {
		return nil
	}
	b := toBool(v)
	return &b
}

func (e *zwaveSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if e.targetValue == nil {
		return nil
	}
	return e.setValue(ctx, e.targetValue, e.onVal, nil)
}

func (e *zwaveSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if e.targetValue == nil {
		return nil
	}
	return e.setValue(ctx, e.targetValue, e.offVal, nil)
}

type barrierEventSignalingSwitch struct {
	switchent.Entity
	zwaveBase

	stateMu sync.Mutex
	state   *bool
}

func newBarrierEventSignalingSwitch(rt *EntryRuntime, info *DiscoveryInfo) *barrierEventSignalingSwitch {
	e := &barrierEventSignalingSwitch{}
	e.initBase(&e.Base, rt, info)
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	e.onValueUpdate = e.updateState
	e.updateState()
	return e
}

func (e *barrierEventSignalingSwitch) updateState() {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if e.info.PrimaryValue.Value == nil {
		e.state = nil
		return
	}
	n, ok := toInt(e.info.PrimaryValue.Value)
	if !ok {
		e.state = nil
		return
	}
	b := n == barrierEventSignalingOn
	e.state = &b
}

func (e *barrierEventSignalingSwitch) Available() bool { return e.available() }

func (e *barrierEventSignalingSwitch) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *barrierEventSignalingSwitch) IsOn() *bool {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if e.state == nil {
		return nil
	}
	b := *e.state
	return &b
}

func (e *barrierEventSignalingSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if err := e.setValue(ctx, e.info.PrimaryValue, barrierEventSignalingOn, nil); err != nil {
		return err
	}
	b := true
	e.stateMu.Lock()
	e.state = &b
	e.stateMu.Unlock()
	entity.WriteState(e)
	return nil
}

func (e *barrierEventSignalingSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if err := e.setValue(ctx, e.info.PrimaryValue, barrierEventSignalingOff, nil); err != nil {
		return err
	}
	b := false
	e.stateMu.Lock()
	e.state = &b
	e.stateMu.Unlock()
	entity.WriteState(e)
	return nil
}
