package wyze

import "context"

// Sensor represents a Wyze Sense motion, contact, leak, or temp/humidity sensor.
type Sensor struct {
	Device
	Detected bool
}

var sensorStateKeys = map[DeviceType]string{
	DeviceTypeMotionSensor:  "motion_state",
	DeviceTypeContactSensor: "open_close_state",
	DeviceTypeLeakSensor:    "ws_detect_state",
}

// GetSensors returns all Wyze Sense sensors on the account.
func (c *Client) GetSensors(ctx context.Context) ([]Sensor, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Sensor
	for _, d := range devs {
		switch d.Type() {
		case DeviceTypeMotionSensor, DeviceTypeContactSensor, DeviceTypeLeakSensor, DeviceTypeTemperatureHumidity:
			out = append(out, Sensor{Device: d})
		}
	}
	return out, nil
}

// UpdateSensor refreshes s's device params and detected state.
func (c *Client) UpdateSensor(ctx context.Context, s Sensor) (Sensor, error) {
	params, err := c.GetUpdatedParams(ctx, s.MAC)
	if err != nil {
		return s, err
	}
	if params != nil {
		s.DeviceParams = params
	}
	if s.Type() == DeviceTypeTemperatureHumidity {
		return s, nil
	}
	if key, ok := sensorStateKeys[s.Type()]; ok {
		if raw, exists := s.DeviceParams[key]; exists {
			n, _ := intVal(raw)
			s.Detected = n == 1
			return s, nil
		}
	}
	resp, err := c.GetDeviceInfo(ctx, s.Device)
	if err != nil {
		return s, err
	}
	data, _ := resp["data"].(map[string]any)
	list, _ := data["property_list"].([]any)
	for _, raw := range list {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		pid := PropertyID(strVal(m["pid"]))
		val := strVal(m["value"])
		if pid == PropContactState || pid == PropMotionState {
			s.Detected = val == "1"
		}
	}
	return s, nil
}
