package bootstrap

import (
	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// setupContentUser is http's async_setup_auth: the system user whose
// refresh token signs paths for no particular user, kept in
// .storage/http.auth.
func setupContentUser(h *core.Hass, m *auth.Manager, srv *httpapi.Server) error {
	store := storage.New(h, 1, 1, httpapi.AuthStorageKey, storage.Options{})
	raw, err := store.Load()
	if err != nil {
		return err
	}
	data, _ := raw.(*pyval.Dict)
	if data == nil {
		data = pyval.NewDict()
	}
	var tokenID string
	if v, ok := data.GetStr("content_user"); ok {
		id, _ := v.(string)
		if u := m.User(id); u != nil {
			if rts := u.RefreshTokens(); len(rts) > 0 {
				tokenID = rts[0].ID
			}
		}
	}
	if tokenID == "" {
		u, err := m.CreateSystemUser(httpapi.ContentUserName, []string{auth.GroupIDReadOnly}, nil)
		if err != nil {
			return err
		}
		rt, err := m.CreateRefreshToken(u, auth.RefreshTokenCreate{})
		if err != nil {
			return err
		}
		tokenID = rt.ID
		data = data.Copy()
		_ = data.Set("content_user", u.ID)
		if err := store.Save(data); err != nil {
			return err
		}
	}
	srv.SetContentRefreshToken(tokenID)
	return nil
}
