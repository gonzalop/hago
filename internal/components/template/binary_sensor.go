package templatecomp

import (
	"context"
	"fmt"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// BinarySensor is StateBinarySensorEntity and TriggerBinarySensorEntity.
type BinarySensor struct {
	binarysensor.Entity
	entity.Restore
	common
	// Guarded by the attribute lock.
	delayOn, delayOff, autoOff *time.Duration
	delayCancel, autoOffCancel func()
	delayGen, autoOffGen       uint64
	lastDelayFrom, lastDelayTo *bool
	autoOffTime                *pyval.DateTime
}

func newBinarySensor(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string, coord *coordinator) *BinarySensor {
	b := &BinarySensor{}
	b.init(b, env, h, conf, binarysensor.Domain, nil, false, "state", coord)
	b.Attr.UniqueID = uid
	b.Attr.ShouldPoll = entity.Set(false)
	dc, _ := conf.GetStr("device_class")
	b.Attr.DeviceClass = entity.Set(optStr(dc))
	b.setupStateTemplate("_attr_is_on", nil, b.updateState, func(any) { b.AttrIsOn = nil })
	if coord != nil {
		b.skipRendered = map[string]bool{"delay_on": true, "delay_off": true, "auto_off": true}
		b.onUnavailable = b.cancelDelays
	}
	for _, d := range []struct {
		option, attribute string
		field             **time.Duration
	}{{"delay_on", "_delay_on", &b.delayOn}, {"delay_off", "_delay_off", &b.delayOff}, {"auto_off", "_auto_off", &b.autoOff}} {
		if d.option == "auto_off" && coord == nil {
			continue
		}
		v, _ := conf.GetStr(d.option)
		if td, ok := v.(pyval.TimeDelta); ok {
			dur := td.Duration()
			*d.field = &dur
			continue
		}
		if coord != nil {
			b.addTemplate(d.option, d.attribute, nil, nil, func(any) {}, true, true)
			continue
		}
		field := d.field
		b.setupTemplate(d.option, d.attribute, positiveTimePeriod, func(v any) {
			*field = nil
			if td, ok := v.(pyval.TimeDelta); ok {
				dur := td.Duration()
				*field = &dur
			}
		})
	}
	return b
}

func (b *BinarySensor) cancelDelays() {
	if b.delayCancel != nil {
		b.delayCancel()
		b.delayCancel = nil
		b.delayGen++
	}
	if b.autoOffCancel != nil {
		b.autoOffCancel()
		b.autoOffCancel = nil
		b.autoOffTime = nil
		b.autoOffGen++
	}
}

func (b *BinarySensor) resolveDuration(key string, stat *time.Duration) (*time.Duration, bool) {
	if raw, ok := b.rendered[key]; ok && raw != nil {
		v, err := positiveTimePeriod(raw)
		if err != nil {
			b.log.Warn(fmt.Sprintf("Error rendering %s template: %s", key, err.Error()))
			return nil, false
		}
		dur := v.(pyval.TimeDelta).Duration()
		return &dur, true
	}
	return stat, true
}

func (b *BinarySensor) setAutoOff(autoOffTime pyval.DateTime) {
	b.autoOffTime = &autoOffTime
	b.autoOffGen++
	gen := b.autoOffGen
	dur := max(0, autoOffTime.Instant().Sub(b.hass.Now()))
	b.autoOffCancel = b.hass.CallLater(dur, func(time.Time) {
		var fire bool
		b.Mutate(func() {
			if gen != b.autoOffGen {
				return
			}
			off := false
			b.AttrIsOn = &off
			b.autoOffCancel = nil
			fire = true
		})
		if fire {
			b.writeRenderState()
		}
	})
}

func (b *BinarySensor) setTriggerState(state *bool) {
	b.AttrIsOn = state
	b.delayCancel = nil
	if state == nil || !*state {
		return
	}
	if _, hasAutoOff := b.conf.GetStr("auto_off"); !hasAutoOff {
		return
	}
	dur, ok := b.resolveDuration("auto_off", b.autoOff)
	if !ok || dur == nil {
		return
	}
	offAt := pyval.NewDateTime(b.hass.Now().UTC().Add(*dur), pyval.UTC)
	b.setAutoOff(offAt)
}

// updateState is StateBinarySensorEntity._update_state and
// TriggerBinarySensorEntity._update_state; it runs with the attribute
// lock held.
func (b *BinarySensor) updateState(res any) {
	if b.availability == nil { // TemplateEntity._update_state
		b.available = true
	}
	var state *bool
	if res != nil {
		on := template.ResultAsBoolean(res)
		state = &on
	}
	if b.coord != nil {
		var delay *time.Duration
		var ok bool
		if state != nil && *state {
			delay, ok = b.resolveDuration("delay_on", b.delayOn)
		} else {
			delay, ok = b.resolveDuration("delay_off", b.delayOff)
		}
		if !ok {
			return
		}
		if b.delayCancel != nil && delay != nil && eqBool(b.AttrIsOn, b.lastDelayFrom) && eqBool(state, b.lastDelayTo) {
			return
		}
		b.cancelDelays()
		if eqBool(b.AttrIsOn, state) || delay == nil {
			b.setTriggerState(state)
			return
		}
		b.lastDelayFrom, b.lastDelayTo = b.AttrIsOn, state
		b.delayGen++
		gen := b.delayGen
		b.delayCancel = b.hass.CallLater(*delay, func(time.Time) {
			var fire bool
			b.Mutate(func() {
				if gen != b.delayGen {
					return
				}
				b.setTriggerState(state)
				fire = true
			})
			if fire {
				b.writeRenderState()
			}
		})
		return
	}
	if b.delayCancel != nil {
		b.delayCancel()
		b.delayCancel = nil
		b.delayGen++
	}
	if eqBool(state, b.AttrIsOn) {
		return
	}
	if state == nil || (*state && !positive(b.delayOn)) || (!*state && !positive(b.delayOff)) {
		b.AttrIsOn = state
		return
	}
	delay := b.delayOff
	if *state {
		delay = b.delayOn
	}
	b.delayGen++
	gen := b.delayGen
	b.delayCancel = b.hass.CallLater(*delay, func(time.Time) {
		var fire bool
		b.Mutate(func() {
			if gen != b.delayGen {
				return
			}
			b.AttrIsOn = state
			b.delayCancel = nil
			fire = true
		})
		if fire {
			b.writeRenderState()
		}
	})
}

func positive(d *time.Duration) bool { return d != nil && *d != 0 }

func eqBool(a, b *bool) bool { return a == b || (a != nil && b != nil && *a == *b) }

func (b *BinarySensor) hasExtra() bool { return b.coord != nil }

type autoOffExtraData struct {
	autoOffTime *pyval.DateTime
}

func (x *autoOffExtraData) AsDict() *pyval.Dict {
	var v any
	if x.autoOffTime != nil {
		v = pyval.DictOf("__type", "<class 'datetime.datetime'>", "isoformat", x.autoOffTime.IsoFormat("T"))
	}
	return pyval.DictOf("auto_off_time", v)
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (b *BinarySensor) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	if b.coord == nil {
		return nil, nil
	}
	return &autoOffExtraData{b.autoOffTime}, nil
}

func (b *BinarySensor) restoredSet() bool { return b.AttrIsOn != nil }
func (b *BinarySensor) restoreLastStateState(last *core.State) bool {
	on := last.State == entity.StateOn
	b.AttrIsOn = &on
	return true
}

func (b *BinarySensor) extraFromDict(d *pyval.Dict) any {
	v, ok := d.GetStr("auto_off_time")
	if !ok {
		return nil
	}
	if v == nil {
		return &autoOffExtraData{}
	}
	md, ok := v.(*pyval.Dict)
	if !ok {
		return &autoOffExtraData{}
	}
	typ, ok := md.GetStr("__type")
	if !ok {
		return nil
	}
	if typ == "<class 'datetime.datetime'>" {
		iso, ok := md.GetStr("isoformat")
		if !ok {
			return nil
		}
		s, _ := iso.(string)
		if dt, ok := dtutil.ParseDatetime(s); ok {
			return &autoOffExtraData{&dt}
		}
		return &autoOffExtraData{}
	}
	return &autoOffExtraData{}
}

func (b *BinarySensor) restoreExtraData(extra any) {
	if _, ok := b.conf.GetStr("auto_off"); !ok {
		return
	}
	x := extra.(*autoOffExtraData)
	if x.autoOffTime != nil && !x.autoOffTime.Instant().After(b.hass.Now()) {
		off := false
		b.AttrIsOn = &off
		return
	}
	if b.AttrIsOn != nil && *b.AttrIsOn && x.autoOffTime != nil {
		b.setAutoOff(*x.autoOffTime)
	}
}

// AddedToHass implements entity.AddedToHass.
func (b *BinarySensor) AddedToHass(ctx context.Context) error {
	if err := b.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	b.OnRemove(func() {
		b.Mutate(b.cancelDelays)
	})
	b.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (b *BinarySensor) EntityIDChanged(string) { b.entityIDChanged() }
