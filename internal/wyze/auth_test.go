package wyze

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTLSConfigLoadsWyzeCA(t *testing.T) {
	cfg, err := TLSConfig()
	if err != nil {
		t.Fatalf("TLSConfig: %v", err)
	}
	if cfg == nil || cfg.RootCAs == nil {
		t.Fatal("expected non-nil TLSConfig with RootCAs")
	}
}

func TestLoginSuccessAndCallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/user/login" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("keyid") != "kid" || r.Header.Get("apikey") != "akey" {
			t.Errorf("missing key headers")
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["email"] != "user@example.com" || body["password"] != CreatePassword("secret") {
			t.Errorf("unexpected login body: %#v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc1",
			"refresh_token": "ref1",
		})
	}))
	defer srv.Close()

	var cbTok Token
	auth, err := NewAuthLib(
		WithHTTPClient(srv.Client()),
		WithBaseURLs(srv.URL, srv.URL),
		WithTokenCallback(func(_ context.Context, tok Token) error {
			cbTok = tok
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	tok, err := auth.Login(context.Background(), "user@example.com", "secret", "kid", "akey")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if tok.AccessToken != "acc1" || tok.RefreshToken != "ref1" {
		t.Fatalf("unexpected token: %#v", tok)
	}
	if cbTok.AccessToken != "acc1" {
		t.Fatalf("token callback not invoked: %#v", cbTok)
	}
}

func TestLoginErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		errCode  int
		wantKind error
	}{
		{"access_token_error", 1000, ErrAccessToken},
		{"unknown_error", 9999, ErrUnknownAPI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"errorCode": tc.errCode, "msg": "fail"})
			}))
			defer srv.Close()

			auth, _ := NewAuthLib(WithHTTPClient(srv.Client()), WithBaseURLs(srv.URL, srv.URL))
			_, err := auth.Login(context.Background(), "u", "p", "k", "a")
			if !errors.Is(err, tc.wantKind) {
				t.Fatalf("Login err = %v, want %v", err, tc.wantKind)
			}
		})
	}
}

func TestLogin2FATOTPAndSMS(t *testing.T) {
	t.Run("TOTP", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/user/login":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"mfa_options": []string{"TotpVerificationCode"},
					"mfa_details": map[string]any{
						"totp_apps": []map[string]any{{"app_id": "totp_app_1"}},
					},
				})
			case "/user/login":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["mfa_type"] != "TotpVerificationCode" || body["verification_id"] != "totp_app_1" || body["verification_code"] != "123456" {
					t.Errorf("unexpected 2fa body: %#v", body)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acc2", "refresh_token": "ref2"})
			default:
				t.Errorf("unexpected path %q", r.URL.Path)
			}
		}))
		defer srv.Close()

		auth, _ := NewAuthLib(WithHTTPClient(srv.Client()), WithBaseURLs(srv.URL, srv.URL))
		_, err := auth.Login(context.Background(), "u", "p", "k", "a")
		if !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("Login err = %v, want ErrTwoFactorRequired", err)
		}
		if auth.TwoFactorType() != "TOTP" || auth.VerificationID() != "totp_app_1" {
			t.Fatalf("unexpected 2fa state: %q %q", auth.TwoFactorType(), auth.VerificationID())
		}

		tok, err := auth.Login2FA(context.Background(), "123456")
		if err != nil || tok.AccessToken != "acc2" {
			t.Fatalf("Login2FA = %#v, %v", tok, err)
		}
	})

	t.Run("SMS", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/user/login":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"mfa_options":    []string{"PrimaryPhone"},
					"sms_session_id": "sms_sess_0",
					"user_id":        "uid_1",
				})
			case "/user/login/sendSmsCode":
				_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "sms_sess_1"})
			case "/user/login":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["mfa_type"] != "PrimaryPhone" || body["verification_id"] != "sms_sess_1" {
					t.Errorf("unexpected sms 2fa body: %#v", body)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acc3", "refresh_token": "ref3"})
			}
		}))
		defer srv.Close()

		auth, _ := NewAuthLib(WithHTTPClient(srv.Client()), WithBaseURLs(srv.URL, srv.URL))
		_, err := auth.Login(context.Background(), "u", "p", "k", "a")
		if !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("Login err = %v, want ErrTwoFactorRequired", err)
		}
		if auth.TwoFactorType() != "SMS" || auth.SessionID() != "sms_sess_1" {
			t.Fatalf("unexpected sms 2fa state: %q %q", auth.TwoFactorType(), auth.SessionID())
		}
		tok, err := auth.Login2FA(context.Background(), "654321")
		if err != nil || tok.AccessToken != "acc3" {
			t.Fatalf("Login2FA = %#v, %v", tok, err)
		}
	})
}

func TestRefreshIfShouldSingleFlight(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/user/refresh_token" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		calls.Add(1)
		time.Sleep(15 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "1",
			"data": map[string]any{"access_token": "new_acc", "refresh_token": "new_ref"},
		})
	}))
	defer srv.Close()

	now := time.Unix(2000000, 0)
	expired := Token{AccessToken: "old_acc", RefreshToken: "old_ref", RefreshTime: float64(now.Unix() - 10)}
	var cbCount atomic.Int32
	auth, _ := NewAuthLib(
		WithHTTPClient(srv.Client()),
		WithBaseURLs(srv.URL, srv.URL),
		WithToken(expired),
		WithNow(func() time.Time { return now }),
		WithTokenCallback(func(_ context.Context, _ Token) error {
			cbCount.Add(1)
			return nil
		}),
	)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := auth.RefreshIfShould(context.Background()); err != nil {
				t.Errorf("RefreshIfShould: %v", err)
			}
		})
	}
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("refresh endpoint called %d times, want 1", calls.Load())
	}
	if cbCount.Load() != 1 {
		t.Fatalf("token callback called %d times, want 1", cbCount.Load())
	}
	tok, _ := auth.Token()
	if tok.AccessToken != "new_acc" || tok.RefreshToken != "new_ref" || tok.Expired {
		t.Fatalf("unexpected token after refresh: %#v", tok)
	}
}

func TestErrorCheckers(t *testing.T) {
	auth, _ := NewAuthLib(WithToken(NewToken("a", "r", 0)))

	// Standard
	if err := CheckErrorsStandard(auth, map[string]any{"code": "1"}); err != nil {
		t.Errorf("standard success: %v", err)
	}
	if err := CheckErrorsStandard(auth, map[string]any{"code": "3019", "msg": "offline"}); err != nil {
		t.Errorf("standard offline: %v", err)
	}
	if err := CheckErrorsStandard(auth, map[string]any{"code": "1001", "msg": "bad"}); !errors.Is(err, ErrParameter) {
		t.Errorf("standard param: %v", err)
	}
	if err := CheckErrorsStandard(auth, map[string]any{"code": "2001", "msg": "expired"}); !errors.Is(err, ErrAccessToken) {
		t.Errorf("standard token: %v", err)
	}
	if tok, _ := auth.Token(); !tok.Expired {
		t.Errorf("expected token to be marked expired")
	}
	if err := CheckErrorsStandard(auth, map[string]any{"code": "9999", "msg": "unknown"}); !errors.Is(err, ErrUnknownAPI) {
		t.Errorf("standard unknown: %v", err)
	}

	// Lock
	if err := CheckErrorsLock(auth, map[string]any{"ErrNo": 0}); err != nil {
		t.Errorf("lock success: %v", err)
	}
	if err := CheckErrorsLock(auth, map[string]any{"ErrNo": 1, "code": "1001"}); !errors.Is(err, ErrParameter) {
		t.Errorf("lock param: %v", err)
	}
	if err := CheckErrorsLock(auth, map[string]any{"ErrNo": 1, "code": "2001"}); !errors.Is(err, ErrAccessToken) {
		t.Errorf("lock token: %v", err)
	}
	if err := CheckErrorsLock(auth, map[string]any{"ErrNo": 1, "code": "9999"}); !errors.Is(err, ErrUnknownAPI) {
		t.Errorf("lock unknown: %v", err)
	}

	// DeviceMgmt
	if err := CheckErrorsDeviceMgmt(auth, map[string]any{"status": 200}); err != nil {
		t.Errorf("devicemgmt success: %v", err)
	}
	if err := CheckErrorsDeviceMgmt(auth, map[string]any{
		"status":   401,
		"response": map[string]any{"errors": []any{map[string]any{"message": "InvalidTokenError>"}}},
	}); !errors.Is(err, ErrAccessToken) {
		t.Errorf("devicemgmt token: %v", err)
	}
	if err := CheckErrorsDeviceMgmt(auth, map[string]any{"status": 500}); !errors.Is(err, ErrUnknownAPI) {
		t.Errorf("devicemgmt unknown: %v", err)
	}

	// IoT
	if err := CheckErrorsIoT(auth, map[string]any{"code": 1}); err != nil {
		t.Errorf("iot success: %v", err)
	}
	if err := CheckErrorsIoT(auth, map[string]any{"code": "2001"}); !errors.Is(err, ErrAccessToken) {
		t.Errorf("iot token: %v", err)
	}
	if err := CheckErrorsIoT(auth, map[string]any{"code": 9999}); !errors.Is(err, ErrUnknownAPI) {
		t.Errorf("iot unknown: %v", err)
	}

	// HMS
	if err := CheckErrorsHMS(auth, map[string]any{"message": "ok"}); err != nil {
		t.Errorf("hms success: %v", err)
	}
	if err := CheckErrorsHMS(auth, map[string]any{"message": nil}); !errors.Is(err, ErrAccessToken) {
		t.Errorf("hms token: %v", err)
	}
}

func TestSanitizeMapDoesNotMutateInput(t *testing.T) {
	orig := map[string]any{
		"email": "a@b.com",
		"nested": map[string]any{
			"access_token": "secret",
			"safe":         "ok",
		},
	}
	san := SanitizeMap(orig)
	if san["email"] != "**Sanitized**" {
		t.Errorf("expected sanitized email, got %v", san["email"])
	}
	if orig["email"] != "a@b.com" {
		t.Errorf("SanitizeMap mutated caller map")
	}
	nested := san["nested"].(map[string]any)
	if nested["access_token"] != "**Sanitized**" || nested["safe"] != "ok" {
		t.Errorf("unexpected nested sanitized map: %#v", nested)
	}
}
