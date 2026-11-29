package auth

import (
	"errors"
	"net/netip"

	"github.com/gonzalop/hago/internal/pyval"
)

// ErrInvalidAuth is InvalidAuthError: a refresh token may not be used.
type ErrInvalidAuth struct{ Msg string }

func (e *ErrInvalidAuth) Error() string { return e.Msg }

// ErrInvalidStepUp is InvalidStepUpError.
var ErrInvalidStepUp = errors.New("step-up verification failed")

// ProviderKey identifies a provider: (type, id); ID nil is None.
type ProviderKey struct {
	Type string
	ID   *string
}

func (k ProviderKey) String() string {
	if k.ID == nil {
		return k.Type
	}
	return k.Type + "/" + *k.ID
}

func (k ProviderKey) equal(o ProviderKey) bool { return k.Type == o.Type && pyval.PtrEqual(k.ID, o.ID) }

// Py is the handler tuple as JSON: [type, id].
func (k ProviderKey) Py() any { return pyval.NewList(k.Type, pyval.Ptr(k.ID)) }

// FlowContext is AuthFlowContext.
type FlowContext struct {
	IPAddress           netip.Addr
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
}

// Provider is AuthProvider.
type Provider interface {
	Key() ProviderKey
	// Name is the provider's title.
	Name() string
	// Initialize loads the provider's data.
	Initialize() error
	// CanStartLogin reports whether the login screen offers the provider.
	CanStartLogin(ctx *FlowContext) bool
	// LoginFlow returns what makes the login flow handler.
	LoginFlow(ctx *FlowContext) (LoginFlow, error)
	// GetOrCreateCredentials maps a finished flow's data to credentials.
	GetOrCreateCredentials(data *pyval.Dict) (*Credentials, error)
	// UserMeta describes the user to create for new credentials.
	UserMeta(c *Credentials) (UserMeta, error)
	// WillRemoveCredentials cleans up provider data.
	WillRemoveCredentials(c *Credentials) error
	// ValidateRefreshToken may refuse a refresh token (*ErrInvalidAuth).
	ValidateRefreshToken(rt *RefreshToken, remoteIP *string) error
}

// providerBase holds what every provider shares.
type providerBase struct {
	m     *Manager
	typ   string
	id    *string
	name  string
	title string
}

func (p *providerBase) Key() ProviderKey { return ProviderKey{p.typ, p.id} }

func (p *providerBase) Name() string {
	if p.name != "" {
		return p.name
	}
	return p.title
}

func (p *providerBase) credentials() []*Credentials { return p.m.store.credentialsOf(p.typ, p.id) }

func (p *providerBase) createCredentials(data *pyval.Dict) *Credentials {
	return &Credentials{ID: NewID(), AuthProviderType: p.typ, AuthProviderID: p.id, st: p.m.store, data: data, isNew: true}
}

func (*providerBase) CanStartLogin(*FlowContext) bool                   { return true }
func (*providerBase) WillRemoveCredentials(*Credentials) error          { return nil }
func (*providerBase) ValidateRefreshToken(*RefreshToken, *string) error { return nil }
func (*providerBase) Initialize() error                                 { return nil }
