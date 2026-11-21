package camera

import (
	"context"
	"fmt"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenCamera implements every optional camera method; a method the spec
// does not define raises NotImplementedError, as Camera's.
type goldenCamera struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenCamera) SetAttr(name string, v any) bool {
	switch name {
	case "is_on":
		g.AttrIsOn = entity.Set(v.(bool))
	case "is_recording":
		g.AttrIsRecording = v.(bool)
	case "is_streaming":
		g.AttrIsStreaming = v.(bool)
	case "brand":
		g.AttrBrand = platformtest.OptStr(v)
	case "model":
		g.AttrModel = platformtest.OptStr(v)
	case "motion_detection_enabled":
		g.AttrMotionDetectionEnabled = v.(bool)
	default:
		return false
	}
	return true
}

func (g *goldenCamera) CallMethod(name string, _ []any) error {
	if name != "async_update_token" {
		return pyval.Errorf("AttributeError", "%s", name)
	}
	g.UpdateToken()
	return nil
}

func (g *goldenCamera) call(method string) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, pyval.NewDict())
}

func (g *goldenCamera) TurnOn(context.Context) error  { return g.call("async_turn_on") }
func (g *goldenCamera) TurnOff(context.Context) error { return g.call("async_turn_off") }
func (g *goldenCamera) EnableMotionDetection(context.Context) error {
	return g.call("async_enable_motion_detection")
}
func (g *goldenCamera) DisableMotionDetection(context.Context) error {
	return g.call("async_disable_motion_detection")
}

// counterTokens makes the tokens 1000, 1001, ... as platform_camera.py.
func counterTokens(t *testing.T) {
	n := 0x1000
	old := newToken
	newToken = func() string { n++; return fmt.Sprintf("%x", n-1) }
	t.Cleanup(func() { newToken = old })
}

func TestGolden(t *testing.T) {
	counterTokens(t)
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenCamera{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
