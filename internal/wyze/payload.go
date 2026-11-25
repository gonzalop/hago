package wyze

import (
	"fmt"
	"maps"
	"strconv"
)

// FordCreatePayload augments a lock API payload with auth, timestamp, and signature.
func FordCreatePayload(accessToken string, base map[string]string, urlPath, requestMethod string, nowMillis int64) map[string]string {
	payload := make(map[string]string, len(base)+4)
	maps.Copy(payload, base)
	payload["access_token"] = accessToken
	payload["key"] = FordAppKey
	payload["timestamp"] = strconv.FormatInt(nowMillis, 10)
	payload["sign"] = FordCreateSignature(urlPath, requestMethod, payload)
	return payload
}

// OliveCreateGetPayload builds a GET query payload for Olive IoT property retrieval.
func OliveCreateGetPayload(deviceMAC, keys string, nowMillis int64) map[string]any {
	return map[string]any{
		"keys":  keys,
		"did":   deviceMAC,
		"nonce": nowMillis,
	}
}

// OliveCreateGetAirPropPayload builds a GET payload for air purifier properties.
func OliveCreateGetAirPropPayload(deviceMAC, deviceModel, propNames string, nowMillis int64) map[string]any {
	return map[string]any{
		"deviceId":    deviceMAC,
		"deviceModel": deviceModel,
		"propNames":   propNames,
		"nonce":       nowMillis,
	}
}

// OliveCreateQueryAirHistoryPayload builds a GET payload for air purifier history.
func OliveCreateQueryAirHistoryPayload(deviceMAC string, beginTime, lastTime int64) map[string]string {
	return map[string]string{
		"device_id":  deviceMAC,
		"begin_time": strconv.FormatInt(beginTime, 10),
		"last_time":  strconv.FormatInt(lastTime, 10),
	}
}

// OliveCreateGetPayloadIrrigation builds a base GET payload for sprinkler endpoints.
func OliveCreateGetPayloadIrrigation(deviceMAC string, nowMillis int64) map[string]string {
	return map[string]string{
		"device_id": deviceMAC,
		"nonce":     strconv.FormatInt(nowMillis, 10),
	}
}

// OliveCreateGetPayloadIrrigationDeviceInfo builds a sprinkler device-info GET payload.
func OliveCreateGetPayloadIrrigationDeviceInfo(deviceMAC, keys string, nowMillis int64) map[string]string {
	p := OliveCreateGetPayloadIrrigation(deviceMAC, nowMillis)
	p["keys"] = keys
	return p
}

// OliveCreatePostPayloadIrrigationStop builds a POST payload to stop sprinkler runs.
func OliveCreatePostPayloadIrrigationStop(deviceMAC, action string, nowMillis int64) map[string]any {
	return map[string]any{
		"device_id": deviceMAC,
		"nonce":     strconv.FormatInt(nowMillis, 10),
		"action":    action,
	}
}

// OliveCreatePostPayloadIrrigationQuickrun builds a POST payload to start a sprinkler zone.
func OliveCreatePostPayloadIrrigationQuickrun(deviceMAC string, zoneNumber, duration int, nowMillis int64) map[string]any {
	return map[string]any{
		"device_id": deviceMAC,
		"nonce":     strconv.FormatInt(nowMillis, 10),
		"zone_runs": []map[string]any{
			{"zone_number": zoneNumber, "duration": duration},
		},
	}
}

// OliveCreateGetPayloadIrrigationScheduleRuns builds a GET payload for sprinkler schedule runs.
func OliveCreateGetPayloadIrrigationScheduleRuns(deviceMAC string, nowMillis int64) map[string]any {
	return map[string]any{
		"device_id": deviceMAC,
		"nonce":     strconv.FormatInt(nowMillis, 10),
	}
}

// OliveCreatePostPayload builds a POST payload for setting a single Olive IoT property.
func OliveCreatePostPayload(deviceMAC, deviceModel, propKey string, value any, nowMillis int64) map[string]any {
	return map[string]any{
		"did":           deviceMAC,
		"model":         deviceModel,
		"props":         map[string]any{propKey: value},
		"is_sub_device": 0,
		"nonce":         strconv.FormatInt(nowMillis, 10),
	}
}

// OliveCreateHMSPayload builds a payload to retrieve HMS group data.
func OliveCreateHMSPayload(nowMillis int64) map[string]string {
	return map[string]string{
		"group_id": "hms",
		"nonce":    strconv.FormatInt(nowMillis, 10),
	}
}

// OliveCreateUserInfoPayload builds a payload to retrieve Olive user info.
func OliveCreateUserInfoPayload(nowMillis int64) map[string]string {
	return map[string]string{
		"nonce": strconv.FormatInt(nowMillis, 10),
	}
}

// OliveCreateHMSGetPayload builds a payload to get HMS state for hmsID.
func OliveCreateHMSGetPayload(hmsID string, nowMillis int64) map[string]string {
	return map[string]string{
		"hms_id": hmsID,
		"nonce":  strconv.FormatInt(nowMillis, 10),
	}
}

// OliveCreateHMSPatchPayload builds a query payload for patching HMS settings.
func OliveCreateHMSPatchPayload(hmsID string) map[string]string {
	return map[string]string{
		"hms_id": hmsID,
	}
}

// DeviceMgmtCreateCapabilitiesPayload builds a capability entry for device-management actions.
func DeviceMgmtCreateCapabilitiesPayload(actionType, value string) (map[string]any, error) {
	switch actionType {
	case "floodlight":
		return map[string]any{
			"iid":        4,
			"name":       "floodlight",
			"properties": []map[string]any{{"prop": "on", "value": value}},
		}, nil
	case "spotlight":
		return map[string]any{
			"iid":        5,
			"name":       "spotlight",
			"properties": []map[string]any{{"prop": "on", "value": value}},
		}, nil
	case "power":
		return map[string]any{
			"functions": []map[string]any{{"in": map[string]any{"wakeup-live-view": "1"}, "name": value}},
			"iid":       1,
			"name":      "iot-device",
		}, nil
	case "siren":
		return map[string]any{
			"functions": []map[string]any{{"in": map[string]any{}, "name": value}},
			"name":      "siren",
		}, nil
	default:
		return nil, fmt.Errorf("%w: no action of type (%s) has been implemented", ErrNotImplemented, actionType)
	}
}

// DeviceMgmtGetIoTPropsList returns the IoT capability/property list for device-management cameras.
func DeviceMgmtGetIoTPropsList(model string) ([]map[string]any, error) {
	switch model {
	case "LD_CFP": // Floodlight Pro
		return []map[string]any{
			{
				"iid":  2,
				"name": "camera",
				"properties": []string{
					"motion-detect", "resolution", "bit-rate", "live-stream-mode",
					"recording-mode", "frame-rate", "night-shot", "night-shot-state",
					"rotate-angle", "time-watermark", "logo-watermark",
					"recording-trigger-source", "recording-content-type", "motion-push",
					"speaker", "microphone", "unusual-sound-push", "flip",
					"motion-detect-recording", "cool-down-interval", "infrared-mode",
					"sound-collection-on", "live-stream-protocol", "ai-push",
					"voice-template", "motion-category",
				},
			},
			{
				"iid":  3,
				"name": "device-info",
				"properties": []string{
					"device-id", "device-model", "firmware-ver", "mac", "timezone",
					"lat", "ip", "lon", "hardware-ver", "public-ip",
				},
			},
			{
				"iid":        1,
				"name":       "iot-device",
				"properties": []string{"iot-state", "iot-power", "push-switch"},
			},
			{
				"iid":        9,
				"name":       "camera-ai",
				"properties": []string{"smart-detection-type", "on"},
			},
			{
				"iid":  4,
				"name": "floodlight",
				"properties": []string{
					"on", "enabled", "mode", "trigger-source", "brightness",
					"light-on-duration", "voice-template", "motion-warning-switch",
					"motion-activate-light-switch", "motion-activate-light-schedule",
					"motion-activate-brightness", "ambient-light-switch",
					"ambient-light-schedule", "ambient-light-brightness", "motion-tag",
					"light-model", "flash-with-siren",
				},
			},
			{
				"iid":        11,
				"name":       "indicator-light",
				"properties": []string{"on", "mode", "brightness", "color", "color-temperature"},
			},
			{
				"iid":  8,
				"name": "memory-card-management",
				"properties": []string{
					"storage-used-space", "storage-total-space", "storage-status",
					"sd-card-playback-enabled",
				},
			},
			{
				"iid":  6,
				"name": "motion-detection",
				"properties": []string{
					"sensitivity-motion", "on", "motion-zone",
					"motion-zone-selected-block", "motion-zone-block-size",
					"motion-tag", "edge-detection-type", "motion-warning-switch",
					"motion-warning-tone", "motion-warning-interval",
					"motion-warning-schedule", "motion-warning-sound",
					"motion-warning-trigger-setting",
				},
			},
			{"iid": 7, "name": "siren", "properties": []string{"state"}},
			{
				"iid":        5,
				"name":       "wifi",
				"properties": []string{"on", "signal-strength", "wifi-ssid", "wifi-encrypted-password"},
			},
		}, nil

	case "AN_RSCW": // Battery Cam Pro
		return []map[string]any{
			{
				"iid":  2,
				"name": "camera",
				"properties": []string{
					"motion-detect", "resolution", "bit-rate", "live-stream-mode",
					"recording-mode", "frame-rate", "night-shot", "night-shot-state",
					"time-watermark", "logo-watermark", "cool-down-interval",
					"recording-content-type", "video-length-limit", "motion-push",
					"speaker", "unusual-sound-push", "microphone", "infrared-mode",
					"motion-detect-recording", "live-stream-protocol",
					"recording-resolution", "recording-start-time",
					"recording-schedule-duration", "voice-template", "rotate-angle",
					"sound-collection-on", "ai-push",
				},
			},
			{
				"iid":  3,
				"name": "device-info",
				"properties": []string{
					"device-id", "device-model", "firmware-ver", "mac", "timezone",
					"lat", "ip", "lon", "company-code", "device-setting-channel",
					"network-connection-mode", "hardware-ver", "public-ip",
				},
			},
			{
				"iid":        1,
				"name":       "iot-device",
				"properties": []string{"iot-state", "iot-power", "push-switch", "mqtt-check"},
			},
			{
				"iid":        7,
				"name":       "battery",
				"properties": []string{"battery-level", "low-battery-push", "power-source", "charging-status", "power-saving"},
			},
			{"iid": 12, "name": "camera-ai", "properties": []string{"smart-detection-type", "on"}},
			{"iid": 8, "name": "indicator-light", "properties": []string{"on", "mode"}},
			{
				"iid":  6,
				"name": "memory-card-management",
				"properties": []string{
					"storage-used-space", "storage-total-space", "storage-status",
					"sd-card-playback-enabled",
				},
			},
			{
				"iid":  11,
				"name": "motion-detection",
				"properties": []string{
					"sensitivity-motion", "on", "area-length", "motion-zone",
					"motion-zone-block-size", "motion-zone-selected-block",
					"edge-detection-type", "motion-tag",
				},
			},
			{"iid": 4, "name": "siren", "properties": []string{"state", "siren-on-ts"}},
			{"iid": 14, "name": "solar-panel", "properties": []string{"enabled", "on"}},
			{
				"iid":  5,
				"name": "spotlight",
				"properties": []string{
					"on", "enabled", "brightness", "motion-activate-light-switch",
					"sunset-to-sunrise", "motion-activate-light-schedule", "trigger-source",
				},
			},
			{
				"iid":        9,
				"name":       "wifi",
				"properties": []string{"on", "signal-strength", "wifi-ssid", "wifi-encrypted-password"},
			},
		}, nil

	case "GW_GC1": // Wyze Cam OG
		return []map[string]any{
			{
				"iid":  2,
				"name": "camera",
				"properties": []string{
					"motion-detect", "resolution", "bit-rate", "live-stream-mode",
					"recording-mode", "frame-rate", "night-shot", "night-shot-state",
					"time-watermark", "logo-watermark", "cool-down-interval",
					"recording-content-type", "video-length-limit", "motion-push",
					"speaker", "unusual-sound-push", "microphone", "infrared-mode",
					"motion-detect-recording", "live-stream-protocol",
					"recording-resolution", "recording-start-time",
					"recording-schedule-duration", "voice-template", "rotate-angle",
					"sound-collection-on", "ai-push",
				},
			},
			{
				"iid":  3,
				"name": "device-info",
				"properties": []string{
					"device-id", "device-model", "firmware-ver", "mac", "timezone",
					"lat", "ip", "lon", "company-code", "device-setting-channel",
					"network-connection-mode", "hardware-ver", "public-ip",
				},
			},
			{
				"iid":        1,
				"name":       "iot-device",
				"properties": []string{"iot-state", "iot-power", "push-switch", "mqtt-check"},
			},
			{"iid": 12, "name": "camera-ai", "properties": []string{"smart-detection-type", "on"}},
			{"iid": 8, "name": "indicator-light", "properties": []string{"on", "mode"}},
			{
				"iid":  6,
				"name": "memory-card-management",
				"properties": []string{
					"storage-used-space", "storage-total-space", "storage-status",
					"sd-card-playback-enabled",
				},
			},
			{
				"iid":  11,
				"name": "motion-detection",
				"properties": []string{
					"sensitivity-motion", "on", "area-length", "motion-zone",
					"motion-zone-block-size", "motion-zone-selected-block",
					"edge-detection-type", "motion-tag",
				},
			},
			{"iid": 4, "name": "siren", "properties": []string{"state", "siren-on-ts"}},
			{
				"iid":  5,
				"name": "spotlight",
				"properties": []string{
					"on", "enabled", "brightness", "motion-activate-light-switch",
					"sunset-to-sunrise", "motion-activate-light-schedule", "trigger-source",
				},
			},
			{
				"iid":        9,
				"name":       "wifi",
				"properties": []string{"on", "signal-strength", "wifi-ssid", "wifi-encrypted-password"},
			},
		}, nil

	case "HL_PAN4": // Wyze Cam Pan v4
		return []map[string]any{
			{
				"iid":  2,
				"name": "camera",
				"properties": []string{
					"motion-detect", "resolution", "bit-rate", "live-stream-mode",
					"recording-mode", "frame-rate", "night-shot", "night-shot-state",
					"time-watermark", "logo-watermark", "cool-down-interval",
					"motion-push", "infrared-mode", "motion-detect-recording",
					"rotate-angle", "sound-collection-on",
				},
			},
			{
				"iid":  3,
				"name": "device-info",
				"properties": []string{
					"device-id", "device-model", "firmware-ver", "mac", "timezone",
					"lat", "ip", "lon", "company-code", "hardware-ver", "public-ip",
				},
			},
			{"iid": 1, "name": "iot-device", "properties": []string{"iot-state", "iot-power", "push-switch"}},
			{"iid": 12, "name": "camera-ai", "properties": []string{"smart-detection-type", "on"}},
			{"iid": 8, "name": "indicator-light", "properties": []string{"on", "mode"}},
			{
				"iid":  6,
				"name": "motion-detection",
				"properties": []string{
					"sensitivity-motion", "on", "motion-zone",
					"motion-zone-block-size", "motion-zone-selected-block", "motion-tag",
				},
			},
			{"iid": 4, "name": "siren", "properties": []string{"state", "siren-on-ts"}},
			{"iid": 5, "name": "spotlight", "properties": []string{"on", "enabled", "brightness"}},
			{"iid": 9, "name": "wifi", "properties": []string{"on", "signal-strength", "wifi-ssid"}},
		}, nil

	default:
		return nil, fmt.Errorf("%w: no iot props for model (%s) have been defined", ErrNotImplemented, model)
	}
}
