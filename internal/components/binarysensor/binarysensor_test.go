package binarysensor

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
)

type goldenSensor struct {
	Entity
}

func (g *goldenSensor) SetAttr(name string, v any) bool {
	if name == "is_on" {
		g.AttrIsOn = platformtest.OptBool(v)
		return true
	}
	return false
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, _ *platformtest.Recorder) platformtest.Settable {
		g := &goldenSensor{}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}

func TestDeviceClassesSchema(t *testing.T) {
	if v, err := DeviceClassesSchema("Door"); err != nil || v != "door" {
		t.Fatalf("Door: %v %v", v, err)
	}
	if _, err := DeviceClassesSchema("dor"); err == nil {
		t.Fatal("dor accepted")
	}
	if len(DeviceClasses) != 29 {
		t.Fatalf("%d device classes", len(DeviceClasses))
	}
}

// overridden computes is_on and device_class by overriding the properties.
type overridden struct {
	Entity
	on bool
}

func (o *overridden) IsOn() *bool          { return &o.on }
func (o *overridden) DeviceClass() *string { return new(DeviceClassMotion) }

func TestOverrides(t *testing.T) {
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	o := &overridden{on: true}
	o.Attr.ShouldPoll = entity.Set(false)
	o.Attr.Name = entity.Str("Motion")
	if err := c.AddEntities(context.Background(), []entity.Entity{o}, false); err != nil {
		t.Fatal(err)
	}
	s := env.Hass.States.Get("binary_sensor.motion")
	if s == nil || s.State != entity.StateOn {
		t.Fatalf("state %v", s)
	}
	if !o.DefaultToDeviceClassName() {
		t.Fatal("DefaultToDeviceClassName ignores the DeviceClass override")
	}
	entity.Apply(o, func() { o.on = false })
	if s := env.Hass.States.Get("binary_sensor.motion"); s.State != entity.StateOff {
		t.Fatalf("state %v", s.State)
	}
}
