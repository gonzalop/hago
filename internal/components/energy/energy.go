// Package energy is the energy integration: the preferences of the energy
// dashboard, their validation, the fossil energy consumption the dashboard
// draws, and the cost and power sensors it needs.
package energy

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration domain.
const Domain = "energy"

// Options are what the integration is set up with.
type Options struct {
	Hass     *core.Hass
	Recorder *recorder.Recorder
	WS       *wsapi.API
	Frontend *frontend.Frontend
	// Entities is the entity manager the sensors are added to.
	Entities *entity.Manager
	Registry *registry.EntityRegistry
	// Sensors is the sensor recorder platform (reset_detected).
	Sensors *sensor.RecorderPlatform
	// Currency is hass.config.currency.
	Currency func() string
	Log      *slog.Logger
}

// Energy is the set-up integration.
type Energy struct {
	h        *core.Hass
	r        *recorder.Recorder
	m        *Manager
	currency func() string
	log      *slog.Logger

	// costSensors is hass.data[DOMAIN]["cost_sensors"]: the cost sensor
	// of each energy statistic.
	mu          sync.Mutex
	costSensors *pyval.Dict
	sensors     *sensorManager
}

// Setup is async_setup: the websocket commands, the panel and the sensor
// platform.
//
// shortcut: no integration provides a solar forecast (an energy platform):
// solar_forecast_domains is empty and energy/solar_forecast answers {}.
func Setup(o Options) (*Energy, error) {
	if o.Log == nil {
		o.Log = o.Hass.Log
	}
	m, err := newManager(o.Hass, o.Registry)
	if err != nil {
		return nil, err
	}
	e := &Energy{h: o.Hass, r: o.Recorder, m: m, currency: o.Currency, log: o.Log, costSensors: pyval.NewDict()}
	if e.currency == nil {
		e.currency = func() string { return "EUR" }
	}
	if o.WS != nil {
		e.registerCommands(o.WS)
	}
	if o.Frontend != nil {
		title, icon := Domain, "mdi:lightning-bolt"
		if err := o.Frontend.RegisterPanel(frontend.Panel{ComponentName: Domain, Title: &title, Icon: &icon,
			DefaultVisible: true, ShowInSidebar: true}, false); err != nil {
			return nil, err
		}
	}
	if o.Entities != nil {
		e.sensors = newSensorManager(e, o.Entities, o.Registry, o.Sensors)
		e.sensors.start()
	}
	return e, nil
}

// Manager is the preferences' manager.
func (e *Energy) Manager() *Manager { return e.m }

// IsConfigured is is_configured.
func (e *Energy) IsConfigured() bool { return e.m.isConfigured() }

func (e *Energy) setCostSensor(statID, entityID string) {
	e.mu.Lock()
	_ = e.costSensors.Set(statID, entityID)
	e.mu.Unlock()
}

func (e *Energy) removeCostSensor(statID string) {
	e.mu.Lock()
	e.costSensors.Delete(statID)
	e.mu.Unlock()
}

func (e *Energy) costSensor(statID string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.costSensors.GetStr(statID)
	s, _ := v.(string)
	return s, ok
}

func (e *Energy) registerCommands(ws *wsapi.API) {
	reg := func(typ string, admin bool, h wsapi.Handler, fields ...schema.Field) {
		ws.Register(&wsapi.Command{Type: typ, Fields: fields, Admin: admin, Async: true, Handler: h})
	}
	reg("energy/get_prefs", false, e.getPrefs)
	reg("energy/save_prefs", true, e.savePrefs,
		schema.F(schema.Optional("energy_sources"), energySourceSchema),
		schema.F(schema.Optional("device_consumption"), schema.ListOf(deviceConsumptionSchema)),
		schema.F(schema.Optional("device_consumption_water"), schema.ListOf(deviceConsumptionSchema)),
		schema.F(schema.Optional("device_consumption_gas"), schema.ListOf(deviceConsumptionSchema)))
	reg("energy/info", false, e.info)
	reg("energy/validate", false, e.validateCmd)
	reg("energy/solar_forecast", false, e.solarForecast)
	reg("energy/fossil_energy_consumption", false, e.fossilEnergyConsumption,
		schema.F(schema.Required("start_time"), schema.Str),
		schema.F(schema.Required("end_time"), schema.Str),
		schema.F(schema.Required("energy_statistic_ids"), schema.ListOf(schema.Str)),
		schema.F(schema.Required("co2_statistic_id"), schema.Str),
		schema.F(schema.Required("period"), schema.AnyLiteral("5minute", "hour", "day", "month")))
}

func (e *Energy) getPrefs(c *wsapi.Conn, m *wsapi.Msg) error {
	d := e.m.Data()
	if d == nil {
		c.SendError(m.ID, wsapi.ErrNotFound, "No prefs")
		return nil
	}
	c.SendResult(m.ID, d)
	return nil
}

func (e *Energy) savePrefs(c *wsapi.Conn, m *wsapi.Msg) error {
	update := pyval.NewDict()
	for i := range m.Data.Len() {
		k, v := m.Data.At(i)
		if k == "id" || k == "type" {
			continue
		}
		_ = update.Set(k, v)
	}
	e.m.Update(update)
	c.SendResult(m.ID, e.m.Data())
	return nil
}

func (e *Energy) info(c *wsapi.Conn, m *wsapi.Msg) error {
	e.mu.Lock()
	cost := e.costSensors.Copy()
	e.mu.Unlock()
	c.SendResult(m.ID, pyval.DictOf("cost_sensors", cost, "solar_forecast_domains", pyval.NewList()))
	return nil
}

func (e *Energy) validateCmd(c *wsapi.Conn, m *wsapi.Msg) error {
	res, err := e.validate(context.Background())
	if err != nil {
		return err
	}
	c.SendResult(m.ID, res)
	return nil
}

// solarForecast is ws_solar_forecast; with no forecast platforms the
// configured forecast entries are all filtered out.
func (e *Energy) solarForecast(c *wsapi.Conn, m *wsapi.Msg) error {
	c.SendResult(m.ID, pyval.NewDict())
	return nil
}

// asUTC is dt_util.as_utc: a naive datetime is in the instance's zone.
func (e *Energy) asUTC(dt pyval.DateTime) time.Time {
	if dt.Naive() {
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(),
			e.h.TimeZone()).UTC()
	}
	return dt.Instant().UTC()
}

type delta struct {
	start float64
	delta *float64
}

// fossilEnergyConsumption is ws_get_fossil_energy_consumption.
func (e *Energy) fossilEnergyConsumption(c *wsapi.Conn, m *wsapi.Msg) error {
	start, ok := dtutil.ParseDatetime(m.Str("start_time"))
	if !ok {
		c.SendError(m.ID, "invalid_start_time", "Invalid start_time")
		return nil
	}
	end, ok := dtutil.ParseDatetime(m.Str("end_time"))
	if !ok {
		c.SendError(m.ID, "invalid_end_time", "Invalid end_time")
		return nil
	}
	energyIDs := strList(m.Get("energy_statistic_ids"))
	co2 := m.Str("co2_statistic_id")
	ids := map[string]bool{co2: true}
	for _, id := range energyIDs {
		ids[id] = true
	}
	idList := make([]string, 0, len(ids))
	for id := range ids {
		idList = append(idList, id)
	}
	sort.Strings(idList)
	order, stats, err := e.r.StatisticsDuringPeriod(context.Background(), e.asUTC(start), e.asUTC(end), idList, "hour",
		map[string]string{"energy": "kWh"}, recorder.TypeMean|recorder.TypeChange)
	if err != nil {
		return err
	}
	// _combine_change_statistics.
	merged := map[float64]float64{}
	wanted := map[string]bool{}
	for _, id := range energyIDs {
		wanted[id] = true
	}
	for _, id := range order {
		if !wanted[id] {
			continue
		}
		for i := range stats[id] {
			ch, _ := stats[id][i].Get("change")
			if ch == nil {
				continue
			}
			merged[stats[id][i].Start] += *ch
		}
	}
	starts := make([]float64, 0, len(merged))
	for s := range merged {
		starts = append(starts, s)
	}
	sort.Float64s(starts)
	// shortcut: a CO2 hour without a mean counts as 100 % fossil (HA
	// raises TypeError multiplying by None).
	co2Means := map[float64]*float64{}
	for i := range stats[co2] {
		mean, _ := stats[co2][i].Get("mean")
		co2Means[stats[co2][i].Start] = mean
	}
	// Fossil based energy, 100 % fossil when the CO2 share is missing.
	fossil := make([]delta, 0, len(starts))
	for _, s := range starts {
		pct := 100.0
		if mean, ok := co2Means[s]; ok && mean != nil {
			pct = *mean
		}
		d := merged[s] * pct / 100
		fossil = append(fossil, delta{s, &d})
	}
	result := pyval.NewDict()
	add := func(start float64, d float64) {
		_ = result.Set(core.IsoFormat(floatTime(start)), d)
	}
	switch m.Str("period") {
	case "hour":
		for _, f := range fossil {
			add(f.start, *f.delta)
		}
	case "day":
		e.reduceDeltas(fossil, "day", add)
	default:
		e.reduceDeltas(fossil, "month", add)
	}
	c.SendResult(m.ID, result)
	return nil
}

// reduceDeltas is _reduce_deltas: the hourly deltas summed by day or
// month.
func (e *Energy) reduceDeltas(list []delta, period string, add func(float64, float64)) {
	if len(list) == 0 {
		return
	}
	bounds := func(s float64) (float64, float64) {
		a, b := e.r.PeriodBounds(period, floatTime(s))
		return tsOf(a), tsOf(b)
	}
	samePeriod := func(a, b float64) bool {
		sa, _ := bounds(a)
		sb, _ := bounds(b)
		return sa == sb
	}
	// The end of the last period is the start of the next one, so the fake
	// entry always closes it, even across a DST change.
	_, end := bounds(list[len(list)-1].start)
	prev := list[0]
	var deltas []float64
	for _, st := range append(list, delta{start: end}) {
		if !samePeriod(prev.start, st.start) {
			s, _ := bounds(prev.start)
			add(s, pySum(deltas))
			deltas = deltas[:0]
		}
		if st.delta != nil {
			deltas = append(deltas, *st.delta)
		}
		prev = st
	}
}

// pySum is sum() of floats: Neumaier's compensated summation, as Python
// 3.12 and later do it.
func pySum(xs []float64) float64 {
	var s, c float64
	for _, x := range xs {
		t := s + x
		if math.Abs(s) >= math.Abs(x) {
			c += (s - t) + x
		} else {
			c += (x - t) + s
		}
		s = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		s += c
	}
	return s
}

func floatTime(f float64) time.Time {
	return time.UnixMicro(int64(f*1e6 + 0.5)).UTC()
}

func tsOf(t time.Time) float64 { return float64(t.UnixMicro()) / 1e6 }

func strList(v any) []string {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, x := range l.Items {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// metric reports whether the unit system is the metric one.
func (e *Energy) metric() bool {
	s := units.For(e.h)
	return s == nil || s.Name == "metric"
}
