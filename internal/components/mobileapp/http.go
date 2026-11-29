package mobileapp

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"strings"

	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
)

var appDataSchema = schema.NewDict(schema.AllowExtra,
	schema.F(schema.Inclusive(attrPushToken, "push_cloud"), schema.String),
	schema.F(schema.Inclusive(attrPushURL, "push_cloud"), schema.URL),
	schema.F(schema.Optional(attrPushWSChannel), schema.Boolean),
	schema.F(schema.Optional(attrStartLiveActivity), schema.String),
).Validate

var registrationSchema = schema.NewDict(schema.RemoveExtra,
	schema.F(schema.Default(attrAppData, pyval.NewDict()), appDataSchema),
	schema.F(schema.Required(attrAppID), schema.String),
	schema.F(schema.Required(attrAppName), schema.String),
	schema.F(schema.Required(attrAppVersion), schema.String),
	schema.F(schema.Required(attrDeviceName), schema.String),
	schema.F(schema.Required(attrManufacturer), schema.String),
	schema.F(schema.Required(attrModel), schema.String),
	schema.F(schema.Optional(attrDeviceID), schema.String),
	schema.F(schema.Required(attrOSName), schema.String),
	schema.F(schema.Optional(attrOSVersion), schema.String),
	schema.F(schema.Default(attrSupportsEncryption, false), schema.Boolean),
)

func (m *MobileApp) registerHTTPViews(srv *httpapi.Server) error {
	if srv == nil {
		return nil
	}
	return srv.RegisterView(&httpapi.View{
		URL:     "/api/mobile_app/registrations",
		Name:    "api:mobile_app:register",
		Methods: map[string]httpapi.HandlerFunc{"POST": m.handleRegistration},
	})
}

func (m *MobileApp) handleRegistration(w http.ResponseWriter, r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid JSON", "")
	}
	raw, err := pyval.FromJSON(body)
	if err != nil {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid JSON", "")
	}
	validated, err := registrationSchema.Validate(raw)
	if err != nil {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, err.Error(), "")
	}
	data := validated.(*pyval.Dict).Copy()

	ri := httpapi.Info(r)
	if ri.User == nil {
		return httpapi.JSONMessage(w, r, http.StatusUnauthorized, "Unauthorized", "")
	}
	userID := ri.User.UserID()

	m.regMu.Lock()
	defer m.regMu.Unlock()

	var whBytes [32]byte
	if _, err := rand.Read(whBytes[:]); err != nil {
		return httpapi.JSONMessage(w, r, http.StatusInternalServerError, "Failed to generate webhook ID", "")
	}
	webhookID := hex.EncodeToString(whBytes[:])
	_ = data.Set(confWebhook, webhookID)

	if data.BoolOr(attrSupportsEncryption, false) {
		secret, err := generateHexSecret()
		if err != nil {
			return httpapi.JSONMessage(w, r, http.StatusInternalServerError, "Failed to generate secret", "")
		}
		_ = data.Set(confSecret, secret)
	}
	_ = data.Set(confUserID, userID)

	// Fallback to device_id if slug is empty (note hago's Slugify returns "unknown" for non-empty symbol-only strings).
	devName := strField(data, attrDeviceName)
	sl := slug.Slugify(devName, "")
	if sl == "" || (sl == "unknown" && !strings.EqualFold(strings.TrimSpace(devName), "unknown")) {
		if devID := strField(data, attrDeviceID); devID != "" {
			_ = data.Set(attrDeviceName, devID)
		}
	}

	ok := false
	if devID := strField(data, attrDeviceID); devID != "" {
		uniqueID := strField(data, attrAppID) + "-" + devID
		if existing := m.o.ConfigEntries.EntryForUniqueID(Domain, uniqueID); existing != nil {
			if strField(existing.Data(), confUserID) != userID && !ri.User.IsAdmin() {
				return httpapi.JSONMessage(w, r, http.StatusForbidden, "Forbidden", "")
			}
			ok = m.updateRegistration(r.Context(), existing, data)
		} else {
			ok = m.createRegistrationEntry(data)
		}
	} else {
		ok = m.createRegistrationEntry(data)
	}
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusInternalServerError, "Failed to register the app", "")
	}

	var secretVal any
	if s, ok := data.GetStr(confSecret); ok {
		secretVal = s
	}
	// shortcut: Nabu Casa remote UI / cloudhook integration is out of scope.
	resp := pyval.DictOf(
		confCloudURL, nil,
		confRemoteUI, nil,
		confSecret, secretVal,
		confWebhook, webhookID,
	)
	return httpapi.JSON(w, r, http.StatusCreated, resp)
}

func (m *MobileApp) createRegistrationEntry(data *pyval.Dict) bool {
	res, err := m.o.ConfigEntries.Flows().Init(Domain, pyval.DictOf("source", "registration"), data)
	if err != nil || res == nil {
		return false
	}
	return res.Type == flow.CreateEntry
}
