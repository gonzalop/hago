package client

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// SetValue calls node.set_value on zwave-js-server and returns the SetValueResult.
// If the server returns a non-success SetValueStatus, SetValue returns *SetValueFailedError
// alongside the decoded result.
func (c *Client) SetValue(ctx context.Context, nodeID int, valueID ValueID, newValue any, options map[string]any) (*SetValueResult, error) {
	args := map[string]any{
		"nodeId":  nodeID,
		"valueId": valueID,
		"value":   newValue,
	}
	if len(options) > 0 {
		args["options"] = options
	}
	raw, err := c.SendCommand(ctx, "node.set_value", args)
	if err != nil {
		return nil, err
	}
	return decodeSetValueResult(raw)
}

// MulticastSetValue calls multicast_group.set_value for multiple nodes.
func (c *Client) MulticastSetValue(ctx context.Context, nodeIDs []int, valueID ValueID, newValue any, options map[string]any) (*SetValueResult, error) {
	args := map[string]any{
		"nodeIDs": nodeIDs,
		"valueId": valueID,
		"value":   newValue,
	}
	if len(options) > 0 {
		args["options"] = options
	}
	raw, err := c.SendCommand(ctx, "multicast_group.set_value", args)
	if err != nil {
		return nil, err
	}
	return decodeSetValueResult(raw)
}

func decodeSetValueResult(raw json.RawMessage) (*SetValueResult, error) {
	var env struct {
		Result  *SetValueResult `json:"result"`
		Success *bool           `json:"success"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("zwave_js: decode set_value result: %w", err)
	}
	if env.Result != nil {
		if !env.Result.Status.Success() {
			return env.Result, &SetValueFailedError{
				Status:  env.Result.Status,
				Message: env.Result.Message,
			}
		}
		return env.Result, nil
	}
	// Fallback for legacy schema responses containing {"success": true/false}.
	if env.Success != nil && !*env.Success {
		res := &SetValueResult{Status: SetValueStatusFail}
		return res, &SetValueFailedError{Status: SetValueStatusFail}
	}
	return &SetValueResult{Status: SetValueStatusSuccess}, nil
}

// PollValue calls node.poll_value and returns the refreshed value.
func (c *Client) PollValue(ctx context.Context, nodeID int, valueID ValueID) (any, error) {
	raw, err := c.SendCommand(ctx, "node.poll_value", map[string]any{
		"nodeId":  nodeID,
		"valueId": valueID,
	})
	if err != nil {
		return nil, err
	}
	var res struct {
		Value any `json:"value"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("zwave_js: decode poll_value result: %w", err)
	}
	return res.Value, nil
}

// SetConfigParameter resolves a Configuration CC (112) parameter on nodeID,
// validates the new value against its metadata (resolving state labels to
// numeric keys when needed), and calls node.set_value.
//
// param may be an int (parameter number) or a string (parameter number or label).
// bitmask is optional (nil for non-partial parameters).
func (c *Client) SetConfigParameter(ctx context.Context, nodeID int, param any, newValue any, bitmask *int) (*SetValueResult, error) {
	driver := c.Driver()
	if driver == nil {
		return nil, ErrNotConnected
	}
	node := driver.Controller.Node(nodeID)
	if node == nil {
		return nil, &NotFoundError{Message: fmt.Sprintf("node %d not found", nodeID)}
	}

	cv, err := findConfigValue(node, param, bitmask)
	if err != nil {
		return nil, err
	}

	resolved, err := validateConfigValue(cv, newValue)
	if err != nil {
		return nil, err
	}

	return c.SetValue(ctx, nodeID, cv.ValueID(), resolved, nil)
}

func findConfigValue(node *Node, param any, bitmask *int) (ConfigurationValue, error) {
	paramNum, hasNum := parseParamNumber(param)
	paramLabel := ""
	if s, ok := param.(string); ok {
		paramLabel = s
	}

	cfgValues := node.ConfigurationValues()
	for _, cv := range cfgValues {
		matchesParam := false
		if hasNum && cv.Property.IsInt && cv.Property.Int == paramNum {
			matchesParam = true
		} else if paramLabel != "" && (strings.EqualFold(cv.PropertyName, paramLabel) || strings.EqualFold(cv.Metadata.Label, paramLabel)) {
			matchesParam = true
		}
		if !matchesParam {
			continue
		}
		if bitmask != nil {
			if cv.PropertyKey == nil || !cv.PropertyKey.IsInt || cv.PropertyKey.Int != *bitmask {
				continue
			}
		} else if cv.PropertyKey != nil && cv.PropertyKey.Valid {
			continue
		}
		return cv, nil
	}
	if bitmask != nil {
		return ConfigurationValue{}, &NotFoundError{
			Message: fmt.Sprintf("configuration parameter %v (bitmask %d) not found on node %d", param, *bitmask, node.NodeID),
		}
	}
	return ConfigurationValue{}, &NotFoundError{
		Message: fmt.Sprintf("configuration parameter %v not found on node %d", param, node.NodeID),
	}
}

func parseParamNumber(param any) (int, bool) {
	switch v := param.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

func validateConfigValue(cv ConfigurationValue, newValue any) (int, error) {
	// Resolve string label against Metadata.States or parse numeric string.
	var num int
	switch v := newValue.(type) {
	case int:
		num = v
	case int64:
		num = int(v)
	case float64:
		num = int(v)
	case string:
		if key, ok := findStateKeyByLabel(cv.Metadata.States, v); ok {
			num = key
		} else if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			num = parsed
		} else {
			return 0, &InvalidNewValueError{
				Message: fmt.Sprintf("unknown state %q for configuration parameter %s", v, cv.ID),
			}
		}
	default:
		return 0, &InvalidNewValueError{
			Message: fmt.Sprintf("unsupported value type %T for configuration parameter %s", newValue, cv.ID),
		}
	}

	switch cv.ConfigurationValueType() {
	case ConfigTypeEnumerated:
		if _, ok := cv.Metadata.States[strconv.Itoa(num)]; !ok {
			return 0, &InvalidNewValueError{
				Message: fmt.Sprintf("value %d is not a valid state for %s", num, cv.ID),
			}
		}
	case ConfigTypeRange, ConfigTypeManualEntry:
		if cv.Metadata.Min != nil && float64(num) < *cv.Metadata.Min {
			return 0, &InvalidNewValueError{
				Message: fmt.Sprintf("value %d is below minimum %v for %s", num, *cv.Metadata.Min, cv.ID),
			}
		}
		if cv.Metadata.Max != nil && float64(num) > *cv.Metadata.Max {
			return 0, &InvalidNewValueError{
				Message: fmt.Sprintf("value %d is above maximum %v for %s", num, *cv.Metadata.Max, cv.ID),
			}
		}
	}
	return num, nil
}

func findStateKeyByLabel(states map[string]string, label string) (int, bool) {
	for k, v := range states {
		if strings.EqualFold(v, label) {
			if n, err := strconv.Atoi(k); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// Ping calls node.ping and returns whether the node responded.
func (c *Client) Ping(ctx context.Context, nodeID int) (bool, error) {
	raw, err := c.SendCommand(ctx, "node.ping", map[string]any{
		"nodeId": nodeID,
	})
	if err != nil {
		return false, err
	}
	var res struct {
		Responded bool `json:"responded"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return false, fmt.Errorf("zwave_js: decode ping result: %w", err)
	}
	return res.Responded, nil
}

// RefreshInfo calls node.refresh_info (re-interview) for a node.
func (c *Client) RefreshInfo(ctx context.Context, nodeID int, resetSecurityClasses, waitForWakeup bool) error {
	args := map[string]any{
		"nodeId": nodeID,
	}
	if resetSecurityClasses || waitForWakeup {
		args["options"] = map[string]any{
			"resetSecurityClasses": resetSecurityClasses,
			"waitForWakeup":        waitForWakeup,
		}
	}
	_, err := c.SendCommand(ctx, "node.refresh_info", args)
	return err
}

// RefreshValues calls node.refresh_values for a node.
func (c *Client) RefreshValues(ctx context.Context, nodeID int) error {
	_, err := c.SendCommand(ctx, "node.refresh_values", map[string]any{
		"nodeId": nodeID,
	})
	return err
}

// RefreshCCValues calls node.refresh_cc_values for a specific command class on a node.
func (c *Client) RefreshCCValues(ctx context.Context, nodeID int, cc CommandClass) error {
	_, err := c.SendCommand(ctx, "node.refresh_cc_values", map[string]any{
		"nodeId":       nodeID,
		"commandClass": int(cc),
	})
	return err
}

// InvokeCCAPI calls endpoint.invoke_cc_api and returns the raw "response" JSON payload.
func (c *Client) InvokeCCAPI(ctx context.Context, nodeID, endpoint int, cc CommandClass, methodName string, args []any) (json.RawMessage, error) {
	if args == nil {
		args = []any{}
	}
	raw, err := c.SendCommand(ctx, "endpoint.invoke_cc_api", map[string]any{
		"nodeId":       nodeID,
		"index":        endpoint,
		"commandClass": int(cc),
		"methodName":   methodName,
		"args":         args,
	})
	if err != nil {
		return nil, err
	}
	var res struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("zwave_js: decode invoke_cc_api result: %w", err)
	}
	return res.Response, nil
}

// GetValueMetadata calls node.get_value_metadata for a value on a node.
func (c *Client) GetValueMetadata(ctx context.Context, nodeID int, valueID ValueID) (*ValueMetadata, error) {
	raw, err := c.SendCommand(ctx, "node.get_value_metadata", map[string]any{
		"nodeId":  nodeID,
		"valueId": valueID,
	})
	if err != nil {
		return nil, err
	}
	var meta ValueMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("zwave_js: decode get_value_metadata result: %w", err)
	}
	return &meta, nil
}

// GetAvailableFirmwareUpdates calls controller.get_available_firmware_updates for a node.
func (c *Client) GetAvailableFirmwareUpdates(ctx context.Context, nodeID int, apiKey string, includePrereleases bool) ([]FirmwareUpdateInfo, error) {
	args := map[string]any{
		"nodeId":             nodeID,
		"includePrereleases": includePrereleases,
	}
	if apiKey != "" {
		args["apiKey"] = apiKey
	}
	raw, err := c.SendCommand(ctx, "controller.get_available_firmware_updates", args)
	if err != nil {
		return nil, err
	}
	var res struct {
		Updates []FirmwareUpdateInfo `json:"updates"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("zwave_js: decode firmware updates: %w", err)
	}
	return res.Updates, nil
}

// FirmwareUpdateOTA calls controller.firmware_update_ota to install a firmware update.
func (c *Client) FirmwareUpdateOTA(ctx context.Context, nodeID int, updateInfo FirmwareUpdateInfo) (*FirmwareUpdateResult, error) {
	raw, err := c.SendCommand(ctx, "controller.firmware_update_ota", map[string]any{
		"nodeId":     nodeID,
		"updateInfo": updateInfo,
	})
	if err != nil {
		return nil, err
	}
	var res struct {
		Result FirmwareUpdateResult `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("zwave_js: decode firmware_update_ota result: %w", err)
	}
	return &res.Result, nil
}

// AbortFirmwareUpdate calls node.abort_firmware_update on a node.
func (c *Client) AbortFirmwareUpdate(ctx context.Context, nodeID int) error {
	_, err := c.SendCommand(ctx, "node.abort_firmware_update", map[string]any{
		"nodeId": nodeID,
	})
	return err
}

// ManuallyIdleNotificationValue calls node.manually_idle_notification_value.
func (c *Client) ManuallyIdleNotificationValue(ctx context.Context, nodeID int, valueID ValueID) error {
	_, err := c.SendCommand(ctx, "node.manually_idle_notification_value", map[string]any{
		"nodeId":  nodeID,
		"valueId": valueID,
	})
	return err
}
