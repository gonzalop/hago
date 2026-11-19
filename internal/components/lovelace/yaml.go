package lovelace

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
)

const (
	modeYAML = "yaml"
	// configFile is LOVELACE_CONFIG_FILE, the default YAML dashboard.
	configFile = "ui-lovelace.yaml"
)

// urlSlug is _validate_url_slug.
func urlSlug(v any) (any, error) {
	if v == nil {
		return nil, schema.Errorf("Slug should not be None")
	}
	s := pyval.Str(v)
	if s != Domain && !strings.Contains(s, "-") {
		return nil, schema.Errorf("Url path needs to contain a hyphen (-)")
	}
	if slg := slug.Slugify(s, "-"); slg != s {
		return nil, schema.Errorf("invalid slug " + s + " (try " + slg + ")")
	}
	return s, nil
}

// yamlDashboardSchema is YAML_DASHBOARD_SCHEMA.
var yamlDashboardSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Default("require_admin", false), boolean),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Required("title"), str),
	schema.F(schema.Default("show_in_sidebar", true), boolean),
	schema.F(schema.Required("mode"), schema.Literal(modeYAML)),
	schema.F(schema.Required("filename"), schema.Path),
)

var sectionSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Default("resource_mode", modeStorage), schema.All(schema.Lower, schema.In(modeYAML, modeStorage))),
	schema.F(schema.Optional("dashboards"), schema.SlugKeysBy(urlSlug, yamlDashboardSchema.Validate)),
	schema.F(schema.Optional("resources"), schema.ListOf(resourceSchema.Validate)),
)

// ConfigSchema is CONFIG_SCHEMA: it validates the lovelace section of a
// configuration.yaml and returns it. The removed mode option is logged
// to logErr (with near, the "near file:line " of a mapping) and dropped.
func ConfigSchema(logErr func(string), near func(any) string) schema.Validator {
	return func(c any) (any, error) {
		sec, _ := c.(*pyval.Dict).GetStr(Domain)
		if sec == nil {
			sec = pyval.NewDict()
		}
		if d, ok := sec.(*pyval.Dict); ok {
			if _, ok := d.GetStr("mode"); ok {
				logErr("The 'mode' option " + near(d) + "has been removed, please remove it from your configuration")
				d.Delete("mode") // HA pops it from the loaded config
			}
		}
		out, err := sectionSchema.Validate(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
}

// Near is cv._deprecated_or_removed's "near <file>:<line> " for a
// mapping of c.
func Near(c *config.Config) func(any) string {
	return func(v any) string {
		if p, ok := c.Refs.Of(v); ok {
			return "near " + p.File + ":" + pyval.Str(int64(p.Line)) + " "
		}
		return ""
	}
}

// loadYAMLDict is load_yaml_dict with the config dir's secrets.
func loadYAMLDict(configDir, file string) (*pyval.Dict, error) {
	l := &hayaml.Loader{ConfigDir: configDir}
	v, err := l.LoadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errConfigNotFound
	}
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	if v.Kind == hayaml.Null {
		return pyval.NewDict(), nil
	}
	if v.Kind != hayaml.Map {
		return nil, &core.HomeAssistantError{Msg: "YAML file " + file + " does not contain a dict"}
	}
	py, err := hayaml.ToPy(v, hayaml.NewRefs())
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	return py.(*pyval.Dict), nil
}

// yamlConfig is LovelaceYAML._load_config: the file, cached until it
// changes on disk (or force); a reload after the first fires
// lovelace_updated.
func (d *dashboard) yamlConfig(force bool) (*pyval.Dict, error) {
	d.mu.Lock()
	if !force && d.cache != nil && d.cache.Len() > 0 {
		if st, err := os.Stat(d.yamlPath); err == nil && d.cachedAt.After(st.ModTime()) {
			c := d.cache
			d.mu.Unlock()
			return c, nil
		}
	}
	updated := d.cache != nil
	d.mu.Unlock()
	c, err := loadYAMLDict(d.hass.ConfigDir, d.yamlPath)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.cache, d.cachedAt = c, time.Now()
	d.mu.Unlock()
	if updated {
		d.updated()
	}
	return c, nil
}

func newYAMLDashboard(h *core.Hass, urlPath any, conf *pyval.Dict) *dashboard {
	file := configFile
	d := &dashboard{hass: h, urlPath: urlPath}
	if conf != nil {
		file = pyval.Str(get(conf, "filename"))
		d.item = withURL(conf, urlPath.(string))
	}
	d.yamlPath = filepath.Join(h.ConfigDir, file)
	return d
}

// translated is a HomeAssistantError with a lovelace translation key.
type translated string

func (e translated) Error() string { return core.Translate(Domain, "exceptions", string(e), nil) }

func (e translated) Translation() *core.Translation {
	return &core.Translation{Domain: Domain, Key: string(e)}
}

// yamlResources is create_yaml_resource_col: the YAML resources, else
// those of ui-lovelace.yaml (with a warning).
func (l *Lovelace) yamlResources(res any) *pyval.List {
	if res == nil {
		if conf, err := newYAMLDashboard(l.hass, nil, nil).yamlConfig(false); err == nil {
			if r, ok := conf.GetStr("resources"); ok {
				l.log.Warn("Resources need to be specified in your configuration.yaml. Please see the docs")
				res = r
			}
		}
	}
	list, _ := res.(*pyval.List)
	if list == nil {
		return pyval.NewList()
	}
	l.warnMissingLocal(list)
	return list
}

// warnMissingLocal is _async_warn_missing_local_resources.
func (l *Lovelace) warnMissingLocal(res *pyval.List) {
	for _, r := range res.Items {
		d, ok := r.(*pyval.Dict)
		if !ok {
			continue
		}
		u, _ := d.GetStr("url")
		s, ok := u.(string)
		if !ok || s == "" {
			continue
		}
		parts, err := url.Parse(s)
		if err != nil || parts.Scheme != "" || parts.Host != "" {
			continue
		}
		p := path.Clean(parts.Path)
		if !strings.HasPrefix(p, "/local/") {
			continue
		}
		file := filepath.Join(l.hass.ConfigDir, "www", strings.TrimLeft(strings.TrimPrefix(p, "/local/"), "/"))
		if st, err := os.Stat(file); err != nil || !st.Mode().IsRegular() {
			l.log.Warn("Lovelace resource " + s + " was not found at " + file + " (file and folder names are case sensitive)")
		}
	}
}

// reloadResources is _reload_resources_service_handler.
func (l *Lovelace) reloadResources(*core.ServiceCall) error {
	if l.resourceMode != modeYAML {
		return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "resources_not_yaml_mode"}
	}
	c, err := l.loadYAML()
	if err != nil {
		return translated("failed_to_reload")
	}
	v, ok := c.Process(l.log, Domain, ConfigSchema(func(m string) { l.log.Error(m) }, Near(c)))
	if !ok {
		return &core.HomeAssistantError{Msg: "Config validation failed"}
	}
	res, _ := v.(*pyval.Dict).GetStr("resources")
	list := l.yamlResources(res)
	l.resMu.Lock()
	l.yamlRes = list
	l.resMu.Unlock()
	return nil
}
