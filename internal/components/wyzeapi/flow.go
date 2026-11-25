package wyzeapi

import (
	"context"
	"errors"
	"strconv"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wyze"
)

type wyzeConfigFlow struct {
	cf         *configentries.ConfigFlow
	ce         *configentries.Manager
	newAuth    func(email, password, keyID, apiKey string) (*wyze.AuthLib, error)
	auth       *wyze.AuthLib
	userParams map[string]string
}

func (f *wyzeConfigFlow) Step(stepID string) flow.StepFunc {
	switch stepID {
	case "user":
		return f.stepUser
	case "2fa":
		return f.step2FA
	case "reauth":
		return f.stepReauth
	default:
		return nil
	}
}

func (f *wyzeConfigFlow) stepReauth(_ *pyval.Dict) (*flow.Result, error) {
	entry, err := f.cf.ReauthEntry()
	if err != nil || entry == nil || entry.Domain != Domain {
		return f.cf.Abort("reauth_entry_missing", nil, nil), nil
	}
	return f.stepUser(nil)
}

func (f *wyzeConfigFlow) stepUser(input *pyval.Dict) (*flow.Result, error) {
	userSchema := form.New(
		form.Field{Key: schema.Required(ConfUsername), Value: form.Str},
		form.Field{Key: schema.Required(ConfPassword), Value: form.Str},
		form.Field{Key: schema.Required(ConfKeyID), Value: form.Str},
		form.Field{Key: schema.Required(ConfAPIKey), Value: form.Str},
	)
	if input == nil {
		return f.cf.ShowForm(flow.FormOpts{
			StepID: "user",
			Schema: userSchema,
		}), nil
	}

	username := dataString(input, ConfUsername)
	password := dataString(input, ConfPassword)
	keyID := dataString(input, ConfKeyID)
	apiKey := dataString(input, ConfAPIKey)
	f.userParams = map[string]string{
		ConfUsername: username,
		ConfPassword: password,
		ConfKeyID:    keyID,
		ConfAPIKey:   apiKey,
	}

	var auth *wyze.AuthLib
	var err error
	if f.newAuth != nil {
		auth, err = f.newAuth(username, password, keyID, apiKey)
	} else {
		auth, err = wyze.NewAuthLib(wyze.WithCredentials(username, password, keyID, apiKey))
	}
	if err != nil {
		errs := pyval.DictOf("base", "cannot_connect")
		return f.cf.ShowForm(flow.FormOpts{StepID: "user", Schema: userSchema, Errors: errs}), nil
	}
	f.auth = auth

	tok, err := auth.Login(context.Background(), username, password, keyID, apiKey)
	if err != nil {
		if errors.Is(err, wyze.ErrTwoFactorRequired) {
			return f.step2FA(nil)
		}
		errKey := "cannot_connect"
		if errors.Is(err, wyze.ErrAccessToken) || errors.Is(err, wyze.ErrLogin) {
			errKey = "invalid_auth"
		}
		errs := pyval.DictOf("base", errKey)
		return f.cf.ShowForm(flow.FormOpts{StepID: "user", Schema: userSchema, Errors: errs}), nil
	}

	f.userParams[ConfAccessToken] = tok.AccessToken
	f.userParams[ConfRefreshToken] = tok.RefreshToken
	f.userParams[ConfRefreshTime] = strconv.FormatFloat(tok.RefreshTime, 'f', -1, 64)
	return f.finishAuth()
}

func (f *wyzeConfigFlow) step2FA(input *pyval.Dict) (*flow.Result, error) {
	twoFASchema := form.New(
		form.Field{Key: schema.Required(ConfAccessToken), Value: form.Str},
	)
	if input == nil {
		return f.cf.ShowForm(flow.FormOpts{
			StepID: "2fa",
			Schema: twoFASchema,
		}), nil
	}

	code := dataString(input, ConfAccessToken)
	if f.auth == nil {
		errs := pyval.DictOf("base", "unknown")
		return f.cf.ShowForm(flow.FormOpts{StepID: "2fa", Schema: twoFASchema, Errors: errs}), nil
	}

	tok, err := f.auth.Login2FA(context.Background(), code)
	if err != nil {
		errs := pyval.DictOf("base", "invalid_auth")
		return f.cf.ShowForm(flow.FormOpts{StepID: "2fa", Schema: twoFASchema, Errors: errs}), nil
	}

	f.userParams[ConfAccessToken] = tok.AccessToken
	f.userParams[ConfRefreshToken] = tok.RefreshToken
	f.userParams[ConfRefreshTime] = strconv.FormatFloat(tok.RefreshTime, 'f', -1, 64)
	return f.finishAuth()
}

func (f *wyzeConfigFlow) finishAuth() (*flow.Result, error) {
	data := pyval.NewDict()
	for k, v := range f.userParams {
		_ = data.Set(k, v)
	}

	if f.cf.Source() == configentries.SourceReauth {
		entry, err := f.cf.ReauthEntry()
		if err != nil || entry == nil || entry.Domain != Domain {
			return f.cf.Abort("reauth_entry_missing", nil, nil), nil
		}
		if dataString(entry.Data(), ConfUsername) != f.userParams[ConfUsername] {
			return f.cf.Abort("wrong_account", nil, nil), nil
		}
		return f.cf.UpdateReloadAndAbort(entry, configentries.EntryChanges{
			Data:   data,
			Reason: "reauth_successful",
		}, true)
	}

	if len(f.ce.Entries(Domain, true, true)) > 0 {
		return f.cf.Abort("already_configured", nil, nil), nil
	}

	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title: f.userParams[ConfUsername],
		Data:  data,
	})
}

type wyzeOptionsFlow struct {
	of *configentries.OptionsFlow
}

func (f *wyzeOptionsFlow) Step(stepID string) flow.StepFunc {
	if stepID == "init" {
		return f.stepInit
	}
	return nil
}

func (f *wyzeOptionsFlow) stepInit(input *pyval.Dict) (*flow.Result, error) {
	if input != nil {
		return f.of.CreateEntry(flow.EntryOpts{Data: input}), nil
	}
	cur := DefaultBulbLocalControl
	if entry, err := f.of.Entry(); err == nil && entry != nil {
		cur = dataBool(entry.Options(), ConfBulbLocalControl, DefaultBulbLocalControl)
	}
	s := form.New(
		form.Field{
			Key:   schema.Optional(ConfBulbLocalControl).WithDefault(cur),
			Value: form.Bool,
		},
	)
	return f.of.ShowForm(flow.FormOpts{
		StepID: "init",
		Schema: s,
	}), nil
}
