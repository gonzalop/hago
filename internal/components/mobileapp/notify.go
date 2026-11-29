package mobileapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	attrTitleDefault = "Home Assistant"
	cloudPushTimeout = 10 * time.Second

	attrPushRateLimits           = "rateLimits"
	attrPushRateLimitsSuccessful = "successful"
	attrPushRateLimitsMaximum    = "maximum"
	attrPushRateLimitsResetsAt   = "resetsAt"
	attrPushRateLimitsErrors     = "errors"
)

type mobileNotifyEntity struct {
	notify.Entity

	m     *MobileApp
	rt    *entryRuntime
	entry *configentries.Entry
}

func newMobileNotifyEntity(m *MobileApp, rt *entryRuntime, entry *configentries.Entry) *mobileNotifyEntity {
	reg := entry.Data()
	e := &mobileNotifyEntity{
		m:     m,
		rt:    rt,
		entry: entry,
	}
	e.Attr.UniqueID = new(strField(reg, attrDeviceID))
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.TranslationKey = entity.Set(new("notify"))
	e.Attr.Name = entity.Set[*string](nil)
	e.Attr.SupportedFeatures = new(notify.FeatureTitle)
	e.Attr.DeviceInfo = deviceInfoFromRegistration(reg)
	return e
}

func (m *MobileApp) setupNotifyPlatform(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
	webhookID := strField(entry.Data(), confWebhook)
	if !m.supportsPush(webhookID) {
		return nil
	}
	rt := m.runtimeForWebhook(webhookID)
	if rt == nil {
		return nil
	}
	return p.AddEntities(ctx, []entity.Entity{newMobileNotifyEntity(m, rt, entry)}, false, nil)
}

func (e *mobileNotifyEntity) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.rt.setNotifyEntity(e)
	return nil
}

func (e *mobileNotifyEntity) WillRemoveFromHass(_ context.Context) error {
	e.rt.clearNotifyEntity(e)
	return nil
}

func (e *mobileNotifyEntity) SendMessage(ctx context.Context, message string, title *string) error {
	data := pyval.DictOf(notify.AttrMessage, message)
	if title != nil {
		_ = data.Set(notify.AttrTitle, *title)
	}
	deviceName := e.entry.Title()
	reg := e.entry.Data()
	webhookID := strField(reg, confWebhook)

	if ch := e.m.pushChannelForWebhook(webhookID); ch != nil {
		ch.sendNotification(data, func(msg *pyval.Dict) {
			if err := e.m.sendRemoteNotification(context.Background(), deviceName, e.entry.Data(), msg); err != nil {
				e.m.log.Error("Fallback cloud push notification failed", "device", deviceName, "err", err)
			}
		})
		return nil
	}
	if hasPushURL(reg) {
		return e.m.sendCloudNotification(ctx, deviceName, reg, data)
	}
	return &core.TranslatedError{
		Tr: core.Translation{
			Domain:       Domain,
			Key:          "device_not_connected_for_local_push_notifications",
			Placeholders: map[string]string{"device_name": deviceName},
		},
	}
}

func (m *MobileApp) pushRegistrations() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string)
	for whID, rt := range m.entries {
		appData := dictField(rt.entry.Data(), attrAppData)
		if !appDataSupportsPush(appData) {
			continue
		}
		if devName := strField(rt.entry.Data(), attrDeviceName); devName != "" {
			out[devName] = whID
		}
	}
	return out
}

func (m *MobileApp) reloadNotifyServices() {
	if m.o.Hass == nil || m.o.Hass.Services == nil {
		return
	}
	desired := make(map[string]string)
	for devName, whID := range m.pushRegistrations() {
		svcName := slug.Slugify("mobile_app_"+devName, "_")
		if svcName != "" {
			desired[svcName] = whID
		}
	}

	m.notifyMu.Lock()
	defer m.notifyMu.Unlock()
	if m.registeredTargets == nil {
		m.registeredTargets = make(map[string]string)
	}

	// Sort service names so registration order on Services.Ordered() is deterministic.
	desiredNames := make([]string, 0, len(desired))
	for name := range desired {
		desiredNames = append(desiredNames, name)
	}
	sort.Strings(desiredNames)

	for _, svcName := range desiredNames {
		targetWH := desired[svcName]
		if cur, ok := m.registeredTargets[svcName]; ok && cur == targetWH {
			continue
		}
		name := svcName
		m.o.Hass.Services.Register(notify.Domain, name, &core.Service{
			Schema: validateNotifyServiceData,
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				return nil, m.callLegacyNotifyService(ctx, name, call)
			},
		})
		m.o.Hass.Services.SetDescription(notify.Domain, name, legacyNotifyDescription(name))
		m.registeredTargets[name] = targetWH
	}

	for svcName := range m.registeredTargets {
		if _, keep := desired[svcName]; !keep {
			delete(m.registeredTargets, svcName)
			m.o.Hass.Services.Remove(notify.Domain, svcName)
		}
	}
}

func (m *MobileApp) serviceForWebhook(webhookID string) string {
	m.notifyMu.Lock()
	defer m.notifyMu.Unlock()
	var match string
	for svcName, whID := range m.registeredTargets {
		if whID == webhookID && (match == "" || svcName < match) {
			match = svcName
		}
	}
	return match
}

func validateNotifyServiceData(data *pyval.Dict) (*pyval.Dict, error) {
	v, err := notify.ServiceSchema.Validate(data)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

func legacyNotifyDescription(targetName string) *pyval.Dict {
	var fields any = pyval.NewDict()
	if y := wsapi.ServicesYAML(notify.Domain); y != nil {
		if nRaw, ok := y.GetStr(notify.ServiceNotify); ok {
			if nd, ok := nRaw.(*pyval.Dict); ok {
				if f, ok := nd.GetStr("fields"); ok {
					fields = f
				}
			}
		}
	}
	return pyval.DictOf(
		"name", "Send a notification via "+targetName,
		"description", "This notification action is provided by a notification integration or notification group. To change where notifications are sent or which options are available, update that integration or group.",
		"fields", fields,
	)
}

func (m *MobileApp) callLegacyNotifyService(ctx context.Context, svcName string, call *core.ServiceCall) error {
	m.notifyMu.Lock()
	fixedTarget := m.registeredTargets[svcName]
	m.notifyMu.Unlock()

	msgRaw, _ := call.Data.GetStr(notify.AttrMessage)
	msg, _ := msgRaw.(string)
	payload := pyval.DictOf(notify.AttrMessage, msg)

	if tRaw, ok := call.Data.GetStr(notify.AttrTitle); ok && tRaw != nil {
		if ts, ok := tRaw.(string); ok && ts != attrTitleDefault {
			_ = payload.Set(notify.AttrTitle, ts)
		}
	}
	if dRaw, ok := call.Data.GetStr(notify.AttrData); ok && dRaw != nil {
		_ = payload.Set(notify.AttrData, dRaw)
	}

	var targets []string
	if fixedTarget != "" {
		targets = []string{fixedTarget}
	} else if tRaw, ok := call.Data.GetStr(notify.AttrTarget); ok && tRaw != nil {
		if list, ok := tRaw.(*pyval.List); ok {
			for _, it := range list.Items {
				if s, ok := it.(string); ok && s != "" {
					targets = append(targets, s)
				}
			}
		}
	}
	if len(targets) == 0 {
		for _, whID := range m.pushRegistrations() {
			targets = append(targets, whID)
		}
		sort.Strings(targets)
	}

	var failedTargets []string
	for _, target := range targets {
		rt := m.runtimeForWebhook(target)
		if rt == nil || strField(rt.entry.Data(), confWebhook) != target {
			failedTargets = append(failedTargets, target)
			continue
		}
		reg := rt.entry.Data()
		deviceName := rt.entry.Title()
		if ch := m.pushChannelForWebhook(target); ch != nil {
			ch.sendNotification(payload, func(msg *pyval.Dict) {
				if err := m.sendRemoteNotification(context.Background(), deviceName, rt.entry.Data(), msg); err != nil {
					m.log.Error("Fallback cloud push notification failed", "device", deviceName, "err", err)
				}
			})
			if ent := rt.getNotifyEntity(); ent != nil {
				ent.RecordNotification()
			}
			continue
		}
		if !hasPushURL(reg) {
			failedTargets = append(failedTargets, target)
			continue
		}
		if err := m.sendRemoteNotification(ctx, deviceName, reg, payload); err != nil {
			continue
		}
		if ent := rt.getNotifyEntity(); ent != nil {
			ent.RecordNotification()
		}
	}

	if len(failedTargets) > 0 {
		return &core.HomeAssistantError{
			Msg: "Device(s) with webhook id(s) " + strings.Join(failedTargets, ", ") + " not connected to local push notifications",
		}
	}
	return nil
}

func (m *MobileApp) sendRemoteNotification(ctx context.Context, deviceName string, reg *pyval.Dict, data *pyval.Dict) error {
	// shortcut: Apple Live Activity remote push token rewriting is not implemented.
	err := m.sendCloudNotification(ctx, deviceName, reg, data)
	if err != nil {
		var trErr *core.TranslatedError
		if errors.As(err, &trErr) && trErr.Tr.Key == "rate_limit_exceeded_sending_notification" {
			m.log.Warn(err.Error())
		} else {
			m.log.Error(err.Error())
		}
	}
	return err
}

func (m *MobileApp) sendCloudNotification(ctx context.Context, deviceName string, reg *pyval.Dict, data *pyval.Dict) error {
	if !m.o.AllowCloudPush {
		m.log.Warn("mobile_app cloud push relay is disabled; pass --mobile-app-push or set HAGO_MOBILE_APP_PUSH=1 to allow outbound requests", "device", deviceName)
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "error_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	}

	appData := dictField(reg, attrAppData)
	pushURL := strField(appData, attrPushURL)
	pushToken := strField(appData, attrPushToken)
	if pushURL == "" || pushToken == "" {
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "error_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	}

	regInfo := pyval.DictOf(
		attrAppID, strField(reg, attrAppID),
		attrAppVersion, strField(reg, attrAppVersion),
		confWebhook, strField(reg, confWebhook),
	)
	if osVer, ok := reg.GetStr(attrOSVersion); ok && osVer != nil {
		_ = regInfo.Set(attrOSVersion, osVer)
	}

	bodyDict := data.Copy()
	_ = bodyDict.Set(attrPushToken, pushToken)
	_ = bodyDict.Set("registration_info", regInfo)

	bodyBytes, err := pyval.Orjson(bodyDict)
	if err != nil {
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "error_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	}

	client := m.o.PushHTTPClient
	if client == nil {
		if err := validateCloudPushURL(pushURL); err != nil {
			m.log.Debug("Rejected cloud push URL", "device", deviceName, "url", pushURL, "err", err)
			return &core.TranslatedError{
				Tr: core.Translation{
					Domain:       Domain,
					Key:          "error_sending_notification",
					Placeholders: map[string]string{"device_name": deviceName},
				},
			}
		}
		client = defaultCloudPushClient
	}
	reqCtx, cancel := context.WithTimeout(ctx, cloudPushTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, pushURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "error_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return &core.TranslatedError{
				Tr: core.Translation{
					Domain:       Domain,
					Key:          "timeout_sending_notification",
					Placeholders: map[string]string{"device_name": deviceName},
				},
			}
		}
		m.log.Debug("Error sending notification to device", "device", deviceName, "url", pushURL, "err", err)
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "error_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var resDict *pyval.Dict
	if len(respBytes) > 0 {
		if parsed, perr := pyval.FromJSON(respBytes); perr == nil {
			resDict, _ = parsed.(*pyval.Dict)
		}
	}
	m.logRateLimits(deviceName, resDict)

	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusAccepted:
		return nil
	case http.StatusTooManyRequests:
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "rate_limit_exceeded_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	default:
		fallbackErr := "Unknown error"
		if resDict != nil {
			if em, ok := resDict.GetStr("errorMessage"); ok && em != nil {
				fallbackErr = pyval.Str(em)
			}
		}
		message := "Internal server error, please try again later: " + fallbackErr
		if resDict != nil {
			if mRaw, ok := resDict.GetStr("message"); ok && mRaw != nil {
				message = pyval.Str(mRaw)
				if message != "" && !strings.HasSuffix(message, ".") && !strings.HasSuffix(message, "?") && !strings.HasSuffix(message, "!") {
					message += "."
				}
				message += " This message is generated externally to Home Assistant."
			}
		}
		m.log.Debug("Error sending notification", "device", deviceName, "status", resp.StatusCode, "message", message)
		return &core.TranslatedError{
			Tr: core.Translation{
				Domain:       Domain,
				Key:          "error_sending_notification",
				Placeholders: map[string]string{"device_name": deviceName},
			},
		}
	}
}

func (m *MobileApp) logRateLimits(deviceName string, resp *pyval.Dict) {
	if resp == nil || !m.log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	rlRaw, ok := resp.GetStr(attrPushRateLimits)
	if !ok {
		return
	}
	rl, ok := rlRaw.(*pyval.Dict)
	if !ok || rl == nil {
		return
	}
	resetsStr := strField(rl, attrPushRateLimitsResetsAt)
	var resetsIn string
	if t, err := time.Parse(time.RFC3339, resetsStr); err == nil {
		now := time.Now().UTC()
		if m.o.Hass != nil {
			now = m.o.Hass.Now().UTC()
		}
		resetsIn = t.Sub(now).Truncate(time.Second).String()
	}
	sent, _ := rl.GetStr(attrPushRateLimitsSuccessful)
	allowed, _ := rl.GetStr(attrPushRateLimitsMaximum)
	errCount, _ := rl.GetStr(attrPushRateLimitsErrors)
	m.log.Debug("mobile_app push notification rate limits",
		"device", deviceName,
		"sent", sent,
		"allowed", allowed,
		"errors", errCount,
		"resets_in", resetsIn,
	)
}

func hasPushURL(reg *pyval.Dict) bool {
	appData := dictField(reg, attrAppData)
	if appData == nil {
		return false
	}
	v, ok := appData.GetStr(attrPushURL)
	return ok && v != nil && pyval.Str(v) != ""
}

func dictField(d *pyval.Dict, key string) *pyval.Dict {
	if d == nil {
		return nil
	}
	v, ok := d.GetStr(key)
	if !ok {
		return nil
	}
	out, _ := v.(*pyval.Dict)
	return out
}

func appDataSupportsPush(appData *pyval.Dict) bool {
	if appData == nil {
		return false
	}
	_, hasToken := appData.GetStr(attrPushToken)
	_, hasURL := appData.GetStr(attrPushURL)
	_, hasWS := appData.GetStr(attrPushWSChannel)
	return (hasToken && hasURL) || hasWS
}

var (
	cgnatPrefix  = netip.MustParsePrefix("100.64.0.0/10")
	thisNet4Pref = netip.MustParsePrefix("0.0.0.0/8")

	defaultCloudPushClient = newCloudPushClient()
)

func newCloudPushClient() *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	var tr *http.Transport
	if ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.DialContext = safePublicDialContext
	return &http.Client{
		Timeout:   cloudPushTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not allowed for cloud push")
		},
	}
}

func validateCloudPushURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid push_url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("push_url must use https scheme")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("push_url missing host")
	}
	if u.User != nil {
		return fmt.Errorf("push_url must not contain userinfo")
	}
	return nil
}

func isPublicPushIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsValid() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	if addr.Is4() && (cgnatPrefix.Contains(addr) || thisNet4Pref.Contains(addr)) {
		return false
	}
	return true
}

func safePublicDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %q", host)
	}
	for _, ipAddr := range ips {
		if !isPublicPushIP(ipAddr.IP) {
			return nil, fmt.Errorf("refusing cloud push connection to non-public address %s", ipAddr.IP)
		}
	}
	dialer := &net.Dialer{Timeout: cloudPushTimeout, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ipAddr := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}
