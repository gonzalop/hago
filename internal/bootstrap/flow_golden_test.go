package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/components/group"
	"github.com/gonzalop/hago/internal/components/mqtt"
	templatecomp "github.com/gonzalop/hago/internal/components/template"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// The golden and golden_single integrations of tools/golden/flow_cases.py.

var (
	goldenUserSchema = form.New(form.F(schema.Required("host"), form.Str),
		form.F(schema.Default("port", int64(1883)), form.PositiveInt))
	goldenOptionsSchema = form.New(form.F(schema.Optional("opt"), form.Int))
	goldenThingSchema   = form.New(form.F(schema.Required("name"), form.Str))
)

type goldenFlow struct {
	cf      *configentries.ConfigFlow
	release chan struct{}
	task    *flow.Task
	host    string
}

func (g *goldenFlow) ClassName() string { return "GoldenFlow" }

func (g *goldenFlow) Step(id string) flow.StepFunc {
	return map[string]flow.StepFunc{
		"user": g.user, "confirm": g.confirm, "menu": g.menu, "finish": g.finish, "ext": g.ext,
		"progress": g.progress, "reauth": g.reauth, "reauth_confirm": g.reauthConfirm, "reconfigure": g.reconfigure,
	}[id]
}

func (g *goldenFlow) user(in *pyval.Dict) (*flow.Result, error) {
	var errs *pyval.Dict
	if in != nil {
		h, _ := in.GetStr("host")
		host := h.(string)
		switch {
		case host == "bad":
			errs = pyval.DictOf("base", "cannot_connect")
		case host == "menu":
			return g.menu(nil)
		case host == "ext":
			return g.ext(nil)
		case host == "progress":
			return g.progress(nil)
		default:
			if _, err := g.cf.SetUniqueID(&host, true); err != nil {
				return nil, err
			}
			if err := g.cf.AbortIfUniqueIDConfigured(nil, true); err != nil {
				return nil, err
			}
			if strings.HasPrefix(host, "confirm:") {
				g.host = host
				return g.confirm(nil)
			}
			return g.cf.CreateEntry(configentries.ConfigEntryOpts{Title: host, Data: in, Options: pyval.DictOf("opt", int64(1))})
		}
	}
	return g.cf.ShowForm(flow.FormOpts{StepID: "user", Schema: goldenUserSchema, Errors: errs,
		Placeholders: pyval.DictOf("docs", "https://example.com")}), nil
}

func (g *goldenFlow) confirm(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return g.cf.ShowForm(flow.FormOpts{StepID: "confirm", LastStep: new(true)}), nil
	}
	return g.cf.CreateEntry(configentries.ConfigEntryOpts{Title: g.host, Data: pyval.DictOf("host", g.host)})
}

func (g *goldenFlow) menu(*pyval.Dict) (*flow.Result, error) {
	return g.cf.ShowMenu(flow.MenuOpts{StepID: "menu", Options: []string{"finish", "user"}}), nil
}

func (g *goldenFlow) finish(*pyval.Dict) (*flow.Result, error) {
	return g.cf.CreateEntry(configentries.ConfigEntryOpts{Title: "Finished", Data: pyval.NewDict(), Description: new("done")})
}

func (g *goldenFlow) ext(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return g.cf.ExternalStep("ext", "https://example.com/auth", nil), nil
	}
	return g.cf.ExternalStepDone("finish"), nil
}

func (g *goldenFlow) progress(*pyval.Dict) (*flow.Result, error) {
	if g.task == nil {
		release := g.release
		g.task = g.cf.Go(func(ctx context.Context) error {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		})
		g.cf.UpdateProgress(0.5)
	}
	if !g.task.Done() {
		return g.cf.ShowProgress("progress", "wait", nil, g.task), nil
	}
	return g.cf.ShowProgressDone("finish"), nil
}

func (g *goldenFlow) reauth(*pyval.Dict) (*flow.Result, error) { return g.reauthConfirm(nil) }

func (g *goldenFlow) reauthConfirm(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return g.cf.ShowForm(flow.FormOpts{StepID: "reauth_confirm", Schema: form.New(form.F(schema.Required("password"), form.Str))}), nil
	}
	e, err := g.cf.ReauthEntry()
	if err != nil {
		return nil, err
	}
	return g.cf.UpdateReloadAndAbort(e, configentries.EntryChanges{DataUpdates: in}, true)
}

func (g *goldenFlow) reconfigure(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return g.cf.ShowForm(flow.FormOpts{StepID: "reconfigure", Schema: form.New(form.F(schema.Required("host"), form.Str))}), nil
	}
	h, _ := in.GetStr("host")
	host := h.(string)
	if _, err := g.cf.SetUniqueID(&host, true); err != nil {
		return nil, err
	}
	if err := g.cf.AbortIfUniqueIDMismatch(""); err != nil {
		return nil, err
	}
	e, err := g.cf.ReconfigureEntry()
	if err != nil {
		return nil, err
	}
	return g.cf.UpdateReloadAndAbort(e, configentries.EntryChanges{DataUpdates: in}, true)
}

func goldenOptions(of *configentries.OptionsFlow) flow.Handler {
	of.AutomaticReload = true
	return flow.Steps{"init": func(in *pyval.Dict) (*flow.Result, error) {
		if in == nil {
			e, err := of.Entry()
			if err != nil {
				return nil, err
			}
			return of.ShowForm(flow.FormOpts{StepID: "init", Schema: goldenOptionsSchema.WithSuggested(e.Options())}), nil
		}
		return of.CreateEntry(flow.EntryOpts{Data: in}), nil
	}}
}

func goldenThing(sf *configentries.SubentryFlow) flow.Handler {
	return flow.Steps{
		"user": func(in *pyval.Dict) (*flow.Result, error) {
			if in == nil {
				return sf.ShowForm(flow.FormOpts{StepID: "user", Schema: goldenThingSchema}), nil
			}
			n, _ := in.GetStr("name")
			name := n.(string)
			return sf.CreateEntry(name, in, &name)
		},
		"reconfigure": func(in *pyval.Dict) (*flow.Result, error) {
			s, err := sf.ReconfigureSubentry()
			if err != nil {
				return nil, err
			}
			if in == nil {
				return sf.ShowForm(flow.FormOpts{StepID: "reconfigure", Schema: goldenThingSchema.WithSuggested(s.Data)}), nil
			}
			e, err := sf.Entry()
			if err != nil {
				return nil, err
			}
			n, _ := in.GetStr("name")
			return sf.UpdateAndAbort(e, s, configentries.SubentryChanges{Title: new(n.(string)), Data: in})
		},
	}
}

func goldenSetup(_ context.Context, e *configentries.Entry) error {
	if h, _ := e.Data().GetStr("host"); h == "auth" {
		if _, has := e.Data().GetStr("password"); !has {
			return &core.ConfigEntryAuthFailed{Msg: "bad credentials"}
		}
	}
	return nil
}

func registerGoldenFlows(ce *configentries.Manager, release chan struct{}) {
	ce.Register(&configentries.Integration{Domain: "golden", Setup: goldenSetup,
		Unload: func(context.Context, *configentries.Entry) error { return nil },
		Flow: &configentries.Flow{Version: 1, MinorVersion: 2,
			New:           func(cf *configentries.ConfigFlow) flow.Handler { return &goldenFlow{cf: cf, release: release} },
			Options:       goldenOptions,
			SubentryTypes: []configentries.SubentryType{{Type: "thing", New: goldenThing}}}})
	ce.Register(&configentries.Integration{Domain: "golden_single", Setup: goldenSetup, SingleConfigEntry: true,
		Flow: &configentries.Flow{Version: 1, New: func(cf *configentries.ConfigFlow) flow.Handler {
			return flow.Steps{"user": func(*pyval.Dict) (*flow.Result, error) {
				return cf.CreateEntry(configentries.ConfigEntryOpts{Title: "Single", Data: pyval.NewDict()})
			}}
		}}})
}

var (
	flowIDRe   = regexp.MustCompile(`[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}`)
	flowDropTS = map[string]bool{"created_at": true, "modified_at": true}
)

// flowNormalize is flow_cases.normalize.
func flowNormalize(v any, ids map[string]string) any {
	switch x := v.(type) {
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			if s, ok := k.(string); ok && flowDropTS[s] {
				continue
			}
			nk := flowNormalize(k, ids)
			_ = out.Set(nk, flowNormalize(val, ids))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, flowNormalize(it, ids))
		}
		return out
	case string:
		return flowIDRe.ReplaceAllStringFunc(x, func(id string) string {
			if p, ok := ids[id]; ok {
				return p
			}
			p := "{id" + strconv.Itoa(len(ids)+1) + "}"
			ids[id] = p
			return p
		})
	}
	return v
}

// flowSession is one scenario's instance and connections.
type flowSession struct {
	t       *testing.T
	in      *Instance
	base    string
	token   string
	ws      *websocket.Conn
	wsID    int64 // the ids the websocket really uses
	haID    int64 // the ids HA's recording numbered commands with
	last    string
	release chan struct{}
	sub     *pyval.List
	// The group scenarios' websocket messages after a command's result,
	// with HA's ids (wsIDs maps the real ones), and call_service events.
	wsev    *pyval.List
	wsIDs   map[int64]int64
	prevWS  int64
	callsMu sync.Mutex
	calls   *pyval.List
	// uploads are the file_upload ids, for @upload:N.
	uploads []string
}

// helperDomain is flow_cases.HELPERS.
func helperDomain(d string) bool { return d == group.Domain || d == templatecomp.Domain }

func (s *flowSession) goldenEntries() []*configentries.Entry {
	var out []*configentries.Entry
	for _, e := range s.in.ConfigEntries.Entries("", true, true) {
		if strings.HasPrefix(e.Domain, "golden") || helperDomain(e.Domain) || e.Domain == mqtt.Domain {
			out = append(out, e)
		}
	}
	return out
}

// resolve is flow_cases.resolve.
func (s *flowSession) resolve(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, s.resolve(val))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, s.resolve(it))
		}
		return out
	case string:
		parts := strings.Split(x, "/")
		for i, p := range parts {
			switch {
			case p == "@last":
				parts[i] = s.last
			case strings.HasPrefix(p, "@progress:"):
				n, _ := strconv.Atoi(strings.TrimPrefix(p, "@progress:"))
				parts[i] = s.in.ConfigEntries.Flows().Progress(false)[n].FlowID
			case strings.HasPrefix(p, "@entry:"):
				n, _ := strconv.Atoi(strings.TrimPrefix(p, "@entry:"))
				parts[i] = s.goldenEntries()[n].EntryID
			case strings.HasPrefix(p, "@subentry:"):
				f := strings.Split(p, ":")
				n, _ := strconv.Atoi(f[1])
				m, _ := strconv.Atoi(f[2])
				parts[i] = s.goldenEntries()[n].Subentries()[m].ID
			case strings.HasPrefix(p, "@upload:"):
				n, _ := strconv.Atoi(strings.TrimPrefix(p, "@upload:"))
				parts[i] = s.uploads[n]
			}
		}
		return strings.Join(parts, "/")
	}
	return v
}

func (s *flowSession) rest(method, path string, body any) *pyval.Dict {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := pyval.Orjson(body)
		if err != nil {
			s.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.base+"/api/config/config_entries/"+path, rd)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var reply any = string(b)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if reply, err = pyval.FromJSON(b); err != nil {
			s.t.Fatal(err)
		}
	}
	if d, ok := reply.(*pyval.Dict); ok {
		if id, ok := d.GetStr("flow_id"); ok {
			s.last = id.(string)
		}
	}
	return pyval.DictOf("status", int64(resp.StatusCode), "body", reply)
}

// upload posts a testdata/golden/flow/mqtt file to /api/file_upload.
func (s *flowSession) upload(name string) *pyval.Dict {
	s.t.Helper()
	content, err := os.ReadFile("../../testdata/golden/flow/mqtt/" + name)
	if err != nil {
		s.t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", name)
	_, _ = fw.Write(content)
	_ = mw.Close()
	req, _ := http.NewRequest("POST", s.base+"/api/file_upload", &body)
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	reply, err := pyval.FromJSON(b)
	if err != nil {
		s.t.Fatalf("%v: %s", err, b)
	}
	if id, ok := reply.(*pyval.Dict).GetStr("file_id"); ok {
		s.uploads = append(s.uploads, id.(string))
	}
	return pyval.DictOf("status", int64(resp.StatusCode), "body", reply)
}

func (s *flowSession) send(m *pyval.Dict) {
	s.t.Helper()
	b, _ := pyval.Orjson(m)
	if err := s.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		s.t.Fatal(err)
	}
}

// drain reads frames up to the pong of a ping: subscription events go to
// s.sub, the rest is returned with HA's ids.
func (s *flowSession) drain() *pyval.List {
	s.t.Helper()
	s.wsID++
	ping := s.wsID
	s.send(pyval.DictOf("id", ping, "type", "ping"))
	out := pyval.NewList()
	for {
		frame, _, ok := recvFrame(s.ws, 5*time.Second)
		if !ok {
			s.t.Fatal("no websocket frame")
		}
		v, err := pyval.FromJSON([]byte(frame))
		if err != nil {
			s.t.Fatal(err)
		}
		m := v.(*pyval.Dict)
		id, _ := m.GetStr("id")
		switch id {
		case int64(ping):
			return out
		case int64(1):
			s.sub.Items = append(s.sub.Items, m)
		default:
			s.haIDOf(m)
			s.wsev.Items = append(s.wsev.Items, m)
			out.Items = append(out.Items, m)
		}
	}
}

// haIDOf gives a frame the id HA's recording numbered its command with.
func (s *flowSession) haIDOf(m *pyval.Dict) {
	id, _ := m.GetStr("id")
	n, _ := id.(int64)
	if ha, ok := s.wsIDs[n]; ok {
		_ = m.Set("id", ha)
	} else {
		_ = m.Set("id", s.haID)
	}
}

// reply reads frames up to the result of command id, subscription
// events going to s.sub; the result has HA's id.
func (s *flowSession) reply(id int64) *pyval.List {
	s.t.Helper()
	out := pyval.NewList()
	for {
		frame, _, ok := recvFrame(s.ws, 5*time.Second)
		if !ok {
			s.t.Fatal("no websocket frame")
		}
		v, err := pyval.FromJSON([]byte(frame))
		if err != nil {
			s.t.Fatal(err)
		}
		m := v.(*pyval.Dict)
		got, _ := m.GetStr("id")
		if got == int64(1) {
			s.sub.Items = append(s.sub.Items, m)
			continue
		}
		s.haIDOf(m)
		out.Items = append(out.Items, m)
		if got == id {
			return out
		}
	}
}

func (s *flowSession) step(step *pyval.Dict) any {
	op, _ := step.GetStr("op")
	str := func(k string) string { v, _ := step.GetStr(k); return s.resolve(v).(string) }
	ce := s.in.ConfigEntries
	switch op {
	case "post", "get", "delete":
		body, _ := step.GetStr("body")
		return s.rest(strings.ToUpper(op.(string)), str("path"), s.resolve(body))
	case "ws":
		msg, _ := step.GetStr("msg")
		m := s.resolve(msg).(*pyval.Dict)
		s.wsID++
		s.haID++
		s.wsIDs[s.wsID] = s.haID
		if sub, _ := m.GetStr("subscription"); sub == "@prevws" {
			_ = m.Set("subscription", s.prevWS)
		}
		s.prevWS = s.wsID
		out := pyval.DictOf("id", s.wsID)
		for i := range m.Len() {
			k, v := m.At(i)
			_ = out.Set(k, v)
		}
		s.send(out)
		return s.reply(s.wsID)
	case "register":
		domain, objectID, _ := strings.Cut(str("entity_id"), ".")
		if _, err := s.in.Registries.Entities.GetOrCreate(domain, "golden", objectID,
			registry.EntityCreate{SuggestedObjectID: registry.Set(&objectID)}); err != nil {
			s.t.Fatal(err)
		}
		return nil
	case "state":
		attrs, _ := step.GetStr("attributes")
		a, _ := attrs.(*pyval.Dict)
		st, _ := step.GetStr("state")
		if err := s.in.Hass.States.Set(str("entity_id"), st.(string), a, core.SetOptions{}); err != nil {
			s.t.Fatal(err)
		}
		return nil
	case "service":
		data, _ := step.GetStr("data")
		domain, _ := step.GetStr("domain")
		service, _ := step.GetStr("service")
		if _, err := s.in.Hass.Services.Call(context.Background(), domain.(string), service.(string), data.(*pyval.Dict),
			core.CallOptions{Blocking: true}); err != nil {
			return err.Error()
		}
		return nil
	case "release":
		close(s.release)
		return nil
	case "upload":
		return s.upload(str("file"))
	case "reauth":
		ce.Entry(str("entry")).StartReauth(nil, nil)
		return nil
	case "update":
		data, _ := step.GetStr("data")
		ok, err := ce.Update(ce.Entry(str("entry")), configentries.Update{Data: data.(*pyval.Dict)})
		if err != nil {
			return err.Error()
		}
		return ok
	case "reload":
		ok, err := ce.Reload(context.Background(), str("entry"))
		if err != nil {
			return err.Error()
		}
		return ok
	case "remove":
		restart, err := ce.Remove(context.Background(), str("entry"))
		if err != nil {
			return err.Error()
		}
		return pyval.DictOf("require_restart", restart)
	}
	s.t.Fatalf("unknown op %v", op)
	return nil
}

var isoTS = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?\+00:00`)

// groupRecords are flow_cases.group_records.
func (s *flowSession) groupRecords(got *pyval.Dict) {
	var states []*pyval.List
	for _, st := range s.in.Hass.States.All("binary_sensor", "switch", "button", "light", "cover", "sensor", "number", "select") {
		states = append(states, pyval.NewList(st.EntityID, isoTS.ReplaceAllString(st.State, "{ts}"), st.Attributes))
	}
	slices.SortFunc(states, func(a, b *pyval.List) int { return strings.Compare(a.Items[0].(string), b.Items[0].(string)) })
	var reg []*pyval.List
	for _, e := range s.in.Registries.Entities.List() {
		if e.Platform != "golden" && !helperDomain(e.Platform) {
			continue
		}
		var hidden, entry any
		if e.HiddenBy != nil {
			hidden = *e.HiddenBy
		}
		if e.ConfigEntryID != nil {
			entry = *e.ConfigEntryID
		}
		reg = append(reg, pyval.NewList(e.EntityID, e.Platform, hidden, entry))
	}
	slices.SortFunc(reg, func(a, b *pyval.List) int { return strings.Compare(a.Items[0].(string), b.Items[0].(string)) })
	toList := func(ls []*pyval.List) *pyval.List {
		out := pyval.NewList()
		for _, l := range ls {
			out.Items = append(out.Items, l)
		}
		return out
	}
	_ = got.Set("states", toList(states))
	_ = got.Set("registry", toList(reg))
	s.callsMu.Lock()
	calls := s.calls
	s.calls = pyval.NewList()
	s.callsMu.Unlock()
	_ = got.Set("calls", calls)
	_ = got.Set("group_issues", s.groupIssues())
	_ = got.Set("wsev", s.wsev)
	s.wsev = pyval.NewList()
}

// groupMenuShortcut drops the types hago lacks from a group or template
// menu HA recorded (shortcut: hago's menus offer only the types it has).
func groupMenuShortcut(v any) {
	res, _ := v.(*pyval.Dict)
	if res == nil {
		return
	}
	body, _ := res.GetStr("body")
	b, _ := body.(*pyval.Dict)
	if b == nil {
		return
	}
	if typ, _ := b.GetStr("type"); typ != "menu" {
		return
	}
	types := map[any][]any{
		group.Domain:        {"binary_sensor", "button", "cover", "event", "fan", "light", "lock", "notify", "sensor", "switch", "valve"},
		templatecomp.Domain: {"binary_sensor", "button", "cover", "light", "number", "select", "sensor", "switch"},
	}
	h, _ := b.GetStr("handler")
	kept, ok := types[h]
	if !ok {
		return
	}
	keep := func(x any) bool {
		if l, ok := x.(*pyval.List); ok {
			x = l.Items[0]
		}
		return slices.Contains(kept, x)
	}
	opts, _ := b.GetStr("menu_options")
	ol := opts.(*pyval.List)
	ol.Items = slices.DeleteFunc(ol.Items, func(x any) bool { return !keep(x) })
	ds, _ := b.GetStr("data_schema")
	f, _ := ds.(*pyval.List).Items[0].(*pyval.Dict).GetStr("options")
	fl := f.(*pyval.List)
	fl.Items = slices.DeleteFunc(fl.Items, func(x any) bool { return !keep(x) })
}

// groupIssues are flow_cases.group_records' group issues.
func (s *flowSession) groupIssues() *pyval.List {
	var list []*pyval.List
	str := func(p *string) any {
		if p == nil {
			return nil
		}
		return *p
	}
	for _, i := range s.in.Registries.Issues.List() {
		if !helperDomain(i.Domain) {
			continue
		}
		var ph any
		if i.TranslationPlaceholders != nil {
			ph = i.TranslationPlaceholders
		}
		list = append(list, pyval.NewList(i.Domain, i.IssueID, str(i.TranslationKey), str(i.Severity),
			i.IsFixable != nil && *i.IsFixable, i.IsPersistent, ph, str(i.ConfigEntryID)))
	}
	slices.SortFunc(list, func(a, b *pyval.List) int { return strings.Compare(a.Items[1].(string), b.Items[1].(string)) })
	out := pyval.NewList()
	for _, l := range list {
		out.Items = append(out.Items, l)
	}
	return out
}

func (s *flowSession) issues() *pyval.List {
	var list []*pyval.List
	for _, i := range s.in.Registries.Issues.List() {
		if !strings.HasPrefix(i.IssueID, "config_entry_reauth") {
			continue
		}
		str := func(p *string) any {
			if p == nil {
				return nil
			}
			return *p
		}
		var fixable any
		if i.IsFixable != nil {
			fixable = *i.IsFixable
		}
		var data, ph any
		if i.Data != nil {
			data = i.Data
		}
		if i.TranslationPlaceholders != nil {
			ph = i.TranslationPlaceholders
		}
		list = append(list, pyval.NewList(i.IssueID, str(i.TranslationKey), str(i.IssueDomain), str(i.Severity), fixable, data, ph))
	}
	slices.SortFunc(list, func(a, b *pyval.List) int { return strings.Compare(a.Items[0].(string), b.Items[0].(string)) })
	out := pyval.NewList()
	for _, l := range list {
		out.Items = append(out.Items, l)
	}
	return out
}

// TestFlowGolden replays testdata/golden/flow/cases.json: config, options
// and subentry flows through the flow views and websocket commands.
func TestFlowGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/flow/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	scenarios := v.(*pyval.Dict)
	for i := range scenarios.Len() {
		name, recs := scenarios.At(i)
		t.Run(name.(string), func(t *testing.T) { replayFlowScenario(t, name.(string), recs.(*pyval.List)) })
	}
}

func replayFlowScenario(t *testing.T, name string, recs *pyval.List) {
	// flow_cases.fake_try_connection
	mqtt.TryConnectionHook = func(d *pyval.Dict) bool {
		b, _ := d.GetStr("broker")
		p, _ := d.GetStr("password")
		return b != "bad" && p != "wrong"
	}
	defer func() { mqtt.TryConnectionHook = nil }()
	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	release := make(chan struct{})
	registerGoldenFlows(in.ConfigEntries, release)
	in.ConfigEntries.Wait()
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	s := &flowSession{t: t, in: in, base: base, token: token, ws: ws, wsID: 1, haID: 1, release: release, sub: pyval.NewList(),
		wsev: pyval.NewList(), wsIDs: map[int64]int64{}, calls: pyval.NewList()}
	removeCalls, err := in.Hass.Bus.Listen(core.EventCallService, func(e *core.Event) {
		get := func(k string) any { v, _ := e.Data.GetStr(k); return v }
		s.callsMu.Lock()
		s.calls.Items = append(s.calls.Items, pyval.NewList(get("domain"), get("service"), get("service_data")))
		s.callsMu.Unlock()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer removeCalls()
	recvFrame(ws, 5*time.Second) // auth_required
	b, _ := json.Marshal(map[string]any{"type": "auth", "access_token": token})
	_ = ws.Write(context.Background(), websocket.MessageText, b)
	recvFrame(ws, 5*time.Second) // auth_ok
	var evMu sync.Mutex
	var events []*pyval.List
	progressedCh := make(chan struct{}, 8)
	for _, typ := range []string{flow.EventProgressed, flow.EventProgressUpdate} {
		remove, err := in.Hass.Bus.Listen(typ, func(e *core.Event) {
			evMu.Lock()
			events = append(events, pyval.NewList(e.Type, e.Data))
			evMu.Unlock()
			if e.Type == flow.EventProgressed {
				select {
				case progressedCh <- struct{}{}:
				default:
				}
			}
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer remove()
	}
	s.send(pyval.DictOf("id", int64(1), "type", "config_entries/flow/subscribe"))
	s.drain()
	ids := map[string]string{}
	for n, r := range recs.Items {
		want := r.(*pyval.Dict)
		stepV, _ := want.GetStr("step")
		step := stepV.(*pyval.Dict)
		got := pyval.NewDict()
		if op, _ := step.GetStr("op"); op != "subscribe" {
			result := s.step(step)
			if op == "release" {
				select {
				case <-progressedCh:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for EventProgressed after release")
				}
			}
			in.ConfigEntries.Wait()
			s.drain()
			if result != nil {
				_ = got.Set("result", result)
			}
			progress := pyval.NewList()
			for _, i := range in.ConfigEntries.Flows().Progress(false) {
				progress.Items = append(progress.Items, i.Py())
			}
			_ = got.Set("progress", progress)
			entries := pyval.NewList()
			for _, e := range s.goldenEntries() {
				entries.Items = append(entries.Items, e.JSON())
			}
			_ = got.Set("entries", entries)
			mq := pyval.NewList()
			for _, e := range s.goldenEntries() {
				if e.Domain == mqtt.Domain {
					mq.Items = append(mq.Items, pyval.NewList(e.Data(), e.Options()))
				}
			}
			_ = got.Set("mqtt_data", mq)
			_ = got.Set("issues", s.issues())
			evs := pyval.NewList()
			evMu.Lock()
			for _, e := range events {
				evs.Items = append(evs.Items, e)
			}
			events = nil
			evMu.Unlock()
			_ = got.Set("events", evs)
			if strings.HasPrefix(name, "group") || strings.HasPrefix(name, "template") {
				s.groupRecords(got)
			}
		}
		_ = got.Set("sub", s.sub)
		s.sub = pyval.NewList()
		norm := flowNormalize(got, ids).(*pyval.Dict)
		stepJSON, _ := pyval.Orjson(step)
		for i := range want.Len() {
			k, w := want.At(i)
			if k == "step" {
				continue
			}
			g, _ := norm.GetStr(k.(string))
			if k == "result" {
				groupMenuShortcut(w)
			}
			wb, _ := pyval.Orjson(w)
			gb, _ := pyval.Orjson(g)
			if !bytes.Equal(wb, gb) {
				t.Errorf("step %d %s: %v\n got: %s\nwant: %s", n, stepJSON, k, gb, wb)
			}
		}
	}
}
