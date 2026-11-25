package tasmota

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// --- Helpers for Tasmota JSON payloads ---

func parseJSONMap(payload []byte) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(string(payload)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func normalizeJSONValue(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i
		}
	}
	if f, err := n.Float64(); err == nil {
		return f
	}
	return s
}

func powerKey(idx int, single bool) string {
	if single && idx == 0 {
		return "POWER"
	}
	return fmt.Sprintf("POWER%d", idx+1)
}

func extractPowerState(m map[string]any, cfg *tasmotaConfig, idx int) (bool, bool) {
	keys := []string{fmt.Sprintf("POWER%d", idx+1)}
	if idx == 0 {
		keys = append(keys, "POWER")
	}
	for _, k := range keys {
		raw, ok := m[k]
		if !ok {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			continue
		}
		if s == cfg.stateOn() || strings.EqualFold(s, "ON") {
			return true, true
		}
		if s == cfg.stateOff() || strings.EqualFold(s, "OFF") {
			return false, true
		}
	}
	return false, false
}

func lookupPath(m map[string]any, path []string) (any, bool) {
	var cur any = m
	for _, seg := range path {
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[seg]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func toInt64(v any) (int64, bool) {
	if f, ok := toFloat(v); ok {
		return int64(math.Round(f)), true
	}
	return 0, false
}

// --- Switch (Tasmota relay) ---

type tasmotaSwitch struct {
	switchcomp.Entity
	base   tasmotaBase
	idx    int
	single bool

	stateMu sync.Mutex
	isOn    *bool
}

func newTasmotaSwitch(m *mqtt.MQTT, cfg *tasmotaConfig, idx int, single bool) *tasmotaSwitch {
	uid := fmt.Sprintf("%s_relay_relay_%d", cfg.MAC, idx+1)
	name := cfg.friendlyName(idx, fmt.Sprintf("Switch %d", idx+1))
	s := &tasmotaSwitch{
		base:   newTasmotaBase(m, cfg, uid, name),
		idx:    idx,
		single: single,
	}
	s.Attr.UniqueID = &uid
	s.Attr.HasEntityName = entity.Set(true)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.DeviceInfo = s.base.deviceInfo()
	return s
}

func (s *tasmotaSwitch) Name() entity.Opt[*string] { return s.base.currentName() }
func (s *tasmotaSwitch) Available() bool           { return s.base.available() }
func (s *tasmotaSwitch) DeviceInfo() *registry.DeviceInfo {
	return s.base.deviceInfo()
}

func (s *tasmotaSwitch) IsOn() *bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.isOn == nil {
		// HA TasmotaSwitch starts false once online until POWER message arrives.
		v := false
		return &v
	}
	v := *s.isOn
	return &v
}

func (s *tasmotaSwitch) AddedToHass(context.Context) error {
	s.base.startAvailability(func() { writeEntityState(s) }, s.subscribeTopics)
	return nil
}

func (s *tasmotaSwitch) WillRemoveFromHass(context.Context) error {
	s.base.stopAll()
	return nil
}

func (s *tasmotaSwitch) subscribeTopics(cfg *tasmotaConfig) []func() {
	var unsubs []func()
	for _, topic := range []string{cfg.topicTeleState(), cfg.topicStatResult()} {
		if u, err := s.base.mqtt.Subscribe(topic, 0, s.handleState); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	return unsubs
}

func (s *tasmotaSwitch) handleState(msg mqtt.Message) {
	m, ok := parseJSONMap(msg.Payload)
	if !ok {
		return
	}
	cfg := s.base.config()
	if cfg == nil {
		return
	}
	on, ok := extractPowerState(m, cfg, s.idx)
	if !ok {
		return
	}
	s.stateMu.Lock()
	s.isOn = &on
	s.stateMu.Unlock()
	writeEntityState(s)
}

func (s *tasmotaSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	cfg := s.base.config()
	if cfg == nil {
		return nil
	}
	return s.base.publish(ctx, powerKey(s.idx, s.single), cfg.stateOn())
}

func (s *tasmotaSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	cfg := s.base.config()
	if cfg == nil {
		return nil
	}
	return s.base.publish(ctx, powerKey(s.idx, s.single), cfg.stateOff())
}

// --- Light (Tasmota light) ---

type tasmotaLight struct {
	light.Entity
	base      tasmotaBase
	idx       int
	single    bool
	lightType int

	stateMu sync.Mutex
	isOn    *bool
}

func newTasmotaLight(m *mqtt.MQTT, cfg *tasmotaConfig, idx int, single bool, ltype int) *tasmotaLight {
	uid := fmt.Sprintf("%s_light_light_%d", cfg.MAC, idx+1)
	name := cfg.friendlyName(idx, fmt.Sprintf("Light %d", idx+1))
	l := &tasmotaLight{
		base:      newTasmotaBase(m, cfg, uid, name),
		idx:       idx,
		single:    single,
		lightType: ltype,
	}
	l.Attr.UniqueID = &uid
	l.Attr.HasEntityName = entity.Set(true)
	l.Attr.ShouldPoll = entity.Set(false)
	l.Attr.DeviceInfo = l.base.deviceInfo()
	l.configureCapabilities(cfg, ltype)
	return l
}

func (l *tasmotaLight) configureCapabilities(cfg *tasmotaConfig, ltype int) {
	l.lightType = ltype
	var modes []string
	var defaultMode string

	switch ltype {
	case lightTypeRGB:
		modes = []string{light.ColorModeHS}
		defaultMode = light.ColorModeHS
	case lightTypeRGBW:
		modes = []string{light.ColorModeHS, light.ColorModeWhite}
		defaultMode = light.ColorModeHS
	case lightTypeRGBCW:
		modes = []string{light.ColorModeHS, light.ColorModeColorTemp}
		defaultMode = light.ColorModeColorTemp
	case lightTypeColdWarm:
		modes = []string{light.ColorModeColorTemp}
		defaultMode = light.ColorModeColorTemp
	case lightTypeDimmer:
		modes = []string{light.ColorModeBrightness}
		defaultMode = light.ColorModeBrightness
	default:
		modes = []string{light.ColorModeOnOff}
		defaultMode = light.ColorModeOnOff
	}
	l.AttrSupportedColorModes = modes
	l.AttrColorMode = &defaultMode

	var feats int64
	if ltype == lightTypeRGB || ltype == lightTypeRGBW || ltype == lightTypeRGBCW {
		feats |= light.FeatureEffect
		l.AttrEffectList = []string{"None", "Wake up", "Cycle up", "Cycle down", "Random"}
	}
	if ltype != lightTypeNone {
		feats |= light.FeatureTransition
	}
	l.Attr.SupportedFeatures = &feats

	minMireds, maxMireds := ctMinMiredsDefault, ctMaxMiredsDefault
	if cfg != nil && cfg.setOption("82") == 1 {
		minMireds, maxMireds = ctMinMiredsSO82, ctMaxMiredsSO82
	}
	minK := int64(math.Round(1_000_000.0 / float64(maxMireds)))
	maxK := int64(math.Round(1_000_000.0 / float64(minMireds)))
	l.AttrMinColorTempKelvin = &minK
	l.AttrMaxColorTempKelvin = &maxK
}

func (l *tasmotaLight) Name() entity.Opt[*string] { return l.base.currentName() }
func (l *tasmotaLight) Available() bool           { return l.base.available() }
func (l *tasmotaLight) DeviceInfo() *registry.DeviceInfo {
	return l.base.deviceInfo()
}

func (l *tasmotaLight) IsOn() *bool {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	if l.isOn == nil {
		v := false
		return &v
	}
	v := *l.isOn
	return &v
}

func (l *tasmotaLight) AddedToHass(context.Context) error {
	l.base.startAvailability(func() { writeEntityState(l) }, l.subscribeTopics)
	return nil
}

func (l *tasmotaLight) WillRemoveFromHass(context.Context) error {
	l.base.stopAll()
	return nil
}

func (l *tasmotaLight) subscribeTopics(cfg *tasmotaConfig) []func() {
	var unsubs []func()
	for _, topic := range []string{cfg.topicTeleState(), cfg.topicStatResult()} {
		if u, err := l.base.mqtt.Subscribe(topic, 0, l.handleState); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	return unsubs
}

func (l *tasmotaLight) handleState(msg mqtt.Message) {
	m, ok := parseJSONMap(msg.Payload)
	if !ok {
		return
	}
	cfg := l.base.config()
	if cfg == nil {
		return
	}
	updated := false
	l.stateMu.Lock()
	if on, ok := extractPowerState(m, cfg, l.idx); ok {
		l.isOn = &on
		updated = true
	}
	if dim, ok := toFloat(m["Dimmer"]); ok {
		b := int64(math.Round((dim / tasmotaBrightnessMax) * haBrightnessMax))
		l.AttrBrightness = &b
		updated = true
	}
	if ct, ok := toFloat(m["CT"]); ok && ct > 0 {
		k := int64(math.Round(1_000_000.0 / ct))
		l.AttrColorTempKelvin = &k
		updated = true
	}
	if hsb, ok := m["HSBColor"].(string); ok {
		parts := strings.Split(hsb, ",")
		if len(parts) >= 2 {
			h, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
			s, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
			if err1 == nil && err2 == nil {
				hs := [2]float64{h, s}
				l.AttrHSColor = &hs
				updated = true
			}
		}
	}
	if white, ok := toFloat(m["White"]); ok {
		if l.lightType == lightTypeRGBW {
			cm := light.ColorModeWhite
			if white == 0 {
				cm = light.ColorModeHS
			}
			l.AttrColorMode = &cm
			updated = true
		} else if l.lightType == lightTypeRGBCW {
			cm := light.ColorModeColorTemp
			if white == 0 {
				cm = light.ColorModeHS
			}
			l.AttrColorMode = &cm
			updated = true
		}
	}
	if scheme, ok := toInt64(m["Scheme"]); ok && scheme >= 0 && int(scheme) < len(l.AttrEffectList) {
		eff := l.AttrEffectList[scheme]
		l.AttrEffect = &eff
		updated = true
	}
	l.stateMu.Unlock()
	if updated {
		writeEntityState(l)
	}
}

func scaleBrightnessToTasmota(haBrightness int64) int64 {
	v := max(int64(math.Round((float64(haBrightness)/haBrightnessMax)*tasmotaBrightnessMax)), 1)
	if v > tasmotaBrightnessMax {
		v = tasmotaBrightnessMax
	}
	return v
}

func (l *tasmotaLight) TurnOn(ctx context.Context, params *pyval.Dict) error {
	cfg := l.base.config()
	if cfg == nil {
		return nil
	}
	var cmds []string
	if params != nil {
		if v, ok := params.Get(light.AttrBrightness); ok {
			if b, ok := toInt64(v); ok {
				cmds = append(cmds, fmt.Sprintf("Dimmer %d", scaleBrightnessToTasmota(b)))
			}
		}
		if v, ok := params.Get(light.AttrColorTempKelvin); ok {
			if k, ok := toFloat(v); ok && k > 0 {
				mireds := int64(math.Round(1_000_000.0 / k))
				cmds = append(cmds, fmt.Sprintf("CT %d", mireds))
			}
		}
		if v, ok := params.Get(light.AttrHSColor); ok {
			if hs, ok := extractFloatPair(v); ok {
				cmds = append(cmds, fmt.Sprintf("HSBColor1 %.0f", hs[0]), fmt.Sprintf("HSBColor2 %.0f", hs[1]))
			}
		}
		if v, ok := params.Get(light.AttrWhite); ok {
			if w, ok := toInt64(v); ok {
				cmds = append(cmds, fmt.Sprintf("White %d", scaleBrightnessToTasmota(w)))
			}
		}
		if v, ok := params.Get(light.AttrEffect); ok {
			if eff, ok := v.(string); ok {
				for i, name := range l.AttrEffectList {
					if name == eff {
						cmds = append(cmds, fmt.Sprintf("Scheme %d", i))
						break
					}
				}
			}
		}
	}
	if len(cmds) == 0 {
		return l.base.publish(ctx, powerKey(l.idx, l.single), cfg.stateOn())
	}
	cmds = append([]string{fmt.Sprintf("%s %s", powerKey(l.idx, l.single), cfg.stateOn())}, cmds...)
	return l.base.publish(ctx, "Backlog", strings.Join(cmds, "; "))
}

func (l *tasmotaLight) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	cfg := l.base.config()
	if cfg == nil {
		return nil
	}
	return l.base.publish(ctx, powerKey(l.idx, l.single), cfg.stateOff())
}

func extractFloatPair(v any) ([2]float64, bool) {
	switch x := v.(type) {
	case []float64:
		if len(x) >= 2 {
			return [2]float64{x[0], x[1]}, true
		}
	case *pyval.List:
		if x != nil && len(x.Items) >= 2 {
			a, ok1 := toFloat(x.Items[0])
			b, ok2 := toFloat(x.Items[1])
			if ok1 && ok2 {
				return [2]float64{a, b}, true
			}
		}
	}
	return [2]float64{}, false
}

// --- Sensor (telemetry & diagnostic status sensors) ---

type tasmotaSensorSpec struct {
	uniqueID        string
	name            string
	path            []string
	statPath        []string
	statusTopic     int // -1 for telemetry sensor (tele/SENSOR + stat/STATUS8/10)
	deviceClass     string
	stateClass      string
	icon            string
	unit            string
	entityCategory  string
	disabledDefault bool
	isRestartTime   bool
}

type tasmotaSensor struct {
	sensor.Entity
	base tasmotaBase
	spec tasmotaSensorSpec

	stateMu sync.Mutex
	val     any
}

func newTasmotaSensor(m *mqtt.MQTT, cfg *tasmotaConfig, spec tasmotaSensorSpec) *tasmotaSensor {
	s := &tasmotaSensor{
		base: newTasmotaBase(m, cfg, spec.uniqueID, spec.name),
		spec: spec,
	}
	uid := spec.uniqueID
	s.Attr.UniqueID = &uid
	s.Attr.HasEntityName = entity.Set(true)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.DeviceInfo = s.base.deviceInfo()
	if spec.deviceClass != "" {
		dc := spec.deviceClass
		s.Attr.DeviceClass = entity.Set(&dc)
	}
	if spec.stateClass != "" {
		sc := spec.stateClass
		s.AttrStateClass = entity.Set(&sc)
	}
	if spec.icon != "" {
		ic := spec.icon
		s.Attr.Icon = entity.Set(&ic)
	}
	if spec.unit != "" {
		u := spec.unit
		s.AttrNativeUnitOfMeasurement = entity.Set(&u)
	}
	if spec.entityCategory != "" {
		cat := spec.entityCategory
		s.Attr.EntityCategory = entity.Set(&cat)
	}
	if spec.disabledDefault {
		s.Attr.RegistryEnabledDefault = entity.Set(false)
	}
	return s
}

func (s *tasmotaSensor) Name() entity.Opt[*string] { return s.base.currentName() }
func (s *tasmotaSensor) Available() bool           { return s.base.available() }
func (s *tasmotaSensor) DeviceInfo() *registry.DeviceInfo {
	return s.base.deviceInfo()
}

func (s *tasmotaSensor) NativeValue() any {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.val
}

func (s *tasmotaSensor) AddedToHass(context.Context) error {
	s.base.startAvailability(func() { writeEntityState(s) }, s.subscribeTopics)
	return nil
}

func (s *tasmotaSensor) WillRemoveFromHass(context.Context) error {
	s.base.stopAll()
	return nil
}

func (s *tasmotaSensor) subscribeTopics(cfg *tasmotaConfig) []func() {
	var unsubs []func()
	if s.spec.statusTopic < 0 {
		// Telemetry sensor: tele/<t>/SENSOR, stat/<t>/STATUS8, stat/<t>/STATUS10.
		if u, err := s.base.mqtt.Subscribe(cfg.topicTeleSensor(), 0, func(msg mqtt.Message) {
			s.handlePayload(msg.Payload, s.spec.path)
		}); err == nil {
			unsubs = append(unsubs, u)
		}
		statPath := append([]string{"StatusSNS"}, s.spec.path...)
		for _, n := range []int{8, 10} {
			if u, err := s.base.mqtt.Subscribe(cfg.topicStatStatus(n), 0, func(msg mqtt.Message) {
				s.handlePayload(msg.Payload, statPath)
			}); err == nil {
				unsubs = append(unsubs, u)
			}
		}
		return unsubs
	}
	// Diagnostic status sensor.
	if len(s.spec.path) > 0 {
		if u, err := s.base.mqtt.Subscribe(cfg.topicTeleState(), 0, func(msg mqtt.Message) {
			s.handlePayload(msg.Payload, s.spec.path)
		}); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	if len(s.spec.statPath) > 0 {
		if u, err := s.base.mqtt.Subscribe(cfg.topicStatStatus(s.spec.statusTopic), 0, func(msg mqtt.Message) {
			s.handlePayload(msg.Payload, s.spec.statPath)
		}); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	return unsubs
}

func (s *tasmotaSensor) handlePayload(payload []byte, path []string) {
	m, ok := parseJSONMap(payload)
	if !ok {
		return
	}
	raw, ok := lookupPath(m, path)
	if !ok || raw == nil {
		return
	}
	val := normalizeJSONValue(raw)
	if s.spec.isRestartTime {
		sec, ok := toFloat(raw)
		if !ok {
			return
		}
		restart := time.Now().UTC().Add(-time.Duration(sec * float64(time.Second))).Truncate(time.Second)
		val = restart.Format(time.RFC3339)
	}
	s.stateMu.Lock()
	s.val = val
	s.stateMu.Unlock()
	writeEntityState(s)
}

// --- Binary Sensor (Tasmota switch input) ---

type tasmotaBinarySensor struct {
	binarysensor.Entity
	base tasmotaBase
	idx  int

	stateMu sync.Mutex
	isOn    *bool
}

func newTasmotaBinarySensor(m *mqtt.MQTT, cfg *tasmotaConfig, idx int) *tasmotaBinarySensor {
	uid := fmt.Sprintf("%s_binary_sensor_switch_%d", cfg.MAC, idx+1)
	name := cfg.switchName(idx)
	b := &tasmotaBinarySensor{
		base: newTasmotaBase(m, cfg, uid, name),
		idx:  idx,
	}
	b.Attr.UniqueID = &uid
	b.Attr.HasEntityName = entity.Set(true)
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.DeviceInfo = b.base.deviceInfo()
	return b
}

func (b *tasmotaBinarySensor) Name() entity.Opt[*string] { return b.base.currentName() }
func (b *tasmotaBinarySensor) Available() bool           { return b.base.available() }
func (b *tasmotaBinarySensor) DeviceInfo() *registry.DeviceInfo {
	return b.base.deviceInfo()
}

func (b *tasmotaBinarySensor) IsOn() *bool {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if b.isOn == nil {
		return nil
	}
	v := *b.isOn
	return &v
}

func (b *tasmotaBinarySensor) AddedToHass(context.Context) error {
	b.base.startAvailability(func() { writeEntityState(b) }, b.subscribeTopics)
	return nil
}

func (b *tasmotaBinarySensor) WillRemoveFromHass(context.Context) error {
	b.base.stopAll()
	return nil
}

func (b *tasmotaBinarySensor) subscribeTopics(cfg *tasmotaConfig) []func() {
	var unsubs []func()
	for _, topic := range []string{cfg.topicStatResult(), cfg.topicTeleSensor(), cfg.topicStatStatus(8), cfg.topicStatStatus(10)} {
		if u, err := b.base.mqtt.Subscribe(topic, 0, b.handleMessage); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	return unsubs
}

func (b *tasmotaBinarySensor) handleMessage(msg mqtt.Message) {
	m, ok := parseJSONMap(msg.Payload)
	if !ok {
		return
	}
	if sns, ok := m["StatusSNS"].(map[string]any); ok {
		m = sns
	}
	cfg := b.base.config()
	if cfg == nil {
		return
	}
	key := fmt.Sprintf("Switch%d", b.idx+1)
	raw, ok := m[key]
	if !ok {
		return
	}
	var stateStr string
	switch v := raw.(type) {
	case string:
		stateStr = v
	case map[string]any:
		if act, ok := v["Action"].(string); ok {
			stateStr = act
		}
	}
	if stateStr == "" {
		return
	}
	var on bool
	switch {
	case stateStr == cfg.stateOn() || strings.EqualFold(stateStr, "ON"):
		on = true
	case stateStr == cfg.stateOff() || strings.EqualFold(stateStr, "OFF"):
		on = false
	default:
		return
	}
	b.stateMu.Lock()
	b.isOn = &on
	b.stateMu.Unlock()
	writeEntityState(b)
}

// --- Fan (Tasmota iFan02/iFan03) ---

type tasmotaFan struct {
	fan.Entity
	base tasmotaBase

	stateMu   sync.Mutex
	speed     *int
	lastSpeed int
}

func newTasmotaFan(m *mqtt.MQTT, cfg *tasmotaConfig) *tasmotaFan {
	uid := fmt.Sprintf("%s_fan_fan_1", cfg.MAC)
	name := "Fan"
	f := &tasmotaFan{
		base:      newTasmotaBase(m, cfg, uid, name),
		lastSpeed: fanSpeedMedium,
	}
	f.Attr.UniqueID = &uid
	f.Attr.HasEntityName = entity.Set(true)
	f.Attr.ShouldPoll = entity.Set(false)
	f.Attr.DeviceInfo = f.base.deviceInfo()
	f.AttrSpeedCount = 3
	feats := int64(fan.FeatureSetSpeed | fan.FeatureTurnOff | fan.FeatureTurnOn)
	f.Attr.SupportedFeatures = &feats
	return f
}

func (f *tasmotaFan) Name() entity.Opt[*string] { return f.base.currentName() }
func (f *tasmotaFan) Available() bool           { return f.base.available() }
func (f *tasmotaFan) DeviceInfo() *registry.DeviceInfo {
	return f.base.deviceInfo()
}

func (f *tasmotaFan) IsOn() *bool {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()
	if f.speed == nil {
		return nil
	}
	v := *f.speed > 0
	return &v
}

func (f *tasmotaFan) Percentage() *int64 {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()
	if f.speed == nil {
		return nil
	}
	pct := fanSpeedToPercentage(*f.speed)
	return &pct
}

func fanSpeedToPercentage(speed int) int64 {
	switch speed {
	case fanSpeedLow:
		return 33
	case fanSpeedMedium:
		return 66
	case fanSpeedHigh:
		return 100
	default:
		return 0
	}
}

func percentageToFanSpeed(pct int64) int {
	switch {
	case pct <= 0:
		return fanSpeedOff
	case pct <= 33:
		return fanSpeedLow
	case pct <= 66:
		return fanSpeedMedium
	default:
		return fanSpeedHigh
	}
}

func (f *tasmotaFan) AddedToHass(context.Context) error {
	f.base.startAvailability(func() { writeEntityState(f) }, f.subscribeTopics)
	return nil
}

func (f *tasmotaFan) WillRemoveFromHass(context.Context) error {
	f.base.stopAll()
	return nil
}

func (f *tasmotaFan) subscribeTopics(cfg *tasmotaConfig) []func() {
	var unsubs []func()
	for _, topic := range []string{cfg.topicTeleState(), cfg.topicStatResult()} {
		if u, err := f.base.mqtt.Subscribe(topic, 0, f.handleState); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	return unsubs
}

func (f *tasmotaFan) handleState(msg mqtt.Message) {
	m, ok := parseJSONMap(msg.Payload)
	if !ok {
		return
	}
	raw, ok := m["FanSpeed"]
	if !ok {
		return
	}
	sp, ok := toInt64(raw)
	if !ok {
		return
	}
	iv := int(sp)
	f.stateMu.Lock()
	f.speed = &iv
	if iv > 0 {
		f.lastSpeed = iv
	}
	f.stateMu.Unlock()
	writeEntityState(f)
}

func (f *tasmotaFan) SetPercentage(ctx context.Context, percentage int64) error {
	return f.base.publish(ctx, "FanSpeed", strconv.Itoa(percentageToFanSpeed(percentage)))
}

func (f *tasmotaFan) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if params != nil {
		if v, ok := params.Get("percentage"); ok && v != nil {
			if pct, ok := toInt64(v); ok {
				return f.SetPercentage(ctx, pct)
			}
		}
	}
	f.stateMu.Lock()
	sp := f.lastSpeed
	f.stateMu.Unlock()
	return f.base.publish(ctx, "FanSpeed", strconv.Itoa(sp))
}

func (f *tasmotaFan) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return f.base.publish(ctx, "FanSpeed", "0")
}

// --- Cover (Tasmota shutter) ---

type tasmotaCover struct {
	cover.Entity
	base tasmotaBase
	idx  int

	stateMu   sync.Mutex
	pos       *int64
	dir       int64
	isClosed  *bool
	isOpening *bool
	isClosing *bool
}

func newTasmotaCover(m *mqtt.MQTT, cfg *tasmotaConfig, idx int) *tasmotaCover {
	uid := fmt.Sprintf("%s_shutter_shutter_%d", cfg.MAC, idx+1)
	name := fmt.Sprintf("Shutter %d", idx+1)
	c := &tasmotaCover{
		base: newTasmotaBase(m, cfg, uid, name),
		idx:  idx,
	}
	c.Attr.UniqueID = &uid
	c.Attr.HasEntityName = entity.Set(true)
	c.Attr.ShouldPoll = entity.Set(false)
	c.Attr.DeviceInfo = c.base.deviceInfo()
	feats := int64(cover.FeatureOpen | cover.FeatureClose | cover.FeatureStop | cover.FeatureSetPosition)
	c.Attr.SupportedFeatures = &feats
	return c
}

func (c *tasmotaCover) Name() entity.Opt[*string] { return c.base.currentName() }
func (c *tasmotaCover) Available() bool           { return c.base.available() }
func (c *tasmotaCover) DeviceInfo() *registry.DeviceInfo {
	return c.base.deviceInfo()
}

func (c *tasmotaCover) AddedToHass(context.Context) error {
	c.base.startAvailability(func() { writeEntityState(c) }, c.subscribeTopics)
	return nil
}

func (c *tasmotaCover) WillRemoveFromHass(context.Context) error {
	c.base.stopAll()
	return nil
}

func (c *tasmotaCover) subscribeTopics(cfg *tasmotaConfig) []func() {
	var unsubs []func()
	for _, topic := range []string{cfg.topicStatResult(), cfg.topicTeleSensor(), cfg.topicStatStatus(8), cfg.topicStatStatus(10)} {
		if u, err := c.base.mqtt.Subscribe(topic, 0, c.handleMessage); err == nil {
			unsubs = append(unsubs, u)
		}
	}
	return unsubs
}

func (c *tasmotaCover) handleMessage(msg mqtt.Message) {
	m, ok := parseJSONMap(msg.Payload)
	if !ok {
		return
	}
	if sns, ok := m["StatusSNS"].(map[string]any); ok {
		m = sns
	}
	key := fmt.Sprintf("Shutter%d", c.idx+1)
	sh, ok := m[key].(map[string]any)
	if !ok {
		return
	}
	c.stateMu.Lock()
	if p, ok := toInt64(sh["Position"]); ok {
		c.pos = &p
		c.AttrCurrentCoverPosition = p
		closed := p == 0
		c.isClosed = &closed
		c.AttrIsClosed = &closed
	}
	if d, ok := toInt64(sh["Direction"]); ok {
		c.dir = d
		opening := d > 0
		closing := d < 0
		c.isOpening = &opening
		c.isClosing = &closing
		c.AttrIsOpening = &opening
		c.AttrIsClosing = &closing
	}
	c.stateMu.Unlock()
	writeEntityState(c)
}

func (c *tasmotaCover) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return c.base.publish(ctx, fmt.Sprintf("ShutterOpen%d", c.idx+1), "")
}

func (c *tasmotaCover) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return c.base.publish(ctx, fmt.Sprintf("ShutterClose%d", c.idx+1), "")
}

func (c *tasmotaCover) StopCover(ctx context.Context, _ *pyval.Dict) error {
	return c.base.publish(ctx, fmt.Sprintf("ShutterStop%d", c.idx+1), "")
}

func (c *tasmotaCover) SetCoverPosition(ctx context.Context, params *pyval.Dict) error {
	if params == nil {
		return nil
	}
	v, ok := params.Get("position")
	if !ok {
		return nil
	}
	pos, ok := toInt64(v)
	if !ok {
		return nil
	}
	return c.base.publish(ctx, fmt.Sprintf("ShutterPosition%d", c.idx+1), strconv.FormatInt(pos, 10))
}
