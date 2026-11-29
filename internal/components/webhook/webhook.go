// Package webhook is the webhook component: /api/webhook/{webhook_id}, and
// the webhook/list and webhook/handle commands.
package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "webhook"

var (
	defaultMethods   = []string{"POST", "PUT"}
	supportedMethods = []string{"GET", "HEAD", "POST", "PUT"}
)

// Handler handles a webhook request. Writing nothing answers 200; an
// error is logged and answers an empty 200.
type Handler func(w http.ResponseWriter, r *http.Request, webhookID string) error

type hook struct {
	domain, name string
	handler      Handler
	localOnly    bool
	methods      []string // sorted
}

// Webhooks holds the registered webhooks.
type Webhooks struct {
	log *slog.Logger

	mu    sync.Mutex
	ids   []string // registration order
	hooks map[string]*hook
}

// Register is async_register; nil methods means POST and PUT.
func (wh *Webhooks) Register(domain, name, webhookID string, h Handler, localOnly bool, methods []string) error {
	if methods == nil {
		methods = defaultMethods
	}
	methods = slices.Compact(slices.Sorted(slices.Values(methods)))
	for _, m := range methods {
		if !slices.Contains(supportedMethods, m) {
			return fmt.Errorf("Unexpected method: %s", m)
		}
	}
	wh.mu.Lock()
	defer wh.mu.Unlock()
	if _, ok := wh.hooks[webhookID]; ok {
		return errors.New("Handler is already defined!")
	}
	wh.hooks[webhookID] = &hook{domain: domain, name: name, handler: h, localOnly: localOnly, methods: methods}
	wh.ids = append(wh.ids, webhookID)
	return nil
}

// Unregister is async_unregister.
func (wh *Webhooks) Unregister(webhookID string) {
	wh.mu.Lock()
	defer wh.mu.Unlock()
	if _, ok := wh.hooks[webhookID]; ok {
		delete(wh.hooks, webhookID)
		wh.ids = slices.DeleteFunc(wh.ids, func(id string) bool { return id == webhookID })
	}
}

// recorder buffers a handler's response, so a failing handler still
// answers an empty 200.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newRecorder() *recorder { return &recorder{header: http.Header{}, status: http.StatusOK} }

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(status int)      { r.status = status }

// New returns the webhooks without the view or commands.
func New(h *core.Hass) *Webhooks {
	return &Webhooks{log: h.Log.With("component", Domain), hooks: map[string]*hook{}}
}

// Handle is async_handle_webhook for a request received from from; it
// returns the response status.
func (wh *Webhooks) Handle(r *http.Request, webhookID, from string) int {
	return wh.handle(r, webhookID, from).status
}

// handle is async_handle_webhook. It always answers, so callers cannot
// tell whether a webhook exists.
func (wh *Webhooks) handle(r *http.Request, webhookID, from string) *recorder {
	wh.mu.Lock()
	hk := wh.hooks[webhookID]
	wh.mu.Unlock()
	rec := newRecorder()
	if hk == nil {
		wh.log.Info(fmt.Sprintf("Received message for unregistered webhook %s from %s", webhookID, from))
		content, _ := io.ReadAll(io.LimitReader(r.Body, 64))
		wh.log.Debug(string(content))
		return rec
	}
	if remote := httpapi.Info(r).Remote; hk.localOnly && !(remote.IsValid() && httpapi.IsLocal(remote)) {
		wh.log.Warn("Received remote request for local webhook " + webhookID)
		return rec
	}
	if !slices.Contains(hk.methods, r.Method) {
		if r.Method == http.MethodHead {
			// Lets websites check that the URL exists.
			return rec
		}
		wh.log.Warn(fmt.Sprintf("Webhook %s only supports %s methods but %s was received from %s",
			webhookID, strings.Join(hk.methods, ","), r.Method, from))
		rec.status = http.StatusMethodNotAllowed
		return rec
	}
	if err := hk.handler(rec, r, webhookID); err != nil {
		wh.log.Error("Error processing webhook "+webhookID, "err", err)
		return newRecorder()
	}
	return rec
}

func (wh *Webhooks) serve(w http.ResponseWriter, r *http.Request) error {
	remote := httpapi.Info(r).Remote
	from := "None"
	if remote.IsValid() {
		from = remote.String()
	}
	rec := wh.handle(r, r.PathValue("webhook_id"), from)
	maps.Copy(w.Header(), rec.header)
	w.WriteHeader(rec.status)
	_, _ = w.Write(rec.body.Bytes())
	return nil
}

// Setup registers the webhook view and commands.
//
// shortcut: no cloudhooks and no supervisor socket; a handler's response
// streams nothing until it returns.
func Setup(h *core.Hass, srv *httpapi.Server, ws *wsapi.API) (*Webhooks, error) {
	wh := New(h)
	methods := map[string]httpapi.HandlerFunc{}
	for _, m := range supportedMethods {
		methods[m] = wh.serve
	}
	if err := srv.RegisterView(&httpapi.View{URL: "/api/webhook/{webhook_id}", Name: "api:webhook", NoAuth: true,
		CORSAllowed: true, MaxBodySize: 1 << 20, Methods: methods}); err != nil {
		return nil, err
	}
	ws.Register(&wsapi.Command{Type: "webhook/list", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		l := pyval.NewList()
		wh.mu.Lock()
		for _, id := range wh.ids {
			hk := wh.hooks[id]
			ms := make([]any, len(hk.methods))
			for i, x := range hk.methods {
				ms[i] = x
			}
			l.Items = append(l.Items, pyval.DictOf("webhook_id", id, "domain", hk.domain, "name", hk.name,
				"local_only", hk.localOnly, "allowed_methods", pyval.NewList(ms...)))
		}
		wh.mu.Unlock()
		c.SendResult(m.ID, l)
		return nil
	}})
	inMethods := make([]any, len(supportedMethods))
	for i, x := range supportedMethods {
		inMethods[i] = x
	}
	ws.Register(&wsapi.Command{Type: "webhook/handle", Async: true, Fields: []schema.Field{
		schema.F(schema.Required("webhook_id"), schema.Str),
		schema.F(schema.Required("method"), schema.In(inMethods...)),
		schema.F(schema.Default("body", ""), schema.Str),
		schema.F(schema.Default("headers", pyval.NewDict()), schema.StrMap),
		schema.F(schema.Default("query", ""), schema.Str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		id, method := m.Get("webhook_id").(string), m.Get("method").(string)
		body := m.Get("body").(string)
		r, err := http.NewRequestWithContext(context.Background(), method, "", strings.NewReader(body))
		if err != nil {
			return err
		}
		r.URL = &url.URL{Path: "/api/webhook/" + id, RawQuery: m.Get("query").(string)}
		r = httpapi.WithInfo(r, &httpapi.RequestInfo{Remote: c.Remote})
		hdrs := m.Get("headers").(*pyval.Dict)
		for i := range hdrs.Len() {
			k, v := hdrs.At(i)
			r.Header.Set(k.(string), v.(string))
		}
		from := Domain + "/ws"
		if c.Remote.IsValid() {
			from += " (" + c.Remote.String() + ")"
		}
		rec := wh.handle(r, id, from)
		var rb any
		if rec.body.Len() > 0 {
			rb = rec.body.String()
		}
		ct, _, err := mime.ParseMediaType(rec.header.Get("Content-Type"))
		if err != nil {
			ct = "application/octet-stream"
		}
		c.SendResult(m.ID, pyval.DictOf("body", rb, "status", int64(rec.status),
			"headers", pyval.DictOf("Content-Type", ct)))
		return nil
	}})
	return wh, nil
}
