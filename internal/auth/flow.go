package auth

import (
	"errors"

	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

// LoginFlow makes a provider's login flow handler (async_login_flow) for
// the flow f.
type LoginFlow func(f *flow.Flow) flow.Handler

// FlowManager is AuthManagerFlowManager: login flows keyed by provider.
type FlowManager struct {
	m  *Manager
	fm *flow.Manager
}

func newFlowManager(m *Manager) *FlowManager {
	fm := &FlowManager{m: m}
	fm.fm = flow.NewManager(flow.Options{Hass: m.hass, Hooks: loginHooks{m}, NewID: NewID})
	return fm
}

// loginHooks are AuthManagerFlowManager's async_create_flow and
// async_finish_flow.
type loginHooks struct{ m *Manager }

func (h loginHooks) CreateFlow(f *flow.Flow, _, _ *pyval.Dict) (flow.Handler, error) {
	ctx := f.Owner.(*FlowContext)
	p := h.m.Provider(f.Handler.(ProviderKey))
	if p == nil || !p.CanStartLogin(ctx) {
		return nil, &flow.UnknownHandler{}
	}
	lf, err := p.LoginFlow(ctx)
	if err != nil {
		return nil, err
	}
	return lf(f), nil
}

func (h loginHooks) FinishFlow(f *flow.Flow, r *flow.Result) (*flow.Result, error) {
	if r.Type != flow.CreateEntry {
		return r, nil
	}
	c, _ := r.Value.(*Credentials)
	if c == nil {
		key := f.Handler.(ProviderKey)
		p := h.m.Provider(key)
		if p == nil {
			return nil, errors.New("Unknown auth provider " + key.String())
		}
		var err error
		if c, err = p.GetOrCreateCredentials(r.Data); err != nil {
			return nil, err
		}
	}
	r.Value = &LoginResult{Credentials: c, Context: f.Owner.(*FlowContext)}
	return r, nil
}

func (loginHooks) Removed(*flow.Flow) {}

// Init starts a login flow with provider key (async_init).
func (fm *FlowManager) Init(key ProviderKey, ctx *FlowContext) (*flow.Result, error) {
	if ctx == nil {
		ctx = &FlowContext{}
	}
	return fm.fm.InitWith(flow.InitOptions{Owner: ctx}, key, nil, nil)
}

// Context is the context of a flow in progress past its first step
// (what the login views check).
func (fm *FlowManager) Context(id string) (*FlowContext, error) {
	f := fm.fm.Flow(id)
	if f == nil || f.Current() == nil {
		return nil, &flow.UnknownFlow{}
	}
	return f.Owner.(*FlowContext), nil
}

// Configure continues a flow with user input (async_configure).
func (fm *FlowManager) Configure(id string, input *pyval.Dict) (*flow.Result, error) {
	return fm.fm.Configure(id, input)
}

// Abort removes a flow (async_abort).
func (fm *FlowManager) Abort(id string) error { return fm.fm.Abort(id) }

// LoginResult is what a finished login flow's create_entry result holds:
// the credentials (result) and the flow context.
type LoginResult struct {
	Credentials *Credentials
	Context     *FlowContext
}

// LoginOutcome is a finished login flow's LoginResult (nil for other
// results).
func LoginOutcome(r *flow.Result) *LoginResult {
	l, _ := r.Value.(*LoginResult)
	return l
}

// createEntryCredentials finishes f with credentials as its result.
func createEntryCredentials(f *flow.Flow, c *Credentials) *flow.Result {
	r := f.CreateEntry(flow.EntryOpts{Data: pyval.NewDict()})
	r.Value = c
	return r
}
