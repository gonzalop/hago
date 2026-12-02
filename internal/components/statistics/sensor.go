package statistics

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/schema"
)

// Constants matching homeassistant/components/statistics/sensor.py.
const (
	DefaultName             = "Statistical characteristic"
	DefaultPrecision        = 2
	DefaultPercentile       = 50
	DefaultIcon             = "mdi:calculator"
	ServiceReload           = "reload"
	purgeCoalesceWindowSecs = 1.0
	attrAgeCoverageRatio    = "age_coverage_ratio"
	attrBufferUsageRatio    = "buffer_usage_ratio"
	attrSourceValueValid    = "source_value_valid"
)

// HasPlatform reports whether statistics provides a YAML platform for domain.
func HasPlatform(domain string) bool { return domain == sensor.Domain }

// entityIDValidator is cv.entity_id.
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

// ValidatePlatform validates a `sensor: - platform: statistics` entry.
func ValidatePlatform(cfg *pyval.Dict) (*pyval.Dict, error) {
	base := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
		schema.F(schema.Required("entity_id"), entityIDValidator),
		schema.F(schema.Default("name", DefaultName), schema.String),
		schema.F(schema.Optional("unique_id"), schema.String),
		schema.F(schema.Required("state_characteristic"), schema.String),
		schema.F(schema.Optional("sampling_size"), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1)}))),
		schema.F(schema.Optional("max_age"), schema.TimePeriod),
		schema.F(schema.Default("keep_last_sample", false), schema.Boolean),
		schema.F(schema.Default("precision", int64(DefaultPrecision)), schema.CoerceInt),
		schema.F(schema.Default("percentile", int64(DefaultPercentile)), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1), Max: int64(99)}))),
	)
	v, err := base.Validate(cfg)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)

	eid := strFromDict(d, "entity_id")
	dom, _, _ := strings.Cut(eid, ".")
	isBinary := dom == binarysensor.Domain
	ch := strFromDict(d, "state_characteristic")
	if (isBinary && binarySupport[ch] == nil) || (!isBinary && numericSupport[ch] == nil) {
		return nil, schema.Errorf(fmt.Sprintf("The configured characteristic '%s' is not supported for the configured source sensor", ch))
	}
	_, hasSize := d.GetStr("sampling_size")
	rawAge, hasAge := d.GetStr("max_age")
	if !hasSize && !hasAge {
		return nil, schema.Errorf("The sensor configuration must provide 'max_age' and/or 'sampling_size'")
	}
	if hasAge {
		if td, ok := rawAge.(pyval.TimeDelta); ok && td.Duration() <= 0 {
			return nil, schema.Errorf("'max_age' must be positive")
		}
	}
	if keep, _ := d.GetStr("keep_last_sample"); keep == true && !hasAge {
		return nil, schema.Errorf("The sensor configuration must provide 'max_age' if 'keep_last_sample' is True")
	}
	return d, nil
}

// Options configures Setup.
type Options struct {
	Entities *entity.Manager
	Recorder func() *recorder.Recorder
	Load     func() (*config.Config, error)
	Log      *slog.Logger
	Now      func() time.Time
}

// Integration manages running statistics sensors and statistics.reload.
type Integration struct {
	o          Options
	Components []string

	reloadMu sync.Mutex
	mu       sync.Mutex
	sensors  []*Sensor
	platform *entity.Platform
}

// Setup initializes the statistics integration and registers statistics.reload.
func Setup(o Options) *Integration {
	if o.Log == nil && o.Entities != nil && o.Entities.Hass() != nil {
		o.Log = o.Entities.Hass().Log
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	in := &Integration{o: o}
	if o.Entities != nil && o.Entities.Hass() != nil {
		reloadSchema := schema.NewDict(schema.PreventExtra)
		o.Entities.Hass().Services.Register(Domain, ServiceReload, &core.Service{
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
	}
	return in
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
		if !slices.Contains(in.Components, sensor.Domain) {
			in.Components = append(in.Components, sensor.Domain)
		}
	}
	if full := Domain + "." + sensor.Domain; !slices.Contains(in.Components, full) {
		in.Components = append(in.Components, full)
	}
	in.platform = c.YAMLPlatform(Domain, 0, nil, nil)
	return in.platform
}

// AddPlatform adds a validated `sensor: - platform: statistics` entry.
func (in *Integration) AddPlatform(ctx context.Context, conf *pyval.Dict) error {
	s := newSensor(conf, in.o)
	plat := in.sensorPlatform()
	if err := plat.AddEntities(ctx, []entity.Entity{s}, false, nil); err != nil {
		return err
	}
	in.mu.Lock()
	in.sensors = append(in.sensors, s)
	in.mu.Unlock()
	return nil
}

// Stop cancels all listeners and scheduled purge timers.
func (in *Integration) Stop() {
	in.mu.Lock()
	list := in.sensors
	in.sensors = nil
	in.mu.Unlock()
	for _, s := range list {
		s.stop()
	}
}

// Reload reloads `sensor: - platform: statistics` entries from configuration.yaml.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		if in.o.Log != nil {
			in.o.Log.Error("Failed to reload statistics configuration", "error", err)
		}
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
		pv, err := ValidatePlatform(d)
		if err != nil {
			if in.o.Log != nil {
				in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, sensor.Domain, ""))
			}
			continue
		}
		_ = in.AddPlatform(ctx, pv)
	}
}

// Sensor implements a Home Assistant StatisticsSensor.
type Sensor struct {
	sensor.Entity

	sourceEntityID string
	isBinary       bool
	characteristic string
	statFn         statFunc
	maxBufferSize  int // 0 means unbounded
	maxAgeSecs     float64
	hasMaxAge      bool
	keepLast       bool
	precision      int
	percentile     int
	opts           Options

	mu          sync.Mutex
	samples     []sample
	available   atomic.Bool
	extraAttrs  map[string]any
	unsubChange func()
	unsubReport func()
	purgeTimer  *time.Timer
	stopped     bool
}

func newSensor(conf *pyval.Dict, opts Options) *Sensor {
	srcID := strings.ToLower(strFromDict(conf, "entity_id"))
	dom, _, _ := strings.Cut(srcID, ".")
	isBinary := dom == binarysensor.Domain
	ch := strFromDict(conf, "state_characteristic")
	var fn statFunc
	if isBinary {
		fn = binarySupport[ch]
	} else {
		fn = numericSupport[ch]
	}
	s := &Sensor{
		sourceEntityID: srcID,
		isBinary:       isBinary,
		characteristic: ch,
		statFn:         fn,
		precision:      DefaultPrecision,
		percentile:     DefaultPercentile,
		opts:           opts,
		extraAttrs:     map[string]any{},
	}
	if v, ok := conf.GetStr("sampling_size"); ok {
		if n, ok := v.(int64); ok && n > 0 {
			s.maxBufferSize = int(n)
		}
	}
	if v, ok := conf.GetStr("max_age"); ok {
		if td, ok := v.(pyval.TimeDelta); ok {
			s.maxAgeSecs = td.Duration().Seconds()
			s.hasMaxAge = true
		}
	}
	if v, ok := conf.GetStr("keep_last_sample"); ok {
		if b, ok := v.(bool); ok {
			s.keepLast = b
		}
	}
	if v, ok := conf.GetStr("precision"); ok {
		if n, ok := v.(int64); ok {
			s.precision = int(n)
		}
	}
	if v, ok := conf.GetStr("percentile"); ok {
		if n, ok := v.(int64); ok {
			s.percentile = int(n)
		}
	}

	name := strFromDict(conf, "name")
	if name == "" {
		name = DefaultName
	}
	icon := DefaultIcon
	s.Attr.Name = entity.Set(&name)
	s.Attr.Icon = entity.Set(&icon)
	s.Attr.ShouldPoll = entity.Set(false)
	if uid := strFromDict(conf, "unique_id"); uid != "" {
		s.Attr.UniqueID = &uid
	}
	return s
}

// Available reports whether the statistics sensor is available.
func (s *Sensor) Available() bool {
	return s.available.Load()
}

// AddedToHass initializes from recorder history (if available) and subscribes
// to source entity state_changed and state_reported events.
func (s *Sensor) AddedToHass(ctx context.Context) error {
	if err := s.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	s.initFromRecorder(ctx)

	h := s.opts.Entities.Hass()
	if h == nil {
		return nil
	}
	filter := func(d *pyval.Dict) bool {
		id, _ := d.GetStr("entity_id")
		return strings.EqualFold(pyval.Str(id), s.sourceEntityID)
	}
	unsubChange, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		ns, _ := ev.Data.GetStr("new_state")
		st, ok := ns.(*core.State)
		if !ok || st == nil {
			return
		}
		s.handleNewState(st, float64(st.LastUpdated.UnixNano())/1e9)
	}, filter)
	unsubReport, _ := h.Bus.Listen(core.EventStateReported, func(ev *core.Event) {
		ns, _ := ev.Data.GetStr("new_state")
		st, ok := ns.(*core.State)
		if !ok || st == nil {
			return
		}
		ts := float64(st.LastReported().UnixNano()) / 1e9
		if lr, ok := ev.Data.GetStr("last_reported"); ok {
			if t, ok := lr.(time.Time); ok {
				ts = float64(t.UnixNano()) / 1e9
			}
		}
		s.handleNewState(st, ts)
	}, filter)

	s.mu.Lock()
	s.unsubChange = unsubChange
	s.unsubReport = unsubReport
	s.mu.Unlock()
	return nil
}

// Update re-runs purge and value recalculation (for homeassistant.update_entity).
func (s *Sensor) Update(_ context.Context) error {
	s.mu.Lock()
	s.purgeUpdateAndScheduleLocked()
	s.mu.Unlock()
	entity.WriteState(s)
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	s.stopped = true
	if s.purgeTimer != nil {
		s.purgeTimer.Stop()
		s.purgeTimer = nil
	}
	uc, ur := s.unsubChange, s.unsubReport
	s.unsubChange, s.unsubReport = nil, nil
	s.mu.Unlock()
	if uc != nil {
		uc()
	}
	if ur != nil {
		ur()
	}
}

func (s *Sensor) initFromRecorder(ctx context.Context) {
	var rec *recorder.Recorder
	if s.opts.Recorder != nil {
		rec = s.opts.Recorder()
	}
	if rec != nil {
		now := s.opts.Now().UTC()
		var start time.Time
		if s.hasMaxAge {
			start = now.Add(-time.Duration(s.maxAgeSecs*float64(time.Second)) - time.Microsecond)
		} else {
			start = time.Unix(0, 0).UTC()
		}
		if byEnt, err := rec.StateChangesDuringPeriod(ctx, start, time.Time{}, s.sourceEntityID, false, true, s.maxBufferSize, false); err == nil {
			if hist := byEnt[s.sourceEntityID]; len(hist) > 0 {
				s.mu.Lock()
				for _, st := range slices.Backward(hist) {

					s.addStateLocked(st, float64(st.LastReported().UnixNano())/1e9)
				}
				s.purgeUpdateAndScheduleLocked()
				s.mu.Unlock()
				entity.WriteState(s)
				return
			}
		}
	}
	// If no recorder history (or recorder not running), seed from current state if present.
	if h := s.opts.Entities.Hass(); h != nil {
		if st := h.States.Get(s.sourceEntityID); st != nil {
			s.handleNewState(st, float64(st.LastReported().UnixNano())/1e9)
			return
		}
	}
	s.mu.Lock()
	s.purgeUpdateAndScheduleLocked()
	s.mu.Unlock()
}

func (s *Sensor) handleNewState(st *core.State, ts float64) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.addStateLocked(st, ts)
	s.purgeUpdateAndScheduleLocked()
	s.mu.Unlock()
	entity.WriteState(s)
}

func (s *Sensor) addStateLocked(st *core.State, ts float64) {
	s.available.Store(st.State != entity.StateUnavailable)
	if st.State == entity.StateUnavailable {
		s.extraAttrs[attrSourceValueValid] = nil
		return
	}
	if st.State == entity.StateUnknown || st.State == "" {
		s.extraAttrs[attrSourceValueValid] = false
		return
	}
	var smp sample
	smp.ageSecs = ts
	if s.isBinary {
		switch st.State {
		case "on":
			smp.bin = true
		case "off":
			smp.bin = false
		default:
			s.extraAttrs[attrSourceValueValid] = false
			return
		}
	} else {
		f, err := strconv.ParseFloat(st.State, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			s.extraAttrs[attrSourceValueValid] = false
			if s.opts.Log != nil {
				s.opts.Log.Error("statistics: parsing error; expected number", "entity_id", s.EntityID(), "state", st.State)
			}
			return
		}
		smp.num = f
	}
	s.samples = append(s.samples, smp)
	if s.maxBufferSize > 0 && len(s.samples) > s.maxBufferSize {
		s.samples = s.samples[len(s.samples)-s.maxBufferSize:]
	}
	s.extraAttrs[attrSourceValueValid] = true
	s.applyDerivedMeta(st)
}

func (s *Sensor) applyDerivedMeta(st *core.State) {
	unit := s.calculateUnit(st)
	dc := s.calculateDeviceClass(st, unit)
	var sc *string
	if !statsNotANumber[s.characteristic] {
		m := sensor.StateClassMeasurement
		sc = &m
	}
	s.Mutate(func() {
		s.AttrNativeUnitOfMeasurement = entity.Set(unit)
		s.Attr.DeviceClass = entity.Set(dc)
		s.AttrStateClass = entity.Set(sc)
	})
}

func (s *Sensor) calculateUnit(st *core.State) *string {
	var baseUnit string
	if st.Attributes != nil {
		if u, ok := st.Attributes.GetStr("unit_of_measurement"); ok && u != nil {
			baseUnit = pyval.Str(u)
		}
	}
	var unit string
	switch {
	case s.isBinary && statsBinaryPercentage[s.characteristic]:
		unit = "%"
	case baseUnit == "":
		return nil
	case statsNumericRetainUnit[s.characteristic]:
		unit = baseUnit
	case statsNotANumber[s.characteristic],
		s.characteristic == StatCount,
		s.characteristic == StatCountBinaryOn,
		s.characteristic == StatCountBinaryOff:
		return nil
	case s.characteristic == StatVariance:
		unit = baseUnit + "²"
	case s.characteristic == StatChangeSample:
		unit = baseUnit + "/sample"
	case s.characteristic == StatChangeSecond:
		unit = baseUnit + "/s"
	default:
		return nil
	}
	return &unit
}

func (s *Sensor) calculateDeviceClass(st *core.State, unit *string) *string {
	if statsDatetime[s.characteristic] {
		ts := sensor.DeviceClassTimestamp
		return &ts
	}
	if !statsNumericRetainUnit[s.characteristic] || st.Attributes == nil {
		return nil
	}
	dcVal, ok := st.Attributes.GetStr("device_class")
	if !ok || dcVal == nil {
		return nil
	}
	dc := pyval.Str(dcVal)
	if !slices.Contains(sensor.DeviceClasses, dc) {
		return nil
	}
	if classes, ok := sensor.DeviceClassStateClasses[dc]; ok && len(classes) > 0 {
		if !slices.Contains(classes, sensor.StateClassMeasurement) {
			return nil
		}
	}
	units, ok := sensor.DeviceClassUnits[dc]
	if !ok {
		return nil
	}
	unitMatch := false
	for _, u := range units {
		if (u == nil && unit == nil) || (u != nil && unit != nil && *u == *unit) {
			unitMatch = true
			break
		}
	}
	if !unitMatch {
		return nil
	}
	return &dc
}

func (s *Sensor) purgeOldStatesLocked() {
	if !s.hasMaxAge {
		return
	}
	nowSecs := float64(s.opts.Now().UnixNano()) / 1e9
	for len(s.samples) > 0 && (nowSecs-s.samples[0].ageSecs) > s.maxAgeSecs {
		if s.keepLast && len(s.samples) == 1 {
			break
		}
		s.samples = s.samples[1:]
	}
}

func (s *Sensor) nextPurgeTimestampLocked() (float64, bool) {
	if len(s.samples) == 0 || !s.hasMaxAge {
		return 0, false
	}
	if s.keepLast && len(s.samples) == 1 {
		return 0, false
	}
	windowEnd := s.samples[0].ageSecs + purgeCoalesceWindowSecs
	lastAge := s.samples[0].ageSecs
	for _, smp := range s.samples {
		if smp.ageSecs > windowEnd {
			break
		}
		if smp.ageSecs > lastAge {
			lastAge = smp.ageSecs
		}
	}
	return lastAge + s.maxAgeSecs, true
}

func (s *Sensor) purgeUpdateAndScheduleLocked() {
	if s.hasMaxAge {
		s.purgeOldStatesLocked()
	}

	if s.maxBufferSize > 0 {
		s.extraAttrs[attrBufferUsageRatio] = roundFloat(float64(len(s.samples))/float64(s.maxBufferSize), 2)
	}
	if s.hasMaxAge && s.maxAgeSecs > 0 {
		if len(s.samples) >= 1 {
			span := s.samples[len(s.samples)-1].ageSecs - s.samples[0].ageSecs
			s.extraAttrs[attrAgeCoverageRatio] = roundFloat(span/s.maxAgeSecs, 2)
		} else {
			s.extraAttrs[attrAgeCoverageRatio] = int64(0)
		}
	}

	val := s.statFn(s.samples, s.percentile)
	if !statsNotANumber[s.characteristic] && val != nil {
		if f, ok := val.(float64); ok {
			rounded := roundFloat(f, s.precision)
			if s.precision == 0 {
				val = int64(rounded)
			} else {
				val = rounded
			}
		}
	}

	extra := pyval.NewDict()
	for k, v := range s.extraAttrs {
		_ = extra.Set(k, v)
	}
	s.Mutate(func() {
		s.AttrNativeValue = val
		s.Attr.ExtraStateAttributes = entity.Set(extra)
	})

	if s.purgeTimer != nil {
		s.purgeTimer.Stop()
		s.purgeTimer = nil
	}
	if !s.stopped {
		if nextTS, ok := s.nextPurgeTimestampLocked(); ok {
			nowSecs := float64(s.opts.Now().UnixNano()) / 1e9
			wait := time.Duration(math.Max(0.001, nextTS-nowSecs) * float64(time.Second))
			s.purgeTimer = time.AfterFunc(wait, func() {
				s.mu.Lock()
				if s.stopped {
					s.mu.Unlock()
					return
				}
				s.purgeTimer = nil
				s.purgeUpdateAndScheduleLocked()
				s.mu.Unlock()
				entity.WriteState(s)
			})
		}
	}
}

func roundFloat(v float64, precision int) float64 {
	if precision <= 0 {
		return math.RoundToEven(v)
	}
	pow := math.Pow10(precision)
	return math.RoundToEven(v*pow) / pow
}

func strFromDict(d *pyval.Dict, key string) string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	return pyval.Str(v)
}
