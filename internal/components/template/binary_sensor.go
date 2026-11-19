package templatecomp

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// BinarySensor is StateBinarySensorEntity.
type BinarySensor struct {
	binarysensor.Entity
	entity.Restore
	common
	// Guarded by the attribute lock.
	delayOn, delayOff *time.Duration
	delayCancel       func()
}

func newBinarySensor(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *BinarySensor {
	b := &BinarySensor{}
	b.init(b, env, h, conf, binarysensor.Domain, nil, false, "state")
	b.Attr.UniqueID = uid
	b.Attr.ShouldPoll = entity.Set(false)
	dc, _ := conf.GetStr("device_class")
	b.Attr.DeviceClass = entity.Set(optStr(dc))
	b.setupStateTemplate("_attr_is_on", nil, b.updateState, func(any) { b.AttrIsOn = nil })
	for _, d := range []struct {
		option, attribute string
		field             **time.Duration
	}{{"delay_on", "_delay_on", &b.delayOn}, {"delay_off", "_delay_off", &b.delayOff}} {
		v, _ := conf.GetStr(d.option)
		if td, ok := v.(pyval.TimeDelta); ok {
			dur := td.Duration()
			*d.field = &dur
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

// updateState is StateBinarySensorEntity._update_state; it runs with the
// attribute lock held.
func (b *BinarySensor) updateState(res any) {
	if b.availability == nil { // TemplateEntity._update_state
		b.available = true
	}
	if b.delayCancel != nil {
		b.delayCancel()
		b.delayCancel = nil
	}
	var state *bool
	if res != nil {
		on := template.ResultAsBoolean(res)
		state = &on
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
	b.delayCancel = b.Hass().CallLater(*delay, func(time.Time) {
		b.Mutate(func() {
			b.AttrIsOn = state
			b.delayCancel = nil
		})
		b.writeRenderState()
	})
}

func positive(d *time.Duration) bool { return d != nil && *d != 0 }

func eqBool(a, b *bool) bool { return a == b || (a != nil && b != nil && *a == *b) }

func (b *BinarySensor) restoredSet() bool { return b.AttrIsOn != nil }
func (b *BinarySensor) restoreLastStateState(last *core.State) bool {
	on := last.State == entity.StateOn
	b.AttrIsOn = &on
	return true
}

// AddedToHass implements entity.AddedToHass.
func (b *BinarySensor) AddedToHass(ctx context.Context) error {
	if err := b.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	b.OnRemove(func() {
		b.Mutate(func() {
			if b.delayCancel != nil {
				b.delayCancel()
				b.delayCancel = nil
			}
		})
	})
	b.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (b *BinarySensor) EntityIDChanged(string) { b.entityIDChanged() }
