package tuyalocal

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	numbercomp "github.com/gonzalop/hago/internal/components/number"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type tuyaEntity interface {
	entity.Entity
	applyState(dps map[string]any, available bool)
}

func entityUniqueID(deviceID string, spec *EntitySpec) string {
	slug := slugify(spec.Name)
	if slug == "" {
		return deviceID + "-" + spec.Entity
	}
	return deviceID + "-" + spec.Entity + "_" + slug
}

func applyCommonAttrs(base *entity.Base, dev *deviceRunner, spec *EntitySpec) {
	uid := entityUniqueID(dev.deviceID, spec)
	base.Attr.UniqueID = &uid
	base.Attr.HasEntityName = entity.Set(true)
	if spec.Name != "" {
		name := spec.Name
		base.Attr.Name = entity.Set(&name)
	}
	if spec.Icon != "" {
		icon := spec.Icon
		base.Attr.Icon = entity.Set(&icon)
	}
	if spec.Class != "" {
		cls := spec.Class
		base.Attr.DeviceClass = entity.Set(&cls)
	}
	if spec.Category != "" {
		cat := spec.Category
		base.Attr.EntityCategory = entity.Set(&cat)
	}
	base.Attr.ShouldPoll = entity.Set(false)
	base.Attr.Available = entity.Set(false)
	base.Attr.DeviceInfo = dev.deviceInfo()
}

func writeStateIfAdded(e entity.Entity) {
	base := e.EntityBase()
	if base.Hass() != nil && base.EntityID() != "" {
		entity.WriteState(e)
	}
}

// --- Switch ---

type tuyaSwitch struct {
	switchcomp.Entity
	dev  *deviceRunner
	spec *EntitySpec
	dp   *DPSpec
}

func newTuyaSwitch(dev *deviceRunner, spec *EntitySpec) *tuyaSwitch {
	dp := spec.dpByName("switch")
	if dp == nil && len(spec.DPs) > 0 {
		dp = &spec.DPs[0]
	}
	s := &tuyaSwitch{dev: dev, spec: spec, dp: dp}
	applyCommonAttrs(s.EntityBase(), dev, spec)
	return s
}

func (s *tuyaSwitch) applyState(dps map[string]any, available bool) {
	s.Mutate(func() {
		s.Attr.Available = entity.Set(available)
		if available && s.dp != nil {
			raw, ok := dps[s.dp.key()]
			if b, valid := s.dp.mapBool(raw, ok); valid {
				s.AttrIsOn = &b
			}
		}
	})
	writeStateIfAdded(s)
}

func (s *tuyaSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if s.dp == nil {
		return nil
	}
	return s.dev.setDPs(ctx, map[string]any{s.dp.key(): true})
}

func (s *tuyaSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if s.dp == nil {
		return nil
	}
	return s.dev.setDPs(ctx, map[string]any{s.dp.key(): false})
}

// --- Number ---

type tuyaNumber struct {
	numbercomp.Entity
	dev  *deviceRunner
	spec *EntitySpec
	dp   *DPSpec
}

func newTuyaNumber(dev *deviceRunner, spec *EntitySpec) *tuyaNumber {
	dp := spec.dpByName("value")
	if dp == nil && len(spec.DPs) > 0 {
		dp = &spec.DPs[0]
	}
	n := &tuyaNumber{dev: dev, spec: spec, dp: dp}
	applyCommonAttrs(n.EntityBase(), dev, spec)
	if dp != nil {
		if dp.Range != nil {
			n.AttrNativeMinValue = entity.Set(dp.Range.Min)
			n.AttrNativeMaxValue = entity.Set(dp.Range.Max)
		}
		if step := dp.step(); step != nil {
			n.AttrNativeStep = entity.Set(step)
		} else if dp.Type == "integer" {
			one := 1.0
			n.AttrNativeStep = entity.Set(&one)
		}
		if dp.Unit != "" {
			unit := dp.Unit
			n.AttrNativeUnitOfMeasurement = entity.Set(&unit)
		}
	}
	n.AttrMode = entity.Set(numbercomp.ModeAuto)
	return n
}

func (n *tuyaNumber) applyState(dps map[string]any, available bool) {
	n.Mutate(func() {
		n.Attr.Available = entity.Set(available)
		if available && n.dp != nil {
			if raw, ok := dps[n.dp.key()]; ok && raw != nil {
				if f, ok := toFloat64(raw); ok {
					n.AttrNativeValue = &f
				}
			}
		}
	})
	writeStateIfAdded(n)
}

func (n *tuyaNumber) SetNativeValue(ctx context.Context, value float64) error {
	if n.dp == nil {
		return nil
	}
	var out any = value
	if n.dp.Type == "integer" {
		out = int64(math.Round(value))
	}
	return n.dev.setDPs(ctx, map[string]any{n.dp.key(): out})
}

// --- Binary Sensor ---

type tuyaBinarySensor struct {
	binarysensor.Entity
	dev      *deviceRunner
	spec     *EntitySpec
	dp       *DPSpec
	extraDPs []*DPSpec
}

func newTuyaBinarySensor(dev *deviceRunner, spec *EntitySpec) *tuyaBinarySensor {
	dp := spec.dpByName("sensor")
	if dp == nil && len(spec.DPs) > 0 {
		dp = &spec.DPs[0]
	}
	var extras []*DPSpec
	for i := range spec.DPs {
		if &spec.DPs[i] != dp && spec.DPs[i].Name != "" {
			extras = append(extras, &spec.DPs[i])
		}
	}
	bs := &tuyaBinarySensor{dev: dev, spec: spec, dp: dp, extraDPs: extras}
	applyCommonAttrs(bs.EntityBase(), dev, spec)
	return bs
}

func (bs *tuyaBinarySensor) applyState(dps map[string]any, available bool) {
	bs.Mutate(func() {
		bs.Attr.Available = entity.Set(available)
		if available && bs.dp != nil {
			raw, ok := dps[bs.dp.key()]
			if b, valid := bs.dp.mapBool(raw, ok); valid {
				bs.AttrIsOn = &b
			}
		}
		if available && len(bs.extraDPs) > 0 {
			attrs := pyval.NewDict()
			for _, edp := range bs.extraDPs {
				if v, ok := dps[edp.key()]; ok && v != nil {
					_ = attrs.Set(edp.Name, v)
				}
			}
			if attrs.Len() > 0 {
				bs.Attr.ExtraStateAttributes = entity.Set(attrs)
			} else {
				bs.Attr.ExtraStateAttributes = entity.Set[*pyval.Dict](nil)
			}
		}
	})
	writeStateIfAdded(bs)
}

// --- Time ---

type tuyaTime struct {
	timecomp.Entity
	dev      *deviceRunner
	spec     *EntitySpec
	hourDP   *DPSpec
	minuteDP *DPSpec
}

func newTuyaTime(dev *deviceRunner, spec *EntitySpec) *tuyaTime {
	t := &tuyaTime{
		dev:      dev,
		spec:     spec,
		hourDP:   spec.dpByName("hour"),
		minuteDP: spec.dpByName("minute"),
	}
	applyCommonAttrs(t.EntityBase(), dev, spec)
	return t
}

func (t *tuyaTime) applyState(dps map[string]any, available bool) {
	t.Mutate(func() {
		t.Attr.Available = entity.Set(available)
		if available && t.hourDP != nil && t.minuteDP != nil {
			hv, hok := dps[t.hourDP.key()]
			mv, mok := dps[t.minuteDP.key()]
			if hok && mok {
				if h, ok1 := toInt(hv); ok1 {
					if m, ok2 := toInt(mv); ok2 {
						if h >= 0 && h <= 23 && m >= 0 && m <= 59 {
							v := pyval.Time{Hour: h, Minute: m}
							t.AttrNativeValue = &v
						}
					}
				}
			}
		}
	})
	writeStateIfAdded(t)
}

func (t *tuyaTime) SetValue(ctx context.Context, value pyval.Time) error {
	if t.hourDP == nil || t.minuteDP == nil {
		return nil
	}
	return t.dev.setDPs(ctx, map[string]any{
		t.hourDP.key():   int64(value.Hour),
		t.minuteDP.key(): int64(value.Minute),
	})
}
