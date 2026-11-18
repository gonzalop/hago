// Package frontend is the frontend component (components/frontend): it
// serves the embedded Home Assistant frontend build and the websocket
// commands it starts with (panels, themes, translations, icons, user and
// system data).
package frontend

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "frontend"

// DefaultTheme is the built-in theme; ValueNoTheme unsets a theme.
const (
	DefaultTheme = "default"
	ValueNoTheme = "none"
)

const (
	defaultThemeColor = "#2980b9"
	themesSaveDelay   = 60 * time.Second
	panelsSaveDelay   = 10 * time.Second

	eventPanelsUpdated = "panels_updated"
	eventThemesUpdated = "themes_updated"
	keyDefaultTheme    = "frontend_default_theme"
	keyDefaultDark     = "frontend_default_dark_theme"
)

// Options configure Setup.
type Options struct {
	HTTP   *httpapi.Server
	WS     *wsapi.API
	Auth   *auth.Manager
	Config *coreconfig.Config
	Log    *slog.Logger
	// Dir serves an unpacked hass_frontend directory instead of the
	// embedded build (development_repo: nothing is cached).
	Dir string
	// Onboarded reports whether onboarding is done; until then the index
	// redirects to /onboarding.html. nil counts as done.
	Onboarded func() bool
}

// Panel is a sidebar panel (Panel).
type Panel struct {
	ComponentName     string
	Title, Icon       *string
	DefaultVisible    bool
	URLPath           string
	Config            *pyval.Dict
	RequireAdmin      bool
	ConfigPanelDomain *string
	ShowInSidebar     bool
}

// Frontend is the component. New creates the panel registry, which other
// components fill before Setup (they set up first in HA too).
type Frontend struct {
	hass *core.Hass
	log  *slog.Logger

	mu           sync.Mutex
	panels       []*Panel
	panelsConfig *pyval.Dict // url_path -> overrides (frontend_panels store)
	panelsStore  *storage.Store

	themes       *pyval.Dict // themes: YAML, empty until hago reads YAML
	defaultTheme string
	defaultDark  any // string or nil
	themesStore  *storage.Store

	userStores  map[string]*dataStore
	systemStore *dataStore

	fsys      fs.FS
	dev       bool // serving Options.Dir: the index is re-read each time
	config    *coreconfig.Config
	onboarded func() bool
	index     []byte
}

// New returns the frontend with an empty panel registry and the system
// data loaded.
func New(h *core.Hass) (*Frontend, error) {
	f := &Frontend{hass: h, log: h.Log, panelsConfig: pyval.NewDict(), themes: pyval.NewDict(),
		defaultTheme: DefaultTheme, userStores: map[string]*dataStore{}}
	f.systemStore = newDataStore(h, "frontend.system_data", time.Second)
	return f, f.systemStore.load()
}

// RegisterPanel is async_register_built_in_panel; an empty URLPath is the
// component name. A panel cannot replace another unless update.
func (f *Frontend) RegisterPanel(p Panel, update bool) error {
	if p.URLPath == "" {
		p.URLPath = p.ComponentName
	}
	f.mu.Lock()
	i := f.panelIndex(p.URLPath)
	switch {
	case i >= 0 && !update:
		owner := f.panels[i].ComponentName
		f.mu.Unlock()
		return errors.New("Overwriting panel " + p.URLPath + " owned by " + owner)
	case i >= 0:
		f.panels[i] = &p
	default:
		f.panels = append(f.panels, &p)
	}
	f.mu.Unlock()
	return f.hass.Bus.Fire(eventPanelsUpdated, nil, core.OriginLocal, nil)
}

// RemovePanel is async_remove_panel.
func (f *Frontend) RemovePanel(urlPath string) {
	f.mu.Lock()
	i := f.panelIndex(urlPath)
	if i >= 0 {
		f.panels = append(f.panels[:i], f.panels[i+1:]...)
	}
	f.mu.Unlock()
	if i < 0 {
		f.log.Warn("Removing unknown panel " + urlPath)
		return
	}
	_ = f.hass.Bus.Fire(eventPanelsUpdated, nil, core.OriginLocal, nil)
}

// HasPanel is async_panel_exists.
func (f *Frontend) HasPanel(urlPath string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.panelIndex(urlPath) >= 0
}

func (f *Frontend) panelIndex(urlPath string) int {
	for i, p := range f.panels {
		if p.URLPath == urlPath {
			return i
		}
	}
	return -1
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

//go:fix inline

// response is Panel.to_response.
func (p *Panel) response(override *pyval.Dict) *pyval.Dict {
	var conf any
	if p.Config != nil {
		conf = p.Config
	}
	d := pyval.DictOf(
		"component_name", p.ComponentName, "icon", optStr(p.Icon), "title", optStr(p.Title),
		"default_visible", p.DefaultVisible, "config", conf, "url_path", p.URLPath,
		"require_admin", p.RequireAdmin, "config_panel_domain", optStr(p.ConfigPanelDomain),
		"show_in_sidebar", p.ShowInSidebar,
	)
	if override != nil {
		for _, k := range []string{"require_admin", "show_in_sidebar", "icon", "title"} {
			if v, ok := override.GetStr(k); ok {
				_ = d.Set(k, v)
			}
		}
	}
	return d
}

// Setup loads the stores and registers views, commands, services and the
// built-in panels (async_setup).
func (f *Frontend) Setup(o Options) error {
	if o.Log != nil {
		f.log = o.Log
	}
	f.onboarded = o.Onboarded
	f.config = o.Config
	f.panelsStore = storage.New(f.hass, 1, 1, "frontend_panels", storage.Options{})
	if v, err := f.panelsStore.Load(); err != nil {
		return err
	} else if d, ok := v.(*pyval.Dict); ok {
		f.panelsConfig = d
	} else if v != nil {
		f.log.Warn("Ignoring invalid panel storage data")
	}
	if err := f.setupThemes(); err != nil {
		return err
	}
	f.registerWS(o.WS)
	f.registerServices(o.Auth)
	if err := f.setupHTTP(o); err != nil {
		return err
	}
	for _, name := range []struct{ name, icon string }{
		{"light", "mdi:lamps"}, {"security", "mdi:security"}, {"climate", "mdi:home-thermometer"},
		{"home", "mdi:home"}, {"maintenance", "mdi:wrench"},
	} {
		if err := f.RegisterPanel(Panel{ComponentName: name.name, Icon: new(name.icon), Title: new(name.name),
			DefaultVisible: true}, false); err != nil {
			return err
		}
	}
	for _, name := range []string{"profile", "notfound"} {
		if err := f.RegisterPanel(Panel{ComponentName: name, DefaultVisible: true, ShowInSidebar: true}, false); err != nil {
			return err
		}
	}
	return nil
}

func (f *Frontend) setupThemes() error {
	f.themesStore = storage.New(f.hass, 1, 1, "frontend_theme", storage.Options{})
	v, err := f.themesStore.Load()
	if err != nil {
		return err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	name, ok := d.GetStr(keyDefaultTheme)
	if !ok {
		name = DefaultTheme
	}
	f.defaultTheme = DefaultTheme
	if s, ok := name.(string); ok && f.themeExists(s) {
		f.defaultTheme = s
	}
	dark, _ := d.GetStr(keyDefaultDark)
	if s, ok := dark.(string); ok && f.themeExists(s) {
		f.defaultDark = s
	}
	return nil
}

// topLevel is hass.config.top_level_components.
func (f *Frontend) topLevel() []string { return f.config.Components().TopLevel() }

// themeExists is "theme == DEFAULT_THEME or theme in hass.data[DATA_THEMES]".
func (f *Frontend) themeExists(name string) bool {
	if name == DefaultTheme {
		return true
	}
	_, ok := f.themes.GetStr(name)
	return ok
}

func (f *Frontend) setupHTTP(o Options) error {
	srv := o.HTTP
	dev := o.Dir != ""
	f.dev = dev
	if dev {
		d, err := httpapi.DirFS(o.Dir)
		if err != nil {
			return err
		}
		f.fsys = d
	} else if f.fsys = Embedded(); f.fsys == nil {
		f.log.Error("The frontend was not built into this binary; run `go run ./tools/fetchfrontend` and rebuild, or start with a frontend directory")
		return nil
	}
	for _, sp := range []struct {
		path  string
		dir   bool
		cache bool
	}{
		{"service_worker.js", false, false}, {"sw-modern.js", false, false}, {"sw-legacy.js", false, false},
		{"robots.txt", false, false}, {"onboarding.html", false, !dev},
		{"static", true, !dev}, {"frontend_latest", true, !dev}, {"frontend_es5", true, !dev},
	} {
		var err error
		if sp.dir {
			sub, _ := fs.Sub(f.fsys, sp.path)
			err = srv.RegisterStaticDir("/"+sp.path, sub, sp.cache)
		} else {
			err = srv.RegisterStaticFile("/"+sp.path, f.fsys, sp.path, sp.cache)
		}
		if err != nil {
			return err
		}
	}
	if err := srv.RegisterStaticFile("/auth/authorize", f.fsys, "authorize.html", false); err != nil {
		return err
	}
	redirects := [][3]any{
		{"/.well-known/change-password", "/profile", http.StatusFound},
		{"/shopping-list", "/todo", http.StatusMovedPermanently},
	}
	for _, suffix := range []string{"", "/yaml", "/state", "/action", "/template", "/event", "/statistics", "/assist", "/debug"} {
		redirects = append(redirects,
			[3]any{"/developer-tools" + suffix, "/config/tools" + suffix, http.StatusMovedPermanently},
			[3]any{"/config/developer-tools" + suffix, "/config/tools" + suffix, http.StatusMovedPermanently})
	}
	for _, r := range redirects {
		if err := srv.RegisterRedirect(r[0].(string), r[1].(string), r[2].(int)); err != nil {
			return err
		}
	}
	local := f.hass.ConfigDir + "/www"
	if st, err := os.Stat(local); err == nil && st.IsDir() {
		d, err := httpapi.DirFS(local)
		if err != nil {
			return err
		}
		if err := srv.RegisterStaticDir("/local", d, !dev); err != nil {
			return err
		}
	}
	if err := srv.RegisterView(&httpapi.View{URL: "/manifest.json", Name: "manifestjson", NoAuth: true, CORSAllowed: true,
		Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
			return httpapi.WriteBody(w, r, http.StatusOK, "application/manifest+json", manifestJSON())
		}}}); err != nil {
		return err
	}
	return srv.RegisterView(&httpapi.View{URL: "/{path...}", Name: "frontend:index", NoAuth: true,
		Methods: map[string]httpapi.HandlerFunc{"GET": f.serveIndex}})
}

// serveIndex is IndexView: "/" and the panel URLs get the app shell.
func (f *Frontend) serveIndex(w http.ResponseWriter, r *http.Request) error {
	if p := r.PathValue("path"); p != "" {
		first, _, _ := strings.Cut(p, "/")
		if !f.HasPanel(first) {
			return &httpapi.StatusError{Code: http.StatusNotFound}
		}
	}
	if f.onboarded != nil && !f.onboarded() {
		w.Header().Set("Location", "/onboarding.html")
		w.WriteHeader(http.StatusFound)
		return nil
	}
	b, err := f.renderIndex()
	if err != nil {
		return err
	}
	return httpapi.WriteBody(w, r, http.StatusOK, "text/html; charset=utf-8", b)
}

func (f *Frontend) renderIndex() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.index != nil {
		return f.index, nil
	}
	src, err := readFile(f.fsys, "index.html")
	if err != nil {
		return nil, err
	}
	t, err := template.NewEnv().Compile(string(src))
	if err != nil {
		return nil, err
	}
	// shortcut: extra_module_url / extra_js_url_es5 come from YAML (stage 3).
	out, err := t.Render(map[string]any{"theme_color": defaultThemeColor,
		"extra_modules": pyval.NewList(), "extra_js_es5": pyval.NewList()}, nil)
	if err != nil {
		return nil, err
	}
	if !f.dev {
		f.index = []byte(out)
	}
	return []byte(out), nil
}

// manifestJSON is MANIFEST_JSON.json: sorted keys. The theme color only
// changes with a YAML theme, which hago does not load yet.
func manifestJSON() []byte {
	icon := func(kind string, size int) *pyval.Dict {
		s := pyval.Str(int64(size))
		return pyval.DictOf("purpose", kind, "sizes", s+"x"+s, "src", "/static/icons/"+map[string]string{
			"any": "favicon-", "maskable": "maskable_icon-"}[kind]+s+"x"+s+".png", "type", "image/png")
	}
	icons := pyval.NewList()
	for _, s := range []int{192, 384, 512, 1024} {
		icons.Items = append(icons.Items, icon("any", s))
	}
	for _, s := range []int{48, 72, 96, 128, 192, 384, 512} {
		icons.Items = append(icons.Items, icon("maskable", s))
	}
	b, _ := pyval.Orjson(pyval.DictOf(
		"background_color", "#FFFFFF",
		"description", "Home automation platform that puts local control and privacy first.",
		"dir", "ltr", "display", "standalone", "icons", icons, "id", "/?homescreen=1",
		"lang", "en-US", "name", "Home Assistant", "prefer_related_applications", true,
		"related_applications", pyval.NewList(pyval.DictOf("id", "io.homeassistant.companion.android", "platform", "play")),
		"screenshots", pyval.NewList(pyval.DictOf("sizes", "413x792", "src", "/static/images/screenshots/screenshot-1.png", "type", "image/png")),
		"short_name", "Home Assistant", "start_url", "/?homescreen=1", "theme_color", defaultThemeColor,
	))
	return b
}

// registerServices registers set_theme and reload_themes (admin services).
func (f *Frontend) registerServices(am *auth.Manager) {
	selected := func(v any) (any, error) {
		s, _ := v.(string)
		if s == DefaultTheme || s == ValueNoTheme {
			return s, nil
		}
		f.mu.Lock()
		_, ok := f.themes.GetStr(s)
		f.mu.Unlock()
		if !ok {
			return nil, schema.Errorf("Theme " + pyval.Str(v) + " not found")
		}
		return s, nil
	}
	setTheme := schema.All(schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("name"), selected),
		schema.F(schema.Exclusive("name_dark", "dark_modes"), selected),
		schema.F(schema.Exclusive("mode", "dark_modes"), schema.In("dark", "light")),
	).Validate, schema.AtLeastOneKey("name", "name_dark"))
	f.hass.Services.Register(Domain, "set_theme", &core.Service{
		Schema: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := setTheme(d)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: adminOnly(am, func(call *core.ServiceCall) error { f.setTheme(call.Data); return nil }),
	})
	f.hass.Services.Register(Domain, "reload_themes", &core.Service{
		Handler: adminOnly(am, func(*core.ServiceCall) error {
			// shortcut: themes come from YAML (stage 3); reloading finds none.
			f.mu.Lock()
			f.themes = pyval.NewDict()
			if !f.themeExists(f.defaultTheme) {
				f.defaultTheme = DefaultTheme
			}
			if s, ok := f.defaultDark.(string); ok && !f.themeExists(s) {
				f.defaultDark = nil
			}
			f.mu.Unlock()
			return f.hass.Bus.Fire(eventThemesUpdated, nil, core.OriginLocal, nil)
		}),
	})
}

// adminOnly is async_register_admin_service's check of the calling user.
func adminOnly(am *auth.Manager, fn func(*core.ServiceCall) error) core.ServiceHandler {
	return func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
		if uid := call.Context.UserID; uid != "" {
			u := am.User(uid)
			if u == nil {
				return nil, &core.Unauthorized{Context: call.Context, UserID: uid} // UnknownUser
			}
			if !u.IsAdmin() {
				return nil, &core.Unauthorized{Context: call.Context}
			}
		}
		return nil, fn(call)
	}
}

// setTheme is _set_theme.
func (f *Frontend) setTheme(data *pyval.Dict) {
	f.mu.Lock()
	update := func(theme string, light bool) {
		var to any = theme
		if theme == ValueNoTheme {
			to = nil
			if light {
				to = DefaultTheme
			}
		}
		if light {
			f.defaultTheme = to.(string)
		} else {
			f.defaultDark = to
		}
	}
	name, _ := data.GetStr("name")
	_, hasMode := data.GetStr("mode")
	if s, ok := name.(string); ok && hasMode {
		mode, _ := data.GetStr("mode")
		update(s, mode == "light")
	} else {
		if s, _ := name.(string); s != "" {
			update(s, true)
		}
		if v, _ := data.GetStr("name_dark"); v != nil && v != "" {
			update(v.(string), false)
		}
	}
	f.mu.Unlock()
	f.themesStore.DelaySave(func() any {
		f.mu.Lock()
		defer f.mu.Unlock()
		return pyval.DictOf(keyDefaultTheme, f.defaultTheme, keyDefaultDark, f.defaultDark)
	}, themesSaveDelay)
	_ = f.hass.Bus.Fire(eventThemesUpdated, nil, core.OriginLocal, nil)
}
