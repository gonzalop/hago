package commandline

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/rest"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/template"
)

func templateVarsForValue(env *template.Env, entityID string, raw *string) map[string]any {
	vars := make(map[string]any, 4)
	if raw != nil {
		vars["value"] = *raw
		if j, err := pyval.FromJSON([]byte(*raw)); err == nil {
			vars["value_json"] = j
		}
	} else {
		vars["value"] = nil
	}
	if entityID != "" && env != nil {
		vars["entity_id"] = entityID
		vars["this"] = env.StateFromEntityID(entityID)
	}
	return vars
}

func renderAvailability(env *template.Env, tmpl string, vars map[string]any) bool {
	if tmpl == "" || env == nil {
		return true
	}
	val, _, err := env.RenderHA(tmpl, vars, template.RenderOptions{ParseResult: true})
	if err != nil {
		return false
	}
	return pyval.Truthy(val)
}

func renderIcon(env *template.Env, tmpl string, vars map[string]any) *string {
	if tmpl == "" || env == nil {
		return nil
	}
	_, rendered, err := env.RenderHA(tmpl, vars, template.RenderOptions{ParseResult: false})
	if err != nil || rendered == "" {
		return nil
	}
	return &rendered
}

func mapToPyDict(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	for k, v := range m {
		d.Set(k, goToPyval(v))
	}
	return d
}

func goToPyval(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case bool, string, int64, float64:
		return x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case []any:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = goToPyval(item)
		}
		return &pyval.List{Items: items}
	case map[string]any:
		return mapToPyDict(x)
	default:
		return x
	}
}

func startPeriodicPoll(ctx context.Context, wg *sync.WaitGroup, interval time.Duration, fn func(context.Context)) (cancel func()) {
	pctx, pcancel := context.WithCancel(ctx)
	done := make(chan struct{})
	if wg != nil {
		wg.Add(1)
	}
	go func() {
		defer close(done)
		if wg != nil {
			defer wg.Done()
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-pctx.Done():
				return
			case <-t.C:
				fn(pctx)
			}
		}
	}()
	return func() {
		pcancel()
		<-done
	}
}

func coerceSensorValue(dc *string, v any) any {
	if v == nil || dc == nil {
		return v
	}
	switch *dc {
	case sensor.DeviceClassTimestamp, sensor.DeviceClassUptime:
		if dt, ok := v.(pyval.DateTime); ok {
			return dt
		}
		if dt, ok := dtutil.ParseDatetime(pyval.Str(v)); ok {
			return dt
		}
		return nil
	case sensor.DeviceClassDate:
		if d, ok := v.(pyval.Date); ok {
			return d
		}
		if d, ok := dtutil.ParseDate(pyval.Str(v)); ok {
			return d
		}
		return nil
	}
	return v
}

// Sensor is a command_line sensor entity.
type Sensor struct {
	sensor.Entity

	command       string
	timeout       time.Duration
	scanInterval  time.Duration
	valueTmpl     string
	iconTmpl      string
	availTmpl     string
	jsonAttrs     []string
	jsonAttrsPath string
	env           *template.Env
	log           *slog.Logger
	offline       bool
	parentCtx     context.Context
	wg            *sync.WaitGroup

	availOK  bool
	updateMu sync.Mutex
	stopPoll func()
}

var _ entity.Updater = (*Sensor)(nil)

func newSensor(parentCtx context.Context, wg *sync.WaitGroup, conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *Sensor {
	name := strField(conf, "name")
	if name == "" {
		name = DefaultSensorName
	}
	s := &Sensor{
		command:       strField(conf, "command"),
		timeout:       timeoutFromDict(conf),
		scanInterval:  scanIntervalFromDict(conf, DefaultSensorScanInterval),
		valueTmpl:     strField(conf, "value_template"),
		iconTmpl:      strField(conf, "icon"),
		availTmpl:     strField(conf, "availability"),
		jsonAttrs:     stringListFromDict(conf, "json_attributes"),
		jsonAttrsPath: strField(conf, "json_attributes_path"),
		env:           env,
		log:           log,
		offline:       offline,
		parentCtx:     parentCtx,
		wg:            wg,
		availOK:       true,
	}
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Name = entity.Set(new(name))
	if uid := strField(conf, "unique_id"); uid != "" {
		s.Attr.UniqueID = &uid
	}
	if uom := strField(conf, "unit_of_measurement"); uom != "" {
		s.AttrNativeUnitOfMeasurement = entity.Set(&uom)
	}
	if dc := strField(conf, "device_class"); dc != "" {
		s.Attr.DeviceClass = entity.Set(&dc)
	}
	if sc := strField(conf, "state_class"); sc != "" {
		s.AttrStateClass = entity.Set(&sc)
	}
	return s
}

// Available reports whether the sensor is available.
func (s *Sensor) Available() bool { return s.availOK }

// AddedToHass runs the initial command and starts the polling ticker.
func (s *Sensor) AddedToHass(ctx context.Context) error {
	if !s.offline {
		s.updateEntityState(ctx)
		s.stopPoll = startPeriodicPoll(s.parentCtx, s.wg, s.scanInterval, s.updateEntityState)
		s.OnRemove(func() {
			if s.stopPoll != nil {
				s.stopPoll()
			}
		})
	}
	return nil
}

// Update implements entity.Updater for homeassistant.update_entity.
func (s *Sensor) Update(ctx context.Context) error {
	if !s.offline {
		s.updateEntityState(ctx)
	}
	return nil
}

func (s *Sensor) updateEntityState(ctx context.Context) {
	if !s.updateMu.TryLock() {
		if s.log != nil {
			s.log.Warn("command_line sensor update took longer than scan_interval", "entity_id", s.EntityID())
		}
		return
	}
	defer s.updateMu.Unlock()

	cmd, ok := renderTemplateArgs(s.env, s.command, s.log)
	if !ok {
		return
	}
	raw, _ := checkOutputOrLog(ctx, cmd, s.timeout, s.log)
	vars := templateVarsForValue(s.env, s.EntityID(), raw)
	if !renderAvailability(s.env, s.availTmpl, vars) {
		s.Mutate(func() { s.availOK = false })
		entity.WriteState(s)
		return
	}

	var extra *pyval.Dict
	if len(s.jsonAttrs) > 0 {
		extra = mapToPyDict(rest.ParseJSONAttributes(raw, s.jsonAttrs, s.jsonAttrsPath, s.log))
		if s.valueTmpl == "" {
			icon := renderIcon(s.env, s.iconTmpl, vars)
			s.Mutate(func() {
				s.availOK = true
				s.AttrNativeValue = nil
				s.Attr.ExtraStateAttributes = entity.Set(extra)
				if s.iconTmpl != "" {
					s.Attr.Icon = entity.Set(icon)
				}
			})
			entity.WriteState(s)
			return
		}
	}

	var val any
	if raw != nil {
		if s.valueTmpl != "" && s.env != nil {
			_, rendered, err := s.env.RenderHA(s.valueTmpl, vars, template.RenderOptions{ParseResult: false})
			if err != nil {
				if s.log != nil {
					s.log.Warn("command_line sensor value_template error", "entity_id", s.EntityID(), "error", err)
				}
				val = nil
			} else {
				val = coerceSensorValue(s.DeviceClass(), rendered)
			}
		} else {
			val = coerceSensorValue(s.DeviceClass(), *raw)
		}
	}
	icon := renderIcon(s.env, s.iconTmpl, vars)
	s.Mutate(func() {
		s.availOK = true
		s.AttrNativeValue = val
		if extra != nil {
			s.Attr.ExtraStateAttributes = entity.Set(extra)
		}
		if s.iconTmpl != "" {
			s.Attr.Icon = entity.Set(icon)
		}
	})
	entity.WriteState(s)
}

// BinarySensor is a command_line binary_sensor entity.
type BinarySensor struct {
	binarysensor.Entity

	command       string
	timeout       time.Duration
	scanInterval  time.Duration
	payloadOn     string
	payloadOff    string
	valueTmpl     string
	iconTmpl      string
	availTmpl     string
	jsonAttrs     []string
	jsonAttrsPath string
	env           *template.Env
	log           *slog.Logger
	offline       bool
	parentCtx     context.Context
	wg            *sync.WaitGroup

	availOK  bool
	updateMu sync.Mutex
	stopPoll func()
}

var _ entity.Updater = (*BinarySensor)(nil)

func newBinarySensor(parentCtx context.Context, wg *sync.WaitGroup, conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *BinarySensor {
	name := strField(conf, "name")
	if name == "" {
		name = DefaultBinarySensorName
	}
	b := &BinarySensor{
		command:       strField(conf, "command"),
		timeout:       timeoutFromDict(conf),
		scanInterval:  scanIntervalFromDict(conf, DefaultBinarySensorScanInterval),
		payloadOn:     strFieldOr(conf, "payload_on", DefaultPayloadOn),
		payloadOff:    strFieldOr(conf, "payload_off", DefaultPayloadOff),
		valueTmpl:     strField(conf, "value_template"),
		iconTmpl:      strField(conf, "icon"),
		availTmpl:     strField(conf, "availability"),
		jsonAttrs:     stringListFromDict(conf, "json_attributes"),
		jsonAttrsPath: strField(conf, "json_attributes_path"),
		env:           env,
		log:           log,
		offline:       offline,
		parentCtx:     parentCtx,
		wg:            wg,
		availOK:       true,
	}
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.Name = entity.Set(new(name))
	if uid := strField(conf, "unique_id"); uid != "" {
		b.Attr.UniqueID = &uid
	}
	if dc := strField(conf, "device_class"); dc != "" {
		b.Attr.DeviceClass = entity.Set(&dc)
	}
	return b
}

// Available reports whether the binary sensor is available.
func (b *BinarySensor) Available() bool { return b.availOK }

// AddedToHass runs the initial command and starts the polling ticker.
func (b *BinarySensor) AddedToHass(ctx context.Context) error {
	if !b.offline {
		b.updateEntityState(ctx)
		b.stopPoll = startPeriodicPoll(b.parentCtx, b.wg, b.scanInterval, b.updateEntityState)
		b.OnRemove(func() {
			if b.stopPoll != nil {
				b.stopPoll()
			}
		})
	}
	return nil
}

// Update implements entity.Updater for homeassistant.update_entity.
func (b *BinarySensor) Update(ctx context.Context) error {
	if !b.offline {
		b.updateEntityState(ctx)
	}
	return nil
}

func (b *BinarySensor) updateEntityState(ctx context.Context) {
	if !b.updateMu.TryLock() {
		if b.log != nil {
			b.log.Warn("command_line binary_sensor update took longer than scan_interval", "entity_id", b.EntityID())
		}
		return
	}
	defer b.updateMu.Unlock()

	cmd, ok := renderTemplateArgs(b.env, b.command, b.log)
	if !ok {
		return
	}
	raw, _ := checkOutputOrLog(ctx, cmd, b.timeout, b.log)
	vars := templateVarsForValue(b.env, b.EntityID(), raw)
	if !renderAvailability(b.env, b.availTmpl, vars) {
		b.Mutate(func() { b.availOK = false })
		entity.WriteState(b)
		return
	}

	var extra *pyval.Dict
	if len(b.jsonAttrs) > 0 {
		extra = mapToPyDict(rest.ParseJSONAttributes(raw, b.jsonAttrs, b.jsonAttrsPath, b.log))
	}

	var valStr *string
	if b.valueTmpl != "" && b.env != nil {
		_, rendered, err := b.env.RenderHA(b.valueTmpl, vars, template.RenderOptions{ParseResult: false})
		if err == nil {
			valStr = &rendered
		}
	} else {
		valStr = raw
	}

	var isOn *bool
	if valStr != nil {
		switch *valStr {
		case b.payloadOn:
			isOn = new(true)
		case b.payloadOff:
			isOn = new(false)
		}
	}
	icon := renderIcon(b.env, b.iconTmpl, vars)
	b.Mutate(func() {
		b.availOK = true
		b.AttrIsOn = isOn
		if extra != nil {
			b.Attr.ExtraStateAttributes = entity.Set(extra)
		}
		if b.iconTmpl != "" {
			b.Attr.Icon = entity.Set(icon)
		}
	})
	entity.WriteState(b)
}

// Switch is a command_line switch entity.
type Switch struct {
	switchcomp.Entity

	commandOn    string
	commandOff   string
	commandState string
	valueTmpl    string
	iconTmpl     string
	availTmpl    string
	timeout      time.Duration
	scanInterval time.Duration
	env          *template.Env
	log          *slog.Logger
	offline      bool
	parentCtx    context.Context
	wg           *sync.WaitGroup

	availOK  bool
	updateMu sync.Mutex
	stopPoll func()
}

var (
	_ entity.Updater = (*Switch)(nil)
)

func newSwitch(parentCtx context.Context, wg *sync.WaitGroup, conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *Switch {
	name := strField(conf, "name")
	sw := &Switch{
		commandOn:    strFieldOr(conf, "command_on", "true"),
		commandOff:   strFieldOr(conf, "command_off", "true"),
		commandState: strField(conf, "command_state"),
		valueTmpl:    strField(conf, "value_template"),
		iconTmpl:     strField(conf, "icon"),
		availTmpl:    strField(conf, "availability"),
		timeout:      timeoutFromDict(conf),
		scanInterval: scanIntervalFromDict(conf, DefaultSwitchScanInterval),
		env:          env,
		log:          log,
		offline:      offline,
		parentCtx:    parentCtx,
		wg:           wg,
		availOK:      true,
	}
	sw.Attr.ShouldPoll = entity.Set(false)
	sw.Attr.Name = entity.Set(new(name))
	sw.AttrIsOn = new(false)
	if uid := strField(conf, "unique_id"); uid != "" {
		sw.Attr.UniqueID = &uid
	}
	return sw
}

// Available reports whether the switch is available.
func (sw *Switch) Available() bool { return sw.availOK }

// AssumedState reports true when no command_state is configured.
func (sw *Switch) AssumedState() bool { return sw.commandState == "" }

// AddedToHass starts polling when command_state is configured.
func (sw *Switch) AddedToHass(_ context.Context) error {
	if !sw.offline && sw.commandState != "" {
		sw.stopPoll = startPeriodicPoll(sw.parentCtx, sw.wg, sw.scanInterval, sw.updateEntityState)
		sw.OnRemove(func() {
			if sw.stopPoll != nil {
				sw.stopPoll()
			}
		})
	}
	return nil
}

// Update implements entity.Updater for homeassistant.update_entity.
func (sw *Switch) Update(ctx context.Context) error {
	if !sw.offline {
		sw.updateEntityState(ctx)
	}
	return nil
}

func (sw *Switch) updateEntityState(ctx context.Context) {
	if sw.commandState == "" {
		return
	}
	if !sw.updateMu.TryLock() {
		if sw.log != nil {
			sw.log.Warn("command_line switch update took longer than scan_interval", "entity_id", sw.EntityID())
		}
		return
	}
	defer sw.updateMu.Unlock()

	var payload string
	if sw.valueTmpl != "" {
		raw, ok := checkOutputOrLog(ctx, resolvedCommand{shell: sw.commandState}, sw.timeout, sw.log)
		if ok && raw != nil {
			payload = *raw
		} else {
			payload = "None"
		}
	} else {
		code := callShellWithTimeout(ctx, resolvedCommand{shell: sw.commandState}, sw.timeout, false, sw.log)
		if code == 0 {
			payload = "True"
		} else {
			payload = "False"
		}
	}

	vars := templateVarsForValue(sw.env, sw.EntityID(), &payload)
	if !renderAvailability(sw.env, sw.availTmpl, vars) {
		sw.Mutate(func() { sw.availOK = false })
		entity.WriteState(sw)
		return
	}

	var rendered string
	if sw.valueTmpl != "" && sw.env != nil {
		_, out, err := sw.env.RenderHA(sw.valueTmpl, vars, template.RenderOptions{ParseResult: false})
		if err == nil {
			rendered = out
		}
	}
	var isOn *bool
	effective := rendered
	if effective == "" {
		effective = payload
	}
	if effective != "" {
		isOn = new(strings.EqualFold(effective, "true"))
	}
	icon := renderIcon(sw.env, sw.iconTmpl, vars)
	sw.Mutate(func() {
		sw.availOK = true
		sw.AttrIsOn = isOn
		if sw.iconTmpl != "" {
			sw.Attr.Icon = entity.Set(icon)
		}
	})
	entity.WriteState(sw)
}

// TurnOn runs command_on and refreshes state.
func (sw *Switch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if sw.offline {
		return nil
	}
	ok := callShellWithTimeout(ctx, resolvedCommand{shell: sw.commandOn}, sw.timeout, true, sw.log) == 0
	if ok && sw.commandState == "" {
		sw.Mutate(func() { sw.AttrIsOn = new(true) })
		entity.WriteState(sw)
	}
	sw.updateEntityState(ctx)
	return nil
}

// TurnOff runs command_off and refreshes state.
func (sw *Switch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if sw.offline {
		return nil
	}
	ok := callShellWithTimeout(ctx, resolvedCommand{shell: sw.commandOff}, sw.timeout, true, sw.log) == 0
	if ok && sw.commandState == "" {
		sw.Mutate(func() { sw.AttrIsOn = new(false) })
		entity.WriteState(sw)
	}
	sw.updateEntityState(ctx)
	return nil
}

// Cover is a command_line cover entity.
type Cover struct {
	cover.Entity

	commandOpen  string
	commandClose string
	commandStop  string
	commandState string
	valueTmpl    string
	iconTmpl     string
	availTmpl    string
	timeout      time.Duration
	scanInterval time.Duration
	env          *template.Env
	log          *slog.Logger
	offline      bool
	parentCtx    context.Context
	wg           *sync.WaitGroup

	availOK  bool
	pos      *int64
	updateMu sync.Mutex
	stopPoll func()
}

var (
	_ entity.Updater = (*Cover)(nil)
	_ cover.Opener   = (*Cover)(nil)
	_ cover.Closer   = (*Cover)(nil)
	_ cover.Stopper  = (*Cover)(nil)
)

func newCover(parentCtx context.Context, wg *sync.WaitGroup, conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *Cover {
	name := strField(conf, "name")
	c := &Cover{
		commandOpen:  strFieldOr(conf, "command_open", "true"),
		commandClose: strFieldOr(conf, "command_close", "true"),
		commandStop:  strFieldOr(conf, "command_stop", "true"),
		commandState: strField(conf, "command_state"),
		valueTmpl:    strField(conf, "value_template"),
		iconTmpl:     strField(conf, "icon"),
		availTmpl:    strField(conf, "availability"),
		timeout:      timeoutFromDict(conf),
		scanInterval: scanIntervalFromDict(conf, DefaultCoverScanInterval),
		env:          env,
		log:          log,
		offline:      offline,
		parentCtx:    parentCtx,
		wg:           wg,
		availOK:      true,
	}
	c.Attr.ShouldPoll = entity.Set(false)
	c.Attr.Name = entity.Set(new(name))
	if uid := strField(conf, "unique_id"); uid != "" {
		c.Attr.UniqueID = &uid
	}
	if dc := strField(conf, "device_class"); dc != "" {
		c.Attr.DeviceClass = entity.Set(&dc)
	}
	return c
}

// Available reports whether the cover is available.
func (c *Cover) Available() bool { return c.availOK }

// CurrentCoverPosition returns the cover position (0-100) or nil if unknown.
func (c *Cover) CurrentCoverPosition() any {
	if c.pos == nil {
		return nil
	}
	return *c.pos
}

// IsClosed reports whether the cover position is 0, or nil if unknown.
func (c *Cover) IsClosed() *bool {
	if c.pos == nil {
		return nil
	}
	return new(*c.pos == 0)
}

// AddedToHass starts polling when command_state is configured.
func (c *Cover) AddedToHass(_ context.Context) error {
	if !c.offline && c.commandState != "" {
		c.stopPoll = startPeriodicPoll(c.parentCtx, c.wg, c.scanInterval, c.updateEntityState)
		c.OnRemove(func() {
			if c.stopPoll != nil {
				c.stopPoll()
			}
		})
	}
	return nil
}

// Update implements entity.Updater for homeassistant.update_entity.
func (c *Cover) Update(ctx context.Context) error {
	if !c.offline {
		c.updateEntityState(ctx)
	}
	return nil
}

func (c *Cover) updateEntityState(ctx context.Context) {
	if c.commandState == "" {
		return
	}
	if !c.updateMu.TryLock() {
		if c.log != nil {
			c.log.Warn("command_line cover update took longer than scan_interval", "entity_id", c.EntityID())
		}
		return
	}
	defer c.updateMu.Unlock()

	raw, ok := checkOutputOrLog(ctx, resolvedCommand{shell: c.commandState}, c.timeout, c.log)
	payload := "None"
	if ok && raw != nil {
		payload = *raw
	}
	vars := templateVarsForValue(c.env, c.EntityID(), &payload)
	if !renderAvailability(c.env, c.availTmpl, vars) {
		c.Mutate(func() { c.availOK = false })
		entity.WriteState(c)
		return
	}

	effective := payload
	if c.valueTmpl != "" && c.env != nil {
		_, rendered, err := c.env.RenderHA(c.valueTmpl, vars, template.RenderOptions{ParseResult: false})
		if err != nil {
			effective = ""
		} else {
			effective = rendered
		}
	}

	var pos *int64
	if effective != "" && effective != "None" {
		if n, err := strconv.ParseInt(strings.TrimSpace(effective), 10, 64); err == nil {
			pos = &n
		}
	}
	icon := renderIcon(c.env, c.iconTmpl, vars)
	c.Mutate(func() {
		c.availOK = true
		c.pos = pos
		if c.iconTmpl != "" {
			c.Attr.Icon = entity.Set(icon)
		}
	})
	entity.WriteState(c)
}

// OpenCover runs command_open and refreshes state.
func (c *Cover) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	if c.offline {
		return nil
	}
	callShellWithTimeout(ctx, resolvedCommand{shell: c.commandOpen}, c.timeout, true, c.log)
	c.updateEntityState(ctx)
	return nil
}

// CloseCover runs command_close and refreshes state.
func (c *Cover) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	if c.offline {
		return nil
	}
	callShellWithTimeout(ctx, resolvedCommand{shell: c.commandClose}, c.timeout, true, c.log)
	c.updateEntityState(ctx)
	return nil
}

// StopCover runs command_stop and refreshes state.
func (c *Cover) StopCover(ctx context.Context, _ *pyval.Dict) error {
	if c.offline {
		return nil
	}
	callShellWithTimeout(ctx, resolvedCommand{shell: c.commandStop}, c.timeout, true, c.log)
	c.updateEntityState(ctx)
	return nil
}

func registerNotify(hass *core.Hass, env *template.Env, conf *pyval.Dict, log *slog.Logger, offline bool) string {
	name := strField(conf, "name")
	if name == "" {
		name = Domain
	}
	serviceName := slug.Slugify(name, "_")
	if serviceName == "" {
		serviceName = Domain
	}
	command := strField(conf, "command")
	timeout := timeoutFromDict(conf)

	hass.Services.Register(notify.Domain, serviceName, &core.Service{
		Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
			v, err := notify.ServiceSchema.Validate(data)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			if offline {
				return nil, nil
			}
			msg := strField(call.Data, notify.AttrMessage)
			cmd, ok := renderTemplateArgs(env, command, log)
			if !ok {
				return nil, nil
			}
			res, err := runShellCommand(ctx, cmd, timeout, []byte(msg), false)
			if err != nil {
				return nil, formatCommandError(cmd, err)
			}
			if res.exitCode != 0 && log != nil {
				log.Error("command_line notify command failed", "return_code", res.exitCode, "command", cmd.String())
			}
			return nil, nil
		},
	})
	return serviceName
}

func strField(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	return pyval.Str(v)
}

func strFieldOr(d *pyval.Dict, key, def string) string {
	if s := strField(d, key); s != "" {
		return s
	}
	return def
}

func timeoutFromDict(d *pyval.Dict) time.Duration {
	if d != nil {
		if v, ok := d.GetStr("command_timeout"); ok {
			if n, ok := v.(int64); ok && n > 0 {
				return time.Duration(n) * time.Second
			}
		}
	}
	return DefaultTimeout * time.Second
}

func scanIntervalFromDict(d *pyval.Dict, def time.Duration) time.Duration {
	if d != nil {
		if v, ok := d.GetStr("scan_interval"); ok {
			if td, ok := v.(pyval.TimeDelta); ok {
				dur := time.Duration(td.Days)*24*time.Hour +
					time.Duration(td.Seconds)*time.Second +
					time.Duration(td.Microseconds)*time.Microsecond
				if dur > 0 {
					return dur
				}
			}
		}
	}
	return def
}

func stringListFromDict(d *pyval.Dict, key string) []string {
	if d == nil {
		return nil
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, item := range l.Items {
		out = append(out, pyval.Str(item))
	}
	return out
}
