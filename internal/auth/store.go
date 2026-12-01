package auth

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// Storage of auth_store.py.
const (
	StorageKey     = "auth"
	storageVersion = 1

	groupNameAdmin    = "Administrators"
	groupNameUser     = "Users"
	groupNameReadOnly = "Read Only"

	// initialLoadSaveDelay: HA always rewrites the store after loading it,
	// five minutes out.
	initialLoadSaveDelay = 300 * time.Second
	defaultSaveDelay     = time.Second
	// llatUsageSaveDelay limits writes caused by long-lived access tokens.
	llatUsageSaveDelay = 60 * time.Second
)

// Store is AuthStore: users, groups, credentials and refresh tokens.
type Store struct {
	hass   *core.Hass
	store  *storage.Store
	lookup PermissionLookup

	mu          sync.RWMutex
	userOrder   []string
	users       map[string]*User
	groupOrder  []string
	groups      map[string]*Group
	tokenToUser map[string]string
	usageTimer  func()
}

// NewStore returns the store; Load reads it.
func NewStore(h *core.Hass, lookup PermissionLookup) *Store {
	return &Store{
		hass:   h,
		store:  storage.New(h, storageVersion, 1, StorageKey, storage.Options{Private: true}),
		lookup: lookup,
	}
}

func systemGroups() map[string]*Group {
	return map[string]*Group{
		GroupIDAdmin:    {ID: GroupIDAdmin, Name: new(groupNameAdmin), Policy: adminPolicy(), SystemGenerated: true},
		GroupIDUser:     {ID: GroupIDUser, Name: new(groupNameUser), Policy: userPolicy(), SystemGenerated: true},
		GroupIDReadOnly: {ID: GroupIDReadOnly, Name: new(groupNameReadOnly), Policy: readOnlyPolicy(), SystemGenerated: true},
	}
}

func (s *Store) addGroup(g *Group) {
	if _, ok := s.groups[g.ID]; !ok {
		s.groupOrder = append(s.groupOrder, g.ID)
	}
	s.groups[g.ID] = g
}

func (s *Store) addUser(u *User) {
	if _, ok := s.users[u.ID]; !ok {
		s.userOrder = append(s.userOrder, u.ID)
	}
	s.users[u.ID] = u
}

func (s *Store) newUser(id string) *User {
	return &User{ID: id, st: s, tokens: map[string]*RefreshToken{}}
}

// Load reads .storage/auth (async_load), migrating old group layouts as
// HA does, and schedules the rewrite HA does after every load.
func (s *Store) Load() error {
	data, err := s.store.Load()
	if err != nil {
		return err
	}
	s.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { s.flushTokenUsage() })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users, s.userOrder = map[string]*User{}, nil
	s.groups, s.groupOrder = map[string]*Group{}, nil
	d, ok := data.(*pyval.Dict)
	if !ok {
		sys := systemGroups()
		for _, id := range []string{GroupIDAdmin, GroupIDUser, GroupIDReadOnly} {
			s.addGroup(sys[id])
		}
		s.buildTokenIndex()
		return nil
	}
	if err := s.decode(d); err != nil {
		return &storage.CorruptError{Key: StorageKey, Path: s.store.Path(), Err: err}
	}
	s.buildTokenIndex()
	s.store.DelaySave(s.dataToSave, initialLoadSaveDelay)
	return nil
}

func (s *Store) decode(d *pyval.Dict) error {
	f := fields{d: d}
	sys := systemGroups()
	has := map[string]bool{}
	groupWithoutPolicy := ""
	for _, item := range f.optList("groups") {
		gd := asDict(item)
		if gd == nil {
			return errors.New("groups: expected an object")
		}
		g := fields{d: gd}
		id := g.str("id")
		var grp *Group
		if sg := sys[id]; sg != nil {
			has[id] = true
			grp = sg
		} else {
			policy, _ := g.d.GetStr("policy")
			if policy == nil {
				if g.err != nil {
					return g.err
				}
				groupWithoutPolicy = id
				continue
			}
			grp = &Group{ID: id, Name: g.nstr("name"), Policy: policy}
		}
		if g.err != nil {
			return g.err
		}
		s.addGroup(grp)
	}
	migrateToAdmin := len(s.groups) == 0 && groupWithoutPolicy == ""
	if len(s.groups) > 0 {
		groupWithoutPolicy = ""
	}
	for _, id := range []string{GroupIDAdmin, GroupIDReadOnly, GroupIDUser} {
		if !has[id] {
			s.addGroup(sys[id])
		}
	}

	for _, item := range f.list("users") {
		ud := asDict(item)
		if ud == nil {
			return errors.New("users: expected an object")
		}
		uf := fields{d: ud}
		u := s.newUser(uf.str("id"))
		for _, gid := range uf.optList("group_ids") {
			id, _ := gid.(string)
			if groupWithoutPolicy != "" && id == groupWithoutPolicy {
				id = GroupIDAdmin
			}
			g := s.groups[id]
			if g == nil {
				return fmt.Errorf("user %s: unknown group %q", u.ID, id)
			}
			u.groups = append(u.groups, g)
		}
		u.name = uf.nstr("name")
		u.isOwner = uf.bool("is_owner")
		u.isActive = uf.bool("is_active")
		u.SystemGenerated = uf.bool("system_generated")
		if v, ok := uf.d.GetStr("local_only"); ok {
			u.localOnly = pyval.Truthy(v)
		}
		if !u.SystemGenerated && migrateToAdmin {
			u.groups = append(u.groups, s.groups[GroupIDAdmin])
		}
		if uf.err != nil {
			return uf.err
		}
		s.addUser(u)
	}

	creds := map[string]*Credentials{}
	for _, item := range f.list("credentials") {
		cd := asDict(item)
		if cd == nil {
			return errors.New("credentials: expected an object")
		}
		cf := fields{d: cd}
		c := &Credentials{
			ID:               cf.str("id"),
			AuthProviderType: cf.str("auth_provider_type"),
			AuthProviderID:   cf.nstr("auth_provider_id"),
			st:               s,
			data:             cf.dict("data"),
		}
		u := s.users[cf.str("user_id")]
		if cf.err != nil {
			return cf.err
		}
		if u == nil {
			return fmt.Errorf("credentials %s: unknown user", c.ID)
		}
		creds[c.ID] = c
		u.credentials = append(u.credentials, c)
	}

	for _, item := range f.list("refresh_tokens") {
		rd := asDict(item)
		if rd == nil {
			return errors.New("refresh_tokens: expected an object")
		}
		rf := fields{d: rd}
		if _, ok := rf.d.GetStr("jwt_key"); !ok {
			continue // pre-0.76
		}
		u := s.users[rf.str("user_id")]
		createdRaw := rf.str("created_at")
		created, createdNaive, ok := parseStoredTime(createdRaw)
		if !ok {
			s.hass.Log.Error(fmt.Sprintf("Ignoring refresh token %s with invalid created_at %s for user_id %s",
				rf.str("id"), createdRaw, rf.str("user_id")))
			continue
		}
		clientID := rf.nstr("client_id")
		tokenType := ""
		if v := rf.optNstr("token_type"); v != nil {
			tokenType = *v
		} else if clientID == nil {
			tokenType = TokenTypeSystem
		} else {
			tokenType = TokenTypeNormal
		}
		rt := &RefreshToken{
			ID:                    rf.str("id"),
			User:                  u,
			ClientID:              clientID,
			ClientName:            rf.optNstr("client_name"),
			ClientIcon:            rf.optNstr("client_icon"),
			TokenType:             tokenType,
			CreatedAt:             created,
			AccessTokenExpiration: rf.seconds("access_token_expiration"),
			Token:                 rf.str("token"),
			JWTKey:                rf.str("jwt_key"),
			lastUsedIP:            rf.optNstr("last_used_ip"),
			expireAt:              rf.optFloat("expire_at"),
			createdNaive:          createdNaive,
			Version:               rf.optNstr("version"),
		}
		if v := rf.optNstr("last_used_at"); v != nil && *v != "" {
			if t, naive, ok := parseStoredTime(*v); ok {
				rt.lastUsedAt, rt.lastUsedNaive = &t, naive
			}
		}
		if cid := rf.optNstr("credential_id"); cid != nil {
			rt.Credential = creds[*cid]
		}
		if v, _ := rf.d.GetStr("expire_at"); v != nil {
			_, rt.expireAtInt = v.(int64)
		}
		if rf.err != nil {
			return rf.err
		}
		if u == nil {
			return fmt.Errorf("refresh token %s: unknown user", rt.ID)
		}
		u.addToken(rt)
	}
	return f.err
}

func (s *Store) buildTokenIndex() {
	s.tokenToUser = map[string]string{}
	for _, uid := range s.userOrder {
		for id := range s.users[uid].tokens {
			s.tokenToUser[id] = uid
		}
	}
}

func (s *Store) scheduleSave() { s.store.DelaySave(s.dataToSave, defaultSaveDelay) }

// Flush writes pending changes now.
func (s *Store) Flush() error { return s.store.Flush() }

func (s *Store) dataToSave() any {
	s.mu.Lock()
	if s.usageTimer != nil {
		s.usageTimer()
		s.usageTimer = nil
	}
	s.mu.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	users := &pyval.List{}
	creds := &pyval.List{}
	tokens := &pyval.List{}
	for _, uid := range s.userOrder {
		u := s.users[uid]
		gids := &pyval.List{}
		for _, g := range u.groups {
			gids.Items = append(gids.Items, g.ID)
		}
		users.Items = append(users.Items, pyval.DictOf(
			"id", u.ID, "group_ids", gids, "is_owner", u.isOwner, "is_active", u.isActive,
			"name", pyval.Ptr(u.name), "system_generated", u.SystemGenerated, "local_only", u.localOnly,
		))
		for _, c := range u.credentials {
			creds.Items = append(creds.Items, pyval.DictOf(
				"id", c.ID, "user_id", u.ID, "auth_provider_type", c.AuthProviderType,
				"auth_provider_id", pyval.Ptr(c.AuthProviderID), "data", c.data,
			))
		}
		for _, rt := range u.refreshTokensLocked() {
			var lastUsed, credID, expire any
			if rt.lastUsedAt != nil {
				lastUsed = isoformat(*rt.lastUsedAt, rt.lastUsedNaive)
			}
			if rt.Credential != nil {
				credID = rt.Credential.ID
			}
			if rt.expireAt != nil {
				expire = *rt.expireAt
				if rt.expireAtInt {
					expire = int64(*rt.expireAt)
				}
			}
			tokens.Items = append(tokens.Items, pyval.DictOf(
				"id", rt.ID, "user_id", u.ID, "client_id", pyval.Ptr(rt.ClientID),
				"client_name", pyval.Ptr(rt.ClientName), "client_icon", pyval.Ptr(rt.ClientIcon),
				"token_type", rt.TokenType, "created_at", isoformat(rt.CreatedAt, rt.createdNaive),
				"access_token_expiration", totalSeconds(rt.AccessTokenExpiration),
				"token", rt.Token, "jwt_key", rt.JWTKey, "last_used_at", lastUsed,
				"last_used_ip", pyval.Ptr(rt.lastUsedIP), "expire_at", expire,
				"credential_id", credID, "version", pyval.Ptr(rt.Version),
			))
		}
	}
	groups := &pyval.List{}
	for _, gid := range s.groupOrder {
		g := s.groups[gid]
		gd := pyval.DictOf("id", g.ID, "name", pyval.Ptr(g.Name))
		if !g.SystemGenerated {
			_ = gd.Set("policy", g.Policy)
		}
		groups.Items = append(groups.Items, gd)
	}
	return pyval.DictOf("users", users, "groups", groups, "credentials", creds, "refresh_tokens", tokens)
}

// totalSeconds is timedelta.total_seconds(): always a float.
func totalSeconds(d time.Duration) float64 {
	us := d.Microseconds()
	return float64(us/1_000_000) + float64(us%1_000_000)/1e6
}

// Groups returns all groups.
func (s *Store) Groups() []*Group {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Group, 0, len(s.groupOrder))
	for _, id := range s.groupOrder {
		out = append(out, s.groups[id])
	}
	return out
}

// Group returns a group by id, or nil.
func (s *Store) Group(id string) *Group {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.groups[id]
}

// Users returns all users in creation order.
func (s *Store) Users() []*User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*User, 0, len(s.userOrder))
	for _, id := range s.userOrder {
		out = append(out, s.users[id])
	}
	return out
}

// User returns a user by id, or nil.
func (s *Store) User(id string) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users[id]
}

// UserCreate holds async_create_user's optional arguments.
type UserCreate struct {
	IsOwner, IsActive, SystemGenerated, LocalOnly *bool
	Credentials                                   *Credentials
	GroupIDs                                      []string
}

// CreateUser is async_create_user.
func (s *Store) CreateUser(name *string, o UserCreate) (*User, error) {
	s.mu.Lock()
	var groups []*Group
	for _, id := range o.GroupIDs {
		g := s.groups[id]
		if g == nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("Invalid group specified %s", id)
		}
		groups = append(groups, g)
	}
	id := NewID()
	for s.users[id] != nil {
		id = NewID()
	}
	u := s.newUser(id)
	u.name, u.groups = name, groups
	for _, f := range []struct {
		v   *bool
		dst *bool
	}{{o.IsOwner, &u.isOwner}, {o.IsActive, &u.isActive}, {o.LocalOnly, &u.localOnly}, {o.SystemGenerated, &u.SystemGenerated}} {
		if f.v != nil {
			*f.dst = *f.v
		}
	}
	s.addUser(u)
	if o.Credentials != nil {
		s.linkLocked(u, o.Credentials)
	}
	s.mu.Unlock()
	s.scheduleSave()
	return u, nil
}

// LinkUser adds credentials to a user (async_link_user).
func (s *Store) LinkUser(u *User, c *Credentials) {
	s.mu.Lock()
	s.linkLocked(u, c)
	s.mu.Unlock()
	s.scheduleSave()
}

func (s *Store) linkLocked(u *User, c *Credentials) {
	u.credentials = append(u.credentials, c)
	c.isNew = false
}

// RemoveUser is async_remove_user.
func (s *Store) RemoveUser(u *User) {
	s.mu.Lock()
	if s.users[u.ID] != nil {
		delete(s.users, u.ID)
		s.userOrder = slices.DeleteFunc(s.userOrder, func(id string) bool { return id == u.ID })
		for id := range u.tokens {
			delete(s.tokenToUser, id)
		}
		u.tokens, u.tokenOrder = map[string]*RefreshToken{}, nil
	}
	s.mu.Unlock()
	s.scheduleSave()
}

// UserUpdate holds async_update_user's arguments; nil leaves a field.
type UserUpdate struct {
	Name      *string
	IsActive  *bool
	GroupIDs  []string // nil: unchanged
	LocalOnly *bool
}

// UpdateUser is async_update_user.
func (s *Store) UpdateUser(u *User, o UserUpdate) error {
	s.mu.Lock()
	if o.GroupIDs != nil {
		groups := []*Group{}
		for _, id := range o.GroupIDs {
			g := s.groups[id]
			if g == nil {
				s.mu.Unlock()
				return errors.New("Invalid group specified.")
			}
			groups = append(groups, g)
		}
		u.groups = groups
		u.perms = nil
	}
	if o.Name != nil {
		u.name = o.Name
	}
	if o.IsActive != nil {
		u.isActive = *o.IsActive
		u.perms = nil
	}
	if o.LocalOnly != nil {
		u.localOnly = *o.LocalOnly
	}
	s.mu.Unlock()
	s.scheduleSave()
	return nil
}

// SetActive activates or deactivates a user.
func (s *Store) SetActive(u *User, active bool) {
	s.mu.Lock()
	u.isActive = active
	u.perms = nil
	s.mu.Unlock()
	s.scheduleSave()
}

// RemoveCredentials is async_remove_credentials.
func (s *Store) RemoveCredentials(c *Credentials) {
	s.mu.Lock()
	for _, uid := range s.userOrder {
		u := s.users[uid]
		if i := slices.Index(u.credentials, c); i >= 0 {
			u.credentials = slices.Delete(u.credentials, i, i+1)
			break
		}
	}
	s.mu.Unlock()
	s.scheduleSave()
}

// tokenCreate holds async_create_refresh_token's arguments.
type tokenCreate struct {
	ClientID, ClientName, ClientIcon *string
	TokenType                        string
	AccessTokenExpiration            time.Duration
	ExpireAt                         *float64
	Credential                       *Credentials
}

func (s *Store) createRefreshToken(u *User, o tokenCreate) (*RefreshToken, error) {
	rt := newRefreshToken(u, s.hass.Now())
	rt.ClientID, rt.TokenType = o.ClientID, o.TokenType
	rt.AccessTokenExpiration, rt.expireAt, rt.Credential = o.AccessTokenExpiration, o.ExpireAt, o.Credential
	if o.ClientName != nil && *o.ClientName != "" {
		rt.ClientName = o.ClientName
	}
	if o.ClientIcon != nil && *o.ClientIcon != "" {
		rt.ClientIcon = o.ClientIcon
	}
	s.mu.Lock()
	if s.users[u.ID] != u {
		s.mu.Unlock()
		return nil, fmt.Errorf("user %s no longer exists", u.ID)
	}
	u.addToken(rt)
	s.tokenToUser[rt.ID] = u.ID
	s.mu.Unlock()
	s.scheduleSave()
	return rt, nil
}

// removeRefreshToken reports whether the token was known.
func (s *Store) removeRefreshToken(rt *RefreshToken) bool {
	s.mu.Lock()
	uid, ok := s.tokenToUser[rt.ID]
	if ok {
		if u := s.users[uid]; u != nil {
			u.removeToken(rt.ID)
		}
		delete(s.tokenToUser, rt.ID)
	}
	s.mu.Unlock()
	if ok {
		s.scheduleSave()
	}
	return ok
}

// RefreshToken returns a refresh token by id, or nil.
func (s *Store) RefreshToken(id string) *RefreshToken {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if uid, ok := s.tokenToUser[id]; ok {
		if u := s.users[uid]; u != nil {
			return u.tokens[id]
		}
	}
	return nil
}

// RefreshTokenByToken finds a refresh token by its secret, comparing every
// token in constant time.
func (s *Store) RefreshTokenByToken(token string) *RefreshToken {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found *RefreshToken
	for _, uid := range s.userOrder {
		for _, rt := range s.users[uid].tokens {
			if constantTimeEqual(rt.Token, token) {
				found = rt
			}
		}
	}
	return found
}

// RefreshTokens returns every refresh token.
func (s *Store) RefreshTokens() []*RefreshToken {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*RefreshToken
	for _, uid := range s.userOrder {
		out = append(out, s.users[uid].refreshTokensLocked()...)
	}
	return out
}

// logRefreshTokenUsage is async_log_refresh_token_usage.
func (s *Store) logRefreshTokenUsage(rt *RefreshToken, remoteIP *string) {
	now := s.hass.Now()
	s.mu.Lock()
	rt.lastUsedAt, rt.lastUsedIP, rt.lastUsedNaive = &now, remoteIP, false
	if rt.expireAt != nil && *rt.expireAt != 0 {
		e := core.Timestamp(now) + RefreshTokenExpiration
		rt.expireAt, rt.expireAtInt = &e, false
	}
	s.mu.Unlock()
	s.scheduleSave()
}

// logLLATUsage is async_log_long_lived_access_token_usage: one timer
// collects the usage of all long-lived tokens.
func (s *Store) logLLATUsage(rt *RefreshToken, remoteIP *string) {
	now := s.hass.Now()
	s.mu.Lock()
	rt.lastUsedAt, rt.lastUsedIP, rt.lastUsedNaive = &now, remoteIP, false
	if s.usageTimer != nil {
		s.mu.Unlock()
		return
	}
	if st := s.hass.State(); st == core.StateStopping || st == core.StateFinalWrite {
		s.mu.Unlock()
		s.scheduleSave()
		return
	}
	t := time.AfterFunc(llatUsageSaveDelay, s.saveTokenUsage)
	s.usageTimer = func() { t.Stop() }
	s.mu.Unlock()
}

func (s *Store) saveTokenUsage() {
	s.mu.Lock()
	s.usageTimer = nil
	s.mu.Unlock()
	s.scheduleSave()
}

func (s *Store) flushTokenUsage() {
	s.mu.Lock()
	t := s.usageTimer
	s.mu.Unlock()
	if t != nil {
		t()
		s.saveTokenUsage()
	}
}

// setExpiry is async_set_expiry.
func (s *Store) setExpiry(rt *RefreshToken, enable bool) {
	s.mu.Lock()
	changed := true
	if enable {
		if rt.expireAt == nil {
			base := s.hass.Now()
			if rt.lastUsedAt != nil {
				base = *rt.lastUsedAt
			}
			e := core.Timestamp(base) + RefreshTokenExpiration
			rt.expireAt, rt.expireAtInt = &e, false
		} else {
			changed = false
		}
	} else {
		rt.expireAt, rt.expireAtInt = nil, false
	}
	s.mu.Unlock()
	if changed {
		s.scheduleSave()
	}
}

// UpdateCredentialsData replaces the data of credentials.
func (s *Store) UpdateCredentialsData(c *Credentials, data *pyval.Dict) {
	s.mu.Lock()
	c.data = data
	s.mu.Unlock()
	s.scheduleSave()
}

// credentialsOf returns the credentials of one provider.
func (s *Store) credentialsOf(typ string, id *string) []*Credentials {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Credentials
	for _, uid := range s.userOrder {
		for _, c := range s.users[uid].credentials {
			if c.AuthProviderType == typ && pyval.PtrEqual(c.AuthProviderID, id) {
				out = append(out, c)
			}
		}
	}
	return out
}

// userByCredentials returns the user holding credentials with c's id.
func (s *Store) userByCredentials(c *Credentials) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, uid := range s.userOrder {
		for _, uc := range s.users[uid].credentials {
			if uc.ID == c.ID {
				return s.users[uid]
			}
		}
	}
	return nil
}

// parseStoredTime is dt_util.parse_datetime; naive reports a datetime
// without offset (HA keeps it naive and writes it back that way).
func parseStoredTime(s string) (t time.Time, naive, ok bool) {
	t, ok = core.ParseDatetime(s)
	if !ok {
		return t, false, false
	}
	rest := ""
	if len(s) > 10 {
		rest = s[10:]
	}
	return t, !strings.ContainsAny(rest, "Z+-"), true
}

// isoformat is datetime.isoformat() of an aware or naive datetime.
func isoformat(t time.Time, naive bool) string {
	if !naive {
		return pyval.IsoFormat(t)
	}
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05")
	}
	return t.Format("2006-01-02T15:04:05.000000")
}
