package mobileapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestPushChannelConfirmTimeoutAndTeardown(t *testing.T) {
	clk := core.NewManualClock(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{
		ConfigDir: t.TempDir(),
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:     clk,
		Timers:    clk,
	})
	m := &MobileApp{
		o:            Options{Hass: h},
		log:          h.Log,
		pushChannels: make(map[string]*pushChannel),
	}

	// 1. Channel without support_confirm delivers directly without hass_confirm_id.
	var mu sync.Mutex
	var sent []*pyval.Dict
	chNoConfirm := newPushChannel(m, "wh1", false, func(d *pyval.Dict) {
		mu.Lock()
		sent = append(sent, d)
		mu.Unlock()
	})
	m.registerPushChannel("wh1", chNoConfirm)
	var fbCalled atomic.Int32
	chNoConfirm.sendNotification(pyval.DictOf("message", "no-confirm"), func(*pyval.Dict) {
		fbCalled.Add(1)
	})
	clk.Advance(20 * time.Second)
	if fbCalled.Load() != 0 {
		t.Fatalf("fallback called for support_confirm=false")
	}
	if len(sent) != 1 {
		t.Fatalf("sent count = %d, want 1", len(sent))
	}
	if _, hasCID := sent[0].GetStr("hass_confirm_id"); hasCID {
		t.Fatalf("unexpected hass_confirm_id on unconfirmed channel")
	}

	// 2. Channel with support_confirm=true: confirm before timeout prevents fallback.
	sent = nil
	chConfirm := newPushChannel(m, "wh2", true, func(d *pyval.Dict) {
		mu.Lock()
		sent = append(sent, d)
		mu.Unlock()
	})
	m.registerPushChannel("wh2", chConfirm)

	fbCh := make(chan *pyval.Dict, 2)
	chConfirm.sendNotification(pyval.DictOf("message", "confirmed"), func(d *pyval.Dict) {
		fbCh <- d
	})
	mu.Lock()
	if len(sent) != 1 {
		mu.Unlock()
		t.Fatalf("sent count = %d, want 1", len(sent))
	}
	cidRaw, ok := sent[0].GetStr("hass_confirm_id")
	mu.Unlock()
	if !ok {
		t.Fatal("missing hass_confirm_id")
	}
	cid := pyval.Str(cidRaw)
	if !chConfirm.confirm(cid) {
		t.Fatal("confirm returned false")
	}
	if chConfirm.confirm(cid) {
		t.Fatal("duplicate confirm returned true")
	}
	clk.Advance(15 * time.Second)
	select {
	case unexpected := <-fbCh:
		t.Fatalf("unexpected fallback after confirm: %v", unexpected)
	default:
	}

	// 3. Unconfirmed notification times out after pushConfirmTimeout -> fallback + teardown.
	sent = nil
	chConfirm.sendNotification(pyval.DictOf("message", "timed-out", "title", "Alert"), func(d *pyval.Dict) {
		fbCh <- d
	})
	clk.Advance(pushConfirmTimeout + time.Millisecond)

	select {
	case fb := <-fbCh:
		msg, _ := fb.GetStr("message")
		if msg != "timed-out" {
			t.Fatalf("fallback message = %v, want timed-out", msg)
		}
		if _, hasCID := fb.GetStr("hass_confirm_id"); hasCID {
			t.Fatalf("fallback payload leaked hass_confirm_id")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback after pushConfirmTimeout")
	}
	if m.pushChannelForWebhook("wh2") != nil {
		t.Fatal("channel still registered after confirm timeout teardown")
	}

	// 4. Explicit teardown while confirm pending cancels timer and runs fallback.
	ch3 := newPushChannel(m, "wh3", true, func(*pyval.Dict) {})
	m.registerPushChannel("wh3", ch3)
	ch3.sendNotification(pyval.DictOf("message", "teardown-msg"), func(d *pyval.Dict) {
		fbCh <- d
	})
	ch3.teardown()
	select {
	case fb := <-fbCh:
		msg, _ := fb.GetStr("message")
		if msg != "teardown-msg" {
			t.Fatalf("teardown fallback message = %v, want teardown-msg", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for teardown fallback")
	}
	if m.pushChannelForWebhook("wh3") != nil {
		t.Fatal("channel still registered after teardown")
	}
}

func TestCloudNotificationHTTP(t *testing.T) {
	var hits atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusOK)

	var lastMu sync.Mutex
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		lastMu.Lock()
		lastBody = decoded
		lastMu.Unlock()

		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(`{"rateLimits":{"successful":1,"maximum":500,"errors":0,"resetsAt":"2026-05-02T00:00:00Z"}}`))
	}))
	defer srv.Close()

	reg := pyval.DictOf(
		attrAppID, "io.homeassistant.companion",
		attrAppVersion, "2025.5",
		attrOSVersion, "15",
		confWebhook, "wh-cloud",
		attrAppData, pyval.DictOf(
			attrPushURL, srv.URL,
			attrPushToken, "fcm-tok-123",
		),
	)
	payload := pyval.DictOf("message", "Hello", "title", "Door")

	// Disabled by default: must not perform outbound HTTP request.
	mDisabled := &MobileApp{
		o:   Options{AllowCloudPush: false},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	err := mDisabled.sendCloudNotification(context.Background(), "Pixel", reg, payload)
	if err == nil {
		t.Fatal("expected error when AllowCloudPush is false")
	}
	if hits.Load() != 0 {
		t.Fatalf("cloud relay hit %d times while disabled", hits.Load())
	}

	// Enabled: sends JSON payload with push_token + registration_info.
	mEnabled := &MobileApp{
		o:   Options{AllowCloudPush: true, PushHTTPClient: srv.Client()},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := mEnabled.sendCloudNotification(context.Background(), "Pixel", reg, payload); err != nil {
		t.Fatalf("sendCloudNotification failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
	lastMu.Lock()
	ri, _ := lastBody["registration_info"].(map[string]any)
	if lastBody["push_token"] != "fcm-tok-123" || lastBody["message"] != "Hello" || lastBody["title"] != "Door" {
		lastMu.Unlock()
		t.Fatalf("unexpected relay body: %#v", lastBody)
	}
	if ri["app_id"] != "io.homeassistant.companion" || ri["webhook_id"] != "wh-cloud" || ri["os_version"] != "15" {
		lastMu.Unlock()
		t.Fatalf("unexpected registration_info: %#v", ri)
	}
	lastMu.Unlock()

	// HTTP 429 maps to rate_limit_exceeded_sending_notification TranslatedError.
	status.Store(http.StatusTooManyRequests)
	err = mEnabled.sendCloudNotification(context.Background(), "Pixel", reg, payload)
	var trErr *core.TranslatedError
	if !errors.As(err, &trErr) || trErr.Tr.Key != "rate_limit_exceeded_sending_notification" {
		t.Fatalf("got err = %v, want rate_limit_exceeded_sending_notification TranslatedError", err)
	}
}

func TestCloudPushSSRFGuards(t *testing.T) {
	if err := validateCloudPushURL("https://mobile-apps.home-assistant.io/api/sendPushNotification"); err != nil {
		t.Fatalf("valid https URL rejected: %v", err)
	}
	for _, bad := range []string{
		"http://mobile-apps.home-assistant.io/api/sendPushNotification",
		"file:///etc/passwd",
		"https://user:pass@mobile-apps.home-assistant.io/push",
		"https:///no-host",
	} {
		if err := validateCloudPushURL(bad); err == nil {
			t.Errorf("validateCloudPushURL(%q) = nil, want error", bad)
		}
	}

	nonPublic := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"fe80::1",
		"fc00::1",
		"100.64.0.1",
		"0.0.0.0",
		"::",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
	}
	for _, s := range nonPublic {
		if isPublicPushIP(net.ParseIP(s)) {
			t.Errorf("isPublicPushIP(%s) = true, want false", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !isPublicPushIP(net.ParseIP(s)) {
			t.Errorf("isPublicPushIP(%s) = false, want true", s)
		}
	}

	// Default client must reject redirects.
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/redirect", nil)
	if err := defaultCloudPushClient.CheckRedirect(req, []*http.Request{req}); err == nil {
		t.Fatal("expected defaultCloudPushClient to reject redirects")
	}

	// Default client (PushHTTPClient == nil) must refuse local HTTPS server (loopback SSRF).
	var hits atomic.Int32
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()

	m := &MobileApp{
		o:   Options{AllowCloudPush: true},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	reg := pyval.DictOf(
		attrAppID, "io.homeassistant.companion",
		attrAppVersion, "2025.6.0",
		confWebhook, "wh-ssrf",
		attrAppData, pyval.DictOf(
			attrPushToken, "tok",
			attrPushURL, tlsSrv.URL,
		),
	)
	if err := m.sendCloudNotification(context.Background(), "Pixel", reg, pyval.DictOf("message", "hi")); err == nil {
		t.Fatal("expected loopback push_url to be rejected")
	}
	if hits.Load() != 0 {
		t.Fatalf("loopback server was hit %d times, want 0", hits.Load())
	}
}
