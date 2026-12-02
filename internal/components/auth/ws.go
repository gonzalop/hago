package auth

import (
	"math"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// registerWS registers the auth/* websocket commands.
func (c *Component) registerWS(ws *wsapi.API) {
	user := &wsapi.UserCheck{}
	for _, cmd := range []*wsapi.Command{
		{Type: "auth/current_user", User: user, Async: true, Handler: c.wsCurrentUser},
		{Type: "auth/long_lived_access_token", User: user, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("lifespan"), schema.Int),
			schema.F(schema.Required("client_name"), schema.Str),
			schema.F(schema.Optional("client_icon"), schema.Str),
		}, Handler: c.wsLongLivedToken},
		{Type: "auth/refresh_tokens", User: user, Handler: wsRefreshTokens},
		{Type: "auth/delete_refresh_token", User: user, Fields: []schema.Field{
			schema.F(schema.Required("refresh_token_id"), schema.Str),
		}, Handler: c.wsDeleteRefreshToken},
		{Type: "auth/delete_all_refresh_tokens", User: user, Fields: []schema.Field{
			schema.F(schema.Optional("token_type"), schema.String),
			schema.F(schema.Default("delete_current_token", true), schema.Bool),
		}, Handler: c.wsDeleteAllRefreshTokens},
		{Type: "auth/sign_path", User: user, Fields: []schema.Field{
			schema.F(schema.Required("path"), schema.Str),
			schema.F(schema.Default("expires", int64(30)), schema.Int),
		}, Handler: c.wsSignPath},
		{Type: "auth/refresh_token_set_expiry", User: user, Fields: []schema.Field{
			schema.F(schema.Required("refresh_token_id"), schema.Str),
			schema.F(schema.Required("enable_expiry"), schema.Bool),
		}, Handler: c.wsSetExpiry},
	} {
		ws.Register(cmd)
	}
}

func (c *Component) wsCurrentUser(conn *wsapi.Conn, m *wsapi.Msg) error {
	u := conn.User
	creds := pyval.NewList()
	for _, cr := range u.Credentials() {
		creds.Items = append(creds.Items, pyval.DictOf(
			"auth_provider_type", cr.AuthProviderType, "auth_provider_id", pyval.Ptr(cr.AuthProviderID)))
	}
	// shortcut: no MFA modules (auth_mfa_modules) yet.
	conn.SendResult(m.ID, pyval.DictOf(
		"id", u.ID, "name", pyval.Ptr(u.Name()), "is_owner", u.IsOwner(), "is_admin", u.IsAdmin(),
		"credentials", creds, "mfa_modules", pyval.NewList(),
	))
	return nil
}

func (c *Component) wsLongLivedToken(conn *wsapi.Conn, m *wsapi.Msg) error {
	name := m.Str("client_name")
	var icon *string
	if m.Has("client_icon") {
		s := m.Str("client_icon")
		icon = &s
	}
	const maxLifespanDays = int64(math.MaxInt64 / (24 * time.Hour))
	days := m.Get("lifespan").(int64)
	if days <= 0 || days > maxLifespanDays {
		conn.SendError(m.ID, wsapi.ErrInvalidFormat, "lifespan out of range")
		return nil
	}
	rt, err := c.auth.CreateRefreshToken(conn.User, auth.RefreshTokenCreate{
		ClientName: &name, ClientIcon: icon, TokenType: auth.TokenTypeLongLivedAccessToken,
		AccessTokenExpiration: time.Duration(days) * 24 * time.Hour,
	})
	if err != nil {
		return err // ValueError in HA: unknown_error
	}
	tok, err := c.auth.CreateAccessToken(rt, nil)
	if err != nil {
		conn.SendError(m.ID, wsapi.ErrUnauthorized, err.Error())
		return nil
	}
	conn.SendResult(m.ID, tok)
	return nil
}

func wsRefreshTokens(conn *wsapi.Conn, m *wsapi.Msg) error {
	out := pyval.NewList()
	for _, rt := range conn.User.RefreshTokens() {
		var provider any
		if rt.Credential != nil {
			provider = rt.Credential.AuthProviderType
		}
		var expire any
		if e := rt.ExpireAt(); e != nil && *e != 0 {
			sec := int64(*e)
			expire = pyval.IsoFormat(time.Unix(sec, int64((*e-float64(sec))*1e9)).UTC().Round(time.Microsecond))
		}
		out.Items = append(out.Items, pyval.DictOf(
			"auth_provider_type", provider,
			"client_icon", pyval.Ptr(rt.ClientIcon),
			"client_id", pyval.Ptr(rt.ClientID),
			"client_name", pyval.Ptr(rt.ClientName),
			"created_at", rt.CreatedAtISO(),
			"expire_at", expire,
			"id", rt.ID,
			"is_current", rt.ID == conn.RefreshTokenID,
			"last_used_at", pyval.Ptr(rt.LastUsedAtISO()),
			"last_used_ip", pyval.Ptr(rt.LastUsedIP()),
			"type", rt.TokenType,
		))
	}
	conn.SendResult(m.ID, out)
	return nil
}

func (c *Component) wsDeleteRefreshToken(conn *wsapi.Conn, m *wsapi.Msg) error {
	rt := conn.User.RefreshToken(m.Str("refresh_token_id"))
	if rt == nil {
		conn.SendError(m.ID, "invalid_token_id", "Received invalid token")
		return nil
	}
	c.auth.RemoveRefreshToken(rt)
	conn.SendResult(m.ID, pyval.NewDict())
	return nil
}

func (c *Component) wsDeleteAllRefreshTokens(conn *wsapi.Conn, m *wsapi.Msg) error {
	keepCurrent := !m.Get("delete_current_token").(bool)
	tokenType, filter := m.Get("token_type").(string)
	conn.DeferAuthClose(func() {
		failed := false
		for _, rt := range conn.User.RefreshTokens() {
			if (rt.ID == conn.RefreshTokenID && keepCurrent) || (filter && tokenType != rt.TokenType) {
				continue
			}
			func() {
				defer func() {
					if r := recover(); r != nil {
						c.log.Error("Error during refresh token removal", "panic", r)
						failed = true
					}
				}()
				c.auth.RemoveRefreshToken(rt)
			}()
		}
		if failed {
			conn.SendError(m.ID, "token_removing_error", "During removal, an error was raised.")
		} else {
			conn.SendResult(m.ID, pyval.NewDict())
		}
	})
	return nil
}

func (c *Component) wsSignPath(conn *wsapi.Conn, m *wsapi.Msg) error {
	const maxSignExpires = int64(math.MaxInt64 / time.Second)
	secs := m.Get("expires").(int64)
	if secs < 0 || secs > maxSignExpires {
		conn.SendError(m.ID, wsapi.ErrInvalidFormat, "expires out of range")
		return nil
	}
	exp := time.Duration(secs) * time.Second
	conn.SendResult(m.ID, pyval.DictOf("path", c.http.SignPath(m.Str("path"), exp, conn.RefreshTokenID)))
	return nil
}

func (c *Component) wsSetExpiry(conn *wsapi.Conn, m *wsapi.Msg) error {
	rt := conn.User.RefreshToken(m.Str("refresh_token_id"))
	if rt == nil {
		conn.SendError(m.ID, "invalid_token_id", "Received invalid token")
		return nil
	}
	c.auth.SetExpiry(rt, m.Get("enable_expiry").(bool))
	conn.SendResult(m.ID, pyval.NewDict())
	return nil
}
