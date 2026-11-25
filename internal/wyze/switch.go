package wyze

import (
	"context"
	"time"
)

// Switch represents a Wyze Plug or Outdoor Plug.
type Switch struct {
	Device
	On           bool
	UsageHistory []any
}

// NewSwitch creates a Switch from a base Device.
func NewSwitch(dev Device) Switch {
	return Switch{Device: dev}
}

// GetSwitches returns all Wyze indoor and outdoor plugs on the account.
func (c *Client) GetSwitches(ctx context.Context) ([]Switch, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Switch
	for _, dev := range devs {
		if dev.Type() == DeviceTypePlug || dev.Type() == DeviceTypeOutdoorPlug {
			out = append(out, NewSwitch(dev))
		}
	}
	return out, nil
}

// UpdateSwitch refreshes device_params and properties for sw.
func (c *Client) UpdateSwitch(ctx context.Context, sw Switch) (Switch, error) {
	params, err := c.GetUpdatedParams(ctx, sw.MAC)
	if err != nil {
		return sw, err
	}
	sw.DeviceParams = params

	props, err := c.GetPropertyList(ctx, sw.Device)
	if err != nil {
		return sw, err
	}
	for _, p := range props {
		val := strVal(p.Value)
		switch p.PID {
		case PropOn:
			sw.On = val == "1"
		case PropAvailable:
			sw.Available = val == "1"
		}
	}
	return sw, nil
}

// TurnOnSwitch turns a Wyze Plug on.
func (c *Client) TurnOnSwitch(ctx context.Context, sw Switch) error {
	return c.SetProperty(ctx, sw.Device, string(PropOn), "1")
}

// TurnOffSwitch turns a Wyze Plug off.
func (c *Client) TurnOffSwitch(ctx context.Context, sw Switch) error {
	return c.SetProperty(ctx, sw.Device, string(PropOn), "0")
}

// UpdateSwitchUsage fetches the last 25 hours of usage history for sw.
func (c *Client) UpdateSwitchUsage(ctx context.Context, sw Switch) (Switch, error) {
	now := c.auth.now()
	start := now.Add(-25 * time.Hour).UnixMilli()
	end := now.UnixMilli()
	hist, err := c.GetPlugHistory(ctx, sw.Device, start, end)
	if err != nil {
		return sw, err
	}
	sw.UsageHistory = hist
	return sw, nil
}

// SinglePressType configures whether a Wyze Wall Switch single press controls classic power or smart IoT mode.
type SinglePressType int

// SinglePressType values.
const (
	SinglePressClassic SinglePressType = 1
	SinglePressIoT     SinglePressType = 2
)

// WallSwitch represents a Wyze Wall Switch (LD_SS1).
type WallSwitch struct {
	Device
	SwitchPower     bool
	SwitchIoT       bool
	SinglePressType SinglePressType
}

// NewWallSwitch creates a WallSwitch from a base Device.
func NewWallSwitch(dev Device) WallSwitch {
	return WallSwitch{
		Device:          dev,
		SinglePressType: SinglePressClassic,
	}
}

// On reports the effective on/off state based on SinglePressType.
func (w WallSwitch) On() bool {
	if w.SinglePressType == SinglePressIoT {
		return w.SwitchIoT
	}
	return w.SwitchPower
}

// SetOn updates the effective on/off state fields locally.
func (w *WallSwitch) SetOn(state bool) {
	if w.SinglePressType == SinglePressIoT {
		w.SwitchIoT = state
	}
	w.SwitchPower = state
}

// GetWallSwitches returns all Wyze Wall Switches (LD_SS1) on the account.
func (c *Client) GetWallSwitches(ctx context.Context) ([]WallSwitch, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []WallSwitch
	for _, dev := range devs {
		if dev.Type() == DeviceTypeCommon && dev.ProductModel == "LD_SS1" {
			out = append(out, NewWallSwitch(dev))
		}
	}
	return out, nil
}

// UpdateWallSwitch refreshes IoT properties for a Wyze Wall Switch.
func (c *Client) UpdateWallSwitch(ctx context.Context, sw WallSwitch) (WallSwitch, error) {
	url := c.siriusURL + "//plugin/sirius/get_iot_prop"
	resp, err := c.GetIoTProp(ctx, url, sw.Device, "iot_state,switch-power,switch-iot,single_press_type")
	if err != nil {
		return sw, err
	}
	data, _ := resp["data"].(map[string]any)
	props, _ := data["props"].(map[string]any)
	for k, v := range props {
		switch WallSwitchProp(k) {
		case WallSwitchIoTState:
			sw.Available = strVal(v) == "connected"
		case WallSwitchPower:
			if b, ok := v.(bool); ok {
				sw.SwitchPower = b
			}
		case WallSwitchIoT:
			if b, ok := v.(bool); ok {
				sw.SwitchIoT = b
			}
		case WallSwitchSinglePressType:
			if n, ok := intVal(v); ok {
				sw.SinglePressType = SinglePressType(n)
			}
		}
	}
	return sw, nil
}

// TurnOnWallSwitch turns on a Wyze Wall Switch according to its SinglePressType.
func (c *Client) TurnOnWallSwitch(ctx context.Context, sw WallSwitch) error {
	if sw.SinglePressType == SinglePressIoT {
		return c.WallSwitchIoTOn(ctx, sw)
	}
	return c.WallSwitchPowerOn(ctx, sw)
}

// TurnOffWallSwitch turns off a Wyze Wall Switch according to its SinglePressType.
func (c *Client) TurnOffWallSwitch(ctx context.Context, sw WallSwitch) error {
	if sw.SinglePressType == SinglePressIoT {
		return c.WallSwitchIoTOff(ctx, sw)
	}
	return c.WallSwitchPowerOff(ctx, sw)
}

// WallSwitchPowerOn turns on classic relay power on a wall switch.
func (c *Client) WallSwitchPowerOn(ctx context.Context, sw WallSwitch) error {
	return c.setWallSwitchProp(ctx, sw.Device, WallSwitchPower, true)
}

// WallSwitchPowerOff turns off classic relay power on a wall switch.
func (c *Client) WallSwitchPowerOff(ctx context.Context, sw WallSwitch) error {
	return c.setWallSwitchProp(ctx, sw.Device, WallSwitchPower, false)
}

// WallSwitchIoTOn turns on smart IoT state on a wall switch.
func (c *Client) WallSwitchIoTOn(ctx context.Context, sw WallSwitch) error {
	return c.setWallSwitchProp(ctx, sw.Device, WallSwitchIoT, true)
}

// WallSwitchIoTOff turns off smart IoT state on a wall switch.
func (c *Client) WallSwitchIoTOff(ctx context.Context, sw WallSwitch) error {
	return c.setWallSwitchProp(ctx, sw.Device, WallSwitchIoT, false)
}

// SetWallSwitchSinglePressType changes the single-press mode of a wall switch.
func (c *Client) SetWallSwitchSinglePressType(ctx context.Context, sw WallSwitch, mode SinglePressType) error {
	return c.setWallSwitchProp(ctx, sw.Device, WallSwitchSinglePressType, int(mode))
}

func (c *Client) setWallSwitchProp(ctx context.Context, dev Device, prop WallSwitchProp, val any) error {
	url := c.siriusURL + "//plugin/sirius/set_iot_prop_by_topic"
	return c.SetIoTProp(ctx, url, dev, string(prop), val)
}
