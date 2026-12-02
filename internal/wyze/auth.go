package wyze

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

//go:embed wyze_api_ca.pem
var wyzeAPICAPEM []byte

var (
	tlsOnce   sync.Once
	tlsCfg    *tls.Config
	tlsCfgErr error
)

// TLSConfig returns a cached TLS configuration trusting system CAs plus Wyze's bundled CA.
func TLSConfig() (*tls.Config, error) {
	tlsOnce.Do(func() {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(wyzeAPICAPEM) {
			tlsCfgErr = fmt.Errorf("wyze: failed to parse embedded wyze_api_ca.pem")
			return
		}
		tlsCfg = &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    pool,
		}
	})
	if tlsCfgErr != nil {
		return nil, tlsCfgErr
	}
	return tlsCfg.Clone(), nil
}

// RefreshInterval is the number of seconds (23h) before proactive token refresh.
const RefreshInterval = 82800.0

// Token holds Wyze OAuth access and refresh tokens plus expiration metadata.
type Token struct {
	AccessToken  string
	RefreshToken string
	RefreshTime  float64
	Expired      bool
}

// NewToken creates a Token with RefreshTime set to now + RefreshInterval when refreshTime <= 0.
func NewToken(accessToken, refreshToken string, refreshTime float64) Token {
	if refreshTime <= 0 {
		refreshTime = float64(time.Now().UnixNano())/1e9 + RefreshInterval
	}
	return Token{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		RefreshTime:  refreshTime,
	}
}

// TokenCallback is invoked whenever Login, Login2FA, or Refresh obtains a new token.
type TokenCallback func(ctx context.Context, tok Token) error

// AuthOption configures an AuthLib instance.
type AuthOption func(*AuthLib)

// WithHTTPClient overrides the underlying HTTP client (useful for tests).
func WithHTTPClient(c *http.Client) AuthOption {
	return func(a *AuthLib) { a.httpClient = c }
}

// WithToken sets an initial Token.
func WithToken(t Token) AuthOption {
	return func(a *AuthLib) {
		tok := t
		a.token = &tok
	}
}

// WithTokenCallback registers a callback invoked on token updates.
func WithTokenCallback(cb TokenCallback) AuthOption {
	return func(a *AuthLib) { a.tokenCallback = cb }
}

// WithCredentials sets initial username/password/API key credentials.
func WithCredentials(username, password, keyID, apiKey string) AuthOption {
	return func(a *AuthLib) {
		a.username = username
		a.password = password
		a.keyID = keyID
		a.apiKey = apiKey
	}
}

// WithPhoneID overrides the generated Phone-Id UUID.
func WithPhoneID(id string) AuthOption {
	return func(a *AuthLib) { a.phoneID = id }
}

// WithNow overrides the clock (useful for tests).
func WithNow(fn func() time.Time) AuthOption {
	return func(a *AuthLib) { a.now = fn }
}

// WithLogger sets an optional slog.Logger for sanitized debug logging.
func WithLogger(l *slog.Logger) AuthOption {
	return func(a *AuthLib) { a.logger = l }
}

// WithBaseURLs overrides the auth and primary API base URLs (useful for tests).
func WithBaseURLs(authURL, apiURL string) AuthOption {
	return func(a *AuthLib) {
		if authURL != "" {
			a.authURL = strings.TrimRight(authURL, "/")
		}
		if apiURL != "" {
			a.apiURL = strings.TrimRight(apiURL, "/")
		}
	}
}

// AuthLib manages Wyze authentication, token refresh, and authenticated HTTP requests.
type AuthLib struct {
	mu        sync.RWMutex
	refreshMu sync.Mutex

	username       string
	password       string
	keyID          string
	apiKey         string
	token          *Token
	sessionID      string
	verificationID string
	twoFactorType  string

	phoneID       string
	authURL       string
	apiURL        string
	httpClient    *http.Client
	tokenCallback TokenCallback
	now           func() time.Time
	logger        *slog.Logger
}

// NewAuthLib creates an AuthLib configured with the given options.
func NewAuthLib(opts ...AuthOption) (*AuthLib, error) {
	a := &AuthLib{
		phoneID: newUUIDv4(),
		authURL: DefaultAuthURL,
		apiURL:  DefaultAPIURL,
		now:     time.Now,
	}
	for _, opt := range opts {
		opt(a)
	}
	if a.httpClient == nil {
		cfg, err := TLSConfig()
		if err != nil {
			return nil, err
		}
		a.httpClient = &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:     cfg,
				MaxIdleConns:        16,
				IdleConnTimeout:     90 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		}
	}
	return a, nil
}

// PhoneID returns the phone ID used in Wyze API requests.
func (a *AuthLib) PhoneID() string {
	return a.phoneID
}

// TwoFactorType returns "TOTP", "SMS", or "" after a 2FA login challenge.
func (a *AuthLib) TwoFactorType() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.twoFactorType
}

// SessionID returns the SMS 2FA session ID.
func (a *AuthLib) SessionID() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sessionID
}

// VerificationID returns the TOTP 2FA verification ID.
func (a *AuthLib) VerificationID() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.verificationID
}

// Token returns a copy of the current token, if any.
func (a *AuthLib) Token() (Token, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.token == nil {
		return Token{}, false
	}
	return *a.token, true
}

// AccessToken returns the current access token string.
func (a *AuthLib) AccessToken() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.token == nil {
		return ""
	}
	return a.token.AccessToken
}

// SetToken replaces the current token.
func (a *AuthLib) SetToken(t Token) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tok := t
	a.token = &tok
}

// MarkExpired marks the current token as expired so the next request refreshes it.
func (a *AuthLib) MarkExpired() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != nil {
		a.token.Expired = true
	}
}

func (a *AuthLib) nowUnixFloat() float64 {
	return float64(a.now().UnixNano()) / 1e9
}

func (a *AuthLib) nowUnix() int64 {
	return a.now().Unix()
}

func (a *AuthLib) nowMillis() int64 {
	return a.now().UnixMilli()
}

// ShouldRefresh reports whether the current token has reached its refresh time.
func (a *AuthLib) ShouldRefresh() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.token == nil {
		return false
	}
	return a.nowUnixFloat() >= a.token.RefreshTime
}

func (a *AuthLib) needsRefresh() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.token == nil {
		return false
	}
	return a.token.Expired || a.nowUnixFloat() >= a.token.RefreshTime
}

// RefreshIfShould proactively refreshes the token if expired or past RefreshTime.
func (a *AuthLib) RefreshIfShould(ctx context.Context) error {
	if !a.needsRefresh() {
		return nil
	}
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if !a.needsRefresh() {
		return nil
	}
	return a.Refresh(ctx)
}

// Login authenticates with email, plaintext password, key ID, and API key.
func (a *AuthLib) Login(ctx context.Context, username, password, keyID, apiKey string) (Token, error) {
	hashed := CreatePassword(password)
	a.mu.Lock()
	a.username = username
	a.password = hashed
	a.keyID = keyID
	a.apiKey = apiKey
	a.mu.Unlock()

	payload := map[string]any{
		"email":    username,
		"password": hashed,
	}
	headers := map[string]string{
		"keyid":      keyID,
		"apikey":     apiKey,
		"User-Agent": "wyzeapy",
	}

	resp, err := a.PostJSON(ctx, a.authURL+"/api/user/login", headers, payload)
	if err != nil {
		return Token{}, err
	}

	if ec, ok := resp["errorCode"]; ok && ec != nil {
		codeStr := strVal(ec)
		if codeStr == "1000" {
			return Token{}, &APIError{Kind: ErrAccessToken, Code: codeStr, Message: strVal(resp["msg"])}
		}
		return Token{}, &APIError{Kind: ErrUnknownAPI, Code: codeStr, Message: strVal(resp["msg"])}
	}

	if mfaOpts, ok := resp["mfa_options"].([]any); ok && len(mfaOpts) > 0 {
		for _, opt := range mfaOpts {
			if strVal(opt) == "TotpVerificationCode" {
				var appID string
				if details, ok := resp["mfa_details"].(map[string]any); ok {
					if apps, ok := details["totp_apps"].([]any); ok && len(apps) > 0 {
						if first, ok := apps[0].(map[string]any); ok {
							appID = strVal(first["app_id"])
						}
					}
				}
				a.mu.Lock()
				a.twoFactorType = "TOTP"
				a.verificationID = appID
				a.mu.Unlock()
				return Token{}, ErrTwoFactorRequired
			}
		}
		for _, opt := range mfaOpts {
			if strVal(opt) == "PrimaryPhone" {
				form := map[string]string{
					"mfaPhoneType": "Primary",
					"sessionId":    strVal(resp["sms_session_id"]),
					"userId":       strVal(resp["user_id"]),
				}
				smsResp, err := a.PostForm(ctx, a.authURL+"/user/login/sendSmsCode", headers, form)
				if err != nil {
					return Token{}, err
				}
				a.mu.Lock()
				a.twoFactorType = "SMS"
				a.sessionID = strVal(smsResp["session_id"])
				a.mu.Unlock()
				return Token{}, ErrTwoFactorRequired
			}
		}
	}

	accessToken := strVal(resp["access_token"])
	if accessToken == "" {
		return Token{}, &APIError{Kind: ErrAccessToken, Message: "missing access_token in login response"}
	}
	tok := Token{
		AccessToken:  accessToken,
		RefreshToken: strVal(resp["refresh_token"]),
		RefreshTime:  a.nowUnixFloat() + RefreshInterval,
	}
	a.SetToken(tok)
	if a.tokenCallback != nil {
		if err := a.tokenCallback(ctx, tok); err != nil {
			return tok, err
		}
	}
	return tok, nil
}

// Login2FA completes a two-factor authentication flow using the 6-digit code.
func (a *AuthLib) Login2FA(ctx context.Context, verificationCode string) (Token, error) {
	a.mu.RLock()
	username := a.username
	password := a.password
	twoFactorType := a.twoFactorType
	verificationID := a.verificationID
	sessionID := a.sessionID
	a.mu.RUnlock()

	headers := map[string]string{
		"Phone-Id":   a.phoneID,
		"User-Agent": AppInfo,
		"X-API-Key":  APIKey,
	}

	var payload map[string]any
	if twoFactorType == "TOTP" {
		payload = map[string]any{
			"email":             username,
			"password":          password,
			"mfa_type":          "TotpVerificationCode",
			"verification_id":   verificationID,
			"verification_code": verificationCode,
		}
	} else {
		payload = map[string]any{
			"email":             username,
			"password":          password,
			"mfa_type":          "PrimaryPhone",
			"verification_id":   sessionID,
			"verification_code": verificationCode,
		}
	}

	resp, err := a.PostJSON(ctx, a.authURL+"/user/login", headers, payload)
	if err != nil {
		return Token{}, err
	}

	if ec, ok := resp["errorCode"]; ok && ec != nil {
		codeStr := strVal(ec)
		if codeStr == "1000" {
			return Token{}, &APIError{Kind: ErrAccessToken, Code: codeStr, Message: strVal(resp["msg"])}
		}
		return Token{}, &APIError{Kind: ErrUnknownAPI, Code: codeStr, Message: strVal(resp["msg"])}
	}

	accessToken := strVal(resp["access_token"])
	if accessToken == "" {
		return Token{}, &APIError{Kind: ErrAccessToken, Message: "missing access_token in 2FA response"}
	}
	tok := Token{
		AccessToken:  accessToken,
		RefreshToken: strVal(resp["refresh_token"]),
		RefreshTime:  a.nowUnixFloat() + RefreshInterval,
	}
	a.SetToken(tok)
	if a.tokenCallback != nil {
		if err := a.tokenCallback(ctx, tok); err != nil {
			return tok, err
		}
	}
	return tok, nil
}

// Refresh exchanges the refresh token for a new access token.
func (a *AuthLib) Refresh(ctx context.Context) error {
	a.mu.RLock()
	if a.token == nil {
		a.mu.RUnlock()
		return &APIError{Kind: ErrAccessToken, Message: "no token to refresh"}
	}
	refreshToken := a.token.RefreshToken
	a.mu.RUnlock()

	payload := map[string]any{
		"phone_id":          a.phoneID,
		"app_name":          AppName,
		"app_version":       AppVersion,
		"sc":                SC,
		"sv":                SV,
		"phone_system_type": PhoneSystemType,
		"app_ver":           AppVer,
		"ts":                a.nowUnix(),
		"refresh_token":     refreshToken,
	}
	headers := map[string]string{
		"X-API-Key": APIKey,
	}

	resp, err := a.PostJSON(ctx, a.apiURL+"/app/user/refresh_token", headers, payload)
	if err != nil {
		return err
	}
	if err := CheckErrorsStandard(a, resp); err != nil {
		return err
	}
	data, _ := resp["data"].(map[string]any)
	accessToken := strVal(data["access_token"])
	if accessToken == "" {
		return &APIError{Kind: ErrAccessToken, Message: "missing access_token in refresh response"}
	}
	tok := Token{
		AccessToken:  accessToken,
		RefreshToken: strVal(data["refresh_token"]),
		RefreshTime:  a.nowUnixFloat() + RefreshInterval,
		Expired:      false,
	}
	a.SetToken(tok)
	if a.tokenCallback != nil {
		if err := a.tokenCallback(ctx, tok); err != nil {
			return err
		}
	}
	return nil
}

// PostJSON sends a JSON POST request and decodes a JSON object response.
func (a *AuthLib) PostJSON(ctx context.Context, rawURL string, headers map[string]string, body any) (map[string]any, error) {
	return a.doJSON(ctx, http.MethodPost, rawURL, headers, nil, body)
}

// PostRaw sends a POST request with a pre-serialized body string.
func (a *AuthLib) PostRaw(ctx context.Context, rawURL string, headers map[string]string, body string) (map[string]any, error) {
	return a.doRaw(ctx, http.MethodPost, rawURL, headers, nil, []byte(body))
}

// PostForm sends a URL-encoded form POST request.
func (a *AuthLib) PostForm(ctx context.Context, rawURL string, headers map[string]string, form map[string]string) (map[string]any, error) {
	vals := url.Values{}
	for k, v := range form {
		vals.Set(k, v)
	}
	hdrs := maps.Clone(headers)
	if hdrs == nil {
		hdrs = map[string]string{}
	}
	if _, ok := hdrs["Content-Type"]; !ok {
		hdrs["Content-Type"] = "application/x-www-form-urlencoded"
	}
	return a.doRaw(ctx, http.MethodPost, rawURL, hdrs, nil, []byte(vals.Encode()))
}

// PutJSON sends a JSON PUT request.
func (a *AuthLib) PutJSON(ctx context.Context, rawURL string, headers map[string]string, body any) (map[string]any, error) {
	return a.doJSON(ctx, http.MethodPut, rawURL, headers, nil, body)
}

// PutRaw sends a PUT request with a pre-serialized body string.
func (a *AuthLib) PutRaw(ctx context.Context, rawURL string, headers map[string]string, body string) (map[string]any, error) {
	return a.doRaw(ctx, http.MethodPut, rawURL, headers, nil, []byte(body))
}

// Get sends a GET request with optional headers and query parameters.
func (a *AuthLib) Get(ctx context.Context, rawURL string, headers map[string]string, params map[string]any) (map[string]any, error) {
	return a.doRaw(ctx, http.MethodGet, rawURL, headers, params, nil)
}

// PatchJSON sends a JSON PATCH request with optional headers and query parameters.
func (a *AuthLib) PatchJSON(ctx context.Context, rawURL string, headers map[string]string, params map[string]any, body any) (map[string]any, error) {
	return a.doJSON(ctx, http.MethodPatch, rawURL, headers, params, body)
}

// DeleteJSON sends a JSON DELETE request.
func (a *AuthLib) DeleteJSON(ctx context.Context, rawURL string, headers map[string]string, body any) (map[string]any, error) {
	return a.doJSON(ctx, http.MethodDelete, rawURL, headers, nil, body)
}

func (a *AuthLib) doJSON(ctx context.Context, method, rawURL string, headers map[string]string, params map[string]any, body any) (map[string]any, error) {
	var rawBody []byte
	if body != nil {
		var err error
		rawBody, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	hdrs := maps.Clone(headers)
	if hdrs == nil {
		hdrs = map[string]string{}
	}
	if body != nil {
		if _, ok := hdrs["Content-Type"]; !ok {
			hdrs["Content-Type"] = "application/json"
		}
	}
	return a.doRaw(ctx, method, rawURL, hdrs, params, rawBody)
}

func (a *AuthLib) doRaw(ctx context.Context, method, rawURL string, headers map[string]string, params map[string]any, rawBody []byte) (map[string]any, error) {
	reqURL := rawURL
	if len(params) > 0 {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		for k, v := range params {
			q.Set(k, strVal(v))
		}
		u.RawQuery = q.Encode()
		reqURL = u.String()
	}

	var reader io.Reader
	if len(rawBody) > 0 {
		reader = bytes.NewReader(rawBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, reader)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		// Go's net/http handles transparent gzip automatically when Accept-Encoding is omitted.
		if strings.EqualFold(k, "Accept-Encoding") {
			continue
		}
		req.Header.Set(k, v)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}

	var out map[string]any
	if len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, &out); err != nil {
			return nil, fmt.Errorf("wyze: %s %s returned non-JSON (HTTP %d): %w", method, rawURL, resp.StatusCode, err)
		}
	}
	if out == nil {
		out = map[string]any{}
	}

	if a.logger != nil && a.logger.Enabled(ctx, slog.LevelDebug) {
		a.logger.Debug("wyze api request",
			"method", method,
			"url", rawURL,
			"status", resp.StatusCode,
			"response", SanitizeMap(out),
		)
	}
	return out, nil
}

var sanitizeFields = map[string]struct{}{
	"email":          {},
	"password":       {},
	"access_token":   {},
	"accessToken":    {},
	"refresh_token":  {},
	"refreshToken":   {},
	"session_id":     {},
	"sms_session_id": {},
	"enr":            {},
	"lat":            {},
	"lon":            {},
	"address":        {},
}

func sanitizeValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return SanitizeMap(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = sanitizeValue(elem)
		}
		return out
	default:
		return v
	}
}

// SanitizeMap returns a deep copy of m with sensitive fields replaced by "**Sanitized**".
func SanitizeMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if _, redact := sanitizeFields[k]; redact {
			out[k] = "**Sanitized**"
			continue
		}
		out[k] = sanitizeValue(v)
	}
	return out
}

// CheckErrorsStandard validates responses from the standard Wyze /app API.
func CheckErrorsStandard(auth *AuthLib, resp map[string]any) error {
	code := strVal(resp["code"])
	switch code {
	case CodeSuccess:
		return nil
	case CodeParameterError:
		return &APIError{Kind: ErrParameter, Code: code, Message: strVal(resp["msg"])}
	case CodeAccessTokenError:
		if auth != nil {
			auth.MarkExpired()
		}
		return &APIError{Kind: ErrAccessToken, Code: code, Message: "Access Token expired, attempting to refresh"}
	case CodeDeviceOffline:
		return nil
	default:
		return &APIError{Kind: ErrUnknownAPI, Code: code, Message: strVal(resp["msg"])}
	}
}

// CheckErrorsLock validates responses from the Ford (Lock) API.
func CheckErrorsLock(auth *AuthLib, resp map[string]any) error {
	if errNo, ok := intVal(resp["ErrNo"]); ok && errNo == 0 {
		return nil
	}
	code := strVal(resp["code"])
	switch code {
	case CodeParameterError:
		return &APIError{Kind: ErrParameter, Code: code}
	case CodeAccessTokenError:
		if auth != nil {
			auth.MarkExpired()
		}
		return &APIError{Kind: ErrAccessToken, Code: code, Message: "Access Token expired, attempting to refresh"}
	default:
		return &APIError{Kind: ErrUnknownAPI, Code: code, Message: strVal(resp["ErrNo"])}
	}
}

// CheckErrorsDeviceMgmt validates responses from the device management / toggle API.
func CheckErrorsDeviceMgmt(auth *AuthLib, resp map[string]any) error {
	if status, ok := intVal(resp["status"]); ok && status == 200 {
		return nil
	}
	if r, ok := resp["response"].(map[string]any); ok {
		if errs, ok := r["errors"].([]any); ok && len(errs) > 0 {
			if first, ok := errs[0].(map[string]any); ok {
				if strings.Contains(strVal(first["message"]), "InvalidTokenError>") {
					if auth != nil {
						auth.MarkExpired()
					}
					return &APIError{Kind: ErrAccessToken, Message: "Access Token expired, attempting to refresh"}
				}
			}
		}
	}
	return &APIError{Kind: ErrUnknownAPI, Code: strVal(resp["status"])}
}

// CheckErrorsIoT validates responses from Olive / IoT endpoints.
func CheckErrorsIoT(auth *AuthLib, resp map[string]any) error {
	if code, ok := intVal(resp["code"]); ok && code == 1 {
		return nil
	}
	codeStr := strVal(resp["code"])
	if codeStr == CodeAccessTokenError {
		if auth != nil {
			auth.MarkExpired()
		}
		return &APIError{Kind: ErrAccessToken, Code: codeStr, Message: "Access Token expired, attempting to refresh"}
	}
	return &APIError{Kind: ErrUnknownAPI, Code: codeStr, Message: strVal(resp["msg"])}
}

// CheckErrorsHMS validates responses from the HMS API.
func CheckErrorsHMS(auth *AuthLib, resp map[string]any) error {
	if resp["message"] == nil {
		if auth != nil {
			auth.MarkExpired()
		}
		return &APIError{Kind: ErrAccessToken, Message: "Access Token expired, attempting to refresh"}
	}
	return nil
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
