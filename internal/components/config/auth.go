// Package config is the config component (components/config): the
// websocket commands behind the settings pages.
package config

import (
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Options configure Setup.
type Options struct {
	Auth       *auth.Manager
	Registries *registry.Registries
	WS         *wsapi.API
	Frontend   *frontend.Frontend
	Config     *coreconfig.Config
	// HTTP serves /api/config/core/check_config when not nil.
	HTTP *httpapi.Server
	// CheckConfig is check_config.async_check_ha_config_file: its
	// error_str and warning_str ("" for none).
	CheckConfig func() (errors, warnings string)
}

// Component is the set-up config component.
type Component struct {
	auth *auth.Manager
	reg  *registry.Registries
	// createMu is CREATE_LOCK: the credentials check and link of
	// config/auth_provider/homeassistant/create run one at a time.
	createMu sync.Mutex
}

// Setup registers the commands and the config panel.
func Setup(o Options) (*Component, error) {
	c := &Component{auth: o.Auth, reg: o.Registries}
	cog, title := "mdi:cog", "config"
	if err := o.Frontend.RegisterPanel(frontend.Panel{ComponentName: "config", Title: &title, Icon: &cog,
		DefaultVisible: true, RequireAdmin: true, ShowInSidebar: true}, false); err != nil {
		return nil, err
	}
	strList := schema.ListOf(schema.Str)
	for _, cmd := range []*wsapi.Command{
		{Type: "config/auth/list", Admin: true, Async: true, Handler: c.authList},
		{Type: "config/auth/delete", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("user_id"), schema.Str)}, Handler: c.authDelete},
		{Type: "config/auth/create", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("name"), schema.Str),
			schema.F(schema.Optional("group_ids"), strList),
			schema.F(schema.Optional("local_only"), schema.Bool)}, Handler: c.authCreate},
		{Type: "config/auth/update", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("user_id"), schema.Str),
			schema.F(schema.Optional("name"), schema.Str),
			schema.F(schema.Optional("is_active"), schema.Bool),
			schema.F(schema.Optional("group_ids"), strList),
			schema.F(schema.Optional("local_only"), schema.Bool)}, Handler: c.authUpdate},
		{Type: "config/auth_provider/homeassistant/create", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("user_id"), schema.Str),
			schema.F(schema.Required("username"), schema.Str),
			schema.F(schema.Required("password"), schema.Str)}, Handler: c.providerCreate},
		{Type: "config/auth_provider/homeassistant/delete", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("username"), schema.Str)}, Handler: c.providerDelete},
		{Type: "config/auth_provider/homeassistant/change_password", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("current_password"), schema.Str),
			schema.F(schema.Required("new_password"), schema.Str)}, Handler: c.changePassword},
		{Type: "config/auth_provider/homeassistant/admin_change_password", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("user_id"), schema.Str),
			schema.F(schema.Required("password"), schema.Str)}, Handler: c.adminChangePassword},
		{Type: "config/auth_provider/homeassistant/admin_change_username", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("user_id"), schema.Str),
			schema.F(schema.Required("username"), schema.Str)}, Handler: c.adminChangeUsername},
	} {
		o.WS.Register(cmd)
	}
	c.registerRegistries(o.WS)
	c.registerDeviceEntity(o.WS)
	registerConfigEntries(o.WS)
	c.registerCore(o.WS, o.Config)
	if o.HTTP != nil {
		if err := registerCheckConfig(o.HTTP, o.CheckConfig); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// userInfo is _user_info.
func userInfo(u *auth.User) *pyval.Dict {
	var username any
	creds := pyval.NewList()
	for _, cr := range u.Credentials() {
		if username == nil && cr.AuthProviderType == "homeassistant" {
			username, _ = cr.Data().GetStr("username")
		}
		creds.Items = append(creds.Items, pyval.DictOf("type", cr.AuthProviderType))
	}
	groups := pyval.NewList()
	for _, g := range u.Groups() {
		groups.Items = append(groups.Items, g.ID)
	}
	var name any
	if n := u.Name(); n != nil {
		name = *n
	}
	return pyval.DictOf(
		"id", u.ID, "username", username, "name", name, "is_owner", u.IsOwner(), "is_active", u.IsActive(),
		"local_only", u.LocalOnly(), "system_generated", u.SystemGenerated, "group_ids", groups, "credentials", creds,
	)
}

func (c *Component) authList(conn *wsapi.Conn, m *wsapi.Msg) error {
	out := pyval.NewList()
	for _, u := range c.auth.Users() {
		out.Items = append(out.Items, userInfo(u))
	}
	conn.SendResult(m.ID, out)
	return nil
}

func (c *Component) authDelete(conn *wsapi.Conn, m *wsapi.Msg) error {
	id := m.Str("user_id")
	u := c.auth.User(id)
	switch {
	case id == conn.User.ID:
		conn.SendError(m.ID, "no_delete_self", "Unable to delete your own account")
	case u == nil:
		conn.SendError(m.ID, "not_found", "User not found")
	case u.SystemGenerated:
		conn.SendError(m.ID, "cannot_modify_system_generated", "Unable to delete system generated users.")
	case u.IsOwner():
		conn.SendError(m.ID, "cannot_delete_owner", "Unable to delete the owner")
	default:
		if err := c.auth.RemoveUser(u); err != nil {
			return err
		}
		conn.SendResult(m.ID, nil)
	}
	return nil
}

func strs(v any) []string {
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, x := range l.Items {
		out = append(out, x.(string))
	}
	return out
}

func optBool(m *wsapi.Msg, key string) *bool {
	b, ok := m.Get(key).(bool)
	if !ok {
		return nil
	}
	return &b
}

func (c *Component) authCreate(conn *wsapi.Conn, m *wsapi.Msg) error {
	u, err := c.auth.CreateUser(m.Str("name"), strs(m.Get("group_ids")), optBool(m, "local_only"))
	if err != nil {
		return err
	}
	conn.SendResult(m.ID, pyval.DictOf("user", userInfo(u)))
	return nil
}

func (c *Component) authUpdate(conn *wsapi.Conn, m *wsapi.Msg) error {
	u := c.auth.User(m.Str("user_id"))
	switch {
	case u == nil:
		conn.SendError(m.ID, wsapi.ErrNotFound, "User not found")
		return nil
	case u.SystemGenerated:
		conn.SendError(m.ID, "cannot_modify_system_generated", "Unable to update system generated users.")
		return nil
	case u.IsOwner() && m.Has("is_active") && !m.Get("is_active").(bool):
		conn.SendError(m.ID, "cannot_deactivate_owner", "Unable to deactivate owner.")
		return nil
	}
	up := auth.UserUpdate{IsActive: optBool(m, "is_active"), LocalOnly: optBool(m, "local_only")}
	if m.Has("name") {
		n := m.Str("name")
		up.Name = &n
	}
	if m.Has("group_ids") {
		up.GroupIDs = append([]string{}, strs(m.Get("group_ids"))...)
	}
	if err := c.auth.UpdateUser(u, up); err != nil {
		return err
	}
	conn.SendResult(m.ID, pyval.DictOf("user", userInfo(u)))
	return nil
}

func (c *Component) provider() (*auth.HassProvider, error) { return auth.HassProviderOf(c.auth) }

func (c *Component) providerCreate(conn *wsapi.Conn, m *wsapi.Msg) error {
	p, err := c.provider()
	if err != nil {
		return err
	}
	u := c.auth.User(m.Str("user_id"))
	switch {
	case u == nil:
		conn.SendError(m.ID, "not_found", "User not found")
		return nil
	case u.SystemGenerated:
		conn.SendError(m.ID, "system_generated", "Cannot add credentials to a system generated user.")
		return nil
	case u.IsOwner() && !conn.User.IsOwner():
		return &core.Unauthorized{Context: conn.Context()}
	}
	c.createMu.Lock()
	defer c.createMu.Unlock()
	if _, ok := p.Username(u); ok {
		conn.SendError(m.ID, "credentials_exist", "User already has credentials for this provider")
		return nil
	}
	username := m.Str("username")
	if err := p.AddAuth(username, m.Str("password")); err != nil {
		return err
	}
	cred, err := p.GetOrCreateCredentials(pyval.DictOf("username", username))
	if err != nil {
		return err
	}
	if err := c.auth.LinkUser(u, cred); err != nil {
		return err
	}
	conn.SendResult(m.ID, nil)
	return nil
}

func (c *Component) providerDelete(conn *wsapi.Conn, m *wsapi.Msg) error {
	p, err := c.provider()
	if err != nil {
		return err
	}
	username := m.Str("username")
	cred, err := p.GetOrCreateCredentials(pyval.DictOf("username", username))
	if err != nil {
		return err
	}
	if cred.IsNew() {
		if err := p.RemoveAuth(username); err != nil {
			return err
		}
		conn.SendResult(m.ID, nil)
		return nil
	}
	if u := c.auth.UserByCredentials(cred); u != nil && u.IsOwner() {
		conn.SendError(m.ID, "cannot_delete_owner_credentials", "Unable to delete the credentials of the owner")
		return nil
	}
	conn.DeferAuthClose(func() {
		if err = c.auth.RemoveCredentials(cred); err == nil {
			conn.SendResult(m.ID, nil)
		}
	})
	return err
}

func (c *Component) changePassword(conn *wsapi.Conn, m *wsapi.Msg) error {
	p, err := c.provider()
	if err != nil {
		return err
	}
	username, ok := p.Username(conn.User)
	if !ok {
		conn.SendError(m.ID, "credentials_not_found", "Credentials not found")
		return nil
	}
	// async_verify_step_up: the current password of the user's username.
	if p.ValidateLogin(username, m.Str("current_password")) != nil {
		conn.SendError(m.ID, "invalid_current_password", "Invalid current password")
		return nil
	}
	if err := p.ChangePassword(username, m.Str("new_password")); err != nil {
		return err
	}
	conn.SendResult(m.ID, nil)
	return nil
}

func (c *Component) adminChangePassword(conn *wsapi.Conn, m *wsapi.Msg) error {
	if !conn.User.IsOwner() {
		return &core.Unauthorized{Context: conn.Context()}
	}
	u := c.auth.User(m.Str("user_id"))
	if u == nil {
		conn.SendError(m.ID, "user_not_found", "User not found")
		return nil
	}
	p, err := c.provider()
	if err != nil {
		return err
	}
	username, ok := p.Username(u)
	if !ok {
		conn.SendError(m.ID, "credentials_not_found", "Credentials not found")
		return nil
	}
	if err := p.ChangePassword(username, m.Str("password")); err != nil {
		return err
	}
	conn.SendResult(m.ID, nil)
	return nil
}

func (c *Component) adminChangeUsername(conn *wsapi.Conn, m *wsapi.Msg) error {
	if !conn.User.IsOwner() {
		return &core.Unauthorized{Context: conn.Context()}
	}
	u := c.auth.User(m.Str("user_id"))
	if u == nil {
		conn.SendError(m.ID, "user_not_found", "User not found")
		return nil
	}
	p, err := c.provider()
	if err != nil {
		return err
	}
	var found *auth.Credentials
	for _, cr := range u.Credentials() {
		if cr.AuthProviderType == "homeassistant" {
			found = cr
			break
		}
	}
	if found == nil {
		conn.SendError(m.ID, "credentials_not_found", "Credentials not found")
		return nil
	}
	if err := p.ChangeUsername(found, m.Str("username")); err != nil {
		return err
	}
	conn.SendResult(m.ID, nil)
	return nil
}

// registerConfigEntries answers the config entry commands the frontend
// starts with.
//
// shortcut: config entries arrive in stage 4; until then there are none.
func registerConfigEntries(ws *wsapi.API) {
	typeFilter := schema.All(schema.EnsureList, schema.ListOf(schema.Str))
	ws.Register(&wsapi.Command{Type: "config_entries/get", Async: true, Fields: []schema.Field{
		schema.F(schema.Optional("type_filter"), typeFilter), schema.F(schema.Optional("domain"), schema.Str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, pyval.NewList())
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/subscribe", Async: true, Fields: []schema.Field{
		schema.F(schema.Optional("type_filter"), typeFilter),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.Subscribe(m.ID, func() {})
		c.SendResult(m.ID, nil)
		c.SendEvent(m.ID, pyval.NewList())
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/flow/subscribe", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.Subscribe(m.ID, func() {})
		c.SendEvent(m.ID, pyval.NewList())
		c.SendResult(m.ID, nil)
		return nil
	}})
}
