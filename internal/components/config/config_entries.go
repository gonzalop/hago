package config

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// SidecarProxy exposes remote config entries, flows, and discovery flows
// hosted by active sidecar instances.
type SidecarProxy interface {
	FlowDomains(ctx context.Context, typ string) []string
	HasEntry(entryID string) bool
	HasFlow(flowID string) bool
	CanProxyFlowDomain(domain string) bool

	MatchingEntries(ctx context.Context, typeFilter []string, domain string) (*pyval.List, error)
	SubscribeEntries(ctx context.Context, typeFilter []string, fn func(change configentries.Change, entry *pyval.Dict)) func()
	GetEntry(ctx context.Context, entryID string) (*pyval.Dict, error)
	UpdateEntry(ctx context.Context, args *pyval.Dict) (*pyval.Dict, error)
	DisableEntry(ctx context.Context, entryID string, disabledBy any) (*pyval.Dict, error)
	RemoveEntry(ctx context.Context, entryID string) (*pyval.Dict, error)
	ReloadEntry(ctx context.Context, entryID string) (*pyval.Dict, error)

	ListSubentries(ctx context.Context, entryID string) (*pyval.List, error)
	UpdateSubentry(ctx context.Context, entryID, subentryID string, title *string) error
	RemoveSubentry(ctx context.Context, entryID, subentryID string) error

	ProgressFlows(ctx context.Context) []*pyval.Dict
	SubscribeFlows(fn func(change, flowID string, flow *pyval.Dict)) func()
	IgnoreFlow(ctx context.Context, flowID, title string) error

	InitFlow(ctx context.Context, kind string, data *pyval.Dict) (status int, body []byte, err error)
	StepFlow(ctx context.Context, kind, flowID, method string, data *pyval.Dict) (status int, body []byte, err error)
}

type proxyWSError interface {
	error
	HAError() (code, message string)
}

func sendProxyWSError(c *wsapi.Conn, m *wsapi.Msg, err error) error {
	if pe, ok := errors.AsType[proxyWSError](err); ok {
		code, msg := pe.HAError()
		c.SendError(m.ID, code, msg)
		return nil
	}
	return err
}

// registerConfigEntries registers the config entry commands and views of
// components/config/config_entries.py.
func registerConfigEntries(ws *wsapi.API, srv *httpapi.Server, ce *configentries.Manager, proxy SidecarProxy) error {
	if err := registerFlows(ws, srv, ce, proxy); err != nil {
		return err
	}
	typeFilter := schema.All(schema.EnsureList, schema.ListOf(schema.Str))
	entryID := schema.F(schema.Required("entry_id"), schema.Str)
	ws.Register(&wsapi.Command{Type: "config_entries/get", Async: true, Fields: []schema.Field{
		schema.F(schema.Optional("type_filter"), typeFilter), schema.F(schema.Optional("domain"), schema.Str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		out := combinedMatchingEntries(context.Background(), ce, proxy, pyval.Strings(m.Get("type_filter")), m.Str("domain"))
		c.SendResult(m.ID, out)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/subscribe", Async: true, Fields: []schema.Field{
		schema.F(schema.Optional("type_filter"), typeFilter),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		filter := pyval.Strings(m.Get("type_filter"))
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
		unsubNative := ce.Subscribe(func(change configentries.Change, e *configentries.Entry) {
			if len(filter) > 0 {
				t, _ := metadata.IntegrationType(e.Domain)
				if !slices.Contains(filter, t) {
					return
				}
			}
			emit(pyval.NewList(pyval.DictOf("type", string(change), "entry", e.JSON())))
		})
		var unsubProxy func()
		if proxy != nil {
			unsubProxy = proxy.SubscribeEntries(context.Background(), filter, func(change configentries.Change, entry *pyval.Dict) {
				emit(pyval.NewList(pyval.DictOf("type", string(change), "entry", entry)))
			})
		}
		c.Subscribe(m.ID, func() {
			unsubNative()
			if unsubProxy != nil {
				unsubProxy()
			}
		})
		current := combinedMatchingEntries(context.Background(), ce, proxy, filter, "")
		c.SendResult(m.ID, nil)
		events := pyval.NewList()
		for _, e := range current.Items {
			events.Items = append(events.Items, pyval.DictOf("type", nil, "entry", e))
		}
		c.SendEvent(m.ID, events)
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
	get := func(c *wsapi.Conn, m *wsapi.Msg) *configentries.Entry {
		e := ce.Entry(m.Str("entry_id"))
		if e == nil {
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
		}
		return e
	}
	ws.Register(&wsapi.Command{Type: "config_entries/get_single", Admin: true, Async: true, Fields: []schema.Field{entryID},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			id := m.Str("entry_id")
			if e := ce.Entry(id); e != nil {
				c.SendResult(m.ID, pyval.DictOf("config_entry", e.JSON()))
				return nil
			}
			if proxy != nil && proxy.HasEntry(id) {
				res, err := proxy.GetEntry(context.Background(), id)
				if err != nil {
					return sendProxyWSError(c, m, err)
				}
				c.SendResult(m.ID, res)
				return nil
			}
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "config_entries/update", Admin: true, Async: true, Fields: []schema.Field{
		entryID,
		schema.F(schema.Optional("title"), schema.Str),
		schema.F(schema.Optional("pref_disable_new_entities"), schema.Bool),
		schema.F(schema.Optional("pref_disable_polling"), schema.Bool),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		id := m.Str("entry_id")
		e := ce.Entry(id)
		if e == nil {
			if proxy != nil && proxy.HasEntry(id) {
				args := pyval.DictOf("entry_id", id)
				for _, k := range []string{"title", "pref_disable_new_entities", "pref_disable_polling"} {
					if m.Has(k) {
						_ = args.Set(k, m.Get(k))
					}
				}
				res, err := proxy.UpdateEntry(context.Background(), args)
				if err != nil {
					return sendProxyWSError(c, m, err)
				}
				c.SendResult(m.ID, res)
				return nil
			}
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
			return nil
		}
		oldPolling := e.View().PrefDisablePolling
		var u configentries.Update
		if m.Has("title") {
			u.Title = new(m.Str("title"))
		}
		if v, ok := m.Get("pref_disable_new_entities").(bool); ok {
			u.PrefDisableNewEntities = &v
		}
		if v, ok := m.Get("pref_disable_polling").(bool); ok {
			u.PrefDisablePolling = &v
		}
		if _, err := ce.Update(e, u); err != nil {
			return err
		}
		result := pyval.DictOf("config_entry", e.JSON(), "require_restart", false)
		if st, _ := e.State(); oldPolling != e.View().PrefDisablePolling && st == configentries.Loaded {
			if ok, err := ce.Reload(context.Background(), e.EntryID); err != nil {
				return err
			} else if !ok {
				st, _ := e.State()
				_ = result.Set("require_restart", st == configentries.FailedUnload)
			}
		}
		c.SendResult(m.ID, result)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/disable", Admin: true, Async: true, Fields: []schema.Field{
		entryID,
		schema.F(schema.Required("disabled_by"), schema.Any(schema.Literal(configentries.DisabledByUser), schema.Literal(nil))),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		id := m.Str("entry_id")
		if ce.Entry(id) == nil && proxy != nil && proxy.HasEntry(id) {
			res, err := proxy.DisableEntry(context.Background(), id, m.Get("disabled_by"))
			if err != nil {
				return sendProxyWSError(c, m, err)
			}
			c.SendResult(m.ID, res)
			return nil
		}
		var by *string
		if s, ok := m.Get("disabled_by").(string); ok {
			by = &s
		}
		ok, err := ce.SetDisabledBy(context.Background(), id, by)
		var e *configentries.Entry
		if err == nil {
			// The entry may have been removed while it was reloading.
			if e = ce.Entry(id); e == nil {
				err = &configentries.UnknownEntryError{EntryID: id}
			}
		}
		if _, notAllowed := errors.AsType[*configentries.OperationNotAllowedError](err); notAllowed {
			c.SendResult(m.ID, pyval.DictOf("require_restart", true))
			return nil
		}
		if _, unknown := errors.AsType[*configentries.UnknownEntryError](err); unknown {
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
			return nil
		}
		if err != nil {
			return err
		}
		st, _ := e.State()
		c.SendResult(m.ID, pyval.DictOf("require_restart", !ok && st != configentries.SetupRetry && st != configentries.SetupError))
		return nil
	}})
	subentryID := schema.F(schema.Required("subentry_id"), schema.Str)
	ws.Register(&wsapi.Command{Type: "config_entries/subentries/list", Admin: true, Async: true, Fields: []schema.Field{entryID},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			id := m.Str("entry_id")
			e := ce.Entry(id)
			if e == nil {
				if proxy != nil && proxy.HasEntry(id) {
					out, err := proxy.ListSubentries(context.Background(), id)
					if err != nil {
						return sendProxyWSError(c, m, err)
					}
					c.SendResult(m.ID, out)
					return nil
				}
				c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
				return nil
			}
			out := pyval.NewList()
			for _, s := range e.Subentries() {
				var uid any
				if s.UniqueID != nil {
					uid = *s.UniqueID
				}
				out.Items = append(out.Items, pyval.DictOf("subentry_id", s.ID, "subentry_type", s.Type, "title", s.Title, "unique_id", uid))
			}
			c.SendResult(m.ID, out)
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "config_entries/subentries/update", Admin: true, Async: true, Fields: []schema.Field{
		entryID, subentryID, schema.F(schema.Optional("title"), schema.Str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		id := m.Str("entry_id")
		e := ce.Entry(id)
		if e == nil {
			if proxy != nil && proxy.HasEntry(id) {
				var title *string
				if m.Has("title") {
					title = new(m.Str("title"))
				}
				if err := proxy.UpdateSubentry(context.Background(), id, m.Str("subentry_id"), title); err != nil {
					return sendProxyWSError(c, m, err)
				}
				c.SendResult(m.ID, nil)
				return nil
			}
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
			return nil
		}
		var u configentries.SubentryUpdate
		if m.Has("title") {
			u.Title = new(m.Str("title"))
		}
		_, err := ce.UpdateSubentry(e, m.Str("subentry_id"), u)
		if _, unknown := errors.AsType[*configentries.UnknownSubentryError](err); unknown {
			c.SendError(m.ID, wsapi.ErrNotFound, "Config subentry not found")
			return nil
		}
		if err != nil {
			return err
		}
		c.SendResult(m.ID, nil)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "config_entries/subentries/delete", Admin: true, Async: true, Fields: []schema.Field{
		entryID, subentryID,
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		id := m.Str("entry_id")
		e := ce.Entry(id)
		if e == nil {
			if proxy != nil && proxy.HasEntry(id) {
				if err := proxy.RemoveSubentry(context.Background(), id, m.Str("subentry_id")); err != nil {
					return sendProxyWSError(c, m, err)
				}
				c.SendResult(m.ID, nil)
				return nil
			}
			c.SendError(m.ID, wsapi.ErrNotFound, "Config entry not found")
			return nil
		}
		_, err := ce.RemoveSubentry(e, m.Str("subentry_id"))
		if _, unknown := errors.AsType[*configentries.UnknownSubentryError](err); unknown {
			c.SendError(m.ID, wsapi.ErrNotFound, "Config subentry not found")
			return nil
		}
		if err != nil {
			return err
		}
		c.SendResult(m.ID, nil)
		return nil
	}})
	_ = get
	if srv == nil {
		return nil
	}
	admin := func(r *http.Request, entryID string) error {
		if u, _ := httpapi.Info(r).User.(*auth.User); u == nil || !u.IsAdmin() {
			return &core.Unauthorized{ConfigEntryID: entryID, Permission: "remove"}
		}
		return nil
	}
	for _, v := range []*httpapi.View{
		{URL: "/api/config/config_entries/entry", Name: "api:config:config_entries:entry",
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				q := r.URL.Query()
				var filter []string
				if q.Has("type") {
					filter = []string{q.Get("type")}
				}
				return httpapi.JSON(w, r, http.StatusOK, combinedMatchingEntries(r.Context(), ce, proxy, filter, q.Get("domain")))
			}}},
		{URL: "/api/config/config_entries/entry/{entry_id}", Name: "api:config:config_entries:entry:resource",
			Methods: map[string]httpapi.HandlerFunc{"DELETE": func(w http.ResponseWriter, r *http.Request) error {
				id := r.PathValue("entry_id")
				if err := admin(r, id); err != nil {
					return err
				}
				// Not cancelled when the client goes away: a half done
				// removal would leave the entry unsaved.
				ctx := context.WithoutCancel(r.Context())
				if ce.Entry(id) == nil && proxy != nil && proxy.HasEntry(id) {
					res, err := proxy.RemoveEntry(ctx, id)
					if err != nil {
						return writeProxyRESTError(w, r, err)
					}
					return httpapi.JSON(w, r, http.StatusOK, res)
				}
				restart, err := ce.Remove(ctx, id)
				if _, unknown := errors.AsType[*configentries.UnknownEntryError](err); unknown {
					return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid entry specified", "")
				}
				if err != nil {
					return err
				}
				return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("require_restart", restart))
			}}},
		{URL: "/api/config/config_entries/entry/{entry_id}/reload", Name: "api:config:config_entries:entry:resource:reload",
			Methods: map[string]httpapi.HandlerFunc{"POST": func(w http.ResponseWriter, r *http.Request) error {
				id := r.PathValue("entry_id")
				if err := admin(r, id); err != nil {
					return err
				}
				ctx := context.WithoutCancel(r.Context())
				e := ce.Entry(id)
				if e == nil {
					if proxy != nil && proxy.HasEntry(id) {
						res, err := proxy.ReloadEntry(ctx, id)
						if err != nil {
							return writeProxyRESTError(w, r, err)
						}
						return httpapi.JSON(w, r, http.StatusOK, res)
					}
					return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid entry specified", "")
				}
				_, err := ce.Reload(ctx, id)
				if _, notAllowed := errors.AsType[*configentries.OperationNotAllowedError](err); notAllowed {
					return httpapi.JSONMessage(w, r, http.StatusForbidden, "Entry cannot be reloaded", "")
				}
				if err != nil {
					return err
				}
				st, _ := e.State()
				return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("require_restart", !st.Recoverable()))
			}}},
	} {
		if err := srv.RegisterView(v); err != nil {
			return err
		}
	}
	return nil
}

func combinedMatchingEntries(ctx context.Context, ce *configentries.Manager, proxy SidecarProxy, filter []string, domain string) *pyval.List {
	out := matchingEntries(ce, filter, domain)
	if proxy == nil {
		return out
	}
	if remote, err := proxy.MatchingEntries(ctx, filter, domain); err == nil && remote != nil {
		out.Items = append(out.Items, remote.Items...)
	}
	return out
}

// matchingEntries is _async_matching_config_entries_json_fragments. With
// a type filter other than ["helper"], entries of unknown integrations are
// kept.
func matchingEntries(ce *configentries.Manager, filter []string, domain string) *pyval.List {
	out := pyval.NewList()
	notHelper := !slices.Equal(filter, []string{"helper"})
	for _, e := range ce.Entries(domain, true, true) {
		if len(filter) > 0 {
			t, known := metadata.IntegrationType(e.Domain)
			if !(known && slices.Contains(filter, t)) && (known || !notHelper) {
				continue
			}
		}
		out.Items = append(out.Items, e.JSON())
	}
	return out
}
