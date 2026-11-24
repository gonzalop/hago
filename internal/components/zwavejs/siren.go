package zwavejs

import (
	"context"
	"math"
	"slices"
	"strconv"

	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	soundSwitchToneOff     = 0
	soundSwitchToneDefault = 255
)

type zwaveSiren struct {
	siren.Entity
	zwaveBase
}

func buildSirenEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	return []entity.Entity{newZWaveSiren(rt, info)}
}

func newZWaveSiren(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSiren {
	e := &zwaveSiren{}
	e.initBase(&e.Base, rt, info)

	tones := pyval.NewDict()
	if len(info.PrimaryValue.Metadata.States) > 0 {
		ids := make([]int64, 0, len(info.PrimaryValue.Metadata.States))
		byID := make(map[int64]string, len(info.PrimaryValue.Metadata.States))
		for k, v := range info.PrimaryValue.Metadata.States {
			if id, err := strconv.ParseInt(k, 10, 64); err == nil {
				ids = append(ids, id)
				byID[id] = v
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			_ = tones.Set(id, byID[id])
		}
	}
	e.AttrAvailableTones = entity.Set[any](tones)

	sf := siren.FeatureTurnOn | siren.FeatureTurnOff | siren.FeatureVolumeSet
	if tones.Len() > 0 {
		sf |= siren.FeatureTones
	}
	e.Attr.SupportedFeatures = &sf
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	return e
}

func (e *zwaveSiren) Available() bool { return e.available() }

func (e *zwaveSiren) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveSiren) IsOn() *bool {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	on := valueToFloat(pv.Value) != 0
	if b, ok := pv.Value.(bool); ok {
		on = b
	}
	return &on
}

func (e *zwaveSiren) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var toneID any = soundSwitchToneDefault
	var opts map[string]any
	if params != nil {
		if v, ok := params.Get(siren.AttrTone); ok && v != nil {
			switch tv := v.(type) {
			case int64:
				toneID = int(tv)
			case float64:
				toneID = int(tv)
			case string:
				if id, err := strconv.Atoi(tv); err == nil {
					toneID = id
				}
			}
		}
		if vol, ok := params.Get(siren.AttrVolumeLevel); ok && vol != nil {
			if vf, ok := toFloat64(vol); ok {
				opts = map[string]any{"volume": int(math.Round(vf * 100))}
			}
		}
	}
	return e.setValue(ctx, e.primaryValue(), toneID, opts)
}

func (e *zwaveSiren) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return e.setValue(ctx, e.primaryValue(), soundSwitchToneOff, nil)
}

func valueToFloat(v any) float64 {
	f, _ := toFloat64(v)
	return f
}
