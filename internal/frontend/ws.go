package frontend

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

func (f *Frontend) registerWS(ws *wsapi.API) {
	str := schema.Str
	strList := schema.All(schema.EnsureList, schema.ListOf(str))
	orNone := func(v schema.Validator) schema.Validator {
		return func(x any) (any, error) {
			if x == nil {
				return nil, nil
			}
			return v(x)
		}
	}
	for _, c := range []*wsapi.Command{
		{Type: "get_panels", Handler: f.wsGetPanels},
		{Type: "frontend/update_panel", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("url_path"), str),
			schema.F(schema.Optional("title"), orNone(schema.String)),
			schema.F(schema.Optional("icon"), orNone(schema.Icon)),
			schema.F(schema.Optional("require_admin"), orNone(schema.Boolean)),
			schema.F(schema.Optional("show_in_sidebar"), orNone(schema.Boolean)),
		}, Handler: f.wsUpdatePanel},
		{Type: "frontend/get_themes", Handler: f.wsGetThemes},
		{Type: "frontend/get_translations", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("language"), str),
			schema.F(schema.Required("category"), str),
			schema.F(schema.Optional("integration"), strList),
			schema.F(schema.Optional("config_flow"), schema.Bool),
		}, Handler: f.wsGetTranslations},
		{Type: "frontend/get_icons", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("category"), schema.InStr("conditions", "entity", "entity_component",
				"integration_category", "integration_connectivity", "services", "triggers")),
			schema.F(schema.Optional("integration"), strList),
		}, Handler: f.wsGetIcons},
		{Type: "frontend/get_version", Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			c.SendResult(m.ID, pyval.DictOf("version", Version))
			return nil
		}},
		{Type: "frontend/subscribe_extra_js", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			// No hago integration adds or removes extra JS URLs: none change.
			c.Subscribe(m.ID, func() {})
			c.SendResult(m.ID, nil)
			return nil
		}},
		{Type: "frontend/set_user_data", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("key"), str), schema.F(schema.Required("value"), nil),
		}, Handler: f.wsSetUserData},
		{Type: "frontend/get_user_data", Async: true, Fields: []schema.Field{
			schema.F(schema.Optional("key"), str),
		}, Handler: f.wsGetUserData},
		{Type: "frontend/subscribe_user_data", Async: true, Fields: []schema.Field{
			schema.F(schema.Optional("key"), str),
		}, Handler: f.wsSubscribeUserData},
		{Type: "frontend/set_system_data", Admin: true, Async: true, Fields: []schema.Field{
			schema.F(schema.Required("key"), str), schema.F(schema.Required("value"), nil),
		}, Handler: f.wsSetSystemData},
		{Type: "frontend/get_system_data", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("key"), str),
		}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			c.SendResult(m.ID, pyval.DictOf("value", f.systemStore.get(m.Str("key"))))
			return nil
		}},
		{Type: "frontend/subscribe_system_data", Async: true, Fields: []schema.Field{
			schema.F(schema.Required("key"), str),
		}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			key := m.Str("key")
			send := func() { c.SendEvent(m.ID, pyval.DictOf("value", f.systemStore.get(key))) }
			c.Subscribe(m.ID, f.systemStore.subscribe(key, send))
			send()
			c.SendResult(m.ID, nil)
			return nil
		}},
	} {
		ws.Register(c)
	}
}

func (f *Frontend) wsGetPanels(c *wsapi.Conn, m *wsapi.Msg) error {
	admin := c.User.IsAdmin()
	f.mu.Lock()
	out := pyval.NewDict()
	for _, p := range f.panels {
		v, _ := f.panelsConfig.GetStr(p.URLPath)
		override, _ := v.(*pyval.Dict)
		req := p.RequireAdmin
		if override != nil {
			if r, ok := override.GetStr("require_admin"); ok {
				req = pyval.Truthy(r)
			}
		}
		if !admin && req {
			continue
		}
		_ = out.Set(p.URLPath, p.response(override))
	}
	f.mu.Unlock()
	c.SendResult(m.ID, out)
	return nil
}

func (f *Frontend) wsUpdatePanel(c *wsapi.Conn, m *wsapi.Msg) error {
	url := m.Str("url_path")
	f.mu.Lock()
	if f.panelIndex(url) < 0 {
		f.mu.Unlock()
		c.SendError(m.ID, wsapi.ErrNotFound, "Panel not found")
		return nil
	}
	conf := pyval.NewDict()
	if v, ok := f.panelsConfig.GetStr(url); ok {
		if d, ok := v.(*pyval.Dict); ok {
			conf = d.Copy()
		}
	}
	for _, k := range []string{"title", "icon", "require_admin", "show_in_sidebar"} {
		if !m.Has(k) {
			continue
		}
		if v := m.Get(k); v == nil {
			conf.Delete(k)
		} else {
			_ = conf.Set(k, v)
		}
	}
	if conf.Len() > 0 {
		_ = f.panelsConfig.Set(url, conf)
	} else {
		f.panelsConfig.Delete(url)
	}
	f.mu.Unlock()
	f.panelsStore.DelaySave(func() any {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.panelsConfig.Copy()
	}, panelsSaveDelay)
	_ = f.hass.Bus.Fire(eventPanelsUpdated, nil, core.OriginLocal, nil)
	c.SendResult(m.ID, nil)
	return nil
}

func (f *Frontend) wsGetThemes(c *wsapi.Conn, m *wsapi.Msg) error {
	f.mu.Lock()
	res := pyval.DictOf("themes", f.themes.Copy(), "default_theme", f.defaultTheme, "default_dark_theme", f.defaultDark)
	f.mu.Unlock()
	c.SendResult(m.ID, res)
	return nil
}

func (f *Frontend) wsGetTranslations(c *wsapi.Conn, m *wsapi.Msg) error {
	category := m.Str("category")
	var comps []string
	switch {
	case m.Has("integration"):
		comps = pyval.Strings(m.Get("integration"))
	case m.Get("config_flow") == true:
		// shortcut: the domains hago has flows for (HA: every integration
		// with config_flow in its manifest).
		if f.flowDomains != nil {
			comps = f.flowDomains()
		}
	default:
		comps = f.topLevel()
		if category == "triggers" || category == "conditions" {
			comps = append(comps, metadata.VirtualAutomationDomains...)
		}
	}
	sort.Strings(comps)
	// shortcut: only English strings are embedded; every language gets them
	// (HA falls back to English per key).
	out := pyval.NewDict()
	var missing []string
	for _, d := range comps {
		if !metadata.Integration(d) {
			missing = append(missing, d)
			continue
		}
		for _, kv := range translations(d, category) {
			_ = out.Set(kv[0], kv[1])
		}
	}
	if len(missing) > 0 && f.translationsFallback != nil {
		if extra, err := f.translationsFallback(context.Background(), m.Str("language"), category, missing); err != nil {
			f.log.Debug("Sidecar translations fallback failed", "category", category, "error", err)
		} else if extra != nil {
			for i := range extra.Len() {
				k, v := extra.At(i)
				_ = out.Set(k, v)
			}
		}
	}
	c.SendResult(m.ID, pyval.DictOf("resources", out))
	return nil
}

type transCacheKey struct {
	domain, category string
}

var (
	stringsCache      sync.Map // string (domain) -> *pyval.Dict
	translationsCache sync.Map // transCacheKey -> [][2]any (only existing categories)
	iconsCache        sync.Map // string (domain) -> *pyval.Dict
)

func domainStrings(domain string) *pyval.Dict {
	if cached, ok := stringsCache.Load(domain); ok {
		return cached.(*pyval.Dict)
	}
	var strs *pyval.Dict
	if b, ok := metadata.File(domain, "strings.json"); ok {
		v, _ := pyval.FromJSON(b)
		strs, _ = v.(*pyval.Dict)
	}
	if strs == nil {
		strs = pyval.NewDict()
	}
	if _, ok := strs.GetStr("title"); !ok {
		if b, ok := metadata.File(domain, "manifest.json"); ok {
			v, _ := pyval.FromJSON(b)
			if d, ok := v.(*pyval.Dict); ok {
				if name, ok := d.GetStr("name"); ok {
					_ = strs.Set("title", name)
				}
			}
		}
	}
	stringsCache.Store(domain, strs)
	return strs
}

// translations returns component.<domain>.<category>.* of a domain, from
// its embedded strings (translations/en.json), the title defaulting to
// the integration name.
func translations(domain, category string) [][2]any {
	key := transCacheKey{domain: domain, category: category}
	if cached, ok := translationsCache.Load(key); ok {
		return cached.([][2]any)
	}
	v, ok := domainStrings(domain).GetStr(category)
	if !ok {
		return nil
	}
	prefix := "component." + domain + "." + category
	var out [][2]any
	var flatten func(prefix string, v any)
	flatten = func(prefix string, v any) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			out = append(out, [2]any{prefix, v})
			return
		}
		for i := range d.Len() {
			k, val := d.At(i)
			flatten(prefix+"."+pyval.Str(k), val)
		}
	}
	flatten(prefix, v)
	translationsCache.Store(key, out)
	return out
}

func domainIcons(domain string) *pyval.Dict {
	if cached, ok := iconsCache.Load(domain); ok {
		return cached.(*pyval.Dict)
	}
	var icons *pyval.Dict
	if b, ok := metadata.File(domain, "icons.json"); ok {
		v, _ := pyval.FromJSON(b)
		icons, _ = v.(*pyval.Dict)
	}
	iconsCache.Store(domain, icons)
	return icons
}

func (f *Frontend) wsGetIcons(c *wsapi.Conn, m *wsapi.Msg) error {
	category := m.Str("category")
	comps := pyval.Strings(m.Get("integration"))
	if len(comps) == 0 {
		comps = f.topLevel()
		if category == "triggers" || category == "conditions" {
			comps = append(comps, metadata.VirtualAutomationDomains...)
		}
	}
	sort.Strings(comps)
	out := pyval.NewDict()
	var missing []string
	for _, d := range comps {
		if !metadata.Integration(d) {
			missing = append(missing, d)
			continue
		}
		icons := domainIcons(d)
		if icons == nil {
			continue
		}
		res, ok := icons.GetStr(category)
		if !ok || !pyval.Truthy(res) {
			continue
		}
		if category == "services" {
			res = shorthandServiceIcons(res)
		}
		_ = out.Set(d, res)
	}
	if len(missing) > 0 && f.iconsFallback != nil {
		if extra, err := f.iconsFallback(context.Background(), category, missing); err != nil {
			f.log.Debug("Sidecar icons fallback failed", "category", category, "error", err)
		} else if extra != nil {
			for i := range extra.Len() {
				k, v := extra.At(i)
				_ = out.Set(k, v)
			}
		}
	}
	c.SendResult(m.ID, pyval.DictOf("resources", out))
	return nil
}

// shorthandServiceIcons is convert_shorthand_service_icon over a domain.
func shorthandServiceIcons(v any) any {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return v
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, val := d.At(i)
		if s, ok := val.(string); ok {
			val = pyval.DictOf("service", s)
		}
		_ = out.Set(k, val)
	}
	return out
}

func (f *Frontend) userStore(userID string) (*dataStore, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.userStores[userID]; ok {
		return s, nil
	}
	s := newDataStore(f.hass, "frontend.user_data_"+userID, 0)
	if err := s.load(); err != nil {
		return nil, err
	}
	f.userStores[userID] = s
	return s, nil
}

func (f *Frontend) wsSetUserData(c *wsapi.Conn, m *wsapi.Msg) error {
	s, err := f.userStore(c.User.ID)
	if err != nil {
		return err
	}
	if err := s.set(m.Str("key"), m.Get("value")); err != nil {
		return err
	}
	c.SendResult(m.ID, nil)
	return nil
}

func (f *Frontend) wsGetUserData(c *wsapi.Conn, m *wsapi.Msg) error {
	s, err := f.userStore(c.User.ID)
	if err != nil {
		return err
	}
	c.SendResult(m.ID, pyval.DictOf("value", s.value(m)))
	return nil
}

func (f *Frontend) wsSubscribeUserData(c *wsapi.Conn, m *wsapi.Msg) error {
	s, err := f.userStore(c.User.ID)
	if err != nil {
		return err
	}
	var key any // nil: every key
	if m.Has("key") {
		key = m.Str("key")
	}
	send := func() { c.SendEvent(m.ID, pyval.DictOf("value", s.value(m))) }
	c.Subscribe(m.ID, s.subscribe(key, send))
	send()
	c.SendResult(m.ID, nil)
	return nil
}

func (f *Frontend) wsSetSystemData(c *wsapi.Conn, m *wsapi.Msg) error {
	if err := f.systemStore.set(m.Str("key"), m.Get("value")); err != nil {
		return err
	}
	c.SendResult(m.ID, nil)
	return nil
}

// dataStore is UserStore / SystemStore: a JSON object in storage with
// per-key subscriptions (key nil: every change). delay 0 saves at once.
type dataStore struct {
	store *storage.Store
	delay time.Duration

	mu   sync.Mutex
	data *pyval.Dict
	subs map[any][]*func()
}

func newDataStore(h *core.Hass, key string, delay time.Duration) *dataStore {
	return &dataStore{store: storage.New(h, 1, 1, key, storage.Options{}), delay: delay, subs: map[any][]*func(){}}
}

func (s *dataStore) load() error {
	v, err := s.store.Load()
	if err != nil {
		return err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	s.data = d
	return nil
}

func (s *dataStore) get(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, _ := s.data.GetStr(key)
	return v
}

// value is data.get(key) if "key" in msg else data.
func (s *dataStore) value(m *wsapi.Msg) any {
	if m.Has("key") {
		return s.get(m.Str("key"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Copy()
}

func (s *dataStore) set(key string, value any) error {
	s.mu.Lock()
	_ = s.data.Set(key, value)
	snapshot := s.data.Copy()
	cbs := append(append([]*func(){}, s.subs[nil]...), s.subs[key]...)
	s.mu.Unlock()
	if s.delay == 0 {
		if err := s.store.Save(snapshot); err != nil {
			return err
		}
	} else {
		s.store.DelaySave(func() any {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.data.Copy()
		}, s.delay)
	}
	for _, cb := range cbs {
		(*cb)()
	}
	return nil
}

func (s *dataStore) subscribe(key any, fn func()) func() {
	p := &fn
	s.mu.Lock()
	s.subs[key] = append(s.subs[key], p)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, q := range s.subs[key] {
			if q == p {
				s.subs[key] = append(s.subs[key][:i], s.subs[key][i+1:]...)
				break
			}
		}
	}
}

// SystemData returns a frontend.system_data item.
func (f *Frontend) SystemData(key string) any { return f.systemStore.get(key) }

// SetSystemData sets a frontend.system_data item.
func (f *Frontend) SetSystemData(key string, value any) error { return f.systemStore.set(key, value) }
