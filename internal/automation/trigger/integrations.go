package trigger

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// NotificationsFunc is persistent_notification's async_register_callback:
// fn gets the update type and the notifications by id.
type NotificationsFunc func(fn func(updateType string, notifications *pyval.Dict)) (remove func())

// WebhookHandler handles a webhook request (webhook.Handler).
type WebhookHandler = func(w http.ResponseWriter, r *http.Request, webhookID string) error

// Webhooks are webhook's async_register and async_unregister.
type Webhooks struct {
	Register   func(domain, name, webhookID string, h WebhookHandler, localOnly bool, methods []string) error
	Unregister func(webhookID string)
}

// SetNotifications enables the persistent_notification platform.
func (e *Env) SetNotifications(fn NotificationsFunc) {
	e.Register("persistent_notification", &Platform{Schema: notificationSchema,
		Attach: func(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
			return attachNotification(e, fn, config, action, info)
		}})
}

// SetWebhooks enables the webhook platform.
func (e *Env) SetWebhooks(w Webhooks) {
	hooks := &webhookTriggers{w: w, ids: map[string][]*webhookTrigger{}}
	e.Register("webhook", &Platform{Schema: webhookSchema, Attach: hooks.attach})
}

var updateTypes = []string{"current", "added", "removed", "updated"}

func notificationSchema(v *cv.V) schema.Validator {
	return extend(v,
		f(req("platform"), schema.Literal("persistent_notification")),
		f(opt("notification_id"), schema.Str),
		f(opt("update_type"), schema.All(schema.EnsureList, schema.ListOf(schema.CoerceStrEnum("UpdateType", nil, updateTypes...)))))
}

// attachNotification is persistent_notification's async_attach_trigger.
func attachNotification(e *Env, register NotificationsFunc, config *pyval.Dict, action Action, info *Info) (func(), error) {
	id, hasID := config.GetStr("notification_id")
	types, _ := config.GetStr("update_type")
	var wanted []string
	if l, ok := types.(*pyval.List); ok {
		for _, t := range l.Items {
			wanted = append(wanted, t.(pyval.StrEnum).Value)
		}
	}
	e.Hass.Log.Debug("Attaching persistent_notification trigger for ID: '"+pyval.Str(id)+"', update_types: "+pyval.Str(types),
		"logger", "homeassistant.components.persistent_notification.trigger")
	return register(func(updateType string, notifications *pyval.Dict) {
		for i := range notifications.Len() {
			_, n := notifications.At(i)
			if wanted != nil && !slices.Contains(wanted, updateType) {
				continue
			}
			nd := n.(*pyval.Dict)
			if hasID && pyval.Truthy(id) && nd.Value("notification_id") != id {
				continue
			}
			action(info.payload("platform", "persistent_notification",
				"update_type", pyval.StrEnum{Class: "UpdateType", Name: strings.ToUpper(updateType), Value: updateType},
				"notification", pyNotification(nd)), nil)
		}
	}), nil
}

// pyNotification is the Notification dict with created_at as a datetime.
func pyNotification(n *pyval.Dict) *pyval.Dict {
	out := n.Copy()
	if t, ok := n.Value("created_at").(time.Time); ok {
		_ = out.Set("created_at", pyval.FromInstant(t, dtutil.Zone(time.UTC)))
	}
	return out
}

var webhookMethods = []any{"GET", "HEAD", "POST", "PUT"}

func webhookSchema(v *cv.V) schema.Validator {
	return extend(v,
		f(req("platform"), schema.Literal("webhook")),
		f(req("webhook_id"), v.Template),
		f(opt("allowed_methods"), schema.All(schema.EnsureList, schema.ListOf(schema.All(schema.Upper, schema.In(webhookMethods...))),
			schema.Unique)),
		f(opt("local_only"), schema.Bool))
}

type webhookTrigger struct {
	info   *Info
	action Action
}

// webhookTriggers is hass.data[WEBHOOK_TRIGGERS].
type webhookTriggers struct {
	w Webhooks

	mu  sync.Mutex
	ids map[string][]*webhookTrigger
}

// attach is webhook's async_attach_trigger.
func (wt *webhookTriggers) attach(_ *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	id, err := config.Value("webhook_id").(*cv.Template).RenderString(info.variables())
	if err != nil {
		return nil, err
	}
	localOnly := true
	if v, ok := config.GetStr("local_only"); ok {
		localOnly = v.(bool)
	}
	var methods []string
	if v, ok := config.GetStr("allowed_methods"); ok {
		methods = pyval.Strings(v)
	}
	wt.mu.Lock()
	defer wt.mu.Unlock()
	if _, ok := wt.ids[id]; !ok {
		if err := wt.w.Register(info.Domain, info.Name, id, wt.handle, localOnly, methods); err != nil {
			return nil, err
		}
		wt.ids[id] = nil
	}
	t := &webhookTrigger{info: info, action: action}
	wt.ids[id] = append(wt.ids[id], t)
	return func() {
		wt.mu.Lock()
		defer wt.mu.Unlock()
		l := wt.ids[id]
		if i := slices.Index(l, t); i >= 0 {
			l = slices.Delete(l, i, i+1)
		}
		wt.ids[id] = l
		if len(l) == 0 {
			wt.w.Unregister(id)
			delete(wt.ids, id)
		}
	}, nil
}

// handle is _handle_webhook.
func (wt *webhookTriggers) handle(_ http.ResponseWriter, r *http.Request, id string) error {
	base := pyval.DictOf("platform", "webhook", "webhook_id", id)
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		var j any = pyval.NewDict()
		if len(body) > 0 {
			if j, err = pyval.FromJSON(body); err != nil {
				return err
			}
		}
		_ = base.Set("json", j)
	} else {
		data, err := postData(r)
		if err != nil {
			return err
		}
		_ = base.Set("data", data)
	}
	_ = base.Set("query", multiDict(r.URL.RawQuery))
	_ = base.Set("description", "webhook")
	wt.mu.Lock()
	triggers := slices.Clone(wt.ids[id])
	wt.mu.Unlock()
	for _, t := range triggers {
		result := base.Copy()
		for i := range t.info.Data.Len() {
			k, x := t.info.Data.At(i)
			_ = result.Set(k, x)
		}
		t.action(pyval.DictOf("trigger", result), nil)
	}
	return nil
}

// postData is aiohttp's request.post() as a dict (first value per key).
//
// shortcut: multipart/form-data bodies are not parsed, and repeated keys
// keep only their first value (HA: a MultiDictProxy).
func postData(r *http.Request) (*pyval.Dict, error) {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	ct = strings.TrimSpace(strings.ToLower(ct))
	if (r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch) ||
		(ct != "" && ct != "application/x-www-form-urlencoded") {
		return pyval.NewDict(), nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	return multiDict(string(body)), nil
}

// multiDict parses a query string into a dict in key order, keeping each
// key's first value and blank values.
func multiDict(raw string) *pyval.Dict {
	out := pyval.NewDict()
	for part := range strings.SplitSeq(raw, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		key, err1 := url.QueryUnescape(k)
		value, err2 := url.QueryUnescape(v)
		if err1 != nil || err2 != nil {
			continue
		}
		if _, ok := out.GetStr(key); !ok {
			_ = out.Set(key, value)
		}
	}
	return out
}
