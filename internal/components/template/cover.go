package templatecomp

import (
	"context"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Cover is StateCoverEntity and TriggerCoverEntity.
type Cover struct {
	cover.Entity
	entity.Restore
	common
	setPosition func(any)
}

// coverScripts are the cover's SCRIPT_FIELDS.
var coverScripts = []string{"close_cover", "open_cover", "set_cover_position", "stop_cover", "set_cover_tilt_position"}

// coverBlocked are the cover's _BLOCKED_ATTRIBUTES.
var coverBlocked = slices.Concat([]string{cover.AttrSupportedSpeeds}, cover.StateAttributeNames, []string{"device_class"})

func newCover(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string, coord *coordinator) *Cover {
	c := &Cover{}
	c.init(c, env, h, conf, cover.Domain, coverBlocked, true, "state", coord)
	if opt, _ := conf.GetStr("optimistic"); opt == nil {
		if p, _ := conf.GetStr("position"); p != nil {
			c.assumedState = false // _extra_optimistic_options
		}
	}
	c.Attr.UniqueID = uid
	c.Attr.ShouldPoll = entity.Set(false)

	c.setPosition = func(v any) { c.AttrCurrentCoverPosition = v }
	c.setupStateTemplate("_attr_current_cover_position", c.coverState, c.updateCoverState, c.setPosition)
	c.setupTemplate("position", "_attr_current_cover_position", c.percent("position"), c.setPosition)
	setTilt := func(v any) { c.AttrCurrentCoverTiltPosition = v }
	c.setupTemplate("tilt", "_attr_current_cover_tilt_position", c.percent("tilt"), setTilt)
	c.addAssumedOpt("tilt", "set_cover_tilt_position", "tilt_optimistic", setTilt)

	dc, _ := conf.GetStr("device_class")
	c.Attr.DeviceClass = entity.Set(optStr(dc))
	if l, _ := conf.GetStr("supported_speeds"); l != nil {
		for _, s := range l.(*pyval.List).Items {
			c.AttrSupportedSpeeds = append(c.AttrSupportedSpeeds, s.(string))
		}
	}

	c.scripts = c.addScripts(conf, coverScripts...)
	features := cover.FeatureOpen | cover.FeatureClose
	for _, a := range []struct {
		action  string
		feature int64
	}{
		{"stop_cover", cover.FeatureStop},
		{"set_cover_position", cover.FeatureSetPosition},
		{"set_cover_tilt_position", cover.FeatureOpenTilt | cover.FeatureCloseTilt | cover.FeatureStopTilt | cover.FeatureSetTiltPosition},
	} {
		if c.hasScript(a.action) {
			features |= a.feature
		}
	}
	if len(c.AttrSupportedSpeeds) > 0 {
		features |= cover.FeatureSpeed
	}
	c.Attr.SupportedFeatures = &features
	return c
}

// percent is tcv.number(0, 100) as a template validator.
func (c *Cover) percent(option string) schema.Validator {
	return func(v any) (any, error) { return c.numberIn(option, v, new(0.0), new(100.0), false), nil }
}

// coverState is tcv.strenum(CoverState, OPEN, CLOSED) for the state.
func (c *Cover) coverState(res any) any {
	if res == nil {
		return nil
	}
	if s, ok := res.(string); ok {
		if v := strings.ToLower(strings.TrimSpace(s)); slices.Contains(cover.States, v) {
			return v
		}
	}
	if b, err := schema.Boolean(res); err == nil {
		if b == true {
			return cover.StateOpen
		}
		return cover.StateClosed
	}
	c.logResultError("state", res, "expected one of "+strings.Join(slices.Concat(cover.States, resultOn, resultOff), ", "))
	return nil
}

// updateCoverState is _update_cover_state.
func (c *Cover) updateCoverState(v any) {
	_, hasPosition := c.confTemplate("position")
	state, _ := v.(string)
	f := false
	if state == "" {
		if !hasPosition {
			c.AttrCurrentCoverPosition = nil
		}
		c.AttrIsOpening, c.AttrIsClosing = &f, &f
		return
	}
	if !hasPosition {
		if state == cover.StateOpen {
			c.AttrCurrentCoverPosition = int64(100)
		} else {
			c.AttrCurrentCoverPosition = int64(0)
		}
	}
	opening, closing := state == cover.StateOpening, state == cover.StateClosing
	c.AttrIsOpening, c.AttrIsClosing = &opening, &closing
}

// IsClosed implements cover.Cover: the position is 0.
func (c *Cover) IsClosed() *bool {
	if c.AttrCurrentCoverPosition == nil {
		return nil
	}
	closed := pyval.Equal(c.AttrCurrentCoverPosition, int64(0))
	return &closed
}

// speedVariables is _speed_variables.
func (c *Cover) speedVariables(params *pyval.Dict) *pyval.Dict {
	if len(c.AttrSupportedSpeeds) == 0 {
		return pyval.NewDict()
	}
	var speed any
	if params != nil {
		speed, _ = params.GetStr("speed")
	}
	return pyval.DictOf("speed", speed)
}

// moveTo runs action, or the position action with position, then sets the
// position when it is assumed (async_open_cover / async_close_cover).
func (c *Cover) moveTo(ctx context.Context, action string, position int64, params *pyval.Dict) error {
	vars := c.speedVariables(params)
	switch {
	case c.hasScript(action):
		if err := c.runScript(ctx, action, vars); err != nil {
			return err
		}
	case c.hasScript("set_cover_position"):
		run := pyval.DictOf("position", position)
		for i := range vars.Len() {
			k, x := vars.At(i)
			_ = run.Set(k, x)
		}
		if err := c.runScript(ctx, "set_cover_position", run); err != nil {
			return err
		}
	}
	return c.assumePosition(position)
}

func (c *Cover) assumePosition(position any) error {
	var assumed bool
	c.Mutate(func() { assumed = c.assumedState })
	if assumed {
		entity.Apply(c, func() { c.AttrCurrentCoverPosition = position })
	}
	return nil
}

// OpenCover implements cover.Opener.
func (c *Cover) OpenCover(ctx context.Context, params *pyval.Dict) error {
	return c.moveTo(ctx, "open_cover", 100, params)
}

// CloseCover implements cover.Closer.
func (c *Cover) CloseCover(ctx context.Context, params *pyval.Dict) error {
	return c.moveTo(ctx, "close_cover", 0, params)
}

// StopCover implements cover.Stopper.
func (c *Cover) StopCover(ctx context.Context, _ *pyval.Dict) error {
	return c.runScript(ctx, "stop_cover", nil)
}

// SetCoverPosition implements cover.PositionSetter.
func (c *Cover) SetCoverPosition(ctx context.Context, params *pyval.Dict) error {
	position, _ := params.GetStr(cover.AttrPosition)
	run := pyval.DictOf("position", position)
	vars := c.speedVariables(params)
	for i := range vars.Len() {
		k, x := vars.At(i)
		_ = run.Set(k, x)
	}
	if err := c.runScript(ctx, "set_cover_position", run); err != nil {
		return err
	}
	return c.assumePosition(position)
}

// setTiltPosition is _set_tilt_position.
func (c *Cover) setTiltPosition(ctx context.Context, position any) error {
	if err := c.runScript(ctx, "set_cover_tilt_position", pyval.DictOf("tilt", position)); err != nil {
		return err
	}
	var set bool
	c.Mutate(func() { _, set = c.assumed["tilt"] })
	if set {
		entity.Apply(c, func() { c.updateAssumed("tilt", position) })
	}
	return nil
}

// OpenCoverTilt implements cover.TiltOpener.
func (c *Cover) OpenCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return c.setTiltPosition(ctx, int64(100))
}

// CloseCoverTilt implements cover.TiltCloser.
func (c *Cover) CloseCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return c.setTiltPosition(ctx, int64(0))
}

// SetCoverTiltPosition implements cover.TiltPositionSetter.
func (c *Cover) SetCoverTiltPosition(ctx context.Context, params *pyval.Dict) error {
	position, _ := params.GetStr(cover.AttrTiltPosition)
	return c.setTiltPosition(ctx, position)
}

// coverExtraKeys are CoverExtraStoredData's fields.
var coverExtraKeys = []string{"current_cover_position", "current_cover_tilt_position", "is_opening", "is_closing"}

// coverExtraData is CoverExtraStoredData.
type coverExtraData struct{ values []any }

// AsDict implements entity.ExtraStoredData.
func (x *coverExtraData) AsDict() *pyval.Dict {
	d := pyval.NewDict()
	for i, k := range coverExtraKeys {
		_ = d.Set(k, x.values[i])
	}
	return d
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (c *Cover) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	return &coverExtraData{[]any{c.AttrCurrentCoverPosition, c.AttrCurrentCoverTiltPosition,
		pyval.Ptr(c.AttrIsOpening), pyval.Ptr(c.AttrIsClosing)}}, nil
}

func (c *Cover) restoredSet() bool                      { return c.AttrCurrentCoverPosition != nil }
func (c *Cover) restoreLastStateState(*core.State) bool { return true }

// extraFromDict is CoverExtraStoredData.from_dict.
func (c *Cover) extraFromDict(d *pyval.Dict) any {
	x := &coverExtraData{}
	for _, k := range coverExtraKeys {
		v, ok := d.GetStr(k)
		if !ok {
			return nil
		}
		x.values = append(x.values, v)
	}
	return x
}

// restoreExtraData is restore_extra_data.
// shortcut: stored opening/closing values that are not booleans become
// None; HA keeps whatever was stored.
func (c *Cover) restoreExtraData(extra any) {
	v := extra.(*coverExtraData).values
	c.AttrCurrentCoverPosition, c.AttrCurrentCoverTiltPosition = v[0], v[1]
	c.AttrIsOpening, c.AttrIsClosing = optBool(v[2]), optBool(v[3])
}

// AddedToHass implements entity.AddedToHass.
func (c *Cover) AddedToHass(context.Context) error {
	c.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (c *Cover) EntityIDChanged(string) { c.entityIDChanged() }
