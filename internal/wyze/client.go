package wyze

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
)

const defaultMinUpdateInterval = 300 * time.Second

// Client wraps AuthLib and provides Wyze base-service API calls plus device caching.
type Client struct {
	auth *AuthLib

	mu                sync.Mutex
	devices           []Device
	lastUpdated       time.Time
	minUpdateInterval time.Duration
	localBulbControl  bool
	bulbCloudFallback map[string]bool
	localBulbURL      func(ip string) string
	localHTTPClient   *http.Client

	// Endpoint base URLs (overridable in tests).
	apiURL          string
	platformURL     string
	deviceMgmtURL   string
	subscriptionURL string
	hmsURL          string
	membershipURL   string
	lockURL         string
	siriusURL       string
	earthURL        string
	lockwoodURL     string
}

// NewClient creates a Wyze API Client backed by auth.
func NewClient(auth *AuthLib) *Client {
	return &Client{
		auth:              auth,
		minUpdateInterval: defaultMinUpdateInterval,
		bulbCloudFallback: make(map[string]bool),
		localHTTPClient:   &http.Client{Timeout: 3 * time.Second},
		apiURL:            auth.apiURL,
		platformURL:       DefaultPlatformURL,
		deviceMgmtURL:     DefaultDeviceMgmtURL,
		subscriptionURL:   DefaultSubscriptionURL,
		hmsURL:            DefaultHMSURL,
		membershipURL:     DefaultMembershipURL,
		lockURL:           DefaultLockURL,
		siriusURL:         "https://wyze-sirius-service.wyzecam.com",
		earthURL:          "https://wyze-earth-service.wyzecam.com",
		lockwoodURL:       "https://wyze-lockwood-service.wyzecam.com",
	}
}

// Auth returns the underlying AuthLib.
func (c *Client) Auth() *AuthLib {
	return c.auth
}

// SetLocalBulbControl enables or disables LAN HTTP (:88) control for mesh
// bulbs and lightstrips, resetting any per-bulb cloud fallback state.
func (c *Client) SetLocalBulbControl(enabled bool) {
	c.mu.Lock()
	c.localBulbControl = enabled
	c.bulbCloudFallback = make(map[string]bool)
	c.mu.Unlock()
}

// SetLocalBulbURL overrides the LAN bulb endpoint URL builder (useful in tests).
func (c *Client) SetLocalBulbURL(fn func(ip string) string) {
	c.mu.Lock()
	c.localBulbURL = fn
	c.mu.Unlock()
}

// SetAllBaseURLs overrides every Wyze API base URL on c (useful in tests).
func (c *Client) SetAllBaseURLs(baseURL string) {
	c.apiURL = baseURL
	c.platformURL = baseURL
	c.deviceMgmtURL = baseURL
	c.subscriptionURL = baseURL
	c.hmsURL = baseURL
	c.membershipURL = baseURL
	c.lockURL = baseURL
	c.siriusURL = baseURL
	c.earthURL = baseURL
	c.lockwoodURL = baseURL
}

func (c *Client) standardPayload(extra map[string]any) map[string]any {
	p := map[string]any{
		"phone_system_type": PhoneSystemType,
		"app_version":       AppVersion,
		"app_ver":           AppVer,
		"sc":                SC,
		"ts":                c.auth.nowUnix(),
		"sv":                SV,
		"access_token":      c.auth.AccessToken(),
		"phone_id":          c.auth.PhoneID(),
		"app_name":          AppName,
	}
	maps.Copy(p, extra)
	return p
}

func (c *Client) oliveHeaders(signature string) map[string]string {
	return map[string]string{
		"Accept-Encoding": "gzip",
		"User-Agent":      "myapp",
		"appid":           OliveAppID,
		"appinfo":         AppInfo,
		"phoneid":         c.auth.PhoneID(),
		"access_token":    c.auth.AccessToken(),
		"signature2":      signature,
	}
}

func (c *Client) olivePostHeaders(signature string) map[string]string {
	h := c.oliveHeaders(signature)
	h["Content-Type"] = "application/json"
	return h
}

// SetPushInfo toggles account-wide push notifications.
func (c *Client) SetPushInfo(ctx context.Context, on bool) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	pushSwitch := "2"
	if on {
		pushSwitch = "1"
	}
	payload := c.standardPayload(map[string]any{
		"push_switch": pushSwitch,
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/user/set_push_info", nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsStandard(c.auth, resp)
}

// GetUserProfile fetches the Olive user profile.
func (c *Client) GetUserProfile(ctx context.Context) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateUserInfoPayload(c.auth.nowMillis())
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	params := stringMapToAny(payload)
	return c.auth.Get(ctx, c.platformURL+"/app/v2/platform/get_user_profile", c.oliveHeaders(sig), params)
}

// NotificationsAreOn reports whether account-wide push notifications are enabled.
func (c *Client) NotificationsAreOn(ctx context.Context) (bool, error) {
	resp, err := c.GetUserProfile(ctx)
	if err != nil {
		return false, err
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		return false, nil
	}
	on, _ := data["notification"].(bool)
	return on, nil
}

// EnableNotifications turns on account-wide push notifications.
func (c *Client) EnableNotifications(ctx context.Context) error {
	return c.SetPushInfo(ctx, true)
}

// DisableNotifications turns off account-wide push notifications.
func (c *Client) DisableNotifications(ctx context.Context) error {
	return c.SetPushInfo(ctx, false)
}

// GetObjectList fetches all devices associated with the Wyze account and caches them.
func (c *Client) GetObjectList(ctx context.Context) ([]Device, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := c.standardPayload(nil)
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/home_page/get_object_list", nil, payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsStandard(c.auth, resp); err != nil {
		return nil, err
	}
	var devs []Device
	if data, ok := resp["data"].(map[string]any); ok {
		if list, ok := data["device_list"].([]any); ok {
			devs = make([]Device, 0, len(list))
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					devs = append(devs, DeviceFromMap(m))
				}
			}
		}
	}

	c.mu.Lock()
	c.devices = devs
	c.lastUpdated = c.auth.now()
	out := append([]Device(nil), devs...)
	c.mu.Unlock()
	return out, nil
}

// GetCachedDevices returns cached devices, calling GetObjectList if the cache is empty.
func (c *Client) GetCachedDevices(ctx context.Context) ([]Device, error) {
	c.mu.Lock()
	if c.devices != nil {
		out := append([]Device(nil), c.devices...)
		c.mu.Unlock()
		return out, nil
	}
	c.mu.Unlock()
	return c.GetObjectList(ctx)
}

// GetUpdatedParams returns the latest device_params for deviceMAC, refreshing the object list
// at most once per minUpdateInterval (300s).
func (c *Client) GetUpdatedParams(ctx context.Context, deviceMAC string) (map[string]any, error) {
	c.mu.Lock()
	stale := c.devices == nil || c.auth.now().Sub(c.lastUpdated) >= c.minUpdateInterval
	c.mu.Unlock()

	if stale {
		if _, err := c.GetObjectList(ctx); err != nil {
			return nil, err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, dev := range c.devices {
		if dev.MAC == deviceMAC {
			return dev.DeviceParams, nil
		}
	}
	return map[string]any{}, nil
}

// GetPropertyList calls /app/v2/device/get_property_list for dev.
func (c *Client) GetPropertyList(ctx context.Context, dev Device) ([]PropertyValue, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := c.standardPayload(map[string]any{
		"device_model":    dev.ProductModel,
		"device_mac":      dev.MAC,
		"target_pid_list": []string{},
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/device/get_property_list", nil, payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsStandard(c.auth, resp); err != nil {
		return nil, err
	}
	var props []PropertyValue
	if data, ok := resp["data"].(map[string]any); ok {
		if list, ok := data["property_list"].([]any); ok {
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				pid := PropertyID(strVal(m["pid"]))
				if _, known := knownPropertyIDs[pid]; known {
					props = append(props, PropertyValue{PID: pid, Value: m["value"]})
				}
			}
		}
	}
	return props, nil
}

// SetProperty calls /app/v2/device/set_property for a single property.
func (c *Client) SetProperty(ctx context.Context, dev Device, pid, pvalue string) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	payload := c.standardPayload(map[string]any{
		"pvalue":       pvalue,
		"pid":          pid,
		"device_model": dev.ProductModel,
		"device_mac":   dev.MAC,
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/device/set_property", nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsStandard(c.auth, resp)
}

// SetPropertyList calls /app/v2/device/set_property_list.
func (c *Client) SetPropertyList(ctx context.Context, dev Device, plist []PIDPair) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	payload := c.standardPayload(map[string]any{
		"property_list": plist,
		"device_model":  dev.ProductModel,
		"device_mac":    dev.MAC,
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/device/set_property_list", nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsStandard(c.auth, resp)
}

// SetDeviceListPropertyList calls the bulk /app/v2/device_list/set_property_list endpoint
// (required for bulb power P3 on current firmware).
func (c *Client) SetDeviceListPropertyList(ctx context.Context, dev Device, plist []PIDPair) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	payload := c.standardPayload(map[string]any{
		"sc": "a626948714654991afd3c0dbd7cdb901",
		"sv": "ddb9baef0d7f44379cd6bfaa8698e682",
		"device_list": []map[string]any{
			{
				"device_mac":    dev.MAC,
				"device_model":  dev.ProductModel,
				"property_list": plist,
			},
		},
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/device_list/set_property_list", nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsStandard(c.auth, resp)
}

// RunAction calls /app/v2/auto/run_action.
func (c *Client) RunAction(ctx context.Context, dev Device, action string) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	payload := c.standardPayload(map[string]any{
		"provider_key":  dev.ProductModel,
		"instance_id":   dev.MAC,
		"action_key":    action,
		"action_params": map[string]any{},
		"custom_string": "",
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/auto/run_action", nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsStandard(c.auth, resp)
}

// RunActionList calls /app/v2/auto/run_action_list with set_mesh_property.
func (c *Client) RunActionList(ctx context.Context, dev Device, plist []PIDPair) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	payload := c.standardPayload(map[string]any{
		"action_list": []map[string]any{
			{
				"instance_id": dev.MAC,
				"action_params": map[string]any{
					"list": []map[string]any{
						{"mac": dev.MAC, "plist": plist},
					},
				},
				"provider_key": dev.ProductModel,
				"action_key":   "set_mesh_property",
			},
		},
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/auto/run_action_list", nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsStandard(c.auth, resp)
}

// GetEventList calls /app/v2/device/get_event_list for the past hour.
func (c *Client) GetEventList(ctx context.Context, count int) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	now := c.auth.now()
	payload := map[string]any{
		"phone_id":          c.auth.PhoneID(),
		"begin_time":        now.Add(-time.Hour).UnixMilli(),
		"event_type":        "",
		"app_name":          AppName,
		"count":             count,
		"app_version":       AppVersion,
		"order_by":          2,
		"event_value_list":  []string{"1", "13", "10", "12"},
		"sc":                SC,
		"device_mac_list":   []string{},
		"event_tag_list":    []string{},
		"sv":                "782ced6909a44d92a1f70d582bbe88be",
		"end_time":          now.UnixMilli(),
		"phone_system_type": PhoneSystemType,
		"app_ver":           AppVer,
		"ts":                int64(1623612037763),
		"device_mac":        "",
		"access_token":      c.auth.AccessToken(),
	}
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/device/get_event_list", nil, payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsStandard(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetDeviceInfo calls /app/v2/device/get_device_Info.
func (c *Client) GetDeviceInfo(ctx context.Context, dev Device) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := c.standardPayload(map[string]any{
		"device_mac":   dev.MAC,
		"device_model": dev.ProductModel,
		"sv":           "c86fa16fc99d4d6580f82ef3b942e586",
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/device/get_device_Info", nil, payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsStandard(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// RunActionDeviceMgmt calls the beta device-management run_action endpoint.
func (c *Client) RunActionDeviceMgmt(ctx context.Context, dev Device, actionType, value string) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	capPayload, err := DeviceMgmtCreateCapabilitiesPayload(actionType, value)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"capabilities": []map[string]any{capPayload},
		"nonce":        c.auth.nowMillis(),
		"targetInfo": map[string]any{
			"id":           dev.MAC,
			"productModel": dev.ProductModel,
			"type":         "DEVICE",
		},
		"transactionId": "0a5b20591fedd4du1b93f90743ba0csd",
	}
	headers := map[string]string{
		"authorization": c.auth.AccessToken(),
	}
	resp, err := c.auth.PostJSON(ctx, c.deviceMgmtURL+"/device-management/api/action/run_action", headers, payload)
	if err != nil {
		return err
	}
	return CheckErrorsIoT(c.auth, resp)
}

// SetToggle updates a device-management camera toggle.
func (c *Client) SetToggle(ctx context.Context, dev Device, toggle DeviceMgmtToggle, state string) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	nowMS := fmt.Sprintf("%d", c.auth.nowMillis())
	payload := map[string]any{
		"data": []map[string]any{
			{
				"device_firmware": "1234567890",
				"device_id":       dev.MAC,
				"device_model":    dev.ProductModel,
				"page_id":         []string{toggle.PageID},
				"toggle_update": []map[string]any{
					{"toggle_id": toggle.ToggleID, "toggle_status": state},
				},
			},
		},
		"nonce": nowMS,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	sig := OliveCreateSignature(string(body), c.auth.AccessToken())
	headers := map[string]string{
		"Content-Type": "application/json",
		"access_token": c.auth.AccessToken(),
		"timestamp":    nowMS,
		"appid":        OliveAppID,
		"source":       Source,
		"signature2":   sig,
		"appplatform":  AppPlatform,
		"appversion":   AppVersion,
		"requestid":    "35374158s4s313b9a2be7c057f2da5d1",
	}
	resp, err := c.auth.PutRaw(ctx, c.subscriptionURL+"/v4/subscription-service/toggle-management", headers, string(body))
	if err != nil {
		return err
	}
	return CheckErrorsDeviceMgmt(c.auth, resp)
}

// GetIoTPropDeviceMgmt fetches device-management IoT properties for supported camera models.
func (c *Client) GetIoTPropDeviceMgmt(ctx context.Context, dev Device) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	caps, err := DeviceMgmtGetIoTPropsList(dev.ProductModel)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"capabilities": caps,
		"nonce":        c.auth.nowMillis(),
		"targetInfo": map[string]any{
			"id":           dev.MAC,
			"productModel": dev.ProductModel,
			"type":         "DEVICE",
		},
	}
	headers := map[string]string{
		"authorization": c.auth.AccessToken(),
	}
	resp, err := c.auth.PostJSON(ctx, c.deviceMgmtURL+"/device-management/api/device-property/get_iot_prop", headers, payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// LockControl sends "remoteLock" or "remoteUnlock" to a Wyze Lock.
func (c *Client) LockControl(ctx context.Context, dev Device, action string) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	const urlPath = "/openapi/lock/v1/control"
	deviceUUID := lockDeviceUUID(dev.MAC)
	payload := FordCreatePayload(c.auth.AccessToken(), map[string]string{
		"uuid":   deviceUUID,
		"action": action,
	}, urlPath, "post", c.auth.nowMillis())
	resp, err := c.auth.PostJSON(ctx, c.lockURL+urlPath, nil, payload)
	if err != nil {
		return err
	}
	return CheckErrorsLock(c.auth, resp)
}

// GetLockInfo fetches lock and keypad state from the Ford API.
func (c *Client) GetLockInfo(ctx context.Context, dev Device) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	const urlPath = "/openapi/lock/v1/info"
	deviceUUID := lockDeviceUUID(dev.MAC)
	payload := FordCreatePayload(c.auth.AccessToken(), map[string]string{
		"uuid":        deviceUUID,
		"with_keypad": "1",
	}, urlPath, "get", c.auth.nowMillis())
	resp, err := c.auth.Get(ctx, c.lockURL+urlPath, nil, stringMapToAny(payload))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsLock(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetLockBLEToken fetches the BLE token for a Wyze Lock Bolt.
func (c *Client) GetLockBLEToken(ctx context.Context, dev Device) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	const urlPath = "/openapi/lock/v1/ble/token"
	payload := FordCreatePayload(c.auth.AccessToken(), map[string]string{
		"uuid": dev.MAC,
	}, urlPath, "get", c.auth.nowMillis())
	resp, err := c.auth.Get(ctx, c.lockURL+urlPath, nil, stringMapToAny(payload))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsLock(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetIoTProp fetches Olive IoT properties from endpoint.
func (c *Client) GetIoTProp(ctx context.Context, endpoint string, dev Device, keys string) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateGetPayload(dev.MAC, keys, c.auth.nowMillis())
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, endpoint, c.oliveHeaders(sig), payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// SetIoTProp updates a single Olive IoT property at endpoint.
func (c *Client) SetIoTProp(ctx context.Context, endpoint string, dev Device, propKey string, value any) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	payload := OliveCreatePostPayload(dev.MAC, dev.ProductModel, propKey, value, c.auth.nowMillis())
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	sig := OliveCreateSignature(string(body), c.auth.AccessToken())
	resp, err := c.auth.PostRaw(ctx, endpoint, c.olivePostHeaders(sig), string(body))
	if err != nil {
		return err
	}
	return CheckErrorsIoT(c.auth, resp)
}

// GetAirProp fetches Olive air purifier properties from endpoint.
func (c *Client) GetAirProp(ctx context.Context, endpoint string, dev Device, propNames string) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateGetAirPropPayload(dev.MAC, dev.ProductModel, propNames, c.auth.nowMillis())
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, endpoint, c.oliveHeaders(sig), payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// QueryAirHistory fetches Olive air purifier AQI history.
func (c *Client) QueryAirHistory(ctx context.Context, endpoint string, dev Device, beginTime, lastTime int64) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateQueryAirHistoryPayload(dev.MAC, beginTime, lastTime)
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, endpoint, c.oliveHeaders(sig), stringMapToAny(payload))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetPlugHistory fetches usage records for a Wyze Plug.
func (c *Client) GetPlugHistory(ctx context.Context, dev Device, startTime, endTime int64) ([]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := c.standardPayload(map[string]any{
		"date_begin": startTime,
		"date_end":   endTime,
		"device_mac": dev.MAC,
	})
	resp, err := c.auth.PostJSON(ctx, c.apiURL+"/app/v2/plug/usage_record_list", nil, payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsStandard(c.auth, resp); err != nil {
		return nil, err
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if list, ok := data["usage_record_list"].([]any); ok {
			return list, nil
		}
	}
	return nil, nil
}

// GetZoneByDevice fetches sprinkler zones for dev.
func (c *Client) GetZoneByDevice(ctx context.Context, endpoint string, dev Device) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateGetPayloadIrrigation(dev.MAC, c.auth.nowMillis())
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, endpoint, c.oliveHeaders(sig), stringMapToAny(payload))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// IrrigationDeviceInfo fetches selected sprinkler controller properties.
func (c *Client) IrrigationDeviceInfo(ctx context.Context, endpoint string, dev Device, keys string) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateGetPayloadIrrigationDeviceInfo(dev.MAC, keys, c.auth.nowMillis())
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, endpoint, c.oliveHeaders(sig), stringMapToAny(payload))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// StopRunningSchedule stops an active sprinkler schedule.
func (c *Client) StopRunningSchedule(ctx context.Context, endpoint string, dev Device, action string) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreatePostPayloadIrrigationStop(dev.MAC, action, c.auth.nowMillis())
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	sig := OliveCreateSignature(string(body), c.auth.AccessToken())
	resp, err := c.auth.PostRaw(ctx, endpoint, c.olivePostHeaders(sig), string(body))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// StartZone starts a sprinkler quick-run on zoneNumber for duration seconds.
func (c *Client) StartZone(ctx context.Context, endpoint string, dev Device, zoneNumber, duration int) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreatePostPayloadIrrigationQuickrun(dev.MAC, zoneNumber, duration, c.auth.nowMillis())
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	sig := OliveCreateSignature(string(body), c.auth.AccessToken())
	resp, err := c.auth.PostRaw(ctx, endpoint, c.olivePostHeaders(sig), string(body))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetScheduleRuns fetches recent sprinkler schedule runs.
func (c *Client) GetScheduleRuns(ctx context.Context, endpoint string, dev Device, limit int) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateGetPayloadIrrigationScheduleRuns(dev.MAC, c.auth.nowMillis())
	payload["limit"] = limit
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, endpoint, c.oliveHeaders(sig), payload)
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsIoT(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetCameraStream fetches WebRTC stream info for a camera.
func (c *Client) GetCameraStream(ctx context.Context, dev Device) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := map[string]any{
		"device_list": []map[string]any{
			{
				"device_id":    dev.MAC,
				"device_model": dev.ProductModel,
				"provider":     "webrtc",
				"parameters":   map[string]any{"use_trickle": true},
			},
		},
		"nonce": fmt.Sprintf("%d", c.auth.nowMillis()),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	sig := WebCreateSignature(string(body), c.auth.AccessToken())
	headers := map[string]string{
		"Content-Type":  "application/json",
		"appId":         WebAppID,
		"appInfo":       WebAppInfo,
		"access_token":  c.auth.AccessToken(),
		"Authorization": c.auth.AccessToken(),
		"signature2":    sig,
		"requestid":     fmt.Sprintf("%d", c.auth.nowUnix()%100000),
	}
	resp, err := c.auth.PostRaw(ctx, c.apiURL+"/app/v4/camera/get-streams", headers, string(body))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsStandard(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// MonitoringProfileActive sets the HMS home/away state.
func (c *Client) MonitoringProfileActive(ctx context.Context, hmsID string, home, away int) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	query := OliveCreateHMSPatchPayload(hmsID)
	sig := OliveCreateSignature(query, c.auth.AccessToken())
	headers := c.oliveHeaders(sig)
	headers["Authorization"] = c.auth.AccessToken()
	payload := []map[string]any{
		{"state": "home", "active": home},
		{"state": "away", "active": away},
	}
	resp, err := c.auth.PatchJSON(ctx, c.hmsURL+"/api/v1/monitoring/v1/profile/active", headers, stringMapToAny(query), payload)
	if err != nil {
		return err
	}
	return CheckErrorsHMS(c.auth, resp)
}

// GetPlanBindingListByUser fetches the user's HMS plan binding list.
func (c *Client) GetPlanBindingListByUser(ctx context.Context) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	payload := OliveCreateHMSPayload(c.auth.nowMillis())
	sig := OliveCreateSignature(payload, c.auth.AccessToken())
	resp, err := c.auth.Get(ctx, c.membershipURL+"/platform/v2/membership/get_plan_binding_list_by_user", c.oliveHeaders(sig), stringMapToAny(payload))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsHMS(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// DisableRemeAlarm cancels an active HMS emergency alarm.
func (c *Client) DisableRemeAlarm(ctx context.Context, hmsID string) error {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return err
	}
	headers := map[string]string{
		"Authorization": c.auth.AccessToken(),
	}
	payload := map[string]any{
		"hms_id":         hmsID,
		"remediation_id": "emergency",
	}
	resp, err := c.auth.DeleteJSON(ctx, c.hmsURL+"/api/v1/reme-alarm", headers, payload)
	if err != nil {
		return err
	}
	return CheckErrorsHMS(c.auth, resp)
}

// MonitoringProfileStateStatus fetches the current HMS state.
func (c *Client) MonitoringProfileStateStatus(ctx context.Context, hmsID string) (map[string]any, error) {
	if err := c.auth.RefreshIfShould(ctx); err != nil {
		return nil, err
	}
	query := OliveCreateHMSGetPayload(hmsID, c.auth.nowMillis())
	sig := OliveCreateSignature(query, c.auth.AccessToken())
	headers := c.oliveHeaders(sig)
	headers["Authorization"] = c.auth.AccessToken()
	headers["Content-Type"] = "application/json"
	resp, err := c.auth.Get(ctx, c.hmsURL+"/api/v1/monitoring/v1/profile/state-status", headers, stringMapToAny(query))
	if err != nil {
		return nil, err
	}
	if err := CheckErrorsHMS(c.auth, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func lockDeviceUUID(mac string) string {
	parts := strings.Split(mac, ".")
	return parts[len(parts)-1]
}

func stringMapToAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
