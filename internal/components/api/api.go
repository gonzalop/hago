// Package api is the api component: Home Assistant's REST API.
package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "api"

// streamPingInterval is STREAM_PING_INTERVAL.
var streamPingInterval = 50 * time.Second

type api struct {
	hass      *core.Hass
	cfg       *coreconfig.Config
	log       *slog.Logger
	templates *template.Env
}

// user is the request's user (KEY_HASS_USER).
func user(r *http.Request) *auth.User {
	u, _ := httpapi.Info(r).User.(*auth.User)
	return u
}

// requireAdmin is require_admin.
func requireAdmin(h httpapi.HandlerFunc) httpapi.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if u := user(r); u == nil || !u.IsAdmin() {
			return &core.Unauthorized{}
		}
		return h(w, r)
	}
}

func get(h httpapi.HandlerFunc) map[string]httpapi.HandlerFunc {
	return map[string]httpapi.HandlerFunc{"GET": h}
}

// SetRecorderState registers a callback returning (migrationInProgress, migrationIsLive)
// for GET /api/core/state.
func SetRecorderState(h *core.Hass, fn func() (inProgress, isLive bool)) {
	recorderStates.Store(h, fn)
	h.OnFinalWrite(func(context.Context) {
		recorderStates.Delete(h)
	})
}

var recorderStates sync.Map // *core.Hass -> func() (bool, bool)

// Setup registers the REST API views.
//
// shortcut: /api/error_log needs a log file, which hago does not write.
func Setup(h *core.Hass, cfg *coreconfig.Config, srv *httpapi.Server, templates *template.Env) error {
	a := &api{hass: h, cfg: cfg, log: h.Log.With("component", Domain), templates: templates}
	for _, v := range []*httpapi.View{
		{URL: "/api/", Name: "api:status", Methods: get(func(w http.ResponseWriter, r *http.Request) error {
			return httpapi.JSONMessage(w, r, http.StatusOK, "API running.", "")
		})},
		{URL: "/api/core/state", Name: "api:core:state", Methods: get(func(w http.ResponseWriter, r *http.Request) error {
			inProg, isLive := false, false
			if fn, ok := recorderStates.Load(h); ok {
				inProg, isLive = fn.(func() (bool, bool))()
			}
			return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("state", string(h.State()),
				"recorder_state", pyval.DictOf("migration_in_progress", inProg, "migration_is_live", isLive)))
		})},
		{URL: "/api/stream", Name: "api:stream", Methods: get(requireAdmin(a.stream))},
		{URL: "/api/config", Name: "api:config", Methods: get(func(w http.ResponseWriter, r *http.Request) error {
			return httpapi.JSON(w, r, http.StatusOK, cfg.AsDict())
		})},
		{URL: "/api/states", Name: "api:states", Methods: get(a.states)},
		{URL: "/api/states/{entity_id}", Name: "api:entity-state", Methods: map[string]httpapi.HandlerFunc{
			"GET": a.entityState, "POST": a.setState, "DELETE": a.removeState}},
		{URL: "/api/events", Name: "api:event-listeners", Methods: get(a.eventListeners)},
		{URL: "/api/events/{event_type}", Name: "api:event",
			Methods: map[string]httpapi.HandlerFunc{"POST": requireAdmin(a.fireEvent)}},
		{URL: "/api/services", Name: "api:services", Methods: get(func(w http.ResponseWriter, r *http.Request) error {
			l := pyval.NewList()
			ds := wsapi.ServiceDescriptions(h)
			for i := range ds.Len() {
				k, v := ds.At(i)
				l.Items = append(l.Items, pyval.DictOf("domain", k, "services", v))
			}
			return httpapi.JSON(w, r, http.StatusOK, l)
		})},
		{URL: "/api/services/{domain}/{service}", Name: "api:domain-services",
			Methods: map[string]httpapi.HandlerFunc{"POST": a.callService}},
		{URL: "/api/components", Name: "api:components", Methods: get(func(w http.ResponseWriter, r *http.Request) error {
			l := pyval.NewList()
			for _, c := range cfg.Components().All() {
				l.Items = append(l.Items, c)
			}
			return httpapi.JSON(w, r, http.StatusOK, l)
		})},
		{URL: "/api/template", Name: "api:template",
			Methods: map[string]httpapi.HandlerFunc{"POST": requireAdmin(a.renderTemplate)}},
	} {
		if err := srv.RegisterView(v); err != nil {
			return err
		}
	}
	return nil
}

// readBody is `json_loads(body) if body else None`; ok is false for
// invalid JSON.
func readBody(r *http.Request) (v any, ok bool, err error) {
	b, err := io.ReadAll(r.Body)
	if err != nil || len(b) == 0 {
		return nil, err == nil, err
	}
	v, jerr := pyval.FromJSON(b)
	return v, jerr == nil, nil
}

// statesJSON writes states as a JSON list of their cached JSON.
func statesJSON(w http.ResponseWriter, r *http.Request, states []*core.State) error {
	buf := make([]byte, 0, len(states)*256+2)
	buf = append(buf, '[')
	for i, s := range states {
		b, err := s.JSON()
		if err != nil {
			return err
		}
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
	}
	return httpapi.WriteBody(w, r, http.StatusOK, "application/json", append(buf, ']'))
}

func (a *api) states(w http.ResponseWriter, r *http.Request) error {
	u := user(r)
	all := a.hass.States.All()
	if !u.IsAdmin() {
		all = slices.DeleteFunc(all, func(s *core.State) bool { return !u.Permissions().CheckEntity(s.EntityID, auth.PolicyRead) })
	}
	return statesJSON(w, r, all)
}

func (a *api) entityState(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("entity_id")
	if !user(r).Permissions().CheckEntity(id, auth.PolicyRead) {
		return &core.Unauthorized{EntityID: id}
	}
	s := a.hass.States.Get(id)
	if s == nil {
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "Entity not found.", "")
	}
	b, err := s.JSON()
	if err != nil {
		return err
	}
	return httpapi.WriteBody(w, r, http.StatusOK, "application/json", b)
}

func (a *api) setState(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("entity_id")
	if !user(r).IsAdmin() {
		return &core.Unauthorized{EntityID: id}
	}
	v, ok, err := readBody(r)
	if err != nil {
		return err
	}
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid JSON specified.", "")
	}
	d, isDict := v.(*pyval.Dict)
	if !isDict {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "State data should be a JSON object.", "")
	}
	st, _ := d.GetStr("state")
	if st == nil {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "No state specified.", "")
	}
	state, isStr := st.(string)
	attrsV, _ := d.GetStr("attributes")
	attrs, attrsOK := attrsV.(*pyval.Dict)
	if !isStr || (attrsV != nil && !attrsOK) {
		// HA's State fails on them with a TypeError: a 500.
		return errors.New("invalid state or attributes type")
	}
	force, _ := d.GetStr("force_update")
	isNew := a.hass.States.Get(id) == nil
	err = a.hass.States.Set(id, state, attrs, core.SetOptions{ForceUpdate: pyval.Truthy(force), Context: httpapi.Context(r)})
	switch {
	case isType[*core.InvalidEntityFormatError](err):
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid entity ID specified.", "")
	case isType[*core.InvalidStateError](err):
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid state specified.", "")
	case err != nil:
		return err
	}
	s := a.hass.States.Get(id)
	if s == nil {
		return httpapi.JSONMessage(w, r, http.StatusInternalServerError, "Error storing state.", "")
	}
	b, err := s.JSON()
	if err != nil {
		return err
	}
	status := http.StatusOK
	if isNew {
		status = http.StatusCreated
	}
	w.Header().Set("Location", "/api/states/"+id)
	return httpapi.WriteBody(w, r, status, "application/json", b)
}

func (a *api) removeState(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("entity_id")
	if !user(r).IsAdmin() {
		return &core.Unauthorized{EntityID: id}
	}
	if a.hass.States.Remove(id, nil) {
		return httpapi.JSONMessage(w, r, http.StatusOK, "Entity removed.", "")
	}
	return httpapi.JSONMessage(w, r, http.StatusNotFound, "Entity not found.", "")
}

func (a *api) eventListeners(w http.ResponseWriter, r *http.Request) error {
	counts := a.hass.Bus.ListenerCounts()
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	l := pyval.NewList()
	for _, k := range keys {
		l.Items = append(l.Items, pyval.DictOf("event", k, "listener_count", int64(counts[k])))
	}
	return httpapi.JSON(w, r, http.StatusOK, l)
}

func (a *api) fireEvent(w http.ResponseWriter, r *http.Request) error {
	typ := r.PathValue("event_type")
	v, ok, err := readBody(r)
	if err != nil {
		return err
	}
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Event data should be valid JSON.", "")
	}
	d, isDict := v.(*pyval.Dict)
	if v != nil && !isDict {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Event data should be a JSON object", "")
	}
	// state_changed carries states: dicts are turned back into them.
	if typ == core.EventStateChanged && d != nil && d.Len() > 0 {
		for _, k := range []string{"old_state", "new_state"} {
			sv, _ := d.GetStr(k)
			sd, _ := sv.(*pyval.Dict)
			if s, err := core.StateFromDict(sd, a.hass.Now()); err == nil && s != nil {
				_ = d.Set(k, s)
			}
		}
	}
	if err := a.hass.Bus.Fire(typ, d, core.OriginRemote, httpapi.Context(r)); err != nil {
		return err
	}
	return httpapi.JSONMessage(w, r, http.StatusOK, "Event "+typ+" fired.", "")
}

func (a *api) callService(w http.ResponseWriter, r *http.Request) error {
	domain, service := r.PathValue("domain"), r.PathValue("service")
	v, ok, err := readBody(r)
	if err != nil {
		return err
	}
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Data should be valid JSON.", "")
	}
	data, isDict := v.(*pyval.Dict)
	ctx := httpapi.Context(r)
	if !a.hass.Services.Has(domain, service) {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	if v != nil && !isDict {
		// HA's call fails on non-dict service data.
		return errors.New("service data is not a JSON object")
	}
	_, rr := r.URL.Query()["return_response"]
	support := a.hass.Services.SupportsResponseOf(domain, service)
	switch {
	case rr && (support == core.ResponseNone || support == ""):
		return httpapi.JSONMessage(w, r, http.StatusBadRequest,
			"Service does not support responses. Remove return_response from request.", "")
	case !rr && support == core.ResponseOnly:
		return httpapi.JSONMessage(w, r, http.StatusBadRequest,
			"Service call requires responses but caller did not ask for responses. "+
				"Add ?return_response to query parameters.", "")
	}
	var mu sync.Mutex
	var changed []*core.State
	unsub, err := a.hass.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Context != ctx {
			return
		}
		ns, _ := ev.Data.GetStr("new_state")
		if s, ok := ns.(*core.State); ok {
			mu.Lock()
			changed = append(changed, s)
			mu.Unlock()
		}
	}, nil)
	if err != nil {
		return err
	}
	// The call outlives a dropped connection, as HA shields it.
	resp, err := a.hass.Services.Call(context.WithoutCancel(r.Context()), domain, service, data,
		core.CallOptions{Blocking: true, Context: ctx, ReturnResponse: rr})
	unsub()
	var sv *core.ServiceValidationError
	switch {
	case isType[*schema.Invalid](err), isType[*core.ServiceNotFound](err):
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	case errors.As(err, &sv):
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, sv.Error(), "")
	case isType[*core.Unauthorized](err):
		return err
	case err != nil:
		if ok, _ := wsapi.HAError(err); ok {
			a.log.Error("Error during service call to " + domain + "." + service + ": " + err.Error())
			return httpapi.JSONMessage(w, r, http.StatusInternalServerError, err.Error(), "")
		}
		return err
	}
	mu.Lock()
	l := pyval.NewList()
	for _, s := range changed {
		l.Items = append(l.Items, s)
	}
	mu.Unlock()
	if rr {
		return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("changed_states", l, "service_response", resp))
	}
	return httpapi.JSON(w, r, http.StatusOK, l)
}

// stream is APIEventStream: the event bus as server-sent events, with a
// ping on open and after 50 s of silence, until homeassistant_stop.
func (a *api) stream(w http.ResponseWriter, r *http.Request) error {
	var restrict []string
	if q := r.URL.Query().Get("restrict"); q != "" {
		restrict = append(strings.Split(q, ","), core.EventHomeAssistantStop)
	}
	events := make(chan []byte, 256)
	stop := make(chan struct{})
	var once sync.Once
	unsub, err := a.hass.Bus.Listen(core.MatchAll, func(ev *core.Event) {
		if restrict != nil && !slices.Contains(restrict, ev.Type) {
			return
		}
		if ev.Type == core.EventHomeAssistantStop {
			once.Do(func() { close(stop) })
			return
		}
		b, err := ev.JSON()
		if err != nil {
			return
		}
		select {
		case events <- b:
		default: // a stalled client loses events rather than blocking the bus
		}
	}, nil)
	if err != nil {
		return err
	}
	defer unsub()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	var buf bytes.Buffer
	write := func(payload []byte) bool {
		buf.Reset()
		buf.WriteString("data: ")
		buf.Write(payload)
		buf.WriteString("\n\n")
		_, err := w.Write(buf.Bytes())
		return err == nil && rc.Flush() == nil
	}
	if !write([]byte("ping")) {
		return nil
	}
	t := time.NewTimer(streamPingInterval)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-stop:
			return nil
		case b := <-events:
			if !write(b) {
				return nil
			}
			t.Reset(streamPingInterval)
		case <-t.C:
			if !write([]byte("ping")) {
				return nil
			}
			t.Reset(streamPingInterval)
		}
	}
}

func (a *api) renderTemplate(w http.ResponseWriter, r *http.Request) error {
	v, ok, err := readBody(r)
	if err != nil {
		return err
	}
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid JSON specified.", "")
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Template data should be a JSON object.", "")
	}
	rawTpl, hasTpl := d.GetStr("template")
	if !hasTpl {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Error rendering template: 'template'", "")
	}
	src, ok := rawTpl.(string)
	if !ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Error rendering template: Template must be a string", "")
	}
	var vars map[string]any
	if rawVars, ok := d.GetStr("variables"); ok && rawVars != nil {
		vd, ok := rawVars.(*pyval.Dict)
		if !ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Error rendering template: variables must be a dict", "")
		}
		vars = make(map[string]any, vd.Len())
		for i := range vd.Len() {
			k, val := vd.At(i)
			if ks, ok := k.(string); ok {
				vars[ks] = val
			}
		}
	}
	env := a.templates
	if env == nil {
		env = template.NewProductionEnv(a.hass, a.cfg, nil)
	}
	_, rendered, err := env.RenderHA(src, vars, template.RenderOptions{})
	if err != nil {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Error rendering template: "+err.Error(), "")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, err = io.WriteString(w, rendered)
	return err
}

func isType[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}
