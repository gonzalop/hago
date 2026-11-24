package backup

import (
	"errors"
	"net/http"

	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var onboardingRestoreSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("backup_id"), schema.Str),
	schema.F(schema.Required("agent_id"), schema.Str),
	schema.F(schema.Optional("password"), schema.Str),
	schema.F(schema.Optional("restore_addons"), schema.ListOf(schema.Str)),
	schema.F(schema.Default("restore_database", true), schema.Bool),
	schema.F(schema.Optional("restore_folders"), schema.ListOf(folderEnumSchema)),
)

// RegisterOnboardingViews registers the unauthenticated onboarding backup views
// when onboarding is not yet finished. Requests once onboarded return 401.
func RegisterOnboardingViews(m *Manager, srv *httpapi.Server, isOnboarded func() bool) error {
	if m == nil || srv == nil {
		return nil
	}
	if isOnboarded != nil && isOnboarded() {
		return nil
	}
	checkActive := func(w http.ResponseWriter) bool {
		if isOnboarded != nil && isOnboarded() {
			httpapi.WriteError(w, http.StatusUnauthorized)
			return false
		}
		return true
	}

	views := []*httpapi.View{
		{
			URL:    "/api/onboarding/backup/info",
			Name:   "api:onboarding:backup:info",
			NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: func(w http.ResponseWriter, r *http.Request) error {
					if !checkActive(w) {
						return nil
					}
					backups, _ := m.ListBackups(r.Context())
					return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf(
						"backups", backupListToPy(backups),
						"state", string(m.State()),
						"last_action_event", eventToPy(m.LastActionEvent()),
					))
				},
			},
		},
		{
			URL:         "/api/onboarding/backup/restore",
			Name:        "api:onboarding:backup:restore",
			NoAuth:      true,
			MaxBodySize: httpapi.MaxUnauthenticatedBodySize,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodPost: func(w http.ResponseWriter, r *http.Request) error {
					if !checkActive(w) {
						return nil
					}
					d, err := httpapi.ReadJSON(w, r, m.log, onboardingRestoreSchema, false)
					if d == nil {
						return err
					}
					backupID, _ := d.GetStr("backup_id")
					agentID, _ := d.GetStr("agent_id")
					pwVal, _ := d.GetStr("password")
					dbVal, _ := d.GetStr("restore_database")
					restoreDB, _ := dbVal.(bool)

					if err := m.RestoreBackup(
						r.Context(),
						pyval.Str(backupID),
						pyval.Str(agentID),
						optStrOrNil(pwVal),
						true,
						restoreDB,
						false,
					); err != nil {
						if errors.Is(err, ErrIncorrectPassword) {
							return httpapi.JSON(w, r, http.StatusBadRequest, pyval.DictOf("code", "incorrect_password"))
						}
						return httpapi.JSON(w, r, http.StatusBadRequest, pyval.DictOf("code", "restore_failed", "message", err.Error()))
					}
					w.WriteHeader(http.StatusOK)
					return nil
				},
			},
		},
		{
			URL:         "/api/onboarding/backup/upload",
			Name:        "api:onboarding:backup:upload",
			NoAuth:      true,
			MaxBodySize: maxUploadBodySize,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodPost: func(w http.ResponseWriter, r *http.Request) error {
					if !checkActive(w) {
						return nil
					}
					return m.handleUploadPost(w, r)
				},
			},
		},
	}

	for _, v := range views {
		if err := srv.RegisterView(v); err != nil {
			return err
		}
	}
	return nil
}
