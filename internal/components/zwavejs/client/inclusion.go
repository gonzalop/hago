package client

import "context"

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
