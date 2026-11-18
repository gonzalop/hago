// Package auth is Home Assistant's authentication layer (homeassistant.auth):
// users, groups, credentials and refresh tokens kept in .storage/auth, the
// auth providers, access tokens and permissions.
//
// Models are shared: every mutation goes through the Store, which guards
// the mutable fields with one lock; the accessors take it for reading.
package auth

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/pyval"
)

// Expirations and system group ids (auth/const.py).
const (
	AccessTokenExpiration = 30 * time.Minute
	// RefreshTokenExpiration is in seconds, as HA adds it to timestamps.
	RefreshTokenExpiration = 90 * 24 * 3600.0

	GroupIDAdmin    = "system-admin"
	GroupIDUser     = "system-users"
	GroupIDReadOnly = "system-read-only"
)

// Refresh token types.
const (
	TokenTypeNormal               = "normal"
	TokenTypeSystem               = "system"
	TokenTypeLongLivedAccessToken = "long_lived_access_token"
)

// Events fired on user changes.
const (
	EventUserAdded   = "user_added"
	EventUserUpdated = "user_updated"
	EventUserRemoved = "user_removed"
)

// NewID is uuid.uuid4().hex.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

// tokenHex is secrets.token_hex(n).
func tokenHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Group is a group of users sharing a policy.
type Group struct {
	ID              string
	Name            *string
	Policy          any
	SystemGenerated bool
}

// User is a user. ID and SystemGenerated never change; the rest is read
// through accessors.
type User struct {
	ID              string
	SystemGenerated bool

	st          *Store
	name        *string
	isOwner     bool
	isActive    bool
	localOnly   bool
	groups      []*Group
	credentials []*Credentials
	tokenOrder  []string
	tokens      map[string]*RefreshToken
	perms       Permissions
}

// UserID implements httpapi.User.
func (u *User) UserID() string { return u.ID }

// Name returns the user's name (nil for None).
func (u *User) Name() *string {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.name
}

// IsOwner reports whether the user owns the instance.
func (u *User) IsOwner() bool {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.isOwner
}

// IsActive reports whether the user may log in.
func (u *User) IsActive() bool {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.isActive
}

// LocalOnly reports whether the user may only log in from the local
// network.
func (u *User) LocalOnly() bool {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.localOnly
}

// IsAdmin is the owner or an active member of the admin group.
func (u *User) IsAdmin() bool {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.isAdminLocked()
}

func (u *User) isAdminLocked() bool {
	if u.isOwner {
		return true
	}
	if !u.isActive {
		return false
	}
	for _, g := range u.groups {
		if g.ID == GroupIDAdmin {
			return true
		}
	}
	return false
}

// Groups returns the user's groups.
func (u *User) Groups() []*Group {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return append([]*Group(nil), u.groups...)
}

// Credentials returns the user's credentials.
func (u *User) Credentials() []*Credentials {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return append([]*Credentials(nil), u.credentials...)
}

// RefreshTokens returns the user's refresh tokens in creation order.
func (u *User) RefreshTokens() []*RefreshToken {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.refreshTokensLocked()
}

func (u *User) refreshTokensLocked() []*RefreshToken {
	out := make([]*RefreshToken, 0, len(u.tokenOrder))
	for _, id := range u.tokenOrder {
		out = append(out, u.tokens[id])
	}
	return out
}

// RefreshToken returns the user's refresh token by id, or nil.
func (u *User) RefreshToken(id string) *RefreshToken {
	u.st.mu.RLock()
	defer u.st.mu.RUnlock()
	return u.tokens[id]
}

func (u *User) addToken(rt *RefreshToken) {
	if _, ok := u.tokens[rt.ID]; !ok {
		u.tokenOrder = append(u.tokenOrder, rt.ID)
	}
	u.tokens[rt.ID] = rt
}

func (u *User) removeToken(id string) {
	if _, ok := u.tokens[id]; !ok {
		return
	}
	delete(u.tokens, id)
	for i, t := range u.tokenOrder {
		if t == id {
			u.tokenOrder = append(u.tokenOrder[:i:i], u.tokenOrder[i+1:]...)
			break
		}
	}
}

// Permissions returns the user's permissions (owner: everything).
func (u *User) Permissions() Permissions {
	u.st.mu.Lock()
	defer u.st.mu.Unlock()
	if u.perms == nil {
		if u.isOwner {
			u.perms = ownerPermissions{}
		} else {
			policies := make([]any, len(u.groups))
			for i, g := range u.groups {
				policies[i] = g.Policy
			}
			u.perms = newPolicyPermissions(MergePolicies(policies), u.st.lookup)
		}
	}
	return u.perms
}

// RefreshToken grants access tokens to a user. Fields other than the
// usage ones never change.
type RefreshToken struct {
	ID         string
	User       *User
	ClientID   *string
	ClientName *string
	ClientIcon *string
	TokenType  string
	CreatedAt  time.Time
	// AccessTokenExpiration is a timedelta: microsecond resolution.
	AccessTokenExpiration time.Duration
	Token                 string
	JWTKey                string
	Credential            *Credentials
	Version               *string

	lastUsedAt *time.Time
	lastUsedIP *string
	expireAt   *float64

	// Stored values HA would write back as read: naive datetimes (no
	// offset) and an integer expire_at.
	createdNaive, lastUsedNaive, expireAtInt bool
}

func newRefreshToken(u *User, now time.Time) *RefreshToken {
	v := compat.HAVersion
	return &RefreshToken{
		ID:                    NewID(),
		User:                  u,
		TokenType:             TokenTypeNormal,
		CreatedAt:             now,
		AccessTokenExpiration: AccessTokenExpiration,
		Token:                 tokenHex(64),
		JWTKey:                tokenHex(64),
		Version:               &v,
	}
}

// LastUsedAt returns when an access token was last created (or a long-lived
// one last used).
func (rt *RefreshToken) LastUsedAt() *time.Time {
	rt.User.st.mu.RLock()
	defer rt.User.st.mu.RUnlock()
	return rt.lastUsedAt
}

// LastUsedIP returns the address of the last use.
func (rt *RefreshToken) LastUsedIP() *string {
	rt.User.st.mu.RLock()
	defer rt.User.st.mu.RUnlock()
	return rt.lastUsedIP
}

// CreatedAtISO is created_at as orjson writes it (naive when stored so).
func (rt *RefreshToken) CreatedAtISO() string { return isoformat(rt.CreatedAt, rt.createdNaive) }

// LastUsedAtISO is last_used_at as orjson writes it, nil for None.
func (rt *RefreshToken) LastUsedAtISO() *string {
	rt.User.st.mu.RLock()
	defer rt.User.st.mu.RUnlock()
	if rt.lastUsedAt == nil {
		return nil
	}
	s := isoformat(*rt.lastUsedAt, rt.lastUsedNaive)
	return &s
}

// ExpireAt returns the expiry timestamp, nil when it does not expire.
func (rt *RefreshToken) ExpireAt() *float64 {
	rt.User.st.mu.RLock()
	defer rt.User.st.mu.RUnlock()
	return rt.expireAt
}

// Credentials link a user to an auth provider.
type Credentials struct {
	ID               string
	AuthProviderType string
	AuthProviderID   *string

	st    *Store
	data  *pyval.Dict
	isNew bool
}

// Data returns the provider's data; it is replaced, never changed in place.
func (c *Credentials) Data() *pyval.Dict {
	c.st.mu.RLock()
	defer c.st.mu.RUnlock()
	return c.data
}

// DataStr returns a string item of Data.
func (c *Credentials) DataStr(key string) string {
	v, _ := c.Data().GetStr(key)
	s, _ := v.(string)
	return s
}

// IsNew reports whether the credentials are not linked to a user yet.
func (c *Credentials) IsNew() bool {
	c.st.mu.RLock()
	defer c.st.mu.RUnlock()
	return c.isNew
}

// UserMeta is what a provider says about the user of new credentials.
type UserMeta struct {
	Name      *string
	IsActive  bool
	Group     string // "" means the admin group
	LocalOnly *bool
}

func strEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
