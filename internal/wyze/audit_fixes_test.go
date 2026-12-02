package wyze

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEncryptDecryptInvalidKeyLength(t *testing.T) {
	for _, keyLen := range []int{24, 32} {
		key := strings.Repeat("k", keyLen)
		if _, err := Encrypt(key, "hello"); err == nil {
			t.Fatalf("Encrypt with %d-byte key succeeded, want error", keyLen)
		}
		ct := base64.StdEncoding.EncodeToString(make([]byte, 16))
		if _, err := Decrypt(key, ct); err == nil {
			t.Fatalf("Decrypt with %d-byte key succeeded, want error", keyLen)
		}
	}
}

func TestLogin2FAErrorAndEmptyToken(t *testing.T) {
	var respBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(respBody)
	}))
	defer srv.Close()

	a, err := NewAuthLib(WithBaseURLs(srv.URL, srv.URL), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	orig := Token{AccessToken: "keep-me", RefreshToken: "keep-refresh"}
	a.SetToken(orig)

	respBody = map[string]any{"errorCode": "1000", "msg": "bad code"}
	if _, err := a.Login2FA(context.Background(), "123456"); err == nil {
		t.Fatal("expected error for errorCode=1000")
	}
	if got, ok := a.Token(); !ok || got.AccessToken != "keep-me" {
		t.Fatalf("token was overwritten on API error: ok=%v %+v", ok, got)
	}

	respBody = map[string]any{"access_token": ""}
	if _, err := a.Login2FA(context.Background(), "123456"); err == nil {
		t.Fatal("expected error for empty access_token")
	}
	if got, ok := a.Token(); !ok || got.AccessToken != "keep-me" {
		t.Fatalf("token was overwritten on empty access_token: ok=%v %+v", ok, got)
	}
}

func TestSanitizeMapSlicesAndFields(t *testing.T) {
	in := map[string]any{
		"session_id":     "s1",
		"sms_session_id": "s2",
		"refreshToken":   "r1",
		"enr":            "e1",
		"items": []any{
			map[string]any{"enr": "nested-enr", "ok": "keep"},
		},
	}
	got := SanitizeMap(in)
	for _, k := range []string{"session_id", "sms_session_id", "refreshToken", "enr"} {
		if got[k] != "**Sanitized**" {
			t.Fatalf("%s = %v, want **Sanitized**", k, got[k])
		}
	}
	items := got["items"].([]any)
	first := items[0].(map[string]any)
	if first["enr"] != "**Sanitized**" || first["ok"] != "keep" {
		t.Fatalf("unexpected sanitized nested slice element: %+v", first)
	}
}

func TestRefreshEmptyAccessToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "1",
			"data": map[string]any{"access_token": "", "refresh_token": ""},
		})
	}))
	defer srv.Close()

	callbackCalled := false
	a, err := NewAuthLib(
		WithBaseURLs(srv.URL, srv.URL),
		WithHTTPClient(srv.Client()),
		WithTokenCallback(func(context.Context, Token) error {
			callbackCalled = true
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	orig := Token{AccessToken: "keep-access", RefreshToken: "keep-refresh"}
	a.SetToken(orig)

	err = a.Refresh(context.Background())
	if !errors.Is(err, ErrAccessToken) {
		t.Fatalf("Refresh err = %v, want ErrAccessToken", err)
	}
	if callbackCalled {
		t.Fatal("tokenCallback was called despite empty access_token")
	}
	if got, ok := a.Token(); !ok || got.AccessToken != "keep-access" || got.RefreshToken != "keep-refresh" {
		t.Fatalf("token overwritten on empty refresh: ok=%v %+v", ok, got)
	}
}

func TestSetToggleSignsJSONBody(t *testing.T) {
	var gotMethod, gotCT, gotSig string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		gotSig = r.Header.Get("signature2")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 200})
	}))
	defer srv.Close()

	a, err := NewAuthLib(WithBaseURLs(srv.URL, srv.URL), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	a.SetToken(Token{AccessToken: "tok-123", RefreshToken: "ref-123", RefreshTime: a.nowUnixFloat() + 3600})
	c := NewClient(a)
	c.subscriptionURL = srv.URL

	err = c.SetToggle(
		context.Background(),
		Device{MAC: "AABBCC", ProductModel: "HL_CAM4"},
		DeviceMgmtToggle{PageID: "page1", ToggleID: "tog1"},
		"1",
	)
	if err != nil {
		t.Fatalf("SetToggle failed: %v", err)
	}
	if gotMethod != http.MethodPut {
		t.Fatalf("method = %q, want PUT", gotMethod)
	}
	if gotCT != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotCT)
	}
	wantSig := OliveCreateSignature(string(gotBody), "tok-123")
	if gotSig != wantSig {
		t.Fatalf("signature2 = %q, want %q for body %s", gotSig, wantSig, string(gotBody))
	}
	var decoded map[string]any
	if err := json.Unmarshal(gotBody, &decoded); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
}

func TestLoginEmptyAccessToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer srv.Close()

	a, err := NewAuthLib(
		WithBaseURLs(srv.URL, srv.URL),
		WithHTTPClient(srv.Client()),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Login(context.Background(), "user@example.com", "pw", "kid", "akey"); !errors.Is(err, ErrAccessToken) {
		t.Fatalf("Login err = %v, want ErrAccessToken", err)
	}
	if tok, ok := a.Token(); ok || tok.AccessToken != "" {
		t.Fatalf("unexpected token stored on empty login response: ok=%v %+v", ok, tok)
	}
}

func TestUpdateSensorPropagatesGetUpdatedParamsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "2001", "msg": "token expired"})
	}))
	defer srv.Close()

	a, err := NewAuthLib(WithBaseURLs(srv.URL, srv.URL), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	a.SetToken(Token{AccessToken: "tok", RefreshToken: "ref", RefreshTime: a.nowUnixFloat() + 3600})
	c := NewClient(a)

	s := Sensor{MAC: "AABBCC", ProductModel: "WHSCL1", ProductType: string(DeviceTypeTemperatureHumidity)}
	if _, err := c.UpdateSensor(context.Background(), s); err == nil {
		t.Fatal("UpdateSensor succeeded despite GetUpdatedParams error, want error")
	}
}
