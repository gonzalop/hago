package wyze

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// Bulb represents a Wyze bulb, mesh bulb, or lightstrip.
type Bulb struct {
	Device
	IP            string
	ENR           string
	On            bool
	Brightness    int
	ColorTemp     int
	Color         string
	ColorMode     string
	SunMatch      bool
	Effects       string
	MusicMode     bool
	CloudFallback bool
}

// NewBulb creates a Bulb from a base Device with wyzeapy default property values.
func NewBulb(dev Device) Bulb {
	b := Bulb{
		Device:    dev,
		IP:        strVal(dev.DeviceParams["ip"]),
		ENR:       strVal(dev.Raw["enr"]),
		ColorTemp: 1800,
	}
	if dev.Type() == DeviceTypeMeshLight || dev.Type() == DeviceTypeLightStrip {
		b.Color = "000000"
	}
	return b
}

// GetBulbs returns all Wyze bulbs, mesh bulbs, and lightstrips on the account.
func (c *Client) GetBulbs(ctx context.Context) ([]Bulb, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Bulb
	for _, dev := range devs {
		switch dev.Type() {
		case DeviceTypeLight, DeviceTypeMeshLight, DeviceTypeLightStrip:
			out = append(out, NewBulb(dev))
		}
	}
	return out, nil
}

// UpdateBulb fetches the latest device_params and property list for b.
func (c *Client) UpdateBulb(ctx context.Context, b Bulb) (Bulb, error) {
	params, err := c.GetUpdatedParams(ctx, b.MAC)
	if err != nil {
		return b, err
	}
	b.DeviceParams = params
	if ip := strVal(params["ip"]); ip != "" {
		b.IP = ip
	}

	props, err := c.GetPropertyList(ctx, b.Device)
	if err != nil {
		return b, err
	}
	dt := b.Type()
	for _, p := range props {
		val := strVal(p.Value)
		switch p.PID {
		case PropBrightness:
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				b.Brightness = int(f)
			}
		case PropColorTemp:
			if n, err := strconv.Atoi(val); err == nil {
				b.ColorTemp = n
			} else {
				b.ColorTemp = 2700
			}
		case PropOn:
			b.On = val == "1"
		case PropAvailable:
			b.Available = val == "1"
		case PropColor:
			if dt == DeviceTypeLightStrip || dt == DeviceTypeMeshLight {
				b.Color = val
			}
		case PropColorMode:
			b.ColorMode = val
		case PropSunMatch:
			b.SunMatch = val == "1"
		case PropLightstripEffects:
			b.Effects = val
		case PropLightstripMusicMode:
			b.MusicMode = val == "1"
		}
	}
	return b, nil
}

// UsesLocalBulbControl reports whether commands for b currently go over LAN HTTP (:88).
func (c *Client) UsesLocalBulbControl(b Bulb) bool {
	if b.Type() != DeviceTypeMeshLight && b.Type() != DeviceTypeLightStrip {
		return false
	}
	return c.useLocalBulb(b)
}

func (c *Client) useLocalBulb(b Bulb) bool {
	if b.IP == "" || b.ENR == "" || b.CloudFallback {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.localBulbControl && !c.bulbCloudFallback[b.MAC]
}

func (c *Client) localBulbCommand(ctx context.Context, b Bulb, plist []PIDPair) error {
	characteristics := map[string]any{
		"mac":   strings.ToUpper(b.MAC),
		"index": "1",
		"ts":    strconv.FormatInt(c.auth.nowMillis(), 10),
		"plist": plist,
	}
	charJSON, err := json.Marshal(characteristics)
	if err != nil {
		return err
	}
	enc, err := Encrypt(b.ENR, string(charJSON))
	if err != nil {
		return err
	}
	payload := map[string]any{
		"request":         "set_status",
		"isSendQueue":     0,
		"characteristics": enc,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	body := strings.ReplaceAll(string(raw), `\\`, `\`)

	c.mu.Lock()
	urlFn := c.localBulbURL
	httpClient := c.localHTTPClient
	c.mu.Unlock()

	var target string
	if urlFn != nil {
		target = urlFn(b.IP)
	} else {
		target = fmt.Sprintf("http://%s:88/device_request", b.IP)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewBufferString(body))
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		// Mirror wyzeapy: fall back to cloud and remember fallback for this bulb.
		c.mu.Lock()
		c.bulbCloudFallback[b.MAC] = true
		c.mu.Unlock()
		return c.RunActionList(ctx, b.Device, plist)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return nil
}

// TurnOnBulb powers on a bulb with optional extra property pairs (brightness, color_temp, color, etc.).
func (c *Client) TurnOnBulb(ctx context.Context, b Bulb, options ...PIDPair) error {
	plist := make([]PIDPair, 0, 1+len(options))
	plist = append(plist, CreatePIDPair(PropOn, "1"))
	plist = append(plist, options...)

	switch b.Type() {
	case DeviceTypeLight:
		// Power (P3) is only honored via the bulk device_list endpoint on current firmware.
		return c.SetDeviceListPropertyList(ctx, b.Device, plist)
	case DeviceTypeMeshLight:
		if c.useLocalBulb(b) {
			return c.localBulbCommand(ctx, b, plist)
		}
		// Sun match for mesh bulbs needs to be set via SetPropertyList.
		rest := make([]PIDPair, 0, len(plist))
		for _, item := range plist {
			if item.PID == string(PropSunMatch) {
				if err := c.SetPropertyList(ctx, b.Device, []PIDPair{item}); err != nil {
					return err
				}
				continue
			}
			rest = append(rest, item)
		}
		return c.RunActionList(ctx, b.Device, rest)
	case DeviceTypeLightStrip:
		if c.useLocalBulb(b) {
			return c.localBulbCommand(ctx, b, plist)
		}
		return c.RunActionList(ctx, b.Device, plist)
	}
	return nil
}

// TurnOffBulb powers off a bulb.
func (c *Client) TurnOffBulb(ctx context.Context, b Bulb) error {
	plist := []PIDPair{CreatePIDPair(PropOn, "0")}
	switch b.Type() {
	case DeviceTypeLight:
		return c.SetDeviceListPropertyList(ctx, b.Device, plist)
	case DeviceTypeMeshLight, DeviceTypeLightStrip:
		if c.useLocalBulb(b) {
			return c.localBulbCommand(ctx, b, plist)
		}
		return c.RunActionList(ctx, b.Device, plist)
	}
	return nil
}

// SetBulbColorTemp sets a bulb's color temperature in Kelvin.
func (c *Client) SetBulbColorTemp(ctx context.Context, b Bulb, colorTemp int) error {
	plist := []PIDPair{CreatePIDPair(PropColorTemp, strconv.Itoa(colorTemp))}
	switch b.Type() {
	case DeviceTypeLight:
		return c.SetPropertyList(ctx, b.Device, plist)
	case DeviceTypeMeshLight, DeviceTypeLightStrip:
		if c.useLocalBulb(b) {
			return c.localBulbCommand(ctx, b, plist)
		}
		return c.RunActionList(ctx, b.Device, plist)
	}
	return nil
}

// SetBulbColor sets a mesh bulb or lightstrip RGB hex color (e.g. "ff00aa").
func (c *Client) SetBulbColor(ctx context.Context, b Bulb, hexColor string) error {
	plist := []PIDPair{CreatePIDPair(PropColor, hexColor)}
	switch b.Type() {
	case DeviceTypeMeshLight, DeviceTypeLightStrip:
		if c.useLocalBulb(b) {
			return c.localBulbCommand(ctx, b, plist)
		}
		return c.RunActionList(ctx, b.Device, plist)
	}
	return nil
}

// SetBulbBrightness sets a bulb's brightness (0-100).
func (c *Client) SetBulbBrightness(ctx context.Context, b Bulb, brightness int) error {
	plist := []PIDPair{CreatePIDPair(PropBrightness, strconv.Itoa(brightness))}
	switch b.Type() {
	case DeviceTypeLight:
		return c.SetPropertyList(ctx, b.Device, plist)
	case DeviceTypeMeshLight, DeviceTypeLightStrip:
		if c.useLocalBulb(b) {
			return c.localBulbCommand(ctx, b, plist)
		}
		return c.RunActionList(ctx, b.Device, plist)
	}
	return nil
}

// SetBulbMusicMode toggles music mode on a lightstrip.
func (c *Client) SetBulbMusicMode(ctx context.Context, b Bulb, on bool) error {
	val := "0"
	if on {
		val = "1"
	}
	return c.RunActionList(ctx, b.Device, []PIDPair{CreatePIDPair(PropLightstripMusicMode, val)})
}
