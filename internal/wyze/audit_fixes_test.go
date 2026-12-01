package wyze

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
