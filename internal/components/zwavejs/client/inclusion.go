package client

import (
	"context"
	"encoding/json"
)

// Inclusion and exclusion commands (zwave-js-server-python's controller
// methods used by the zwave_js add/remove node WebSocket commands).

// BeginInclusion is controller.begin_inclusion with the already built
// options (strategy, forceSecurity, provisioning, dsk).
func (c *Client) BeginInclusion(ctx context.Context, options map[string]any) (bool, error) {
	return c.successCommand(ctx, "controller.begin_inclusion", map[string]any{"options": options})
}

// StopInclusion is controller.stop_inclusion.
func (c *Client) StopInclusion(ctx context.Context) (bool, error) {
	return c.successCommand(ctx, "controller.stop_inclusion", nil)
}

// BeginExclusion is controller.begin_exclusion; strategy is sent when not
// nil.
func (c *Client) BeginExclusion(ctx context.Context, strategy *int) (bool, error) {
	var args map[string]any
	if strategy != nil {
		args = map[string]any{"options": map[string]any{"strategy": *strategy}}
	}
	return c.successCommand(ctx, "controller.begin_exclusion", args)
}

// StopExclusion is controller.stop_exclusion.
func (c *Client) StopExclusion(ctx context.Context) (bool, error) {
	return c.successCommand(ctx, "controller.stop_exclusion", nil)
}

// GrantSecurityClasses is controller.grant_security_classes.
func (c *Client) GrantSecurityClasses(ctx context.Context, securityClasses []int, clientSideAuth bool) error {
	return c.sendDecode(ctx, "controller.grant_security_classes", map[string]any{
		"inclusionGrant": map[string]any{"securityClasses": securityClasses, "clientSideAuth": clientSideAuth},
	}, nil)
}

// ValidateDSKAndEnterPIN is controller.validate_dsk_and_enter_pin.
func (c *Client) ValidateDSKAndEnterPIN(ctx context.Context, pin string) error {
	return c.sendDecode(ctx, "controller.validate_dsk_and_enter_pin", map[string]any{"pin": pin}, nil)
}

// CancelSecureBootstrapS2 is controller.cancel_secure_bootstrap_s2.
func (c *Client) CancelSecureBootstrapS2(ctx context.Context) error {
	return c.sendDecode(ctx, "controller.cancel_secure_bootstrap_s2", nil, nil)
}

// ReplaceFailedNode is controller.replace_failed_node with the already
// built options (strategy, forceSecurity, provisioning).
func (c *Client) ReplaceFailedNode(ctx context.Context, nodeID int, options map[string]any) (bool, error) {
	return c.successCommand(ctx, "controller.replace_failed_node", map[string]any{"nodeId": nodeID, "options": options})
}

// ProvisionSmartStartNode is controller.provision_smart_start_node with a
// provisioning entry's to_dict.
func (c *Client) ProvisionSmartStartNode(ctx context.Context, entry map[string]any) error {
	return c.sendDecode(ctx, "controller.provision_smart_start_node", map[string]any{"entry": entry}, nil)
}

// UnprovisionSmartStartNode is controller.unprovision_smart_start_node;
// dskOrNodeID is a DSK string or a node id.
func (c *Client) UnprovisionSmartStartNode(ctx context.Context, dskOrNodeID any) error {
	return c.sendDecode(ctx, "controller.unprovision_smart_start_node", map[string]any{"dskOrNodeId": dskOrNodeID}, nil)
}

// GetProvisioningEntry is controller.get_provisioning_entry: the raw entry,
// or nil when there is none.
func (c *Client) GetProvisioningEntry(ctx context.Context, dskOrNodeID any) (json.RawMessage, error) {
	var res struct {
		Entry json.RawMessage `json:"entry"`
	}
	if err := c.sendDecode(ctx, "controller.get_provisioning_entry", map[string]any{"dskOrNodeId": dskOrNodeID}, &res); err != nil {
		return nil, err
	}
	if len(res.Entry) == 0 || string(res.Entry) == "null" {
		return nil, nil
	}
	return res.Entry, nil
}

// BackupNVMRaw is controller.backup_nvm_raw: the NVM as base64.
func (c *Client) BackupNVMRaw(ctx context.Context) (string, error) {
	var res struct {
		NVMData string `json:"nvmData"`
	}
	err := c.sendDecode(ctx, "controller.backup_nvm_raw", nil, &res)
	return res.NVMData, err
}
