package wyze

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"
)

const airQualityUpdateInterval = 20 * time.Minute

// FanMode represents supported Wyze Air Purifier fan modes.
type FanMode string

// FanMode values.
const (
	AirPurifierAuto  FanMode = "auto"
	AirPurifierSleep FanMode = "sleep"
	AirPurifierMin   FanMode = "min"
	AirPurifierMid   FanMode = "mid"
	AirPurifierMax   FanMode = "max"
	AirPurifierTurbo FanMode = "turbo"
)

// AirPurifier represents a Wyze Air Purifier (CO_AP1).
type AirPurifier struct {
	Device
	On                    bool
	FanMode               string
	AQI                   *int
	MaxHourlyAQI          *int
	MaxHourlyAQIStartTime int64
	MaxHourlyAQIEndTime   int64
	AirQualityUpdatedAt   time.Time
	AppVersion            string
	SN                    string
	WiFiMAC               string
}

// NewAirPurifier creates an AirPurifier from a base Device.
func NewAirPurifier(dev Device) AirPurifier {
	return AirPurifier{
		Device:  dev,
		FanMode: string(AirPurifierAuto),
	}
}

// GetAirPurifiers returns all Wyze Air Purifiers (CO_AP1) on the account.
func (c *Client) GetAirPurifiers(ctx context.Context) ([]AirPurifier, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []AirPurifier
	for _, dev := range devs {
		if dev.Type() == DeviceTypeCommon && dev.ProductModel == "CO_AP1" {
			out = append(out, NewAirPurifier(dev))
		}
	}
	return out, nil
}

// UpdateAirPurifier refreshes power, IoT properties, and (every 20 minutes) air quality metrics.
func (c *Client) UpdateAirPurifier(ctx context.Context, ap AirPurifier) (AirPurifier, error) {
	props, err := c.GetPropertyList(ctx, ap.Device)
	if err != nil {
		return ap, err
	}
	for _, p := range props {
		val := strVal(p.Value)
		switch p.PID {
		case PropOn:
			ap.On = val == "1"
		case PropAvailable:
			ap.Available = val == "1"
		}
	}

	iotResp, err := c.GetIoTProp(
		ctx,
		c.earthURL+"/plugin/earth/get_iot_prop",
		ap.Device,
		"iot_state,fan_mode,app_version,sn,wifi_mac",
	)
	if err != nil {
		return ap, err
	}
	data, _ := iotResp["data"].(map[string]any)
	iotProps, _ := data["props"].(map[string]any)
	for k, v := range iotProps {
		switch AirPurifierProp(k) {
		case AirPurifierIoTState:
			ap.Available = strVal(v) == "connected"
		case AirPurifierFanMode:
			ap.FanMode = strVal(v)
		case AirPurifierAppVersion:
			ap.AppVersion = strVal(v)
		case AirPurifierSN:
			ap.SN = strVal(v)
		case AirPurifierWiFiMAC:
			ap.WiFiMAC = strVal(v)
		}
	}

	if c.shouldUpdateAirQuality(ap) {
		updated, err := c.UpdateAirPurifierAirQuality(ctx, ap)
		if err != nil {
			if errors.Is(err, ErrUnknownAPI) {
				ap.AirQualityUpdatedAt = c.auth.now()
			} else {
				return ap, err
			}
		} else {
			ap = updated
		}
	}
	return ap, nil
}

// UpdateAirPurifierAirQuality fetches current AQI and current-hour max AQI for ap.
func (c *Client) UpdateAirPurifierAirQuality(ctx context.Context, ap AirPurifier) (AirPurifier, error) {
	resp, err := c.GetAirProp(ctx, c.earthURL+"/plugin/earth/get_air_prop", ap.Device, string(AirPurifierAQI))
	if err != nil {
		return ap, err
	}
	data, _ := resp["data"].(map[string]any)
	settings, _ := data["settings"].(map[string]any)
	ap.AQI = parseOptInt(settings[string(AirPurifierAQI)])

	lastTime := c.auth.now().Unix()
	beginTime := lastTime - (lastTime % 3600)
	histResp, err := c.QueryAirHistory(ctx, c.earthURL+"/plugin/earth/query_air_history", ap.Device, beginTime, lastTime)
	if err != nil {
		return ap, err
	}
	ap.MaxHourlyAQIStartTime = beginTime
	ap.MaxHourlyAQIEndTime = lastTime
	if histList, ok := histResp["data"].([]any); ok {
		ap.MaxHourlyAQI = extractMaxHourlyAQI(histList)
	} else {
		ap.MaxHourlyAQI = nil
	}
	ap.AirQualityUpdatedAt = c.auth.now()
	return ap, nil
}

func (c *Client) shouldUpdateAirQuality(ap AirPurifier) bool {
	if !ap.Available {
		return false
	}
	if ap.AirQualityUpdatedAt.IsZero() {
		return true
	}
	return c.auth.now().Sub(ap.AirQualityUpdatedAt) >= airQualityUpdateInterval
}

func extractMaxHourlyAQI(history []any) *int {
	for _, h := range slices.Backward(history) {
		sample, ok := h.(map[string]any)
		if !ok {
			continue
		}
		maxAQI := parseOptInt(sample["max_aqi"])
		avgAQI := parseOptInt(sample["avg"])
		if maxAQI != nil && (*maxAQI > 0 || (avgAQI != nil && *avgAQI >= 0)) {
			return maxAQI
		}
	}
	return nil
}

func parseOptInt(v any) *int {
	if v == nil {
		return nil
	}
	switch n := v.(type) {
	case int:
		out := n
		return &out
	case int64:
		out := int(n)
		return &out
	case float64:
		out := int(n)
		return &out
	case string:
		if parsed, err := strconv.Atoi(n); err == nil {
			return &parsed
		}
	}
	return nil
}

// TurnOnAirPurifier powers on a Wyze Air Purifier.
func (c *Client) TurnOnAirPurifier(ctx context.Context, ap AirPurifier) error {
	return c.SetProperty(ctx, ap.Device, string(PropOn), "1")
}

// TurnOffAirPurifier powers off a Wyze Air Purifier.
func (c *Client) TurnOffAirPurifier(ctx context.Context, ap AirPurifier) error {
	return c.SetProperty(ctx, ap.Device, string(PropOn), "0")
}

// SetAirPurifierFanMode sets the fan mode ("auto", "sleep", "min", "mid", "max", "turbo").
func (c *Client) SetAirPurifierFanMode(ctx context.Context, ap AirPurifier, mode string) error {
	return c.SetIoTProp(ctx, c.earthURL+"/plugin/earth/set_iot_prop_by_topic", ap.Device, string(AirPurifierFanMode), mode)
}
