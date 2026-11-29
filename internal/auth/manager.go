package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/jwt"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// ErrDuplicateCredentials is DuplicateCredentialsError: new credentials
// match credentials stored in the meantime.
var ErrDuplicateCredentials = errors.New("duplicate credentials")

// Options configure NewManager.
type Options struct {
	// Lookup resolves entity policies against the registries.
	Lookup PermissionLookup
	// Providers are the auth_providers configs ({"type": ...}); nil means
	// the default [{"type": "homeassistant"}].
	Providers []*pyval.Dict
	// TrustedProxies are the HTTP server's trusted proxies (refused by the
	// trusted_networks provider).
	TrustedProxies func() []netip.Prefix
}

// Manager is AuthManager.
type Manager struct {
	hass  *core.Hass
	store *Store
	// LoginFlow manages login flows.
	LoginFlow *FlowManager

	trustedProxies func() []netip.Prefix
	providerOrder  []Provider

	createUserMu sync.Mutex

	mu           sync.Mutex
	revoke       map[string]map[int]func()
	revokeSeq    int
	cancelExpire func()
}

// New loads .storage/auth, builds the configured providers and schedules
// the removal of expired refresh tokens (auth_manager_from_config).
func New(h *core.Hass, o Options) (*Manager, error) {
	st := NewStore(h, o.Lookup)
	if err := st.Load(); err != nil {
		return nil, err
	}
	m := &Manager{hass: h, store: st, revoke: map[string]map[int]func(){}, trustedProxies: o.TrustedProxies}
	m.LoginFlow = newFlowManager(m)
	configs := o.Providers
	if configs == nil {
		configs = []*pyval.Dict{pyval.DictOf("type", "homeassistant")}
	}
	for _, c := range configs {
		p, err := m.providerFromConfig(c)
		if err != nil {
			return nil, err
		}
		m.providerOrder = append(m.providerOrder, p)
	}
	for _, p := range m.providerOrder {
		if err := p.Initialize(); err != nil {
			h.Log.Error(fmt.Sprintf("Error initializing auth provider %s: %v", p.Key().Type, err))
		}
	}
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { m.cancelExpiration() })
	m.trackNextExpiration()
	return m, nil
}

// Store returns the auth store.
func (m *Manager) Store() *Store { return m.store }

func (m *Manager) providerFromConfig(c *pyval.Dict) (Provider, error) {
	t, _ := c.GetStr("type")
	switch t {
	case "homeassistant":
		return newHassProvider(m, c)
	case "trusted_networks":
		return newTrustedNetworksProvider(m, c)
	}
	return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Unable to load auth provider %v: No module named 'homeassistant.auth.providers.%v'", t, t)}
}

// Providers returns the providers in config order.
func (m *Manager) Providers() []Provider { return append([]Provider(nil), m.providerOrder...) }

// Provider returns the provider with key, or nil.
func (m *Manager) Provider(key ProviderKey) Provider {
	for _, p := range m.providerOrder {
		if p.Key().equal(key) {
			return p
		}
	}
	return nil
}

func (m *Manager) credentialsProvider(c *Credentials) Provider {
	return m.Provider(ProviderKey{c.AuthProviderType, c.AuthProviderID})
}

// Users returns every user.
func (m *Manager) Users() []*User { return m.store.Users() }

// User returns a user by id, or nil.
func (m *Manager) User(id string) *User { return m.store.User(id) }

// UserByCredentials returns the user holding the credentials, or nil.
func (m *Manager) UserByCredentials(c *Credentials) *User { return m.store.userByCredentials(c) }

// noData is async_register_admin_service's default schema.
var noData = schema.NewDict(schema.PreventExtra)

// RegisterAdminService is async_register_admin_service: fn runs when the
// calling user, if any, is an admin. A nil sch takes no data.
func (m *Manager) RegisterAdminService(domain, service string, sch core.ServiceSchema, fn func(*core.ServiceCall) error) {
	m.RegisterAdminServiceWithResponse(domain, service, sch, core.ResponseNone,
		func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			return nil, fn(call)
		})
}

// RegisterAdminServiceWithResponse is async_register_admin_service with
// supports_response.
func (m *Manager) RegisterAdminServiceWithResponse(domain, service string, sch core.ServiceSchema,
	resp core.SupportsResponse, fn func(context.Context, *core.ServiceCall) (*pyval.Dict, error)) {
	if sch == nil {
		sch = func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := noData.Validate(d)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		}
	}
	m.hass.Services.Register(domain, service, &core.Service{
		Schema:           sch,
		SupportsResponse: resp,
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			if uid := call.Context.UserID; uid != "" {
				u := m.User(uid)
				if u == nil {
					return nil, &core.Unauthorized{Context: call.Context, UserID: uid} // UnknownUser
				}
				if !u.IsAdmin() {
					return nil, &core.Unauthorized{Context: call.Context}
				}
			}
			return fn(ctx, call)
		},
	})
}

func (m *Manager) fire(typ, userID string) {
	_ = m.hass.Bus.Fire(typ, pyval.DictOf("user_id", userID), core.OriginLocal, nil)
}

// CreateSystemUser is async_create_system_user.
func (m *Manager) CreateSystemUser(name string, groupIDs []string, localOnly *bool) (*User, error) {
	if groupIDs == nil {
		groupIDs = []string{}
	}
	t := true
	u, err := m.store.CreateUser(&name, UserCreate{SystemGenerated: &t, IsActive: &t, GroupIDs: groupIDs, LocalOnly: localOnly})
	if err != nil {
		return nil, err
	}
	m.fire(EventUserAdded, u.ID)
	return u, nil
}

// CreateUser is async_create_user: the first non-system user is the owner.
func (m *Manager) CreateUser(name string, groupIDs []string, localOnly *bool) (*User, error) {
	t := true
	o := UserCreate{IsActive: &t, GroupIDs: groupIDs, LocalOnly: localOnly}
	if m.userShouldBeOwner() {
		o.IsOwner = &t
	}
	u, err := m.store.CreateUser(&name, o)
	if err != nil {
		return nil, err
	}
	m.fire(EventUserAdded, u.ID)
	return u, nil
}

func (m *Manager) userShouldBeOwner() bool {
	for _, u := range m.store.Users() {
		if !u.SystemGenerated {
			return false
		}
	}
	return true
}

// GetOrCreateUser is async_get_or_create_user.
func (m *Manager) GetOrCreateUser(c *Credentials) (*User, error) {
	m.createUserMu.Lock()
	if !c.IsNew() {
		u := m.UserByCredentials(c)
		m.createUserMu.Unlock()
		if u == nil {
			return nil, errors.New("Unable to find the user.")
		}
		return u, nil
	}
	p := m.credentialsProvider(c)
	if p == nil {
		m.createUserMu.Unlock()
		return nil, errors.New("Credential with unknown provider encountered")
	}
	for _, stored := range m.store.credentialsOf(c.AuthProviderType, c.AuthProviderID) {
		if pyval.Equal(stored.Data(), c.Data()) {
			m.createUserMu.Unlock()
			return nil, ErrDuplicateCredentials
		}
	}
	meta, err := p.UserMeta(c)
	if err != nil {
		m.createUserMu.Unlock()
		return nil, err
	}
	group := meta.Group
	if group == "" {
		group = GroupIDAdmin
	}
	u, err := m.store.CreateUser(meta.Name, UserCreate{Credentials: c, IsActive: &meta.IsActive, GroupIDs: []string{group}, LocalOnly: meta.LocalOnly})
	m.createUserMu.Unlock()
	if err != nil {
		return nil, err
	}
	m.fire(EventUserAdded, u.ID)
	return u, nil
}

// LinkUser is async_link_user.
func (m *Manager) LinkUser(u *User, c *Credentials) error {
	linked := m.UserByCredentials(c)
	if linked == u {
		return nil
	}
	if linked != nil {
		return errors.New("Credential is already linked to a user")
	}
	m.store.LinkUser(u, c)
	return nil
}

// RemoveUser is async_remove_user.
func (m *Manager) RemoveUser(u *User) error {
	if u.IsOwner() {
		return errors.New("Unable to remove the owner")
	}
	for _, c := range u.Credentials() {
		if err := m.RemoveCredentials(c); err != nil {
			return err
		}
	}
	for _, rt := range u.RefreshTokens() {
		m.RemoveRefreshToken(rt)
	}
	m.store.RemoveUser(u)
	m.fire(EventUserRemoved, u.ID)
	return nil
}

// UpdateUser is async_update_user.
func (m *Manager) UpdateUser(u *User, o UserUpdate) error {
	active := o.IsActive
	o.IsActive = nil
	if err := m.store.UpdateUser(u, o); err != nil {
		return err
	}
	if active != nil {
		if *active {
			m.ActivateUser(u)
		} else if err := m.DeactivateUser(u); err != nil {
			return err
		}
	}
	m.fire(EventUserUpdated, u.ID)
	return nil
}

// UpdateCredentialsData replaces credentials data.
func (m *Manager) UpdateCredentialsData(c *Credentials, data *pyval.Dict) {
	m.store.UpdateCredentialsData(c, data)
}

// ActivateUser is async_activate_user.
func (m *Manager) ActivateUser(u *User) { m.store.SetActive(u, true) }

// DeactivateUser is async_deactivate_user: its sessions end.
func (m *Manager) DeactivateUser(u *User) error {
	if u.IsOwner() {
		return errors.New("Unable to deactivate the owner")
	}
	m.store.SetActive(u, false)
	for _, rt := range u.RefreshTokens() {
		m.RemoveRefreshToken(rt)
	}
	return nil
}

// RemoveCredentials removes credentials and the sessions signed in with
// them.
func (m *Manager) RemoveCredentials(c *Credentials) error {
	if p := m.credentialsProvider(c); p != nil {
		if err := p.WillRemoveCredentials(c); err != nil {
			return err
		}
	}
	u := m.UserByCredentials(c)
	m.store.RemoveCredentials(c)
	if u == nil {
		return nil
	}
	for _, rt := range u.RefreshTokens() {
		if rt.Credential != nil && rt.Credential.ID == c.ID {
			m.RemoveRefreshToken(rt)
		}
	}
	return nil
}

// RefreshTokenCreate holds async_create_refresh_token's optional arguments.
type RefreshTokenCreate struct {
	ClientID, ClientName, ClientIcon *string
	// TokenType "" picks system or normal from the user.
	TokenType string
	// AccessTokenExpiration 0 is AccessTokenExpiration.
	AccessTokenExpiration time.Duration
	Credential            *Credentials
}

// CreateRefreshToken is async_create_refresh_token.
func (m *Manager) CreateRefreshToken(u *User, o RefreshTokenCreate) (*RefreshToken, error) {
	if !u.IsActive() {
		return nil, errors.New("User is not active")
	}
	if u.SystemGenerated && o.ClientID != nil {
		return nil, errors.New("System generated users cannot have refresh tokens connected to a client.")
	}
	typ := o.TokenType
	if typ == "" {
		typ = TokenTypeNormal
		if u.SystemGenerated {
			typ = TokenTypeSystem
		}
	}
	var expireAt *float64
	if typ == TokenTypeNormal {
		e := core.Timestamp(m.hass.Now()) + RefreshTokenExpiration
		expireAt = &e
	}
	if u.SystemGenerated != (typ == TokenTypeSystem) {
		return nil, errors.New("System generated users can only have system type refresh tokens")
	}
	if typ == TokenTypeNormal && o.ClientID == nil {
		return nil, errors.New("Client is required to generate a refresh token.")
	}
	if typ == TokenTypeLongLivedAccessToken {
		if o.ClientName == nil {
			return nil, errors.New("Client_name is required for long-lived access token")
		}
		for _, t := range u.RefreshTokens() {
			if pyval.PtrEqual(t.ClientName, o.ClientName) && t.TokenType == TokenTypeLongLivedAccessToken {
				return nil, fmt.Errorf("%s already exists", *o.ClientName)
			}
		}
	}
	exp := o.AccessTokenExpiration
	if exp == 0 {
		exp = AccessTokenExpiration
	}
	return m.store.createRefreshToken(u, tokenCreate{
		ClientID: o.ClientID, ClientName: o.ClientName, ClientIcon: o.ClientIcon,
		TokenType: typ, AccessTokenExpiration: exp, ExpireAt: expireAt, Credential: o.Credential,
	}), nil
}

// RefreshToken returns a refresh token by id, or nil.
func (m *Manager) RefreshToken(id string) *RefreshToken { return m.store.RefreshToken(id) }

// RefreshTokenByToken returns a refresh token by its secret, or nil.
func (m *Manager) RefreshTokenByToken(token string) *RefreshToken {
	return m.store.RefreshTokenByToken(token)
}

// RemoveRefreshToken deletes a refresh token and runs its revoke callbacks.
func (m *Manager) RemoveRefreshToken(rt *RefreshToken) {
	m.store.removeRefreshToken(rt)
	m.mu.Lock()
	seqs := slices.Sorted(maps.Keys(m.revoke[rt.ID]))
	cbs := make([]func(), len(seqs))
	for i, seq := range seqs {
		cbs[i] = m.revoke[rt.ID][seq]
	}
	delete(m.revoke, rt.ID)
	m.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
}

// SetExpiry enables or disables a refresh token's expiry.
func (m *Manager) SetExpiry(rt *RefreshToken, enable bool) { m.store.setExpiry(rt, enable) }

// RegisterRevokeCallback calls fn when the refresh token is revoked; the
// returned function unregisters it.
func (m *Manager) RegisterRevokeCallback(refreshTokenID string, fn func()) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	cbs := m.revoke[refreshTokenID]
	if cbs == nil {
		cbs = map[int]func(){}
		m.revoke[refreshTokenID] = cbs
	}
	m.revokeSeq++
	seq := m.revokeSeq
	cbs[seq] = fn
	return func() {
		m.mu.Lock()
		delete(cbs, seq)
		m.mu.Unlock()
	}
}

func (m *Manager) removeExpired(time.Time) {
	now := core.Timestamp(m.hass.Now())
	for _, rt := range m.store.RefreshTokens() {
		if e := rt.ExpireAt(); e != nil && *e <= now {
			m.RemoveRefreshToken(rt)
		}
	}
	m.trackNextExpiration()
}

func (m *Manager) trackNextExpiration() {
	next := core.Timestamp(m.hass.Now()) + RefreshTokenExpiration
	for _, rt := range m.store.RefreshTokens() {
		if e := rt.ExpireAt(); e != nil && *e < next {
			next = *e
		}
	}
	sec, frac := math.Modf(next)
	at := time.Unix(int64(sec), int64(math.Round(frac*1e6))*1000).UTC()
	cancel := m.hass.TrackPointInUTCTime(at, m.removeExpired)
	m.mu.Lock()
	m.cancelExpire = cancel
	m.mu.Unlock()
}

func (m *Manager) cancelExpiration() {
	m.mu.Lock()
	c := m.cancelExpire
	m.cancelExpire = nil
	m.mu.Unlock()
	if c != nil {
		c()
	}
}

// CreateAccessToken validates the refresh token, logs its use and returns
// a new access token (async_create_access_token).
func (m *Manager) CreateAccessToken(rt *RefreshToken, remoteIP *string) (string, error) {
	if err := m.ValidateRefreshToken(rt, remoteIP); err != nil {
		return "", err
	}
	m.store.logRefreshTokenUsage(rt, remoteIP)
	now := m.hass.Now().Unix()
	payload, err := pyval.Orjson(pyval.DictOf(
		"iss", rt.ID, "iat", now, "exp", now+int64(rt.AccessTokenExpiration/time.Second),
	))
	if err != nil {
		return "", err
	}
	return jwt.Encode(payload, rt.JWTKey), nil
}

// ValidateRefreshToken asks the token's provider whether it may be used;
// *ErrInvalidAuth if not (async_validate_refresh_token).
func (m *Manager) ValidateRefreshToken(rt *RefreshToken, remoteIP *string) error {
	if rt.Credential == nil {
		return nil
	}
	p := m.credentialsProvider(rt.Credential)
	if p == nil {
		return &ErrInvalidAuth{Msg: fmt.Sprintf("Auth provider %s, %s not available",
			rt.Credential.AuthProviderType, pyval.Repr(pyval.Ptr(rt.Credential.AuthProviderID)))}
	}
	return p.ValidateRefreshToken(rt, remoteIP)
}

// unverifiedIssuer is the "iss" claim of a well-formed token, unverified.
func unverifiedIssuer(token string) (string, bool) {
	if len(token) > jwt.MaxTokenSize {
		return "", false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	v, err := pyval.FromJSON(b)
	if err != nil {
		return "", false
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		return "", false
	}
	iss, _ := d.GetStr("iss")
	s, ok := iss.(string)
	return s, ok
}

// ValidateAccessToken returns the refresh token of a valid access token,
// or nil (async_validate_access_token).
func (m *Manager) ValidateAccessToken(token string) *RefreshToken {
	iss, ok := unverifiedIssuer(token)
	if !ok {
		return nil
	}
	rt := m.store.RefreshToken(iss)
	if rt == nil {
		return nil
	}
	if _, err := jwt.Decode(token, rt.JWTKey, m.hass.Now(), jwt.Options{Leeway: 10 * time.Second, Issuer: rt.ID}); err != nil {
		return nil
	}
	if !rt.User.IsActive() {
		return nil
	}
	return rt
}

// LogAccessTokenUsage records the use of a long-lived access token; other
// tokens log their use when an access token is created.
func (m *Manager) LogAccessTokenUsage(rt *RefreshToken, remoteIP *string) {
	if rt.TokenType != TokenTypeLongLivedAccessToken {
		return
	}
	m.store.logLLATUsage(rt, remoteIP)
}

// HTTPAuth adapts the manager to the HTTP server's Auth interface.
func (m *Manager) HTTPAuth() httpapi.Auth { return httpAuth{m} }

type httpAuth struct{ m *Manager }

func (a httpAuth) ValidateAccessToken(token string) (string, httpapi.User, bool) {
	rt := a.m.ValidateAccessToken(token)
	if rt == nil {
		return "", nil, false
	}
	return rt.ID, rt.User, true
}

func (a httpAuth) RefreshTokenUser(id string) (httpapi.User, bool) {
	rt := a.m.RefreshToken(id)
	if rt == nil {
		return nil, false
	}
	return rt.User, true
}

func (a httpAuth) LogAccessTokenUsage(id, remoteIP string) {
	if rt := a.m.RefreshToken(id); rt != nil {
		var ip *string
		if remoteIP != "" && remoteIP != "invalid IP" {
			ip = &remoteIP
		}
		a.m.LogAccessTokenUsage(rt, ip)
	}
}
