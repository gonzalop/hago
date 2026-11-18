// Package auth is the auth component (components/auth): the OAuth2-style
// login flow and token endpoints, IndieAuth client checks and the
// authorization code store.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "auth"

// AuthCodeExpiration is how long an authorization code may be redeemed.
const AuthCodeExpiration = 10 * time.Minute

// maxURLLength bounds client_id and redirect_uri.
const maxURLLength = 2048

// Options configure Setup.
type Options struct {
	Auth *auth.Manager
	HTTP *httpapi.Server
	Log  *slog.Logger
	// Onboarded reports whether the user onboarding step is done
	// (onboarding.async_is_user_onboarded); nil means onboarding is not
	// loaded, which counts as done.
	Onboarded func() bool
	// Verifier checks redirect URIs; nil uses the default HTTP client.
	Verifier *Verifier
	// WS registers the auth/* websocket commands when set.
	WS *wsapi.API
}

// Component is the set-up auth component.
type Component struct {
	hass     *core.Hass
	auth     *auth.Manager
	http     *httpapi.Server
	log      *slog.Logger
	verifier *Verifier
	onboard  func() bool

	mu    sync.Mutex
	codes map[codeKey]*codeEntry

	flowsMu         sync.Mutex
	flowsInProgress map[string]bool
}

type codeKey struct{ clientID, code string }

type codeEntry struct {
	created             time.Time
	credentials         *auth.Credentials
	codeChallenge       *string
	codeChallengeMethod *string
}

// Setup registers the auth views (async_setup).
func Setup(h *core.Hass, o Options) (*Component, error) {
	if o.Log == nil {
		o.Log = h.Log
	}
	if o.Verifier == nil {
		o.Verifier = &Verifier{Log: o.Log}
	}
	c := &Component{
		hass: h, auth: o.Auth, http: o.HTTP, log: o.Log, verifier: o.Verifier, onboard: o.Onboarded,
		codes: map[codeKey]*codeEntry{}, flowsInProgress: map[string]bool{},
	}
	for _, v := range c.views() {
		if err := o.HTTP.RegisterView(v); err != nil {
			return nil, err
		}
	}
	if o.WS != nil {
		c.registerWS(o.WS)
	}
	return c, nil
}

// CreateAuthCode is create_auth_code: an authorization code for
// credentials, as onboarding hands out.
func (c *Component) CreateAuthCode(clientID string, cred *auth.Credentials) string {
	return c.storeResult(clientID, cred, nil, nil)
}

func (c *Component) storeResult(clientID string, cred *auth.Credentials, challenge, method *string) string {
	now := c.hass.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.codes {
		if now.Sub(e.created) >= AuthCodeExpiration {
			delete(c.codes, k)
		}
	}
	code := auth.NewID()
	c.codes[codeKey{clientID, code}] = &codeEntry{created: now, credentials: cred, codeChallenge: challenge, codeChallengeMethod: method}
	return code
}

func (c *Component) retrieveResult(clientID, code string) *codeEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := codeKey{clientID, code}
	e := c.codes[k]
	if e == nil {
		return nil
	}
	delete(c.codes, k)
	if c.hass.Now().Sub(e.created) < AuthCodeExpiration {
		return e
	}
	return nil
}

// credentialsRemoved is _async_credentials_removed.
func (c *Component) credentialsRemoved(cred *auth.Credentials) bool {
	return !cred.IsNew() && c.auth.UserByCredentials(cred) == nil
}

func (c *Component) views() []*httpapi.View {
	return []*httpapi.View{
		{URL: "/auth/token", Name: "api:auth:token", NoAuth: true, CORSAllowed: true,
			MaxBodySize: httpapi.MaxUnauthenticatedBodySize, Methods: map[string]httpapi.HandlerFunc{"POST": c.logInvalidAuth(c.token)}},
		{URL: "/auth/revoke", Name: "api:auth:revocation", NoAuth: true, CORSAllowed: true,
			MaxBodySize: httpapi.MaxUnauthenticatedBodySize, Methods: map[string]httpapi.HandlerFunc{"POST": c.revoke}},
		{URL: "/auth/link_user", Name: "api:auth:link_user", Methods: map[string]httpapi.HandlerFunc{"POST": c.linkUser}},
		{URL: "/.well-known/oauth-authorization-server", Name: "well-known/oauth-authorization-server", NoAuth: true, CORSAllowed: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": c.wellKnownOAuth}},
		{URL: "/.well-known/oauth-protected-resource", Name: "well-known/oauth-protected-resource", NoAuth: true, CORSAllowed: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": c.wellKnownResource}},
		{URL: "/auth/providers", Name: "api:auth:providers", NoAuth: true, Methods: map[string]httpapi.HandlerFunc{"GET": c.providers}},
		{URL: "/auth/login_flow", Name: "api:auth:login_flow", NoAuth: true, MaxBodySize: httpapi.MaxUnauthenticatedBodySize,
			Methods: map[string]httpapi.HandlerFunc{"GET": c.loginFlowIndexGet, "POST": c.loginFlowCreate}},
		{URL: "/auth/login_flow/{flow_id}", Name: "api:auth:login_flow:resource", NoAuth: true, MaxBodySize: httpapi.MaxUnauthenticatedBodySize,
			Methods: map[string]httpapi.HandlerFunc{"GET": c.loginFlowGet, "POST": c.loginFlowStep, "DELETE": c.loginFlowDelete}},
	}
}

// statusRecorder captures the status for log_invalid_auth.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// logInvalidAuth is log_invalid_auth: a response of 400 or more counts as a
// failed login.
func (c *Component) logInvalidAuth(h httpapi.HandlerFunc) httpapi.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		rec := &statusRecorder{ResponseWriter: w}
		err := h(rec, r)
		status := rec.status
		if err != nil {
			status = http.StatusInternalServerError
			if se, ok := errors.AsType[*httpapi.StatusError](err); ok {
				status = se.Code
			}
		}
		if status >= http.StatusBadRequest {
			c.http.ProcessWrongLogin(r)
		}
		return err
	}
}

func remoteIP(r *http.Request) *string {
	a := httpapi.Info(r).Remote
	if !a.IsValid() {
		return nil
	}
	s := a.String()
	return &s
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func errJSON(w http.ResponseWriter, r *http.Request, status int, kv ...any) error {
	return httpapi.JSON(w, r, status, pyval.DictOf(kv...))
}

// revoke is RevokeTokenView.post: always 200.
func (c *Component) revoke(w http.ResponseWriter, r *http.Request) error {
	form, err := postForm(r)
	if err != nil {
		return err
	}
	if tok, ok := formGet(form, "token"); ok {
		if rt := c.auth.RefreshTokenByToken(tok); rt != nil {
			c.auth.RemoveRefreshToken(rt)
		}
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// codeVerifierRE is RFC 7636 4.1.
var codeVerifierRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func verifyCodeVerifier(verifier, challenge string) bool {
	if !codeVerifierRE.MatchString(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

// token is TokenView.post.
func (c *Component) token(w http.ResponseWriter, r *http.Request) error {
	form, err := postForm(r)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, f := range form {
		if seen[f.Key] || f.File {
			return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request")
		}
		seen[f.Key] = true
	}
	if a, _ := formGet(form, "action"); a == "revoke" {
		if tok, ok := formGet(form, "token"); ok {
			if rt := c.auth.RefreshTokenByToken(tok); rt != nil {
				c.auth.RemoveRefreshToken(rt)
			}
		}
		w.WriteHeader(http.StatusOK)
		return nil
	}
	switch gt, _ := formGet(form, "grant_type"); gt {
	case "authorization_code":
		return c.tokenAuthCode(w, r, form)
	case "refresh_token":
		return c.tokenRefresh(w, r, form)
	}
	return errJSON(w, r, http.StatusBadRequest, "error", "unsupported_grant_type")
}

func reqScheme(r *http.Request) string { return httpapi.Info(r).Scheme }
func reqHost(r *http.Request) string   { return httpapi.Info(r).Host }

func (c *Component) tokenAuthCode(w http.ResponseWriter, r *http.Request, form []formField) error {
	clientID, ok := formGet(form, "client_id")
	if !ok || !VerifyClientID(clientID, reqScheme(r), reqHost(r)) {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request", "error_description", "Invalid client id")
	}
	code, ok := formGet(form, "code")
	if !ok {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request", "error_description", "Invalid code")
	}
	entry := c.retrieveResult(clientID, code)
	if entry == nil || c.credentialsRemoved(entry.credentials) {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request", "error_description", "Invalid code")
	}
	verifier, hasVerifier := formGet(form, "code_verifier")
	if entry.codeChallenge != nil {
		if verifier == "" {
			return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request", "error_description", "Code verifier required")
		}
		if !verifyCodeVerifier(verifier, *entry.codeChallenge) {
			return errJSON(w, r, http.StatusBadRequest, "error", "invalid_grant", "error_description", "Invalid code verifier")
		}
	} else if hasVerifier {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request",
			"error_description", "Code verifier provided but no code challenge was present")
	}
	cred := entry.credentials
	user, err := c.auth.GetOrCreateUser(cred)
	if errors.Is(err, auth.ErrDuplicateCredentials) {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_grant", "error_description", "Sign in again")
	}
	if err != nil {
		return err
	}
	if msg := httpapi.UserNotAllowedDoAuth(user, r); msg != "" {
		return errJSON(w, r, http.StatusForbidden, "error", "access_denied", "error_description", msg)
	}
	rt, err := c.auth.CreateRefreshToken(user, auth.RefreshTokenCreate{ClientID: &clientID, Credential: cred})
	if err != nil {
		return err
	}
	access, err := c.auth.CreateAccessToken(rt, remoteIP(r))
	if ia, ok := errors.AsType[*auth.ErrInvalidAuth](err); ok {
		return errJSON(w, r, http.StatusForbidden, "error", "access_denied", "error_description", ia.Msg)
	}
	if err != nil {
		return err
	}
	noStore(w)
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf(
		"access_token", access, "token_type", "Bearer", "refresh_token", rt.Token,
		"expires_in", int64(rt.AccessTokenExpiration/time.Second), "ha_auth_provider", cred.AuthProviderType,
	))
}

func (c *Component) tokenRefresh(w http.ResponseWriter, r *http.Request, form []formField) error {
	clientID, hasClient := formGet(form, "client_id")
	if hasClient && !VerifyClientID(clientID, reqScheme(r), reqHost(r)) {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request", "error_description", "Invalid client id")
	}
	tok, ok := formGet(form, "refresh_token")
	if !ok {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request")
	}
	rt := c.auth.RefreshTokenByToken(tok)
	if rt == nil {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_grant")
	}
	if (rt.ClientID == nil) != !hasClient || (rt.ClientID != nil && *rt.ClientID != clientID) {
		return errJSON(w, r, http.StatusBadRequest, "error", "invalid_request")
	}
	if msg := httpapi.UserNotAllowedDoAuth(rt.User, r); msg != "" {
		return errJSON(w, r, http.StatusForbidden, "error", "access_denied", "error_description", msg)
	}
	access, err := c.auth.CreateAccessToken(rt, remoteIP(r))
	if ia, ok := errors.AsType[*auth.ErrInvalidAuth](err); ok {
		return errJSON(w, r, http.StatusForbidden, "error", "access_denied", "error_description", ia.Msg)
	}
	if err != nil {
		return err
	}
	noStore(w)
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf(
		"access_token", access, "token_type", "Bearer",
		"expires_in", int64(rt.AccessTokenExpiration/time.Second),
	))
}

// linkUser is LinkUserView.post.
func (c *Component) linkUser(w http.ResponseWriter, r *http.Request) error {
	data, resp := c.readJSON(w, r, linkUserSchema)
	if data == nil {
		return resp
	}
	user, ok := httpapi.Info(r).User.(*auth.User)
	if !ok {
		return &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	clientID, okc := dictStr(data, "client_id")
	code, okd := dictStr(data, "code")
	if !okc || !okd {
		// data["client_id"] of an optional key: KeyError, a 500.
		return fmt.Errorf("KeyError: missing client_id or code")
	}
	entry := c.retrieveResult(clientID, code)
	if entry == nil || entry.codeChallenge != nil || c.credentialsRemoved(entry.credentials) {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid code", "")
	}
	linked := c.auth.UserByCredentials(entry.credentials)
	if linked != nil && linked != user {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Credential already linked", "")
	}
	if linked != user {
		if err := c.auth.LinkUser(user, entry.credentials); err != nil {
			return err
		}
	}
	return httpapi.JSONMessage(w, r, http.StatusOK, "User linked", "")
}

func dictStr(d *pyval.Dict, k string) (string, bool) {
	v, ok := d.GetStr(k)
	s, isStr := v.(string)
	return s, ok && isStr
}

// wellKnownOAuth is WellKnownOAuthInfoView.get: absolute endpoints when
// the request's URL is known, relative ones without an issuer otherwise.
func (c *Component) wellKnownOAuth(w http.ResponseWriter, r *http.Request) error {
	prefix, err := c.http.CurrentRequestURL(r)
	if err != nil {
		prefix = ""
	}
	d := pyval.DictOf(
		"authorization_endpoint", prefix+"/auth/authorize",
		"token_endpoint", prefix+"/auth/token",
		"revocation_endpoint", prefix+"/auth/revoke",
		"grant_types_supported", pyval.NewList("authorization_code", "refresh_token"),
		"token_endpoint_auth_methods_supported", pyval.NewList("none"),
		"revocation_endpoint_auth_methods_supported", pyval.NewList("none"),
		"client_id_metadata_document_supported", true,
		"code_challenge_methods_supported", pyval.NewList("S256"),
		"response_types_supported", pyval.NewList("code"),
		"service_documentation", "https://contributors.home-assistant.io/core/internals/auth-api/",
	)
	if prefix != "" {
		_ = d.Set("issuer", prefix)
	}
	return httpapi.JSON(w, r, http.StatusOK, d)
}

// wellKnownResource is WellKnownProtectedResourceView.get (RFC 9728).
func (c *Component) wellKnownResource(w http.ResponseWriter, r *http.Request) error {
	prefix, err := c.http.CurrentRequestURL(r)
	if err != nil {
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "No URL available", "")
	}
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf(
		"resource", prefix,
		"authorization_servers", pyval.NewList(prefix),
		"resource_documentation", "https://contributors.home-assistant.io/core/internals/auth-api/",
	))
}

// VerifyRedirectURI is indieauth.verify_redirect_uri without the loopback
// port change, as onboarding calls it.
func (c *Component) VerifyRedirectURI(ctx context.Context, clientID, redirectURI, reqScheme, reqNetloc string) bool {
	return c.verifier.VerifyRedirectURI(ctx, clientID, redirectURI, false, reqScheme, reqNetloc)
}
