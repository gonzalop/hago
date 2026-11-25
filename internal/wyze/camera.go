package wyze

import (
	"context"
	"fmt"
	"time"
)

// IsDeviceMgmtCamera reports whether productModel uses the newer Wyze device-management API.
func IsDeviceMgmtCamera(productModel string) bool {
	switch productModel {
	case "LD_CFP", "AN_RSCW", "GW_GC1", "HL_PAN4":
		return true
	default:
		return false
	}
}

// Camera represents a Wyze Camera or Doorbell.
type Camera struct {
	Device
	LastEvent   *Event
	LastEventTS int64
	On          bool
	Siren       bool
	Floodlight  bool
	Garage      bool
	Notify      bool
	Motion      bool
}

// NewCamera creates a Camera from a base Device with wyzeapy defaults.
func NewCamera(dev Device) Camera {
	return Camera{
		Device:      dev,
		LastEventTS: time.Now().UnixMilli(),
		On:          true,
	}
}

// GetCameras returns all Wyze cameras on the account.
func (c *Client) GetCameras(ctx context.Context) ([]Camera, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Camera
	for _, dev := range devs {
		if dev.Type() == DeviceTypeCamera {
			out = append(out, NewCamera(dev))
		}
	}
	return out, nil
}

// GetCameraEvents fetches the latest count events across all cameras.
func (c *Client) GetCameraEvents(ctx context.Context, count int) ([]Event, error) {
	resp, err := c.GetEventList(ctx, count)
	if err != nil {
		return nil, err
	}
	data, _ := resp["data"].(map[string]any)
	rawList, _ := data["event_list"].([]any)
	events := make([]Event, 0, len(rawList))
	for _, item := range rawList {
		if m, ok := item.(map[string]any); ok {
			events = append(events, EventFromMap(m))
		}
	}
	return events, nil
}

// UpdateCamera refreshes device_params, latest event, and camera state.
// If latestEvents is nil, GetCameraEvents(ctx, 10) is called automatically.
func (c *Client) UpdateCamera(ctx context.Context, cam Camera, latestEvents []Event) (Camera, error) {
	params, err := c.GetUpdatedParams(ctx, cam.MAC)
	if err != nil {
		return cam, err
	}
	cam.DeviceParams = params

	if latestEvents == nil {
		latestEvents, err = c.GetCameraEvents(ctx, 10)
		if err != nil {
			return cam, err
		}
	}
	if ev := ReturnEventForDevice(cam.Device, latestEvents); ev != nil {
		cam.LastEvent = ev
		cam.LastEventTS = ev.EventTS
	}

	if IsDeviceMgmtCamera(cam.ProductModel) {
		resp, err := c.GetIoTPropDeviceMgmt(ctx, cam.Device)
		if err != nil {
			return cam, err
		}
		data, _ := resp["data"].(map[string]any)
		caps, _ := data["capabilities"].([]any)
		for _, item := range caps {
			cat, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := strVal(cat["name"])
			props, _ := cat["properties"].(map[string]any)
			switch name {
			case "camera":
				if b, ok := props["motion-detect-recording"].(bool); ok {
					cam.Motion = b
				}
			case "floodlight", "spotlight":
				if b, ok := props["on"].(bool); ok {
					cam.Floodlight = b
				}
			case "siren":
				if b, ok := props["state"].(bool); ok {
					cam.Siren = b
				}
			case "iot-device":
				if b, ok := props["push-switch"].(bool); ok {
					cam.Notify = b
				}
				if b, ok := props["iot-power"].(bool); ok {
					cam.On = b
				}
				if b, ok := props["iot-state"].(bool); ok {
					cam.Available = b
				}
			}
		}
		return cam, nil
	}

	props, err := c.GetPropertyList(ctx, cam.Device)
	if err != nil {
		return cam, err
	}
	for _, p := range props {
		val := strVal(p.Value)
		switch p.PID {
		case PropAvailable:
			cam.Available = val == "1"
		case PropOn:
			cam.On = val == "1"
		case PropCameraSiren:
			cam.Siren = val == "1"
		case PropAccessory:
			cam.Floodlight = val == "1"
			if strVal(cam.DeviceParams["dongle_product_model"]) == "HL_CGDC" {
				cam.Garage = val == "1"
			}
		case PropNotification:
			cam.Notify = val == "1"
		case PropMotionDetection:
			cam.Motion = val == "1"
		}
	}
	return cam, nil
}

// TurnOnCamera powers on a camera.
func (c *Client) TurnOnCamera(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.RunActionDeviceMgmt(ctx, cam.Device, "power", "wakeup")
	}
	return c.RunAction(ctx, cam.Device, "power_on")
}

// TurnOffCamera powers off a camera.
func (c *Client) TurnOffCamera(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.RunActionDeviceMgmt(ctx, cam.Device, "power", "sleep")
	}
	return c.RunAction(ctx, cam.Device, "power_off")
}

// CameraSirenOn triggers the camera siren.
func (c *Client) CameraSirenOn(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.RunActionDeviceMgmt(ctx, cam.Device, "siren", "siren-on")
	}
	return c.RunAction(ctx, cam.Device, "siren_on")
}

// CameraSirenOff stops the camera siren.
func (c *Client) CameraSirenOff(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.RunActionDeviceMgmt(ctx, cam.Device, "siren", "siren-off")
	}
	return c.RunAction(ctx, cam.Device, "siren_off")
}

// CameraFloodlightOn turns on a camera floodlight, spotlight, lamp socket, or bulb cam light.
func (c *Client) CameraFloodlightOn(ctx context.Context, cam Camera) error {
	switch {
	case cam.ProductModel == "AN_RSCW" || cam.ProductModel == "HL_PAN4":
		return c.RunActionDeviceMgmt(ctx, cam.Device, "spotlight", "1")
	case IsDeviceMgmtCamera(cam.ProductModel):
		return c.RunActionDeviceMgmt(ctx, cam.Device, "floodlight", "1")
	case cam.ProductModel == "HL_BC":
		return c.RunAction(ctx, cam.Device, "floodlight_on")
	default:
		return c.SetProperty(ctx, cam.Device, string(PropAccessory), "1")
	}
}

// CameraFloodlightOff turns off a camera floodlight, spotlight, lamp socket, or bulb cam light.
func (c *Client) CameraFloodlightOff(ctx context.Context, cam Camera) error {
	switch {
	case cam.ProductModel == "AN_RSCW" || cam.ProductModel == "HL_PAN4":
		return c.RunActionDeviceMgmt(ctx, cam.Device, "spotlight", "0")
	case IsDeviceMgmtCamera(cam.ProductModel):
		return c.RunActionDeviceMgmt(ctx, cam.Device, "floodlight", "0")
	case cam.ProductModel == "HL_BC":
		return c.RunAction(ctx, cam.Device, "floodlight_off")
	default:
		return c.SetProperty(ctx, cam.Device, string(PropAccessory), "2")
	}
}

// CameraGarageDoorTrigger triggers the Wyze Garage Door Controller attached to cam.
func (c *Client) CameraGarageDoorTrigger(ctx context.Context, cam Camera) error {
	return c.RunAction(ctx, cam.Device, "garage_door_trigger")
}

// CameraNotificationsOn enables push notifications for cam.
func (c *Client) CameraNotificationsOn(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.SetToggle(ctx, cam.Device, ToggleNotification, "1")
	}
	return c.SetProperty(ctx, cam.Device, string(PropNotification), "1")
}

// CameraNotificationsOff disables push notifications for cam.
func (c *Client) CameraNotificationsOff(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.SetToggle(ctx, cam.Device, ToggleNotification, "0")
	}
	return c.SetProperty(ctx, cam.Device, string(PropNotification), "0")
}

// CameraMotionDetectionOn enables motion detection recording for cam.
func (c *Client) CameraMotionDetectionOn(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.SetToggle(ctx, cam.Device, ToggleEventRecording, "1")
	}
	if cam.ProductModel == "WVOD1" || cam.ProductModel == "HL_WCO2" {
		return c.SetPropertyList(ctx, cam.Device, []PIDPair{CreatePIDPair(PropWCOMotionDetection, "1")})
	}
	if err := c.SetProperty(ctx, cam.Device, string(PropMotionDetection), "1"); err != nil {
		return err
	}
	return c.SetProperty(ctx, cam.Device, string(PropMotionDetectionToggle), "1")
}

// CameraMotionDetectionOff disables motion detection recording for cam.
func (c *Client) CameraMotionDetectionOff(ctx context.Context, cam Camera) error {
	if IsDeviceMgmtCamera(cam.ProductModel) {
		return c.SetToggle(ctx, cam.Device, ToggleEventRecording, "0")
	}
	if cam.ProductModel == "WVOD1" || cam.ProductModel == "HL_WCO2" {
		return c.SetPropertyList(ctx, cam.Device, []PIDPair{CreatePIDPair(PropWCOMotionDetection, "0")})
	}
	if err := c.SetProperty(ctx, cam.Device, string(PropMotionDetection), "0"); err != nil {
		return err
	}
	return c.SetProperty(ctx, cam.Device, string(PropMotionDetectionToggle), "0")
}

// GetCameraStreamInfo returns WebRTC stream parameters for cam after verifying it is online and powered on.
func (c *Client) GetCameraStreamInfo(ctx context.Context, cam Camera) (map[string]any, error) {
	resp, err := c.GetCameraStream(ctx, cam.Device)
	if err != nil {
		return nil, err
	}
	if strVal(resp["code"]) == CodeDeviceOffline {
		return nil, fmt.Errorf("%w: camera is offline according to get_stream_info response", ErrUnknownAPI)
	}
	dataList, ok := resp["data"].([]any)
	if !ok || len(dataList) != 1 {
		return nil, fmt.Errorf("%w: unexpected response from get_stream_info", ErrUnknownAPI)
	}
	entry, ok := dataList[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: unexpected response from get_stream_info", ErrUnknownAPI)
	}
	props, ok := entry["property"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: unexpected response from get_stream_info", ErrUnknownAPI)
	}
	if state, ok := intVal(props["iot-device::iot-state"]); !ok || state != 1 {
		return nil, fmt.Errorf("%w: camera is offline according to get_stream_info response", ErrUnknownAPI)
	}
	if rawPower, exists := props["iot-device::iot-power"]; exists {
		if power, ok := intVal(rawPower); !ok || power != 1 {
			return nil, fmt.Errorf("%w: camera is off according to get_stream_info response", ErrUnknownAPI)
		}
	}
	params, _ := entry["params"].(map[string]any)
	return params, nil
}
