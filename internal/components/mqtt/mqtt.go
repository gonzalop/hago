package mqtt

// This file is the integration: HA's components/mqtt/__init__.py,
// services.py and the parts of util.py and client.py around the client.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/fileupload"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration's domain.
const Domain = "mqtt"

// The config entry's keys and HA's defaults (const.py).
const (
	defaultPrefix  = "homeassistant"
	birthWillTopic = defaultPrefix + "/status"
	entryVersion   = 2
	entryMinor     = 1
)

// platforms are CONFIG_SCHEMA_BASE's keys, the entity platforms an mqtt:
// YAML item can configure.
var platforms = []string{
	"alarm_control_panel", "binary_sensor", "button", "camera", "climate", "cover", "date", "datetime",
	"device_tracker", "event", "fan", "humidifier", "image", "infrared", "lawn_mower", "light", "lock",
	"notify", "number", "scene", "select", "sensor", "siren", "switch", "text", "time", "update", "vacuum",
	"valve", "water_heater",
}

// configSchema is CONFIG_SCHEMA: mqtt: is a list of {platform: [item]}
// mappings (or one mapping); the items are checked by their platforms.
var configSchema = func() schema.Validator {
	items := schema.All(schema.EnsureList, schema.ListOf(schema.Mapping))
	fields := make([]schema.Field, len(platforms))
	for i, p := range platforms {
		fields[i] = schema.F(schema.Optional(p), items)
	}
	return schema.NewDict(schema.AllowExtra, schema.F(schema.Optional(Domain),
		schema.All(schema.EnsureList, schema.RemoveFalsy, schema.ListOf(schema.NewDict(schema.PreventExtra, fields...).Validate)))).Validate
}()

// Check validates the top-level mqtt: section for check_config.
func Check(c *config.Config) (any, error) {
	v, err := configSchema(c.Data)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)
	mv, _ := d.GetStr(Domain)
	return mv, nil
}

// Options are the integration's links to the rest of hago.
type Options struct {
	Entities      *entity.Manager
	Auth          *auth.Manager
	WS            *wsapi.API
	ConfigEntries *configentries.Manager
	Issues        *registry.IssueRegistry
	// Config is configuration.yaml at start; Load reads it again (the
	// entry setup and the reload service read it each time).
	Config *config.Config
	Load   func() (*config.Config, error)
	// Uploads are the file_upload files the config flow reads.
	Uploads *fileupload.Store
	// OnSetup runs when Setup succeeds (the component is loaded).
	OnSetup func()
	// Template renders the value templates.
	Template *template.Env
	// Fake replaces the broker (tests).
	Fake *FakeBroker
}

// MQTT is the set up integration, HA's MqttData with its client.
type MQTT struct {
	o       Options
	hass    *core.Hass
	log     *slog.Logger
	started chan struct{}
	setUp   bool

	mu     sync.Mutex
	client *Client
	entry  *configentries.Entry
	yaml   *pyval.List
	// subs are the subscribers; they move to the next client when the
	// entry reloads (subscriptions_to_restore).
	subs map[*tracked]struct{}

	schemas    *schemas
	disc       *discovery
	debug      *debugInfo
	helpers    map[string]*platformHelper // the set up platforms
	loaded     map[string]bool            // platforms_loaded
	connHooks  map[int]func(bool)
	nextHook   int
	issuesSeen map[string]bool
	unsubState func()
	tasksMu    sync.Mutex
	tasksN     int
	tasksDone  chan struct{}
	// yamlCfg is the configuration the YAML items were read from.
	yamlCfg *config.Config

	dtMu           sync.Mutex
	deviceTriggers map[string]*mqttDeviceTrigger

	tagMu sync.Mutex
	tags  map[discoveryHash]*mqttTagScanner
}

// tracked is a subscriber and its subscription on the current client.
type tracked struct {
	topic string
	qos   byte
	cb    func(Message)
	unsub func()
}

// HasConfig reports whether configuration.yaml has an mqtt: section.
func HasConfig(c *config.Config) bool {
	_, ok := c.Data.GetStr(Domain)
	return ok
}

// Register registers the config entry handler and its flows: the
// entries are set up by the entries manager once Setup ran, or the first
// one a flow creates sets the integration up.
func Register(o Options) *MQTT {
	h := o.Entities.Hass()
	m := &MQTT{o: o, hass: h, log: h.Log.With("logger", "homeassistant.components."+Domain),
		started: make(chan struct{}), subs: map[*tracked]struct{}{},
		helpers: map[string]*platformHelper{}, loaded: map[string]bool{}, connHooks: map[int]func(bool){},
		deviceTriggers: map[string]*mqttDeviceTrigger{},
		tags:           map[discoveryHash]*mqttTagScanner{}}
	m.schemas = newSchemas(o.Template, m.log)
	m.disc = newDiscovery(m)
	m.debug = newDebugInfo()
	_, _ = h.Bus.Listen(registry.EventEntityRegistryUpdated, func(ev *core.Event) {
		old, _ := ev.Data.GetStr("old_entity_id")
		id, _ := ev.Data.GetStr("entity_id")
		if o, ok := old.(string); ok {
			if n, ok := id.(string); ok {
				m.debug.renameEntity(o, n)
			}
		}
	}, func(d *pyval.Dict) bool {
		a, _ := d.GetStr("action")
		_, renamed := d.GetStr("old_entity_id")
		return a == "update" && renamed
	})
	o.ConfigEntries.Register(&configentries.Integration{Domain: Domain,
		Flow: &configentries.Flow{Version: entryVersion, MinorVersion: entryMinor, SupportsReconfigure: true,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &configFlow{m: m, cf: cf, lastUploaded: map[string][]byte{}}
			},
			Options: m.optionsFlow,
			// shortcut: the device subentry flow is not ported yet; it
			// has no steps.
			SubentryTypes: []configentries.SubentryType{{Type: "device", SupportsReconfigure: true,
				New: func(*configentries.SubentryFlow) flow.Handler { return flow.Steps{} }}}},
		RemoveDevice: func(_ context.Context, _ *configentries.Entry, deviceID string) (bool, error) {
			m.removeDeviceTriggers(deviceID)
			m.removeDeviceTags(deviceID)
			return true, nil
		},
		Platforms: m.platformSetups(),
		Setup:     m.setupEntry,
		Unload:    m.unloadEntry,
		Migrate:   m.migrateEntry,
	})
	return m
}

// Setup is async_setup: the services, the websocket commands and the
// issue for YAML items without an entry. ok is false when the mqtt:
// section is invalid (logged); the entries are not set up then.
func (m *MQTT) Setup() bool {
	if m.setUp {
		return true
	}
	v, ok := m.o.Config.ProcessSetup(m.hass.Log, Domain, configSchema)
	if !ok {
		return false
	}
	m.yaml = yamlItems(v)
	if len(m.yaml.Items) > 0 && !m.enabled() && m.o.Issues != nil {
		_, _ = m.o.Issues.GetOrCreate(Domain, "yaml_setup_without_active_setup", registry.IssueCreate{
			Severity:       registry.SeverityWarning,
			LearnMoreURL:   new("https://www.home-assistant.io/integrations/mqtt/#configuration"),
			TranslationKey: "yaml_setup_without_active_setup",
		})
	}
	if m.hass.State() == core.StateRunning {
		close(m.started)
	} else {
		m.hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) { close(m.started) })
	}
	// HA disconnects without DISCONNECT at stop, so the broker sends the
	// will.
	m.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
		if c := m.currentClient(); c != nil {
			c.Stop(context.Background(), false)
		}
	})
	m.registerWS()
	m.registerServices()
	m.setUp = true
	if m.o.OnSetup != nil {
		m.o.OnSetup()
	}
	return true
}

// yamlItems is the validated mqtt: list (empty without a section).
func yamlItems(v any) *pyval.List {
	if d, ok := v.(*pyval.Dict); ok {
		if l, ok := d.GetStr(Domain); ok {
			return l.(*pyval.List)
		}
	}
	return pyval.NewList()
}

// enabled is mqtt_config_entry_enabled.
func (m *MQTT) enabled() bool {
	if c := m.currentClient(); c != nil && c.Connected() {
		return true
	}
	return len(m.o.ConfigEntries.Entries(Domain, false, false)) > 0
}

func (m *MQTT) currentClient() *Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.client
}

// Connected reports whether the active MQTT client is connected.
func (m *MQTT) Connected() bool {
	c := m.currentClient()
	return c != nil && c.Connected()
}

// OnConnectionChange registers a callback invoked whenever MQTT connection
// status changes, returning a function that removes the callback.
func (m *MQTT) OnConnectionChange(fn func(bool)) (remove func()) {
	return m.onConnection(fn)
}

// PendingSubscribes reports how many topic filters are still queued for
// debounced subscription dispatch.
func (m *MQTT) PendingSubscribes() int {
	c := m.currentClient()
	if c == nil {
		return 0
	}
	return c.PendingSubscribes()
}

// Subscribe adds a subscriber to a topic filter (async_subscribe_internal)
// and returns the function that removes it.
func (m *MQTT) Subscribe(topic string, qos byte, cb func(Message)) (unsubscribe func(), err error) {
	if !m.enabled() {
		return nil, &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: "mqtt_not_enabled_cannot_subscribe",
			Placeholders: map[string]string{"topic": topic}}}
	}
	t := &tracked{topic: topic, qos: qos, cb: cb}
	m.mu.Lock()
	m.subs[t] = struct{}{}
	if m.client != nil {
		t.unsub = m.client.Subscribe(topic, qos, cb)
	}
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.subs, t)
			unsub := t.unsub
			m.mu.Unlock()
			if unsub != nil {
				unsub()
			}
		})
	}, nil
}

// Publish is async_publish with a bytes payload.
func (m *MQTT) Publish(ctx context.Context, topic string, payload []byte, qos byte, retain bool, expiry *uint32) error {
	c := m.currentClient()
	if !m.enabled() || c == nil {
		return &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: "mqtt_not_setup_cannot_publish",
			Placeholders: map[string]string{"topic": topic}}}
	}
	err := c.Publish(ctx, topic, payload, qos, retain, expiry)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrExpiryNotSupported):
		return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "mqtt_message_expiry_interval_not_supported",
			Placeholders: map[string]string{"topic": topic, "protocol": c.conf.Protocol}, Order: []string{"topic", "protocol"}}
	case errors.Is(err, ErrNotConnected):
		return &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: "mqtt_broker_error",
			Placeholders: map[string]string{"error_message": "The client is not currently connected."}}}
	}
	return err
}

// setupEntry is async_setup_entry.
func (m *MQTT) setupEntry(ctx context.Context, e *configentries.Entry) error {
	// async_setup_component runs before the first entry a flow adds.
	if !m.Setup() {
		return errors.New("the mqtt: configuration is invalid")
	}
	m.migrateProtocol(e)
	conf := e.Data()
	opts := e.Options()
	for i := range opts.Len() {
		k, v := opts.At(i)
		_ = conf.Set(k, v)
	}
	cc, err := clientConfig(conf)
	if err != nil {
		return &core.ConfigEntryError{Msg: err.Error(), Err: err}
	}
	if m.o.Load != nil {
		cfg, err := m.o.Load()
		if err != nil {
			return err
		}
		v, err := configSchema(cfg.Data)
		if err != nil {
			return err
		}
		m.mu.Lock()
		m.yaml, m.yamlCfg = yamlItems(v), cfg
		m.mu.Unlock()
	}
	m.reportPlatforms()
	c := New(cc, ClientOptions{Log: m.log.With("logger", "homeassistant.components.mqtt.client"), Started: m.started,
		OnAuthFailed: func() { e.StartReauth(nil, nil) }, Fake: m.o.Fake})
	unsubState := c.OnConnectionState(m.connectionChanged)
	m.mu.Lock()
	m.client, m.entry, m.unsubState = c, e, unsubState
	for t := range m.subs {
		t.unsub = c.Subscribe(t.topic, t.qos, t.cb)
	}
	m.mu.Unlock()
	c.Start()
	remove := e.AddUpdateListener(func(context.Context, *configentries.Entry) {
		_ = m.o.ConfigEntries.ScheduleReload(e.EntryID)
	})
	e.OnUnload(remove)
	m.refreshIssues(func() { m.forwardPlatforms(ctx, e, m.platformsInUse(e)) })
	if v, ok := conf.GetStr("discovery"); !ok || pyval.Truthy(v) {
		m.disc.start(getStr(conf, "discovery_prefix", defaultPrefix), byte(getInt(opts, "discovery_qos", 0)), e)
	}
	return nil
}

// reportPlatforms warns about the YAML platforms hago cannot set up yet.
func (m *MQTT) reportPlatforms() {
	m.mu.Lock()
	items := m.yaml
	m.mu.Unlock()
	seen := map[string]bool{}
	for _, it := range items.Items {
		d := it.(*pyval.Dict)
		for i := range d.Len() {
			k, _ := d.At(i)
			if p := k.(string); !seen[p] && !slices.Contains(hagoPlatforms, p) {
				seen[p] = true
				m.log.Warn("hago does not support MQTT " + p + " items yet; they are not set up")
			}
		}
	}
}

// unloadEntry is async_unload_entry: a graceful disconnect, so the broker
// does not send the will; the subscribers wait for the next client.
func (m *MQTT) unloadEntry(ctx context.Context, e *configentries.Entry) error {
	m.disc.stop()
	m.removeAllTags()
	m.mu.Lock()
	var loaded []string
	for d := range m.loaded {
		loaded = append(loaded, d)
	}
	m.loaded = map[string]bool{}
	m.helpers = map[string]*platformHelper{}
	m.mu.Unlock()
	m.o.ConfigEntries.UnloadPlatforms(ctx, e, loaded)
	m.mu.Lock()
	c := m.client
	if m.unsubState != nil {
		m.unsubState()
		m.unsubState = nil
	}
	m.client, m.entry = nil, nil
	for t := range m.subs {
		t.unsub = nil
	}
	m.mu.Unlock()
	if c != nil {
		c.Stop(ctx, true)
	}
	return nil
}

// migrateEntry is async_migrate_entry: 1.1 kept discovery and birth/will
// in data; everything goes to 2.1.
func (m *MQTT) migrateEntry(_ context.Context, e *configentries.Entry) error {
	v, minor := e.Version()
	m.log.Debug(fmt.Sprintf("Migrating from version %d.%d", v, minor))
	data, options := e.Data(), e.Options()
	if v == 1 && minor < 2 {
		for _, k := range []string{"discovery", "discovery_prefix", "birth_message", "will_message"} {
			if x, ok := data.GetStr(k); ok {
				_ = options.Set(k, x)
				data.Delete(k)
			}
		}
	}
	if _, err := m.o.ConfigEntries.Update(e, configentries.Update{Data: data, Options: options,
		Version: new(entryVersion), MinorVersion: new(entryMinor)}); err != nil {
		return err
	}
	v, minor = e.Version()
	m.log.Debug(fmt.Sprintf("Migration to version %d.%d successful", v, minor))
	return nil
}

// migrateProtocol moves an entry to MQTT 5 when the broker accepts it,
// or raises the protocol_5_migration issue (removed with HA 2027.1).
func (m *MQTT) migrateProtocol(e *configentries.Entry) {
	data := e.Data()
	protocol := Protocol311
	if v, ok := data.GetStr("protocol"); ok {
		protocol, _ = v.(string)
	}
	if protocol == Protocol5 {
		return
	}
	next := data.Copy()
	_ = next.Set("protocol", Protocol5)
	if m.try(next) {
		_, _ = m.o.ConfigEntries.Update(e, configentries.Update{Data: next})
		if m.o.Issues != nil {
			m.o.Issues.Delete(Domain, "protocol_5_migration")
		}
		m.log.Info("The MQTT protocol version was successfully updated to version 5")
		return
	}
	if m.o.Issues == nil {
		return
	}
	broker, _ := data.GetStr("broker")
	b, _ := broker.(string)
	_, _ = m.o.Issues.GetOrCreate(Domain, "protocol_5_migration", registry.IssueCreate{
		ConfigEntryID:           new(e.EntryID),
		IssueDomain:             new(Domain),
		BreaksInHAVersion:       new("2027.1.0"),
		Severity:                registry.SeverityWarning,
		LearnMoreURL:            new("https://www.home-assistant.io/integrations/mqtt/#mqtt-protocol"),
		Data:                    pyval.DictOf("entry_id", e.EntryID, "broker", b, "protocol", protocol),
		TranslationKey:          "protocol_5_migration",
		TranslationPlaceholders: pyval.DictOf("broker", b, "protocol", protocol),
	})
}

// clientConfig is MqttClientSetup.setup and the birth and will options
// for a merged entry (data | options).
//
// shortcut: certificate is the PEM text or "auto" (the system roots), as
// HA's flow stores it; a client key protected by a password is not
// supported (the flow stores keys decrypted).
func clientConfig(d *pyval.Dict) (Config, error) {
	c := Config{
		Broker:    getStr(d, "broker", ""),
		Port:      getInt(d, "port", defaultPort),
		Protocol:  getStr(d, "protocol", Protocol311),
		Password:  getStr(d, "password", ""),
		Keepalive: time.Duration(getInt(d, "keepalive", int(defaultKeepalive/time.Second))) * time.Second,
		Transport: getStr(d, "transport", TransportTCP),
		WSPath:    getStr(d, "ws_path", "/"),
	}
	if v, ok := d.GetStr("client_id"); ok && v != nil {
		c.ClientID, _ = v.(string)
	}
	if v, ok := d.GetStr("username"); ok && v != nil {
		c.Username = new(fmt.Sprint(v))
	}
	if h, ok := d.GetStr("ws_headers"); ok {
		if hd, ok := h.(*pyval.Dict); ok {
			c.WSHeaders = map[string]string{}
			for i := range hd.Len() {
				k, v := hd.At(i)
				c.WSHeaders[fmt.Sprint(k)] = fmt.Sprint(v)
			}
		}
	}
	if cert, ok := d.GetStr("certificate"); ok && cert != nil {
		tc := &tls.Config{}
		if s, _ := cert.(string); s != "auto" {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM([]byte(s)) {
				return c, errors.New("the MQTT CA certificate is not valid PEM")
			}
			tc.RootCAs = pool
		}
		certPEM, key := getStr(d, "client_cert", ""), getStr(d, "client_key", "")
		if certPEM != "" && key != "" {
			pair, err := tls.X509KeyPair([]byte(certPEM), []byte(key))
			if err != nil {
				return c, fmt.Errorf("the MQTT client certificate or key is not valid: %w", err)
			}
			tc.Certificates = []tls.Certificate{pair}
		}
		if v, ok := d.GetStr("tls_insecure"); ok && pyval.Truthy(v) {
			tc.InsecureSkipVerify = true
		}
		c.TLS = tc
	}
	c.Birth = birthWill(d, "birth_message", "online")
	c.Will = birthWill(d, "will_message", "offline")
	return c, nil
}

// birthWill is the birth or will message: HA's default when unset, none
// when it is {}.
func birthWill(d *pyval.Dict, key, payload string) *PublishMessage {
	v, ok := d.GetStr(key)
	if !ok {
		return &PublishMessage{Topic: birthWillTopic, Payload: []byte(payload)}
	}
	m, _ := v.(*pyval.Dict)
	if m == nil || m.Len() == 0 {
		return nil
	}
	return &PublishMessage{Topic: getStr(m, "topic", ""), Payload: []byte(getStr(m, "payload", "")),
		QoS: byte(getInt(m, "qos", 0)), Retain: pyval.Truthy(must(m.GetStr("retain")))}
}

func must(v any, _ bool) any { return v }

func getStr(d *pyval.Dict, key, def string) string {
	if v, ok := d.GetStr(key); ok && v != nil {
		return fmt.Sprint(v)
	}
	return def
}

func getInt(d *pyval.Dict, key string, def int) int {
	v, ok := d.GetStr(key)
	if !ok {
		return def
	}
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	}
	return def
}

// registerWS adds mqtt/subscribe and mqtt/device/debug_info.
func (m *MQTT) registerWS() {
	if m.o.WS == nil {
		return
	}
	m.o.WS.Register(&wsapi.Command{Type: "mqtt/device/debug_info", Fields: []schema.Field{
		schema.F(schema.Required("device_id"), schema.Str)},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			var ents *registry.EntityRegistry
			if m.o.Entities != nil && m.o.Entities.Registries() != nil {
				ents = m.o.Entities.Registries().Entities
			}
			c.SendResult(msg.ID, m.debug.infoForDevice(ents, msg.Str("device_id")))
			return nil
		}})
	m.o.WS.Register(&wsapi.Command{Type: "mqtt/subscribe", Admin: true, Fields: []schema.Field{
		schema.F(schema.Required("topic"), validSubscribeTopic),
		schema.F(schema.Optional("qos"), validQoS)},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			id := msg.ID
			qos := int64(0)
			if v, ok := msg.Data.GetStr("qos"); ok {
				qos = v.(int64)
			}
			unsub, err := m.Subscribe(msg.Str("topic"), byte(qos), func(mm Message) {
				payload := string(mm.Payload)
				if !utf8.Valid(mm.Payload) {
					payload = pyval.Repr(pyval.Bytes(mm.Payload))
				}
				c.SendEvent(id, pyval.DictOf("topic", mm.Topic, "payload", payload, "qos", int64(mm.QoS), "retain", mm.Retain))
			})
			if err != nil {
				return err
			}
			c.Subscribe(id, unsub)
			c.SendResult(id, nil)
			return nil
		}})
}

// The publish and dump schemas (services.py).
var (
	publishSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("topic"), validPublishTopic),
		schema.F(schema.RequiredDefault("payload", nil), schema.Any(schema.String, schema.Literal(nil))),
		schema.F(schema.Optional("evaluate_payload"), schema.Boolean),
		schema.F(schema.Default("qos", int64(0)), validQoS),
		schema.F(schema.Default("retain", false), schema.Boolean),
		schema.F(schema.Optional("message_expiry_interval"), schema.All(schema.TimePeriodDict, func(v any) (any, error) {
			if v.(pyval.TimeDelta).Duration() < 0 {
				return nil, schema.Errorf("Time period should be positive")
			}
			return v, nil
		}))).Validate
	dumpSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("topic"), validSubscribeTopic),
		schema.F(schema.Default("duration", int64(5)), schema.Int)).Validate
)

// registerServices is async_setup_services: publish, dump and reload, all
// admin only.
func (m *MQTT) registerServices() {
	m.o.Auth.RegisterAdminService(Domain, "publish", dictSchema(publishSchema), m.publishService)
	m.o.Auth.RegisterAdminService(Domain, "dump", dictSchema(dumpSchema), m.dumpService)
	m.o.Auth.RegisterAdminService(Domain, "reload", nil, m.reloadService)
}

func dictSchema(v schema.Validator) core.ServiceSchema {
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		out, err := v(d)
		if err != nil {
			return nil, err
		}
		return out.(*pyval.Dict), nil
	}
}

// publishService is _async_publish_service.
func (m *MQTT) publishService(call *core.ServiceCall) error {
	topic := must(call.Data.GetStr("topic")).(string)
	if !m.enabled() {
		return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "mqtt_not_setup_cannot_publish",
			Placeholders: map[string]string{"topic": topic}}
	}
	var payload []byte
	if p, _ := call.Data.GetStr("payload"); p != nil {
		s := p.(string)
		payload = []byte(s)
		if pyval.Truthy(must(call.Data.GetStr("evaluate_payload"))) {
			payload = outgoingPayload(s)
		}
	}
	var expiry *uint32
	if v, ok := call.Data.GetStr("message_expiry_interval"); ok {
		expiry = new(uint32(v.(pyval.TimeDelta).Duration() / time.Second))
	}
	qos := must(call.Data.GetStr("qos")).(int64)
	retain := pyval.Truthy(must(call.Data.GetStr("retain")))
	return m.Publish(context.Background(), topic, payload, byte(qos), retain, expiry)
}

// outgoingPayload is convert_outgoing_mqtt_payload: a bytes literal
// ("b'\x00'") becomes its bytes.
func outgoingPayload(s string) []byte {
	if strings.HasPrefix(s, "b'") || strings.HasPrefix(s, `b"`) {
		if v, err := pyval.LiteralEval(s); err == nil {
			if b, ok := v.(pyval.Bytes); ok {
				return b
			}
		}
	}
	return []byte(s)
}

// dumpService is _async_dump_service: the topic's messages for duration
// seconds go to mqtt_dump.txt as "topic,payload" lines.
func (m *MQTT) dumpService(call *core.ServiceCall) error {
	topic := must(call.Data.GetStr("topic")).(string)
	duration := must(call.Data.GetStr("duration")).(int64)
	var mu sync.Mutex
	var lines []string
	unsub, err := m.Subscribe(topic, 0, func(msg Message) {
		if !utf8.Valid(msg.Payload) {
			m.log.Warn(fmt.Sprintf("Can't decode payload %s on %s with encoding utf-8 (for %s)",
				pyval.Repr(pyval.Bytes(truncate(msg.Payload))), msg.Topic, "collect_msg"))
			return
		}
		mu.Lock()
		lines = append(lines, msg.Topic+","+strings.ReplaceAll(string(msg.Payload), "\n", "")+"\n")
		mu.Unlock()
	})
	if err != nil {
		return err
	}
	m.hass.CallLater(time.Duration(duration)*time.Second, func(time.Time) {
		unsub()
		mu.Lock()
		out := strings.Join(lines, "")
		mu.Unlock()
		if err := os.WriteFile(filepath.Join(m.hass.ConfigDir, "mqtt_dump.txt"), []byte(out), 0o644); err != nil {
			m.log.Error("Error writing mqtt_dump.txt", "error", err)
		}
	})
	return nil
}

// reloadService is _async_reload_config: the mqtt: section is read and
// checked again, and event_mqtt_reloaded fired.
func (m *MQTT) reloadService(call *core.ServiceCall) error {
	if !m.enabled() {
		m.log.Debug("Skipped reloading MQTT integration, the MQTT config entry is not enabled")
		return nil
	}
	if m.o.Load != nil {
		cfg, err := m.o.Load()
		if err != nil {
			return err
		}
		v, err := cfg.ProcessReload(m.hass.Log, Domain, configSchema)
		if err != nil {
			return err
		}
		items := yamlItems(v)
		e := m.currentEntry()
		if e != nil {
			var used []string
			for _, it := range items.Items {
				for _, k := range it.(*pyval.Dict).Keys() {
					used = append(used, k.(string))
				}
			}
			m.forwardPlatforms(context.Background(), e, used)
		}
		if err := m.checkYAML(cfg, items); err != nil {
			return err
		}
		m.refreshIssues(func() {
			m.mu.Lock()
			m.yaml, m.yamlCfg = items, cfg
			m.mu.Unlock()
			ctx := context.Background()
			for _, h := range m.removeYAMLEntities(ctx) {
				h.setupYAML(ctx)
			}
		})
		m.reportPlatforms()
	}
	return m.hass.Bus.Fire("event_"+Domain+"_reloaded", nil, core.OriginLocal, call.Context)
}

// checkYAML is async_check_config_schema.
func (m *MQTT) checkYAML(cfg *config.Config, items *pyval.List) error {
	raw, _ := cfg.Data.GetStr(Domain)
	_, isList := raw.(*pyval.List)
	for n, it := range items.Items {
		d := it.(*pyval.Dict)
		for i := range d.Len() {
			k, v := d.At(i)
			domain := k.(string)
			sc, ok := m.schemas.platform[domain]
			if !ok {
				continue
			}
			for j, item := range v.(*pyval.List).Items {
				if _, err := sc[0](item); err != nil {
					// The item's path in configuration.yaml, for its line.
					base := []any{Domain, domain, int64(j)}
					if isList {
						base = []any{Domain, int64(n), domain, int64(j)}
					}
					msg := cfg.SchemaErrorAtItem(err, base, domain, "https://www.home-assistant.io/integrations/mqtt")
					return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "invalid_platform_config_message",
						Placeholders: map[string]string{"domain": domain, "message": msg}, Order: []string{"domain", "message"}}
				}
			}
		}
	}
	return nil
}

// validTopic is valid_topic.
func validTopic(v any) (any, error) {
	t, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	s := t.(string)
	if !utf8.ValidString(s) {
		return nil, schema.Errorf("MQTT topic name/filter must be valid UTF-8 string.")
	}
	if s == "" {
		return nil, schema.Errorf("MQTT topic name/filter must not be empty.")
	}
	if len(s) > 65535 {
		return nil, schema.Errorf("MQTT topic name/filter must not be longer than 65535 encoded bytes.")
	}
	for _, r := range s {
		switch {
		case r == 0:
			return nil, schema.Errorf("MQTT topic name/filter must not contain null character.")
		case r <= 0x1f || r >= 0x7f && r <= 0x9f:
			return nil, schema.Errorf("MQTT topic name/filter must not contain control characters.")
		case r >= 0xfdd0 && r <= 0xfdef || r&0xffff == 0xfffe || r&0xffff == 0xffff:
			return nil, schema.Errorf("MQTT topic name/filter must not contain non-characters.")
		}
	}
	return s, nil
}

// validSubscribeTopic is valid_subscribe_topic.
func validSubscribeTopic(v any) (any, error) {
	t, err := validTopic(v)
	if err != nil {
		return nil, err
	}
	s := t.(string)
	for i := range len(s) {
		if s[i] == '+' && (i > 0 && s[i-1] != '/' || i < len(s)-1 && s[i+1] != '/') {
			return nil, schema.Errorf("Single-level wildcard must occupy an entire level of the filter")
		}
	}
	if i := strings.IndexByte(s, '#'); i != -1 {
		if i != len(s)-1 {
			return nil, schema.Errorf("Multi-level wildcard must be the last character in the topic filter.")
		}
		if len(s) > 1 && s[i-1] != '/' {
			return nil, schema.Errorf("Multi-level wildcard must be after a topic level separator.")
		}
	}
	return s, nil
}

// validPublishTopic is valid_publish_topic.
func validPublishTopic(v any) (any, error) {
	t, err := validTopic(v)
	if err != nil {
		return nil, err
	}
	if strings.ContainsAny(t.(string), "+#") {
		return nil, schema.Errorf("Wildcards cannot be used in topic names")
	}
	return t, nil
}

// validQoS is valid_qos_schema.
var validQoS = schema.All(schema.CoerceInt, schema.In(int64(0), int64(1), int64(2)))
