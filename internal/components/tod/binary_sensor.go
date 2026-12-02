package tod

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/sun"
)

var sunEventSchema = schema.All(schema.Lower, schema.AnyLiteral(sun.EventSunrise, sun.EventSunset))

var timeOrSunEvent = schema.Any(schema.Time, sunEventSchema)

var platformSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("platform"), schema.String),
	schema.F(schema.Optional("entity_namespace"), schema.String),
	schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
	schema.F(schema.Required(ConfAfter), timeOrSunEvent),
	schema.F(schema.Required(ConfBefore), timeOrSunEvent),
	schema.F(schema.Required(ConfName), schema.String),
	schema.F(schema.Default(ConfAfterOffset, pyval.TimeDelta{}), schema.TimePeriod),
	schema.F(schema.Default(ConfBeforeOffset, pyval.TimeDelta{}), schema.TimePeriod),
	schema.F(schema.Optional(ConfUniqueID), schema.String),
)

// ValidatePlatform validates a YAML `binary_sensor: - platform: tod` block.
func ValidatePlatform(raw *pyval.Dict) (*pyval.Dict, error) {
	v, err := platformSchema.Validate(raw)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// Boundary represents either a fixed wall-clock time or a sun event ("sunrise"/"sunset").
type Boundary struct {
	SunEvent string // "" if fixed time; otherwise sun.EventSunrise or sun.EventSunset
	Clock    pyval.Time
}

func (b Boundary) isSunEvent() bool {
	return b.SunEvent == sun.EventSunrise || b.SunEvent == sun.EventSunset
}

// SensorConfig configures a TodSensor.
type SensorConfig struct {
	Name         string
	After        Boundary
	AfterOffset  time.Duration
	Before       Boundary
	BeforeOffset time.Duration
	UniqueID     string
	CoreConfig   *coreconfig.Config
	Log          *slog.Logger
}

// Sensor implements HA's TodSensor binary sensor.
type Sensor struct {
	binarysensor.Entity

	after        Boundary
	afterOffset  time.Duration
	before       Boundary
	beforeOffset time.Duration
	coreConfig   *coreconfig.Config
	log          *slog.Logger

	mu          sync.Mutex
	timeAfter   time.Time
	timeBefore  time.Time
	nextUpdate  time.Time
	unsubUpdate func()
	stopped     bool
}

// NewSensor constructs a TodSensor.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &Sensor{
		after:        cfg.After,
		afterOffset:  cfg.AfterOffset,
		before:       cfg.Before,
		beforeOffset: cfg.BeforeOffset,
		coreConfig:   cfg.CoreConfig,
		log:          cfg.Log,
	}
	s.Attr.ShouldPoll = entity.Set(false)
	name := cfg.Name
	s.Attr.Name = entity.Set(&name)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	return s
}

// AddedToHass computes initial boundaries and schedules the next transition timer.
func (s *Sensor) AddedToHass(_ context.Context) error {
	h := s.Hass()
	if h == nil {
		return nil
	}

	s.mu.Lock()
	s.calculateBoundaryTimeLocked(h)
	s.calculateNextUpdateLocked(h)
	next := s.nextUpdate
	s.mu.Unlock()

	s.OnRemove(func() { s.stop() })
	s.scheduleNext(h, next)
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	s.stopped = true
	unsub := s.unsubUpdate
	s.unsubUpdate = nil
	s.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (s *Sensor) scheduleNext(h *core.Hass, when time.Time) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	unsub := h.TrackPointInUTCTime(when.UTC(), func(_ time.Time) {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return
		}
		s.calculateNextUpdateLocked(h)
		next := s.nextUpdate
		s.mu.Unlock()
		entity.WriteState(s)
		s.scheduleNext(h, next)
	})
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		unsub()
		return
	}
	s.unsubUpdate = unsub
	s.mu.Unlock()
}

func (s *Sensor) observer() sun.Observer {
	if s.coreConfig == nil {
		return sun.Observer{}
	}
	lat, lon := s.coreConfig.Location()
	return sun.Observer{
		Latitude:  lat,
		Longitude: lon,
		Elevation: s.coreConfig.Elevation(),
	}
}

func (s *Sensor) astralEventDateOrNext(h *core.Hass, ev string, ref time.Time) time.Time {
	obs := s.observer()
	loc := h.TimeZone()
	if loc == nil {
		loc = time.UTC
	}
	if t, err := sun.Event(obs, ev, ref.UTC()); err == nil {
		return t.UTC()
	}
	if t, err := sun.Next(obs, ev, ref.UTC(), loc, 0); err == nil {
		return t.UTC()
	}
	return ref.UTC()
}

func (s *Sensor) astralEventNext(h *core.Hass, ev string, ref time.Time) time.Time {
	obs := s.observer()
	loc := h.TimeZone()
	if loc == nil {
		loc = time.UTC
	}
	if t, err := sun.Next(obs, ev, ref.UTC(), loc, 0); err == nil {
		return t.UTC()
	}
	return ref.UTC().Add(24 * time.Hour)
}

func naiveTimeToUTC(h *core.Hass, t pyval.Time) time.Time {
	loc := h.TimeZone()
	if loc == nil {
		loc = time.UTC
	}
	nowLocal := h.Now().In(loc)
	y, m, d := nowLocal.Date()
	return time.Date(y, m, d, t.Hour, t.Minute, t.Second, t.Micro*1000, loc).UTC()
}

func (s *Sensor) calculateBoundaryTimeLocked(h *core.Hass) {
	nowUTC := h.Now().UTC()

	var afterDate time.Time
	if s.after.isSunEvent() {
		afterDate = s.astralEventDateOrNext(h, s.after.SunEvent, nowUTC)
	} else {
		afterDate = naiveTimeToUTC(h, s.after.Clock)
	}
	s.timeAfter = afterDate

	var beforeDate time.Time
	if s.before.isSunEvent() {
		beforeDate = s.astralEventDateOrNext(h, s.before.SunEvent, nowUTC)
		if beforeDate.Before(afterDate) {
			beforeDate = s.astralEventNext(h, s.before.SunEvent, afterDate)
		}
	} else {
		beforeDate = naiveTimeToUTC(h, s.before.Clock)
		if beforeDate.Before(afterDate.Add(s.afterOffset)) {
			beforeDate = beforeDate.Add(24 * time.Hour)
		}
	}
	s.timeBefore = beforeDate

	if !s.after.isSunEvent() &&
		s.timeAfter.After(nowUTC) &&
		s.timeBefore.After(nowUTC.Add(24*time.Hour)) {
		s.timeAfter = s.timeAfter.Add(-24 * time.Hour)
		s.timeBefore = s.timeBefore.Add(-24 * time.Hour)
	}

	s.timeAfter = s.timeAfter.Add(s.afterOffset)
	s.timeBefore = s.timeBefore.Add(s.beforeOffset)
}

func addOneDSTAwareDay(h *core.Hass, base time.Time, target pyval.Time) time.Time {
	loc := h.TimeZone()
	if loc == nil {
		loc = time.UTC
	}
	nextLocal := base.In(loc).AddDate(0, 0, 1)
	y, m, d := nextLocal.Date()
	return time.Date(y, m, d, target.Hour, target.Minute, target.Second, target.Micro*1000, loc).UTC()
}

func (s *Sensor) turnToNextDayLocked(h *core.Hass) {
	if s.after.isSunEvent() {
		s.timeAfter = s.astralEventNext(h, s.after.SunEvent, s.timeAfter.Add(-s.afterOffset)).Add(s.afterOffset)
	} else {
		s.timeAfter = addOneDSTAwareDay(h, s.timeAfter, s.after.Clock)
	}

	if s.before.isSunEvent() {
		s.timeBefore = s.astralEventNext(h, s.before.SunEvent, s.timeBefore.Add(-s.beforeOffset)).Add(s.beforeOffset)
	} else {
		s.timeBefore = addOneDSTAwareDay(h, s.timeBefore, s.before.Clock)
	}
}

func (s *Sensor) calculateNextUpdateLocked(h *core.Hass) {
	now := h.Now().UTC()
	if now.Before(s.timeAfter) {
		s.nextUpdate = s.timeAfter
		return
	}
	if now.Before(s.timeBefore) {
		s.nextUpdate = s.timeBefore
		return
	}
	s.turnToNextDayLocked(h)
	s.nextUpdate = s.timeAfter
}

// IsOn implements binarysensor.Entity.
func (s *Sensor) IsOn() *bool {
	h := s.Hass()
	if h == nil {
		return nil
	}
	s.mu.Lock()
	after := s.timeAfter
	before := s.timeBefore
	s.mu.Unlock()

	on := false
	if after.Before(before) {
		now := h.Now().UTC()
		on = !now.Before(after) && now.Before(before)
	}
	return &on
}

func formatLocalISO(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	local := t.In(loc)
	if local.Nanosecond() == 0 {
		return local.Format("2006-01-02T15:04:05-07:00")
	}
	return local.Format("2006-01-02T15:04:05.000000-07:00")
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	var loc *time.Location
	if h := s.Hass(); h != nil {
		loc = h.TimeZone()
	}
	s.mu.Lock()
	after := s.timeAfter
	before := s.timeBefore
	next := s.nextUpdate
	s.mu.Unlock()

	d := pyval.NewDict()
	d.Set(AttrAfter, formatLocalISO(after, loc))
	d.Set(AttrBefore, formatLocalISO(before, loc))
	d.Set(AttrNextUpdate, formatLocalISO(next, loc))
	return d
}

func parseBoundary(v any) Boundary {
	switch x := v.(type) {
	case string:
		return Boundary{SunEvent: x}
	case pyval.Time:
		return Boundary{Clock: x}
	}
	return Boundary{}
}

// SetupPlatform adds a validated YAML binary_sensor platform entry.
func SetupPlatform(ctx context.Context, entities *entity.Manager, coreCfg *coreconfig.Config, valid *pyval.Dict, log *slog.Logger) error {
	afterRaw, _ := valid.GetStr(ConfAfter)
	beforeRaw, _ := valid.GetStr(ConfBefore)
	var afterOffset, beforeOffset time.Duration
	if raw, ok := valid.GetStr(ConfAfterOffset); ok {
		if td, ok := raw.(pyval.TimeDelta); ok {
			afterOffset = td.Duration()
		}
	}
	if raw, ok := valid.GetStr(ConfBeforeOffset); ok {
		if td, ok := raw.(pyval.TimeDelta); ok {
			beforeOffset = td.Duration()
		}
	}
	s := NewSensor(SensorConfig{
		Name:         strFromDict(valid, ConfName),
		After:        parseBoundary(afterRaw),
		AfterOffset:  afterOffset,
		Before:       parseBoundary(beforeRaw),
		BeforeOffset: beforeOffset,
		UniqueID:     strFromDict(valid, ConfUniqueID),
		CoreConfig:   coreCfg,
		Log:          log,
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
