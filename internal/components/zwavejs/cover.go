package zwavejs

import (
	"context"
	"math"
	"strings"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	barrierStateClosed  = 0
	barrierStateClosing = 252
	barrierStateStopped = 253
	barrierStateOpening = 254
	barrierStateOpen    = 255

	slatStateClosed1 = 0
	slatStateOpen    = 50
	slatStateClosed2 = 99
)

var (
	windowCoveringHorizontalPosKeys = map[int]struct{}{
		0: {}, 1: {}, 2: {}, 3: {}, 4: {}, 5: {}, 6: {}, 7: {}, 8: {}, 9: {},
	}
	windowCoveringNoPosKeys = map[int]struct{}{
		0: {}, 2: {}, 4: {}, 6: {}, 8: {}, 10: {}, 12: {}, 14: {}, 16: {}, 18: {}, 20: {}, 22: {},
	}
	windowCoveringPositionKeys = map[int]struct{}{
		0: {}, 1: {}, 2: {}, 3: {}, 4: {}, 5: {}, 6: {}, 7: {}, 8: {}, 9: {},
		10: {}, 11: {}, 12: {}, 13: {}, 14: {}, 15: {}, 16: {}, 17: {}, 18: {}, 19: {},
	}
	windowCoveringTiltKeys = []int{20, 21, 22, 23}
)

func buildCoverEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch {
	case info.PlatformHint == "window_covering":
		return []entity.Entity{newZWaveWindowCovering(rt, info)}
	case info.PlatformHint == "motorized_barrier":
		return []entity.Entity{newZWaveMotorizedBarrier(rt, info)}
	case strings.HasSuffix(info.PlatformHint, "tilt"):
		return []entity.Entity{newZWaveTiltCover(rt, info)}
	default:
		return []entity.Entity{newZWaveMultilevelSwitchCover(rt, info)}
	}
}

// zwaveCoverBase holds shared position & tilt logic for multilevel, tilt, and window-covering covers.
type zwaveCoverBase struct {
	cover.Entity
	zwaveBase

	currentPosValue *client.Value
	targetPosValue  *client.Value
	stopPosValue    *client.Value
	movingDisabled  bool

	currentTiltValue *client.Value
	targetTiltValue  *client.Value
	stopTiltValue    *client.Value

	// Window Covering overrides for tilt bounds.
	useSlatTiltBounds bool
}

func (c *zwaveCoverBase) setPositionValues(current, target, stop *client.Value) {
	var sf int64
	if c.Attr.SupportedFeatures != nil {
		sf = *c.Attr.SupportedFeatures
	}
	sf |= cover.FeatureOpen | cover.FeatureClose | cover.FeatureSetPosition
	c.currentPosValue = current
	if target != nil {
		c.targetPosValue = target
	} else {
		c.targetPosValue = c.getZWaveValue(client.StringKey("targetValue"), nil, nil, current.PropertyKey, true, false)
	}
	if stop != nil {
		c.stopPosValue = stop
		sf |= cover.FeatureStop
	}
	c.Attr.SupportedFeatures = &sf
}

func (c *zwaveCoverBase) setTiltValues(current, target, stop *client.Value) {
	var sf int64
	if c.Attr.SupportedFeatures != nil {
		sf = *c.Attr.SupportedFeatures
	}
	sf |= cover.FeatureOpenTilt | cover.FeatureCloseTilt | cover.FeatureSetTiltPosition
	c.currentTiltValue = current
	if target != nil {
		c.targetTiltValue = target
	} else {
		c.targetTiltValue = c.getZWaveValue(client.StringKey("targetValue"), nil, nil, current.PropertyKey, true, false)
	}
	if stop != nil {
		c.stopTiltValue = stop
		sf |= cover.FeatureStopTilt
	}
	c.Attr.SupportedFeatures = &sf
}

func (c *zwaveCoverBase) fullyOpenPos() int {
	if pv := c.primaryValue(); pv != nil && pv.Metadata.Max != nil {
		return int(*pv.Metadata.Max)
	}
	return 99
}

func (c *zwaveCoverBase) fullyClosedPos() int {
	if pv := c.primaryValue(); pv != nil && pv.Metadata.Min != nil {
		return int(*pv.Metadata.Min)
	}
	return 0
}

func (c *zwaveCoverBase) posRange() int {
	r := c.fullyOpenPos() - c.fullyClosedPos()
	if r <= 0 {
		return 99
	}
	return r
}

func (c *zwaveCoverBase) percentToZWavePos(pct int) int {
	f := math.Max(0, math.Min(1, float64(pct)/100.0))
	return int(math.Round(f*float64(c.posRange()))) + c.fullyClosedPos()
}

func (c *zwaveCoverBase) zwaveToPercentPos(val int) int64 {
	return int64(math.Round((float64(val-c.fullyClosedPos()) / float64(c.posRange())) * 100.0))
}

func (c *zwaveCoverBase) fullyOpenTilt() int {
	if c.useSlatTiltBounds {
		return slatStateOpen
	}
	return c.fullyOpenPos()
}

func (c *zwaveCoverBase) fullyClosedTilt() int {
	if c.useSlatTiltBounds {
		return slatStateClosed1
	}
	return c.fullyClosedPos()
}

func (c *zwaveCoverBase) tiltRange() int {
	if c.useSlatTiltBounds {
		return slatStateClosed2 - slatStateClosed1
	}
	return c.posRange()
}

func (c *zwaveCoverBase) percentToZWaveTilt(pct int) int {
	f := math.Max(0, math.Min(1, float64(pct)/100.0))
	return int(math.Round(f*float64(c.tiltRange()))) + c.fullyClosedTilt()
}

func (c *zwaveCoverBase) zwaveToPercentTilt(val int) int64 {
	return int64(math.Round((float64(val-c.fullyClosedTilt()) / float64(c.tiltRange())) * 100.0))
}

func (c *zwaveCoverBase) Available() bool { return c.available() }

func (c *zwaveCoverBase) IsClosed() *bool {
	cur := c.freshValue(c.currentPosValue)
	if cur == nil || cur.Value == nil {
		return nil
	}
	v, ok := toInt(cur.Value)
	if !ok {
		return nil
	}
	closed := v == c.fullyClosedPos()
	return &closed
}

func (c *zwaveCoverBase) CurrentCoverPosition() any {
	cur := c.freshValue(c.currentPosValue)
	if cur == nil || cur.Value == nil {
		return nil
	}
	v, ok := toInt(cur.Value)
	if !ok {
		return nil
	}
	return c.zwaveToPercentPos(v)
}

func (c *zwaveCoverBase) CurrentCoverTiltPosition() any {
	cur := c.freshValue(c.currentTiltValue)
	if cur == nil || cur.Value == nil {
		return nil
	}
	v, ok := toInt(cur.Value)
	if !ok {
		return nil
	}
	return c.zwaveToPercentTilt(v)
}

func (c *zwaveCoverBase) clearMovingIfReached() {
	var moving bool
	c.Mutate(func() {
		moving = (c.AttrIsOpening != nil && *c.AttrIsOpening) || (c.AttrIsClosing != nil && *c.AttrIsClosing)
	})
	if !moving {
		return
	}
	cur := c.freshValue(c.currentPosValue)
	tgt := c.freshValue(c.targetPosValue)
	if cur == nil || cur.Value == nil || tgt == nil || tgt.Value == nil {
		return
	}
	cv, ok1 := toInt(cur.Value)
	tv, ok2 := toInt(tgt.Value)
	if ok1 && ok2 && cv == tv {
		c.Mutate(func() {
			f := false
			c.AttrIsOpening = &f
			c.AttrIsClosing = &f
		})
	}
}

func (c *zwaveCoverBase) setPosAndUpdateMoving(ctx context.Context, self entity.Entity, targetPos int) error {
	if c.targetPosValue == nil {
		return nil
	}
	res, err := c.setValueResult(ctx, c.targetPosValue, targetPos, nil)
	if err != nil {
		return err
	}
	if c.movingDisabled || res == nil ||
		(res.Status != client.SetValueStatusWorking && res.Status != client.SetValueStatusSuccessUnsupervised) {
		return nil
	}
	cur := c.freshValue(c.currentPosValue)
	if cur == nil || cur.Value == nil {
		return nil
	}
	cv, ok := toInt(cur.Value)
	if !ok {
		return nil
	}
	if targetPos == cv {
		return nil
	}
	c.Mutate(func() {
		t, f := true, false
		if targetPos > cv {
			c.AttrIsOpening = &t
			c.AttrIsClosing = &f
		} else {
			c.AttrIsOpening = &f
			c.AttrIsClosing = &t
		}
	})
	entity.WriteState(self)
	return nil
}

func (c *zwaveCoverBase) SetCoverTiltPosition(ctx context.Context, params *pyval.Dict) error {
	if c.targetTiltValue == nil || params == nil {
		return nil
	}
	pos, ok := extractIntParam(params, cover.AttrTiltPosition)
	if !ok {
		return nil
	}
	return c.setValue(ctx, c.targetTiltValue, c.percentToZWaveTilt(pos), nil)
}

func (c *zwaveCoverBase) OpenCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	if c.targetTiltValue == nil {
		return nil
	}
	return c.setValue(ctx, c.targetTiltValue, c.fullyOpenTilt(), nil)
}

func (c *zwaveCoverBase) CloseCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	if c.targetTiltValue == nil {
		return nil
	}
	return c.setValue(ctx, c.targetTiltValue, c.fullyClosedTilt(), nil)
}

func (c *zwaveCoverBase) StopCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	if c.stopTiltValue == nil {
		return nil
	}
	return c.setValue(ctx, c.stopTiltValue, false, nil)
}

// zwaveMultilevelSwitchCover handles Multilevel Switch CC covers (and tilt covers).
type zwaveMultilevelSwitchCover struct {
	zwaveCoverBase
}

func newZWaveMultilevelSwitchCover(rt *EntryRuntime, info *DiscoveryInfo) *zwaveMultilevelSwitchCover {
	e := &zwaveMultilevelSwitchCover{}
	e.initMultilevelCover(rt, info)
	return e
}

func (e *zwaveMultilevelSwitchCover) initMultilevelCover(rt *EntryRuntime, info *DiscoveryInfo) {
	e.initBase(&e.Base, rt, info)
	stopVal := e.getZWaveValue(client.StringKey("Open"), nil, nil, nil, false, false)
	if stopVal == nil {
		stopVal = e.getZWaveValue(client.StringKey("Up"), nil, nil, nil, false, false)
	}
	if stopVal == nil {
		stopVal = e.getZWaveValue(client.StringKey("On"), nil, nil, nil, false, false)
	}
	e.setPositionValues(info.PrimaryValue, nil, stopVal)

	if info.PrimaryValue.CommandClass == client.CCSwitchMultilevel && info.PrimaryValue.CCVersion < 4 {
		e.movingDisabled = true
	}

	dc := "window"
	switch {
	case strings.HasPrefix(info.PlatformHint, "shutter"):
		dc = "shutter"
	case strings.HasPrefix(info.PlatformHint, "blind"):
		dc = "blind"
	case strings.HasPrefix(info.PlatformHint, "gate"):
		dc = "gate"
	case strings.HasPrefix(info.PlatformHint, "shade"):
		dc = "shade"
	}
	e.Attr.DeviceClass = entity.Str(dc)
	e.onValueUpdate = e.clearMovingIfReached
}

func (e *zwaveMultilevelSwitchCover) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveMultilevelSwitchCover) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return e.setPosAndUpdateMoving(ctx, e, e.fullyOpenPos())
}

func (e *zwaveMultilevelSwitchCover) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return e.setPosAndUpdateMoving(ctx, e, e.fullyClosedPos())
}

func (e *zwaveMultilevelSwitchCover) SetCoverPosition(ctx context.Context, params *pyval.Dict) error {
	pos, ok := extractIntParam(params, cover.AttrPosition)
	if !ok {
		return nil
	}
	return e.setPosAndUpdateMoving(ctx, e, e.percentToZWavePos(pos))
}

func (e *zwaveMultilevelSwitchCover) StopCover(ctx context.Context, _ *pyval.Dict) error {
	if e.stopPosValue == nil {
		return nil
	}
	res, err := e.setValueResult(ctx, e.stopPosValue, false, nil)
	if err != nil {
		return err
	}
	if res != nil && (res.Status == client.SetValueStatusSuccess || res.Status == client.SetValueStatusSuccessUnsupervised) {
		e.Mutate(func() {
			f := false
			e.AttrIsOpening = &f
			e.AttrIsClosing = &f
		})
		entity.WriteState(e)
	}
	return nil
}

func newZWaveTiltCover(rt *EntryRuntime, info *DiscoveryInfo) *zwaveMultilevelSwitchCover {
	e := newZWaveMultilevelSwitchCover(rt, info)
	if td, ok := info.PlatformData.(CoverTiltData); ok && td.CurrentTiltValue != nil {
		e.setTiltValues(td.CurrentTiltValue, td.TargetTiltValue, nil)
	} else if td, ok := info.PlatformData.(*CoverTiltData); ok && td != nil && td.CurrentTiltValue != nil {
		e.setTiltValues(td.CurrentTiltValue, td.TargetTiltValue, nil)
	}
	return e
}

// zwaveWindowCovering handles Window Covering CC covers.
type zwaveWindowCovering struct {
	zwaveCoverBase
	upValue   *client.Value
	downValue *client.Value
}

func newZWaveWindowCovering(rt *EntryRuntime, info *DiscoveryInfo) *zwaveWindowCovering {
	e := &zwaveWindowCovering{}
	e.initBase(&e.Base, rt, info)
	e.useSlatTiltBounds = true

	e.upValue = e.getZWaveValue(client.StringKey("levelChangeUp"), nil, nil, info.PrimaryValue.PropertyKey, false, false)
	e.downValue = e.getZWaveValue(client.StringKey("levelChangeDown"), nil, nil, info.PrimaryValue.PropertyKey, false, false)

	var posVal, tiltVal *client.Value
	if pk := info.PrimaryValue.PropertyKey; pk != nil && pk.IsInt {
		if _, isPos := windowCoveringPositionKeys[pk.Int]; isPos {
			posVal = info.PrimaryValue
			for _, tk := range windowCoveringTiltKeys {
				tkv := client.IntKey(tk)
				if v := e.getZWaveValue(client.StringKey("currentValue"), nil, nil, &tkv, true, false); v != nil {
					tiltVal = v
					break
				}
			}
		} else {
			tiltVal = info.PrimaryValue
		}
	} else {
		tiltVal = info.PrimaryValue
	}

	if posVal != nil {
		stopVal := e.getZWaveValue(client.StringKey("levelChangeUp"), nil, nil, posVal.PropertyKey, false, false)
		e.setPositionValues(posVal, nil, stopVal)
		if posVal.PropertyKey != nil && posVal.PropertyKey.IsInt {
			if _, noPos := windowCoveringNoPosKeys[posVal.PropertyKey.Int]; noPos && e.Attr.SupportedFeatures != nil {
				sf := *e.Attr.SupportedFeatures &^ cover.FeatureSetPosition
				e.Attr.SupportedFeatures = &sf
			}
		}
	}
	if tiltVal != nil {
		stopVal := e.getZWaveValue(client.StringKey("levelChangeUp"), nil, nil, tiltVal.PropertyKey, false, false)
		e.setTiltValues(tiltVal, nil, stopVal)
		if tiltVal.PropertyKey != nil && tiltVal.PropertyKey.IsInt {
			if _, noPos := windowCoveringNoPosKeys[tiltVal.PropertyKey.Int]; noPos && e.Attr.SupportedFeatures != nil {
				sf := *e.Attr.SupportedFeatures &^ cover.FeatureSetTiltPosition
				e.Attr.SupportedFeatures = &sf
			}
		}
	}

	var addInfo []string
	for _, v := range []*client.Value{e.currentPosValue, e.currentTiltValue} {
		if v != nil && v.PropertyKeyName != "" {
			addInfo = append(addInfo, strings.TrimSuffix(v.PropertyKeyName, " (no position)"))
		}
	}
	e.Attr.Name = entity.Str(e.generateName(nameOpts{additionalInfo: addInfo}))

	dc := "shade"
	if tiltVal != nil {
		dc = "blind"
	} else if posVal != nil && posVal.PropertyKey != nil && posVal.PropertyKey.IsInt {
		if _, horiz := windowCoveringHorizontalPosKeys[posVal.PropertyKey.Int]; horiz {
			dc = "curtain"
		}
	}
	e.Attr.DeviceClass = entity.Str(dc)
	e.onValueUpdate = e.clearMovingIfReached
	return e
}

func (e *zwaveWindowCovering) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveWindowCovering) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	if e.upValue == nil {
		return nil
	}
	cur := e.freshValue(e.currentPosValue)
	tgt := e.freshValue(e.targetPosValue)
	alreadyOpen := false
	if cur != nil && cur.Value != nil && tgt != nil && tgt.Value != nil {
		cv, ok1 := toInt(cur.Value)
		tv, ok2 := toInt(tgt.Value)
		alreadyOpen = ok1 && ok2 && cv == tv && cv == e.fullyOpenPos()
	}
	res, err := e.setValueResult(ctx, e.upValue, true, nil)
	if err != nil {
		return err
	}
	if res != nil && res.Status.Success() && e.Attr.SupportedFeatures != nil && *e.Attr.SupportedFeatures&cover.FeatureSetPosition != 0 && !alreadyOpen {
		e.Mutate(func() {
			t, f := true, false
			e.AttrIsOpening = &t
			e.AttrIsClosing = &f
		})
		entity.WriteState(e)
	}
	return nil
}

func (e *zwaveWindowCovering) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	if e.downValue == nil {
		return nil
	}
	cur := e.freshValue(e.currentPosValue)
	tgt := e.freshValue(e.targetPosValue)
	alreadyClosed := false
	if cur != nil && cur.Value != nil && tgt != nil && tgt.Value != nil {
		cv, ok1 := toInt(cur.Value)
		tv, ok2 := toInt(tgt.Value)
		alreadyClosed = ok1 && ok2 && cv == tv && cv == e.fullyClosedPos()
	}
	res, err := e.setValueResult(ctx, e.downValue, true, nil)
	if err != nil {
		return err
	}
	if res != nil && res.Status.Success() && e.Attr.SupportedFeatures != nil && *e.Attr.SupportedFeatures&cover.FeatureSetPosition != 0 && !alreadyClosed {
		e.Mutate(func() {
			t, f := true, false
			e.AttrIsOpening = &f
			e.AttrIsClosing = &t
		})
		entity.WriteState(e)
	}
	return nil
}

func (e *zwaveWindowCovering) SetCoverPosition(ctx context.Context, params *pyval.Dict) error {
	pos, ok := extractIntParam(params, cover.AttrPosition)
	if !ok {
		return nil
	}
	return e.setPosAndUpdateMoving(ctx, e, e.percentToZWavePos(pos))
}

func (e *zwaveWindowCovering) StopCover(ctx context.Context, _ *pyval.Dict) error {
	if e.upValue == nil {
		return nil
	}
	res, err := e.setValueResult(ctx, e.upValue, false, nil)
	if err != nil {
		return err
	}
	if res != nil && (res.Status == client.SetValueStatusSuccess || res.Status == client.SetValueStatusSuccessUnsupervised) {
		e.Mutate(func() {
			f := false
			e.AttrIsOpening = &f
			e.AttrIsClosing = &f
		})
		entity.WriteState(e)
	}
	return nil
}

// zwaveMotorizedBarrier handles Barrier Operator CC garage doors.
type zwaveMotorizedBarrier struct {
	cover.Entity
	zwaveBase
	targetState *client.Value
}

func newZWaveMotorizedBarrier(rt *EntryRuntime, info *DiscoveryInfo) *zwaveMotorizedBarrier {
	e := &zwaveMotorizedBarrier{}
	e.initBase(&e.Base, rt, info)
	sf := cover.FeatureOpen | cover.FeatureClose
	e.Attr.SupportedFeatures = &sf
	e.Attr.DeviceClass = entity.Str("garage")
	e.targetState = e.getZWaveValue(client.StringKey("targetState"), nil, nil, nil, false, false)
	return e
}

func (e *zwaveMotorizedBarrier) Available() bool { return e.available() }

func (e *zwaveMotorizedBarrier) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveMotorizedBarrier) IsOpening() *bool {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	res := v == barrierStateOpening
	return &res
}

func (e *zwaveMotorizedBarrier) IsClosing() *bool {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	res := v == barrierStateClosing
	return &res
}

func (e *zwaveMotorizedBarrier) IsClosed() *bool {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok || v == barrierStateStopped {
		return nil
	}
	res := v == barrierStateClosed
	return &res
}

func (e *zwaveMotorizedBarrier) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return e.setValue(ctx, e.targetState, barrierStateOpen, nil)
}

func (e *zwaveMotorizedBarrier) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return e.setValue(ctx, e.targetState, barrierStateClosed, nil)
}
