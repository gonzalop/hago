// Package wsapi is the WebSocket API (components/websocket_api): the
// /api/websocket endpoint, its auth phase, the command registry every
// component registers into, and the core commands.
package wsapi

import (
	"context"
	"log/slog"
	"maps"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// URL is the endpoint path.
const URL = "/api/websocket"

// Handler handles a validated command message. A returned error is
// reported to the client as async_handle_exception does.
type Handler func(c *Conn, msg *Msg) error

// Command is a registered command (websocket_command and its decorators).
type Command struct {
	Type string
	// Fields of the message besides id and type. nil means the schema is
	// just the type: any other key is an error.
	Fields []schema.Field
	// Post validates the dict schema's output (probatio.All(schema, ...)).
	Post schema.Validator
	// Admin rejects non-admin users with unauthorized (require_admin).
	Admin bool
	// User applies ws_require_user's checks.
	User *UserCheck
	// Async runs the handler on its own goroutine (async_response).
	Async   bool
	Handler Handler

	schema schema.Validator // nil for a type-only schema
}

// UserCheck is ws_require_user. The zero value requires an active user,
// like the decorator's defaults.
type UserCheck struct {
	OnlyOwner, OnlySystemUser, NoSystemUser, AllowInactive bool
}

// Msg is a validated command message.
type Msg struct {
	ID   int64
	Data *pyval.Dict
}

// Get returns a field of the message.
func (m *Msg) Get(key string) any {
	v, _ := m.Data.GetStr(key)
	return v
}

// Str returns a string field ("" when absent).
func (m *Msg) Str(key string) string {
	s, _ := m.Get(key).(string)
	return s
}

// Has reports whether the message has key.
func (m *Msg) Has(key string) bool {
	_, ok := m.Data.GetStr(key)
	return ok
}

// Options configure Setup.
type Options struct {
	Auth     *auth.Manager
	HTTP     *httpapi.Server
	Config   *coreconfig.Config
	Entities *entity.Manager
	Log      *slog.Logger
	// Progress returns the bootstrap progress summary sent to
	// subscribe_bootstrap_progress; nil sends none.
	Progress func() *pyval.Dict
	// Templates is the environment templates render in; nil builds one.
	Templates *template.Env
	// ManifestFallback resolves manifests for integration domains missing from
	// hago's embedded metadata (e.g. sidecar custom integrations).
	ManifestFallback func(ctx context.Context, domain string) (*pyval.Dict, bool, error)
	// CustomIntegrationDescriptions returns custom integration/helper
	// descriptions (e.g. from sidecar) merged into integration/descriptions.
	CustomIntegrationDescriptions func(ctx context.Context) (*pyval.Dict, error)
	// NativeFlowDomains returns the native integration domains that register a
	// config flow. Used by integration/descriptions to populate the "hago"
	// native brand group and to filter out unsupported upstream domains when
	// no sidecar is active (intentional deviation from upstream HA).
	NativeFlowDomains func() []string
	// HasSidecar reports whether an active sidecar is available to handle
	// non-native integration config flows.
	HasSidecar func() bool
}

// API is the set-up websocket_api component.
type API struct {
	hass                          *core.Hass
	auth                          *auth.Manager
	http                          *httpapi.Server
	config                        *coreconfig.Config
	entities                      *entity.Manager
	progress                      func() *pyval.Dict
	manifestFallback              func(ctx context.Context, domain string) (*pyval.Dict, bool, error)
	customIntegrationDescriptions func(ctx context.Context) (*pyval.Dict, error)
	nativeFlowDomains             func() []string
	hasSidecar                    func() bool
	log                           *slog.Logger

	mu       sync.RWMutex
	commands map[string]*Command
	unknown  map[string]int

	tplOnce sync.Once
	tpl     *template.Env
}

// Setup registers the endpoint and the core commands (async_setup).
func Setup(h *core.Hass, o Options) (*API, error) {
	if o.Log == nil {
		o.Log = h.Log
	}
	a := &API{hass: h, auth: o.Auth, http: o.HTTP, config: o.Config, entities: o.Entities, progress: o.Progress,
		manifestFallback: o.ManifestFallback, customIntegrationDescriptions: o.CustomIntegrationDescriptions,
		nativeFlowDomains: o.NativeFlowDomains, hasSidecar: o.HasSidecar, tpl: o.Templates,
		log:      o.Log.With("component", Domain),
		commands: map[string]*Command{}, unknown: map[string]int{}}
	if err := o.HTTP.RegisterView(&httpapi.View{
		URL: URL, Name: "websocketapi", NoAuth: true,
		Methods: map[string]httpapi.HandlerFunc{"GET": a.serve},
	}); err != nil {
		return nil, err
	}
	a.registerCore()
	return a, nil
}

var idField = schema.F(schema.Required("id"), schema.PositiveInt)

// Register adds a command (async_register_command); a later registration
// of the same type replaces it.
func (a *API) Register(c *Command) {
	if c.Fields != nil || c.Post != nil {
		fields := append([]schema.Field{idField, schema.F(schema.Required("type"), nil)}, c.Fields...)
		v := schema.NewDict(schema.PreventExtra, fields...).Validate
		if c.Post != nil {
			v = schema.All(v, c.Post)
		}
		c.schema = v
	}
	a.mu.Lock()
	a.commands[c.Type] = c
	a.mu.Unlock()
}

func (a *API) command(typ string) *Command {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.commands[typ]
}

// UnknownCommands returns how often each unknown command type was sent,
// the list of what clients expect that hago lacks.
func (a *API) UnknownCommands() map[string]int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make(map[string]int, len(a.unknown))
	maps.Copy(out, a.unknown)
	return out
}

// maxUnknown bounds how many distinct unknown types are counted: clients
// choose the strings.
const maxUnknown = 1000

func (a *API) countUnknown(typ string) {
	a.mu.Lock()
	if _, ok := a.unknown[typ]; ok || len(a.unknown) < maxUnknown {
		a.unknown[typ]++
	}
	a.mu.Unlock()
}
