// Package lovelace is the lovelace component (components/lovelace): the
// default dashboard, the YAML dashboards, the dashboards and resources
// collections (or YAML resources) and the lovelace/* websocket commands.
package lovelace

import (
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "lovelace"

const (
	defaultIcon    = "mdi:view-dashboard"
	eventUpdated   = "lovelace_updated"
	modeStorage    = "storage"
	resourceTypeWS = "res_type"
)

// errConfigNotFound is ConfigNotFound.
var errConfigNotFound = errors.New("config not found")

// Options configure Setup.
type Options struct {
	Auth     *auth.Manager
	WS       *wsapi.API
	Frontend *frontend.Frontend
	Log      *slog.Logger
	// Config is the validated lovelace section (ConfigSchema); nil is
	// the defaults.
	Config *pyval.Dict
	// LoadYAML loads configuration.yaml, for reload_resources.
	LoadYAML func() (*config.Config, error)
}

// Lovelace is the set-up component.
type Lovelace struct {
	hass *core.Hass
	fe   *frontend.Frontend
	log  *slog.Logger

	mu    sync.Mutex
	def   *dashboard            // the default dashboard (url_path None)
	named map[string]*dashboard // by url_path
	order []string              // named, in registration order

	dashboards *collection.Collection
	resources  *collection.Collection
	resLoaded  bool
	resMu      sync.Mutex

	resourceMode string
	yamlRes      *pyval.List // the resources in resource_mode yaml
	loadYAML     func() (*config.Config, error)
}

// dashboard is LovelaceStorage, or LovelaceYAML when yamlPath is set.
type dashboard struct {
	hass     *core.Hass
	urlPath  any         // string or nil (the default dashboard)
	item     *pyval.Dict // the collection item or YAML config plus url_path; nil for the default
	store    *storage.Store
	yamlPath string

	mu       sync.Mutex
	data     *pyval.Dict // {"config": ...}; nil until loaded
	cache    *pyval.Dict // the YAML file, loaded at cachedAt
	cachedAt time.Time
}

func newDashboard(h *core.Hass, item *pyval.Dict) *dashboard {
	d := &dashboard{hass: h}
	key := Domain
	if item != nil {
		url, _ := item.GetStr("url_path")
		id, _ := item.GetStr("id")
		d.urlPath, d.item = url, item
		key = "lovelace." + pyval.Str(id)
	}
	d.store = storage.New(h, 1, 1, key, storage.Options{})
	return d
}

// load returns {"config": ...}, reading the store once.
func (d *dashboard) load() (*pyval.Dict, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.data != nil {
		return d.data, nil
	}
	v, err := d.store.Load()
	if err != nil {
		return nil, err
	}
	data, _ := v.(*pyval.Dict)
	if data == nil || data.Len() == 0 {
		data = pyval.DictOf("config", nil)
	}
	d.data = data
	return data, nil
}

// config is async_load / async_json.
func (d *dashboard) config(force bool) (any, error) {
	if d.yamlPath != "" {
		return d.yamlConfig(force)
	}
	data, err := d.load()
	if err != nil {
		return nil, err
	}
	d.mu.Lock() // save sets "config" under the lock
	c, _ := data.GetStr("config")
	d.mu.Unlock()
	if c == nil {
		return nil, errConfigNotFound
	}
	return c, nil
}

var errNotSupported = &core.HomeAssistantError{Msg: "Not supported"}

func (d *dashboard) save(config any) error {
	if d.yamlPath != "" {
		return errNotSupported
	}
	data, err := d.load()
	if err != nil {
		return err
	}
	d.mu.Lock()
	_ = data.Set("config", config)
	snapshot := data.Copy()
	d.mu.Unlock()
	d.updated()
	return d.store.Save(snapshot)
}

func (d *dashboard) delete() error {
	if d.yamlPath != "" {
		return errNotSupported
	}
	if err := d.store.Remove(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	d.mu.Lock()
	d.data = nil
	d.mu.Unlock()
	d.updated()
	return nil
}

func (d *dashboard) updated() {
	_ = d.hass.Bus.Fire(eventUpdated, pyval.DictOf("url_path", d.urlPath), core.OriginLocal, nil)
}

// Setup sets up the component (async_setup).
func Setup(h *core.Hass, o Options) (*Lovelace, error) {
	if o.Log == nil {
		o.Log = h.Log
	}
	conf := o.Config
	if conf == nil {
		conf = pyval.DictOf("resource_mode", modeStorage)
	}
	l := &Lovelace{hass: h, fe: o.Frontend, log: o.Log, named: map[string]*dashboard{},
		resourceMode: pyval.Str(get(conf, "resource_mode")), loadYAML: o.LoadYAML}
	l.def = newDashboard(h, nil)
	yamlRes, hasRes := conf.GetStr("resources")
	if l.resourceMode == modeYAML {
		l.yamlRes = l.yamlResources(yamlRes)
		l.registerYAMLResources(o.WS)
	} else {
		if hasRes {
			l.log.Warn("Lovelace is running in storage mode. Define resources via user interface")
		}
		l.setupResources(o.WS)
	}
	l.registerWS(o.WS)
	o.Auth.RegisterAdminService(Domain, "reload_resources", nil, l.reloadResources)
	yamlDashboards, _ := get(conf, "dashboards").(*pyval.Dict)
	if yamlDashboards == nil {
		yamlDashboards = pyval.NewDict()
	}
	for i := range yamlDashboards.Len() {
		k, v := yamlDashboards.At(i)
		url := k.(string)
		item := v.(*pyval.Dict)
		l.named[url] = newYAMLDashboard(h, url, item)
		l.order = append(l.order, url)
		if err := l.registerPanel(url, item, modeYAML, false); err != nil {
			l.log.Warn("Panel url path " + url + " is not unique")
		}
	}
	l.dashboards = collection.New(storage.New(h, 1, 1, "lovelace_dashboards", storage.Options{}), collection.Hooks{
		Create: l.createDashboard, SuggestedID: func(d *pyval.Dict) string { return pyval.Str(get(d, "url_path")) },
		Update: updateDashboard,
	}, nil)
	l.dashboards.Listen(l.dashboardChanged)
	if err := l.dashboards.Load(); err != nil {
		return nil, err
	}
	// A YAML dashboard at the default url_path replaces the default storage dashboard.
	if _, ok := yamlDashboards.GetStr(Domain); !ok {
		if err := l.migrateDefault(); err != nil {
			return nil, err
		}
	}
	if err := l.ensureDefaultPanel(); err != nil {
		return nil, err
	}
	l.dashboards.Register(o.WS, collection.WS{Prefix: "lovelace/dashboards", Model: "dashboard",
		CreateFields: dashboardCreateFields, UpdateFields: dashboardUpdateFields,
		List: &wsapi.Command{Handler: l.wsListDashboards}})
	return l, nil
}

// CreateMapDashboard is _create_map_dashboard, which onboarding runs when
// it completes.
func (l *Lovelace) CreateMapDashboard(title string) {
	if _, err := l.dashboards.Create(pyval.DictOf("allow_single_word", true, "icon", "mdi:map", "title", title,
		"url_path", "map")); err != nil {
		l.log.Error("Error creating the map dashboard", "err", err)
		return
	}
	l.mu.Lock()
	d := l.named["map"]
	l.mu.Unlock()
	if d != nil {
		if err := d.save(pyval.DictOf("strategy", pyval.DictOf("type", "map"))); err != nil {
			l.log.Error("Error saving the map dashboard", "err", err)
		}
	}
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

func (l *Lovelace) ensureDefaultPanel() error {
	if l.fe.HasPanel(Domain) {
		return nil
	}
	return l.fe.RegisterPanel(frontend.Panel{ComponentName: Domain, DefaultVisible: true, ShowInSidebar: true}, false)
}

// registerPanel is _register_panel.
func (l *Lovelace) registerPanel(urlPath string, item *pyval.Dict, mode string, update bool) error {
	title := pyval.Str(get(item, "title"))
	icon := defaultIcon
	if v, ok := item.GetStr("icon"); ok {
		icon = pyval.Str(v)
	}
	return l.fe.RegisterPanel(frontend.Panel{
		ComponentName: Domain, URLPath: urlPath, Title: &title, Icon: &icon, DefaultVisible: true,
		Config: pyval.DictOf("mode", mode), RequireAdmin: pyval.Truthy(get(item, "require_admin")),
		ShowInSidebar: pyval.Truthy(get(item, "show_in_sidebar")),
	}, update)
}

// dashboardChanged is storage_dashboard_changed.
func (l *Lovelace) dashboardChanged(ch collection.Change) func() {
	url := pyval.Str(get(ch.Item, "url_path"))
	switch ch.Type {
	case collection.Removed:
		l.fe.RemovePanel(url)
		l.mu.Lock()
		d := l.named[url]
		delete(l.named, url)
		l.order = removeStr(l.order, url)
		l.mu.Unlock()
		// After HA's await of the store removal.
		return func() {
			if d != nil {
				if err := d.delete(); err != nil {
					l.log.Error("Error deleting dashboard", "url_path", url, "err", err)
				}
			}
			if url == Domain {
				_ = l.ensureDefaultPanel()
			}
		}
	case collection.Added:
		l.mu.Lock()
		if _, ok := l.named[url]; ok {
			l.mu.Unlock()
			l.log.Warn("Cannot register panel at " + url + ", it is already defined")
			return nil
		}
		l.named[url] = newDashboard(l.hass, withURL(ch.Item, url))
		l.order = append(l.order, url)
		l.mu.Unlock()
	default:
		l.mu.Lock()
		if d := l.named[url]; d != nil {
			d.item = withURL(ch.Item, url)
		}
		l.mu.Unlock()
	}
	if err := l.registerPanel(url, ch.Item, modeStorage, ch.Type == collection.Updated); err != nil {
		l.log.Warn("Failed to " + ch.Type + " panel " + url + " from storage")
	}
	return nil
}

func withURL(item *pyval.Dict, url string) *pyval.Dict {
	d := item.Copy()
	_ = d.Set("url_path", url)
	return d
}

func removeStr(s []string, x string) []string {
	for i, v := range s {
		if v == x {
			return append(s[:i:i], s[i+1:]...)
		}
	}
	return s
}

var (
	boolean = schema.Boolean
	str     = schema.String

	// dashboardCreateFields is STORAGE_DASHBOARD_CREATE_FIELDS.
	dashboardCreateFields = []schema.Field{
		schema.F(schema.Default("require_admin", false), boolean),
		schema.F(schema.Optional("icon"), schema.Icon),
		schema.F(schema.Required("title"), str),
		schema.F(schema.Default("show_in_sidebar", true), boolean),
		schema.F(schema.Required("url_path"), str),
		schema.F(schema.Default("mode", modeStorage), schema.Literal(modeStorage)),
		schema.F(schema.Optional("allow_single_word"), schema.Bool),
	}
	// dashboardUpdateFields is STORAGE_DASHBOARD_UPDATE_FIELDS.
	dashboardUpdateFields = []schema.Field{
		schema.F(schema.Optional("require_admin"), boolean),
		schema.F(schema.Optional("icon"), schema.Any(schema.Icon, schema.Literal(nil))),
		schema.F(schema.Optional("title"), str),
		schema.F(schema.Optional("show_in_sidebar"), boolean),
	}
	dashboardCreateSchema = schema.NewDict(schema.PreventExtra, dashboardCreateFields...)
	dashboardUpdateSchema = schema.NewDict(schema.PreventExtra, dashboardUpdateFields...)
)

// createDashboard is DashboardsCollection._process_create_data.
func (l *Lovelace) createDashboard(data *pyval.Dict) (*pyval.Dict, error) {
	data = data.Copy()
	url := pyval.Str(get(data, "url_path"))
	single := pyval.Truthy(get(data, "allow_single_word"))
	data.Delete("allow_single_word")
	if !single && !strings.Contains(url, "-") {
		return nil, schema.Errorf("Url path needs to contain a hyphen (-)")
	}
	if l.fe.HasPanel(url) {
		return nil, &urlExists{url}
	}
	v, err := dashboardCreateSchema.Validate(data)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// urlExists is the url_already_exists HomeAssistantError.
type urlExists struct{ url string }

func (e *urlExists) Error() string {
	return core.Translate(Domain, "exceptions", "url_already_exists", map[string]string{"url": e.url})
}

func (e *urlExists) Translation() *core.Translation {
	return &core.Translation{Domain: Domain, Key: "url_already_exists", Placeholders: map[string]string{"url": e.url}}
}

// updateDashboard is DashboardsCollection._update_data.
func updateDashboard(item, data *pyval.Dict) (*pyval.Dict, error) {
	v, err := dashboardUpdateSchema.Validate(data)
	if err != nil {
		return nil, err
	}
	out := item.Copy()
	upd := v.(*pyval.Dict)
	for i := range upd.Len() {
		k, val := upd.At(i)
		_ = out.Set(k, val)
	}
	if ic, ok := out.GetStr("icon"); ok && ic == nil {
		out.Delete("icon")
	}
	return out, nil
}

// migrateDefault is _async_migrate_default_config: the default dashboard
// becomes the "lovelace" storage dashboard.
func (l *Lovelace) migrateDefault() error {
	for _, it := range l.dashboards.Items() {
		if get(it, "url_path") == Domain {
			return nil
		}
	}
	old := storage.New(l.hass, 1, 1, Domain, storage.Options{})
	v, err := old.Load()
	if err != nil {
		return err
	}
	oldData, _ := v.(*pyval.Dict)
	if oldData == nil || get(oldData, "config") == nil {
		return nil
	}
	l.log.Info("Migrating default lovelace config to dashboard entry")
	// shortcut: the title comes from onboarding's translations in HA;
	// hago has only the English default.
	if _, err := l.dashboards.Create(pyval.DictOf("allow_single_word", true, "icon", defaultIcon,
		"title", "Overview", "url_path", Domain, "require_admin", false, "show_in_sidebar", true)); err != nil {
		l.log.Error("Failed to create dashboard entry during migration", "err", err)
		return nil
	}
	l.mu.Lock()
	newDash := l.named[Domain]
	l.mu.Unlock()
	if v, err := newDash.store.Load(); err == nil && v == nil {
		if err := newDash.store.Save(oldData); err != nil {
			return err
		}
		if err := old.Remove(); err != nil {
			return err
		}
	} else {
		_ = os.Rename(old.Path(), old.Path()+"_old")
	}
	l.log.Info("Successfully migrated default lovelace config to dashboard entry")
	core, _ := l.fe.SystemData("core").(*pyval.Dict)
	if core == nil || get(core, "default_panel") == nil {
		upd := pyval.NewDict()
		if core != nil {
			upd = core.Copy()
		}
		_ = upd.Set("default_panel", Domain)
		return l.fe.SetSystemData("core", upd)
	}
	return nil
}

// resolve is _handle_errors' dashboard lookup.
func (l *Lovelace) resolve(m *wsapi.Msg) *dashboard {
	l.mu.Lock()
	defer l.mu.Unlock()
	url := m.Get("url_path")
	if url == nil {
		if d := l.named[Domain]; d != nil {
			return d
		}
		return l.def
	}
	return l.named[pyval.Str(url)]
}

func (l *Lovelace) withDashboard(fn func(*dashboard, *wsapi.Msg) (any, error)) wsapi.Handler {
	return func(c *wsapi.Conn, m *wsapi.Msg) error {
		d := l.resolve(m)
		if d == nil {
			c.SendError(m.ID, "config_not_found", "Unknown config specified: "+pyval.Str(m.Get("url_path")))
			return nil
		}
		res, err := fn(d, m)
		var ha interface{ Translation() *core.Translation }
		switch {
		case errors.Is(err, errConfigNotFound):
			c.SendError(m.ID, "config_not_found", "No config found.")
		case err != nil && (isHAError(err) || errors.As(err, &ha)):
			c.SendError(m.ID, "error", err.Error())
		case err != nil:
			return err
		default:
			c.SendResult(m.ID, res)
		}
		return nil
	}
}

func isHAError(err error) bool {
	ok, _ := wsapi.HAError(err)
	return ok
}

// strOrDict is probatio.Any(str, dict).
func strOrDict(v any) (any, error) {
	switch v.(type) {
	case string, *pyval.Dict:
		return v, nil
	}
	return nil, schema.Errorf("expected str or dict")
}

var urlPathField = schema.F(schema.Optional("url_path"), schema.Any(schema.Literal(nil), schema.String))

func (l *Lovelace) registerWS(ws *wsapi.API) {
	ws.Register(&wsapi.Command{Type: "lovelace/info", Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, pyval.DictOf("resource_mode", l.resourceMode))
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "lovelace/config", Async: true, Fields: []schema.Field{
		schema.F(schema.Default("force", false), schema.Bool), urlPathField,
	}, Handler: l.withDashboard(func(d *dashboard, m *wsapi.Msg) (any, error) { return d.config(pyval.Truthy(m.Get("force"))) })})
	ws.Register(&wsapi.Command{Type: "lovelace/config/save", Admin: true, Async: true, Fields: []schema.Field{
		schema.F(schema.Optional("config"), strOrDict), urlPathField,
	}, Handler: l.withDashboard(func(d *dashboard, m *wsapi.Msg) (any, error) {
		if !m.Has("config") {
			return nil, errors.New("KeyError: 'config'") // unknown_error, as in HA
		}
		return nil, d.save(m.Get("config"))
	})})
	ws.Register(&wsapi.Command{Type: "lovelace/config/delete", Admin: true, Async: true, Fields: []schema.Field{urlPathField},
		Handler: l.withDashboard(func(d *dashboard, _ *wsapi.Msg) (any, error) { return nil, d.delete() })})
}

// SystemHealthInfo is lovelace's system_health_info.
func (l *Lovelace) SystemHealthInfo() (*pyval.Dict, error) {
	var nres int
	if l.resourceMode == modeYAML {
		l.resMu.Lock()
		nres = len(l.yamlRes.Items)
		l.resMu.Unlock()
	} else {
		if err := l.ensureResources(); err != nil {
			return nil, err
		}
		nres = len(l.resources.Items())
	}
	l.mu.Lock()
	ds := []*dashboard{l.def}
	for _, url := range l.order {
		ds = append(ds, l.named[url])
	}
	l.mu.Unlock()
	info := pyval.DictOf("dashboards", int64(len(ds)), "resources", int64(nres))
	modes := map[string]bool{}
	for _, d := range ds {
		di, err := d.info()
		if err != nil {
			return nil, err
		}
		for i := range di.Len() {
			k, v := di.At(i)
			switch n, isInt := v.(int64); {
			case isInt:
				prev, _ := info.Get(k)
				p, _ := prev.(int64)
				_ = info.Set(k, p+n)
			case k == "mode":
				modes[v.(string)] = true
			default:
				_ = info.Set(k, v)
			}
		}
	}
	mode := "auto-gen" // MODE_AUTO
	if modes[modeStorage] {
		mode = modeStorage
	} else if modes[modeYAML] {
		mode = modeYAML
	}
	_ = info.Set("mode", mode)
	return info, nil
}

// info is async_get_info.
func (d *dashboard) info() (*pyval.Dict, error) {
	mode := modeStorage
	if d.yamlPath != "" {
		mode = modeYAML
	}
	c, err := d.config(false)
	switch {
	case errors.Is(err, errConfigNotFound) && d.yamlPath != "":
		return pyval.DictOf("mode", mode, "error", d.yamlPath+" not found"), nil
	case errors.Is(err, errConfigNotFound):
		return pyval.DictOf("mode", "auto-gen"), nil
	case err != nil:
		return nil, err
	}
	var views int
	if conf, ok := c.(*pyval.Dict); ok {
		if v, ok := conf.GetStr("views"); ok {
			views, _ = pyval.Len(v)
		}
	}
	return pyval.DictOf("mode", mode, "views", int64(views)), nil
}

func (l *Lovelace) wsListDashboards(c *wsapi.Conn, m *wsapi.Msg) error {
	l.mu.Lock()
	out := pyval.NewList()
	for _, url := range l.order {
		if d := l.named[url]; d != nil && d.item != nil {
			out.Items = append(out.Items, d.item)
		}
	}
	l.mu.Unlock()
	c.SendResult(m.ID, out)
	return nil
}
