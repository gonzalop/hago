package sidecar

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const flowValidateTimeout = 10 * time.Second

type configFlow struct {
	s             *Sidecar
	cf            *configentries.ConfigFlow
	reconfigEntry *configentries.Entry
}

func newConfigFlow(s *Sidecar, cf *configentries.ConfigFlow) *configFlow {
	return &configFlow{s: s, cf: cf}
}

func (f *configFlow) Step(id string) flow.StepFunc {
	switch id {
	case "user":
		return f.stepUser
	case "reconfigure":
		return f.stepReconfigure
	default:
		return nil
	}
}

func (f *configFlow) stepUser(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return f.showForm("user", pyval.NewDict(), true, ""), nil
	}

	rawURL := strings.TrimSpace(strFromDict(in, ConfURL))
	token := strings.TrimSpace(strFromDict(in, ConfToken))
	verifySSL := boolFromDict(in, ConfVerifySSL, true)
	inc := strSliceFromDict(in, ConfIncludeDomains)
	exc := strSliceFromDict(in, ConfExcludeDomains)
	fwd := strSliceFromDict(in, ConfForwardEvents)

	if errCode := f.s.validateConnection(rawURL, token, verifySSL); errCode != "" {
		return f.showForm("user", in, false, errCode), nil
	}

	uid := Domain
	if _, err := f.cf.SetUniqueID(&uid, false); err != nil {
		return nil, err
	}
	if err := f.cf.AbortIfUniqueIDConfigured(nil, false); err != nil {
		return nil, err
	}

	data := buildEntryData(rawURL, token, verifySSL, inc, exc, fwd)
	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title: Title,
		Data:  data,
	})
}

func (f *configFlow) stepReconfigure(in *pyval.Dict) (*flow.Result, error) {
	entry := f.reconfigEntry
	if entry == nil {
		var err error
		entry, err = f.cf.ReconfigureEntry()
		if err != nil {
			return nil, err
		}
		f.reconfigEntry = entry
	}
	cur := entry.Data()
	if in == nil {
		return f.showForm("reconfigure", cur, false, ""), nil
	}

	rawURL := strings.TrimSpace(strFromDict(in, ConfURL))
	token := strings.TrimSpace(strFromDict(in, ConfToken))
	if token == "" {
		token = strings.TrimSpace(strFromDict(cur, ConfToken))
	}
	verifySSL := boolFromDict(in, ConfVerifySSL, boolFromDict(cur, ConfVerifySSL, true))
	inc := strSliceFromDict(in, ConfIncludeDomains)
	exc := strSliceFromDict(in, ConfExcludeDomains)
	fwd := strSliceFromDict(in, ConfForwardEvents)

	if errCode := f.s.validateConnection(rawURL, token, verifySSL); errCode != "" {
		return f.showForm("reconfigure", in, false, errCode), nil
	}

	updates := buildEntryData(rawURL, token, verifySSL, inc, exc, fwd)
	return f.cf.UpdateReloadAndAbort(entry, configentries.EntryChanges{
		DataUpdates: updates,
		Reason:      "reconfigure_successful",
	}, false)
}

func (f *configFlow) showForm(stepID string, defaults *pyval.Dict, requireToken bool, errCode string) *flow.Result {
	defURL := strFromDict(defaults, ConfURL)
	defVerify := boolFromDict(defaults, ConfVerifySSL, true)
	defInc := toPyList(strSliceFromDict(defaults, ConfIncludeDomains))
	defExc := toPyList(strSliceFromDict(defaults, ConfExcludeDomains))
	defFwd := toPyList(strSliceFromDict(defaults, ConfForwardEvents))

	tokenKey := schema.Default(ConfToken, "")
	if requireToken {
		tokenKey = schema.RequiredDefault(ConfToken, "")
	}

	listSel := form.Sel("text", pyval.DictOf("multiple", true))
	s := form.New(
		form.F(schema.RequiredDefault(ConfURL, defURL), form.Str),
		form.Field{
			Key:    tokenKey,
			Value:  form.Sel("text", pyval.DictOf("type", "password")),
			Secret: true,
		},
		form.F(schema.Default(ConfVerifySSL, defVerify), form.Boolean),
		form.F(schema.Default(ConfIncludeDomains, defInc), listSel),
		form.F(schema.Default(ConfExcludeDomains, defExc), listSel),
		form.F(schema.Default(ConfForwardEvents, defFwd), listSel),
	)

	errs := pyval.NewDict()
	if errCode != "" {
		_ = errs.Set("base", errCode)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID: stepID,
		Schema: s,
		Errors: errs,
	})
}

func (s *Sidecar) validateConnection(rawURL, token string, verifySSL bool) string {
	if _, _, err := client.NormalizeURLs(rawURL); err != nil {
		return "invalid_url"
	}
	c, err := s.newClient(rawURL, token, client.Options{
		VerifySSL:      &verifySSL,
		Logger:         s.log,
		ConnectTimeout: flowValidateTimeout,
	})
	if err != nil {
		if errors.Is(err, client.ErrAuthFailed) {
			return "invalid_auth"
		}
		return "cannot_connect"
	}
	ctx, cancel := context.WithTimeout(context.Background(), flowValidateTimeout)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		if errors.Is(err, client.ErrAuthFailed) {
			return "invalid_auth"
		}
		return "cannot_connect"
	}
	_ = c.Disconnect()
	return ""
}

func buildEntryData(url, token string, verifySSL bool, inc, exc, fwd []string) *pyval.Dict {
	d := pyval.NewDict()
	_ = d.Set(ConfURL, url)
	_ = d.Set(ConfToken, token)
	_ = d.Set(ConfVerifySSL, verifySSL)
	_ = d.Set(ConfIncludeDomains, toPyList(inc))
	_ = d.Set(ConfExcludeDomains, toPyList(exc))
	_ = d.Set(ConfForwardEvents, toPyList(fwd))
	return d
}

func toPyList(ss []string) *pyval.List {
	l := pyval.NewList()
	for _, s := range ss {
		l.Items = append(l.Items, s)
	}
	return l
}

func strFromDict(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func boolFromDict(d *pyval.Dict, key string, def bool) bool {
	if d == nil {
		return def
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

func strSliceFromDict(d *pyval.Dict, key string) []string {
	if d == nil {
		return nil
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, item := range l.Items {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}
