package rest

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/template"
)

// Coordinator polls a RestData on a scan_interval and notifies listeners.
type Coordinator struct {
	rest     *Data
	interval time.Duration
	env      *template.Env
	log      *slog.Logger
	offline  bool

	mu        sync.Mutex
	lastOK    bool
	listeners []func()
	cancel    context.CancelFunc
	done      chan struct{}
}

func newCoordinator(rest *Data, interval time.Duration, env *template.Env, log *slog.Logger, offline bool) *Coordinator {
	if interval <= 0 {
		interval = DefaultScanInterval
	}
	return &Coordinator{
		rest:     rest,
		interval: interval,
		env:      env,
		log:      log,
		offline:  offline,
		lastOK:   true,
	}
}

func (c *Coordinator) addListener(fn func()) {
	c.mu.Lock()
	c.listeners = append(c.listeners, fn)
	c.mu.Unlock()
}

func (c *Coordinator) lastUpdateSuccess() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastOK
}

// Refresh fetches fresh data and notifies all listeners.
func (c *Coordinator) Refresh(ctx context.Context) error {
	if c.offline {
		return nil
	}
	err := c.rest.Update(ctx, c.env, c.log)
	c.mu.Lock()
	c.lastOK = err == nil
	listeners := append([]func(){}, c.listeners...)
	c.mu.Unlock()
	for _, fn := range listeners {
		fn()
	}
	return err
}

func (c *Coordinator) start(parent context.Context) {
	if c.offline {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	c.mu.Lock()
	c.cancel = cancel
	c.done = done
	c.mu.Unlock()
	go func() {
		defer close(done)
		t := time.NewTicker(c.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_ = c.Refresh(ctx)
			}
		}
	}()
}

func (c *Coordinator) stop() {
	c.mu.Lock()
	cancel := c.cancel
	done := c.done
	c.cancel = nil
	c.done = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// commonTemplates holds shared template fields for REST entities.
type commonTemplates struct {
	nameTmpl         string
	iconTmpl         string
	pictureTmpl      string
	availabilityTmpl string
	valueTmpl        string
}

func commonTemplatesFromDict(d *pyval.Dict, defaultName string) commonTemplates {
	ct := commonTemplates{nameTmpl: defaultName}
	if v, ok := d.GetStr("name"); ok && v != nil {
		ct.nameTmpl = pyval.Str(v)
	}
	if v, ok := d.GetStr("icon"); ok && v != nil {
		ct.iconTmpl = pyval.Str(v)
	}
	if v, ok := d.GetStr("picture"); ok && v != nil {
		ct.pictureTmpl = pyval.Str(v)
	}
	if v, ok := d.GetStr("availability"); ok && v != nil {
		ct.availabilityTmpl = pyval.Str(v)
	}
	if v, ok := d.GetStr("value_template"); ok && v != nil {
		ct.valueTmpl = pyval.Str(v)
	}
	return ct
}

func templateVarsForValue(env *template.Env, entityID string, raw *string) map[string]any {
	vars := map[string]any{}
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
	if tmpl == "" {
		return true
	}
	val, _, err := env.RenderHA(tmpl, vars, template.RenderOptions{ParseResult: true})
	if err != nil {
		return false
	}
	return pyval.Truthy(val)
}

func renderOptionalString(env *template.Env, tmpl string, vars map[string]any) *string {
	if tmpl == "" {
		return nil
	}
	s, err := renderString(env, tmpl, vars)
	if err != nil || s == "" {
		return nil
	}
	return &s
}

func stringListFromDict(d *pyval.Dict, key string) []string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		if s := strings.TrimSpace(pyval.Str(it)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func optStrFromDict(d *pyval.Dict, key string) *string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

func boolFromDict(d *pyval.Dict, key string, def bool) bool {
	v, ok := d.GetStr(key)
	if !ok {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func scanIntervalFromDict(d *pyval.Dict) time.Duration {
	v, ok := d.GetStr("scan_interval")
	if !ok || v == nil {
		return DefaultScanInterval
	}
	if td, ok := v.(pyval.TimeDelta); ok {
		if dur := td.Duration(); dur > 0 {
			return dur
		}
	}
	return DefaultScanInterval
}

// Sensor implements a RESTful sensor entity.
type Sensor struct {
	sensor.Entity

	coord         *Coordinator
	rest          *Data
	env           *template.Env
	log           *slog.Logger
	tmpls         commonTemplates
	jsonAttrs     []string
	jsonAttrsPath string
	availOK       bool
	offline       bool
}

func newSensor(coord *Coordinator, rest *Data, conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *Sensor {
	s := &Sensor{
		coord:         coord,
		rest:          rest,
		env:           env,
		log:           log,
		tmpls:         commonTemplatesFromDict(conf, DefaultSensorName),
		jsonAttrs:     stringListFromDict(conf, "json_attributes"),
		jsonAttrsPath: strFromDict(conf, "json_attributes_path"),
		availOK:       true,
		offline:       offline,
	}
	name := renderOptionalString(env, s.tmpls.nameTmpl, nil)
	if name == nil {
		def := DefaultSensorName
		name = &def
	}
	s.Attr.Name = entity.Set(name)
	s.Attr.UniqueID = optStrFromDict(conf, "unique_id")
	if dc := optStrFromDict(conf, "device_class"); dc != nil {
		s.Attr.DeviceClass = entity.Set(dc)
	}
	if sc := optStrFromDict(conf, "state_class"); sc != nil {
		s.AttrStateClass = entity.Set(sc)
	}
	if u := optStrFromDict(conf, "unit_of_measurement"); u != nil {
		s.AttrNativeUnitOfMeasurement = entity.Set(u)
	}
	if v, ok := conf.GetStr("suggested_display_precision"); ok {
		if n, ok := v.(int64); ok {
			p := int(n)
			s.AttrSuggestedDisplayPrecision = entity.Set(&p)
		}
	}
	s.Attr.ForceUpdate = entity.Set(boolFromDict(conf, "force_update", DefaultForceUpdate))
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Icon = entity.Set(renderOptionalString(env, s.tmpls.iconTmpl, nil))
	s.Attr.EntityPicture = renderOptionalString(env, s.tmpls.pictureTmpl, nil)
	return s
}

func strFromDict(d *pyval.Dict, key string) string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	return pyval.Str(v)
}

// Available reports whether the sensor has valid data and availability is true.
func (s *Sensor) Available() bool {
	if s.offline {
		return false
	}
	if s.coord != nil && !s.coord.lastUpdateSuccess() {
		return false
	}
	return s.rest.Data() != nil && s.availOK
}

// AddedToHass applies the initial data and subscribes to coordinator updates.
func (s *Sensor) AddedToHass(ctx context.Context) error {
	if err := s.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	if !s.offline {
		s.updateFromRestData()
	}
	if s.coord != nil {
		s.coord.addListener(func() {
			s.updateFromRestData()
			entity.WriteState(s)
		})
	}
	return nil
}

// Update fetches fresh data (used by homeassistant.update_entity).
func (s *Sensor) Update(ctx context.Context) error {
	if s.offline {
		return nil
	}
	if s.coord != nil {
		return s.coord.Refresh(ctx)
	}
	_ = s.rest.Update(ctx, s.env, s.log)
	s.updateFromRestData()
	return nil
}

func (s *Sensor) updateFromRestData() {
	raw, err := s.rest.DataWithoutXML()
	if err != nil && s.log != nil {
		s.log.Warn("REST xml result could not be parsed and converted to JSON", "error", err)
	}
	vars := templateVarsForValue(s.env, s.EntityID(), raw)
	avail := renderAvailability(s.env, s.tmpls.availabilityTmpl, vars)
	if !avail {
		s.Mutate(func() { s.availOK = false })
		return
	}
	var extra *pyval.Dict
	if len(s.jsonAttrs) > 0 {
		m := ParseJSONAttributes(raw, s.jsonAttrs, s.jsonAttrsPath, s.log)
		extra = mapToPyDict(m)
	}
	var val any
	if raw != nil {
		if s.tmpls.valueTmpl != "" {
			_, rendered, rerr := s.env.RenderHA(s.tmpls.valueTmpl, vars, template.RenderOptions{ParseResult: false})
			if rerr != nil {
				if s.log != nil {
					s.log.Warn("Error rendering rest sensor value_template", "entity_id", s.EntityID(), "error", rerr)
				}
				val = nil
			} else {
				val = coerceSensorValue(s.DeviceClass(), rendered)
			}
		} else {
			val = coerceSensorValue(s.DeviceClass(), *raw)
		}
	}
	icon := renderOptionalString(s.env, s.tmpls.iconTmpl, vars)
	pic := renderOptionalString(s.env, s.tmpls.pictureTmpl, vars)
	s.Mutate(func() {
		s.availOK = true
		s.AttrNativeValue = val
		if extra != nil {
			s.Attr.ExtraStateAttributes = entity.Set(extra)
		}
		if s.tmpls.iconTmpl != "" {
			s.Attr.Icon = entity.Set(icon)
		}
		if s.tmpls.pictureTmpl != "" {
			s.Attr.EntityPicture = pic
		}
	})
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

func mapToPyDict(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	for k, v := range m {
		_ = d.Set(k, goToPyval(v))
	}
	return d
}

func goToPyval(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return mapToPyDict(x)
	case []any:
		l := pyval.NewList()
		for _, it := range x {
			l.Items = append(l.Items, goToPyval(it))
		}
		return l
	case float64:
		if float64(int64(x)) == x {
			return int64(x)
		}
		return x
	default:
		return v
	}
}

// BinarySensor implements a RESTful binary_sensor entity.
type BinarySensor struct {
	binarysensor.Entity

	coord   *Coordinator
	rest    *Data
	env     *template.Env
	log     *slog.Logger
	tmpls   commonTemplates
	availOK bool
	offline bool
}

func newBinarySensor(coord *Coordinator, rest *Data, conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *BinarySensor {
	b := &BinarySensor{
		coord:   coord,
		rest:    rest,
		env:     env,
		log:     log,
		tmpls:   commonTemplatesFromDict(conf, DefaultBinarySensorName),
		availOK: true,
		offline: offline,
	}
	name := renderOptionalString(env, b.tmpls.nameTmpl, nil)
	if name == nil {
		def := DefaultBinarySensorName
		name = &def
	}
	b.Attr.Name = entity.Set(name)
	b.Attr.UniqueID = optStrFromDict(conf, "unique_id")
	if dc := optStrFromDict(conf, "device_class"); dc != nil {
		b.Attr.DeviceClass = entity.Set(dc)
	}
	b.Attr.ForceUpdate = entity.Set(boolFromDict(conf, "force_update", DefaultForceUpdate))
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.Icon = entity.Set(renderOptionalString(env, b.tmpls.iconTmpl, nil))
	b.Attr.EntityPicture = renderOptionalString(env, b.tmpls.pictureTmpl, nil)
	return b
}

// Available reports whether the binary sensor has valid data and availability is true.
func (b *BinarySensor) Available() bool {
	if b.offline {
		return false
	}
	if b.coord != nil && !b.coord.lastUpdateSuccess() {
		return false
	}
	return b.rest.Data() != nil && b.availOK
}

// AddedToHass applies the initial data and subscribes to coordinator updates.
func (b *BinarySensor) AddedToHass(ctx context.Context) error {
	if err := b.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	if !b.offline {
		b.updateFromRestData()
	}
	if b.coord != nil {
		b.coord.addListener(func() {
			b.updateFromRestData()
			entity.WriteState(b)
		})
	}
	return nil
}

// Update fetches fresh data (used by homeassistant.update_entity).
func (b *BinarySensor) Update(ctx context.Context) error {
	if b.offline {
		return nil
	}
	if b.coord != nil {
		return b.coord.Refresh(ctx)
	}
	_ = b.rest.Update(ctx, b.env, b.log)
	b.updateFromRestData()
	return nil
}

func (b *BinarySensor) updateFromRestData() {
	if b.rest.Data() == nil {
		off := false
		b.Mutate(func() { b.AttrIsOn = &off })
		return
	}
	raw, err := b.rest.DataWithoutXML()
	if err != nil {
		if b.log != nil {
			b.log.Warn("REST xml result could not be parsed and converted to JSON", "error", err)
		}
		off := false
		b.Mutate(func() { b.AttrIsOn = &off })
		return
	}
	vars := templateVarsForValue(b.env, b.EntityID(), raw)
	avail := renderAvailability(b.env, b.tmpls.availabilityTmpl, vars)
	if !avail {
		b.Mutate(func() { b.availOK = false })
		return
	}
	var resp any
	if raw != nil {
		resp = *raw
	}
	if raw != nil && b.tmpls.valueTmpl != "" {
		_, rendered, rerr := b.env.RenderHA(b.tmpls.valueTmpl, vars, template.RenderOptions{ParseResult: false})
		if rerr != nil {
			resp = false
		} else {
			resp = rendered
		}
	}
	isOn := parseRestBool(resp)
	icon := renderOptionalString(b.env, b.tmpls.iconTmpl, vars)
	pic := renderOptionalString(b.env, b.tmpls.pictureTmpl, vars)
	b.Mutate(func() {
		b.availOK = true
		b.AttrIsOn = &isOn
		if b.tmpls.iconTmpl != "" {
			b.Attr.Icon = entity.Set(icon)
		}
		if b.tmpls.pictureTmpl != "" {
			b.Attr.EntityPicture = pic
		}
	})
}

func parseRestBool(v any) bool {
	s := strings.TrimSpace(pyval.Str(v))
	if n, err := strconv.Atoi(s); err == nil {
		return n != 0
	}
	switch strings.ToLower(s) {
	case "true", "on", "open", "yes":
		return true
	default:
		return false
	}
}

// Switch implements a RESTful switch entity (switch: - platform: rest).
type Switch struct {
	switchcomp.Entity

	resource      string
	stateResource string
	method        string
	bodyOnTmpl    string
	bodyOffTmpl   string
	isOnTmpl      string
	headers       map[string]string
	params        map[string]string
	username      string
	password      string
	client        *http.Client
	env           *template.Env
	log           *slog.Logger
	tmpls         commonTemplates
	offline       bool

	mu      sync.Mutex
	availOK bool
	hasData bool
}

func newSwitch(conf *pyval.Dict, env *template.Env, log *slog.Logger, offline bool) *Switch {
	res := strFromDict(conf, "resource")
	stateRes := strFromDict(conf, "state_resource")
	if stateRes == "" {
		stateRes = res
	}
	timeout := DefaultTimeout * time.Second
	if v, ok := conf.GetStr("timeout"); ok {
		if n, ok := v.(int64); ok && n > 0 {
			timeout = time.Duration(n) * time.Second
		}
	}
	verifySSL := boolFromDict(conf, "verify_ssl", DefaultVerifySSL)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !verifySSL {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // user-configured verify_ssl: false
	}
	sw := &Switch{
		resource:      res,
		stateResource: stateRes,
		method:        strings.ToUpper(strFromDict(conf, "method")),
		bodyOnTmpl:    strFromDict(conf, "body_on"),
		bodyOffTmpl:   strFromDict(conf, "body_off"),
		isOnTmpl:      strFromDict(conf, "is_on_template"),
		username:      strFromDict(conf, "username"),
		password:      strFromDict(conf, "password"),
		client:        &http.Client{Transport: transport, Timeout: timeout},
		env:           env,
		log:           log,
		tmpls:         commonTemplatesFromDict(conf, DefaultSwitchName),
		offline:       offline,
		availOK:       true,
	}
	if sw.method == "" {
		sw.method = "POST"
	}
	if v, ok := conf.GetStr("headers"); ok {
		if hd, ok := v.(*pyval.Dict); ok {
			sw.headers = dictToStringMap(hd)
		}
	}
	if v, ok := conf.GetStr("params"); ok {
		if pd, ok := v.(*pyval.Dict); ok {
			sw.params = dictToStringMap(pd)
		}
	}
	name := renderOptionalString(env, sw.tmpls.nameTmpl, nil)
	if name == nil {
		def := DefaultSwitchName
		name = &def
	}
	sw.Attr.Name = entity.Set(name)
	sw.Attr.UniqueID = optStrFromDict(conf, "unique_id")
	if dc := optStrFromDict(conf, "device_class"); dc != nil {
		sw.Attr.DeviceClass = entity.Set(dc)
	}
	sw.Attr.ShouldPoll = entity.Set(false)
	sw.Attr.Icon = entity.Set(renderOptionalString(env, sw.tmpls.iconTmpl, nil))
	sw.Attr.EntityPicture = renderOptionalString(env, sw.tmpls.pictureTmpl, nil)
	return sw
}

// Available reports whether the switch is available.
func (sw *Switch) Available() bool {
	if sw.offline {
		return false
	}
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.hasData && sw.availOK
}

// TurnOn sends body_on to resource.
func (sw *Switch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	return sw.setDeviceState(ctx, sw.bodyOnTmpl, true)
}

// TurnOff sends body_off to resource.
func (sw *Switch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return sw.setDeviceState(ctx, sw.bodyOffTmpl, false)
}

func (sw *Switch) setDeviceState(ctx context.Context, bodyTmpl string, wantOn bool) error {
	if sw.offline {
		return nil
	}
	body, err := renderString(sw.env, bodyTmpl, nil)
	if err != nil {
		return err
	}
	status, _, err := sw.doRequest(ctx, sw.method, sw.resource, body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Can't turn %s %s. Is resource/endpoint offline? (HTTP %d)", map[bool]string{true: "on", false: "off"}[wantOn], sanitizeURL(sw.resource), status)}
	}
	on := wantOn
	sw.Mutate(func() { sw.AttrIsOn = &on })
	entity.WriteState(sw)
	return nil
}

// Update polls state_resource to refresh switch state.
func (sw *Switch) Update(ctx context.Context) error {
	if sw.offline {
		return nil
	}
	status, body, err := sw.doRequest(ctx, http.MethodGet, sw.stateResource, "")
	if err != nil {
		sw.mu.Lock()
		sw.hasData = false
		sw.mu.Unlock()
		return err
	}
	if status < 200 || status >= 300 {
		sw.mu.Lock()
		sw.hasData = false
		sw.mu.Unlock()
		return nil
	}
	vars := templateVarsForValue(sw.env, sw.EntityID(), &body)
	avail := renderAvailability(sw.env, sw.tmpls.availabilityTmpl, vars)
	if !avail {
		sw.mu.Lock()
		sw.hasData = true
		sw.availOK = false
		sw.mu.Unlock()
		entity.WriteState(sw)
		return nil
	}
	var isOn *bool
	if sw.isOnTmpl != "" {
		_, rendered, rerr := sw.env.RenderHA(sw.isOnTmpl, vars, template.RenderOptions{ParseResult: false})
		if rerr == nil {
			switch strings.ToLower(strings.TrimSpace(pyval.Str(rendered))) {
			case "true":
				v := true
				isOn = &v
			case "false":
				v := false
				isOn = &v
			}
		}
	} else {
		onBody, _ := renderString(sw.env, sw.bodyOnTmpl, nil)
		offBody, _ := renderString(sw.env, sw.bodyOffTmpl, nil)
		switch body {
		case onBody:
			v := true
			isOn = &v
		case offBody:
			v := false
			isOn = &v
		}
	}
	sw.mu.Lock()
	sw.hasData = true
	sw.availOK = true
	sw.mu.Unlock()
	sw.Mutate(func() {
		sw.AttrIsOn = isOn
	})
	entity.WriteState(sw)
	return nil
}

func (sw *Switch) doRequest(ctx context.Context, method, targetURL, body string) (int, string, error) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return 0, "", sanitizeURLError(err)
	}
	if len(sw.params) > 0 {
		q := u.Query()
		for k, tmpl := range sw.params {
			val, err := renderParam(sw.env, tmpl)
			if err != nil {
				return 0, "", err
			}
			if val != nil {
				q.Set(k, *val)
			}
		}
		u.RawQuery = q.Encode()
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return 0, "", err
	}
	for k, tmpl := range sw.headers {
		val, err := renderString(sw.env, tmpl, nil)
		if err != nil {
			return 0, "", err
		}
		req.Header.Set(k, val)
	}
	if sw.username != "" && sw.password != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(sw.username+":"+sw.password)))
	}
	resp, err := sw.client.Do(req)
	if err != nil {
		return 0, "", sanitizeURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxRestResponseBytes+1))
	if err != nil {
		return resp.StatusCode, "", err
	}
	if len(b) > maxRestResponseBytes {
		return resp.StatusCode, "", fmt.Errorf("response body exceeds %d bytes", maxRestResponseBytes)
	}
	return resp.StatusCode, string(b), nil
}

// registerRestNotify registers a notify.<slug> service for notify: - platform: rest.
func registerRestNotify(hass *core.Hass, env *template.Env, conf *pyval.Dict, offline bool) string {
	name := strFromDict(conf, "name")
	if name == "" {
		name = notify.ServiceNotify
	}
	serviceName := slug.Slugify(name, "_")
	if serviceName == "" {
		serviceName = notify.ServiceNotify
	}
	resource := strFromDict(conf, "resource")
	method := strings.ToUpper(strFromDict(conf, "method"))
	if method == "" {
		method = DefaultMethod
	}
	msgParam := strFromDict(conf, "message_param_name")
	if msgParam == "" {
		msgParam = DefaultNotifyMsgParam
	}
	titleParam := strFromDict(conf, "title_param_name")
	targetParam := strFromDict(conf, "target_param_name")
	authType := strFromDict(conf, "authentication")
	username := strFromDict(conf, "username")
	password := strFromDict(conf, "password")
	verifySSL := boolFromDict(conf, "verify_ssl", DefaultVerifySSL)
	var headers, params map[string]string
	if v, ok := conf.GetStr("headers"); ok {
		if hd, ok := v.(*pyval.Dict); ok {
			headers = dictToStringMap(hd)
		}
	}
	if v, ok := conf.GetStr("params"); ok {
		if pd, ok := v.(*pyval.Dict); ok {
			params = dictToStringMap(pd)
		}
	}
	var extraData *pyval.Dict
	if v, ok := conf.GetStr("data"); ok {
		extraData, _ = v.(*pyval.Dict)
	}
	var extraDataTmpl *pyval.Dict
	if v, ok := conf.GetStr("data_template"); ok {
		extraDataTmpl, _ = v.(*pyval.Dict)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !verifySSL {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // user-configured verify_ssl: false
	}
	client := &http.Client{Transport: transport, Timeout: DefaultTimeout * time.Second}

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
			msgVal := strFromDict(call.Data, notify.AttrMessage)
			payload := map[string]any{
				msgParam: msgVal,
			}
			titleVal := "Home Assistant"
			if t, ok := call.Data.GetStr(notify.AttrTitle); ok && t != nil {
				titleVal = pyval.Str(t)
			}
			if titleParam != "" {
				payload[titleParam] = titleVal
			}
			var targetVal any
			if tgt, ok := call.Data.GetStr(notify.AttrTarget); ok && tgt != nil {
				targetVal = tgt
				if targetParam != "" {
					if l, ok := tgt.(*pyval.List); ok && len(l.Items) > 0 {
						payload[targetParam] = pyvalToGo(l.Items[0])
					} else {
						payload[targetParam] = pyvalToGo(tgt)
					}
				}
			}
			tmplVars := map[string]any{
				"message": msgVal,
				"title":   titleVal,
			}
			if targetVal != nil {
				tmplVars["target"] = targetVal
			}
			if d, ok := call.Data.GetStr(notify.AttrData); ok && d != nil {
				tmplVars["data"] = d
			}
			for _, src := range []*pyval.Dict{extraData, extraDataTmpl} {
				if src == nil {
					continue
				}
				for i := range src.Len() {
					k, v := src.At(i)
					rendered := renderComplexValue(env, v, tmplVars)
					payload[pyval.Str(k)] = rendered
				}
			}
			u, err := url.Parse(resource)
			if err != nil {
				return nil, err
			}
			q := u.Query()
			for k, v := range params {
				q.Set(k, v)
			}
			var httpMethod string
			var bodyBytes []byte
			contentType := ""
			switch method {
			case "GET":
				httpMethod = http.MethodGet
				for k, v := range payload {
					q.Set(k, fmt.Sprint(v))
				}
			case "POST_JSON":
				httpMethod = http.MethodPost
				b, err := json.Marshal(payload)
				if err != nil {
					return nil, err
				}
				bodyBytes = b
				contentType = "application/json"
			default: // POST form
				httpMethod = http.MethodPost
				form := url.Values{}
				for k, v := range payload {
					form.Set(k, fmt.Sprint(v))
				}
				bodyBytes = []byte(form.Encode())
				contentType = "application/x-www-form-urlencoded"
			}
			u.RawQuery = q.Encode()
			buildReq := func(authHeader string) (*http.Request, error) {
				var bodyReader io.Reader
				if len(bodyBytes) > 0 {
					bodyReader = bytes.NewReader(bodyBytes)
				}
				req, err := http.NewRequestWithContext(ctx, httpMethod, u.String(), bodyReader)
				if err != nil {
					return nil, err
				}
				if contentType != "" {
					req.Header.Set("Content-Type", contentType)
				}
				for k, v := range headers {
					req.Header.Set(k, v)
				}
				if authHeader != "" {
					req.Header.Set("Authorization", authHeader)
				} else if username != "" && password != "" && authType != "digest" && req.Header.Get("Authorization") == "" {
					req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(username+":"+password)))
				}
				return req, nil
			}
			req, err := buildReq("")
			if err != nil {
				return nil, err
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, sanitizeURLError(err)
			}
			if resp.StatusCode == http.StatusUnauthorized && authType == "digest" && username != "" && password != "" {
				challenge := resp.Header.Get("WWW-Authenticate")
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRestDrainBytes))
				_ = resp.Body.Close()
				if authHdr, ok := (&Data{}).buildDigestAuth(challenge, httpMethod, u.RequestURI(), username, password); ok {
					req2, err2 := buildReq(authHdr)
					if err2 != nil {
						return nil, sanitizeURLError(err2)
					}
					resp, err = client.Do(req2)
					if err != nil {
						return nil, sanitizeURLError(err)
					}
				}
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRestDrainBytes))
			_ = resp.Body.Close()
			safeResource := sanitizeURL(resource)
			if resp.StatusCode >= 400 && hass.Log != nil {
				hass.Log.Error("rest notify request failed", "resource", safeResource, "status", resp.StatusCode)
			}
			if resp.StatusCode >= 500 {
				return nil, fmt.Errorf("rest notify %s returned status %d", safeResource, resp.StatusCode)
			}
			return nil, nil
		},
	})
	return serviceName
}

func pyvalToGo(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		out := map[string]any{}
		for i := range x.Len() {
			k, val := x.At(i)
			out[pyval.Str(k)] = pyvalToGo(val)
		}
		return out
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, it := range x.Items {
			out[i] = pyvalToGo(it)
		}
		return out
	default:
		return v
	}
}

func renderComplexValue(env *template.Env, v any, vars map[string]any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		out := map[string]any{}
		for i := range x.Len() {
			k, val := x.At(i)
			out[pyval.Str(k)] = renderComplexValue(env, val, vars)
		}
		return out
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, it := range x.Items {
			out[i] = renderComplexValue(env, it, vars)
		}
		return out
	case string:
		if s, err := renderString(env, x, vars); err == nil {
			return s
		}
		return x
	default:
		return v
	}
}
