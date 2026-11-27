package client

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Network administration commands (zwave-js-server-python's controller,
// driver, config_manager, utils and node methods used by the zwave_js
// WebSocket API).

// sendDecode sends command and decodes its result into out (when not nil).
func (c *Client) sendDecode(ctx context.Context, command string, args map[string]any, out any) error {
	raw, err := c.SendCommand(ctx, command, args)
	if err != nil {
		return err
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("zwave_js: decode %s result: %w", command, err)
	}
	return nil
}

// GetNodeNeighbors is controller.get_node_neighbors.
func (c *Client) GetNodeNeighbors(ctx context.Context, nodeID int) ([]int, error) {
	var res struct {
		Neighbors []int `json:"neighbors"`
	}
	err := c.sendDecode(ctx, "controller.get_node_neighbors", map[string]any{"nodeId": nodeID}, &res)
	return res.Neighbors, err
}

// ToggleRF is controller.toggle_rf.
func (c *Client) ToggleRF(ctx context.Context, enabled bool) (bool, error) {
	var res struct {
		Success bool `json:"success"`
	}
	err := c.sendDecode(ctx, "controller.toggle_rf", map[string]any{"enabled": enabled}, &res)
	return res.Success, err
}

// RemoveFailedNode is controller.remove_failed_node.
func (c *Client) RemoveFailedNode(ctx context.Context, nodeID int) error {
	return c.sendDecode(ctx, "controller.remove_failed_node", map[string]any{"nodeId": nodeID}, nil)
}

func (c *Client) successCommand(ctx context.Context, command string, args map[string]any) (bool, error) {
	var res struct {
		Success bool `json:"success"`
	}
	err := c.sendDecode(ctx, command, args, &res)
	return res.Success, err
}

// BeginRebuildingRoutes is controller.begin_rebuilding_routes.
func (c *Client) BeginRebuildingRoutes(ctx context.Context) (bool, error) {
	return c.successCommand(ctx, "controller.begin_rebuilding_routes", nil)
}

// StopRebuildingRoutes is controller.stop_rebuilding_routes; on success the
// cached progress is cleared, as the Python client does.
func (c *Client) StopRebuildingRoutes(ctx context.Context) (bool, error) {
	ok, err := c.successCommand(ctx, "controller.stop_rebuilding_routes", nil)
	if err == nil && ok {
		if d := c.Driver(); d != nil {
			d.mu.Lock()
			d.Controller.RebuildRoutesProgress = nil
			d.Controller.State.IsRebuildingRoutes = false
			d.mu.Unlock()
		}
	}
	return ok, err
}

// RebuildNodeRoutes is controller.rebuild_node_routes.
func (c *Client) RebuildNodeRoutes(ctx context.Context, nodeID int) (bool, error) {
	return c.successCommand(ctx, "controller.rebuild_node_routes", map[string]any{"nodeId": nodeID})
}

// IsAnyOTAFirmwareUpdateInProgress is
// controller.is_any_ota_firmware_update_in_progress.
func (c *Client) IsAnyOTAFirmwareUpdateInProgress(ctx context.Context) (bool, error) {
	var res struct {
		Progress bool `json:"progress"`
	}
	err := c.sendDecode(ctx, "controller.is_any_ota_firmware_update_in_progress", nil, &res)
	return res.Progress, err
}

// GetProvisioningEntries is controller.get_provisioning_entries: the raw
// entries, in the server's key order.
func (c *Client) GetProvisioningEntries(ctx context.Context) ([]json.RawMessage, error) {
	var res struct {
		Entries []json.RawMessage `json:"entries"`
	}
	err := c.sendDecode(ctx, "controller.get_provisioning_entries", nil, &res)
	return res.Entries, err
}

// SupportsFeature is controller.supports_feature: true, false or nil
// (unknown).
func (c *Client) SupportsFeature(ctx context.Context, feature int) (*bool, error) {
	var res struct {
		Supported *bool `json:"supported"`
	}
	err := c.sendDecode(ctx, "controller.supports_feature", map[string]any{"feature": feature}, &res)
	return res.Supported, err
}

// ParseQRCodeString is utils.parse_qr_code_string: the raw
// qrProvisioningInformation.
func (c *Client) ParseQRCodeString(ctx context.Context, qr string) (json.RawMessage, error) {
	var res struct {
		Info json.RawMessage `json:"qrProvisioningInformation"`
	}
	err := c.sendDecode(ctx, "utils.parse_qr_code_string", map[string]any{"qr": qr}, &res)
	return res.Info, err
}

// TryParseDSKFromQRCodeString is utils.try_parse_dsk_from_qr_code_string:
// the DSK, or nil.
func (c *Client) TryParseDSKFromQRCodeString(ctx context.Context, qr string) (*string, error) {
	var res struct {
		DSK *string `json:"dsk"`
	}
	err := c.sendDecode(ctx, "utils.try_parse_dsk_from_qr_code_string", map[string]any{"qr": qr}, &res)
	return res.DSK, err
}

// LookupDevice is config_manager.lookup_device: the raw device config, or
// nil when the database has none.
func (c *Client) LookupDevice(ctx context.Context, manufacturerID, productType, productID int, firmwareVersion *string) (json.RawMessage, error) {
	args := map[string]any{"manufacturerId": manufacturerID, "productType": productType, "productId": productID}
	if firmwareVersion != nil {
		args["firmwareVersion"] = *firmwareVersion
	}
	var res struct {
		Config json.RawMessage `json:"config"`
	}
	if err := c.sendDecode(ctx, "config_manager.lookup_device", args, &res); err != nil {
		return nil, err
	}
	if c := strings.TrimSpace(string(res.Config)); c == "" || c == "null" || c == "{}" {
		return nil, nil
	}
	return res.Config, nil
}

// UpdateLogConfig is driver.update_log_config with the camelCase config.
func (c *Client) UpdateLogConfig(ctx context.Context, config map[string]any) error {
	return c.sendDecode(ctx, "driver.update_log_config", map[string]any{"config": config}, nil)
}

// EnableStatistics is driver.enable_statistics.
func (c *Client) EnableStatistics(ctx context.Context, applicationName, applicationVersion string) error {
	return c.sendDecode(ctx, "driver.enable_statistics", map[string]any{
		"applicationName": applicationName, "applicationVersion": applicationVersion,
	}, nil)
}

// DisableStatistics is driver.disable_statistics.
func (c *Client) DisableStatistics(ctx context.Context) error {
	return c.sendDecode(ctx, "driver.disable_statistics", nil, nil)
}

// IsStatisticsEnabled is driver.is_statistics_enabled.
func (c *Client) IsStatisticsEnabled(ctx context.Context) (bool, error) {
	var res struct {
		Enabled bool `json:"statisticsEnabled"`
	}
	err := c.sendDecode(ctx, "driver.is_statistics_enabled", nil, &res)
	return res.Enabled, err
}

// CheckForConfigUpdates is driver.check_for_config_updates.
func (c *Client) CheckForConfigUpdates(ctx context.Context) (updateAvailable bool, newVersion *string, err error) {
	var res struct {
		UpdateAvailable bool    `json:"updateAvailable"`
		NewVersion      *string `json:"newVersion"`
	}
	err = c.sendDecode(ctx, "driver.check_for_config_updates", nil, &res)
	return res.UpdateAvailable, res.NewVersion, err
}

// InstallConfigUpdate is driver.install_config_update.
func (c *Client) InstallConfigUpdate(ctx context.Context) (bool, error) {
	return c.successCommand(ctx, "driver.install_config_update", nil)
}

// StartListeningLogs is start_listening_logs.
func (c *Client) StartListeningLogs(ctx context.Context) error {
	return c.sendDecode(ctx, "start_listening_logs", nil, nil)
}

// StopListeningLogs is stop_listening_logs.
func (c *Client) StopListeningLogs(ctx context.Context) error {
	return c.sendDecode(ctx, "stop_listening_logs", nil, nil)
}

// IsFirmwareUpdateInProgress is node.is_firmware_update_in_progress.
func (c *Client) IsFirmwareUpdateInProgress(ctx context.Context, nodeID int) (bool, error) {
	var res struct {
		Progress bool `json:"progress"`
	}
	err := c.sendDecode(ctx, "node.is_firmware_update_in_progress", map[string]any{"nodeId": nodeID}, &res)
	return res.Progress, err
}

// GetFirmwareUpdateCapabilities is node.get_firmware_update_capabilities:
// the raw capabilities.
func (c *Client) GetFirmwareUpdateCapabilities(ctx context.Context, nodeID int) (map[string]any, error) {
	var res struct {
		Capabilities map[string]any `json:"capabilities"`
	}
	err := c.sendDecode(ctx, "node.get_firmware_update_capabilities", map[string]any{"nodeId": nodeID}, &res)
	return res.Capabilities, err
}

// GetRawConfigParameterValue is endpoint.get_raw_config_parameter_value on
// endpoint 0.
func (c *Client) GetRawConfigParameterValue(ctx context.Context, nodeID, parameter int) (any, error) {
	var res struct {
		Value any `json:"value"`
	}
	err := c.sendDecode(ctx, "endpoint.get_raw_config_parameter_value", map[string]any{
		"nodeId": nodeID, "endpoint": 0, "parameter": parameter,
	}, &res)
	return res.Value, err
}

// SetRawConfigParameterValue is endpoint.set_raw_config_parameter_value on
// endpoint 0. The result is the server's (nil when it has none).
func (c *Client) SetRawConfigParameterValue(ctx context.Context, nodeID, value, parameter, valueSize, valueFormat int) (map[string]any, error) {
	var res map[string]any
	err := c.sendDecode(ctx, "endpoint.set_raw_config_parameter_value", map[string]any{
		"nodeId": nodeID, "endpoint": 0, "value": value, "parameter": parameter,
		"valueSize": valueSize, "valueFormat": valueFormat,
	}, &res)
	return res, err
}
