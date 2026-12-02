// Package deviceautomation is Home Assistant's device_automation component
// (device triggers, conditions, actions and their websocket commands).
package deviceautomation

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component domain.
const Domain = "device_automation"

// MQTTTriggerHooks connects mqtt's dynamic device trigger state (non-offline
// instances) to device_automation without a package cycle.
type MQTTTriggerHooks struct {
	Attach func(e *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error)
	List   func(deviceID string) []*pyval.Dict
}

// TriggerPlatformHooks lets an integration register dynamic device trigger
// support on a deviceautomation.Env without creating a package cycle.
type TriggerPlatformHooks struct {
	Validate     func(v *cv.V, config *pyval.Dict) (*pyval.Dict, error)
	Attach       func(e *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error)
	List         func(e *Env, deviceID string) []*pyval.Dict
	Capabilities func(e *Env, config *pyval.Dict) (*form.Schema, error)
}

// ConditionPlatformHooks lets an integration register dynamic device condition support.
type ConditionPlatformHooks struct {
	Validate     func(config *pyval.Dict) (*pyval.Dict, error)
	FromConfig   func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error)
	List         func(e *Env, deviceID string) []*pyval.Dict
	Capabilities func(e *Env, config *pyval.Dict) (*form.Schema, error)
}

// ActionPlatformHooks lets an integration register dynamic device action support.
type ActionPlatformHooks struct {
	Validate     func(e *Env, config *pyval.Dict) (*pyval.Dict, error)
	Call         func(ctx context.Context, e *Env, config *pyval.Dict, vars map[string]any, hctx *core.Context) error
	List         func(e *Env, deviceID string) []*pyval.Dict
	Capabilities func(e *Env, config *pyval.Dict) (*form.Schema, error)
}

// SidecarProxy forwards device automation discovery and non-native device
// actions to the active sidecar for sidecar-owned devices.
type SidecarProxy interface {
	CanProxyDevice(deviceID string) bool
	ListDeviceAutomations(ctx context.Context, kind, deviceID string) (*pyval.List, bool, error)
	DeviceAutomationCapabilities(ctx context.Context, kind string, cfg *pyval.Dict) (*pyval.Dict, bool, error)
	ValidateDeviceAction(ctx context.Context, cfg *pyval.Dict) (*pyval.Dict, bool, error)
	CallDeviceAction(ctx context.Context, cfg *pyval.Dict, vars map[string]any, hctx *core.Context) (bool, error)
}

// Env holds the instance dependencies for device automations.
type Env struct {
	Hass          *core.Hass
	Registries    func() *registry.Registries
	ConfigEntries registry.ConfigEntries
	Cond          *condition.Env
	Trig          *trigger.Env
	CV            func() *cv.V
	Sidecar       SidecarProxy

	mqttMu sync.Mutex
	mqtt   *MQTTTriggerHooks

	dynMu   sync.RWMutex
	dynTrig map[string]*triggerPlatform
	dynCond map[string]*conditionPlatform
	dynAct  map[string]*actionPlatform
}

// RegisterIntegration registers dynamic device trigger, condition, and/or action
// platforms for an integration domain on this Env.
func (e *Env) RegisterIntegration(domain string, trig *TriggerPlatformHooks, cond *ConditionPlatformHooks, act *ActionPlatformHooks) {
	e.dynMu.Lock()
	defer e.dynMu.Unlock()
	if trig != nil {
		if e.dynTrig == nil {
			e.dynTrig = make(map[string]*triggerPlatform)
		}
		tp := &triggerPlatform{
			attach:       trig.Attach,
			list:         trig.List,
			capabilities: trig.Capabilities,
		}
		if trig.Validate != nil {
			valFn := trig.Validate
			tp.schema = func(v *cv.V) schema.Validator {
				return func(x any) (any, error) {
					d, ok := x.(*pyval.Dict)
					if !ok {
						return nil, schema.Errorf("expected a dictionary")
					}
					return valFn(v, d)
				}
			}
		}
		e.dynTrig[domain] = tp
	}
	if cond != nil {
		if e.dynCond == nil {
			e.dynCond = make(map[string]*conditionPlatform)
		}
		cp := &conditionPlatform{
			fromConfig:   cond.FromConfig,
			list:         cond.List,
			capabilities: cond.Capabilities,
		}
		if cond.Validate != nil {
			valFn := cond.Validate
			cp.schema = func(x any) (any, error) {
				d, ok := x.(*pyval.Dict)
				if !ok {
					return nil, schema.Errorf("expected a dictionary")
				}
				return valFn(d)
			}
		}
		e.dynCond[domain] = cp
	}
	if act != nil {
		if e.dynAct == nil {
			e.dynAct = make(map[string]*actionPlatform)
		}
		e.dynAct[domain] = &actionPlatform{
			validate:     act.Validate,
			call:         act.Call,
			list:         act.List,
			capabilities: act.Capabilities,
		}
	}
}

func (e *Env) getTriggerPlatform(dom string) *triggerPlatform {
	e.dynMu.RLock()
	p := e.dynTrig[dom]
	e.dynMu.RUnlock()
	if p != nil {
		return p
	}
	return triggerPlatforms[dom]
}

func (e *Env) getConditionPlatform(dom string) *conditionPlatform {
	e.dynMu.RLock()
	p := e.dynCond[dom]
	e.dynMu.RUnlock()
	if p != nil {
		return p
	}
	return conditionPlatforms[dom]
}

func (e *Env) getActionPlatform(dom string) *actionPlatform {
	e.dynMu.RLock()
	p := e.dynAct[dom]
	e.dynMu.RUnlock()
	if p != nil {
		return p
	}
	return actionPlatforms[dom]
}

// SetMQTTHooks attaches or clears mqtt's device trigger hooks.
func (e *Env) SetMQTTHooks(h *MQTTTriggerHooks) {
	e.mqttMu.Lock()
	defer e.mqttMu.Unlock()
	e.mqtt = h
}

func (e *Env) mqttHooks() *MQTTTriggerHooks {
	e.mqttMu.Lock()
	defer e.mqttMu.Unlock()
	return e.mqtt
}

func (e *Env) registries() *registry.Registries {
	if e.Registries != nil {
		if r := e.Registries(); r != nil {
			return r
		}
	}
	if e.Cond != nil && e.Cond.Manager != nil {
		if m := e.Cond.Manager(); m != nil {
			return m.Registries()
		}
	}
	return nil
}

func (e *Env) entities() *registry.EntityRegistry {
	if r := e.registries(); r != nil {
		return r.Entities
	}
	if e.Cond != nil && e.Cond.Entities != nil {
		return e.Cond.Entities()
	}
	return nil
}

func (e *Env) devices() *registry.DeviceRegistry {
	if r := e.registries(); r != nil {
		return r.Devices
	}
	return nil
}

// Setup registers device_automation's trigger and condition platforms and
// (when ws is non-nil) its websocket commands.
func Setup(e *Env, ws *wsapi.API) {
	if e.Trig != nil {
		e.Trig.Register(Domain, e.TriggerPlatform())
	}
	if e.Cond != nil {
		e.Cond.Register(Domain, e.ConditionPlatform())
	}
	if ws != nil {
		e.RegisterWS(ws)
	}
}

// TriggerPlatform is device_automation/trigger.py as a trigger.Platform.
func (e *Env) TriggerPlatform() *trigger.Platform {
	return &trigger.Platform{
		Validate: func(_ *trigger.Env, config *pyval.Dict) (*pyval.Dict, error) {
			return e.ValidateTrigger(config)
		},
		Attach: func(te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return e.AttachTrigger(te, config, action, info)
		},
	}
}

// ConditionPlatform is device_automation/condition.py as a condition.CustomPlatform.
func (e *Env) ConditionPlatform() *condition.CustomPlatform {
	return &condition.CustomPlatform{
		Validate: func(_ *condition.Env, config *pyval.Dict) (*pyval.Dict, error) {
			return e.ValidateCondition(config)
		},
		From: func(ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			return e.ConditionFromConfig(ce, config)
		},
	}
}

var errDeviceNotFound = errors.New("device not found")

type triggerPlatform struct {
	schema       func(v *cv.V) schema.Validator
	attach       func(e *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error)
	list         func(e *Env, deviceID string) []*pyval.Dict
	capabilities func(e *Env, config *pyval.Dict) (*form.Schema, error)
}

type conditionPlatform struct {
	schema       schema.Validator
	fromConfig   func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error)
	list         func(e *Env, deviceID string) []*pyval.Dict
	capabilities func(e *Env, config *pyval.Dict) (*form.Schema, error)
}

type actionPlatform struct {
	validate     func(e *Env, config *pyval.Dict) (*pyval.Dict, error)
	call         func(ctx context.Context, e *Env, config *pyval.Dict, vars map[string]any, hctx *core.Context) error
	list         func(e *Env, deviceID string) []*pyval.Dict
	capabilities func(e *Env, config *pyval.Dict) (*form.Schema, error)
}

type kindInfo struct {
	label string
	has   func(domain string) bool
}

var kinds = map[string]kindInfo{
	"trigger":   {label: "triggers", has: metadata.HasDeviceTriggers},
	"condition": {label: "conditions", has: metadata.HasDeviceConditions},
	"action":    {label: "actions", has: metadata.HasDeviceActions},
}

func checkDomain(domain, kind string, implemented bool) error {
	if !metadata.Integration(domain) {
		return &core.InvalidDeviceAutomationConfig{Msg: "Integration '" + domain + "' not found"}
	}
	k := kinds[kind]
	if !k.has(domain) {
		return &core.InvalidDeviceAutomationConfig{
			Msg: "Integration '" + domain + "' does not support device automation " + k.label,
		}
	}
	if !implemented {
		return &core.HomeAssistantError{
			Msg: "hago does not support " + domain + " device automation " + k.label + " yet",
		}
	}
	return nil
}

// ValidateTrigger is device_automation.trigger.async_validate_trigger_config.
func (e *Env) ValidateTrigger(config *pyval.Dict) (*pyval.Dict, error) {
	v := e.cv()
	if v == nil {
		return nil, &core.HomeAssistantError{Msg: "device triggers cannot be validated without template validators"}
	}
	resolved, dom, err := e.validateBase(config, triggerBaseSchema(v), "trigger", func(d string) bool {
		return e.getTriggerPlatform(d) != nil
	})
	if err != nil {
		return nil, err
	}
	p := e.getTriggerPlatform(dom)
	out, err := p.schema(v)(resolved)
	if err != nil {
		return nil, err
	}
	return out.(*pyval.Dict), nil
}

// AttachTrigger is device_automation.trigger.async_attach_trigger.
func (e *Env) AttachTrigger(te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	domVal, _ := config.GetStr("domain")
	dom := pyval.Str(domVal)
	p := e.getTriggerPlatform(dom)
	if p == nil {
		if err := checkDomain(dom, "trigger", false); err != nil {
			return nil, err
		}
	}
	return p.attach(e, te, config, action, info)
}

// ValidateCondition is DeviceCondition.async_validate_complete_config.
func (e *Env) ValidateCondition(config *pyval.Dict) (*pyval.Dict, error) {
	resolved, dom, err := e.validateBase(config, conditionSchema, "condition", func(d string) bool {
		return e.getConditionPlatform(d) != nil
	})
	if err != nil {
		return nil, err
	}
	p := e.getConditionPlatform(dom)
	out, err := p.schema(resolved)
	if err != nil {
		return nil, err
	}
	od := out.(*pyval.Dict).Copy()
	_ = od.Set("options", od.Copy())
	return od, nil
}

// ConditionFromConfig creates the checker for a validated device condition.
func (e *Env) ConditionFromConfig(ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
	cfg := config
	if opts, ok := config.GetStr("options"); ok {
		if d, isDict := opts.(*pyval.Dict); isDict {
			cfg = d
		}
	}
	domVal, _ := cfg.GetStr("domain")
	dom := pyval.Str(domVal)
	p := e.getConditionPlatform(dom)
	if p == nil {
		if err := checkDomain(dom, "condition", false); err != nil {
			return nil, err
		}
	}
	return p.fromConfig(e, ce, cfg)
}

// ValidateAction is device_automation.action.async_validate_action_config.
func (e *Env) ValidateAction(config *pyval.Dict) (*pyval.Dict, error) {
	resolved, handled, err := e.resolveSidecarAction(config)
	if handled || err != nil {
		return resolved, err
	}
	resolved, dom, err := e.validateBase(config, actionSchema, "action", func(d string) bool {
		return e.getActionPlatform(d) != nil
	})
	if err != nil {
		return nil, err
	}
	p := e.getActionPlatform(dom)
	return p.validate(e, resolved)
}

func (e *Env) resolveSidecarAction(config *pyval.Dict) (*pyval.Dict, bool, error) {
	if e.Sidecar == nil {
		return nil, false, nil
	}
	v, err := actionSchema(config)
	if err != nil {
		return nil, false, nil
	}
	vd := v.(*pyval.Dict)
	devID := pyval.Str(vd.Value("device_id"))
	dom := pyval.Str(vd.Value("domain"))
	if devID == "" || dom == "" || e.getActionPlatform(dom) != nil {
		return nil, false, nil
	}
	devs := e.devices()
	if devs != nil {
		resolved := devs.ResolveDomain(devID, dom)
		if resolved != devID {
			devID = resolved
			config = config.Copy()
			_ = config.Set("device_id", resolved)
		}
	}
	if !e.Sidecar.CanProxyDevice(devID) {
		return nil, false, nil
	}
	if devs == nil || devs.Resolve(devID) == nil {
		return nil, true, &core.InvalidDeviceAutomationConfig{Msg: "Unknown device '" + devID + "'"}
	}
	if out, handled, err := e.Sidecar.ValidateDeviceAction(context.Background(), config); handled {
		return out, true, err
	}
	return config, true, nil
}

// CallAction is device_automation.action.async_call_action_from_config.
func (e *Env) CallAction(ctx context.Context, config *pyval.Dict, vars map[string]any, hctx *core.Context) error {
	domVal, _ := config.GetStr("domain")
	dom := pyval.Str(domVal)
	p := e.getActionPlatform(dom)
	if p == nil {
		if e.Sidecar != nil {
			devID := pyval.Str(config.Value("device_id"))
			if devs := e.devices(); devs != nil && devID != "" {
				if resolved := devs.ResolveDomain(devID, dom); resolved != devID {
					devID = resolved
					config = config.Copy()
					_ = config.Set("device_id", resolved)
				}
			}
			if devID != "" && e.Sidecar.CanProxyDevice(devID) {
				handled, err := e.Sidecar.CallDeviceAction(ctx, config, vars, hctx)
				if handled {
					return err
				}
				return &core.HomeAssistantError{Msg: "Sidecar is not connected"}
			}
		}
		return checkDomain(dom, "action", false)
	}
	return p.call(ctx, e, config, vars, hctx)
}

// validateBase implements device_automation.helpers.async_validate_device_automation_config
// up through platform, device, and optional entity validation.
func (e *Env) validateBase(config *pyval.Dict, base schema.Validator, kind string, hasImpl func(string) bool) (*pyval.Dict, string, error) {
	v, err := base(config)
	if err != nil {
		return nil, "", err
	}
	vd := v.(*pyval.Dict)
	for _, k := range []string{"device_id", "domain"} {
		s, _ := vd.GetStr(k)
		if pyval.Str(s) == "" {
			return nil, "", &schema.Invalid{Msg: "required value is empty", Path: []any{k}}
		}
	}
	devID := pyval.Str(vd.Value("device_id"))
	dom := pyval.Str(vd.Value("domain"))
	devs := e.devices()
	if devs != nil {
		resolved := devs.ResolveDomain(devID, dom)
		if resolved != devID {
			devID = resolved
			config = config.Copy()
			_ = config.Set("device_id", resolved)
		}
	}
	if err := checkDomain(dom, kind, hasImpl(dom)); err != nil {
		return nil, "", err
	}
	if devs == nil || devs.Resolve(devID) == nil {
		return nil, "", &core.InvalidDeviceAutomationConfig{Msg: "Unknown device '" + devID + "'"}
	}
	if eid, ok := vd.GetStr("entity_id"); ok && eid != nil {
		idStr := pyval.Str(eid)
		if _, err := validateEntityID(e.entities(), idStr); err != nil {
			return nil, "", &core.InvalidDeviceAutomationConfig{Msg: "Unknown entity '" + idStr + "'"}
		}
	}
	return config, dom, nil
}

func (e *Env) cv() *cv.V {
	if e.CV != nil {
		return e.CV()
	}
	if e.Trig != nil && e.Trig.CV != nil {
		return e.Trig.CV()
	}
	return nil
}

func validateEntityID(reg *registry.EntityRegistry, entityIDOrUUID string) (string, error) {
	if core.ValidEntityID(entityIDOrUUID) {
		return entityIDOrUUID, nil
	}
	if reg != nil {
		if entry := reg.Get(entityIDOrUUID); entry != nil {
			return entry.EntityID, nil
		}
	}
	return "", schema.Errorf("Unknown entity registry entry " + entityIDOrUUID)
}

func resolveEntityID(reg *registry.EntityRegistry, entityIDOrUUID string) string {
	if core.ValidEntityID(entityIDOrUUID) {
		return entityIDOrUUID
	}
	if reg != nil {
		if entry := reg.Get(entityIDOrUUID); entry != nil {
			return entry.EntityID
		}
	}
	return ""
}

func validateEntitySchema(e *Env, config *pyval.Dict, sch schema.Validator) (*pyval.Dict, error) {
	v, err := sch(config)
	if err != nil {
		return nil, err
	}
	out := v.(*pyval.Dict).Copy()
	if eid, ok := out.GetStr("entity_id"); ok {
		s := pyval.Str(eid)
		res, err := validateEntityID(e.entities(), s)
		if err != nil {
			return nil, err
		}
		_ = out.Set("entity_id", res)
	}
	return out, nil
}

func (e *Env) setEntityMetadata(automation *pyval.Dict) {
	metaVal, hasMeta := automation.GetStr("metadata")
	meta, _ := metaVal.(*pyval.Dict)
	if !hasMeta || meta == nil {
		meta = pyval.NewDict()
		_ = automation.Set("metadata", meta)
	}
	eidVal, hasEntity := automation.GetStr("entity_id")
	if !hasEntity {
		return
	}
	if _, hasSec := meta.GetStr("secondary"); hasSec {
		return
	}
	reg := e.entities()
	if reg == nil {
		return
	}
	entry := reg.Get(pyval.Str(eidVal))
	if entry == nil {
		return
	}
	_ = meta.Set("secondary", entry.EntityCategory != nil || entry.HiddenBy != nil)
}

// List returns the device automations of kind ("trigger", "condition",
// "action") for deviceID (async_get_device_automations).
func (e *Env) List(kind, deviceID string) (*pyval.List, error) {
	return e.listContext(context.Background(), kind, deviceID)
}

func (e *Env) listContext(ctx context.Context, kind, deviceID string) (*pyval.List, error) {
	devs := e.devices()
	if devs == nil {
		return nil, errDeviceNotFound
	}
	dev := devs.Resolve(deviceID)
	if dev == nil {
		return nil, errDeviceNotFound
	}
	if e.Sidecar != nil && e.Sidecar.CanProxyDevice(deviceID) {
		out, handled, err := e.Sidecar.ListDeviceAutomations(ctx, kind, deviceID)
		if err != nil {
			return nil, err
		}
		if handled && out != nil {
			for _, it := range out.Items {
				if d, ok := it.(*pyval.Dict); ok {
					e.setEntityMetadata(d)
				}
			}
			return out, nil
		}
	}
	domains := map[string]bool{}
	if e.ConfigEntries != nil {
		if dev.IsComposite() {
			for _, ce := range dev.Composite {
				if entry := e.ConfigEntries.Get(ce.ConfigEntryID); entry != nil {
					domains[entry.Domain] = true
				}
			}
		} else if entry := e.ConfigEntries.Get(dev.ConfigEntryID); entry != nil {
			domains[entry.Domain] = true
		}
	}
	for _, en := range e.entitiesForDevice(deviceID) {
		dom, _, _ := strings.Cut(en.EntityID, ".")
		if dom != "" {
			domains[dom] = true
		}
	}
	domList := make([]string, 0, len(domains))
	for d := range domains {
		domList = append(domList, d)
	}
	sort.Strings(domList)
	out := pyval.NewList()
	for _, dom := range domList {
		var items []*pyval.Dict
		switch kind {
		case "trigger":
			if p := e.getTriggerPlatform(dom); p != nil && p.list != nil {
				items = p.list(e, deviceID)
			}
		case "condition":
			if p := e.getConditionPlatform(dom); p != nil && p.list != nil {
				items = p.list(e, deviceID)
			}
		case "action":
			if p := e.getActionPlatform(dom); p != nil && p.list != nil {
				items = p.list(e, deviceID)
			}
		}
		for _, it := range items {
			e.setEntityMetadata(it)
			out.Items = append(out.Items, it)
		}
	}
	return out, nil
}

// Capabilities returns the capability dict for a trigger, condition, or
// action (_async_get_device_automation_capabilities).
func (e *Env) Capabilities(kind string, cfg *pyval.Dict) *pyval.Dict {
	domVal, _ := cfg.GetStr("domain")
	dom := pyval.Str(domVal)
	if e.Sidecar != nil {
		if devID := pyval.Str(cfg.Value("device_id")); devID != "" {
			if devs := e.devices(); devs != nil {
				if resolved := devs.ResolveDomain(devID, dom); resolved != devID {
					devID = resolved
					cfg = cfg.Copy()
					_ = cfg.Set("device_id", resolved)
				}
			}
			if e.Sidecar.CanProxyDevice(devID) {
				res, handled, err := e.Sidecar.DeviceAutomationCapabilities(context.Background(), kind, cfg)
				if err != nil {
					return pyval.NewDict()
				}
				if handled && res != nil {
					return res
				}
			}
		}
	}
	var fn func(e *Env, config *pyval.Dict) (*form.Schema, error)
	switch kind {
	case "trigger":
		if p := e.getTriggerPlatform(dom); p != nil {
			fn = p.capabilities
		}
	case "condition":
		if p := e.getConditionPlatform(dom); p != nil {
			fn = p.capabilities
		}
	case "action":
		if p := e.getActionPlatform(dom); p != nil {
			fn = p.capabilities
		}
	}
	if fn == nil {
		return pyval.NewDict()
	}
	sch, err := fn(e, cfg)
	if err != nil {
		return pyval.NewDict()
	}
	if sch == nil {
		return pyval.DictOf("extra_fields", pyval.NewList())
	}
	return pyval.DictOf("extra_fields", sch.Serialize())
}

// RegisterWS registers the six device_automation/* websocket commands.
func (e *Env) RegisterWS(ws *wsapi.API) {
	listCmd := func(typ, kind string) {
		ws.Register(&wsapi.Command{
			Type:   typ,
			Async:  true,
			Fields: []schema.Field{schema.F(schema.Required("device_id"), schema.Str)},
			Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
				res, err := e.List(kind, msg.Str("device_id"))
				if errors.Is(err, errDeviceNotFound) {
					c.SendError(msg.ID, wsapi.ErrNotFound, "Device not found")
					return nil
				}
				if err != nil {
					return err
				}
				c.SendResult(msg.ID, res)
				return nil
			},
		})
	}
	listCmd("device_automation/action/list", "action")
	listCmd("device_automation/condition/list", "condition")
	listCmd("device_automation/trigger/list", "trigger")

	capCmd := func(typ, kind, key string, val schema.Validator) {
		ws.Register(&wsapi.Command{
			Type:   typ,
			Async:  true,
			Fields: []schema.Field{schema.F(schema.Required(key), val)},
			Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
				cfg := msg.Get(key).(*pyval.Dict)
				c.SendResult(msg.ID, e.Capabilities(kind, cfg))
				return nil
			},
		})
	}
	capCmd("device_automation/action/capabilities", "action", "action", schema.Mapping)
	capCmd("device_automation/condition/capabilities", "condition", "condition", conditionSchema)
	capCmd("device_automation/trigger/capabilities", "trigger", "trigger", func(x any) (any, error) {
		d, ok := x.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a dictionary")
		}
		if t, has := d.GetStr("trigger"); has {
			if _, both := d.GetStr("platform"); both {
				return nil, schema.Errorf("Cannot specify both 'platform' and 'trigger'. Please use 'trigger' only.")
			}
			d = d.Copy()
			d.Delete("trigger")
			_ = d.Set("platform", t)
		} else if _, has := d.GetStr("platform"); !has {
			return nil, &schema.Invalid{Msg: "required key not provided", Path: []any{"trigger"}}
		}
		v := e.cv()
		if v == nil {
			return d, nil
		}
		return triggerBaseSchema(v)(d)
	})
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
