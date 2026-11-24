package zwavejs

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func TestTriggersConditionsAndDeviceAutomations(t *testing.T) {
	var te *trigger.Env
	var ce *condition.Env
	var da *deviceautomation.Env

	env := setupStage8fTestEnv(t, func(o *Options) {
		v := cv.New(nil)
		ce = &condition.Env{
			Hass:     o.Hass,
			Entities: func() *registry.EntityRegistry { return o.Registries.Entities },
		}
		te = &trigger.Env{
			Hass: o.Hass,
			CV:   func() *cv.V { return v },
		}
		da = &deviceautomation.Env{
			Hass:          o.Hass,
			Registries:    func() *registry.Registries { return o.Registries },
			ConfigEntries: o.ConfigEntries,
			Cond:          ce,
			Trig:          te,
			CV:            func() *cv.V { return v },
		}
		deviceautomation.Setup(da, nil)
		o.Triggers = te
		o.Conditions = ce
		o.DeviceAutomation = da
	})

	ctx := context.Background()

	// 1. Standalone trigger: zwave_js.value_updated
	fired := make(chan *pyval.Dict, 4)
	trigCfg, err := te.Validate(pyval.DictOf(
		"platform", "zwave_js.value_updated",
		"device_id", env.node2ID,
		"command_class", int64(client.CCSwitchBinary),
		"property", "currentValue",
		"from", false,
		"to", true,
	))
	if err != nil {
		t.Fatalf("ValidateConfig zwave_js.value_updated: %v", err)
	}
	unsub, err := te.AttachConfig(trigCfg, func(vars *pyval.Dict, _ *core.Context) {
		fired <- vars
	}, &trigger.Info{Domain: "automation", Name: "test"})
	if err != nil {
		t.Fatalf("AttachConfig zwave_js.value_updated: %v", err)
	}
	defer unsub()

	env.fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 2,
		"args": map[string]any{
			"commandClassName": "Binary Switch",
			"commandClass":     int(client.CCSwitchBinary),
			"endpoint":         0,
			"property":         "currentValue",
			"propertyName":     "currentValue",
			"prevValue":        false,
			"newValue":         true,
		},
	})
	select {
	case v := <-fired:
		td, _ := v.GetStr("trigger")
		if cur, _ := td.(*pyval.Dict).GetStr("current_value"); cur != true {
			t.Fatalf("trigger current_value = %v, want true", cur)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for zwave_js.value_updated trigger")
	}

	// 2. Standalone conditions: zwave_js.value, zwave_js.node_status, zwave_js.config_parameter
	valCondCfg, err := ce.Validate(pyval.DictOf(
		"condition", "zwave_js.value",
		"device_id", env.node2ID,
		"command_class", int64(client.CCSwitchBinary),
		"property", "currentValue",
		"value", true,
	))
	if err != nil {
		t.Fatalf("Validate zwave_js.value condition: %v", err)
	}
	valChecker, err := ce.FromConfig(valCondCfg)
	if err != nil {
		t.Fatalf("FromConfig zwave_js.value: %v", err)
	}
	res, err := valChecker.Check(ctx, nil)
	if err != nil || res != condition.True {
		t.Fatalf("zwave_js.value condition = (%v, %v), want (True, nil)", res, err)
	}

	stCondCfg, err := ce.Validate(pyval.DictOf(
		"condition", "zwave_js.node_status",
		"device_id", env.node2ID,
		"status", "alive",
	))
	if err != nil {
		t.Fatalf("Validate zwave_js.node_status: %v", err)
	}
	stChecker, err := ce.FromConfig(stCondCfg)
	if err != nil {
		t.Fatalf("FromConfig zwave_js.node_status: %v", err)
	}
	res, err = stChecker.Check(ctx, nil)
	if err != nil || res != condition.True {
		t.Fatalf("zwave_js.node_status condition = (%v, %v), want (True, nil)", res, err)
	}

	cfgCondCfg, err := ce.Validate(pyval.DictOf(
		"condition", "zwave_js.config_parameter",
		"device_id", env.node2ID,
		"config_parameter", int64(1),
		"value", "On",
	))
	if err != nil {
		t.Fatalf("Validate zwave_js.config_parameter: %v", err)
	}
	cfgChecker, err := ce.FromConfig(cfgCondCfg)
	if err != nil {
		t.Fatalf("FromConfig zwave_js.config_parameter: %v", err)
	}
	res, err = cfgChecker.Check(ctx, nil)
	if err != nil || res != condition.True {
		t.Fatalf("zwave_js.config_parameter condition = (%v, %v), want (True, nil)", res, err)
	}

	// 3. Device automations: list triggers, conditions, actions
	devTrigs, err := da.List("trigger", env.node2ID)
	if err != nil || len(devTrigs.Items) == 0 {
		t.Fatalf("da.List(trigger) = (%v, %v), want non-empty", devTrigs, err)
	}
	devConds, err := da.List("condition", env.node2ID)
	if err != nil || len(devConds.Items) == 0 {
		t.Fatalf("da.List(condition) = (%v, %v), want non-empty", devConds, err)
	}
	devActs, err := da.List("action", env.node2ID)
	if err != nil || len(devActs.Items) == 0 {
		t.Fatalf("da.List(action) = (%v, %v), want non-empty", devActs, err)
	}

	// 4. Device trigger: central scene value notification
	sceneFired := make(chan *pyval.Dict, 2)
	devTrigCfg, err := da.ValidateTrigger(pyval.DictOf(
		"platform", "device",
		"domain", Domain,
		"device_id", env.node2ID,
		"type", devTrigCentralSceneNotif,
		"command_class", int64(client.CCCentralScene),
		"property", "scene",
		"property_key", "001",
		"endpoint", int64(0),
		"subtype", "Endpoint 0 Scene 001",
	))
	if err != nil {
		t.Fatalf("ValidateTrigger central_scene: %v", err)
	}
	unsubDev, err := da.AttachTrigger(te, devTrigCfg, func(vars *pyval.Dict, _ *core.Context) {
		sceneFired <- vars
	}, &trigger.Info{Domain: "automation", Name: "scene"})
	if err != nil {
		t.Fatalf("AttachTrigger central_scene: %v", err)
	}
	defer unsubDev()

	env.fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value notification",
		"nodeId": 2,
		"args": map[string]any{
			"commandClassName": "Central Scene",
			"commandClass":     int(client.CCCentralScene),
			"endpoint":         0,
			"property":         "scene",
			"propertyName":     "scene",
			"propertyKey":      "001",
			"propertyKeyName":  "001",
			"value":            0,
		},
	})
	select {
	case <-sceneFired:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for central scene device trigger")
	}

	// 5. Device condition: node_status
	devCondCfg, err := da.ValidateCondition(pyval.DictOf(
		"condition", "device",
		"domain", Domain,
		"device_id", env.node2ID,
		"type", devCondNodeStatus,
		"status", "alive",
	))
	if err != nil {
		t.Fatalf("ValidateCondition device node_status: %v", err)
	}
	devCondChecker, err := da.ConditionFromConfig(ce, devCondCfg)
	if err != nil {
		t.Fatalf("ConditionFromConfig device node_status: %v", err)
	}
	res, err = devCondChecker.Check(ctx, nil)
	if err != nil || res != condition.True {
		t.Fatalf("device node_status condition = (%v, %v), want (True, nil)", res, err)
	}

	// 6. Device action: ping
	devActCfg, err := da.ValidateAction(pyval.DictOf(
		"domain", Domain,
		"device_id", env.node2ID,
		"type", servicePing,
	))
	if err != nil {
		t.Fatalf("ValidateAction ping: %v", err)
	}
	if err := da.CallAction(ctx, devActCfg, nil, nil); err != nil {
		t.Fatalf("CallAction ping: %v", err)
	}
	env.fs.waitCmd("node.ping")
}
