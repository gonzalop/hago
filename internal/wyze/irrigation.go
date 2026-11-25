package wyze

import (
	"context"
	"strings"
)

// Zone represents a single Wyze Sprinkler irrigation zone.
type Zone struct {
	ZoneNumber       int
	Name             string
	Enabled          bool
	ZoneID           string
	SmartDuration    int
	QuickrunDuration int
}

// ZoneFromMap constructs a Zone from a Wyze API zone object.
func ZoneFromMap(m map[string]any) Zone {
	z := Zone{
		ZoneNumber:       1,
		Name:             "Zone 1",
		Enabled:          true,
		ZoneID:           "zone_id",
		SmartDuration:    600,
		QuickrunDuration: 600,
	}
	if n, ok := intVal(m["zone_number"]); ok {
		z.ZoneNumber = n
	}
	if s := strVal(m["name"]); s != "" {
		z.Name = s
	}
	if b, ok := m["enabled"].(bool); ok {
		z.Enabled = b
	}
	if s := strVal(m["zone_id"]); s != "" {
		z.ZoneID = s
	}
	if n, ok := intVal(m["smart_duration"]); ok {
		z.SmartDuration = n
		z.QuickrunDuration = n
	}
	return z
}

// IrrigationRun describes an active sprinkler zone run.
type IrrigationRun struct {
	ZoneNumber   int
	ZoneName     string
	StartTS      *int64
	EndTS        *int64
	ScheduleName string
	ScheduleType string
}

// Irrigation represents a Wyze Sprinkler Controller (BS_WK1).
type Irrigation struct {
	Device
	RSSI  int
	IP    string
	SN    string
	SSID  string
	Zones []Zone
}

// NewIrrigation creates an Irrigation device from a base Device.
func NewIrrigation(dev Device) Irrigation {
	return Irrigation{
		Device: dev,
		IP:     "192.168.1.100",
		SN:     "SN123456789",
		SSID:   "ssid",
	}
}

// GetIrrigations returns all Wyze Sprinkler Controllers (BS_WK1) on the account.
func (c *Client) GetIrrigations(ctx context.Context) ([]Irrigation, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Irrigation
	for _, dev := range devs {
		if dev.Type() == DeviceTypeIrrigation && strings.Contains(dev.ProductModel, "BS_WK1") {
			out = append(out, NewIrrigation(dev))
		}
	}
	return out, nil
}

// UpdateIrrigation refreshes IoT properties and zones for a sprinkler controller.
func (c *Client) UpdateIrrigation(ctx context.Context, irr Irrigation) (Irrigation, error) {
	irr, err := c.UpdateIrrigationProps(ctx, irr)
	if err != nil {
		return irr, err
	}
	zoneResp, err := c.GetZoneByDevice(ctx, c.lockwoodURL+"/plugin/irrigation/zone", irr.Device)
	if err != nil {
		return irr, err
	}
	data, _ := zoneResp["data"].(map[string]any)
	rawZones, _ := data["zones"].([]any)
	zones := make([]Zone, 0, len(rawZones))
	for _, item := range rawZones {
		if m, ok := item.(map[string]any); ok {
			zones = append(zones, ZoneFromMap(m))
		}
	}
	irr.Zones = zones
	return irr, nil
}

// UpdateIrrigationProps refreshes only the IoT properties (RSSI, IP, SN, SSID, Available) for irr.
func (c *Client) UpdateIrrigationProps(ctx context.Context, irr Irrigation) (Irrigation, error) {
	keys := "zone_state,iot_state,iot_state_update_time,app_version,RSSI,wifi_mac,sn,device_model,ssid,IP"
	resp, err := c.GetIoTProp(ctx, c.lockwoodURL+"/plugin/irrigation/get_iot_prop", irr.Device, keys)
	if err != nil {
		return irr, err
	}
	data, _ := resp["data"].(map[string]any)
	props, _ := data["props"].(map[string]any)
	if n, ok := intVal(props["RSSI"]); ok {
		irr.RSSI = n
	} else {
		irr.RSSI = -65
	}
	if s := strVal(props["IP"]); s != "" {
		irr.IP = s
	}
	if s := strVal(props["sn"]); s != "" {
		irr.SN = s
	}
	if s := strVal(props["ssid"]); s != "" {
		irr.SSID = s
	}
	irr.Available = strVal(props[string(IrrigationIoTState)]) == "connected"
	return irr, nil
}

// StartIrrigationZone starts a quickrun for zoneNumber lasting durationSec seconds.
func (c *Client) StartIrrigationZone(ctx context.Context, irr Irrigation, zoneNumber, durationSec int) (map[string]any, error) {
	return c.StartZone(ctx, c.lockwoodURL+"/plugin/irrigation/quickrun", irr.Device, zoneNumber, durationSec)
}

// StopIrrigationSchedule stops any currently running irrigation schedule on irr.
func (c *Client) StopIrrigationSchedule(ctx context.Context, irr Irrigation) (map[string]any, error) {
	return c.StopRunningSchedule(ctx, c.lockwoodURL+"/plugin/irrigation/runningschedule", irr.Device, "STOP")
}

// GetIrrigationCurrentRun returns the active zone run if a schedule is currently watering.
func (c *Client) GetIrrigationCurrentRun(ctx context.Context, irr Irrigation) (*IrrigationRun, error) {
	resp, err := c.GetScheduleRuns(ctx, c.lockwoodURL+"/plugin/irrigation/schedule_runs", irr.Device, 2)
	if err != nil {
		return nil, err
	}
	nowTS := c.auth.now().Unix()
	return parseCurrentRun(resp, nowTS), nil
}

func parseCurrentRun(resp map[string]any, nowTS int64) *IrrigationRun {
	data, _ := resp["data"].(map[string]any)
	schedules, _ := data["schedules"].([]any)
	for _, item := range schedules {
		sched, ok := item.(map[string]any)
		if !ok || strVal(sched["schedule_state"]) != "running" {
			continue
		}
		zoneRuns, _ := sched["zone_runs"].([]any)
		if len(zoneRuns) == 0 {
			return nil
		}
		var current map[string]any
		for _, zr := range zoneRuns {
			m, ok := zr.(map[string]any)
			if !ok {
				continue
			}
			start := parseOptInt64(m["start_ts"])
			end := parseOptInt64(m["end_ts"])
			if start != nil && *start <= nowTS && (end == nil || nowTS < *end) {
				current = m
				break
			}
		}
		if current == nil && len(zoneRuns) == 1 {
			if only, ok := zoneRuns[0].(map[string]any); ok {
				if parseOptInt64(only["start_ts"]) == nil && parseOptInt64(only["end_ts"]) == nil {
					current = only
				}
			}
		}
		if current == nil {
			return nil
		}
		zoneNum, ok := intVal(current["zone_number"])
		if !ok {
			return nil
		}
		schedType := strVal(current["schedule_type"])
		if schedType == "" {
			schedType = strVal(sched["schedule_type"])
		}
		return &IrrigationRun{
			ZoneNumber:   zoneNum,
			ZoneName:     strVal(current["zone_name"]),
			StartTS:      parseOptInt64(current["start_ts"]),
			EndTS:        parseOptInt64(current["end_ts"]),
			ScheduleName: strVal(sched["schedule_name"]),
			ScheduleType: schedType,
		}
	}
	return nil
}

func parseOptInt64(v any) *int64 {
	if p := parseOptInt(v); p != nil {
		n := int64(*p)
		return &n
	}
	return nil
}
