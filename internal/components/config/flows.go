package config

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// subentryHandler is All(Coerce(tuple), (str, str)).
func subentryHandler(v any) (any, error) {
	l, ok := v.(*pyval.List)
	if !ok || len(l.Items) != 2 {
		return nil, schema.Errorf("expected a list")
	}
	var out [2]string
	for i, x := range l.Items {
		s, ok := x.(string)
		if !ok {
			return nil, &schema.Invalid{Msg: "expected str", Path: []any{i}}
		}
		out[i] = s
	}
	return out, nil
}

var (
	configFlowSchema = schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required("handler"), schema.Any(schema.Str, schema.IsList)),
		schema.F(schema.Optional("entry_id"), schema.String))
	optionsFlowSchema  = schema.NewDict(schema.AllowExtra, schema.F(schema.Required("handler"), schema.Str))
	subentryFlowSchema = schema.NewDict(schema.AllowExtra, schema.F(schema.Required("handler"), subentryHandler))
	flowInputSchema    = schema.NewDict(schema.AllowExtra)
)

// flowViews are FlowManagerIndexView and FlowManagerResourceView over a
// flow manager.
type flowViews struct {
	log *slog.Logger
	// init starts a flow from the validated body.
	init func(data *pyval.Dict) (*flow.Result, error)
	fm   *flow.Manager
	// perm is the require_admin permission.
	perm string
	// kind and proxy enable forwarding unknown handlers/flows to a sidecar.
	kind        string
	proxy       SidecarProxy
	shouldProxy func(data *pyval.Dict) (forward bool, body *pyval.Dict)
}

func writeProxyHTTPResponse(w http.ResponseWriter, r *http.Request, status int, body []byte) error {
	if status <= 0 {
		status = http.StatusOK
	}
	if json.Valid(body) {
		return httpapi.WriteBody(w, r, status, "application/json", body)
	}
	return httpapi.JSONMessage(w, r, status, string(body), "")
}

type proxyRESTError interface {
	error
	HTTPStatus() (status int, body []byte)
}

func writeProxyRESTError(w http.ResponseWriter, r *http.Request, err error) error {
	if re, ok := errors.AsType[proxyRESTError](err); ok {
		status, body := re.HTTPStatus()
		return writeProxyHTTPResponse(w, r, status, body)
	}
	return err
}

func requireAdmin(r *http.Request, perm string) error {
	if u, _ := httpapi.Info(r).User.(*auth.User); u == nil || !u.IsAdmin() {
		return &core.Unauthorized{PermCategory: auth.CatConfigEntries, Permission: perm}
	}
	return nil
}

func (v *flowViews) post(s *schema.Dict) httpapi.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if err := requireAdmin(r, v.perm); err != nil {
			return err
		}
		data, err := httpapi.ReadJSON(w, r, v.log, s, false)
		if data == nil {
			return err
		}
		if v.proxy != nil && v.shouldProxy != nil {
			if ok, body := v.shouldProxy(data); ok {
				status, raw, err := v.proxy.InitFlow(r.Context(), v.kind, body)
				if err != nil {
					return writeProxyRESTError(w, r, err)
				}
				return writeProxyHTTPResponse(w, r, status, raw)
			}
		}
		res, err := v.init(data)
		if _, ok := errors.AsType[*flow.UnknownHandler](err); ok {
			return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid handler specified", "")
		}
		if us, ok := errors.AsType[*flow.UnknownStep](err); ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, us.Msg, "")
		}
		if err != nil {
			return err
		}
		return httpapi.JSON(w, r, http.StatusOK, res.JSON())
	}
}

func (v *flowViews) resource() map[string]httpapi.HandlerFunc {
	unknown := func(w http.ResponseWriter, r *http.Request) error {
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid flow specified", "")
	}
	reply := func(w http.ResponseWriter, r *http.Request, res *flow.Result, err error) error {
		if _, ok := errors.AsType[*flow.UnknownFlow](err); ok {
			return unknown(w, r)
		}
		if inv, ok := errors.AsType[*flow.InvalidData](err); ok {
			return httpapi.JSON(w, r, http.StatusBadRequest, pyval.DictOf("errors", inv.SchemaErrors))
		}
		if err != nil {
			return err
		}
		return httpapi.JSON(w, r, http.StatusOK, res.JSON())
	}
	tryProxy := func(w http.ResponseWriter, r *http.Request, flowID, method string, data *pyval.Dict) (bool, error) {
		if v.proxy == nil {
			return false, nil
		}
		if _, err := v.fm.Get(flowID); err == nil {
			return false, nil
		}
		if !v.proxy.HasFlow(flowID) && v.kind != "flow" && v.kind != "options" && v.kind != "subentries" {
			return false, nil
		}
		status, raw, err := v.proxy.StepFlow(r.Context(), v.kind, flowID, method, data)
		if err != nil {
			if re, ok := errors.AsType[proxyRESTError](err); ok {
				st, body := re.HTTPStatus()
				if st == http.StatusNotFound && !v.proxy.HasFlow(flowID) {
					return false, nil
				}
				return true, writeProxyHTTPResponse(w, r, st, body)
			}
			return true, err
		}
		if status == http.StatusNotFound && !v.proxy.HasFlow(flowID) {
			return false, nil
		}
		return true, writeProxyHTTPResponse(w, r, status, raw)
	}
	return map[string]httpapi.HandlerFunc{
		"GET": func(w http.ResponseWriter, r *http.Request) error {
			if err := requireAdmin(r, v.perm); err != nil {
				return err
			}
			flowID := r.PathValue("flow_id")
			if handled, err := tryProxy(w, r, flowID, http.MethodGet, nil); handled {
				return err
			}
			res, err := v.fm.Configure(flowID, nil)
			return reply(w, r, res, err)
		},
		"POST": func(w http.ResponseWriter, r *http.Request) error {
			if err := requireAdmin(r, v.perm); err != nil {
				return err
			}
			data, err := httpapi.ReadJSON(w, r, v.log, flowInputSchema, true)
			if data == nil {
				return err
			}
			flowID := r.PathValue("flow_id")
			if handled, err := tryProxy(w, r, flowID, http.MethodPost, data); handled {
				return err
			}
			res, err := v.fm.Configure(flowID, data)
			return reply(w, r, res, err)
		},
		"DELETE": func(w http.ResponseWriter, r *http.Request) error {
			if err := requireAdmin(r, v.perm); err != nil {
				return err
			}
			flowID := r.PathValue("flow_id")
			if handled, err := tryProxy(w, r, flowID, http.MethodDelete, nil); handled {
				return err
			}
			if err := v.fm.Abort(flowID); err != nil {
				return unknown(w, r)
			}
			return httpapi.JSONMessage(w, r, http.StatusOK, "Flow aborted", "")
		},
	}
}

// userSources are the flows config_entries/flow/progress leaves out.
func userStarted(i flow.Info) bool {
	s := i.Source()
	return s == configentries.SourceUser || s == configentries.SourceReconfigure
}

// registerFlows registers the flow views and commands of
// components/config/config_entries.py.
func registerFlows(ws *wsapi.API, srv *httpapi.Server, ce *configentries.Manager, proxy SidecarProxy) error {
	ws.Register(&wsapi.Command{Type: "config_entries/flow/progress", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		out := pyval.NewList()
		for _, i := range ce.Flows().Progress(false) {
			if !userStarted(i) {
				out.Items = append(out.Items, i.Py())
			}
		}
		if proxy != nil {
			for _, pf := range proxy.ProgressFlows(context.Background()) {
				out.Items = append(out.Items, pf)
			}
		}
		c.SendResult(m.ID, out)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/flow/subscribe", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		var (
			mu      sync.Mutex
			ready   bool
			pending []*pyval.List
		)
		emit := func(ev *pyval.List) {
			mu.Lock()
			if !ready {
				pending = append(pending, ev)
				mu.Unlock()
				return
			}
			mu.Unlock()
			c.SendEvent(m.ID, ev)
		}
		unsubNative := ce.SubscribeFlows(func(change, flowID string) {
			ev := pyval.DictOf("type", change, "flow_id", flowID)
			if change == "added" {
				i, err := ce.Flows().Get(flowID)
				if err != nil {
					return
				}
				_ = ev.Set("flow", i.Py())
			}
			emit(pyval.NewList(ev))
		})
		var unsubProxy func()
		if proxy != nil {
			unsubProxy = proxy.SubscribeFlows(func(change, flowID string, flow *pyval.Dict) {
				ev := pyval.DictOf("type", change, "flow_id", flowID)
				if change == "added" && flow != nil {
					_ = ev.Set("flow", flow)
				}
				emit(pyval.NewList(ev))
			})
		}
		c.Subscribe(m.ID, func() {
			unsubNative()
			if unsubProxy != nil {
				unsubProxy()
			}
		})
		events := pyval.NewList()
		for _, i := range ce.Flows().Progress(false) {
			if !userStarted(i) {
				events.Items = append(events.Items, pyval.DictOf("type", nil, "flow_id", i.FlowID, "flow", i.Py()))
			}
		}
		if proxy != nil {
			for _, pf := range proxy.ProgressFlows(context.Background()) {
				fid, _ := pf.GetStr("flow_id")
				events.Items = append(events.Items, pyval.DictOf("type", nil, "flow_id", fid, "flow", pf))
			}
		}
		c.SendEvent(m.ID, events)
		c.SendResult(m.ID, nil)
		for {
			mu.Lock()
			if len(pending) == 0 {
				ready = true
				mu.Unlock()
				break
			}
			queued := pending
			pending = nil
			mu.Unlock()
			for _, ev := range queued {
				c.SendEvent(m.ID, ev)
			}
		}
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/ignore_flow", Admin: true, Async: true, Fields: []schema.Field{
		schema.F(schema.Required("flow_id"), schema.Str), schema.F(schema.Required("title"), schema.Str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		flowID := m.Str("flow_id")
		var found *flow.Info
		for _, i := range ce.Flows().Progress(false) {
			if i.FlowID == flowID {
				found = &i
				break
			}
		}
		if found == nil {
			if proxy != nil && proxy.HasFlow(flowID) {
				if err := proxy.IgnoreFlow(context.Background(), flowID, m.Str("title")); err != nil {
					return sendProxyWSError(c, m, err)
				}
				c.SendResult(m.ID, nil)
				return nil
			}
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
			return nil
		}
		uid, ok := found.Context.GetStr("unique_id")
		if !ok {
			c.SendError(m.ID, "no_unique_id", "Specified flow has no unique ID.")
			return nil
		}
		ctx := pyval.DictOf("source", configentries.SourceIgnore)
		if dk, ok := found.Context.GetStr("discovery_key"); ok {
			_ = ctx.Set("discovery_key", dk)
		}
		if _, err := ce.InitFlow(found.Handler.(string), ctx, pyval.DictOf("unique_id", uid, "title", m.Str("title"))); err != nil {
			return err
		}
		c.SendResult(m.ID, nil)
		return nil
	}})
	if srv == nil {
		return nil
	}
	log := slog.Default()
	config := &flowViews{
		log:   log,
		fm:    ce.Flows(),
		perm:  "add",
		kind:  "flow",
		proxy: proxy,
		shouldProxy: func(data *pyval.Dict) (bool, *pyval.Dict) {
			if id, _ := data.GetStr("entry_id"); pyval.Truthy(id) {
				idStr, _ := id.(string)
				if ce.Entry(idStr) == nil && proxy.HasEntry(idStr) {
					return true, data
				}
				return false, nil
			}
			h, _ := data.GetStr("handler")
			domain, ok := h.(string)
			if !ok {
				return false, nil
			}
			if slices.Contains(ce.FlowDomains(), domain) {
				return false, nil
			}
			return proxy.CanProxyFlowDomain(domain), data
		},
		init: func(data *pyval.Dict) (*flow.Result, error) {
			ctx := pyval.DictOf("source", configentries.SourceUser)
			if id, _ := data.GetStr("entry_id"); pyval.Truthy(id) {
				_ = ctx.Set("source", configentries.SourceReconfigure)
				_ = ctx.Set("entry_id", id)
			}
			h, _ := data.GetStr("handler")
			domain, ok := h.(string)
			if !ok {
				return nil, errors.New("unhashable type: 'list'")
			}
			res, err := ce.InitFlow(domain, ctx, nil)
			if err != nil {
				return nil, err
			}
			return res, nil
		},
	}
	options := &flowViews{
		log:   log,
		fm:    ce.OptionsFlows(),
		perm:  auth.PolicyEdit,
		kind:  "options",
		proxy: proxy,
		shouldProxy: func(data *pyval.Dict) (bool, *pyval.Dict) {
			h, _ := data.GetStr("handler")
			entryID, _ := h.(string)
			if ce.Entry(entryID) == nil && proxy.HasEntry(entryID) {
				return true, data
			}
			return false, nil
		},
		init: func(data *pyval.Dict) (*flow.Result, error) {
			h, _ := data.GetStr("handler")
			return ce.OptionsFlows().Init(h, pyval.NewDict(), nil)
		},
	}
	subentries := &flowViews{
		log:   log,
		fm:    ce.SubentryFlows(),
		perm:  auth.PolicyEdit,
		kind:  "subentries",
		proxy: proxy,
		shouldProxy: func(data *pyval.Dict) (bool, *pyval.Dict) {
			h, _ := data.GetStr("handler")
			pair, ok := h.([2]string)
			if !ok {
				return false, nil
			}
			if ce.Entry(pair[0]) == nil && proxy.HasEntry(pair[0]) {
				body := data.Copy()
				_ = body.Set("handler", pyval.NewList(pair[0], pair[1]))
				return true, body
			}
			return false, nil
		},
		init: func(data *pyval.Dict) (*flow.Result, error) {
			ctx := pyval.DictOf("source", configentries.SourceUser)
			if id, _ := data.GetStr("subentry_id"); pyval.Truthy(id) {
				_ = ctx.Set("source", configentries.SourceReconfigure)
				_ = ctx.Set("subentry_id", id)
			}
			h, _ := data.GetStr("handler")
			return ce.SubentryFlows().Init(h, ctx, nil)
		},
	}
	notAllowed := func(http.ResponseWriter, *http.Request) error {
		return &httpapi.StatusError{Code: http.StatusMethodNotAllowed, Headers: http.Header{"Allow": {"POST"}}}
	}
	for _, v := range []*httpapi.View{
		{URL: "/api/config/config_entries/flow", Name: "api:config:config_entries:flow",
			Methods: map[string]httpapi.HandlerFunc{"GET": notAllowed, "POST": config.post(configFlowSchema)}},
		{URL: "/api/config/config_entries/flow/{flow_id}", Name: "api:config:config_entries:flow:resource",
			Methods: config.resource()},
		{URL: "/api/config/config_entries/flow_handlers", Name: "api:config:config_entries:flow_handlers",
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				q := r.URL.Query()
				typ := ""
				if q.Has("type") {
					if typ = q.Get("type"); typ != "helper" && typ != "integration" {
						return errors.New("KeyError: " + pyval.Repr(typ))
					}
				}
				return httpapi.JSON(w, r, http.StatusOK, flowHandlers(r.Context(), ce, proxy, typ))
			}}},
		{URL: "/api/config/config_entries/options/flow", Name: "api:config:config_entries:option:flow",
			Methods: map[string]httpapi.HandlerFunc{"POST": options.post(optionsFlowSchema)}},
		{URL: "/api/config/config_entries/options/flow/{flow_id}", Name: "api:config:config_entries:options:flow:resource",
			Methods: options.resource()},
		{URL: "/api/config/config_entries/subentries/flow", Name: "api:config:config_entries:subentries:flow",
			Methods: map[string]httpapi.HandlerFunc{"POST": subentries.post(subentryFlowSchema)}},
		{URL: "/api/config/config_entries/subentries/flow/{flow_id}", Name: "api:config:config_entries:subentries:flow:resource",
			Methods: subentries.resource()},
	} {
		if err := srv.RegisterView(v); err != nil {
			return err
		}
	}
	return nil
}

// flowHandlers is async_get_config_flows: the domains with a config flow,
// helpers or integrations (both when typ is "").
//
// shortcut: only the domains hago has flows for plus active sidecar handlers,
// sorted (HA lists every integration with config_flow in its manifest, in set order).
func flowHandlers(ctx context.Context, ce *configentries.Manager, proxy SidecarProxy, typ string) *pyval.List {
	seen := make(map[string]bool)
	var domains []string
	for _, d := range ce.FlowDomains() {
		t, _ := metadata.IntegrationType(d)
		if typ == "" || (typ == "helper") == (t == "helper") {
			if !seen[d] {
				seen[d] = true
				domains = append(domains, d)
			}
		}
	}
	if proxy != nil {
		for _, d := range proxy.FlowDomains(ctx, typ) {
			if !seen[d] {
				seen[d] = true
				domains = append(domains, d)
			}
		}
	}
	slices.Sort(domains)
	out := pyval.NewList()
	for _, d := range domains {
		out.Items = append(out.Items, d)
	}
	return out
}
