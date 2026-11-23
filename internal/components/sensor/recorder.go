package sensor

import (
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

// The sensor recorder platform (sensor/recorder.py): the 5-minute
// statistics of the sensors with a state class.

const loggerRecorder = "homeassistant.components.sensor.recorder"

// linkDevStatistics is LINK_DEV_STATISTICS.
const linkDevStatistics = "https://my.home-assistant.io/redirect/developer_statistics"

// statisticsConfig is _StatisticsConfig.
type statisticsConfig struct {
	mean, min, max, sum bool
	meanType            recorder.MeanType
}

// defaultStatistics is DEFAULT_STATISTICS.
var defaultStatistics = map[string]statisticsConfig{
	StateClassMeasurement:      {mean: true, min: true, max: true, meanType: recorder.MeanArithmetic},
	StateClassMeasurementAngle: {mean: true, meanType: recorder.MeanCircular},
	StateClassTotal:            {sum: true},
	StateClassTotalIncreasing:  {sum: true},
}

// equivalentUnits is EQUIVALENT_UNITS.
var equivalentUnits = func() map[string]string {
	m := map[string]string{
		"BTU/(h×ft²)": "BTU/(h⋅ft²)",
		"dBa":         "dBA",
		"RPM":         "rpm",
		"ft3":         "ft³",
		"m3":          "m³",
		"ft³/m":       "ft³/min",
	}
	maps.Copy(m, AmbiguousUnits)
	return m
}()

// RecorderPlatform is the sensor's recorder platform; the warnings it
// logs once per entity are kept here (HA: in hass.data).
type RecorderPlatform struct {
	h   *core.Hass
	r   *recorder.Recorder
	log *slog.Logger
	// sourceDomain is entity_sources' domain of an entity ("" when none).
	sourceDomain func(entityID string) string

	mu                                                            sync.Mutex
	seenDip, warnDip, warnNegative, warnUnsupported, warnUnstable map[string]bool
	warnMeanChanged                                               map[string]bool
	// issues is where update_statistics_issues creates its issues.
	issues *registry.IssueRegistry
}

// NewRecorderPlatform returns the platform; sourceDomain may be nil.
func NewRecorderPlatform(h *core.Hass, r *recorder.Recorder, log *slog.Logger, sourceDomain func(string) string) *RecorderPlatform {
	if sourceDomain == nil {
		sourceDomain = func(string) string { return "" }
	}
	return &RecorderPlatform{h: h, r: r, log: log, sourceDomain: sourceDomain, seenDip: map[string]bool{},
		warnDip: map[string]bool{}, warnNegative: map[string]bool{}, warnUnsupported: map[string]bool{},
		warnUnstable: map[string]bool{}, warnMeanChanged: map[string]bool{}}
}

// once reports whether id is new to the set, adding it.
func (p *RecorderPlatform) once(set map[string]bool, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if set[id] {
		return false
	}
	set[id] = true
	return true
}

// hashable is _is_hashable for an attribute value.
func hashable(v any) bool {
	switch v.(type) {
	case *pyval.List, *pyval.Dict:
		return false
	}
	return true
}

// unitAttr is the unit_of_measurement of attributes: ok is false for a
// value that cannot be a unit.
//
// shortcut: a unit that is not a string counts as unhashable (HA keeps a
// hashable one, such as a number, as the statistics' unit).
func unitAttr(attrs *pyval.Dict) (*string, bool) {
	v, _ := attrs.GetStr("unit_of_measurement")
	switch x := v.(type) {
	case nil:
		return nil, true
	case string:
		return &x, true
	}
	return nil, false
}

// deviceClassAttr is the device_class of attributes (nil: none or not a
// string, which no converter has).
func deviceClassAttr(attrs *pyval.Dict) (*string, bool) {
	v, _ := attrs.GetStr("device_class")
	if s, ok := v.(string); ok {
		return &s, true
	}
	return nil, hashable(v)
}

// parseStateClass is _parse_state_class.
func parseStateClass(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || !slices.Contains(StateClasses, s) {
		return "", false
	}
	return s, true
}

// sensorStates is _get_sensor_states.
func (p *RecorderPlatform) sensorStates() []*core.State {
	filter := p.r.EntityFilter()
	var out []*core.State
	for _, s := range p.h.States.All(Domain) {
		v, _ := s.Attributes.GetStr("state_class")
		if !pyval.Truthy(v) {
			continue
		}
		if _, ok := parseStateClass(v); !ok {
			continue
		}
		if _, ok := unitAttr(s.Attributes); !ok {
			continue
		}
		if _, ok := deviceClassAttr(s.Attributes); !ok {
			continue
		}
		if filter != nil && !filter(s.EntityID) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func stateClassOf(s *core.State) string {
	v, _ := s.Attributes.GetStr("state_class")
	c, _ := v.(string)
	return c
}

type fstate struct {
	v float64
	s *core.State
}

func seconds(d time.Duration) float64 { return float64(d/time.Microsecond) / 1e6 }

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// timeWeightedArithmeticMean is _time_weighted_arithmetic_mean.
func timeWeightedArithmeticMean(fs []fstate, start, end time.Time) float64 {
	var old float64
	var oldStart time.Time
	first := true
	acc := 0.0
	for _, f := range fs {
		st := maxTime(f.s.LastUpdated, start)
		if first {
			start = st
		} else {
			acc += old * seconds(st.Sub(oldStart))
		}
		old, oldStart, first = f.v, st, false
	}
	if !first {
		acc += old * seconds(end.Sub(oldStart))
	}
	return acc / seconds(end.Sub(start))
}

// timeWeightedCircularMean is _time_weighted_circular_mean.
func timeWeightedCircularMean(fs []fstate, start, end time.Time) (float64, float64) {
	var old float64
	var oldStart time.Time
	first := true
	var values [][2]float64
	for _, f := range fs {
		st := maxTime(f.s.LastUpdated, start)
		if !first {
			values = append(values, [2]float64{old, seconds(st.Sub(oldStart))})
		}
		old, oldStart, first = f.v, st, false
	}
	if !first {
		values = append(values, [2]float64{old, seconds(end.Sub(oldStart))})
	}
	return recorder.WeightedCircularMean(values)
}

func unitKey(u *string) string {
	if u == nil {
		return "\x00None"
	}
	return *u
}

// unitSetRepr is the repr of a set of units (sorted: HA's order is the
// set's).
func unitSetRepr(us []*string) string {
	var parts []string
	for _, u := range us {
		if u == nil {
			parts = append(parts, "None")
		} else {
			parts = append(parts, pyval.Repr(*u))
		}
	}
	slices.Sort(parts)
	return "{" + strings.Join(parts, ", ") + "}"
}

// distinctUnits is _get_units.
func distinctUnits(fs []fstate) []*string {
	seen := map[string]bool{}
	var out []*string
	for _, f := range fs {
		u, _ := unitAttr(f.s.Attributes)
		if k := unitKey(u); !seen[k] {
			seen[k] = true
			out = append(out, u)
		}
	}
	return out
}

// equivalent is _equivalent_units.
func equivalent(us []*string) bool {
	if len(us) == 1 {
		return true
	}
	seen := map[string]bool{}
	for _, u := range us {
		k := unitKey(u)
		if u != nil {
			if e, ok := equivalentUnits[*u]; ok {
				k = e
			}
		}
		seen[k] = true
	}
	return len(seen) == 1
}

// floatStates is _entity_history_to_float_and_state.
func floatStates(history []*core.State) []fstate {
	var out []fstate
	for _, s := range history {
		f, err := pyval.ParseFloat(s.State)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			continue
		}
		if _, ok := unitAttr(s.Attributes); !ok {
			continue
		}
		out = append(out, fstate{f, s})
	}
	return out
}

// unitClassFor is _get_unit_class.
func unitClassFor(deviceClass, unit *string) *string {
	if deviceClass != nil {
		if c := UnitConverters[*deviceClass]; c != nil && c.IsValid(unit) {
			return &c.UnitClass
		}
	}
	if c := recorder.StatisticUnitConverter(unit); c != nil {
		return &c.UnitClass
	}
	return nil
}

// normalizeStates is _normalize_states: the unit class and unit of the
// statistics, and the states converted to that unit.
func (p *RecorderPlatform) normalizeStates(old map[string]recorder.MetaEntry, fs []fstate, entityID string) (
	*string, *string, []fstate, error) {
	stateUnit, _ := unitAttr(fs[0].s.Attributes)
	deviceClass, _ := deviceClassAttr(fs[0].s.Attributes)
	oldMeta, seen := old[entityID]
	var statisticsUnit, unitClass *string
	if !seen {
		statisticsUnit = stateUnit
		unitClass = unitClassFor(deviceClass, stateUnit)
	} else {
		statisticsUnit = oldMeta.Meta.Unit
		unitClass = oldMeta.Meta.UnitClass
		if nc := unitClassFor(deviceClass, stateUnit); !eqStr(nc, unitClass) {
			if conv := recorder.UnitClassConverter(nc); conv != nil && conv.IsValid(stateUnit) && conv.IsValid(statisticsUnit) {
				unitClass = nc
			}
		}
	}
	conv := recorder.UnitClassConverter(unitClass)
	if conv == nil {
		all := distinctUnits(fs)
		if !equivalent(all) {
			if p.once(p.warnUnstable, entityID) {
				extra := ""
				if seen {
					extra = " and matches the unit of already compiled statistics (" + units.Str(oldMeta.Meta.Unit) + ")"
				}
				p.log.Warn(fmt.Sprintf("The unit of %s is changing, got multiple %s, generation of long term statistics "+
					"will be suppressed unless the unit is stable%s. Go to %s to fix this", entityID, unitSetRepr(all), extra,
					linkDevStatistics), "logger", loggerRecorder)
			}
			return nil, nil, nil, nil
		}
		if !eqStr(stateUnit, statisticsUnit) {
			unitClass = unitClassFor(deviceClass, stateUnit)
		}
		return unitClass, stateUnit, fs, nil
	}
	var valid []fstate
	var convert func(*float64) *float64
	var lastUnit *string
	haveLast := false
	for _, f := range fs {
		u, _ := unitAttr(f.s.Attributes)
		if !conv.IsValid(u) {
			if p.once(p.warnUnsupported, entityID) {
				p.log.Warn(fmt.Sprintf("The unit of %s (%s) cannot be converted to the unit of previously compiled statistics "+
					"(%s). Generation of long term statistics will be suppressed unless the unit changes back to %s or a "+
					"compatible unit. Go to %s to fix this", entityID, units.Str(u), units.Str(statisticsUnit),
					units.Str(statisticsUnit), linkDevStatistics), "logger", loggerRecorder)
			}
			continue
		}
		if !haveLast || !eqStr(u, lastUnit) {
			if eqStr(u, statisticsUnit) {
				convert = nil
			} else {
				fn, err := conv.FactoryAllowNone(u, statisticsUnit)
				if err != nil {
					return nil, nil, nil, err
				}
				convert = fn
			}
			lastUnit, haveLast = u, true
		}
		v := f.v
		if convert != nil {
			c := convert(&v)
			if c == nil {
				// A value that cannot be converted (0 between inverse
				// units).
				continue
			}
			v = *c
		}
		valid = append(valid, fstate{v, f.s})
	}
	return unitClass, statisticsUnit, valid, nil
}

// suggestReportIssue is _suggest_report_issue.
func (p *RecorderPlatform) suggestReportIssue(entityID string) string {
	tracker := "https://github.com/home-assistant/core/issues?q=is%3Aopen+is%3Aissue"
	if d := p.sourceDomain(entityID); d != "" {
		tracker += "+label%3A%22integration%3A+" + d + "%22"
	}
	return "create a bug report at " + tracker
}

func fromIntegration(domain string) string {
	if domain == "" {
		return ""
	}
	return "from integration " + domain + " "
}

// warnDip is warn_dip: logged at the second dip.
func (p *RecorderPlatform) warnDipOnce(entityID string, s *core.State, previous float64) {
	if p.once(p.seenDip, entityID) {
		return
	}
	if !p.once(p.warnDip, entityID) {
		return
	}
	domain := p.sourceDomain(entityID)
	if domain == "energy" || domain == "growatt_server" || domain == "solaredge" {
		return
	}
	p.log.Warn(fmt.Sprintf("Entity %s %shas state class %s, but its state is not strictly increasing. Triggered by state %s "+
		"(previous state: %s) with last_updated set to %s. Please %s", entityID, fromIntegration(domain),
		StateClassTotalIncreasing, s.State, pyval.Repr(previous), core.IsoFormat(s.LastUpdated), p.suggestReportIssue(entityID)),
		"logger", loggerRecorder)
}

// warnNegativeOnce is warn_negative.
func (p *RecorderPlatform) warnNegativeOnce(entityID string, s *core.State) {
	if !p.once(p.warnNegative, entityID) {
		return
	}
	domain := p.sourceDomain(entityID)
	p.log.Warn(fmt.Sprintf("Entity %s %shas state class %s, but its state is negative. Triggered by state %s with "+
		"last_updated set to %s. Please %s", entityID, fromIntegration(domain), StateClassTotalIncreasing, s.State,
		core.IsoFormat(s.LastUpdated), p.suggestReportIssue(entityID)), "logger", loggerRecorder)
}

// ResetDetected is reset_detected for the energy cost sensors: whether
// f is a reset of the meter after previous, negative being HA's
// HomeAssistantError.
func (p *RecorderPlatform) ResetDetected(entityID string, f float64, previous *float64, s *core.State) (reset, negative bool) {
	return p.resetDetected(entityID, f, previous, s)
}

// resetDetected is reset_detected; negative is HA's HomeAssistantError
// (the state is skipped).
func (p *RecorderPlatform) resetDetected(entityID string, f float64, previous *float64, s *core.State) (reset, negative bool) {
	if previous == nil {
		return false, false
	}
	if 0.9**previous <= f && f < *previous {
		p.warnDipOnce(entityID, s, *previous)
	}
	if f < 0 {
		p.warnNegativeOnce(entityID, s)
		return false, true
	}
	return f < 0.9**previous, false
}

// lastResetISO is _last_reset_as_utc_isoformat.
func (p *RecorderPlatform) lastResetISO(attrs *pyval.Dict, entityID string) *string {
	v, ok := attrs.GetStr("last_reset")
	if !ok || v == nil {
		return nil
	}
	if s, isStr := v.(string); isStr {
		if dt, ok := dtutil.ParseDatetime(s); ok {
			var t time.Time
			if dt.Naive() {
				w := dt.Wall()
				t = time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), p.h.TimeZone())
			} else {
				t = dt.Instant()
			}
			iso := core.IsoFormat(t.UTC())
			return &iso
		}
	}
	p.log.Warn(fmt.Sprintf("Ignoring invalid last reset '%s' for %s", pyval.Str(v), entityID), "logger", loggerRecorder)
	return nil
}

func isoOrNone(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}

func floatOrNone(f *float64) string {
	if f == nil {
		return "None"
	}
	return pyval.Repr(*f)
}

// CompileStatistics is compile_statistics.
func (p *RecorderPlatform) CompileStatistics(sess *recorder.Session, start, end time.Time) (
	*recorder.PlatformCompiledStatistics, error) {
	states := p.sensorStates()
	wanted := map[string]statisticsConfig{}
	var fullIDs, sigIDs []string
	for _, s := range states {
		w := defaultStatistics[stateClassOf(s)]
		wanted[s.EntityID] = w
		if w.sum {
			fullIDs = append(fullIDs, s.EntityID)
		} else {
			sigIDs = append(sigIDs, s.EntityID)
		}
	}
	history := map[string][]*core.State{}
	from := start.Add(-time.Microsecond)
	if len(fullIDs) > 0 {
		h, err := sess.FullSignificantStates(from, end, fullIDs, false)
		if err != nil {
			return nil, err
		}
		history = h
	}
	if len(sigIDs) > 0 {
		h, err := sess.FullSignificantStates(from, end, sigIDs, true)
		if err != nil {
			return nil, err
		}
		maps.Copy(history, h)
	}
	withFloats := map[string][]fstate{}
	var ids []string
	for _, s := range states {
		hist, ok := history[s.EntityID]
		if !ok {
			// Without recent changes the state may already be purged.
			if s.LastChanged.Before(end) {
				hist = []*core.State{s}
			}
		}
		if len(hist) == 0 {
			continue
		}
		fs := floatStates(hist)
		if len(fs) == 0 {
			continue
		}
		withFloats[s.EntityID] = fs
		ids = append(ids, s.EntityID)
	}
	old, err := sess.Metadata(ids)
	if err != nil {
		return nil, err
	}
	type item struct {
		entityID, stateClass string
		unitClass, unit      *string
		fs                   []fstate
	}
	var todo []item
	var toQuery []string
	for _, s := range states {
		fs, ok := withFloats[s.EntityID]
		if !ok {
			continue
		}
		unitClass, unit, valid, err := p.normalizeStates(old, fs, s.EntityID)
		if err != nil {
			return nil, err
		}
		if len(valid) == 0 {
			continue
		}
		todo = append(todo, item{s.EntityID, stateClassOf(s), unitClass, unit, valid})
		if wanted[s.EntityID].sum {
			toQuery = append(toQuery, s.EntityID)
		}
	}
	lastStats, err := sess.LatestShortTermStatistics(toQuery, recorder.TypeLastReset|recorder.TypeState|recorder.TypeSum, old)
	if err != nil {
		return nil, err
	}
	var result []recorder.StatisticResult
	for _, it := range todo {
		w := wanted[it.entityID]
		meanType := recorder.MeanNone
		if w.mean {
			meanType = w.meanType
		}
		if o, ok := old[it.entityID]; ok {
			if !equivalent(distinct(o.Meta.Unit, it.unit)) {
				if p.once(p.warnUnstable, it.entityID) {
					p.log.Warn(fmt.Sprintf("The unit of %s (%s) cannot be converted to the unit of previously compiled "+
						"statistics (%s). Generation of long term statistics will be suppressed unless the unit changes back "+
						"to %s or a compatible unit. Go to %s to fix this", it.entityID, units.Str(it.unit), units.Str(o.Meta.Unit),
						units.Str(o.Meta.Unit), linkDevStatistics), "logger", loggerRecorder)
				}
				continue
			}
			if meanType != recorder.MeanNone && o.Meta.MeanType != recorder.MeanNone && meanType != o.Meta.MeanType {
				if p.once(p.warnMeanChanged, it.entityID) {
					p.log.Warn(fmt.Sprintf("The statistics mean algorithm for %s have changed from %s to %s. Generation of "+
						"long term statistics will be suppressed unless it changes back or go to %s to delete the old "+
						"statistics", it.entityID, o.Meta.MeanType, meanType, linkDevStatistics), "logger", loggerRecorder)
				}
				continue
			}
		}
		meta := recorder.StatisticMetaData{MeanType: meanType, HasSum: w.sum, Source: recorder.Domain,
			StatisticID: it.entityID, UnitClass: it.unitClass, Unit: it.unit}
		stat := recorder.StatisticData{Start: start}
		if w.max {
			m := it.fs[0].v
			for _, f := range it.fs[1:] {
				if f.v > m {
					m = f.v
				}
			}
			stat.Max = &m
		}
		if w.min {
			m := it.fs[0].v
			for _, f := range it.fs[1:] {
				if f.v < m {
					m = f.v
				}
			}
			stat.Min = &m
		}
		switch meanType {
		case recorder.MeanArithmetic:
			m := timeWeightedArithmeticMean(it.fs, start, end)
			stat.Mean = &m
		case recorder.MeanCircular:
			m, wt := timeWeightedCircularMean(it.fs, start, end)
			stat.Mean, stat.MeanWeight = &m, &wt
		}
		if w.sum && !p.sum(it.entityID, it.stateClass, it.fs, lastStats, &stat) {
			continue
		}
		result = append(result, recorder.StatisticResult{Meta: meta, Stat: stat})
	}
	return &recorder.PlatformCompiledStatistics{Stats: result, CurrentMetadata: old}, nil
}

func distinct(a, b *string) []*string {
	if eqStr(a, b) {
		return []*string{a}
	}
	return []*string{a, b}
}

// sum is the sum part of compile_statistics: false when there is no
// valid update.
func (p *RecorderPlatform) sum(entityID, stateClass string, fs []fstate, lastStats map[string][]recorder.StatisticsRow,
	stat *recorder.StatisticData) bool {
	var lastReset, oldLastReset *string
	var newState, oldState *float64
	sum := 0.0
	if rows, ok := lastStats[entityID]; ok && len(rows) > 0 {
		last := rows[0]
		if lr, _ := last.Get("last_reset"); lr != nil {
			iso := core.IsoFormat(recorder.FromTS(*lr))
			lastReset = &iso
		}
		oldLastReset = lastReset
		st, _ := last.Get("state")
		newState, oldState = st, st
		if s, _ := last.Get("sum"); s != nil && *s != 0 {
			sum = *s
		}
	}
	for _, f := range fs {
		reset := false
		increasing := stateClass == StateClassTotalIncreasing
		if !increasing {
			lastReset = p.lastResetISO(f.s.Attributes, entityID)
		}
		switch {
		case !increasing && !eqStr(lastReset, oldLastReset) && lastReset != nil:
			if oldState == nil {
				p.log.Info(fmt.Sprintf("Compiling initial sum statistics for %s, zero point set to %s", entityID,
					pyval.Repr(f.v)), "logger", loggerRecorder)
			} else {
				p.log.Info(fmt.Sprintf("Detected new cycle for %s, last_reset set to %s (old last_reset %s)", entityID,
					*lastReset, isoOrNone(oldLastReset)), "logger", loggerRecorder)
			}
			reset = true
		case oldState == nil && lastReset == nil:
			reset = true
			p.log.Info(fmt.Sprintf("Compiling initial sum statistics for %s, zero point set to %s", entityID,
				pyval.Repr(f.v)), "logger", loggerRecorder)
		case increasing:
			detected, negative := false, false
			if oldState != nil {
				detected, negative = p.resetDetected(entityID, f.v, newState, f.s)
			}
			if negative {
				continue
			}
			if oldState == nil || detected {
				reset = true
				p.log.Info(fmt.Sprintf("Detected new cycle for %s, value dropped from %s to %s, triggered by state with "+
					"last_updated set to %s", entityID, floatOrNone(newState), pyval.Repr(f.v), core.IsoFormat(f.s.LastUpdated)),
					"logger", loggerRecorder)
			}
		}
		v := f.v
		if reset {
			if oldState != nil && newState != nil {
				sum += *newState - *oldState
			}
			newState = &v
			oldLastReset = lastReset
			if oldState != nil {
				zero := 0.0
				oldState = &zero
			} else {
				oldState = newState
			}
		} else {
			newState = &v
		}
	}
	if newState == nil || oldState == nil {
		return false
	}
	sum += *newState - *oldState
	if lastReset != nil {
		if dt, ok := dtutil.ParseDatetime(*lastReset); ok {
			t := dt.Instant()
			stat.LastReset = &t
		}
	}
	stat.Sum = &sum
	stat.State = newState
	return true
}
