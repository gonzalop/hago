package homekitcontroller

import (
	"context"
	"fmt"
	"math"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func seedInitVals(aid int, chars ...*Characteristic) map[CharID]any {
	vals := make(map[CharID]any, len(chars))
	for _, ch := range chars {
		if ch != nil && ch.Value != nil {
			vals[CharID{AID: aid, IID: ch.IID}] = ch.Value
		}
	}
	return vals
}

func writeIfAttached(e entity.Entity) {
	b := e.EntityBase()
	if b.Hass() != nil && b.EntityID() != "" {
		entity.WriteState(e)
	}
}

func ensureExtraAttrs(opt *entity.Opt[*pyval.Dict]) *pyval.Dict {
	d, ok := opt.Get()
	if !ok || d == nil {
		d = pyval.NewDict()
		*opt = entity.Set(d)
	}
	return d
}

// --- Light (Lightbulb) ---

type hkLight struct {
	light.Entity
	dev *hkDevice

	on         *CharID
	brightness *CharID
	colorTemp  *CharID
	hue        *CharID
	saturation *CharID

	hueVal, satVal float64
	hasHue, hasSat bool

	watch, poll []CharID
}

func newHKLight(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo) *hkLight {
	e := &hkLight{dev: d}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)

	on := svc.findChar(CharOn)
	bri := svc.findChar(CharBrightness)
	ct := svc.findChar(CharColorTemperature)
	hue := svc.findChar(CharHue)
	sat := svc.findChar(CharSaturation)

	if on != nil {
		e.on = &CharID{AID: acc.AID, IID: on.IID}
	}
	if bri != nil {
		e.brightness = &CharID{AID: acc.AID, IID: bri.IID}
	}
	if ct != nil {
		e.colorTemp = &CharID{AID: acc.AID, IID: ct.IID}
		if ct.MinValue != nil && *ct.MinValue > 0 {
			if k, err := color.MiredToKelvin(*ct.MinValue); err == nil {
				e.AttrMaxColorTempKelvin = new(int64(k))
			}
		}
		if ct.MaxValue != nil && *ct.MaxValue > 0 {
			if k, err := color.MiredToKelvin(*ct.MaxValue); err == nil {
				e.AttrMinColorTempKelvin = new(int64(k))
			}
		}
	}
	if hue != nil {
		e.hue = &CharID{AID: acc.AID, IID: hue.IID}
	}
	if sat != nil {
		e.saturation = &CharID{AID: acc.AID, IID: sat.IID}
	}

	// Match HA's HomeKitLight supported_color_modes and color_mode precedence.
	switch {
	case e.hue != nil || e.saturation != nil:
		e.AttrSupportedColorModes = []string{light.ColorModeHS, light.ColorModeColorTemp}
		e.AttrColorMode = new(light.ColorModeHS)
	case e.colorTemp != nil:
		e.AttrSupportedColorModes = []string{light.ColorModeColorTemp}
		e.AttrColorMode = new(light.ColorModeColorTemp)
	case e.brightness != nil:
		e.AttrSupportedColorModes = []string{light.ColorModeBrightness}
		e.AttrColorMode = new(light.ColorModeBrightness)
	default:
		e.AttrSupportedColorModes = []string{light.ColorModeOnOff}
		e.AttrColorMode = new(light.ColorModeOnOff)
	}

	e.watch, e.poll = collectPerms(acc.AID, on, bri, ct, hue, sat)
	e.applyValuesLocked(seedInitVals(acc.AID, on, bri, ct, hue, sat))
	return e
}

func (e *hkLight) platform() string   { return light.Domain }
func (e *hkLight) watchIDs() []CharID { return e.watch }
func (e *hkLight) pollIDs() []CharID  { return e.poll }

func (e *hkLight) setAvailable(avail bool) {
	e.Mutate(func() { e.Attr.Available = entity.Set(avail) })
	writeIfAttached(e)
}

func (e *hkLight) applyValues(vals map[CharID]any) {
	changed := false
	e.Mutate(func() { changed = e.applyValuesLocked(vals) })
	if changed {
		writeIfAttached(e)
	}
}

func (e *hkLight) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	if e.on != nil {
		if v, ok := vals[*e.on]; ok {
			if b, ok := toBool(v); ok {
				e.AttrIsOn = new(b)
				changed = true
			}
		}
	}
	if e.brightness != nil {
		if v, ok := vals[*e.brightness]; ok {
			if f, ok := toFloat64(v); ok {
				// Match HA's `brightness * 255 / 100` (rounded to int64).
				e.AttrBrightness = new(int64(math.Round(f * 255.0 / 100.0)))
				changed = true
			}
		}
	}
	if e.hue != nil {
		if v, ok := vals[*e.hue]; ok {
			if f, ok := toFloat64(v); ok {
				e.hueVal = f
				e.hasHue = true
				changed = true
			}
		}
	}
	if e.saturation != nil {
		if v, ok := vals[*e.saturation]; ok {
			if f, ok := toFloat64(v); ok {
				e.satVal = f
				e.hasSat = true
				changed = true
			}
		}
	}
	if e.hasHue && e.hasSat {
		e.AttrHSColor = &[2]float64{e.hueVal, e.satVal}
	}
	if e.colorTemp != nil {
		if v, ok := vals[*e.colorTemp]; ok {
			if f, ok := toFloat64(v); ok && f > 0 {
				if k, err := color.MiredToKelvin(f); err == nil {
					e.AttrColorTempKelvin = new(int64(k))
					changed = true
				}
			}
		}
	}
	return changed
}

func (e *hkLight) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var writes []CharValue
	if params != nil {
		if raw, ok := params.GetStr(light.AttrBrightness); ok && raw != nil && e.brightness != nil {
			if b, ok := toFloat64(raw); ok {
				pct := max(1, int(b*100.0/255.0))
				writes = append(writes, CharValue{AID: e.brightness.AID, IID: e.brightness.IID, Value: pct})
			}
		}
		hsRaw, hasHS := params.GetStr(light.AttrHSColor)
		hasHS = hasHS && hsRaw != nil
		if raw, ok := params.GetStr(light.AttrColorTempKelvin); ok && raw != nil {
			if k, ok := toFloat64(raw); ok && k > 0 {
				if e.colorTemp != nil {
					if mired, err := color.KelvinToMired(k); err == nil {
						writes = append(writes, CharValue{AID: e.colorTemp.AID, IID: e.colorTemp.IID, Value: mired})
					}
				} else if !hasHS && e.hue != nil && e.saturation != nil {
					hs := color.TemperatureToHS(k)
					writes = append(writes,
						CharValue{AID: e.hue.AID, IID: e.hue.IID, Value: hs[0]},
						CharValue{AID: e.saturation.AID, IID: e.saturation.IID, Value: hs[1]},
					)
				}
			}
		}
		if hasHS && e.hue != nil && e.saturation != nil {
			if h, s, ok := extractHS(hsRaw); ok {
				writes = append(writes,
					CharValue{AID: e.hue.AID, IID: e.hue.IID, Value: h},
					CharValue{AID: e.saturation.AID, IID: e.saturation.IID, Value: s},
				)
			}
		}
	}
	if e.on != nil {
		writes = append(writes, CharValue{AID: e.on.AID, IID: e.on.IID, Value: true})
	}
	if len(writes) == 0 {
		return nil
	}
	return e.dev.putCharacteristics(ctx, writes)
}

func (e *hkLight) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if e.on == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.on.AID, IID: e.on.IID, Value: false}})
}

func extractHS(v any) (float64, float64, bool) {
	switch x := v.(type) {
	case [2]float64:
		return x[0], x[1], true
	case *pyval.List:
		if len(x.Items) == 2 {
			h, ok1 := toFloat64(x.Items[0])
			s, ok2 := toFloat64(x.Items[1])
			return h, s, ok1 && ok2
		}
	case pyval.Tuple:
		if len(x) == 2 {
			h, ok1 := toFloat64(x[0])
			s, ok2 := toFloat64(x[1])
			return h, s, ok1 && ok2
		}
	}
	return 0, 0, false
}

// --- Switch (Switch, Outlet, Faucet, Valve) ---

type hkSwitch struct {
	switchcomp.Entity
	dev *hkDevice

	onChar            *CharID
	outletInUse       *CharID
	inUse             *CharID
	isConfigured      *CharID
	remainingDuration *CharID

	watch, poll []CharID
}

func newHKSwitch(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo, svcType string) *hkSwitch {
	e := &hkSwitch{dev: d}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)

	var chars []*Characteristic
	switch svcType {
	case SvcFaucet:
		if ch := svc.findChar(CharActive); ch != nil {
			e.onChar = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
	case SvcValve:
		if ch := svc.findChar(CharActive); ch != nil {
			e.onChar = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
		if ch := svc.findChar(CharInUse); ch != nil {
			e.inUse = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
		if ch := svc.findChar(CharIsConfigured); ch != nil {
			e.isConfigured = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
		if ch := svc.findChar(CharRemainingDuration); ch != nil {
			e.remainingDuration = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
	default: // SvcSwitch, SvcOutlet
		if ch := svc.findChar(CharOn); ch != nil {
			e.onChar = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
		if ch := svc.findChar(CharOutletInUse); ch != nil {
			e.outletInUse = &CharID{AID: acc.AID, IID: ch.IID}
			chars = append(chars, ch)
		}
	}

	e.watch, e.poll = collectPerms(acc.AID, chars...)
	e.applyValuesLocked(seedInitVals(acc.AID, chars...))
	return e
}

func (e *hkSwitch) platform() string   { return switchcomp.Domain }
func (e *hkSwitch) watchIDs() []CharID { return e.watch }
func (e *hkSwitch) pollIDs() []CharID  { return e.poll }

func (e *hkSwitch) setAvailable(avail bool) {
	e.Mutate(func() { e.Attr.Available = entity.Set(avail) })
	writeIfAttached(e)
}

func (e *hkSwitch) applyValues(vals map[CharID]any) {
	changed := false
	e.Mutate(func() { changed = e.applyValuesLocked(vals) })
	if changed {
		writeIfAttached(e)
	}
}

func (e *hkSwitch) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	if e.onChar != nil {
		if v, ok := vals[*e.onChar]; ok {
			if b, ok := toBool(v); ok {
				e.AttrIsOn = new(b)
				changed = true
			}
		}
	}
	if e.outletInUse != nil {
		if v, ok := vals[*e.outletInUse]; ok {
			if b, ok := toBool(v); ok {
				_ = ensureExtraAttrs(&e.Attr.ExtraStateAttributes).Set("outlet_in_use", b)
				changed = true
			}
		}
	}
	if e.inUse != nil {
		if v, ok := vals[*e.inUse]; ok {
			if n, ok := toInt(v); ok {
				_ = ensureExtraAttrs(&e.Attr.ExtraStateAttributes).Set("in_use", n == 1)
				changed = true
			}
		}
	}
	if e.isConfigured != nil {
		if v, ok := vals[*e.isConfigured]; ok {
			if n, ok := toInt(v); ok {
				_ = ensureExtraAttrs(&e.Attr.ExtraStateAttributes).Set("is_configured", n == 1)
				changed = true
			}
		}
	}
	if e.remainingDuration != nil {
		if v, ok := vals[*e.remainingDuration]; ok {
			if n, ok := toInt(v); ok {
				_ = ensureExtraAttrs(&e.Attr.ExtraStateAttributes).Set("remaining_duration", int64(n))
				changed = true
			}
		}
	}
	return changed
}

func (e *hkSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if e.onChar == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.onChar.AID, IID: e.onChar.IID, Value: true}})
}

func (e *hkSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if e.onChar == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.onChar.AID, IID: e.onChar.IID, Value: false}})
}

// --- Lock (LockMechanism) ---

type hkLock struct {
	lock.Entity
	dev *hkDevice

	curState     *CharID
	tgtState     *CharID
	batteryLevel *CharID

	hasCur, hasTgt bool
	curVal, tgtVal int

	watch, poll []CharID
}

func newHKLock(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo) *hkLock {
	e := &hkLock{dev: d}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)

	cur := svc.findChar(CharLockCurrentState)
	tgt := svc.findChar(CharLockTargetState)
	batt := svc.findChar(CharBatteryLevel)

	if cur != nil {
		e.curState = &CharID{AID: acc.AID, IID: cur.IID}
	}
	if tgt != nil {
		e.tgtState = &CharID{AID: acc.AID, IID: tgt.IID}
	}
	if batt != nil {
		e.batteryLevel = &CharID{AID: acc.AID, IID: batt.IID}
	}

	e.watch, e.poll = collectPerms(acc.AID, cur, tgt, batt)
	e.applyValuesLocked(seedInitVals(acc.AID, cur, tgt, batt))
	return e
}

func (e *hkLock) platform() string   { return lock.Domain }
func (e *hkLock) watchIDs() []CharID { return e.watch }
func (e *hkLock) pollIDs() []CharID  { return e.poll }

func (e *hkLock) setAvailable(avail bool) {
	e.Mutate(func() { e.Attr.Available = entity.Set(avail) })
	writeIfAttached(e)
}

func (e *hkLock) applyValues(vals map[CharID]any) {
	changed := false
	e.Mutate(func() { changed = e.applyValuesLocked(vals) })
	if changed {
		writeIfAttached(e)
	}
}

func (e *hkLock) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	if e.curState != nil {
		if v, ok := vals[*e.curState]; ok {
			if n, ok := toInt(v); ok {
				e.curVal = n
				e.hasCur = true
				changed = true
			}
		}
	}
	if e.tgtState != nil {
		if v, ok := vals[*e.tgtState]; ok {
			if n, ok := toInt(v); ok {
				e.tgtVal = n
				e.hasTgt = true
				changed = true
			}
		}
	}
	if e.batteryLevel != nil {
		if v, ok := vals[*e.batteryLevel]; ok {
			if n, ok := toInt(v); ok {
				if n != 0 {
					_ = ensureExtraAttrs(&e.Attr.ExtraStateAttributes).Set("battery_level", int64(n))
					changed = true
				} else if _, had := e.Attr.ExtraStateAttributes.Get(); had {
					e.Attr.ExtraStateAttributes = entity.Opt[*pyval.Dict]{}
					changed = true
				}
			}
		}
	}
	if changed {
		e.derive()
	}
	return changed
}

func (e *hkLock) derive() {
	if !e.hasCur {
		return
	}
	// HAP LockCurrentState: 0=unsecured, 1=secured, 2=jammed, 3=unknown.
	switch e.curVal {
	case 0:
		e.AttrIsLocked = new(false)
		e.AttrIsJammed = new(false)
	case 1:
		e.AttrIsLocked = new(true)
		e.AttrIsJammed = new(false)
	case 2:
		e.AttrIsLocked = new(false)
		e.AttrIsJammed = new(true)
	default:
		e.AttrIsLocked = nil
		e.AttrIsJammed = new(false)
	}
	locking := e.hasTgt && e.curVal == 0 && e.tgtVal == 1
	unlocking := e.hasTgt && e.curVal == 1 && e.tgtVal == 0
	e.AttrIsLocking = new(locking)
	e.AttrIsUnlocking = new(unlocking)
}

func (e *hkLock) Lock(ctx context.Context, _ *pyval.Dict) error {
	if e.tgtState == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtState.AID, IID: e.tgtState.IID, Value: 1}})
}

func (e *hkLock) Unlock(ctx context.Context, _ *pyval.Dict) error {
	if e.tgtState == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtState.AID, IID: e.tgtState.IID, Value: 0}})
}

// --- Cover (GarageDoorOpener, WindowCovering, Window) ---

type hkGarageDoorCover struct {
	cover.Entity
	dev *hkDevice

	curDoor     *CharID
	tgtDoor     *CharID
	obstruction *CharID

	watch, poll []CharID
}

func newHKGarageDoorCover(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo) *hkGarageDoorCover {
	e := &hkGarageDoorCover{dev: d}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceClass = optStrPtr("garage")
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.Attr.SupportedFeatures = new(cover.FeatureOpen | cover.FeatureClose)
	e.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf("obstruction-detected", false))

	cur := svc.findChar(CharCurrentDoorState)
	tgt := svc.findChar(CharTargetDoorState)
	obs := svc.findChar(CharObstructionDetected)

	if cur != nil {
		e.curDoor = &CharID{AID: acc.AID, IID: cur.IID}
	}
	if tgt != nil {
		e.tgtDoor = &CharID{AID: acc.AID, IID: tgt.IID}
	}
	if obs != nil {
		e.obstruction = &CharID{AID: acc.AID, IID: obs.IID}
	}

	e.watch, e.poll = collectPerms(acc.AID, cur, tgt, obs)
	e.applyValuesLocked(seedInitVals(acc.AID, cur, tgt, obs))
	return e
}

func (e *hkGarageDoorCover) platform() string   { return cover.Domain }
func (e *hkGarageDoorCover) watchIDs() []CharID { return e.watch }
func (e *hkGarageDoorCover) pollIDs() []CharID  { return e.poll }

func (e *hkGarageDoorCover) setAvailable(avail bool) {
	e.Mutate(func() { e.Attr.Available = entity.Set(avail) })
	writeIfAttached(e)
}

func (e *hkGarageDoorCover) applyValues(vals map[CharID]any) {
	changed := false
	e.Mutate(func() { changed = e.applyValuesLocked(vals) })
	if changed {
		writeIfAttached(e)
	}
}

func (e *hkGarageDoorCover) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	if e.curDoor != nil {
		if v, ok := vals[*e.curDoor]; ok {
			if n, ok := toInt(v); ok {
				// HAP CurrentDoorState: 0=open, 1=closed, 2=opening, 3=closing, 4=stopped.
				e.AttrIsClosed = new(n == 1)
				e.AttrIsOpening = new(n == 2)
				e.AttrIsClosing = new(n == 3)
				changed = true
			}
		}
	}
	if e.obstruction != nil {
		if v, ok := vals[*e.obstruction]; ok {
			if b, ok := toBool(v); ok {
				_ = ensureExtraAttrs(&e.Attr.ExtraStateAttributes).Set("obstruction-detected", b)
				changed = true
			}
		}
	}
	return changed
}

func (e *hkGarageDoorCover) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	if e.tgtDoor == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtDoor.AID, IID: e.tgtDoor.IID, Value: 0}})
}

func (e *hkGarageDoorCover) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	if e.tgtDoor == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtDoor.AID, IID: e.tgtDoor.IID, Value: 1}})
}

type hkWindowCover struct {
	cover.Entity
	dev *hkDevice

	curPos      *CharID
	tgtPos      *CharID
	posState    *CharID
	holdPos     *CharID
	curTilt     *CharID
	tgtTilt     *CharID
	tiltCurMin  *float64
	tiltCurMax  *float64
	tiltTgtMin  *float64
	tiltTgtMax  *float64
	obstruction *CharID

	watch, poll []CharID
}

func newHKWindowCover(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo, deviceClass string) *hkWindowCover {
	e := &hkWindowCover{dev: d}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceClass = optStrPtr(deviceClass)
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)

	curPos := svc.findChar(CharCurrentPosition)
	tgtPos := svc.findChar(CharTargetPosition)
	posState := svc.findChar(CharPositionState)
	holdPos := svc.findChar(CharHoldPosition)
	vTiltCur := svc.findChar(CharCurrentVerticalTilt)
	vTiltTgt := svc.findChar(CharTargetVerticalTilt)
	hTiltCur := svc.findChar(CharCurrentHorizontalTilt)
	hTiltTgt := svc.findChar(CharTargetHorizontalTilt)
	obs := svc.findChar(CharObstructionDetected)

	if curPos != nil {
		e.curPos = &CharID{AID: acc.AID, IID: curPos.IID}
	}
	if tgtPos != nil {
		e.tgtPos = &CharID{AID: acc.AID, IID: tgtPos.IID}
	}
	if posState != nil {
		e.posState = &CharID{AID: acc.AID, IID: posState.IID}
	}
	if holdPos != nil {
		e.holdPos = &CharID{AID: acc.AID, IID: holdPos.IID}
	}
	if vTiltCur != nil {
		e.curTilt = &CharID{AID: acc.AID, IID: vTiltCur.IID}
		e.tiltCurMin, e.tiltCurMax = vTiltCur.MinValue, vTiltCur.MaxValue
		if vTiltTgt != nil {
			e.tgtTilt = &CharID{AID: acc.AID, IID: vTiltTgt.IID}
			e.tiltTgtMin, e.tiltTgtMax = vTiltTgt.MinValue, vTiltTgt.MaxValue
		}
	} else if hTiltCur != nil {
		e.curTilt = &CharID{AID: acc.AID, IID: hTiltCur.IID}
		e.tiltCurMin, e.tiltCurMax = hTiltCur.MinValue, hTiltCur.MaxValue
		if hTiltTgt != nil {
			e.tgtTilt = &CharID{AID: acc.AID, IID: hTiltTgt.IID}
			e.tiltTgtMin, e.tiltTgtMax = hTiltTgt.MinValue, hTiltTgt.MaxValue
		}
	}
	if obs != nil {
		e.obstruction = &CharID{AID: acc.AID, IID: obs.IID}
	}

	feat := cover.FeatureOpen | cover.FeatureClose | cover.FeatureSetPosition
	if e.holdPos != nil {
		feat |= cover.FeatureStop
	}
	if e.curTilt != nil {
		feat |= cover.FeatureOpenTilt | cover.FeatureCloseTilt | cover.FeatureSetTiltPosition
	}
	e.Attr.SupportedFeatures = &feat

	chars := []*Characteristic{curPos, tgtPos, posState, holdPos, vTiltCur, vTiltTgt, hTiltCur, hTiltTgt, obs}
	e.watch, e.poll = collectPerms(acc.AID, chars...)
	e.applyValuesLocked(seedInitVals(acc.AID, chars...))
	return e
}

func (e *hkWindowCover) platform() string   { return cover.Domain }
func (e *hkWindowCover) watchIDs() []CharID { return e.watch }
func (e *hkWindowCover) pollIDs() []CharID  { return e.poll }

func (e *hkWindowCover) setAvailable(avail bool) {
	e.Mutate(func() { e.Attr.Available = entity.Set(avail) })
	writeIfAttached(e)
}

func (e *hkWindowCover) applyValues(vals map[CharID]any) {
	changed := false
	e.Mutate(func() { changed = e.applyValuesLocked(vals) })
	if changed {
		writeIfAttached(e)
	}
}

func (e *hkWindowCover) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	if e.curPos != nil {
		if v, ok := vals[*e.curPos]; ok {
			if n, ok := toInt(v); ok {
				e.AttrCurrentCoverPosition = int64(n)
				e.AttrIsClosed = new(n == 0)
				changed = true
			}
		}
	}
	if e.posState != nil {
		if v, ok := vals[*e.posState]; ok {
			if n, ok := toInt(v); ok {
				// HAP PositionState: 0=closing, 1=opening, 2=stopped.
				e.AttrIsClosing = new(n == 0)
				e.AttrIsOpening = new(n == 1)
				changed = true
			}
		}
	}
	if e.curTilt != nil {
		if v, ok := vals[*e.curTilt]; ok {
			if f, ok := toFloat64(v); ok {
				if pct, ok := hkTiltToPercent(f, e.tiltCurMin, e.tiltCurMax); ok {
					e.AttrCurrentCoverTiltPosition = int64(pct)
					changed = true
				}
			}
		}
	}
	if e.obstruction != nil {
		if v, ok := vals[*e.obstruction]; ok {
			if b, ok := toBool(v); ok {
				if b {
					e.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf("obstruction-detected", true))
				} else {
					e.Attr.ExtraStateAttributes = entity.Opt[*pyval.Dict]{}
				}
				changed = true
			}
		}
	}
	return changed
}

func hkTiltToPercent(val float64, minV, maxV *float64) (int, bool) {
	if minV == nil || maxV == nil {
		return 0, false
	}
	totalRange := int(*maxV) - int(*minV)
	if totalRange <= 0 {
		return 0, false
	}
	var pct int
	if *minV == -90 && *maxV == 0 {
		pct = int(100.0 / float64(totalRange) * (val - *maxV))
	} else {
		pct = int(100.0 / float64(totalRange) * (val - *minV))
	}
	if pct < 0 {
		pct = -pct
	}
	return pct, true
}

func hkPercentToTilt(pct float64, minV, maxV *float64) (int, error) {
	if minV == nil || maxV == nil {
		return 0, fmt.Errorf("entity does not provide minValue and maxValue for the tilt")
	}
	if *minV == -90 && *maxV == 0 {
		return int(pct/100.0*(*minV-*maxV) + *maxV), nil
	}
	return int(pct/100.0*(*maxV-*minV) + *minV), nil
}

func (e *hkWindowCover) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return e.setPosition(ctx, 100)
}

func (e *hkWindowCover) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return e.setPosition(ctx, 0)
}

func (e *hkWindowCover) SetCoverPosition(ctx context.Context, params *pyval.Dict) error {
	if params == nil {
		return nil
	}
	raw, ok := params.GetStr(cover.AttrPosition)
	if !ok {
		return nil
	}
	pos, ok := toInt(raw)
	if !ok {
		return nil
	}
	return e.setPosition(ctx, pos)
}

func (e *hkWindowCover) setPosition(ctx context.Context, pos int) error {
	if e.tgtPos == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtPos.AID, IID: e.tgtPos.IID, Value: pos}})
}

func (e *hkWindowCover) StopCover(ctx context.Context, _ *pyval.Dict) error {
	if e.holdPos == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.holdPos.AID, IID: e.holdPos.IID, Value: 1}})
}

func (e *hkWindowCover) SetCoverTiltPosition(ctx context.Context, params *pyval.Dict) error {
	if params == nil {
		return nil
	}
	raw, ok := params.GetStr(cover.AttrTiltPosition)
	if !ok {
		return nil
	}
	pct, ok := toFloat64(raw)
	if !ok {
		return nil
	}
	return e.setTilt(ctx, pct)
}

func (e *hkWindowCover) OpenCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return e.setTilt(ctx, 100)
}

func (e *hkWindowCover) CloseCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return e.setTilt(ctx, 0)
}

func (e *hkWindowCover) setTilt(ctx context.Context, pct float64) error {
	if e.tgtTilt == nil {
		return nil
	}
	val, err := hkPercentToTilt(pct, e.tiltTgtMin, e.tiltTgtMax)
	if err != nil {
		return err
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtTilt.AID, IID: e.tgtTilt.IID, Value: val}})
}

// --- Fan (Fan, FanV2, AirPurifier) ---

const hkFanPresetAuto = "auto"

type hkFan struct {
	fan.Entity
	dev *hkDevice

	onChar    *CharID
	rotSpeed  *CharID
	rotDir    *CharID
	swingMode *CharID
	preset    *CharID

	minSpeed float64
	maxSpeed float64

	isOn     bool
	rotVal   float64
	hasSpeed bool

	watch, poll []CharID
}

func newHKFan(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo, svcType string) *hkFan {
	e := &hkFan{
		dev:      d,
		minSpeed: 1,
		maxSpeed: 100,
	}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)

	var onCh, presetCh *Characteristic
	switch svcType {
	case SvcFan:
		onCh = svc.findChar(CharOn)
		presetCh = svc.findChar(CharTargetFanState)
	case SvcAirPurifier:
		onCh = svc.findChar(CharActive)
		presetCh = svc.findChar(CharTargetAirPurifierState)
	default: // SvcFanV2
		onCh = svc.findChar(CharActive)
		presetCh = svc.findChar(CharTargetFanState)
	}
	speedCh := svc.findChar(CharRotationSpeed)
	dirCh := svc.findChar(CharRotationDirection)
	swingCh := svc.findChar(CharSwingMode)

	if onCh != nil {
		e.onChar = &CharID{AID: acc.AID, IID: onCh.IID}
	}
	feat := fan.FeatureTurnOff | fan.FeatureTurnOn
	if dirCh != nil {
		e.rotDir = &CharID{AID: acc.AID, IID: dirCh.IID}
		feat |= fan.FeatureDirection
	}
	if speedCh != nil {
		e.rotSpeed = &CharID{AID: acc.AID, IID: speedCh.IID}
		feat |= fan.FeatureSetSpeed
		var minV, maxV, step float64 = 0, 100, 0
		if speedCh.MinValue != nil {
			minV = *speedCh.MinValue
		}
		if speedCh.MaxValue != nil {
			maxV = *speedCh.MaxValue
		}
		if speedCh.MinStep != nil {
			step = *speedCh.MinStep
		}
		e.minSpeed = math.Round(minV) + 1
		e.maxSpeed = math.Round(maxV)
		if e.maxSpeed < e.minSpeed {
			e.maxSpeed = e.minSpeed
		}
		e.AttrSpeedCount = int64(math.Round(math.Min(e.maxSpeed, 100) / math.Max(1, step)))
	}
	if swingCh != nil {
		e.swingMode = &CharID{AID: acc.AID, IID: swingCh.IID}
		feat |= fan.FeatureOscillate
	}
	if presetCh != nil {
		e.preset = &CharID{AID: acc.AID, IID: presetCh.IID}
		feat |= fan.FeaturePresetMode
		e.AttrPresetModes = []string{hkFanPresetAuto}
	}
	e.Attr.SupportedFeatures = &feat

	chars := []*Characteristic{onCh, speedCh, dirCh, swingCh, presetCh}
	e.watch, e.poll = collectPerms(acc.AID, chars...)
	e.applyValuesLocked(seedInitVals(acc.AID, chars...))
	return e
}

func (e *hkFan) platform() string   { return fan.Domain }
func (e *hkFan) watchIDs() []CharID { return e.watch }
func (e *hkFan) pollIDs() []CharID  { return e.poll }

func (e *hkFan) setAvailable(avail bool) {
	e.Mutate(func() { e.Attr.Available = entity.Set(avail) })
	writeIfAttached(e)
}

func (e *hkFan) applyValues(vals map[CharID]any) {
	changed := false
	e.Mutate(func() { changed = e.applyValuesLocked(vals) })
	if changed {
		writeIfAttached(e)
	}
}

func (e *hkFan) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	if e.onChar != nil {
		if v, ok := vals[*e.onChar]; ok {
			if b, ok := toBool(v); ok {
				e.isOn = b
				e.AttrIsOn = new(b)
				changed = true
			}
		}
	}
	if e.rotSpeed != nil {
		if v, ok := vals[*e.rotSpeed]; ok {
			if f, ok := toFloat64(v); ok {
				e.rotVal = f
				e.hasSpeed = true
				changed = true
			}
		}
	}
	if e.rotDir != nil {
		if v, ok := vals[*e.rotDir]; ok {
			if n, ok := toInt(v); ok {
				if n == 1 {
					e.AttrCurrentDirection = new(fan.DirectionReverse)
				} else {
					e.AttrCurrentDirection = new(fan.DirectionForward)
				}
				changed = true
			}
		}
	}
	if e.swingMode != nil {
		if v, ok := vals[*e.swingMode]; ok {
			if n, ok := toInt(v); ok {
				e.AttrOscillating = new(n == 1)
				changed = true
			}
		}
	}
	if e.preset != nil {
		if v, ok := vals[*e.preset]; ok {
			if n, ok := toInt(v); ok {
				if n == 1 {
					e.AttrPresetMode = new(hkFanPresetAuto)
				} else {
					e.AttrPresetMode = nil
				}
				changed = true
			}
		}
	}
	if e.rotSpeed != nil && (changed || e.hasSpeed) {
		if !e.isOn {
			e.AttrPercentage = new(int64(0))
		} else if e.hasSpeed {
			pct := color.ScaleRangedValueToIntRange([2]float64{e.minSpeed, e.maxSpeed}, [2]float64{1, 100}, e.rotVal)
			e.AttrPercentage = new(int64(pct))
		}
	}
	return changed
}

func (e *hkFan) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var writes []CharValue
	var alreadyOn bool
	e.Mutate(func() { alreadyOn = e.isOn })
	if !alreadyOn && e.onChar != nil {
		writes = append(writes, CharValue{AID: e.onChar.AID, IID: e.onChar.IID, Value: true})
	}
	var presetMode string
	var pct *float64
	if params != nil {
		if raw, ok := params.GetStr(fan.AttrPresetMode); ok && raw != nil {
			if s, ok := raw.(string); ok {
				presetMode = s
			}
		}
		if raw, ok := params.GetStr(fan.AttrPercentage); ok && raw != nil {
			if f, ok := toFloat64(raw); ok {
				pct = &f
			}
		}
	}
	if presetMode == hkFanPresetAuto && e.preset != nil {
		writes = append(writes, CharValue{AID: e.preset.AID, IID: e.preset.IID, Value: 1})
	} else if pct != nil && e.rotSpeed != nil {
		speed := int(math.Round(color.ScaleToRangedValue([2]float64{1, 100}, [2]float64{e.minSpeed, e.maxSpeed}, *pct)))
		writes = append(writes, CharValue{AID: e.rotSpeed.AID, IID: e.rotSpeed.IID, Value: speed})
		if e.preset != nil {
			writes = append(writes, CharValue{AID: e.preset.AID, IID: e.preset.IID, Value: 0})
		}
	}
	if len(writes) == 0 {
		return nil
	}
	return e.dev.putCharacteristics(ctx, writes)
}

func (e *hkFan) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if e.onChar == nil {
		return nil
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.onChar.AID, IID: e.onChar.IID, Value: false}})
}

func (e *hkFan) SetPercentage(ctx context.Context, percentage int64) error {
	if percentage == 0 {
		return e.TurnOff(ctx, nil)
	}
	if e.rotSpeed == nil {
		return nil
	}
	speed := int(math.Round(color.ScaleToRangedValue([2]float64{1, 100}, [2]float64{e.minSpeed, e.maxSpeed}, float64(percentage))))
	writes := []CharValue{{AID: e.rotSpeed.AID, IID: e.rotSpeed.IID, Value: speed}}
	if e.preset != nil {
		writes = append(writes, CharValue{AID: e.preset.AID, IID: e.preset.IID, Value: 0})
	}
	return e.dev.putCharacteristics(ctx, writes)
}

func (e *hkFan) SetPresetMode(ctx context.Context, mode string) error {
	if e.preset == nil {
		return nil
	}
	val := 0
	if mode == hkFanPresetAuto {
		val = 1
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.preset.AID, IID: e.preset.IID, Value: val}})
}

func (e *hkFan) SetDirection(ctx context.Context, direction string) error {
	if e.rotDir == nil {
		return nil
	}
	val := 0
	if direction == fan.DirectionReverse {
		val = 1
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.rotDir.AID, IID: e.rotDir.IID, Value: val}})
}

func (e *hkFan) Oscillate(ctx context.Context, oscillating bool) error {
	if e.swingMode == nil {
		return nil
	}
	val := 0
	if oscillating {
		val = 1
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.swingMode.AID, IID: e.swingMode.IID, Value: val}})
}
