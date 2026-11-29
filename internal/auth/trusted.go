package auth

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"

	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// trustedUsersEntry is one trusted_users network: user ids and groups.
type trustedUsersEntry struct {
	net    netip.Prefix
	users  []string
	groups []string
}

// TrustedNetworksProvider is the trusted_networks provider: passwordless
// login for existing users from trusted networks.
type TrustedNetworksProvider struct {
	*providerBase
	networks         []netip.Prefix
	trustedUsers     []trustedUsersEntry
	allowBypassLogin bool
}

func ipNetwork(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		s = pyval.Str(v)
	}
	p, err := httpapi.ParseNetwork(s)
	if err != nil {
		return nil, schema.Errorf(err.Error())
	}
	return p, nil
}

// uuid4Hex is cv.uuid4_hex.
func uuid4Hex(v any) (any, error) {
	s, ok := v.(string)
	b, err := hex.DecodeString(s)
	if !ok || err != nil || len(b) != 16 {
		return nil, schema.Errorf("Invalid Version4 UUID")
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	if hex.EncodeToString(b) != strings.ToLower(s) {
		return nil, schema.Errorf("Invalid Version4 UUID")
	}
	return s, nil
}

var groupEntry = schema.NewDict(schema.PreventExtra, schema.F(schema.Required("group"), schema.Str))

func trustedUserItem(v any) (any, error) {
	if out, err := uuid4Hex(v); err == nil {
		return out, nil
	}
	return groupEntry.Validate(v)
}

func trustedUsers(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("expected a dictionary")
	}
	var out []trustedUsersEntry
	for i := range d.Len() {
		k, val := d.At(i)
		n, err := ipNetwork(k)
		if err != nil {
			return nil, err
		}
		items, err := schema.All(schema.EnsureList, schema.ListOf(trustedUserItem))(val)
		if err != nil {
			return nil, err
		}
		e := trustedUsersEntry{net: n.(netip.Prefix)}
		l, _ := items.(*pyval.List)
		if l != nil {
			for _, it := range l.Items {
				switch x := it.(type) {
				case string:
					e.users = append(e.users, x)
				case *pyval.Dict:
					g, _ := x.GetStr("group")
					// HA flattens the group names character by character
					// (iterating over each string), so only one-character
					// group ids ever match. Kept for parity.
					for _, r := range g.(string) {
						e.groups = append(e.groups, string(r))
					}
				}
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func newTrustedNetworksProvider(m *Manager, c *pyval.Dict) (*TrustedNetworksProvider, error) {
	v, err := schema.NewDict(schema.PreventExtra, providerFields(
		schema.F(schema.Required("trusted_networks"), schema.All(schema.EnsureList, schema.ListOf(ipNetwork))),
		schema.F(schema.Default("trusted_users", pyval.NewDict()), trustedUsers),
		schema.F(schema.Default("allow_bypass_login", false), schema.Boolean),
	)...).Validate(c)
	if err != nil {
		m.hass.Log.Error(fmt.Sprintf("Invalid configuration for auth provider trusted_networks: %v", err))
		return nil, err
	}
	conf := v.(*pyval.Dict)
	p := &TrustedNetworksProvider{providerBase: baseFromConfig(m, conf, "Trusted Networks")}
	nets, _ := conf.GetStr("trusted_networks")
	if l, ok := nets.(*pyval.List); ok {
		for _, n := range l.Items {
			p.networks = append(p.networks, n.(netip.Prefix))
		}
	}
	tu, _ := conf.GetStr("trusted_users")
	p.trustedUsers, _ = tu.([]trustedUsersEntry)
	b, _ := conf.GetStr("allow_bypass_login")
	p.allowBypassLogin, _ = b.(bool)
	return p, nil
}

func containsAddr(nets []netip.Prefix, a netip.Addr) bool {
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

// ValidateAccess refuses addresses outside the trusted networks and
// proxies (async_validate_access).
func (p *TrustedNetworksProvider) ValidateAccess(a netip.Addr) error {
	if len(p.networks) == 0 {
		return &ErrInvalidAuth{Msg: "trusted_networks is not configured"}
	}
	if !containsAddr(p.networks, a) {
		return &ErrInvalidAuth{Msg: "Not in trusted_networks"}
	}
	var proxies []netip.Prefix
	if p.m.trustedProxies != nil {
		proxies = p.m.trustedProxies()
	}
	if containsAddr(proxies, a) {
		return &ErrInvalidAuth{Msg: "Can't allow access from a proxy server"}
	}
	return nil
}

// CanStartLogin is offered only to trusted addresses.
func (p *TrustedNetworksProvider) CanStartLogin(ctx *FlowContext) bool {
	return ctx.IPAddress.IsValid() && p.ValidateAccess(ctx.IPAddress) == nil
}

// ValidateRefreshToken requires the token to be used from a trusted
// address.
func (p *TrustedNetworksProvider) ValidateRefreshToken(_ *RefreshToken, remoteIP *string) error {
	if remoteIP == nil {
		return &ErrInvalidAuth{Msg: "Unknown remote ip can't be used for trusted network provider."}
	}
	a, err := netip.ParseAddr(*remoteIP)
	if err != nil {
		return &ErrInvalidAuth{Msg: err.Error()}
	}
	return p.ValidateAccess(a)
}

// LoginFlow lists the users that may log in from the flow's address.
func (p *TrustedNetworksProvider) LoginFlow(ctx *FlowContext) (LoginFlow, error) {
	var avail []*User
	for _, u := range p.m.store.Users() {
		if !u.SystemGenerated && u.IsActive() {
			avail = append(avail, u)
		}
	}
	for _, e := range p.trustedUsers {
		if !e.net.Contains(ctx.IPAddress) {
			continue
		}
		var keep []*User
		for _, u := range avail {
			ok := false
			for _, id := range e.users {
				ok = ok || id == u.ID
			}
			for _, g := range u.Groups() {
				for _, fg := range e.groups {
					ok = ok || g.ID == fg
				}
			}
			if ok {
				keep = append(keep, u)
			}
		}
		avail = keep
		break
	}
	users := make([][2]any, len(avail))
	for i, u := range avail {
		users[i] = [2]any{u.ID, pyval.Ptr(u.Name())}
	}
	return func(f *flow.Flow) flow.Handler {
		return &trustedLoginFlow{f: f, p: p, ip: ctx.IPAddress, users: users}
	}, nil
}

// GetOrCreateCredentials only logs in existing users.
func (p *TrustedNetworksProvider) GetOrCreateCredentials(data *pyval.Dict) (*Credentials, error) {
	v, _ := data.GetStr("user")
	uid, _ := v.(string)
	for _, u := range p.m.store.Users() {
		if u.ID != uid || u.SystemGenerated || !u.IsActive() {
			continue
		}
		for _, c := range p.credentials() {
			if c.DataStr("user_id") == uid {
				return c, nil
			}
		}
		c := p.createCredentials(pyval.DictOf("user_id", uid))
		p.m.store.LinkUser(u, c)
		return c, nil
	}
	return nil, &errTrustedInvalidUser{}
}

// errTrustedInvalidUser is the provider's InvalidUserError.
type errTrustedInvalidUser struct{}

func (*errTrustedInvalidUser) Error() string { return "invalid user" }

// UserMeta is never called: the provider does not create users.
func (p *TrustedNetworksProvider) UserMeta(*Credentials) (UserMeta, error) {
	return UserMeta{}, fmt.Errorf("NotImplementedError")
}

type trustedLoginFlow struct {
	f     *flow.Flow
	p     *TrustedNetworksProvider
	ip    netip.Addr
	users [][2]any
}

func (lf *trustedLoginFlow) ClassName() string { return "TrustedNetworksLoginFlow" }

func (lf *trustedLoginFlow) Step(id string) flow.StepFunc {
	if id != "init" {
		return nil
	}
	return lf.init
}

func (lf *trustedLoginFlow) init(input *pyval.Dict) (*flow.Result, error) {
	f := lf.f
	if lf.p.ValidateAccess(lf.ip) != nil {
		return f.Abort("not_allowed", nil, nil), nil
	}
	if input != nil {
		return f.CreateEntry(flow.EntryOpts{Data: input}), nil
	}
	if lf.p.allowBypassLogin && len(lf.users) == 1 {
		return f.CreateEntry(flow.EntryOpts{Data: pyval.DictOf("user", lf.users[0][0])}), nil
	}
	s := form.New(form.F(schema.Required("user"), form.InLabelled(lf.users...)))
	return f.ShowForm(flow.FormOpts{StepID: "init", Schema: s}), nil
}
