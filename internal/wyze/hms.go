package wyze

import (
	"context"
	"fmt"
)

// HMSMode represents the Wyze Home Monitoring System alarm state.
type HMSMode string

// HMSMode values reported and accepted by the Wyze HMS API.
const (
	HMSModeChanging HMSMode = "changing"
	HMSModeDisarmed HMSMode = "disarm"
	HMSModeAway     HMSMode = "away"
	HMSModeHome     HMSMode = "home"
)

// GetHMSID returns the first Wyze Home Monitoring System device_id bound to
// the account, or "" if the account has no HMS subscription.
func (c *Client) GetHMSID(ctx context.Context) (string, error) {
	resp, err := c.GetPlanBindingListByUser(ctx)
	if err != nil {
		return "", err
	}
	subs, _ := resp["data"].([]any)
	for _, rawSub := range subs {
		sub, _ := rawSub.(map[string]any)
		if sub == nil {
			continue
		}
		devs, _ := sub["deviceList"].([]any)
		for _, rawDev := range devs {
			dev, _ := rawDev.(map[string]any)
			if dev == nil {
				continue
			}
			if id := strVal(dev["device_id"]); id != "" {
				return id, nil
			}
		}
	}
	return "", nil
}

// GetHMSMode fetches the current monitoring mode for hmsID.
func (c *Client) GetHMSMode(ctx context.Context, hmsID string) (HMSMode, error) {
	resp, err := c.MonitoringProfileStateStatus(ctx, hmsID)
	if err != nil {
		return "", err
	}
	msg := HMSMode(strVal(resp["message"]))
	switch msg {
	case HMSModeChanging, HMSModeDisarmed, HMSModeAway, HMSModeHome:
		return msg, nil
	default:
		return "", fmt.Errorf("wyze: unknown HMS mode %q", msg)
	}
}

// SetHMSMode changes the HMS monitoring mode for hmsID.
func (c *Client) SetHMSMode(ctx context.Context, hmsID string, mode HMSMode) error {
	switch mode {
	case HMSModeDisarmed:
		if err := c.DisableRemeAlarm(ctx, hmsID); err != nil {
			return err
		}
		return c.MonitoringProfileActive(ctx, hmsID, 0, 0)
	case HMSModeAway:
		return c.MonitoringProfileActive(ctx, hmsID, 0, 1)
	case HMSModeHome:
		return c.MonitoringProfileActive(ctx, hmsID, 1, 0)
	default:
		return fmt.Errorf("wyze: unsupported HMS mode %q", mode)
	}
}
