// Package logbook is the logbook integration (the Activity panel): the
// websocket commands and REST view the frontend lists events and state
// changes from, with the context that caused each, on top of the
// recorder's queries.
package logbook

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration domain.
const Domain = "logbook"

// Event types of the logbook's describers.
const (
	eventAutomationTriggered = "automation_triggered"
	eventScriptStarted       = "script_started"
)

// alwaysContinuousDomains is ALWAYS_CONTINUOUS_DOMAINS.
var alwaysContinuousDomains = map[string]bool{"counter": true, "image": true, "proximity": true}

// automationEvents is AUTOMATION_EVENTS.
var automationEvents = []string{eventAutomationTriggered, eventScriptStarted}

// builtInEvents is BUILT_IN_EVENTS.
var builtInEvents = []string{core.EventLogbookEntry, core.EventCallService}

// nonNumericDeviceClasses is sensor's NON_NUMERIC_DEVICE_CLASSES.
var nonNumericDeviceClasses = map[string]bool{"date": true, "enum": true, "timestamp": true}

// sectionSchema is INCLUDE_EXCLUDE_BASE_FILTER_SCHEMA.
var sectionSchema = schema.NewDict(schema.PreventExtra, entityfilter.IncludeExcludeFields...).Validate

var configSchema = schema.NewDict(schema.AllowExtra, schema.F(schema.Optional(Domain), sectionSchema)).Validate

// ConfigSchema is CONFIG_SCHEMA over the whole configuration: the
// validated logbook section (nil: none).
func ConfigSchema(c any) (any, error) {
	out, err := configSchema(c)
	if err != nil {
		return nil, err
	}
	sec, _ := out.(*pyval.Dict).GetStr(Domain)
	if sec == nil {
		return nil, nil
	}
	return sec, nil
}

// Options are what the integration is set up with.
type Options struct {
	Hass          *core.Hass
	Recorder      *recorder.Recorder
	WS            *wsapi.API
	HTTP          *httpapi.Server
	Frontend      *frontend.Frontend
	Log           *slog.Logger
	Entities      *registry.EntityRegistry
	Devices       *registry.DeviceRegistry
	ConfigEntries registry.ConfigEntries
	// Loaded reports whether an integration is set up: its describers
	// apply once it is (async_process_integration_platforms). Nil: all.
	Loaded func(domain string) bool
	// Section is the validated logbook section (nil: none).
	Section *pyval.Dict
}

type logbook struct {
	h        *core.Hass
	r        *recorder.Recorder
	log      *slog.Logger
	entities *registry.EntityRegistry
	devices  *registry.DeviceRegistry
	entries  registry.ConfigEntries
	loaded   func(string) bool
	// sqlFilter is LogbookConfig.sqlalchemy_filter; entityFilter its
	// entity_filter (nil: none).
	sqlFilter    *entityfilter.Config
	entityFilter func(string) bool
}

type describer struct {
	domain, eventType string
	fn                Describer
}

var (
	describersMu sync.Mutex
	describers   = []describer{
		{"automation", eventAutomationTriggered, describeAutomation},
		{"script", eventScriptStarted, describeScript},
		{"homeassistant", core.EventHomeAssistantStop, describeHass},
		{"homeassistant", core.EventHomeAssistantStart, describeHass},
	}
)

// RegisterDescriber is async_describe_event for an integration's logbook
// platform: entries of eventType are fn's, once domain is loaded.
func RegisterDescriber(domain, eventType string, fn Describer) {
	describersMu.Lock()
	defer describersMu.Unlock()
	describers = append(describers, describer{domain, eventType, fn})
}

// externalEvents is LogbookConfig.external_events: the describers of the
// loaded integrations (a later one for an event type wins).
func (lb *logbook) externalEvents() map[string]external {
	describersMu.Lock()
	defer describersMu.Unlock()
	out := map[string]external{}
	for _, d := range describers {
		if lb.loaded == nil || lb.loaded(d.domain) {
			out[d.eventType] = external{d.domain, d.fn}
		}
	}
	return out
}

// describeAutomation is automation's async_describe_logbook_event.
func describeAutomation(e *LazyEvent) *pyval.Dict {
	data := e.Data
	message := "triggered"
	src, hasSource := data.GetStr("source")
	if hasSource {
		message += " by " + pyval.Str(src)
	}
	d := pyval.DictOf("name", data.Value("name"), "message", message, "source", data.Value("source"),
		"entity_id", data.Value("entity_id"), "context_id", e.ContextID())
	traceIDs(data, d)
	return d
}

func traceIDs(data, d *pyval.Dict) {
	item, ok1 := data.GetStr("item_id")
	run, ok2 := data.GetStr("run_id")
	if ok1 && ok2 {
		_ = d.Set("item_id", item)
		_ = d.Set("run_id", run)
	}
}

// describeScript is script's async_describe_logbook_event.
func describeScript(e *LazyEvent) *pyval.Dict {
	data := e.Data
	d := pyval.DictOf("name", data.Value("name"), "message", "started", "entity_id", data.Value("entity_id"),
		"context_id", e.ContextID())
	traceIDs(data, d)
	return d
}

// describeHass is homeassistant's async_describe_hass_event.
func describeHass(e *LazyEvent) *pyval.Dict {
	msg := "started"
	if e.EventType == core.EventHomeAssistantStop {
		msg = "stopped"
	}
	return pyval.DictOf("name", "Home Assistant", "message", msg, "icon", "mdi:home-assistant")
}

// Setup is async_setup: the panel, the websocket commands, the REST view
// and the log service.
func Setup(o Options) error {
	_, err := setup(o)
	return err
}

func setup(o Options) (*logbook, error) {
	if o.Log == nil {
		o.Log = o.Hass.Log
	}
	lb := &logbook{h: o.Hass, r: o.Recorder, log: o.Log.With("logger", "homeassistant.components.logbook.websocket_api"),
		entities: o.Entities, devices: o.Devices, entries: o.ConfigEntries, loaded: o.Loaded}
	if o.Frontend != nil {
		title, icon := "logbook", "mdi:format-list-bulleted-type"
		if err := o.Frontend.RegisterPanel(frontend.Panel{ComponentName: Domain, Title: &title, Icon: &icon,
			DefaultVisible: true, ShowInSidebar: true}, false); err != nil {
			return nil, err
		}
	}
	var own entityfilter.Config
	if o.Section != nil {
		own = entityfilter.ConfigFromIncludeExclude(o.Section)
	}
	merged := entityfilter.Merge(o.Recorder.FilterConfig(), own)
	if f := entityfilter.New(merged); !f.Empty() {
		lb.sqlFilter = &merged
		lb.entityFilter = f.Match
	}
	if o.WS != nil {
		o.WS.Register(&wsapi.Command{Type: "logbook/get_events", Fields: getEventsFields, Async: true, Handler: lb.handleGetEvents})
		o.WS.Register(&wsapi.Command{Type: "logbook/event_stream", Fields: streamFields, Async: true, Handler: lb.handleStream})
		o.WS.Register(&wsapi.Command{Type: "logbook/get_action_calls", Fields: actionCallsFields, Admin: true, Async: true,
			Handler: lb.handleGetActionCalls})
	}
	if o.HTTP != nil {
		for _, v := range lb.views() {
			if err := o.HTTP.RegisterView(v); err != nil {
				return nil, err
			}
		}
	}
	o.Hass.Services.Register(Domain, "log", &core.Service{Schema: logSchema, Handler: lb.logMessage})
	return lb, nil
}

var logMessageSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("name"), schema.String),
	schema.F(schema.Required("message"), schema.String),
	schema.F(schema.Optional("domain"), schema.Slug),
	schema.F(schema.Optional("entity_id"), entity.ID),
)

// logSchema is LOG_MESSAGE_SCHEMA.
func logSchema(d *pyval.Dict) (*pyval.Dict, error) {
	if d == nil {
		d = pyval.NewDict()
	}
	v, err := logMessageSchema.Validate(d)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// logMessage is _log_message with async_log_entry.
func (lb *logbook) logMessage(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	data := pyval.DictOf("name", call.Data.Value("name"), "message", call.Data.Value("message"))
	domain, hasDomain := call.Data.GetStr("domain")
	entityID, hasEntity := call.Data.GetStr("entity_id")
	if !hasDomain && !hasEntity {
		domain, hasDomain = Domain, true
	}
	if hasDomain {
		_ = data.Set("domain", domain)
	}
	if hasEntity {
		_ = data.Set("entity_id", entityID)
	}
	return nil, lb.h.Bus.Fire(core.EventLogbookEntry, data, core.OriginLocal, call.Context)
}

// isSensorContinuous is is_sensor_continuous.
func (lb *logbook) isSensorContinuous(entityID string) bool {
	if s := lb.h.States.Get(entityID); s != nil && s.Attributes.Len() > 0 {
		return continuousAttrs(s.Attributes)
	}
	if lb.entities == nil {
		return false
	}
	e := lb.entities.Get(entityID)
	if e == nil {
		return false
	}
	if e.Capabilities != nil {
		if v, ok := e.Capabilities.GetStr("state_class"); ok && pyval.Truthy(v) {
			return true
		}
	}
	return e.DeviceClass != nil && !nonNumericDeviceClasses[*e.DeviceClass]
}

func continuousAttrs(a *pyval.Dict) bool {
	if _, ok := a.GetStr("unit_of_measurement"); ok {
		return true
	}
	if _, ok := a.GetStr("state_class"); ok {
		return true
	}
	return numericDeviceClass(a)
}

// numericDeviceClass is _device_class_is_numeric of the device_class
// attribute.
func numericDeviceClass(a *pyval.Dict) bool {
	v, ok := a.GetStr("device_class")
	if !ok || v == nil {
		return false
	}
	s, isStr := v.(string)
	return !isStr || !nonNumericDeviceClasses[s]
}

// filterEntities is async_filter_entities.
func (lb *logbook) filterEntities(ids []string) []string {
	var out []string
	for _, id := range ids {
		d := domainOf(id)
		if alwaysContinuousDomains[d] || (d == "sensor" && lb.isSensorContinuous(id)) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// configEntriesForIDs is _async_config_entries_for_ids.
func (lb *logbook) configEntriesForIDs(entityIDs, deviceIDs []string) []string {
	var out []string
	add := func(id string) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if lb.entities != nil {
		for _, id := range entityIDs {
			if e := lb.entities.Get(id); e != nil && e.ConfigEntryID != nil && *e.ConfigEntryID != "" {
				add(*e.ConfigEntryID)
			}
		}
	}
	if lb.devices != nil {
		for _, id := range deviceIDs {
			d := lb.devices.Resolve(id)
			if d == nil {
				continue
			}
			if d.IsComposite() {
				for _, c := range d.Composite {
					add(c.ConfigEntryID)
				}
			} else {
				add(d.ConfigEntryID)
			}
		}
	}
	return out
}

// determineEventTypes is async_determine_event_types.
func (lb *logbook) determineEventTypes(entityIDs, deviceIDs []string) []string {
	ext := lb.externalEvents()
	if len(entityIDs) == 0 && len(deviceIDs) == 0 {
		out := slices.Clone(builtInEvents)
		for t := range ext {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
		return out
	}
	domains := map[string]bool{}
	for _, id := range lb.configEntriesForIDs(entityIDs, deviceIDs) {
		if lb.entries == nil {
			break
		}
		if e := lb.entries.Get(id); e != nil {
			domains[e.Domain] = true
		}
	}
	var out []string
	for t, x := range ext {
		if domains[x.domain] {
			out = append(out, t)
		}
	}
	for _, t := range automationEvents {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(entityIDs) > 0 && !slices.Contains(out, core.EventLogbookEntry) {
		out = append(out, core.EventLogbookEntry)
	}
	return out
}
