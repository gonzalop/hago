package threshold

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

func entityIDValidator(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	id := strings.ToLower(s.(string))
	if !core.ValidEntityID(id) {
		return nil, schema.Errorf(fmt.Sprintf("Entity ID %s is an invalid entity ID", id))
	}
	return id, nil
}

var platformDict = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("platform"), schema.String),
	schema.F(schema.Optional("entity_namespace"), schema.String),
	schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
	schema.F(schema.Required(ConfEntityID), entityIDValidator),
	schema.F(schema.Optional(ConfDeviceClass), binarysensor.DeviceClassesSchema),
	schema.F(schema.Default(ConfHysteresis, DefaultHysteresis), schema.CoerceFloat),
	schema.F(schema.Optional(ConfLower), schema.CoerceFloat),
	schema.F(schema.Default(ConfName, DefaultName), schema.String),
	schema.F(schema.Optional(ConfUpper), schema.CoerceFloat),
)

// ValidatePlatform validates a YAML `binary_sensor: - platform: threshold` block.
func ValidatePlatform(raw *pyval.Dict) (*pyval.Dict, error) {
	v, err := platformDict.Validate(raw)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)
	_, hasLower := d.GetStr(ConfLower)
	_, hasUpper := d.GetStr(ConfUpper)
	if !hasLower && !hasUpper {
		return nil, schema.Errorf("Lower or Upper thresholds are not provided")
	}
	return d, nil
}

// SensorConfig configures a ThresholdSensor.
type SensorConfig struct {
	EntityID    string
	Name        string
	Lower       *float64
	Upper       *float64
	Hysteresis  float64
	DeviceClass string
	UniqueID    string
	Log         *slog.Logger
}

// Sensor implements HA's ThresholdSensor.
type Sensor struct {
	binarysensor.Entity

	entityID      string
	lower         *float64
	upper         *float64
	hysteresis    float64
	thresholdType string
	log           *slog.Logger

	mu          sync.Mutex
	position    string
	sensorValue *float64
	isOn        *bool
	unsub       func()
}

func thresholdType(lower, upper *float64) string {
	if lower != nil && upper != nil {
		return TypeRange
	}
	if lower != nil {
		return TypeLower
	}
	return TypeUpper
}

// NewSensor constructs a ThresholdSensor.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &Sensor{
		entityID:      cfg.EntityID,
		lower:         cfg.Lower,
		upper:         cfg.Upper,
		hysteresis:    cfg.Hysteresis,
		thresholdType: thresholdType(cfg.Lower, cfg.Upper),
		log:           cfg.Log,
		position:      PositionUnknown,
	}
	s.Attr.ShouldPoll = entity.Set(false)
	name := cfg.Name
	s.Attr.Name = entity.Set(&name)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	if cfg.DeviceClass != "" {
		dc := cfg.DeviceClass
		s.Attr.DeviceClass = entity.Set(&dc)
	}
	return s
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (s *Sensor) UnrecordedAttributes() []string {
	return []string{
		AttrEntityID,
		AttrHysteresis,
		AttrLower,
		AttrType,
		AttrUpper,
	}
}

// AddedToHass subscribes to source entity state changes and evaluates current state.
func (s *Sensor) AddedToHass(_ context.Context) error {
	h := s.Hass()
	if h == nil {
		return nil
	}

	unsub, _ := h.Bus.Listen(core.EventStateChanged, func(_ *core.Event) {
		s.updateFromStateMachine(h)
		entity.WriteState(s)
	}, func(d *pyval.Dict) bool {
		if d == nil {
			return false
		}
		eid, _ := d.GetStr("entity_id")
		return eid == s.entityID
	})

	s.mu.Lock()
	s.unsub = unsub
	s.mu.Unlock()
	s.OnRemove(func() { s.stop() })

	s.updateFromStateMachine(h)
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	unsub := s.unsub
	s.unsub = nil
	s.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (s *Sensor) updateFromStateMachine(h *core.Hass) {
	st := h.States.Get(s.entityID)
	if st == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if st.State == entity.StateUnknown || st.State == entity.StateUnavailable {
		s.sensorValue = nil
	} else if v, err := strconv.ParseFloat(st.State, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		s.sensorValue = &v
	} else {
		s.sensorValue = nil
		s.log.Warn("State is not numerical", "entity_id", s.entityID, "state", st.State)
	}
	s.updateStateLocked()
}

func (s *Sensor) below(v, thresh float64) bool {
	return v < (thresh - s.hysteresis)
}

func (s *Sensor) above(v, thresh float64) bool {
	return v > (thresh + s.hysteresis)
}

func (s *Sensor) updateStateLocked() {
	if s.sensorValue == nil {
		s.position = PositionUnknown
		s.isOn = nil
		return
	}
	v := *s.sensorValue

	switch s.thresholdType {
	case TypeLower:
		if s.isOn == nil {
			f := false
			s.isOn = &f
			s.position = PositionAbove
		}
		if s.below(v, *s.lower) {
			t := true
			s.position = PositionBelow
			s.isOn = &t
		} else if s.above(v, *s.lower) {
			f := false
			s.position = PositionAbove
			s.isOn = &f
		}
	case TypeUpper:
		if s.isOn == nil {
			f := false
			s.isOn = &f
			s.position = PositionBelow
		}
		if s.above(v, *s.upper) {
			t := true
			s.position = PositionAbove
			s.isOn = &t
		} else if s.below(v, *s.upper) {
			f := false
			s.position = PositionBelow
			s.isOn = &f
		}
	case TypeRange:
		if s.isOn == nil {
			t := true
			s.isOn = &t
			s.position = PositionInRange
		}
		if s.below(v, *s.lower) {
			f := false
			s.position = PositionBelow
			s.isOn = &f
		}
		if s.above(v, *s.upper) {
			f := false
			s.position = PositionAbove
			s.isOn = &f
		} else if s.above(v, *s.lower) && s.below(v, *s.upper) {
			t := true
			s.position = PositionInRange
			s.isOn = &t
		}
	}
}

// IsOn implements binarysensor.Entity.
func (s *Sensor) IsOn() *bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOn == nil {
		return nil
	}
	v := *s.isOn
	return &v
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := pyval.NewDict()
	d.Set(AttrEntityID, s.entityID)
	d.Set(AttrHysteresis, s.hysteresis)
	if s.lower != nil {
		d.Set(AttrLower, *s.lower)
	} else {
		d.Set(AttrLower, nil)
	}
	d.Set(AttrPosition, s.position)
	if s.sensorValue != nil {
		d.Set(AttrSensorValue, *s.sensorValue)
	} else {
		d.Set(AttrSensorValue, nil)
	}
	d.Set(AttrType, s.thresholdType)
	if s.upper != nil {
		d.Set(AttrUpper, *s.upper)
	} else {
		d.Set(AttrUpper, nil)
	}
	return d
}

// SetupPlatform adds a validated YAML binary_sensor platform entry.
func SetupPlatform(ctx context.Context, entities *entity.Manager, valid *pyval.Dict, log *slog.Logger) error {
	var lower, upper *float64
	if raw, ok := valid.GetStr(ConfLower); ok && raw != nil {
		if f, ok := toFloat(raw); ok {
			lower = &f
		}
	}
	if raw, ok := valid.GetStr(ConfUpper); ok && raw != nil {
		if f, ok := toFloat(raw); ok {
			upper = &f
		}
	}
	hyst := DefaultHysteresis
	if raw, ok := valid.GetStr(ConfHysteresis); ok && raw != nil {
		if f, ok := toFloat(raw); ok {
			hyst = f
		}
	}
	s := NewSensor(SensorConfig{
		EntityID:    strFromDict(valid, ConfEntityID),
		Name:        strFromDict(valid, ConfName),
		Lower:       lower,
		Upper:       upper,
		Hysteresis:  hyst,
		DeviceClass: strFromDict(valid, ConfDeviceClass),
		Log:         log,
	})
	c := entities.Component(binarysensor.Domain)
	if c == nil {
		c = binarysensor.Setup(entities)
	}
	return c.YAMLPlatform(Domain, 0, nil, nil).AddEntities(ctx, []entity.Entity{s}, false, nil)
}

func strFromDict(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}
