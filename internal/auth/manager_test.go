package auth

import (
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/jwt"
	"github.com/gonzalop/hago/internal/pyval"
)

func testManager(t *testing.T, providers ...*pyval.Dict) (*Manager, *core.ManualClock) {
	t.Helper()
	clk := core.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk, Log: slog.New(slog.DiscardHandler)})
	m, err := New(h, Options{Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	return m, clk
}

func TestOwnerAndUsers(t *testing.T) {
	m, _ := testManager(t)
	sys, err := m.CreateSystemUser("Content", []string{GroupIDReadOnly}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := m.CreateUser("A", []string{GroupIDAdmin}, nil)
	b, _ := m.CreateUser("B", []string{GroupIDUser}, nil)
	if sys.IsOwner() || !a.IsOwner() || b.IsOwner() {
		t.Fatalf("owner: sys %v a %v b %v", sys.IsOwner(), a.IsOwner(), b.IsOwner())
	}
	if !a.IsAdmin() || b.IsAdmin() || sys.IsAdmin() {
		t.Fatal("is_admin")
	}
	if err := m.RemoveUser(a); err == nil {
		t.Fatal("removed the owner")
	}
	if err := m.DeactivateUser(a); err == nil {
		t.Fatal("deactivated the owner")
	}
	if _, err := m.CreateUser("C", []string{"nope"}, nil); err == nil {
		t.Fatal("unknown group accepted")
	}
	if b.Permissions().CheckEntity("light.x", PolicyControl) != true {
		t.Fatal("users group controls entities")
	}
	ro, _ := m.CreateUser("RO", []string{GroupIDReadOnly}, nil)
	if p := ro.Permissions(); !p.CheckEntity("light.x", PolicyRead) || p.CheckEntity("light.x", PolicyControl) {
		t.Fatal("read-only policy")
	}
	if err := m.UpdateUser(ro, UserUpdate{GroupIDs: []string{GroupIDUser}}); err != nil {
		t.Fatal(err)
	}
	if !ro.Permissions().CheckEntity("light.x", PolicyControl) {
		t.Fatal("permissions not recomputed after a group change")
	}
}

func TestRefreshTokenRules(t *testing.T) {
	m, _ := testManager(t)
	sys, _ := m.CreateSystemUser("S", nil, nil)
	u, _ := m.CreateUser("U", nil, nil)
	client := "http://c/"
	name := "Script"
	for _, c := range []struct {
		u *User
		o RefreshTokenCreate
	}{
		{sys, RefreshTokenCreate{ClientID: &client}},
		{u, RefreshTokenCreate{}},
		{u, RefreshTokenCreate{TokenType: TokenTypeSystem}},
		{u, RefreshTokenCreate{TokenType: TokenTypeLongLivedAccessToken}},
	} {
		if _, err := m.CreateRefreshToken(c.u, c.o); err == nil {
			t.Errorf("accepted %+v", c.o)
		}
	}
	rt, err := m.CreateRefreshToken(sys, RefreshTokenCreate{})
	if err != nil || rt.TokenType != TokenTypeSystem || rt.ExpireAt() != nil {
		t.Fatalf("system token: %v %+v", err, rt)
	}
	llat, err := m.CreateRefreshToken(u, RefreshTokenCreate{TokenType: TokenTypeLongLivedAccessToken, ClientName: &name, AccessTokenExpiration: 3650 * 24 * time.Hour})
	if err != nil || llat.ExpireAt() != nil {
		t.Fatalf("llat: %v", err)
	}
	if _, err := m.CreateRefreshToken(u, RefreshTokenCreate{TokenType: TokenTypeLongLivedAccessToken, ClientName: &name}); err == nil {
		t.Fatal("duplicate llat name accepted")
	}
	normal, err := m.CreateRefreshToken(u, RefreshTokenCreate{ClientID: &client})
	if err != nil || normal.ExpireAt() == nil {
		t.Fatalf("normal token: %v", err)
	}
}

func TestAccessTokens(t *testing.T) {
	m, clk := testManager(t)
	u, _ := m.CreateUser("U", nil, nil)
	client := "http://c/"
	rt, _ := m.CreateRefreshToken(u, RefreshTokenCreate{ClientID: &client})
	ip := "10.0.0.1"
	tok, err := m.CreateAccessToken(rt, &ip)
	if err != nil {
		t.Fatal(err)
	}
	now := clk.Now().Unix()
	claims, err := jwt.Decode(tok, rt.JWTKey, clk.Now(), jwt.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != rt.ID || claims["exp"] == nil {
		t.Fatalf("claims %v", claims)
	}
	// PyJWT's compact payload, keys in HA's order.
	want := jwt.Encode([]byte(`{"iss":"`+rt.ID+`","iat":`+itoa(now)+`,"exp":`+itoa(now+1800)+`}`), rt.JWTKey)
	if tok != want {
		t.Fatalf("token %s, want %s", tok, want)
	}
	if got := rt.LastUsedIP(); got == nil || *got != ip {
		t.Fatal("usage not logged")
	}
	if m.ValidateAccessToken(tok) != rt {
		t.Fatal("valid token refused")
	}
	if m.ValidateAccessToken(tok+"x") != nil || m.ValidateAccessToken("garbage") != nil {
		t.Fatal("bad token accepted")
	}
	clk.Advance(1800*time.Second + 9*time.Second)
	if m.ValidateAccessToken(tok) != rt {
		t.Fatal("leeway of 10 seconds not applied")
	}
	clk.Advance(2 * time.Second)
	if m.ValidateAccessToken(tok) != nil {
		t.Fatal("expired token accepted")
	}
	tok, _ = m.CreateAccessToken(rt, nil)
	m.store.SetActive(u, false)
	if m.ValidateAccessToken(tok) != nil {
		t.Fatal("inactive user's token accepted")
	}
}

func itoa(n int64) string { return pyval.Str(n) }

func TestDeactivateRevokes(t *testing.T) {
	m, _ := testManager(t)
	u, _ := m.CreateUser("Owner", nil, nil)
	v, _ := m.CreateUser("V", nil, nil)
	client := "http://c/"
	rt, _ := m.CreateRefreshToken(v, RefreshTokenCreate{ClientID: &client})
	revoked := 0
	m.RegisterRevokeCallback(rt.ID, func() { revoked++ })
	unreg := m.RegisterRevokeCallback(rt.ID, func() { revoked += 10 })
	unreg()
	if err := m.UpdateUser(v, UserUpdate{IsActive: new(false)}); err != nil {
		t.Fatal(err)
	}
	if revoked != 1 || m.RefreshToken(rt.ID) != nil || len(v.RefreshTokens()) != 0 {
		t.Fatalf("revoked %d", revoked)
	}
	_ = u
}

func TestExpiredTokensRemoved(t *testing.T) {
	m, clk := testManager(t)
	u, _ := m.CreateUser("U", nil, nil)
	client := "http://c/"
	rt, _ := m.CreateRefreshToken(u, RefreshTokenCreate{ClientID: &client})
	m.cancelExpiration()
	m.trackNextExpiration()
	clk.Advance(89 * 24 * time.Hour)
	if m.RefreshToken(rt.ID) == nil {
		t.Fatal("removed early")
	}
	clk.Advance(2 * 24 * time.Hour)
	if m.RefreshToken(rt.ID) != nil {
		t.Fatal("expired token kept")
	}
}

func TestGetOrCreateUser(t *testing.T) {
	m, _ := testManager(t)
	hp, err := HassProviderOf(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := hp.AddAuth("bob", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := hp.AddAuth("Bob", "pw"); err == nil {
		t.Fatal("unnormalized username accepted")
	}
	if err := hp.AddAuth("bob", "pw"); err == nil {
		t.Fatal("duplicate username accepted")
	}
	c1, _ := hp.GetOrCreateCredentials(pyval.DictOf("username", "Bob"))
	c2, _ := hp.GetOrCreateCredentials(pyval.DictOf("username", "bob"))
	u, err := m.GetOrCreateUser(c1)
	if err != nil {
		t.Fatal(err)
	}
	// Users created by a login are admins, never the owner (onboarding
	// creates the owner with CreateUser).
	if u.IsOwner() || *u.Name() != "bob" || !u.IsAdmin() {
		t.Fatal("first user")
	}
	if _, err := m.GetOrCreateUser(c2); !errors.Is(err, ErrDuplicateCredentials) {
		t.Fatalf("second sign-in: %v", err)
	}
	if u2, err := m.GetOrCreateUser(c1); err != nil || u2 != u {
		t.Fatal("linked credentials")
	}
	if err := hp.ValidateLogin(" BOB", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := hp.ChangePassword("bob", "new"); err != nil {
		t.Fatal(err)
	}
	if err := hp.ValidateLogin("bob", "pw"); !errors.Is(err, ErrInvalidLogin) {
		t.Fatal("old password accepted")
	}
	if err := hp.ChangeUsername(c1, "robert"); err != nil {
		t.Fatal(err)
	}
	if c1.DataStr("username") != "robert" || hp.ValidateLogin("robert", "new") != nil {
		t.Fatal("rename")
	}
}

func TestTrustedNetworks(t *testing.T) {
	m, _ := testManager(t, pyval.DictOf("type", "trusted_networks",
		"trusted_networks", pyval.NewList("192.168.0.0/24", "127.0.0.1"),
		"allow_bypass_login", true,
	), pyval.DictOf("type", "homeassistant"))
	u, _ := m.CreateUser("Only", nil, nil)
	key := ProviderKey{Type: "trusted_networks"}
	p := m.Provider(key).(*TrustedNetworksProvider)
	trusted := &FlowContext{IPAddress: netip.MustParseAddr("192.168.0.5")}
	if !p.CanStartLogin(trusted) || p.CanStartLogin(&FlowContext{IPAddress: netip.MustParseAddr("10.0.0.1")}) {
		t.Fatal("CanStartLogin")
	}
	if _, err := m.LoginFlow.Init(key, &FlowContext{IPAddress: netip.MustParseAddr("10.0.0.1")}); !isUnknownHandler(err) {
		t.Fatalf("untrusted init: %v", err)
	}
	res, err := m.LoginFlow.Init(key, trusted)
	if err != nil || res.Type != flow.CreateEntry || LoginOutcome(res) == nil {
		t.Fatalf("bypass login: %v %+v", err, res)
	}
	if got, _ := m.GetOrCreateUser(LoginOutcome(res).Credentials); got != u {
		t.Fatal("bypass login user")
	}
	_, _ = m.CreateUser("Second", nil, nil)
	res, _ = m.LoginFlow.Init(key, trusted)
	if res.Type != flow.Form || len(res.Schema.Fields) != 1 || len(pickerOptions(res).Items) != 2 {
		t.Fatalf("user picker: %+v", res)
	}
	if _, err := m.LoginFlow.Configure(res.FlowID, pyval.DictOf("user", "nope")); err == nil {
		t.Fatal("unknown user accepted")
	}
	ip := "10.0.0.1"
	rt, _ := m.CreateRefreshToken(u, RefreshTokenCreate{ClientID: new("http://c/"), Credential: u.Credentials()[0]})
	if _, err := m.CreateAccessToken(rt, &ip); err == nil {
		t.Fatal("trusted_networks token used from outside")
	}
	if _, err := m.CreateAccessToken(rt, new("192.168.0.9")); err != nil {
		t.Fatal(err)
	}
	if _, err := newTrustedNetworksProvider(m, pyval.DictOf("type", "trusted_networks", "trusted_networks", "10.0.0.1/8")); err == nil {
		t.Fatal("host bits accepted")
	}
}

func TestTrustedNetworksProxyRejectionAndUserFiltering(t *testing.T) {
	clk := core.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk, Log: slog.New(slog.DiscardHandler)})

	// Pre-create users in storage via a manager, then load with trusted_users config.
	m, err := New(h, Options{})
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := m.CreateUser("Alice", []string{GroupIDAdmin}, nil)
	bob, _ := m.CreateUser("Bob", []string{GroupIDUser}, nil)
	if err := m.store.store.Save(m.store.dataToSave()); err != nil {
		t.Fatal(err)
	}

	// Invalid non-UUID4 user ID in trusted_users must be rejected.
	if _, err := newTrustedNetworksProvider(m, pyval.DictOf(
		"type", "trusted_networks",
		"trusted_networks", pyval.NewList("192.168.0.0/24"),
		"trusted_users", pyval.DictOf("192.168.0.0/24", "not-a-uuid"),
	)); err == nil {
		t.Fatal("invalid trusted_users UUID accepted")
	}

	m2, err := New(h, Options{
		Providers: []*pyval.Dict{
			pyval.DictOf(
				"type", "trusted_networks",
				"trusted_networks", pyval.NewList("192.168.0.0/24", "10.1.0.0/24", "127.0.0.1"),
				"trusted_users", pyval.DictOf(
					"192.168.0.0/24", pyval.NewList(alice.ID),
					"10.1.0.0/24", pyval.NewList(bob.ID),
				),
			),
		},
		TrustedProxies: func() []netip.Prefix {
			return []netip.Prefix{netip.MustParsePrefix("192.168.0.1/32")}
		},
	})
	if err != nil {
		t.Fatalf("New with trusted_networks: %v", err)
	}
	key := ProviderKey{Type: "trusted_networks"}
	p := m2.Provider(key).(*TrustedNetworksProvider)

	// Proxy IP inside trusted_networks must be rejected.
	proxyCtx := &FlowContext{IPAddress: netip.MustParseAddr("192.168.0.1")}
	if p.CanStartLogin(proxyCtx) {
		t.Fatal("proxy IP allowed to start login")
	}
	if err := p.ValidateAccess(proxyCtx.IPAddress); err == nil {
		t.Fatal("proxy IP accepted by ValidateAccess")
	}
	// Non-proxy IP in 192.168.0.0/24 sees only alice.
	res, err := m2.LoginFlow.Init(key, &FlowContext{IPAddress: netip.MustParseAddr("192.168.0.5")})
	if err != nil || res.Type != flow.Form {
		t.Fatalf("192.168.0.5 init: err=%v res=%+v", err, res)
	}
	opts := pickerOptions(res)
	if len(opts.Items) != 1 || opts.Items[0].(pyval.Tuple)[0] != alice.ID {
		t.Fatalf("192.168.0.5 picker = %v, want only %s", opts.Items, alice.ID)
	}
	// IP in 10.1.0.0/24 sees only bob.
	res, err = m2.LoginFlow.Init(key, &FlowContext{IPAddress: netip.MustParseAddr("10.1.0.9")})
	if err != nil || res.Type != flow.Form {
		t.Fatalf("10.1.0.9 init: err=%v res=%+v", err, res)
	}
	opts = pickerOptions(res)
	if len(opts.Items) != 1 || opts.Items[0].(pyval.Tuple)[0] != bob.ID {
		t.Fatalf("10.1.0.9 picker = %v, want only %s", opts.Items, bob.ID)
	}
	// Trusted IP without a trusted_users rule sees both users.
	res, err = m2.LoginFlow.Init(key, &FlowContext{IPAddress: netip.MustParseAddr("127.0.0.1")})
	if err != nil || res.Type != flow.Form {
		t.Fatalf("127.0.0.1 init: err=%v res=%+v", err, res)
	}
	if got := len(pickerOptions(res).Items); got != 2 {
		t.Fatalf("127.0.0.1 picker len = %d, want 2", got)
	}
}

func TestRemoveCredentialsRevokesTokensAndAuth(t *testing.T) {
	m, _ := testManager(t)
	hp, err := HassProviderOf(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := hp.AddAuth("carol", "secret"); err != nil {
		t.Fatal(err)
	}
	cred, err := hp.GetOrCreateCredentials(pyval.DictOf("username", "carol"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := m.GetOrCreateUser(cred)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := m.CreateRefreshToken(u, RefreshTokenCreate{ClientID: new("http://c/"), Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	revoked := 0
	m.RegisterRevokeCallback(rt.ID, func() { revoked++ })

	m.RemoveCredentials(cred)

	if len(u.Credentials()) != 0 {
		t.Fatalf("credentials still linked: %d", len(u.Credentials()))
	}
	if revoked != 1 || m.RefreshToken(rt.ID) != nil {
		t.Fatalf("linked refresh token not revoked: revoked=%d token=%v", revoked, m.RefreshToken(rt.ID))
	}
	if err := hp.ValidateLogin("carol", "secret"); !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("auth still valid after RemoveCredentials: %v", err)
	}
}

func pickerOptions(r *flow.Result) *pyval.List {
	opts, _ := r.Schema.Serialize().Items[0].(*pyval.Dict).GetStr("options")
	l, _ := opts.(*pyval.List)
	return l
}

func isUnknownHandler(err error) bool {
	_, ok := errors.AsType[*flow.UnknownHandler](err)
	return ok
}

func TestMain(m *testing.M) {
	FastHashingForTests()
	m.Run()
}
