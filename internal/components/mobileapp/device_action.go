package mobileapp

import (
	"context"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

func (m *MobileApp) registerDeviceActions(da *deviceautomation.Env) {
	if da == nil {
		return
	}
	actionValidator := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("domain"), schema.Literal(Domain)),
		schema.F(schema.Required("device_id"), schema.String),
		schema.F(schema.Required("type"), schema.Literal("notify")),
		schema.F(schema.Required(notify.AttrMessage), da.CV().Template),
		schema.F(schema.Optional(notify.AttrTitle), da.CV().Template),
		schema.F(schema.Optional(notify.AttrData), da.CV().TemplateComplex),
	)
	da.RegisterIntegration(Domain, nil, nil, &deviceautomation.ActionPlatformHooks{
		Validate: func(_ *deviceautomation.Env, cfg *pyval.Dict) (*pyval.Dict, error) {
			v, err := actionValidator.Validate(cfg)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		List: func(_ *deviceautomation.Env, deviceID string) []*pyval.Dict {
			whID := m.webhookIDForDeviceID(deviceID)
			if whID == "" || !m.supportsPush(whID) {
				return nil
			}
			return []*pyval.Dict{pyval.DictOf(
				"device_id", deviceID,
				"domain", Domain,
				"type", "notify",
			)}
		},
		Capabilities: func(_ *deviceautomation.Env, cfg *pyval.Dict) (*form.Schema, error) {
			typ, _ := cfg.GetStr("type")
			if pyval.Str(typ) != "notify" {
				return nil, nil
			}
			return form.New(
				form.F(schema.Required(notify.AttrMessage), form.Str),
				form.F(schema.Optional(notify.AttrTitle), form.Str),
			), nil
		},
		Call: m.callDeviceAction,
	})
}

func (m *MobileApp) callDeviceAction(ctx context.Context, _ *deviceautomation.Env, cfg *pyval.Dict, vars map[string]any, hctx *core.Context) error {
	devIDRaw, _ := cfg.GetStr("device_id")
	devID := pyval.Str(devIDRaw)
	whID := m.webhookIDForDeviceID(devID)
	if whID == "" {
		return &core.InvalidDeviceAutomationConfig{Msg: "Unable to resolve webhook ID from the device ID"}
	}
	serviceData := pyval.DictOf(notify.AttrTarget, whID)
	for _, key := range []string{notify.AttrMessage, notify.AttrTitle, notify.AttrData} {
		val, ok := cfg.GetStr(key)
		if !ok {
			continue
		}
		rendered, err := cv.RenderComplex(val, vars, false)
		if err != nil {
			return &core.InvalidDeviceAutomationConfig{Msg: "Error rendering " + key + ": " + err.Error()}
		}
		_ = serviceData.Set(key, rendered)
	}
	if m.NotifyServiceForWebhook != nil {
		svcName := m.NotifyServiceForWebhook(whID)
		if svcName == "" {
			return &core.InvalidDeviceAutomationConfig{Msg: "Unable to find notify service for webhook ID"}
		}
		_, err := m.o.Hass.Services.Call(ctx, notify.Domain, svcName, serviceData, core.CallOptions{Blocking: true, Context: hctx})
		return err
	}
	// No notify service is registered for this webhook (the device is gone
	// or its notify platform is not set up), as HA's ValueError.
	return &core.InvalidDeviceAutomationConfig{Msg: "Unable to find notify service for webhook ID"}
}
