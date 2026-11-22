package auth

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/cases"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

// HassProviderStorageKey is the homeassistant provider's storage key.
const HassProviderStorageKey = "auth_provider.homeassistant"

// bcryptCost is bcrypt.gensalt(rounds=12); tests lower it.
var bcryptCost = 12

// compareHash is bcrypt.CompareHashAndPassword; tests memoize it.
var compareHash = bcrypt.CompareHashAndPassword

// FastHashingForTests lowers the bcrypt cost of new hashes and memoizes
// hash checks, so cost-12 hashes from goldens are checked once per test
// binary (bcrypt is about 10x slower under -race). Only call it from
// TestMain.
func FastHashingForTests() {
	bcryptCost = 4
	var memo sync.Map
	compareHash = func(h, pw []byte) error {
		k := string(h) + "\x00" + string(pw)
		if v, ok := memo.Load(k); ok {
			err, _ := v.(error)
			return err
		}
		err := bcrypt.CompareHashAndPassword(h, pw)
		memo.Store(k, err)
		return err
	}
}

// dummyHash is checked when the user does not exist, so the time taken
// does not tell.
var dummyHash = []byte("$2b$12$CiuFGszHx9eNHxPuQcwBWez4CwDTOcLTX5CbOpV6gef2nYuXkY7BO")

// ErrInvalidLogin is InvalidAuth: wrong username or password.
var ErrInvalidLogin = errors.New("invalid username or password")

// InvalidUserError is InvalidUser / InvalidUsername, with the translation
// key HA raises (domain "auth").
type InvalidUserError struct {
	Key          string
	Placeholders map[string]string
}

func (e *InvalidUserError) Error() string { return e.Key }

// Translation is the error's translation key (domain "auth").
func (e *InvalidUserError) Translation() *core.Translation {
	return &core.Translation{Domain: "auth", Key: e.Key, Placeholders: e.Placeholders}
}

// providerSchema is AUTH_PROVIDER_SCHEMA.
func providerFields(extra ...schema.Field) []schema.Field {
	return append([]schema.Field{
		schema.F(schema.Required("type"), schema.Str),
		schema.F(schema.Optional("name"), schema.Str),
		schema.F(schema.Optional("id"), schema.Str),
	}, extra...)
}

func baseFromConfig(m *Manager, c *pyval.Dict, title string) *providerBase {
	p := &providerBase{m: m, title: title}
	t, _ := c.GetStr("type")
	p.typ, _ = t.(string)
	if v, ok := c.GetStr("id"); ok {
		s, _ := v.(string)
		p.id = &s
	}
	if v, ok := c.GetStr("name"); ok {
		p.name, _ = v.(string)
	}
	return p
}

// HassProvider is the homeassistant provider: users and bcrypt passwords
// in .storage/auth_provider.homeassistant.
type HassProvider struct {
	*providerBase
	store *storage.Store

	initMu sync.Mutex
	mu     sync.Mutex
	loaded bool
	users  []*pyval.Dict
}

func newHassProvider(m *Manager, c *pyval.Dict) (*HassProvider, error) {
	v, err := schema.NewDict(schema.AllowExtra, providerFields()...).Validate(c)
	if err != nil {
		return nil, err
	}
	c = v.(*pyval.Dict)
	if _, ok := c.GetStr("id"); ok {
		return nil, schema.Errorf("ID is not allowed for the homeassistant auth provider.")
	}
	return &HassProvider{
		providerBase: baseFromConfig(m, c, "Home Assistant Local"),
		store:        storage.New(m.hass, 1, 1, HassProviderStorageKey, storage.Options{Private: true}),
	}, nil
}

// HassProviderOf returns the homeassistant provider (async_get_provider).
func HassProviderOf(m *Manager) (*HassProvider, error) {
	for _, p := range m.Providers() {
		if hp, ok := p.(*HassProvider); ok {
			return hp, nil
		}
	}
	return nil, errors.New("Provider not found")
}

// Initialize loads the users.
func (p *HassProvider) Initialize() error {
	p.initMu.Lock()
	defer p.initMu.Unlock()
	p.mu.Lock()
	loaded := p.loaded
	p.mu.Unlock()
	if loaded {
		return nil
	}
	data, err := p.store.Load()
	if err != nil {
		return err
	}
	var users []*pyval.Dict
	if d, ok := data.(*pyval.Dict); ok {
		f := fields{d: d}
		for _, u := range f.list("users") {
			ud, ok := u.(*pyval.Dict)
			if !ok {
				return &storage.CorruptError{Key: HassProviderStorageKey, Path: p.store.Path(), Err: errors.New("user is not an object")}
			}
			users = append(users, ud)
		}
		if f.err != nil {
			return &storage.CorruptError{Key: HassProviderStorageKey, Path: p.store.Path(), Err: f.err}
		}
	}
	p.mu.Lock()
	p.users, p.loaded = users, true
	p.mu.Unlock()
	return nil
}

var foldCaser = cases.Fold()

// NormalizeUsername is strip().casefold().
func NormalizeUsername(s string) string {
	s = strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
	})
	return foldCaser.String(s)
}

func userField(u *pyval.Dict, key string) string {
	v, _ := u.GetStr(key)
	s, _ := v.(string)
	return s
}

func hashPassword(password string) (string, error) {
	h, err := bcrypt.GenerateFromPassword(truncate72(password), bcryptCost)
	if err != nil {
		return "", err
	}
	// pyca/bcrypt writes $2b$; for passwords this short it is the same
	// algorithm as Go's $2a$, so store what HA would.
	if bytes.HasPrefix(h, []byte("$2a$")) {
		h[2] = 'b'
	}
	return base64.StdEncoding.EncodeToString(h), nil
}

func truncate72(password string) []byte {
	b := []byte(password)
	if len(b) > 72 {
		b = b[:72]
	}
	return b
}

// ValidateLogin checks a username and password (ErrInvalidLogin).
func (p *HassProvider) ValidateLogin(username, password string) error {
	if err := p.Initialize(); err != nil {
		return err
	}
	username = NormalizeUsername(username)
	var found *pyval.Dict
	p.mu.Lock()
	for _, u := range p.users {
		if NormalizeUsername(userField(u, "username")) == username {
			found = u
		}
	}
	var stored string
	if found != nil {
		stored = userField(found, "password")
	}
	p.mu.Unlock()
	if found == nil {
		_ = compareHash(dummyHash, []byte("foo"))
		return ErrInvalidLogin
	}
	h, err := base64.StdEncoding.DecodeString(stored)
	if err != nil {
		return err
	}
	if compareHash(h, truncate72(password)) != nil {
		return ErrInvalidLogin
	}
	return nil
}

// Save writes the users now.
func (p *HassProvider) Save() error {
	p.mu.Lock()
	l := &pyval.List{}
	for _, u := range p.users {
		l.Items = append(l.Items, u)
	}
	p.mu.Unlock()
	return p.store.Save(pyval.DictOf("users", l))
}

// validateNewUsernameLocked is _validate_new_username.
func (p *HassProvider) validateNewUsernameLocked(name string) error {
	norm := NormalizeUsername(name)
	if norm != name {
		return &InvalidUserError{Key: "username_not_normalized", Placeholders: map[string]string{"new_username": name}}
	}
	for _, u := range p.users {
		if NormalizeUsername(userField(u, "username")) == norm {
			return &InvalidUserError{Key: "username_already_exists", Placeholders: map[string]string{"username": name}}
		}
	}
	return nil
}

// AddAuth adds a username and password and saves (async_add_auth).
func (p *HassProvider) AddAuth(username, password string) error {
	if err := p.Initialize(); err != nil {
		return err
	}
	p.mu.Lock()
	err := p.validateNewUsernameLocked(username)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	h, err := hashPassword(password)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if err := p.validateNewUsernameLocked(username); err != nil {
		p.mu.Unlock()
		return err
	}
	p.users = append(p.users, pyval.DictOf("username", username, "password", h))
	p.mu.Unlock()
	return p.Save()
}

func (p *HassProvider) indexLocked(username string) int {
	username = NormalizeUsername(username)
	for i, u := range p.users {
		if NormalizeUsername(userField(u, "username")) == username {
			return i
		}
	}
	return -1
}

// RemoveAuth removes a username and saves (async_remove_auth).
func (p *HassProvider) RemoveAuth(username string) error {
	if err := p.Initialize(); err != nil {
		return err
	}
	p.mu.Lock()
	i := p.indexLocked(username)
	if i < 0 {
		p.mu.Unlock()
		return &InvalidUserError{Key: "user_not_found"}
	}
	p.users = append(p.users[:i:i], p.users[i+1:]...)
	p.mu.Unlock()
	return p.Save()
}

// ChangePassword sets a new password and saves (async_change_password).
func (p *HassProvider) ChangePassword(username, password string) error {
	if err := p.Initialize(); err != nil {
		return err
	}
	h, err := hashPassword(password)
	if err != nil {
		return err
	}
	p.mu.Lock()
	i := p.indexLocked(username)
	if i < 0 {
		p.mu.Unlock()
		return &InvalidUserError{Key: "user_not_found"}
	}
	u := p.users[i].Copy()
	_ = u.Set("password", h)
	p.users[i] = u
	p.mu.Unlock()
	return p.Save()
}

// ChangeUsername renames credentials' username (async_change_username).
func (p *HassProvider) ChangeUsername(c *Credentials, newUsername string) error {
	if err := p.Initialize(); err != nil {
		return err
	}
	p.mu.Lock()
	if err := p.validateNewUsernameLocked(newUsername); err != nil {
		p.mu.Unlock()
		return err
	}
	i := p.indexLocked(c.DataStr("username"))
	if i < 0 {
		p.mu.Unlock()
		return &InvalidUserError{Key: "user_not_found"}
	}
	u := p.users[i].Copy()
	_ = u.Set("username", newUsername)
	p.users[i] = u
	p.mu.Unlock()
	data := c.Data().Copy()
	_ = data.Set("username", newUsername)
	p.m.UpdateCredentialsData(c, data)
	return p.Save()
}

// Username returns the user's username with this provider, if any.
func (p *HassProvider) Username(u *User) (string, bool) {
	for _, c := range u.Credentials() {
		if c.AuthProviderType == p.typ && strEqual(c.AuthProviderID, p.id) {
			return c.DataStr("username"), true
		}
	}
	return "", false
}

// GetOrCreateCredentials finds the credentials of the username, or makes
// new ones.
func (p *HassProvider) GetOrCreateCredentials(data *pyval.Dict) (*Credentials, error) {
	if err := p.Initialize(); err != nil {
		return nil, err
	}
	v, _ := data.GetStr("username")
	s, _ := v.(string)
	username := NormalizeUsername(s)
	for _, c := range p.credentials() {
		if NormalizeUsername(c.DataStr("username")) == username {
			return c, nil
		}
	}
	return p.createCredentials(pyval.DictOf("username", username)), nil
}

// UserMeta names the user after the username.
func (p *HassProvider) UserMeta(c *Credentials) (UserMeta, error) {
	return UserMeta{Name: new(c.DataStr("username")), IsActive: true}, nil
}

// WillRemoveCredentials removes the username too.
func (p *HassProvider) WillRemoveCredentials(c *Credentials) error {
	err := p.RemoveAuth(c.DataStr("username"))
	if _, ok := errors.AsType[*InvalidUserError](err); ok {
		return nil
	}
	return err
}

// LoginFlow returns the username/password flow.
func (p *HassProvider) LoginFlow(*FlowContext) (LoginFlow, error) {
	return func(f *flow.Flow) flow.Handler { return &hassLoginFlow{p: p, f: f} }, nil
}

var hassLoginSchema = form.New(form.F(schema.Required("username"), form.Str), form.F(schema.Required("password"), form.Str))

type hassLoginFlow struct {
	p *HassProvider
	f *flow.Flow
}

func (lf *hassLoginFlow) ClassName() string { return "HassLoginFlow" }

func (lf *hassLoginFlow) Step(id string) flow.StepFunc {
	if id != "init" {
		return nil
	}
	return lf.init
}

func (lf *hassLoginFlow) init(input *pyval.Dict) (*flow.Result, error) {
	errs := pyval.NewDict()
	if input != nil {
		u, _ := input.GetStr("username")
		pw, _ := input.GetStr("password")
		us, _ := u.(string)
		pws, _ := pw.(string)
		err := lf.p.ValidateLogin(us, pws)
		switch {
		case errors.Is(err, ErrInvalidLogin):
			_ = errs.Set("base", "invalid_auth")
		case err != nil:
			return nil, err
		default:
			data := input.Copy()
			data.Delete("password")
			return mfaFinish(lf.f, lf.p, data)
		}
	}
	return lf.f.ShowForm(flow.FormOpts{StepID: "init", Schema: hassLoginSchema, Errors: errs}), nil
}

// mfaFinish is MfaLoginFlow.async_finish: hago has no MFA modules, so the
// flow finishes with the credentials.
func mfaFinish(f *flow.Flow, p Provider, data *pyval.Dict) (*flow.Result, error) {
	c, err := p.GetOrCreateCredentials(data)
	if err != nil {
		return nil, err
	}
	return createEntryCredentials(f, c), nil
}
