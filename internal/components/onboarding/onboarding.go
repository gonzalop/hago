// Package onboarding is the onboarding component: the first-run steps
// (owner account, core config, analytics, integrations) and their views.
package onboarding

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	authcomp "github.com/gonzalop/hago/internal/components/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/systeminfo"
)

// Domain is the component's domain.
const Domain = "onboarding"

// Steps.
const (
	StepUser        = "user"
	StepCoreConfig  = "core_config"
	StepAnalytics   = "analytics"
	StepIntegration = "integration"
)

// steps is STEPS, in order.
var steps = []string{StepUser, StepCoreConfig, StepAnalytics, StepIntegration}

// defaultAreas is DEFAULT_AREAS.
var defaultAreas = []struct{ key, icon string }{
	{"living_room", "mdi:sofa"}, {"kitchen", "mdi:stove"}, {"bedroom", "mdi:bed"},
}

// Onboarding holds the onboarding state.
type Onboarding struct {
	store *storage.Store
	log   *slog.Logger

	mu        sync.Mutex // the step views run one at a time
	data      *pyval.Dict
	active    bool // false once every step was done at load (no hass.data)
	onboarded bool
	listeners []func()
}

// Load is async_setup's loading part: the stored steps, with the user
// step marked done when an owner already exists.
func Load(h *core.Hass, am *auth.Manager) (*Onboarding, error) {
	o := &Onboarding{
		store: storage.New(h, 4, 1, Domain, storage.Options{Private: true, Migrate: migrateOnboarding}),
		log:   h.Log.With("component", Domain),
	}
	v, err := o.store.Load()
	if err != nil {
		return nil, err
	}
	o.data, _ = v.(*pyval.Dict)
	if o.data == nil {
		o.data = pyval.DictOf("done", pyval.NewList())
	}
	if !o.doneLocked(StepUser) && slices.ContainsFunc(am.Users(), (*auth.User).IsOwner) {
		o.appendDone(StepUser)
		if err := o.store.Save(o.data); err != nil {
			return nil, err
		}
	}
	o.active = !o.allDoneLocked()
	return o, nil
}

func (o *Onboarding) doneList() *pyval.List {
	l, _ := o.data.GetStr("done")
	done, _ := l.(*pyval.List)
	if done == nil {
		done = pyval.NewList()
		_ = o.data.Set("done", done)
	}
	return done
}

func (o *Onboarding) doneLocked(step string) bool {
	return slices.Contains(o.doneList().Items, any(step))
}

func (o *Onboarding) appendDone(step string) {
	l := o.doneList()
	l.Items = append(l.Items, step)
}

func (o *Onboarding) allDoneLocked() bool {
	for _, s := range steps {
		if !o.doneLocked(s) {
			return false
		}
	}
	return true
}

// IsOnboarded is async_is_onboarded.
func (o *Onboarding) IsOnboarded() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.active || o.onboarded
}

// IsUserOnboarded is async_is_user_onboarded.
func (o *Onboarding) IsUserOnboarded() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.active || o.onboarded || o.doneLocked(StepUser)
}

// AddListener is async_add_listener: fn runs once onboarding completes,
// at once when it already has, never when onboarding was not active.
func (o *Onboarding) AddListener(fn func()) {
	o.mu.Lock()
	if !o.active {
		o.mu.Unlock()
		return
	}
	if o.onboarded {
		o.mu.Unlock()
		fn()
		return
	}
	o.listeners = append(o.listeners, fn)
	o.mu.Unlock()
}

// markDone is _async_mark_done; o.mu is held. The listeners run after the
// caller unlocks, through the returned func.
func (o *Onboarding) markDoneLocked(step string) (func(), error) {
	l := o.doneList()
	prevLen := len(l.Items)
	l.Items = append(l.Items, step)
	if err := o.store.Save(o.data); err != nil {
		l.Items = l.Items[:prevLen]
		return nil, err
	}
	if !o.allDoneLocked() {
		return func() {}, nil
	}
	o.onboarded = true
	ls := o.listeners
	o.listeners = nil
	return func() {
		for _, fn := range ls {
			fn()
		}
	}, nil
}

// Options are the components the step views use.
type Options struct {
	HTTP     *httpapi.Server
	Auth     *auth.Manager
	AuthComp *authcomp.Component
	Config   *coreconfig.Config
	Areas    *registry.AreaRegistry
	Persons  *collection.Collection
}

var (
	userSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("name"), schema.Str),
		schema.F(schema.Required("username"), schema.Str),
		schema.F(schema.Required("password"), schema.Str),
		schema.F(schema.Required("client_id"), schema.Str),
		schema.F(schema.Required("language"), schema.Str),
	)
	integrationSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("client_id"), schema.Str),
		schema.F(schema.Required("redirect_uri"), schema.Str),
	)
	waitSchema = schema.NewDict(schema.PreventExtra, schema.F(schema.Required("domain"), schema.Str))
)

// translation is component.onboarding.<category>.<key>.title-less string
// from the embedded English strings.
//
// shortcut: only English strings are embedded, so the default areas and
// the map dashboard are named in English whatever the language.
func translation(path ...string) string {
	b, ok := metadata.File(Domain, "strings.json")
	if !ok {
		return ""
	}
	v, err := pyval.FromJSON(b)
	if err != nil {
		return ""
	}
	for _, k := range path {
		d, _ := v.(*pyval.Dict)
		if d == nil {
			return ""
		}
		v, _ = d.GetStr(k)
	}
	s, _ := v.(string)
	return s
}

// MapDashboardTitle is component.onboarding.dashboard.map.title.
func MapDashboardTitle() string { return translation("dashboard", "map", "title") }

// Setup registers the onboarding views while onboarding is not done.
//
// shortcut: finishing core_config sets up no integrations (HA starts
// google_translate, met, radio_browser and shopping_list flows), and there
// are no onboarding platforms.
func (o *Onboarding) Setup(opt Options) error {
	if !o.active {
		return nil
	}
	views := []*httpapi.View{
		{URL: "/api/onboarding", Name: "api:onboarding", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": o.status}},
		{URL: "/api/onboarding/installation_type", Name: "api:onboarding:installation_type", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": o.installationType}},
		{URL: "/api/onboarding/users", Name: "api:onboarding:users", NoAuth: true,
			MaxBodySize: httpapi.MaxUnauthenticatedBodySize,
			Methods:     map[string]httpapi.HandlerFunc{"POST": func(w http.ResponseWriter, r *http.Request) error { return o.user(w, r, opt) }}},
		{URL: "/api/onboarding/core_config", Name: "api:onboarding:core_config",
			Methods: map[string]httpapi.HandlerFunc{"POST": o.simpleStep(StepCoreConfig, "Core config step already done")}},
		{URL: "/api/onboarding/integration", Name: "api:onboarding:integration",
			Methods: map[string]httpapi.HandlerFunc{"POST": func(w http.ResponseWriter, r *http.Request) error { return o.integration(w, r, opt) }}},
		{URL: "/api/onboarding/analytics", Name: "api:onboarding:analytics",
			Methods: map[string]httpapi.HandlerFunc{"POST": o.simpleStep(StepAnalytics, "Analytics config step already done")}},
		{URL: "/api/onboarding/integration/wait", Name: "api:onboarding:integration:wait", NoAuth: true,
			MaxBodySize: httpapi.MaxUnauthenticatedBodySize,
			Methods: map[string]httpapi.HandlerFunc{"POST": func(w http.ResponseWriter, r *http.Request) error {
				if o.IsOnboarded() {
					return &httpapi.StatusError{Code: http.StatusUnauthorized}
				}
				d, err := httpapi.ReadJSON(w, r, o.log, waitSchema, false)
				if d == nil {
					return err
				}
				dom, _ := d.GetStr("domain")
				return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("integration_loaded", opt.Config.Components().Has(dom.(string))))
			}}},
	}
	for _, v := range views {
		if err := opt.HTTP.RegisterView(v); err != nil {
			return err
		}
	}
	return nil
}

func (o *Onboarding) status(w http.ResponseWriter, r *http.Request) error {
	o.mu.Lock()
	l := pyval.NewList()
	for _, s := range steps {
		l.Items = append(l.Items, pyval.DictOf("step", s, "done", o.doneLocked(s)))
	}
	o.mu.Unlock()
	return httpapi.JSON(w, r, http.StatusOK, l)
}

func (o *Onboarding) installationType(w http.ResponseWriter, r *http.Request) error {
	o.mu.Lock()
	started := len(o.doneList().Items) > 0
	o.mu.Unlock()
	if started {
		return &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("installation_type", systeminfo.InstallationType()))
}

// simpleStep is a step view that only marks the step done.
func (o *Onboarding) simpleStep(step, doneMsg string) httpapi.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		o.mu.Lock()
		if o.doneLocked(step) {
			o.mu.Unlock()
			return httpapi.JSONMessage(w, r, http.StatusForbidden, doneMsg, "")
		}
		after, err := o.markDoneLocked(step)
		o.mu.Unlock()
		if err != nil {
			return err
		}
		after()
		return httpapi.JSON(w, r, http.StatusOK, pyval.NewDict())
	}
}

// user is UserOnboardingView.post: the owner, their person and the
// default areas, then an authorization code for the frontend.
func (o *Onboarding) user(w http.ResponseWriter, r *http.Request, opt Options) error {
	d, err := httpapi.ReadJSON(w, r, o.log, userSchema, false)
	if d == nil {
		return err
	}
	str := func(k string) string { v, _ := d.GetStr(k); return v.(string) }
	o.mu.Lock()
	locked := true
	defer func() {
		if locked {
			o.mu.Unlock()
		}
	}()
	if o.doneLocked(StepUser) {
		return httpapi.JSONMessage(w, r, http.StatusForbidden, "User step already done", "")
	}
	prov, err := auth.HassProviderOf(opt.Auth)
	if err != nil {
		return err
	}
	if err := prov.Initialize(); err != nil {
		return err
	}
	// The auth goes first: it validates the username, so a failure leaves
	// no orphaned user behind.
	if err := prov.AddAuth(str("username"), str("password")); err != nil {
		if iu, ok := errors.AsType[*auth.InvalidUserError](err); ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, iu.Error(), iu.Key)
		}
		return err
	}
	u, err := opt.Auth.CreateUser(str("name"), []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		return err
	}
	cred, err := prov.GetOrCreateCredentials(pyval.DictOf("username", str("username")))
	if err != nil {
		return err
	}
	if err := opt.Auth.LinkUser(u, cred); err != nil {
		return err
	}
	if opt.Persons != nil {
		if _, err := opt.Persons.Create(pyval.DictOf("name", str("name"), "user_id", u.ID,
			"device_trackers", pyval.NewList())); err != nil {
			return err
		}
	}
	for _, a := range defaultAreas {
		name := translation("area", a.key)
		// An integration may have created it already.
		if opt.Areas.GetByName(name) == nil {
			icon := a.icon
			if _, err := opt.Areas.Create(name, registry.AreaCreate{Icon: &icon}); err != nil {
				return err
			}
		}
	}
	after, err := o.markDoneLocked(StepUser)
	if err != nil {
		return err
	}
	locked = false
	o.mu.Unlock()
	after()
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("auth_code", opt.AuthComp.CreateAuthCode(str("client_id"), cred)))
}

// integration is IntegrationOnboardingView.post: an authorization code
// for the logged-in user's credentials.
func (o *Onboarding) integration(w http.ResponseWriter, r *http.Request, opt Options) error {
	d, err := httpapi.ReadJSON(w, r, o.log, integrationSchema, false)
	if d == nil {
		return err
	}
	tokenID := httpapi.Info(r).RefreshTokenID
	if tokenID == "" {
		return httpapi.JSONMessage(w, r, http.StatusForbidden, "Refresh token not available", "")
	}
	o.mu.Lock()
	done := o.doneLocked(StepIntegration)
	o.mu.Unlock()
	if done {
		return httpapi.JSONMessage(w, r, http.StatusForbidden, "Integration step already done", "")
	}
	clientID, _ := d.GetStr("client_id")
	redirect, _ := d.GetStr("redirect_uri")
	ri := httpapi.Info(r)
	if !opt.AuthComp.VerifyRedirectURI(context.WithoutCancel(r.Context()), clientID.(string), redirect.(string), ri.Scheme, ri.Host) {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "invalid client id or redirect uri", "")
	}
	rt := opt.Auth.RefreshToken(tokenID)
	if rt == nil || rt.Credential == nil {
		return httpapi.JSONMessage(w, r, http.StatusForbidden, "Credentials for user not available", "")
	}
	o.mu.Lock()
	if o.doneLocked(StepIntegration) {
		o.mu.Unlock()
		return httpapi.JSONMessage(w, r, http.StatusForbidden, "Integration step already done", "")
	}
	after, err := o.markDoneLocked(StepIntegration)
	o.mu.Unlock()
	if err != nil {
		return err
	}
	after()
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("auth_code", opt.AuthComp.CreateAuthCode(clientID.(string), rt.Credential)))
}

// migrateOnboarding is OnboardingStorage._async_migrate_func (1..3 → 4).
func migrateOnboarding(oldMajor, _ int, oldData any) (any, error) {
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	lRaw, _ := d.GetStr("done")
	done, _ := lRaw.(*pyval.List)
	if done == nil {
		done = pyval.NewList()
		_ = d.Set("done", done)
	}
	if oldMajor < 2 {
		done.Items = append(done.Items, StepIntegration)
	}
	if oldMajor < 3 {
		done.Items = append(done.Items, StepCoreConfig)
	}
	if oldMajor < 4 {
		done.Items = append(done.Items, StepAnalytics)
	}
	return d, nil
}
