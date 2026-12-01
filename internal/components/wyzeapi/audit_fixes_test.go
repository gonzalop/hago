package wyzeapi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

func TestWyzeConfigFlow2FAReauthAndErrors(t *testing.T) {
	var mu sync.Mutex
	loginMode := "invalid_auth"
	twoFACodeOK := "654321"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		mode := loginMode
		mu.Unlock()

		switch r.URL.Path {
		case "/api/user/login", "/user/login":
			switch mode {
			case "invalid_auth":
				_ = json.NewEncoder(w).Encode(map[string]any{"errorCode": "1000", "msg": "bad creds"})
			case "2fa":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"mfa_options": []string{"TotpVerificationCode"},
					"mfa_details": map[string]any{"totp_apps": []map[string]any{{"app_id": "app1"}}},
				})
			case "2fa_verify":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["verification_code"] != twoFACodeOK {
					_ = json.NewEncoder(w).Encode(map[string]any{"errorCode": "1000", "msg": "bad 2fa"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-2fa", "refresh_token": "ref-2fa"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-ok", "refresh_token": "ref-ok"})
			}
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "1"})
		}
	}))
	defer srv.Close()

	h := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(h, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatal(err)
	}
	Register(Options{
		Hass:          h,
		ConfigEntries: ce,
		NewAuth: func(email, password, keyID, apiKey string) (*wyze.AuthLib, error) {
			return wyze.NewAuthLib(
				wyze.WithHTTPClient(srv.Client()),
				wyze.WithBaseURLs(srv.URL, srv.URL),
				wyze.WithCredentials(email, password, keyID, apiKey),
			)
		},
		NewClient: func(_ context.Context, _ *configentries.Entry, _ wyze.TokenCallback) (*wyze.Client, error) {
			return nil, errors.New("skip setup")
		},
	})
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })

	// 1. invalid_auth error on stepUser
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil || res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("init user flow: res=%+v err=%v", res, err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "alice@example.com",
		ConfPassword, "wrong",
		ConfKeyID, "k1",
		ConfAPIKey, "a1",
	))
	if err != nil || res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("invalid_auth step: res=%+v err=%v", res, err)
	}
	if baseErr, _ := res.Errors.GetStr("base"); baseErr != "invalid_auth" {
		t.Fatalf("errors.base = %v, want invalid_auth", baseErr)
	}

	// 2. 2FA flow: Login triggers 2fa step, wrong code fails, right code creates entry
	mu.Lock()
	loginMode = "2fa"
	mu.Unlock()
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "alice@example.com",
		ConfPassword, "secret",
		ConfKeyID, "k1",
		ConfAPIKey, "a1",
	))
	if err != nil || res.Type != flow.Form || res.StepID != "2fa" {
		t.Fatalf("expected 2fa form: res=%+v err=%v", res, err)
	}
	mu.Lock()
	loginMode = "2fa_verify"
	mu.Unlock()
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfAccessToken, "000000"))
	if err != nil || res.Type != flow.Form || res.StepID != "2fa" {
		t.Fatalf("bad 2fa code: res=%+v err=%v", res, err)
	}
	if baseErr, _ := res.Errors.GetStr("base"); baseErr != "invalid_auth" {
		t.Fatalf("2fa errors.base = %v, want invalid_auth", baseErr)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfAccessToken, twoFACodeOK))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("valid 2fa code: res=%+v err=%v", res, err)
	}

	// 3. already_configured abort when starting a second user flow
	mu.Lock()
	loginMode = "ok"
	mu.Unlock()
	res, err = ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "alice@example.com",
		ConfPassword, "secret",
		ConfKeyID, "k1",
		ConfAPIKey, "a1",
	))
	if err != nil || res.Type != flow.Abort || res.Reason != "already_configured" {
		t.Fatalf("duplicate flow: res=%+v err=%v, want abort/already_configured", res, err)
	}

	// 4. Reauth flow: wrong_account abort, then reauth_successful
	entries := ce.Entries(Domain, true, true)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	res, err = ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceReauth, "entry_id", entry.EntryID), nil)
	if err != nil || res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("reauth init: res=%+v err=%v", res, err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "bob@example.com",
		ConfPassword, "secret",
		ConfKeyID, "k1",
		ConfAPIKey, "a1",
	))
	if err != nil || res.Type != flow.Abort || res.Reason != "wrong_account" {
		t.Fatalf("reauth wrong_account: res=%+v err=%v", res, err)
	}

	res, err = ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceReauth, "entry_id", entry.EntryID), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "alice@example.com",
		ConfPassword, "new-secret",
		ConfKeyID, "k1",
		ConfAPIKey, "a1",
	))
	if err != nil || res.Type != flow.Abort || res.Reason != "reauth_successful" {
		t.Fatalf("reauth success: res=%+v err=%v", res, err)
	}
	if got := dataString(entry.Data(), ConfAccessToken); got != "tok-ok" {
		t.Fatalf("reauth did not update access_token: got %q", got)
	}
}

func TestWyzeConnectFromEntryAndSetupClassification(t *testing.T) {
	srv := newFakeWyzeServer(t)
	defer srv.srv.Close()

	// 1. connectFromEntry login path (no token) and refresh path (with token) + tokenCB
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(h, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatal(err)
	}

	var savedTokens []wyze.Token
	tokenCB := func(_ context.Context, tok wyze.Token) error {
		savedTokens = append(savedTokens, tok)
		return nil
	}

	eLogin, err := ce.Add(context.Background(), configentries.NewEntry{
		Domain: Domain,
		Title:  "u@example.com",
		Data: pyval.DictOf(
			ConfUsername, "u@example.com",
			ConfPassword, "p",
			ConfKeyID, "k",
			ConfAPIKey, "a",
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connectFromEntry(context.Background(), eLogin, tokenCB,
		wyze.WithHTTPClient(srv.srv.Client()),
		wyze.WithBaseURLs(srv.srv.URL, srv.srv.URL),
	); err != nil {
		t.Fatalf("connectFromEntry(login): %v", err)
	}

	_, _ = ce.Update(eLogin, configentries.Update{
		Data: pyval.DictOf(
			ConfUsername, "u@example.com",
			ConfPassword, "p",
			ConfKeyID, "k",
			ConfAPIKey, "a",
			ConfAccessToken, "old-tok",
			ConfRefreshToken, "old-ref",
			ConfRefreshTime, "1",
		),
	})
	if _, err := connectFromEntry(context.Background(), eLogin, tokenCB,
		wyze.WithHTTPClient(srv.srv.Client()),
		wyze.WithBaseURLs(srv.srv.URL, srv.srv.URL),
	); err != nil {
		t.Fatalf("connectFromEntry(refresh): %v", err)
	}
	if len(savedTokens) == 0 || savedTokens[len(savedTokens)-1].AccessToken != "tok-refreshed" {
		t.Fatalf("tokenCB not called with refreshed token: %+v", savedTokens)
	}

	// 2. Setup error classification + tokenCB persistence into entry.Data
	for _, tc := range []struct {
		name      string
		clientErr error
		wantState configentries.State
	}{
		{"auth_failed", &wyze.APIError{Kind: wyze.ErrAccessToken, Message: "expired"}, configentries.SetupError},
		{"not_ready", errors.New("network down"), configentries.SetupRetry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h2 := core.New(core.Options{ConfigDir: t.TempDir()})
			ce2 := configentries.New(h2, configentries.Options{})
			_ = ce2.Load()
			var capturedCB wyze.TokenCallback
			Register(Options{
				Hass:          h2,
				ConfigEntries: ce2,
				NewClient: func(_ context.Context, _ *configentries.Entry, cb wyze.TokenCallback) (*wyze.Client, error) {
					capturedCB = cb
					return nil, tc.clientErr
				},
			})
			h2.Start()
			t.Cleanup(func() { h2.Stop(context.Background()) })

			entry, err := ce2.Add(context.Background(), configentries.NewEntry{
				Domain: Domain,
				Title:  "ent-" + tc.name,
				Data:   pyval.NewDict(),
			})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = ce2.Setup(context.Background(), entry.EntryID)
			if st, _ := entry.State(); st != tc.wantState {
				t.Fatalf("entry state = %s, want %s", st, tc.wantState)
			}
			if capturedCB == nil {
				t.Fatal("tokenCB was not passed to NewClient")
			}
			if err := capturedCB(context.Background(), wyze.NewToken("persisted-tok", "persisted-ref", 12345)); err != nil {
				t.Fatalf("tokenCB: %v", err)
			}
			if got := dataString(entry.Data(), ConfAccessToken); got != "persisted-tok" {
				t.Fatalf("persisted access_token = %q, want persisted-tok", got)
			}
		})
	}
}

func TestWyzeLightControlColorMathAndCameraEvent(t *testing.T) {
	// 1. hexToHS / hsToHex round-trip & invalid input
	if _, ok := hexToHS("zzzzzz"); ok {
		t.Fatal("hexToHS accepted invalid hex")
	}
	hs, ok := hexToHS("ff0000")
	if !ok || math.Abs(hs[0]-0) > 1 || math.Abs(hs[1]-100) > 1 {
		t.Fatalf("hexToHS(ff0000) = %v, ok=%v", hs, ok)
	}
	if hex := hsToHex(120, 100); hex != "00ff00" {
		t.Fatalf("hsToHex(120, 100) = %q, want 00ff00", hex)
	}

	// 2. light.turn_on / light.turn_off against fakeWyzeServer
	srv := newFakeWyzeServer(t)
	h, ce, reg := setupWyzeTestEnv(t, srv)

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "user@example.com",
		ConfPassword, "secret",
		ConfKeyID, "key-1",
		ConfAPIKey, "api-1",
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("config flow failed: res=%+v err=%v", res, err)
	}
	ce.Wait()
	if entries := ce.Entries(Domain, false, false); len(entries) == 1 {
		t.Cleanup(func() { _, _ = ce.Unload(context.Background(), entries[0].EntryID) })
	}

	var bulbID string
	for _, ent := range reg.Entities.List() {
		if ent.Domain() == light.Domain && ent.UniqueID == "BULB1" {
			bulbID = ent.EntityID
			break
		}
	}
	if bulbID == "" {
		t.Fatal("BULB1 light entity not found")
	}
	waitForState(t, h, bulbID, "on")

	ctx := context.Background()
	if _, err := h.Services.Call(ctx, light.Domain, "turn_on", pyval.DictOf(
		"entity_id", bulbID,
		light.AttrBrightness, int64(128),
		light.AttrColorTempKelvin, int64(3500),
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_on: %v", err)
	}
	if _, err := h.Services.Call(ctx, light.Domain, "turn_off", pyval.DictOf(
		"entity_id", bulbID,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_off: %v", err)
	}

	srv.mu.Lock()
	bulbCalls := srv.bulbCalls
	srv.mu.Unlock()
	if bulbCalls < 2 {
		t.Fatalf("bulbCalls = %d, want >= 2", bulbCalls)
	}

	// 3. WyzeCameraEvent fired when camera receives a newer event timestamp
	evCh := make(chan *core.Event, 1)
	h.Bus.Listen(WyzeCameraEvent, func(ev *core.Event) {
		select {
		case evCh <- ev:
		default:
		}
	}, nil)

	camSwitch := &wyzeCameraPowerSwitch{
		hub: &hub{hass: h},
		dev: wyze.Camera{
			Device:      wyze.Device{MAC: "CAM1", Nickname: "Garage cam"},
			LastEventTS: 1000,
		},
		oldEventTS: 1000,
	}
	camSwitch.applyCamera(wyze.Camera{
		MAC: "CAM1", Nickname: "Garage cam",
		LastEventTS: 2000,
		LastEvent: &wyze.Event{
			EventTS: 2000,
			TagList: []any{101},
		},
	})
	select {
	case ev := <-evCh:
		if mac, _ := ev.Data.GetStr("device_mac"); mac != "CAM1" {
			t.Fatalf("camera event mac = %v, want CAM1", mac)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for wyze_camera_event")
	}
}
