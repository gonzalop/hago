package generichygrostat

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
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

func tdDuration(td pyval.TimeDelta) time.Duration {
	return time.Duration(td.Days)*24*time.Hour +
		time.Duration(td.Seconds)*time.Second +
		time.Duration(td.Microseconds)*time.Microsecond
}

func positiveTimePeriod(v any) (any, error) {
	res, err := schema.TimePeriod(v)
	if err != nil {
		return nil, err
	}
	td, ok := res.(pyval.TimeDelta)
	if !ok || tdDuration(td) <= 0 {
		return nil, schema.Errorf("time period must be positive")
	}
	return td, nil
}

func hygrostatFields() []schema.Field {
	return []schema.Field{
		schema.F(schema.Required(ConfHumidifier), entityIDValidator),
		schema.F(schema.Required(ConfSensor), entityIDValidator),
		schema.F(schema.Optional(ConfDeviceClass), schema.In(
			humidifier.DeviceClassHumidifier,
			humidifier.DeviceClassDehumidifier,
		)),
		schema.F(schema.Optional(ConfMaxHumidity), schema.CoerceFloat),
		schema.F(schema.Optional(ConfMinDur), positiveTimePeriod),
		schema.F(schema.Optional(ConfMinHumidity), schema.CoerceFloat),
		schema.F(schema.Default(ConfName, DefaultName), schema.String),
		schema.F(schema.Default(ConfDryTolerance, DefaultTolerance), schema.CoerceFloat),
		schema.F(schema.Default(ConfWetTolerance, DefaultTolerance), schema.CoerceFloat),
		schema.F(schema.Optional(ConfTargetHumidity), schema.CoerceFloat),
		schema.F(schema.Optional(ConfKeepAlive), positiveTimePeriod),
		schema.F(schema.Optional(ConfInitialState), schema.Boolean),
		schema.F(schema.Optional(ConfAwayHumidity), schema.CoerceInt),
		schema.F(schema.Optional(ConfAwayFixed), schema.Boolean),
		schema.F(schema.Optional(ConfStaleDuration), positiveTimePeriod),
		schema.F(schema.Optional(ConfUniqueID), schema.String),
	}
}

// HygrostatSchema validates a single generic_hygrostat config item.
var HygrostatSchema = schema.NewDict(schema.PreventExtra, hygrostatFields()...)

// ConfigSchema validates the top-level `generic_hygrostat:` YAML section.
var ConfigSchema = schema.All(schema.EnsureList, schema.ListOf(HygrostatSchema.Validate))

// PlatformSchema validates YAML `humidifier: - platform: generic_hygrostat` entries.
var PlatformSchema = schema.NewDict(schema.PreventExtra, append([]schema.Field{
	schema.F(schema.Required("platform"), schema.String),
	schema.F(schema.Optional("entity_namespace"), schema.String),
	schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
}, hygrostatFields()...)...)

// ValidatePlatform validates a YAML `humidifier: - platform: generic_hygrostat` dict.
func ValidatePlatform(raw any) (*pyval.Dict, error) {
	v, err := PlatformSchema.Validate(raw)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// Check validates the top-level `generic_hygrostat:` YAML section for check_config.
func Check(raw any) (any, error) {
	return ConfigSchema(raw)
}

// SetupPlatform adds a validated YAML `humidifier: - platform: generic_hygrostat` entity.
func SetupPlatform(ctx context.Context, entities *entity.Manager, cfg *pyval.Dict, log *slog.Logger) error {
	if entities == nil || cfg == nil {
		return nil
	}
	comp := entities.Component(humidifier.Domain)
	if comp == nil {
		comp = humidifier.Setup(entities)
	}
	p := comp.YAMLPlatform(Domain, 0, nil, nil)
	return SetupYAML(ctx, p, []*pyval.Dict{cfg}, log)
}

// Config holds the parsed parameters for a GenericHygrostat entity.
type Config struct {
	Name                string
	SwitchEntityID      string
	SensorEntityID      string
	MinHumidity         *float64
	MaxHumidity         *float64
	TargetHumidity      *float64
	DeviceClass         string
	MinCycleDuration    time.Duration
	DryTolerance        float64
	WetTolerance        float64
	KeepAlive           time.Duration
	InitialState        *bool
	AwayHumidity        *int64
	AwayFixed           bool
	SensorStaleDuration time.Duration
	UniqueID            string
	Device              *registry.DeviceEntry
	Log                 *slog.Logger
}

// ConfigFromDict extracts a Config from a validated YAML or config-entry options dict.
func ConfigFromDict(d *pyval.Dict, uniqueID string, dev *registry.DeviceEntry, log *slog.Logger) Config {
	name := DefaultName
	if s, ok := d.Value(ConfName).(string); ok && s != "" {
		name = s
	}
	if uniqueID == "" {
		if s, ok := d.Value(ConfUniqueID).(string); ok {
			uniqueID = s
		}
	}
	dc := humidifier.DeviceClassHumidifier
	if s, ok := d.Value(ConfDeviceClass).(string); ok && s != "" {
		dc = s
	}
	dryTol := DefaultTolerance
	if f, ok := optFloat(d, ConfDryTolerance); ok {
		dryTol = f
	}
	wetTol := DefaultTolerance
	if f, ok := optFloat(d, ConfWetTolerance); ok {
		wetTol = f
	}
	var initState *bool
	if v, ok := d.GetStr(ConfInitialState); ok && v != nil {
		if b, ok := v.(bool); ok {
			initState = &b
		}
	}
	var awayHum *int64
	if v, ok := d.GetStr(ConfAwayHumidity); ok && v != nil {
		if n, ok := toInt64(v); ok {
			awayHum = &n
		}
	}
	awayFixed, _ := d.Value(ConfAwayFixed).(bool)

	return Config{
		Name:                name,
		SwitchEntityID:      strVal(d, ConfHumidifier),
		SensorEntityID:      strVal(d, ConfSensor),
		MinHumidity:         optFloatPtr(d, ConfMinHumidity),
		MaxHumidity:         optFloatPtr(d, ConfMaxHumidity),
		TargetHumidity:      optFloatPtr(d, ConfTargetHumidity),
		DeviceClass:         dc,
		MinCycleDuration:    optDuration(d, ConfMinDur),
		DryTolerance:        dryTol,
		WetTolerance:        wetTol,
		KeepAlive:           optDuration(d, ConfKeepAlive),
		InitialState:        initState,
		AwayHumidity:        awayHum,
		AwayFixed:           awayFixed,
		SensorStaleDuration: optDuration(d, ConfStaleDuration),
		UniqueID:            uniqueID,
		Device:              dev,
		Log:                 log,
	}
}

// Hygrostat is a generic_hygrostat humidifier entity.
type Hygrostat struct {
	humidifier.Entity
	entity.Restore

	cfg Config
	log *slog.Logger

	opMu sync.Mutex
	mu   sync.Mutex

	active              bool
	state               *bool
	curHumidity         *float64
	targetHumidity      any // float64 or int64 or nil
	savedTargetHumidity any // float64 or int64 or nil
	isAway              bool
	action              string

	stopped         bool
	staleCancel     func()
	keepAliveCancel func()
	unsubSensorChg  func()
	unsubSensorRep  func()
	unsubSwitch     func()
	unsubStart      func()
}

// NewHygrostat constructs a GenericHygrostat humidifier entity.
func NewHygrostat(cfg Config) *Hygrostat {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.DeviceClass == "" {
		cfg.DeviceClass = humidifier.DeviceClassHumidifier
	}
	g := &Hygrostat{
		cfg:    cfg,
		log:    cfg.Log,
		action: humidifier.ActionIdle,
	}
	if cfg.InitialState != nil {
		b := *cfg.InitialState
		g.state = &b
	}
	if cfg.TargetHumidity != nil {
		g.targetHumidity = *cfg.TargetHumidity
	}
	if cfg.AwayHumidity != nil && *cfg.AwayHumidity != 0 {
		g.savedTargetHumidity = *cfg.AwayHumidity
		sf := humidifier.FeatureModes
		g.Attr.SupportedFeatures = &sf
	} else if cfg.TargetHumidity != nil {
		g.savedTargetHumidity = *cfg.TargetHumidity
	}

	g.Attr.ShouldPoll = entity.Set(false)
	name := cfg.Name
	g.Attr.Name = entity.Set(&name)
	dc := cfg.DeviceClass
	g.Attr.DeviceClass = entity.Set(&dc)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		g.Attr.UniqueID = &uid
	}
	if cfg.Device != nil {
		g.SetDeviceEntry(cfg.Device)
	}
	if cfg.MinHumidity != nil && *cfg.MinHumidity != 0 {
		g.AttrMinHumidity = *cfg.MinHumidity
	}
	if cfg.MaxHumidity != nil && *cfg.MaxHumidity != 0 {
		g.AttrMaxHumidity = *cfg.MaxHumidity
	}
	return g
}

// Available returns true once both current and target humidity are known.
func (g *Hygrostat) Available() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

// IsOn returns whether the hygrostat is enabled.
func (g *Hygrostat) IsOn() *bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state == nil {
		return nil
	}
	b := *g.state
	return &b
}

// Action returns the current humidifier action.
func (g *Hygrostat) Action() *string {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.action
	return &a
}

// CurrentHumidity returns the measured humidity.
func (g *Hygrostat) CurrentHumidity() any {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.curHumidity == nil {
		return nil
	}
	return *g.curHumidity
}

// TargetHumidity returns the target humidity.
func (g *Hygrostat) TargetHumidity() any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.targetHumidity
}

// Mode returns the current mode (normal or away) when away_humidity is configured.
func (g *Hygrostat) Mode() *string {
	if g.cfg.AwayHumidity == nil {
		return nil
	}
	g.mu.Lock()
	away := g.isAway
	g.mu.Unlock()
	m := humidifier.ModeNormal
	if away {
		m = humidifier.ModeAway
	}
	return &m
}

// AvailableModes returns the supported modes when away_humidity is configured.
func (g *Hygrostat) AvailableModes() []string {
	if g.cfg.AwayHumidity != nil && *g.cfg.AwayHumidity != 0 {
		return []string{humidifier.ModeNormal, humidifier.ModeAway}
	}
	return nil
}

// ExtraStateAttributes returns saved_humidity when set.
func (g *Hygrostat) ExtraStateAttributes() *pyval.Dict {
	g.mu.Lock()
	saved := g.savedTargetHumidity
	g.mu.Unlock()
	if !isNonZeroNumber(saved) {
		return nil
	}
	return pyval.DictOf(AttrSavedHumidity, saved)
}

// AddedToHass restores state and subscribes to sensor and switch updates.
func (g *Hygrostat) AddedToHass(_ context.Context) error {
	h := g.Hass()
	if h == nil {
		return nil
	}

	g.restoreState()

	sensorFilter := func(data *pyval.Dict) bool {
		if data == nil {
			return false
		}
		eid, _ := data.Value("entity_id").(string)
		return eid == g.cfg.SensorEntityID
	}

	onSensorEvent := func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		newState, _ := ev.Data.Value("new_state").(*core.State)
		if newState == nil {
			return
		}
		g.mu.Lock()
		if g.stopped {
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()
		g.sensorUpdate(context.Background(), newState)
	}

	unsubSensorChg, _ := h.Bus.Listen(core.EventStateChanged, onSensorEvent, sensorFilter)
	unsubSensorRep, _ := h.Bus.Listen(core.EventStateReported, onSensorEvent, sensorFilter)
	unsubSwitch, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		eid, _ := ev.Data.Value("entity_id").(string)
		if eid != g.cfg.SwitchEntityID {
			return
		}
		newState, _ := ev.Data.Value("new_state").(*core.State)
		if newState == nil {
			return
		}
		g.mu.Lock()
		if g.stopped {
			g.mu.Unlock()
			return
		}
		if newState.State == "on" {
			if g.cfg.DeviceClass == humidifier.DeviceClassDehumidifier {
				g.action = humidifier.ActionDrying
			} else {
				g.action = humidifier.ActionHumidifying
			}
		} else {
			g.action = humidifier.ActionIdle
		}
		g.mu.Unlock()
		entity.WriteState(g)
	}, nil)

	var keepAliveCancel func()
	if g.cfg.KeepAlive > 0 {
		keepAliveCancel = h.TrackTimeInterval(g.cfg.KeepAlive, func(_ time.Time) {
			g.operate(context.Background(), true, false)
		})
	}

	startup := func() {
		g.mu.Lock()
		if g.stopped {
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()
		st := h.States.Get(g.cfg.SensorEntityID)
		if st == nil || st.State == "unknown" || st.State == "unavailable" {
			return
		}
		g.sensorUpdate(context.Background(), st)
	}

	var unsubStart func()
	if h.State() != core.StateRunning {
		unsubStart = h.Bus.ListenOnce(core.EventHomeAssistantStart, func(_ *core.Event) {
			startup()
		})
	}

	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		if unsubSensorChg != nil {
			unsubSensorChg()
		}
		if unsubSensorRep != nil {
			unsubSensorRep()
		}
		if unsubSwitch != nil {
			unsubSwitch()
		}
		if keepAliveCancel != nil {
			keepAliveCancel()
		}
		if unsubStart != nil {
			unsubStart()
		}
		return nil
	}
	g.unsubSensorChg = unsubSensorChg
	g.unsubSensorRep = unsubSensorRep
	g.unsubSwitch = unsubSwitch
	g.keepAliveCancel = keepAliveCancel
	g.unsubStart = unsubStart
	g.mu.Unlock()

	startup()
	return nil
}

func (g *Hygrostat) restoreState() {
	oldState := g.LastState()
	minH := g.MinHumidity()
	maxH := g.MaxHumidity()

	g.mu.Lock()
	defer g.mu.Unlock()

	if oldState != nil {
		if oldState.Attributes != nil {
			if m, ok := oldState.Attributes.Value(humidifier.AttrMode).(string); ok && m == humidifier.ModeAway {
				g.isAway = true
				g.savedTargetHumidity = g.targetHumidity
				if g.cfg.AwayHumidity != nil && *g.cfg.AwayHumidity != 0 {
					g.targetHumidity = *g.cfg.AwayHumidity
				}
			}
			if v, ok := oldState.Attributes.GetStr(humidifier.AttrHumidity); ok && isNonZeroNumber(v) {
				if n, ok := toInt64(v); ok {
					g.targetHumidity = n
				}
			}
			if v, ok := oldState.Attributes.GetStr(AttrSavedHumidity); ok && isNonZeroNumber(v) {
				if n, ok := toInt64(v); ok {
					g.savedTargetHumidity = n
				}
			}
		}
		if oldState.State != "" {
			b := oldState.State == "on"
			g.state = &b
		}
	}
	if g.targetHumidity == nil {
		if g.cfg.DeviceClass == humidifier.DeviceClassHumidifier {
			g.targetHumidity = minH
		} else {
			g.targetHumidity = maxH
		}
	}
	if g.state == nil {
		b := false
		g.state = &b
	}
}

// WillRemoveFromHass unsubscribes listeners and cancels pending timers.
func (g *Hygrostat) WillRemoveFromHass(_ context.Context) error {
	g.mu.Lock()
	g.stopped = true
	unsubChg := g.unsubSensorChg
	unsubRep := g.unsubSensorRep
	unsubSw := g.unsubSwitch
	unsubSt := g.unsubStart
	ka := g.keepAliveCancel
	stale := g.staleCancel
	g.unsubSensorChg = nil
	g.unsubSensorRep = nil
	g.unsubSwitch = nil
	g.unsubStart = nil
	g.keepAliveCancel = nil
	g.staleCancel = nil
	g.mu.Unlock()

	if unsubChg != nil {
		unsubChg()
	}
	if unsubRep != nil {
		unsubRep()
	}
	if unsubSw != nil {
		unsubSw()
	}
	if unsubSt != nil {
		unsubSt()
	}
	if ka != nil {
		ka()
	}
	if stale != nil {
		stale()
	}
	return nil
}

// TurnOn turns the hygrostat on.
func (g *Hygrostat) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	g.mu.Lock()
	if !g.active {
		g.mu.Unlock()
		return nil
	}
	b := true
	g.state = &b
	g.mu.Unlock()

	g.operate(ctx, false, true)
	entity.WriteState(g)
	return nil
}

// TurnOff turns the hygrostat off.
func (g *Hygrostat) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	g.mu.Lock()
	if !g.active {
		g.mu.Unlock()
		return nil
	}
	b := false
	g.state = &b
	g.mu.Unlock()

	if g.isDeviceActive() {
		g.deviceTurnOff(ctx)
	}
	entity.WriteState(g)
	return nil
}

// SetHumidity sets a new target humidity (or saved_humidity when away_fixed is active).
func (g *Hygrostat) SetHumidity(ctx context.Context, humidity int64) error {
	g.mu.Lock()
	if g.isAway && g.cfg.AwayFixed {
		g.savedTargetHumidity = humidity
		g.mu.Unlock()
		entity.WriteState(g)
		return nil
	}
	g.targetHumidity = humidity
	g.mu.Unlock()

	g.operate(ctx, false, false)
	entity.WriteState(g)
	return nil
}

// SetMode switches between normal and away modes.
func (g *Hygrostat) SetMode(ctx context.Context, mode string) error {
	if g.cfg.AwayHumidity == nil {
		return nil
	}
	changed := false
	g.mu.Lock()
	if mode == humidifier.ModeAway && !g.isAway {
		g.isAway = true
		if !isNonZeroNumber(g.savedTargetHumidity) {
			g.savedTargetHumidity = *g.cfg.AwayHumidity
		}
		g.savedTargetHumidity, g.targetHumidity = g.targetHumidity, g.savedTargetHumidity
		changed = true
	} else if mode == humidifier.ModeNormal && g.isAway {
		g.isAway = false
		g.savedTargetHumidity, g.targetHumidity = g.targetHumidity, g.savedTargetHumidity
		changed = true
	}
	g.mu.Unlock()

	if changed {
		g.operate(ctx, false, true)
	}
	entity.WriteState(g)
	return nil
}

func (g *Hygrostat) sensorUpdate(ctx context.Context, st *core.State) {
	if g.cfg.SensorStaleDuration > 0 {
		if h := g.Hass(); h != nil {
			g.mu.Lock()
			if g.staleCancel != nil {
				g.staleCancel()
				g.staleCancel = nil
			}
			if !g.stopped {
				g.staleCancel = h.TrackTimeInterval(g.cfg.SensorStaleDuration, func(_ time.Time) {
					g.log.Warn("generic_hygrostat: sensor is stalled, emergency stop", "sensor", g.cfg.SensorEntityID)
					g.updateHumidity(context.Background(), "Stalled")
					entity.WriteState(g)
				})
			}
			g.mu.Unlock()
		}
	}
	g.updateHumidity(ctx, st.State)
	g.operate(ctx, false, false)
	entity.WriteState(g)
}

func (g *Hygrostat) updateHumidity(ctx context.Context, raw string) {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		g.mu.Lock()
		wasActive := g.active
		g.active = false
		g.curHumidity = nil
		g.mu.Unlock()
		if wasActive {
			g.log.Warn("generic_hygrostat: unable to update from sensor", "state", raw)
		}
		if g.isDeviceActive() {
			g.deviceTurnOff(ctx)
		}
		return
	}
	g.mu.Lock()
	g.curHumidity = &f
	g.mu.Unlock()
}

func (g *Hygrostat) operate(ctx context.Context, calledByTimer, force bool) {
	g.opMu.Lock()
	defer g.opMu.Unlock()

	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}
	if !g.active && g.curHumidity != nil && g.targetHumidity != nil {
		g.active = true
		force = true
	}
	if !g.active || g.state == nil || !*g.state {
		g.mu.Unlock()
		return
	}
	curH := *g.curHumidity
	targetH, ok := toFloat64(g.targetHumidity)
	g.mu.Unlock()
	if !ok {
		return
	}

	dryTol := g.cfg.DryTolerance
	wetTol := g.cfg.WetTolerance
	if force {
		dryTol = 0
		wetTol = 0
	}

	tooDry := targetH-curH >= dryTol
	tooWet := curH-targetH >= wetTol
	deviceActive := g.isDeviceActive()
	isHumidifier := g.cfg.DeviceClass == humidifier.DeviceClassHumidifier
	isDehumidifier := g.cfg.DeviceClass == humidifier.DeviceClassDehumidifier

	if deviceActive {
		if (isHumidifier && tooWet) || (isDehumidifier && tooDry) {
			if g.minCycleElapsed(force) {
				g.deviceTurnOff(ctx)
			}
		} else if calledByTimer {
			g.deviceTurnOn(ctx)
		}
	} else if (isHumidifier && tooDry) || (isDehumidifier && tooWet) {
		if g.minCycleElapsed(force) {
			g.deviceTurnOn(ctx)
		}
	} else if calledByTimer {
		g.deviceTurnOff(ctx)
	}
}

func (g *Hygrostat) minCycleElapsed(force bool) bool {
	if force || g.cfg.MinCycleDuration <= 0 {
		return true
	}
	h := g.Hass()
	if h == nil {
		return false
	}
	st := h.States.Get(g.cfg.SwitchEntityID)
	if st == nil {
		return false
	}
	want := "off"
	if g.isDeviceActive() {
		want = "on"
	}
	if st.State != want {
		return false
	}
	return !st.LastChanged.Add(g.cfg.MinCycleDuration).After(h.Clock.Now())
}

func (g *Hygrostat) isDeviceActive() bool {
	h := g.Hass()
	if h == nil {
		return false
	}
	st := h.States.Get(g.cfg.SwitchEntityID)
	return st != nil && st.State == "on"
}

func (g *Hygrostat) deviceTurnOn(ctx context.Context) {
	h := g.Hass()
	if h == nil {
		return
	}
	_, _ = h.Services.Call(
		ctx,
		"homeassistant",
		"turn_on",
		pyval.DictOf("entity_id", g.cfg.SwitchEntityID),
		core.CallOptions{Blocking: true},
	)
}

func (g *Hygrostat) deviceTurnOff(ctx context.Context) {
	h := g.Hass()
	if h == nil {
		return
	}
	_, _ = h.Services.Call(
		ctx,
		"homeassistant",
		"turn_off",
		pyval.DictOf("entity_id", g.cfg.SwitchEntityID),
		core.CallOptions{Blocking: true},
	)
}

// SetupYAML adds generic_hygrostat humidifier entities from YAML configs.
func SetupYAML(ctx context.Context, p *entity.Platform, configs []*pyval.Dict, log *slog.Logger) error {
	ents := make([]entity.Entity, 0, len(configs))
	for _, cfg := range configs {
		ents = append(ents, NewHygrostat(ConfigFromDict(cfg, "", nil, log)))
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func strVal(d *pyval.Dict, key string) string {
	s, _ := d.Value(key).(string)
	return s
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case string:
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return i, true
		}
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return int64(f), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func isNonZeroNumber(v any) bool {
	if v == nil {
		return false
	}
	f, ok := toFloat64(v)
	return ok && f != 0
}

func optFloat(d *pyval.Dict, key string) (float64, bool) {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0, false
	}
	return toFloat64(v)
}

func optFloatPtr(d *pyval.Dict, key string) *float64 {
	f, ok := optFloat(d, key)
	if !ok {
		return nil
	}
	return &f
}

func optDuration(d *pyval.Dict, key string) time.Duration {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0
	}
	if td, ok := v.(pyval.TimeDelta); ok {
		return tdDuration(td)
	}
	if dur, err := schema.TimePeriod(v); err == nil {
		if td, ok := dur.(pyval.TimeDelta); ok {
			return tdDuration(td)
		}
	}
	return 0
}
