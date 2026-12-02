package filter

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

func entityDomainValidator(domains ...string) schema.Validator {
	allowed := make(map[string]struct{}, len(domains))
	for _, d := range domains {
		allowed[d] = struct{}{}
	}
	return func(v any) (any, error) {
		s, err := schema.String(v)
		if err != nil {
			return nil, err
		}
		id := strings.ToLower(s.(string))
		if !core.ValidEntityID(id) {
			return nil, schema.Errorf(fmt.Sprintf("Entity ID %s is an invalid entity ID", id))
		}
		dom, _, _ := strings.Cut(id, ".")
		if _, ok := allowed[dom]; !ok {
			return nil, schema.Errorf(fmt.Sprintf("Entity ID %s does not belong to domain %v", id, domains))
		}
		return id, nil
	}
}

var (
	positiveTimePeriod = schema.All(schema.TimePeriod, func(v any) (any, error) {
		td, ok := v.(pyval.TimeDelta)
		if !ok || td.Duration() <= 0 {
			return nil, schema.Errorf("offset must be positive")
		}
		return td, nil
	})

	filterOutlierSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfFilterName), schema.Literal(FilterNameOutlier)),
		schema.F(schema.Optional(ConfFilterPrecision), schema.CoerceInt),
		schema.F(schema.Default(ConfFilterWindowSize, int64(DefaultWindowSize)), schema.CoerceInt),
		schema.F(schema.Default(ConfFilterRadius, DefaultFilterRadius), schema.CoerceFloat),
	)

	filterLowpassSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfFilterName), schema.Literal(FilterNameLowpass)),
		schema.F(schema.Optional(ConfFilterPrecision), schema.CoerceInt),
		schema.F(schema.Default(ConfFilterWindowSize, int64(DefaultWindowSize)), schema.CoerceInt),
		schema.F(schema.Default(ConfFilterTimeConstant, int64(DefaultFilterTimeConstant)), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1)}))),
	)

	filterRangeSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfFilterName), schema.Literal(FilterNameRange)),
		schema.F(schema.Optional(ConfFilterPrecision), schema.CoerceInt),
		schema.F(schema.Optional(ConfFilterLowerBound), schema.CoerceFloat),
		schema.F(schema.Optional(ConfFilterUpperBound), schema.CoerceFloat),
	)

	filterTimeSMASchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfFilterName), schema.Literal(FilterNameTimeSMA)),
		schema.F(schema.Optional(ConfFilterPrecision), schema.CoerceInt),
		schema.F(schema.Default(ConfTimeSMAType, TimeSMALast), schema.InStr(TimeSMALast)),
		schema.F(schema.Required(ConfFilterWindowSize), positiveTimePeriod),
	)

	filterThrottleSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfFilterName), schema.Literal(FilterNameThrottle)),
		schema.F(schema.Optional(ConfFilterPrecision), schema.CoerceInt),
		schema.F(schema.Default(ConfFilterWindowSize, int64(DefaultWindowSize)), schema.CoerceInt),
	)

	filterTimeThrottleSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfFilterName), schema.Literal(FilterNameTimeThrottle)),
		schema.F(schema.Optional(ConfFilterPrecision), schema.CoerceInt),
		schema.F(schema.Required(ConfFilterWindowSize), positiveTimePeriod),
	)

	filterItemSchema = func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a dictionary")
		}
		raw, ok := d.GetStr(ConfFilterName)
		if !ok {
			return nil, schema.Errorf("required key not provided @ data['filter']")
		}
		name, _ := raw.(string)
		switch name {
		case FilterNameOutlier:
			return filterOutlierSchema.Validate(d)
		case FilterNameLowpass:
			return filterLowpassSchema.Validate(d)
		case FilterNameTimeSMA:
			return filterTimeSMASchema.Validate(d)
		case FilterNameThrottle:
			return filterThrottleSchema.Validate(d)
		case FilterNameTimeThrottle:
			return filterTimeThrottleSchema.Validate(d)
		case FilterNameRange:
			return filterRangeSchema.Validate(d)
		default:
			return nil, schema.Errorf("unknown filter: " + name)
		}
	}

	platformSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
		schema.F(schema.Required(ConfEntityID), entityDomainValidator("sensor", "binary_sensor", "input_number")),
		schema.F(schema.Optional(ConfName), schema.String),
		schema.F(schema.Optional(ConfUniqueID), schema.String),
		schema.F(schema.Required(ConfFilters), schema.All(schema.EnsureList, schema.ListOf(filterItemSchema))),
	)
)

// ValidatePlatform validates a YAML `sensor: - platform: filter` block.
func ValidatePlatform(raw *pyval.Dict) (*pyval.Dict, error) {
	v, err := platformSchema.Validate(raw)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// filterState mirrors HA's FilterState.
type filterState struct {
	timestamp time.Time
	isNum     bool
	num       float64
	isInt     bool
	intVal    int64
	str       string
}

func newFilterState(ts time.Time, v any) filterState {
	fs := filterState{timestamp: ts}
	switch x := v.(type) {
	case float64:
		fs.isNum = true
		fs.num = x
	case int64:
		fs.isNum = true
		fs.isInt = true
		fs.intVal = x
		fs.num = float64(x)
	case int:
		fs.isNum = true
		fs.isInt = true
		fs.intVal = int64(x)
		fs.num = float64(x)
	case string:
		if f, err := strconv.ParseFloat(x, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			fs.isNum = true
			fs.num = f
		} else {
			fs.str = x
		}
	}
	return fs
}

func (f *filterState) setPrecision(p *int) {
	if p == nil || !f.isNum {
		return
	}
	v := roundFloatHalfEven(f.num, *p)
	if *p == 0 {
		f.isInt = true
		f.intVal = int64(v)
		f.num = float64(f.intVal)
	} else {
		f.isInt = false
		f.num = v
	}
}

func (f filterState) value() any {
	if !f.isNum {
		return f.str
	}
	if f.isInt {
		return f.intVal
	}
	return f.num
}

// Filter is a single stage in a SensorFilter pipeline.
type Filter interface {
	Name() string
	Reset()
	Apply(ts time.Time, val any) (out any, skip bool, err error)
}

type baseFilter struct {
	name        string
	windowSize  int
	precision   *int
	storeRaw    bool
	onlyNumbers bool
	states      []filterState
}

func (b *baseFilter) appendState(fs filterState) {
	if b.windowSize <= 0 {
		return
	}
	b.states = append(b.states, fs)
	if len(b.states) > b.windowSize {
		b.states = b.states[len(b.states)-b.windowSize:]
	}
}

func (b *baseFilter) resetBase() {
	b.states = nil
}

func (b *baseFilter) applyCommon(ts time.Time, val any, fn func(filterState) (filterState, bool)) (any, bool, error) {
	rawFS := newFilterState(ts, val)
	if b.onlyNumbers && !rawFS.isNum {
		return nil, false, fmt.Errorf("state <%v> is not a number", val)
	}
	filtered, skip := fn(rawFS)
	filtered.setPrecision(b.precision)
	if b.storeRaw {
		b.appendState(rawFS)
	} else {
		b.appendState(filtered)
	}
	return filtered.value(), skip, nil
}

type rangeFilter struct {
	baseFilter
	lowerBound *float64
	upperBound *float64
}

func newRangeFilter(precision *int, lower, upper *float64) *rangeFilter {
	return &rangeFilter{
		name:        FilterNameRange,
		windowSize:  DefaultWindowSize,
		precision:   precision,
		onlyNumbers: true,
		lowerBound:  lower,
		upperBound:  upper,
	}
}

func (f *rangeFilter) Name() string { return f.name }
func (f *rangeFilter) Reset()       { f.resetBase() }
func (f *rangeFilter) Apply(ts time.Time, val any) (any, bool, error) {
	return f.applyCommon(ts, val, func(fs filterState) (filterState, bool) {
		if f.upperBound != nil && fs.num > *f.upperBound {
			fs.num = *f.upperBound
			fs.isInt = false
		} else if f.lowerBound != nil && fs.num < *f.lowerBound {
			fs.num = *f.lowerBound
			fs.isInt = false
		}
		return fs, false
	})
}

type outlierFilter struct {
	baseFilter
	radius float64
}

func newOutlierFilter(windowSize int, radius float64, precision *int) *outlierFilter {
	return &outlierFilter{
		name:        FilterNameOutlier,
		windowSize:  windowSize,
		precision:   precision,
		storeRaw:    true,
		onlyNumbers: true,
		radius:      radius,
	}
}

func (f *outlierFilter) Name() string { return f.name }
func (f *outlierFilter) Reset()       { f.resetBase() }
func (f *outlierFilter) Apply(ts time.Time, val any) (any, bool, error) {
	return f.applyCommon(ts, val, func(fs filterState) (filterState, bool) {
		var med float64
		if len(f.states) > 0 {
			vals := make([]float64, len(f.states))
			for i, s := range f.states {
				vals[i] = s.num
			}
			slices.Sort(vals)
			mid := len(vals) / 2
			if len(vals)%2 == 1 {
				med = vals[mid]
			} else {
				med = (vals[mid-1] + vals[mid]) / 2.0
			}
		}
		if len(f.states) == f.windowSize && math.Abs(fs.num-med) > f.radius {
			fs.num = med
			fs.isInt = false
		}
		return fs, false
	})
}

type lowpassFilter struct {
	baseFilter
	timeConstant int
}

func newLowpassFilter(windowSize, timeConstant int, precision *int) *lowpassFilter {
	if precision == nil {
		p := DefaultPrecision
		precision = &p
	}
	return &lowpassFilter{
		name:         FilterNameLowpass,
		windowSize:   windowSize,
		precision:    precision,
		onlyNumbers:  true,
		timeConstant: timeConstant,
	}
}

func (f *lowpassFilter) Name() string { return f.name }
func (f *lowpassFilter) Reset()       { f.resetBase() }
func (f *lowpassFilter) Apply(ts time.Time, val any) (any, bool, error) {
	return f.applyCommon(ts, val, func(fs filterState) (filterState, bool) {
		if len(f.states) == 0 {
			return fs, false
		}
		newWeight := 1.0 / float64(f.timeConstant)
		prevWeight := 1.0 - newWeight
		prev := f.states[len(f.states)-1].num
		fs.num = prevWeight*prev + newWeight*fs.num
		fs.isInt = false
		return fs, false
	})
}

type timeSMAFilter struct {
	baseFilter
	timeWindow time.Duration
	lastLeak   *filterState
	queue      []filterState
	queueSum   float64
}

func newTimeSMAFilter(window time.Duration, precision *int) *timeSMAFilter {
	if precision == nil {
		p := DefaultPrecision
		precision = &p
	}
	return &timeSMAFilter{
		name:        FilterNameTimeSMA,
		windowSize:  0,
		precision:   precision,
		onlyNumbers: true,
		timeWindow:  window,
	}
}

func (f *timeSMAFilter) Name() string { return f.name }
func (f *timeSMAFilter) Reset()       { f.resetBase() }

func (f *timeSMAFilter) weighted(s, until filterState) float64 {
	return until.timestamp.Sub(s.timestamp).Seconds() * s.num
}

func (f *timeSMAFilter) leak(leftBoundary time.Time) {
	for len(f.queue) > 0 {
		if !f.queue[0].timestamp.Add(f.timeWindow).After(leftBoundary) {
			leaked := f.queue[0]
			f.queue = f.queue[1:]
			f.lastLeak = &leaked
			if len(f.queue) > 0 {
				f.queueSum -= f.weighted(leaked, f.queue[0])
			} else {
				f.queueSum = 0
			}
		} else {
			return
		}
	}
}

func (f *timeSMAFilter) Apply(ts time.Time, val any) (any, bool, error) {
	return f.applyCommon(ts, val, func(fs filterState) (filterState, bool) {
		f.leak(fs.timestamp)
		if len(f.queue) > 0 {
			f.queueSum += f.weighted(f.queue[len(f.queue)-1], fs)
		}
		f.queue = append(f.queue, fs)

		start := fs.timestamp.Add(-f.timeWindow)
		lead := f.queue[0]
		if f.lastLeak != nil {
			lead = *f.lastLeak
		}
		leadSeconds := f.queue[0].timestamp.Sub(start).Seconds()
		movingSum := leadSeconds*lead.num + f.queueSum
		fs.num = movingSum / f.timeWindow.Seconds()
		fs.isInt = false
		return fs, false
	})
}

type throttleFilter struct {
	baseFilter
}

func newThrottleFilter(windowSize int, precision *int) *throttleFilter {
	return &throttleFilter{
		name:        FilterNameThrottle,
		windowSize:  windowSize,
		precision:   precision,
		onlyNumbers: false,
	}
}

func (f *throttleFilter) Name() string { return f.name }
func (f *throttleFilter) Reset()       { f.resetBase() }
func (f *throttleFilter) Apply(ts time.Time, val any) (any, bool, error) {
	return f.applyCommon(ts, val, func(fs filterState) (filterState, bool) {
		if len(f.states) == 0 || len(f.states) == f.windowSize {
			f.states = nil
			return fs, false
		}
		return fs, true
	})
}

type timeThrottleFilter struct {
	baseFilter
	timeWindow    time.Duration
	lastEmittedAt time.Time
}

func newTimeThrottleFilter(window time.Duration, precision *int) *timeThrottleFilter {
	return &timeThrottleFilter{
		name:        FilterNameTimeThrottle,
		windowSize:  0,
		precision:   precision,
		onlyNumbers: false,
		timeWindow:  window,
	}
}

func (f *timeThrottleFilter) Name() string { return f.name }
func (f *timeThrottleFilter) Reset()       { f.resetBase() }

func (f *timeThrottleFilter) Apply(ts time.Time, val any) (any, bool, error) {
	return f.applyCommon(ts, val, func(fs filterState) (filterState, bool) {
		windowStart := fs.timestamp.Add(-f.timeWindow)
		if f.lastEmittedAt.IsZero() || !f.lastEmittedAt.After(windowStart) {
			f.lastEmittedAt = fs.timestamp
			return fs, false
		}
		return fs, true
	})
}

func buildFilter(cfg *pyval.Dict) (Filter, error) {
	name := strFromDict(cfg, ConfFilterName)
	var prec *int
	if raw, ok := cfg.GetStr(ConfFilterPrecision); ok && raw != nil {
		if n, ok := toInt(raw); ok {
			prec = &n
		}
	}
	switch name {
	case FilterNameRange:
		var lo, hi *float64
		if raw, ok := cfg.GetStr(ConfFilterLowerBound); ok && raw != nil {
			if f, ok := toFloat(raw); ok {
				lo = &f
			}
		}
		if raw, ok := cfg.GetStr(ConfFilterUpperBound); ok && raw != nil {
			if f, ok := toFloat(raw); ok {
				hi = &f
			}
		}
		return newRangeFilter(prec, lo, hi), nil
	case FilterNameOutlier:
		ws := DefaultWindowSize
		if raw, ok := cfg.GetStr(ConfFilterWindowSize); ok && raw != nil {
			if n, ok := toInt(raw); ok {
				ws = n
			}
		}
		rad := DefaultFilterRadius
		if raw, ok := cfg.GetStr(ConfFilterRadius); ok && raw != nil {
			if f, ok := toFloat(raw); ok {
				rad = f
			}
		}
		return newOutlierFilter(ws, rad, prec), nil
	case FilterNameLowpass:
		ws := DefaultWindowSize
		if raw, ok := cfg.GetStr(ConfFilterWindowSize); ok && raw != nil {
			if n, ok := toInt(raw); ok {
				ws = n
			}
		}
		tc := DefaultFilterTimeConstant
		if raw, ok := cfg.GetStr(ConfFilterTimeConstant); ok && raw != nil {
			if n, ok := toInt(raw); ok {
				tc = n
			}
		}
		if tc <= 0 {
			return nil, fmt.Errorf("lowpass time_constant must be positive, got %d", tc)
		}
		return newLowpassFilter(ws, tc, prec), nil
	case FilterNameTimeSMA:
		win, err := extractDuration(cfg, ConfFilterWindowSize)
		if err != nil {
			return nil, err
		}
		return newTimeSMAFilter(win, prec), nil
	case FilterNameThrottle:
		ws := DefaultWindowSize
		if raw, ok := cfg.GetStr(ConfFilterWindowSize); ok && raw != nil {
			if n, ok := toInt(raw); ok {
				ws = n
			}
		}
		return newThrottleFilter(ws, prec), nil
	case FilterNameTimeThrottle:
		win, err := extractDuration(cfg, ConfFilterWindowSize)
		if err != nil {
			return nil, err
		}
		return newTimeThrottleFilter(win, prec), nil
	default:
		return nil, fmt.Errorf("unknown filter %q", name)
	}
}

func extractDuration(cfg *pyval.Dict, key string) (time.Duration, error) {
	raw, ok := cfg.GetStr(key)
	if !ok || raw == nil {
		return 0, fmt.Errorf("missing %s", key)
	}
	if td, ok := raw.(pyval.TimeDelta); ok {
		return td.Duration(), nil
	}
	v, err := schema.TimePeriod(raw)
	if err != nil {
		return 0, err
	}
	return v.(pyval.TimeDelta).Duration(), nil
}

// SensorConfig configures a SensorFilter.
type SensorConfig struct {
	Name     string
	UniqueID string
	EntityID string
	Filters  []Filter
	Log      *slog.Logger
}

// Sensor implements HA's SensorFilter.
type Sensor struct {
	sensor.Entity

	entityID string
	filters  []Filter
	log      *slog.Logger

	mu           sync.Mutex
	state        any
	available    bool
	unit         *string
	icon         *string
	deviceClass  *string
	stateClass   *string
	unsub        func()
	unsubStarted func()
	stopped      bool
}

// NewSensor constructs a SensorFilter.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &Sensor{
		entityID:  cfg.EntityID,
		filters:   cfg.Filters,
		log:       cfg.Log,
		available: true,
	}
	s.Attr.ShouldPoll = entity.Set(false)
	if cfg.Name != "" {
		name := cfg.Name
		s.Attr.Name = entity.Set(&name)
	}
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	return s
}

// AddedToHass subscribes to source entity state changes once HA is started.
// shortcut: recorder history replay on startup is not wired.
func (s *Sensor) AddedToHass(_ context.Context) error {
	h := s.Hass()
	if h == nil {
		return nil
	}
	s.OnRemove(func() { s.stop() })

	startTracking := func() {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()

		unsub, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
			if ev.Data == nil {
				return
			}
			var ns *core.State
			if raw, ok := ev.Data.GetStr("new_state"); ok {
				ns, _ = raw.(*core.State)
			}
			s.updateState(ns, true)
		}, func(d *pyval.Dict) bool {
			if d == nil {
				return false
			}
			eid, _ := d.GetStr("entity_id")
			return eid == s.entityID
		})
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			unsub()
			return
		}
		s.unsub = unsub
		s.mu.Unlock()

		if st := h.States.Get(s.entityID); st != nil &&
			st.State != entity.StateUnknown && st.State != entity.StateUnavailable {
			s.updateState(st, true)
		}
	}

	if h.State() == core.StateRunning {
		startTracking()
	} else {
		unsubStart := h.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
			startTracking()
		})
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			unsubStart()
			return nil
		}
		s.unsubStarted = unsubStart
		s.mu.Unlock()
	}
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	s.stopped = true
	unsub := s.unsub
	unsubStart := s.unsubStarted
	s.unsub = nil
	s.unsubStarted = nil
	s.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	if unsubStart != nil {
		unsubStart()
	}
}

func (s *Sensor) updateState(ns *core.State, writeHA bool) {
	if ns == nil || ns.State == entity.StateUnknown {
		s.mu.Lock()
		s.state = nil
		s.mu.Unlock()
		entity.WriteState(s)
		return
	}
	if ns.State == entity.StateUnavailable {
		s.mu.Lock()
		s.available = false
		s.mu.Unlock()
		entity.WriteState(s)
		return
	}

	var newUnit *string
	if ns.Attributes != nil {
		if raw, ok := ns.Attributes.GetStr("unit_of_measurement"); ok {
			if u, ok := raw.(string); ok {
				newUnit = &u
			}
		}
	}

	icon := Icon
	var dc *string
	var sc *string
	if ns.Attributes != nil {
		if raw, ok := ns.Attributes.GetStr("icon"); ok {
			if ic, ok := raw.(string); ok && ic != "" {
				icon = ic
			}
		}
		if raw, ok := ns.Attributes.GetStr("device_class"); ok {
			if v, ok := raw.(string); ok && v != "" {
				dc = &v
			}
		}
		if raw, ok := ns.Attributes.GetStr("state_class"); ok {
			if v, ok := raw.(string); ok && v != "" {
				sc = &v
			}
		}
	}

	s.mu.Lock()
	s.available = true
	if !strPtrEqual(s.unit, newUnit) {
		for _, f := range s.filters {
			f.Reset()
		}
		if newUnit != nil {
			u := *newUnit
			s.unit = &u
		} else {
			s.unit = nil
		}
	}

	var cur any = ns.State
	ts := ns.LastUpdated.UTC()
	for _, f := range s.filters {
		out, skip, err := f.Apply(ts, cur)
		if err != nil {
			s.mu.Unlock()
			s.log.Error("Could not convert state to number", "entity_id", s.entityID, "state", ns.State)
			return
		}
		if skip {
			s.mu.Unlock()
			return
		}
		cur = out
	}
	s.state = cur
	s.icon = &icon
	s.deviceClass = dc
	s.stateClass = sc
	s.mu.Unlock()

	if writeHA {
		entity.WriteState(s)
	}
}

// Available implements entity.Entity.
func (s *Sensor) Available() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.available
}

// Icon implements entity.Entity.
func (s *Sensor) Icon() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.icon == nil {
		return nil
	}
	v := *s.icon
	return &v
}

// DeviceClass implements entity.Entity.
func (s *Sensor) DeviceClass() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deviceClass == nil {
		return nil
	}
	v := *s.deviceClass
	return &v
}

// StateClass implements sensor.Entity.
func (s *Sensor) StateClass() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stateClass == nil {
		return nil
	}
	v := *s.stateClass
	return &v
}

// NativeUnitOfMeasurement implements sensor.Entity.
func (s *Sensor) NativeUnitOfMeasurement() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unit == nil {
		return nil
	}
	v := *s.unit
	return &v
}

// NativeValue implements sensor.Entity.
func (s *Sensor) NativeValue() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	d := pyval.NewDict()
	d.Set(AttrEntityID, s.entityID)
	return d
}

// Integration manages YAML-configured filter sensors and the filter.reload service.
type Integration struct {
	o        Options
	mu       sync.Mutex
	reloadMu sync.Mutex
	once     sync.Once
	platform *entity.Platform
	sensors  []*Sensor
}

// Options configures the filter YAML integration.
type Options struct {
	Hass     *core.Hass
	Entities *entity.Manager
	Load     func() (*config.Config, error)
	Log      *slog.Logger
}

// New constructs a filter Integration.
func New(o Options) *Integration {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Integration{o: o}
}

func (in *Integration) ensureReloadService() {
	in.once.Do(func() {
		if in.o.Hass == nil {
			return
		}
		reloadSchema := schema.NewDict(schema.PreventExtra)
		in.o.Hass.Services.Register(Domain, "reload", &core.Service{
			Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
				v, err := reloadSchema.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(ctx context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
				in.Reload(ctx)
				return nil, nil
			},
		})
	})
}

func (in *Integration) sensorPlatform() *entity.Platform {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.platform != nil {
		return in.platform
	}
	c := in.o.Entities.Component(sensor.Domain)
	if c == nil {
		c = sensor.Setup(in.o.Entities)
	}
	in.platform = c.YAMLPlatform(Domain, 0, nil, nil)
	return in.platform
}

// AddPlatform adds a validated YAML sensor platform entry.
func (in *Integration) AddPlatform(ctx context.Context, valid *pyval.Dict) error {
	in.ensureReloadService()
	var filters []Filter
	if raw, ok := valid.GetStr(ConfFilters); ok {
		if list, ok := raw.(*pyval.List); ok {
			for _, it := range list.Items {
				fd, ok := it.(*pyval.Dict)
				if !ok {
					continue
				}
				f, err := buildFilter(fd)
				if err != nil {
					return err
				}
				filters = append(filters, f)
			}
		}
	}
	s := NewSensor(SensorConfig{
		Name:     strFromDict(valid, ConfName),
		UniqueID: strFromDict(valid, ConfUniqueID),
		EntityID: strFromDict(valid, ConfEntityID),
		Filters:  filters,
		Log:      in.o.Log,
	})

	plat := in.sensorPlatform()
	if err := plat.AddEntities(ctx, []entity.Entity{s}, false, nil); err != nil {
		return err
	}
	in.mu.Lock()
	in.sensors = append(in.sensors, s)
	in.mu.Unlock()
	return nil
}

// Reload reloads YAML-configured filter sensors.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("filter reload failed", "err", err)
		return
	}
	in.mu.Lock()
	old := in.sensors
	plat := in.platform
	in.sensors = nil
	in.mu.Unlock()

	for _, s := range old {
		s.stop()
		if plat != nil {
			if id := s.EntityBase().EntityID(); id != "" {
				plat.RemoveEntity(ctx, id)
			}
		}
	}

	for _, it := range cfg.PerPlatform(sensor.Domain) {
		v, err := schema.PlatformSchemaBase.Validate(it.Config)
		if err != nil {
			continue
		}
		d := v.(*pyval.Dict)
		p, _ := d.GetStr("platform")
		if p != Domain {
			continue
		}
		valid, err := ValidatePlatform(d)
		if err != nil {
			in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, sensor.Domain, ""))
			continue
		}
		if err := in.AddPlatform(ctx, valid); err != nil {
			in.o.Log.Error("filter reload add failed", "err", err)
		}
	}
}

func roundFloatHalfEven(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	scale := math.Pow10(digits)
	if math.IsInf(scale, 0) || scale == 0 {
		return v
	}
	return math.RoundToEven(v*scale) / scale
}

func strPtrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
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

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	}
	return 0, false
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
