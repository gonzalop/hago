// Package bootstrap brings an instance up from a config dir and down again
// (homeassistant.bootstrap, reduced to what hago has so far).
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/automation/trigger"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/analytics"
	"github.com/gonzalop/hago/internal/components/api"
	authcomp "github.com/gonzalop/hago/internal/components/auth"
	automationcomp "github.com/gonzalop/hago/internal/components/automation"
	awscomp "github.com/gonzalop/hago/internal/components/aws"
	"github.com/gonzalop/hago/internal/components/backup"
	"github.com/gonzalop/hago/internal/components/blueprint"
	"github.com/gonzalop/hago/internal/components/brands"
	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/commandline"
	configcomp "github.com/gonzalop/hago/internal/components/config"
	"github.com/gonzalop/hago/internal/components/counter"
	"github.com/gonzalop/hago/internal/components/derivative"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/diagnostics"
	"github.com/gonzalop/hago/internal/components/energy"
	"github.com/gonzalop/hago/internal/components/esphome"
	"github.com/gonzalop/hago/internal/components/fileupload"
	"github.com/gonzalop/hago/internal/components/filter"
	"github.com/gonzalop/hago/internal/components/generichygrostat"
	"github.com/gonzalop/hago/internal/components/genericthermostat"
	"github.com/gonzalop/hago/internal/components/group"
	"github.com/gonzalop/hago/internal/components/hardware"
	"github.com/gonzalop/hago/internal/components/history"
	"github.com/gonzalop/hago/internal/components/homeassistant"
	"github.com/gonzalop/hago/internal/components/homekitcontroller"
	"github.com/gonzalop/hago/internal/components/image"
	"github.com/gonzalop/hago/internal/components/inputboolean"
	"github.com/gonzalop/hago/internal/components/inputbutton"
	"github.com/gonzalop/hago/internal/components/inputdatetime"
	"github.com/gonzalop/hago/internal/components/inputnumber"
	"github.com/gonzalop/hago/internal/components/inputselect"
	"github.com/gonzalop/hago/internal/components/inputtext"
	"github.com/gonzalop/hago/internal/components/integration"
	"github.com/gonzalop/hago/internal/components/labs"
	"github.com/gonzalop/hago/internal/components/localcalendar"
	"github.com/gonzalop/hago/internal/components/logbook"
	"github.com/gonzalop/hago/internal/components/logger"
	"github.com/gonzalop/hago/internal/components/lovelace"
	"github.com/gonzalop/hago/internal/components/maptiles"
	"github.com/gonzalop/hago/internal/components/minmax"
	"github.com/gonzalop/hago/internal/components/mobileapp"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/network"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/nws"
	"github.com/gonzalop/hago/internal/components/onboarding"
	"github.com/gonzalop/hago/internal/components/persistentnotification"
	"github.com/gonzalop/hago/internal/components/person"
	"github.com/gonzalop/hago/internal/components/platforms"
	"github.com/gonzalop/hago/internal/components/prometheus"
	"github.com/gonzalop/hago/internal/components/repairs"
	"github.com/gonzalop/hago/internal/components/rest"
	"github.com/gonzalop/hago/internal/components/restcommand"
	scenecomp "github.com/gonzalop/hago/internal/components/scene"
	"github.com/gonzalop/hago/internal/components/schedule"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	"github.com/gonzalop/hago/internal/components/search"
	"github.com/gonzalop/hago/internal/components/selfupdate"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/shellcommand"
	"github.com/gonzalop/hago/internal/components/sidecar"
	"github.com/gonzalop/hago/internal/components/ssdp"
	"github.com/gonzalop/hago/internal/components/statistics"
	suncomp "github.com/gonzalop/hago/internal/components/sun"
	"github.com/gonzalop/hago/internal/components/switchasx"
	"github.com/gonzalop/hago/internal/components/systemhealth"
	"github.com/gonzalop/hago/internal/components/systemlog"
	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/components/tasmota"
	templatecomp "github.com/gonzalop/hago/internal/components/template"
	"github.com/gonzalop/hago/internal/components/thread"
	"github.com/gonzalop/hago/internal/components/threshold"
	"github.com/gonzalop/hago/internal/components/timer"
	"github.com/gonzalop/hago/internal/components/tod"
	tracecomp "github.com/gonzalop/hago/internal/components/trace"
	"github.com/gonzalop/hago/internal/components/trend"
	"github.com/gonzalop/hago/internal/components/tuyalocal"
	"github.com/gonzalop/hago/internal/components/utilitymeter"
	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/components/weather"
	"github.com/gonzalop/hago/internal/components/webhook"
	"github.com/gonzalop/hago/internal/components/wyzeapi"
	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/components/zone"
	"github.com/gonzalop/hago/internal/components/zwavejs"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/httpapi/httpws"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/recorder/recorderws"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

// VersionFile is the config dir's version marker (config.VERSION_FILE).
const VersionFile = ".HA_VERSION"

// Instance is a running hago core.
type Instance struct {
	// MQTT is the mqtt integration (nil when Offline).
	MQTT *mqtt.MQTT
	// ESPHome is the esphome integration (nil when Offline).
	ESPHome *esphome.ESPHome
	// ZWaveJS is the zwave_js integration (nil when Offline).
	ZWaveJS *zwavejs.ZWaveJS
	// Sidecar is the sidecar integration (nil when Offline).
	Sidecar *sidecar.Sidecar
	// MobileApp is the mobile_app integration (nil without HTTP).
	MobileApp *mobileapp.MobileApp
	// Backup is the backup integration (nil without HTTP).
	Backup *backup.Manager
	// Hardware is the hardware integration (nil without HTTP).
	Hardware *hardware.Hardware
	// Notifications are the persistent notifications (nil without HTTP).
	Notifications *persistentnotification.Notifications
	// SelfUpdate is the opt-in hago self-update entity (nil unless enabled).
	SelfUpdate *selfupdate.SelfUpdate
	// Zeroconf is the zeroconf discovery integration (nil unless HTTP and configured/default_config).
	Zeroconf *zeroconf.Zeroconf
	// Thread is the thread integration (nil without HTTP).
	Thread *thread.Thread
	// SSDP is the ssdp discovery integration (nil unless HTTP and configured/default_config).
	SSDP *ssdp.SSDP
	// Recorder is the recorder (nil unless Options.Recorder and the
	// config has recorder or default_config).
	Recorder   *recorder.Recorder
	Hass       *core.Hass
	Config     *coreconfig.Config
	Registries *registry.Registries
	Entities   *entity.Manager
	// ConfigEntries are the config entries.
	ConfigEntries *configentries.Manager
	// InstanceID is the core.uuid instance id.
	InstanceID string
	// Auth is the auth manager.
	Auth *auth.Manager
	// AuthComponent is the auth component (nil without HTTP).
	AuthComponent *authcomp.Component
	// HTTP is the HTTP server (nil unless Options.HTTP) and HTTPConfig its
	// config store.
	HTTP       *httpapi.Server
	HTTPConfig *httpapi.ConfigStore
	// Webhooks are the registered webhooks (nil without HTTP).
	Webhooks *webhook.Webhooks
	// WS is the websocket API and Frontend the frontend (nil without HTTP).
	WS       *wsapi.API
	Frontend *frontend.Frontend

	running time.Time
	// sensorStats is the sensor's recorder platform (for energy).
	sensorStats *sensor.RecorderPlatform
	stopReq     chan bool
}

// StopRequested delivers the homeassistant.stop (false) and restart (true)
// service calls; the caller stops the instance.
func (in *Instance) StopRequested() <-chan bool { return in.stopReq }

// Options configure Start.
type Options struct {
	ConfigDir string
	Log       *slog.Logger
	// LogLevel is Log's level, which logger.set_default_level changes.
	LogLevel *slog.LevelVar
	// Setup runs after the registries, core config and restore state are
	// loaded and before the instance starts: components and their
	// platforms are set up here.
	Setup func(*Instance) error
	// HTTP binds the HTTP server before Setup (so components can register
	// views) and serves once the instance has started.
	HTTP bool
	// HTTPListen overrides http.server_host/server_port when non-empty
	// (e.g. "unix:///run/hago/hago.sock", "tcp://127.0.0.1:8123", ":8123").
	HTTPListen string
	// HTTPListenMode sets the chmod mode for a unix:// socket (default 0660).
	HTTPListenMode fs.FileMode
	// FrontendDir serves a hass_frontend directory instead of the
	// embedded frontend.
	FrontendDir string
	// Clock and Timers replace the real ones (tests).
	Clock  core.Clock
	Timers core.Timers
	// Offline leaves out the integrations that reach the network (MQTT):
	// the exit check runs a copy of a real house's config dir.
	Offline bool
	// MQTTFake replaces the MQTT broker (tests).
	MQTTFake *mqtt.FakeBroker
	// Recorder sets up the recorder when the config has recorder or
	// default_config (needs HTTP, for its notifications).
	Recorder bool
	// MobileAppPush enables outbound HTTP requests to mobile_app cloud push
	// relays (disabled by default; local WS push still works when false).
	MobileAppPush bool
	// MobileAppPushHTTPClient overrides the HTTP client for mobile_app cloud push (tests).
	MobileAppPushHTTPClient *http.Client
	// DisableBackupScheduleJitter disables random startup jitter on scheduled
	// automatic backups when schedule.time is unset (useful in tests).
	DisableBackupScheduleJitter bool
	// HagoVersion and BuildDate identify this hago build in system_health and update.hago.
	HagoVersion string
	BuildDate   string
	// UpdateCheck enables opt-in release checking on update.hago (disabled by default).
	UpdateCheck bool
	// UpdateApply permits opt-in binary self-replacement when running writable under systemd.
	UpdateApply bool
	// UpdateReleaseURL, UpdateHTTPClient, and UpdateCheckInterval customize release checks (tests).
	UpdateReleaseURL    string
	UpdateHTTPClient    *http.Client
	UpdateCheckInterval time.Duration
}

// Start loads the config dir and starts the instance. The config dir is
// created if missing.
func Start(o Options) (*Instance, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if err := os.MkdirAll(o.ConfigDir, 0o755); err != nil {
		return nil, err
	}
	started := time.Now()
	logStore := systemlog.NewStore()
	o.Log = slog.New(systemlog.NewHandler(o.Log.Handler(), logStore))
	h := core.New(core.Options{ConfigDir: o.ConfigDir, Log: o.Log, Clock: o.Clock, Timers: o.Timers})
	yamlCfg, err := config.Load(o.ConfigDir, o.Log)
	if err != nil {
		return nil, err
	}
	entries := configentries.New(h, configentries.Options{Log: o.Log})
	if err := entries.Load(); err != nil {
		return nil, fmt.Errorf("loading %s: %w", configentries.StorageKey, err)
	}
	reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion, ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		return nil, err
	}
	script.Shared(h).SetEntities(reg.Entities)
	cfg := coreconfig.New(h, coreconfig.Options{Issues: reg.Issues})
	storage.SetCorruptHandler(h, func(ev storage.CorruptEvent) {
		issueDomain := "homeassistant"
		if dom, _, ok := strings.Cut(ev.Key, "."); ok && dom != "" && cfg.Components().Has(dom) {
			issueDomain = dom
		}
		_, _ = reg.Issues.GetOrCreate("homeassistant", "storage_corruption_"+ev.Key+"_"+ev.ISOTime, registry.IssueCreate{
			IsFixable:      true,
			IssueDomain:    &issueDomain,
			TranslationKey: "storage_corruption",
			IsPersistent:   true,
			Severity:       registry.SeverityCritical,
			TranslationPlaceholders: pyval.DictOf(
				"storage_key", ev.Key,
				"original_path", ev.OriginalPath,
				"corrupt_path", ev.CorruptPath,
				"error", ev.Err.Error(),
			),
		})
	})
	script.Shared(h).SetConfig(cfg)
	if err := processCoreConfig(cfg, yamlCfg, o.Log); err != nil {
		return nil, err
	}
	id, err := coreconfig.InstanceID(h)
	if err != nil {
		return nil, err
	}
	m := entity.NewManager(h, reg, entity.Options{Log: o.Log, Customize: cfg.Customize,
		IsAllowedPath: cfg.IsAllowedPath})
	if err := m.LoadRestoreState(false); err != nil {
		return nil, err
	}
	script.Shared(h).SetManager(m)
	loadYAML := func() (*config.Config, error) { return config.Load(o.ConfigDir, o.Log) }
	var notifySetupError func(component, link string)
	var in *Instance
	entries.Attach(configentries.Env{Registries: reg, Entities: m, AddComponent: cfg.Components().Add,
		Component: func(domain string) *entity.Component {
			if c := m.Component(domain); c != nil {
				return c
			}
			if domain == scenecomp.Domain {
				var am *auth.Manager
				if in != nil {
					am = in.Auth
				}
				scenecomp.SetupIntegration(scenecomp.IntegrationOptions{
					Entities: m, Auth: am, Load: loadYAML, NotifySetupError: notifySetupError,
				})
				cfg.Components().Add(scenecomp.HassDomain + "." + scenecomp.Domain)
				cfg.Components().Add(scenecomp.Domain)
				return m.Component(domain)
			}
			setup := platforms.Domains[domain]
			if setup == nil {
				return nil
			}
			c := setup(m)
			for _, d := range platforms.Dependencies[domain] {
				cfg.Components().Add(d)
			}
			cfg.Components().Add(domain)
			return c
		}})
	// Only stamp the dir once hago has shown it can read it.
	if err := upgradeVersionFile(h); err != nil {
		return nil, err
	}
	in = &Instance{Hass: h, Config: cfg, Registries: reg, Entities: m, ConfigEntries: entries, InstanceID: id,
		stopReq: make(chan bool, 1)}
	// shortcut: auth_mfa_modules from configuration.yaml is validated but
	// not used yet.
	am, err := auth.New(h, auth.Options{
		Lookup:    auth.RegistryLookup(reg),
		Providers: cfg.AuthProviders(),
		TrustedProxies: func() []netip.Prefix {
			if in.HTTP == nil {
				return nil
			}
			return in.HTTP.TrustedProxies()
		},
	})
	if err != nil {
		return nil, err
	}
	in.Auth = am
	m.SetUserLookup(func(uid string) (bool, bool, func(string) bool) {
		u := am.User(uid)
		if u == nil {
			return false, false, nil
		}
		p := u.Permissions()
		return true, u.IsAdmin(), func(id string) bool { return p.CheckEntity(id, auth.PolicyControl) }
	})
	if o.HTTP {
		notifications := persistentnotification.New(h)
		in.Notifications = notifications
		notifySetupError = notifications.NotifySetupError
		yamlCfg.NotifySetupError = notifications.NotifySetupError
		if o.Recorder {
			in.Recorder, in.sensorStats = setupRecorder(h, yamlCfg, o.Log, notifications, am, m, reg.Issues)
		}
		// An invalid http: section is notified as HA's recovery mode does.
		httpYAML, httpOK := yamlCfg.ProcessSetup(o.Log, httpapi.Domain, httpapi.ConfigSchema(func(m string) { o.Log.Warn(m) }, yamlCfg.Near))
		httpSection, _ := httpYAML.(*pyval.Dict)
		srv, store, err := httpapi.Setup(h, httpapi.Options{Log: o.Log, Issues: reg.Issues, Config: cfg, Auth: am.HTTPAuth(),
			Notify: notifications.Notify, YAML: httpSection, InvalidYAML: !httpOK,
			Listen: o.HTTPListen, ListenMode: o.HTTPListenMode})
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		in.HTTP, in.HTTPConfig = srv, store
		if err := setupContentUser(h, am, srv); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		customTemplates := &template.CustomTemplates{}
		if err := customTemplates.Load(h.ConfigDir); err != nil {
			h.Log.Error("Error loading custom templates", "error", err)
		}
		templates := template.NewProductionEnv(h, cfg, m)
		templates.Loader = customTemplates.Get
		script.Shared(h).SetCV(cv.New(templates))
		m.SetTemplates(entity.Templates{
			Check: func(src string) error {
				if !template.IsTemplateString(src) {
					return nil
				}
				if _, err := templates.Compile(src); err != nil {
					return template.AsError(err)
				}
				return nil
			},
			Render: func(src string) (any, error) {
				v, _, err := templates.RenderHA(src, nil, template.RenderOptions{ParseResult: true})
				return v, err
			}})
		in.WS, err = wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: srv, Config: cfg, Entities: m, Log: o.Log, Templates: templates,
			Progress: func() *pyval.Dict { return runningProgress(cfg, started, in.running) },
			ManifestFallback: func(ctx context.Context, domain string) (*pyval.Dict, bool, error) {
				if in.Sidecar == nil {
					return nil, false, nil
				}
				return in.Sidecar.Manifest(ctx, domain)
			},
			CustomIntegrationDescriptions: func(ctx context.Context) (*pyval.Dict, error) {
				if in.Sidecar == nil {
					return nil, nil
				}
				return in.Sidecar.CustomIntegrationDescriptions(ctx)
			},
			NativeFlowDomains: entries.FlowDomains,
			HasSidecar: func() bool {
				return in.Sidecar != nil && in.Sidecar.HasActive()
			}})
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		sidecarHTTPFallback := func(w http.ResponseWriter, r *http.Request) (bool, error) {
			if in.Sidecar == nil {
				return false, nil
			}
			return in.Sidecar.ServeHTTPProxy(w, r)
		}
		camera.RegisterAPI(m, srv, in.WS, o.Log, sidecarHTTPFallback)
		image.RegisterAPI(m, srv, o.Log, image.SidecarHTTPFallback(sidecarHTTPFallback))
		registerSensorNumberWS(m, in.WS)
		vacuum.RegisterAPI(m, in.WS)
		weather.RegisterAPI(m, in.WS)
		ob, err := onboarding.Load(h, am)
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if in.AuthComponent, err = authcomp.Setup(h, authcomp.Options{Auth: am, HTTP: srv, WS: in.WS, Log: o.Log,
			Onboarded: ob.IsUserOnboarded}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		httpws.Register(in.WS, store, srv, h)
		notifications.Setup(in.WS)
		if err := api.Setup(h, cfg, srv, templates); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if in.Webhooks, err = webhook.Setup(h, srv, in.WS); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		triggers := script.Shared(h).Trig
		triggers.OnEventListen = func(eventType string) func() {
			if in.Sidecar == nil {
				return nil
			}
			return in.Sidecar.AcquireEventTrigger(eventType)
		}
		triggers.SetNotifications(notifications.Subscribe)
		triggers.SetWebhooks(trigger.Webhooks{
			Register: func(domain, name, id string, hd trigger.WebhookHandler, localOnly bool, methods []string) error {
				return in.Webhooks.Register(domain, name, id, hd, localOnly, methods)
			},
			Unregister: in.Webhooks.Unregister})
		calendar.RegisterTrigger(triggers, m)
		systemlog.Setup(h, logStore, in.WS, section(yamlCfg, o.Log, systemlog.Domain, systemlog.ConfigSchema))
		hagoVer := o.HagoVersion
		if hagoVer == "" {
			hagoVer = "dev"
		}
		health := systemhealth.Setup(h, cfg, in.WS, hagoVer)
		buildDate := o.BuildDate
		if buildDate == "" {
			buildDate = "unknown"
		}
		health.Register("hago", "", func() (*pyval.Dict, error) {
			return pyval.DictOf(
				"version", hagoVer,
				"build_date", buildDate,
				"compat_version", compat.HAVersion,
				"go_version", runtime.Version(),
				"update_check", o.UpdateCheck || o.UpdateApply,
			), nil
		})
		netw := network.Setup(h, srv, in.WS)
		health.Register("network", "/config/network", netw.SystemHealthInfo)
		in.Hardware = hardware.Setup(hardware.Options{Hass: h, WS: in.WS})
		_, hasDefaultCfg := yamlCfg.Data.GetStr("default_config")
		if _, hasHW := yamlCfg.Data.GetStr(hardware.Domain); hasDefaultCfg || hasHW {
			cfg.Components().Add(hardware.Domain)
		}
		if _, hasZC := yamlCfg.Data.GetStr(zeroconf.Domain); hasDefaultCfg || hasZC {
			zc := zeroconf.Setup(zeroconf.Options{
				Hass: h, ConfigEntries: entries, WS: in.WS, Log: o.Log,
				InstanceID: id, LocationName: cfg.LocationName(), HTTP: srv, Network: netw, Offline: o.Offline,
			})
			in.Zeroconf = zc
			cfg.Components().Add(zeroconf.Domain)
			if !o.Offline {
				h.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
					if err := zc.Start(); err != nil {
						o.Log.Debug("zeroconf failed to start", "error", err)
					}
				})
				h.Bus.ListenOnce(core.EventHomeAssistantClose, func(*core.Event) { zc.Stop() })
			}
		}
		if _, hasSSDP := yamlCfg.Data.GetStr(ssdp.Domain); hasDefaultCfg || hasSSDP {
			sd := ssdp.Setup(ssdp.Options{
				Hass: h, ConfigEntries: entries, WS: in.WS, Log: o.Log, Offline: o.Offline,
			})
			in.SSDP = sd
			cfg.Components().Add(ssdp.Domain)
			if !o.Offline {
				h.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
					if err := sd.Start(); err != nil {
						o.Log.Debug("ssdp failed to start", "error", err)
					}
				})
				h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { _ = sd.Stop() })
			}
		}
		if _, err := maptiles.Setup(h, srv, in.WS); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		lg := logger.Setup(h, cfg, logger.Options{Auth: am, WS: in.WS, Level: o.LogLevel, Issues: reg.Issues,
			YAML: section(yamlCfg, o.Log, logger.Domain, logger.ConfigSchema), SetFilters: logStore.SetFilters})
		logStore.SetLevelPolicy(lg)
		blueprint.Setup(h, in.WS)
		daEnv := &deviceautomation.Env{
			Hass:          h,
			Registries:    func() *registry.Registries { return reg },
			ConfigEntries: entries,
			Cond:          script.Shared(h).Cond,
			Trig:          triggers,
			CV:            func() *cv.V { return script.Shared(h).CV },
		}
		deviceautomation.Setup(daEnv, in.WS)
		script.Shared(h).Validators.Device = daEnv.ValidateAction
		script.Shared(h).Validators.RunDevice = daEnv.CallAction
		registerAutomationWS(in.WS, script.Shared(h), o.Log)
		logErr := func(m string) { o.Log.Error(m) }
		if _, err := zone.Setup(zone.Options{Entities: m, Auth: am, Core: cfg, WS: in.WS, YAML: yamlCfg, Load: loadYAML}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		persons, err := person.Setup(person.Options{Entities: m, Auth: am, WS: in.WS, Notifications: notifications,
			YAML: yamlCfg, Load: loadYAML})
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		helperEnv := collection.Env{Entities: m, Auth: am, WS: in.WS, YAML: yamlCfg, Load: loadYAML}
		for _, setup := range []func(collection.Env) (*collection.Collection, error){
			inputboolean.Setup, inputbutton.Setup, inputnumber.Setup, inputtext.Setup, inputselect.Setup, inputdatetime.Setup, counter.Setup, timer.Setup, schedule.Setup,
		} {
			if _, err := setup(helperEnv); err != nil {
				in.Stop(context.Background())
				return nil, err
			}
		}
		groups, err := group.Setup(context.Background(), m, yamlCfg, loadYAML)
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if groups != nil {
			group.SetupHelpers(m, entries, in.WS)
			// async_setup_component sets up the group entries now, before
			// the template entities: their at-start updates run first.
			entries.SetupDomain(context.Background(), group.Domain)
		}
		var extra []string
		booted := false // extra applied: later setups add their components
		var templateMu sync.Mutex
		templateUp := false
		setupTemplate := func() error {
			templateMu.Lock()
			defer templateMu.Unlock()
			if templateUp {
				return nil
			}
			templateUp = true
			ti, err := templatecomp.Setup(context.Background(), templatecomp.Options{Entities: m, Auth: am, Templates: templates,
				Config: yamlCfg, Load: loadYAML})
			if err != nil {
				return err
			}
			if booted {
				for _, c := range append([]string{templatecomp.Domain}, ti.Components...) {
					cfg.Components().Add(c)
				}
			} else {
				extra = append(append(extra, templatecomp.Domain), ti.Components...)
			}
			// async_setup_component sets the template entries up too.
			entries.SetupDomain(context.Background(), templatecomp.Domain)
			return nil
		}
		templatecomp.SetupHelpers(m, entries, in.WS, templates, setupTemplate)
		if templatecomp.HasConfig(yamlCfg) || len(entries.Entries(templatecomp.Domain, false, false)) > 0 {
			if err := setupTemplate(); err != nil {
				in.Stop(context.Background())
				return nil, err
			}
		}
		var restInt *rest.Integration
		setupRest := func() error {
			if restInt != nil {
				return nil
			}
			ri, err := rest.Setup(context.Background(), rest.Options{
				Entities:  m,
				Templates: templates,
				Config:    yamlCfg,
				Load:      loadYAML,
				Log:       o.Log,
				Offline:   o.Offline,
			})
			if err != nil {
				return err
			}
			restInt = ri
			h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { ri.Stop() })
			if booted {
				for _, c := range append([]string{rest.Domain}, ri.Components...) {
					cfg.Components().Add(c)
				}
			} else {
				extra = append(append(extra, rest.Domain), ri.Components...)
			}
			return nil
		}
		if rest.HasConfig(yamlCfg) {
			if err := setupRest(); err != nil {
				in.Stop(context.Background())
				return nil, err
			}
		}
		if scriptcomp.HasConfig(yamlCfg) || automationcomp.HasConfig(yamlCfg) {
			// trace is a dependency of both.
			tracecomp.Setup(h, in.WS)
			extra = append(extra, tracecomp.Domain)
		}
		var scriptsComp *scriptcomp.Scripts
		if scriptcomp.HasConfig(yamlCfg) {
			sc, err := scriptcomp.Setup(context.Background(), scriptcomp.Options{Entities: m, Issues: reg.Issues, WS: in.WS,
				Config: yamlCfg, Load: loadYAML})
			if err == nil {
				err = sc.RegisterEditor(srv, reg.Entities)
			}
			if err != nil {
				in.Stop(context.Background())
				return nil, err
			}
			scriptsComp = sc
			extra = append(extra, scriptcomp.Domain)
		}
		var automationsComp *automationcomp.Automations
		if automationcomp.HasConfig(yamlCfg) {
			ac, err := automationcomp.Setup(context.Background(), automationcomp.Options{Entities: m, Issues: reg.Issues, WS: in.WS,
				Config: yamlCfg, Load: loadYAML, Auth: in.Auth})
			if err == nil {
				err = ac.RegisterEditor(srv, reg.Entities)
			}
			if err != nil {
				in.Stop(context.Background())
				return nil, err
			}
			automationsComp = ac
			extra = append(extra, automationcomp.Domain)
		}
		var uploads *fileupload.Store
		if !o.Offline {
			var err error
			uploads, err = fileupload.Setup(h, srv)
			if err != nil {
				in.Stop(context.Background())
				return nil, err
			}
			var esp *esphome.ESPHome
			mq := mqtt.Register(mqtt.Options{Entities: m, Auth: am, WS: in.WS, ConfigEntries: entries, Issues: reg.Issues,
				Config: yamlCfg, Load: loadYAML, Uploads: uploads, Template: templates, Fake: o.MQTTFake, OnSetup: func() {
					// mqtt depends on file_upload.
					for _, c := range []string{fileupload.Domain, mqtt.Domain} {
						if booted {
							cfg.Components().Add(c)
						} else {
							extra = append(extra, c)
						}
					}
					if esp != nil {
						esp.SetupMQTTDiscovery()
					}
				}})
			in.MQTT = mq
			script.Shared(h).Trig.Register(mqtt.Domain, mq.TriggerPlatform())
			daEnv.SetMQTTHooks(&deviceautomation.MQTTTriggerHooks{
				Attach: mq.AttachDeviceTrigger,
				List:   mq.ListDeviceTriggers,
			})
			if mqtt.HasConfig(yamlCfg) || len(entries.Entries(mqtt.Domain, false, false)) > 0 {
				if !mq.Setup() {
					entries.SkipDomain(mqtt.Domain)
				}
			}
			esp = esphome.Register(esphome.Options{
				Hass:          h,
				ConfigEntries: entries,
				Registries:    reg,
				Entities:      m,
				Templates:     templates,
				Zeroconf:      in.Zeroconf,
				MQTT:          in.MQTT,
				Log:           o.Log,
			})
			in.ESPHome = esp
			if len(entries.Entries(esphome.Domain, false, false)) > 0 {
				extra = append(extra, esphome.Domain)
			}
			esp.SetupMQTTDiscovery()
			in.ZWaveJS = zwavejs.Register(zwavejs.Options{
				Hass:             h,
				ConfigEntries:    entries,
				Registries:       reg,
				Entities:         m,
				WS:               in.WS,
				HTTP:             in.HTTP,
				DeviceAutomation: daEnv,
				Triggers:         triggers,
				Conditions:       script.Shared(h).Cond,
				Log:              o.Log,
			})
			if len(entries.Entries(zwavejs.Domain, false, false)) > 0 {
				extra = append(extra, zwavejs.Domain)
			}
			in.Sidecar = sidecar.Register(sidecar.Options{
				Hass:          h,
				ConfigEntries: entries,
				Registries:    reg,
				Entities:      m,
				Config:        cfg,
				EnsureComponent: func(domain string) *entity.Component {
					if c := m.Component(domain); c != nil {
						return c
					}
					setup := platforms.Domains[domain]
					if setup == nil {
						return nil
					}
					c := setup(m)
					for _, d := range platforms.Dependencies[domain] {
						cfg.Components().Add(d)
					}
					cfg.Components().Add(domain)
					return c
				},
				AddComponent: cfg.Components().Add,
				Log:          o.Log,
			})
			daEnv.Sidecar = in.Sidecar
			in.Sidecar.RegisterHTTP(srv)
			if sidecar.HasConfig(yamlCfg) {
				if !in.Sidecar.SetupYAML(yamlCfg, func(comp, link string) {
					notifications.NotifySetupError(comp, link)
				}) {
					entries.SkipDomain(sidecar.Domain)
				}
			}
			if len(entries.Entries(sidecar.Domain, false, false)) > 0 {
				extra = append(extra, sidecar.Domain)
			}
		}
		if in.MobileApp, err = mobileapp.Setup(mobileapp.Options{
			Hass:             h,
			ConfigEntries:    entries,
			Registries:       reg,
			Entities:         m,
			Webhooks:         in.Webhooks,
			HTTP:             srv,
			WS:               in.WS,
			Persons:          persons,
			Templates:        templates,
			DeviceAutomation: daEnv,
			Config:           cfg,
			InstanceID:       id,
			ThemeColor:       func() string { return in.Frontend.ThemeColor() },
			AllowCloudPush:   o.MobileAppPush && !o.Offline,
			PushHTTPClient:   o.MobileAppPushHTTPClient,
			Log:              o.Log,
		}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if _, hasMA := yamlCfg.Data.GetStr(mobileapp.Domain); hasDefaultCfg || hasMA || len(entries.Entries(mobileapp.Domain, false, false)) > 0 {
			extra = append(extra, mobileapp.Domain)
			if m.Component(notify.Domain) == nil {
				notify.Setup(m)
				extra = append(extra, notify.Domain)
			}
		}
		if awscomp.HasConfig(yamlCfg) {
			if m.Component(notify.Domain) == nil {
				notify.Setup(m)
				extra = append(extra, notify.Domain)
			}
			var nowFn func() time.Time
			if o.Clock != nil {
				nowFn = o.Clock.Now
			}
			if awsInt, err := awscomp.Setup(awscomp.Options{
				Hass:    h,
				Config:  yamlCfg,
				Now:     nowFn,
				Offline: o.Offline,
				Log:     o.Log,
			}); err != nil {
				o.Log.Error("aws setup failed", "err", err)
				notifications.NotifySetupError(awscomp.Domain, "")
			} else {
				h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { awsInt.Stop() })
				extra = append(extra, awscomp.Domain)
			}
		}
		// Upstream Home Assistant auto-creates a source=import config entry for
		// YAML aws: configurations, whereas hago sets up aws notify services
		// directly from configuration.yaml above. Register a no-op handler so
		// migrated aws entries show as Loaded (and can be removed in the UI)
		// instead of logging "hago does not support the aws integration yet".
		if awscomp.HasConfig(yamlCfg) || len(entries.Entries(awscomp.Domain, false, false)) > 0 {
			entries.Register(&configentries.Integration{
				Domain: awscomp.Domain,
				Setup:  func(context.Context, *configentries.Entry) error { return nil },
				Unload: func(context.Context, *configentries.Entry) error { return nil },
			})
		}
		if shellcommand.HasConfig(yamlCfg) {
			if scInt, err := shellcommand.Setup(shellcommand.Options{
				Hass:      h,
				Auth:      am,
				Config:    yamlCfg,
				Templates: templates,
				Issues:    reg.Issues,
				Load:      loadYAML,
				Offline:   o.Offline,
				Log:       o.Log,
			}); err != nil {
				o.Log.Error("shell_command setup failed", "err", err)
				notifications.NotifySetupError(shellcommand.Domain, "")
			} else {
				h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { scInt.Stop() })
				extra = append(extra, shellcommand.Domain)
			}
		}
		if restcommand.HasConfig(yamlCfg) {
			if _, err := restcommand.Setup(restcommand.Options{
				Hass:      h,
				Config:    yamlCfg,
				Templates: templates,
				Load:      loadYAML,
				Offline:   o.Offline,
				Log:       o.Log,
			}); err != nil {
				o.Log.Error("rest_command setup failed", "err", err)
				notifications.NotifySetupError(restcommand.Domain, "")
			} else {
				extra = append(extra, restcommand.Domain)
			}
		}
		if commandline.HasConfig(yamlCfg) {
			if clInt, err := commandline.Setup(context.Background(), commandline.Options{
				Entities:  m,
				Auth:      am,
				Templates: templates,
				Config:    yamlCfg,
				Load:      loadYAML,
				Offline:   o.Offline,
				Log:       o.Log,
			}); err != nil {
				o.Log.Error("command_line setup failed", "err", err)
				notifications.NotifySetupError(commandline.Domain, "")
			} else {
				h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { clInt.Stop() })
				extra = append(append(extra, commandline.Domain), clInt.Components...)
			}
		}
		if prometheus.HasConfig(yamlCfg) {
			if promInt, err := prometheus.Setup(prometheus.Options{
				Hass:       h,
				HTTP:       in.HTTP,
				Registries: reg,
				Config:     yamlCfg,
				Log:        o.Log,
			}); err != nil {
				o.Log.Error("prometheus setup failed", "err", err)
				notifications.NotifySetupError(prometheus.Domain, "")
			} else {
				h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { promInt.Stop() })
				extra = append(extra, prometheus.Domain)
			}
		}
		// The entity domains with a section, and their platform entries
		// (a platform's integration, such as template, is set up first).
		var statsInt *statistics.Integration
		setupStatistics := func() *statistics.Integration {
			if statsInt != nil {
				return statsInt
			}
			var nowFn func() time.Time
			if o.Clock != nil {
				nowFn = o.Clock.Now
			}
			si := statistics.Setup(statistics.Options{
				Entities: m,
				Recorder: func() *recorder.Recorder { return in.Recorder },
				Load:     loadYAML,
				Log:      o.Log,
				Now:      nowFn,
			})
			statsInt = si
			h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { si.Stop() })
			if booted {
				cfg.Components().Add(statistics.Domain)
			} else {
				extra = append(extra, statistics.Domain)
			}
			return si
		}
		var intHelper *integration.Integration
		setupIntegration := func() *integration.Integration {
			if intHelper != nil {
				return intHelper
			}
			var nowFn func() time.Time
			if o.Clock != nil {
				nowFn = o.Clock.Now
			}
			ii := integration.Setup(integration.Options{
				Entities: m,
				Log:      o.Log,
				Now:      nowFn,
			})
			intHelper = ii
			h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { ii.Stop() })
			if booted {
				cfg.Components().Add(integration.Domain)
			} else {
				extra = append(extra, integration.Domain)
			}
			return ii
		}
		var derivHelper *derivative.Integration
		setupDerivative := func() *derivative.Integration {
			if derivHelper != nil {
				return derivHelper
			}
			di := derivative.Setup(derivative.Options{
				Entities: m,
				Load:     loadYAML,
				Log:      o.Log,
			})
			derivHelper = di
			h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { di.Stop() })
			if booted {
				cfg.Components().Add(derivative.Domain)
			} else {
				extra = append(extra, derivative.Domain)
			}
			return di
		}
		var minMaxHelper *minmax.Integration
		setupMinMax := func() *minmax.Integration {
			if minMaxHelper != nil {
				return minMaxHelper
			}
			mm := minmax.New(minmax.Options{
				Hass:     h,
				Entities: m,
				Load:     loadYAML,
				Log:      o.Log,
			})
			minMaxHelper = mm
			if booted {
				cfg.Components().Add(minmax.Domain)
			} else {
				extra = append(extra, minmax.Domain)
			}
			return mm
		}
		var trendHelper *trend.Integration
		setupTrend := func() *trend.Integration {
			if trendHelper != nil {
				return trendHelper
			}
			tr := trend.New(trend.Options{
				Hass:     h,
				Entities: m,
				Load:     loadYAML,
				Log:      o.Log,
			})
			trendHelper = tr
			if booted {
				cfg.Components().Add(trend.Domain)
			} else {
				extra = append(extra, trend.Domain)
			}
			return tr
		}
		var filterHelper *filter.Integration
		setupFilter := func() *filter.Integration {
			if filterHelper != nil {
				return filterHelper
			}
			fi := filter.New(filter.Options{
				Hass:     h,
				Entities: m,
				Load:     loadYAML,
				Log:      o.Log,
			})
			filterHelper = fi
			if booted {
				cfg.Components().Add(filter.Domain)
			} else {
				extra = append(extra, filter.Domain)
			}
			return fi
		}
		var genericThermostatHelper *genericthermostat.Integration
		setupGenericThermostat := func() *genericthermostat.Integration {
			if genericThermostatHelper != nil {
				return genericThermostatHelper
			}
			gt := genericthermostat.New(genericthermostat.Options{
				Hass:       h,
				Entities:   m,
				CoreConfig: cfg,
				Load:       loadYAML,
				Log:        o.Log,
			})
			genericThermostatHelper = gt
			if booted {
				cfg.Components().Add(genericthermostat.Domain)
			} else {
				extra = append(extra, genericthermostat.Domain)
			}
			return gt
		}
		comps, err := platforms.Setup(platforms.Options{Entities: m, Auth: am, Config: yamlCfg, CoreConfig: cfg, Load: loadYAML,
			Issues: reg.Issues, Log: o.Log, NotifySetupError: notifications.NotifySetupError, Template: setupTemplate,
			Rest: func(ctx context.Context, domain string, cfg *pyval.Dict) error {
				if err := setupRest(); err != nil {
					return err
				}
				return restInt.AddPlatform(ctx, domain, cfg)
			},
			Statistics: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupStatistics().AddPlatform(ctx, cfg)
			},
			Integration: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupIntegration().AddPlatform(ctx, cfg)
			},
			Derivative: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupDerivative().AddPlatform(ctx, cfg)
			},
			MinMax: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupMinMax().AddPlatform(ctx, cfg)
			},
			Trend: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupTrend().AddPlatform(ctx, cfg)
			},
			Filter: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupFilter().AddPlatform(ctx, cfg)
			},
			GenericThermostat: func(ctx context.Context, cfg *pyval.Dict) error {
				return setupGenericThermostat().AddPlatform(ctx, cfg)
			}})
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if sc := scenecomp.Get(h); sc != nil {
			if err := sc.RegisterEditor(srv, reg.Entities); err != nil {
				in.Stop(context.Background())
				return nil, err
			}
		}
		extra = append(extra, comps...)
		if err := tag.Setup(m, in.WS); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if _, err := analytics.Setup(h, in.WS, entries); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		rep := repairs.Setup(repairs.Options{
			Hass:   h,
			Issues: reg.Issues,
			WS:     in.WS,
			HTTP:   srv,
		})
		homeassistant.RegisterRepairs(rep, reg.Issues, entries)
		if in.ESPHome != nil {
			in.ESPHome.RegisterRepairs(rep)
		}
		brands.Setup(h, in.WS, brands.Options{
			HTTP:      srv,
			ConfigDir: o.ConfigDir,
			Offline:   o.Offline,
		})
		searchOpts := search.Options{
			Registries:    reg,
			ConfigEntries: entries,
			WS:            in.WS,
			Persons:       person.SearchMembers{Entities: m},
		}
		if automationsComp != nil {
			searchOpts.Automations = automationsComp
		}
		if scriptsComp != nil {
			searchOpts.Scripts = scriptsComp
		}
		if sc := scenecomp.Get(h); sc != nil {
			searchOpts.Scenes = sc
		}
		if groups != nil {
			searchOpts.Groups = groups
		}
		search.Setup(searchOpts)
		diag := diagnostics.Setup(diagnostics.Options{
			Hass:          h,
			Registries:    reg,
			ConfigEntries: entries,
			WS:            in.WS,
			HTTP:          srv,
		})
		labsInst, err := labs.Setup(h, cfg, in.WS)
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		checkConfig := func() *checkconfig.Result { return checkconfig.Check(o.ConfigDir, o.Log) }
		homeassistant.SetupServices(homeassistant.Options{Auth: am, Entities: m, Config: cfg, CustomTemplates: customTemplates,
			LoadYAML:    loadYAML,
			CheckConfig: func() string { return checkConfig().ErrorStr() }, Notify: notifications.Notify,
			ReloadConfigEntry: func(ctx context.Context, entryID string) error {
				_, err := entries.Reload(ctx, entryID)
				if unk, ok := errors.AsType[*configentries.UnknownEntryError](err); ok {
					return &core.HomeAssistantError{Msg: unk.Error()}
				}
				return err
			},
			Stop: func(restart bool) {
				select {
				case in.stopReq <- restart:
				default: // already requested
				}
			}})
		exposed, err := homeassistant.SetupExposedEntities(h, reg.Entities, in.WS)
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		exposed.TrackConversation()
		if in.Frontend, err = frontend.New(h); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		calendar.RegisterAPI(m, srv, in.WS, in.Frontend)
		if o.Recorder {
			if in.Recorder != nil {
				recorderws.Setup(recorderws.Options{Hass: h, Recorder: in.Recorder, WS: in.WS, Log: o.Log})
				health.RegisterContext(recorder.Domain, "", in.Recorder.SystemHealthInfo)
				cfg.Components().Add(recorder.Domain)
			}
			setupHistory(h, yamlCfg, o.Log, notifications, in, srv)
			setupLogbook(h, yamlCfg, o.Log, notifications, in, srv, reg, entries)
			setupEnergy(h, yamlCfg, o.Log, notifications, in, reg, cfg)
		}
		var sidecarProxy configcomp.SidecarProxy
		if in.Sidecar != nil {
			sidecarProxy = in.Sidecar
		}
		if _, err := configcomp.Setup(configcomp.Options{Auth: am, Registries: reg, WS: in.WS, Frontend: in.Frontend,
			Config: cfg, HTTP: srv, ConfigEntries: entries, Sidecar: sidecarProxy, CheckConfig: func() (string, string) {
				r := checkConfig()
				return r.ErrorStr(), r.WarningStr()
			}}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		ll, err := lovelace.Setup(h, lovelace.Options{Auth: am, WS: in.WS, Frontend: in.Frontend, Log: o.Log,
			Config:   section(yamlCfg, o.Log, lovelace.Domain, lovelace.ConfigSchema(logErr, yamlCfg.Near)),
			LoadYAML: loadYAML})
		if err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		health.Register("lovelace", "/config/lovelace", ll.SystemHealthInfo)
		if !ob.IsOnboarded() {
			ob.AddListener(func() { ll.CreateMapDashboard(onboarding.MapDashboardTitle()) })
		}
		if err := ob.Setup(onboarding.Options{HTTP: srv, Auth: am, AuthComp: in.AuthComponent, Config: cfg,
			Areas: reg.Areas, Persons: persons}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		var recLocker backup.RecorderLocker
		if in.Recorder != nil {
			recLocker = in.Recorder
		}
		requestRestart := func() {
			time.AfterFunc(25*time.Millisecond, func() {
				select {
				case in.stopReq <- true:
				default:
				}
			})
		}
		store.SetRestart(requestRestart)
		_, hasBackupYAML := yamlCfg.Data.GetStr(backup.Domain)
		registerBackupEntry := hasDefaultCfg || hasBackupYAML || len(entries.Entries(backup.Domain, false, false)) > 0
		if in.Backup, err = backup.Setup(backup.SetupOptions{
			Hass:                  h,
			ConfigDir:             o.ConfigDir,
			HAVersion:             compat.HAVersion,
			InstanceID:            id,
			Recorder:              recLocker,
			Registries:            reg,
			ConfigEntries:         entries,
			Auth:                  am,
			HTTP:                  srv,
			WS:                    in.WS,
			IsOnboarded:           ob.IsOnboarded,
			Log:                   o.Log,
			DisableScheduleJitter: o.DisableBackupScheduleJitter,
			RegisterConfigEntry:   registerBackupEntry,
			OnRestart:             requestRestart,
		}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
		if registerBackupEntry {
			extra = append(extra, backup.Domain)
		}
		labsInst.SetCreateBackup(func(ctx context.Context) error {
			_, err := in.Backup.CreateAutomaticBackup(ctx)
			return err
		})
		_, hasSunYAML := yamlCfg.Data.GetStr(suncomp.Domain)
		autoCreateSun := hasDefaultCfg || hasSunYAML
		suncomp.Register(suncomp.Options{
			Hass:          h,
			Config:        cfg,
			ConfigEntries: entries,
			AutoCreate:    autoCreateSun,
		})
		if autoCreateSun || len(entries.Entries(suncomp.Domain, false, false)) > 0 {
			extra = append(extra, suncomp.Domain)
		}
		nws.Register(nws.Options{
			Hass:          h,
			Config:        cfg,
			Registries:    reg,
			ConfigEntries: entries,
			Log:           o.Log,
			Offline:       o.Offline,
		})
		localcalendar.Register(localcalendar.Options{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Uploads:       uploads,
			Log:           o.Log,
		})
		var helperNowFn func() time.Time
		if o.Clock != nil {
			helperNowFn = o.Clock.Now
		}
		integration.Register(integration.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
			Now:           helperNowFn,
		})
		derivative.Register(derivative.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		minmax.Register(minmax.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		threshold.Register(threshold.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		trend.Register(trend.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		filter.Register(filter.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		tod.Register(tod.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		switchasx.Register(switchasx.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		genericthermostat.Register(genericthermostat.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			CoreConfig:    cfg,
			Log:           o.Log,
		})
		generichygrostat.Register(generichygrostat.FlowOptions{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		if rawGH, ok := yamlCfg.Data.GetStr(generichygrostat.Domain); ok && rawGH != nil {
			if err := generichygrostat.SetupTopLevel(context.Background(), m, rawGH, o.Log); err != nil {
				o.Log.Error("generic_hygrostat setup failed", "err", err)
				notifications.NotifySetupError(generichygrostat.Domain, "")
			} else {
				extra = append(extra, generichygrostat.Domain)
			}
		}
		umInt := utilitymeter.New(utilitymeter.Options{
			Hass:          h,
			Entities:      m,
			ConfigEntries: entries,
			Config:        yamlCfg,
			Log:           o.Log,
		})
		umInt.Register()
		h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { umInt.Stop() })
		if utilitymeter.HasConfig(yamlCfg) {
			if err := umInt.SetupYAML(context.Background()); err != nil {
				o.Log.Error("utility_meter setup failed", "err", err)
				notifications.NotifySetupError(utilitymeter.Domain, "")
			} else {
				extra = append(extra, utilitymeter.Domain)
			}
		}
		tasmota.Register(tasmota.Options{
			Hass:          h,
			MQTT:          in.MQTT,
			Registries:    reg,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		tuyalocal.Register(tuyalocal.Options{
			Hass:          h,
			ConfigEntries: entries,
			ConfigDir:     o.ConfigDir,
			Log:           o.Log,
		})
		wyzeapi.Register(wyzeapi.Options{
			Hass:          h,
			ConfigEntries: entries,
			Log:           o.Log,
		})
		homekitcontroller.Setup(homekitcontroller.Options{
			Hass:     h,
			Entries:  entries,
			Entities: m,
			Reg:      reg,
			Zeroconf: in.Zeroconf,
			Log:      o.Log,
		})
		threadAutoImport := false
		if yamlCfg != nil {
			_, threadAutoImport = yamlCfg.Data.GetStr(thread.Domain)
		}
		in.Thread = thread.Register(thread.Options{
			Hass:          h,
			ConfigEntries: entries,
			WS:            in.WS,
			Zeroconf:      in.Zeroconf,
			Diagnostics:   diag,
			Onboarding:    ob,
			Log:           o.Log,
			AutoImport:    threadAutoImport,
		})
		if threadAutoImport || len(entries.Entries(thread.Domain, false, false)) > 0 {
			extra = append(extra, thread.Domain)
		}
		if o.UpdateCheck || o.UpdateApply {
			var backupFn func(context.Context) error
			if in.Backup != nil {
				bm := in.Backup
				backupFn = func(ctx context.Context) error {
					_, err := bm.CreateBackup(ctx, backup.CreateBackupParams{
						AgentIDs:             []string{backup.LocalAgentID},
						IncludeDatabase:      true,
						IncludeHomeAssistant: true,
					})
					return err
				}
			}
			in.SelfUpdate, err = selfupdate.Setup(selfupdate.Options{
				Hass:             h,
				Entities:         m,
				Config:           cfg,
				InstalledVersion: hagoVer,
				AllowApply:       o.UpdateApply,
				ReleaseURL:       o.UpdateReleaseURL,
				HTTPClient:       o.UpdateHTTPClient,
				CheckInterval:    o.UpdateCheckInterval,
				Backup:           backupFn,
				OnRestart:        requestRestart,
				Log:              o.Log,
			})
			if err != nil {
				in.Stop(context.Background())
				return nil, err
			}
		}
		for _, c := range []string{"homeassistant", "http", "auth", "websocket_api", "api", "webhook", "persistent_notification", "system_log",
			"system_health", "network", "map_tiles", "logger", "blueprint", "device_automation", "diagnostics", "zone", "person", "input_boolean", "input_button", "input_number", "input_text", "input_select", "input_datetime", "counter", "tag", "timer", "schedule", "group", "analytics", "onboarding", "repairs", "search", "brands", "labs", "config", "lovelace",
			"frontend"} {
			cfg.Components().Add(c)
		}
		for _, c := range extra {
			cfg.Components().Add(c)
		}
		booted = true
		if err := in.Frontend.Setup(frontend.Options{HTTP: srv, WS: in.WS, Auth: am, Config: cfg, Log: o.Log,
			Dir: o.FrontendDir, Onboarded: ob.IsOnboarded, LoadYAML: loadYAML,
			FlowDomains: func() []string {
				domains := entries.FlowDomains()
				if in.Sidecar == nil {
					return domains
				}
				seen := make(map[string]bool, len(domains))
				for _, d := range domains {
					seen[d] = true
				}
				for _, d := range in.Sidecar.FlowDomains(context.Background(), "") {
					if !seen[d] {
						seen[d] = true
						domains = append(domains, d)
					}
				}
				return domains
			},
			TranslationsFallback: func(ctx context.Context, language, category string, domains []string) (*pyval.Dict, error) {
				if in.Sidecar == nil {
					return nil, nil
				}
				return in.Sidecar.Translations(ctx, language, category, domains)
			},
			IconsFallback: func(ctx context.Context, category string, domains []string) (*pyval.Dict, error) {
				if in.Sidecar == nil {
					return nil, nil
				}
				return in.Sidecar.Icons(ctx, category, domains)
			},
			YAML: section(yamlCfg, o.Log, frontend.Domain, frontend.ConfigSchema(logErr))}); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
	}
	if o.Setup != nil {
		if err := o.Setup(in); err != nil {
			in.Stop(context.Background())
			return nil, err
		}
	}
	// The entries of the integrations set up above (async_setup_component
	// sets up its domain's entries).
	entries.SetupAll(context.Background())
	h.Start()
	in.running = time.Now()
	if in.HTTP != nil {
		in.HTTP.Start()
	}
	return in, nil
}

// setupRecorder sets up the recorder (HA's stage 0 integration) when the
// config has recorder or default_config, and waits for its database
// (async_setup awaits async_db_ready). It returns nil when it is not set
// up.
func setupRecorder(h *core.Hass, yamlCfg *config.Config, log *slog.Logger, notifications *persistentnotification.Notifications,
	am *auth.Manager, m *entity.Manager, issues *registry.IssueRegistry) (*recorder.Recorder, *sensor.RecorderPlatform) {
	_, rec := yamlCfg.Data.GetStr(recorder.Domain)
	_, dc := yamlCfg.Data.GetStr("default_config")
	// history and logbook depend on the recorder: they set it up without
	// a section.
	_, hist := yamlCfg.Data.GetStr(history.Domain)
	_, lb := yamlCfg.Data.GetStr(logbook.Domain)
	if !rec && !dc && !hist && !lb {
		return nil, nil
	}
	v, ok := yamlCfg.ProcessSetup(log, recorder.Domain, recorder.ConfigSchema(func(m string) { log.Warn(m) }, yamlCfg.Near))
	sec, _ := v.(*pyval.Dict)
	if !ok || sec == nil {
		return nil, nil
	}
	r := recorder.New(recorder.OptionsFromConfig(sec, recorder.Options{ConfigDir: h.ConfigDir, Log: log, Now: h.Now,
		Notify: func(message, title string) { notifications.Create(message, &title, "") },
		Bus:    h.Bus, EntityCount: func() int { return h.States.Count() },
		Nightly: func(fn func(time.Time)) func() {
			cancel, err := h.TrackTimeChange(4, 12, 0, true, fn)
			if err != nil {
				return func() {}
			}
			return cancel
		},
		FiveMinute: func(fn func(time.Time)) func() {
			cancel, err := h.TrackTimeChange(nil, "/5", 10, false, fn)
			if err != nil {
				return func() {}
			}
			return cancel
		},
		State: h.States.Get, TimeZone: h.TimeZone}))
	api.SetRecorderState(h, func() (bool, bool) {
		return r.MigrationInProgress(), r.MigrationIsLive()
	})
	// The sensor's recorder platform compiles the statistics.
	sp := sensor.NewRecorderPlatform(h, r, log, func(id string) string {
		src, _ := m.Source(id)
		return src.Domain
	})
	sp.SetIssueRegistry(issues)
	r.RegisterPlatform(sensor.Domain, sp)
	r.Start()
	h.OnFinalWrite(r.Stop)
	r.SetupServices(func(service string, sch core.ServiceSchema, resp core.SupportsResponse, fn func(context.Context, *core.ServiceCall) (*pyval.Dict, error)) {
		am.RegisterAdminServiceWithResponse(recorder.Domain, service, sch, resp, fn)
	})
	if !r.WaitReady(context.Background()) {
		log.Error("Setup failed for 'recorder': Integration failed to initialize.", "logger", "homeassistant.setup")
		notifications.NotifySetupError(recorder.Domain, metadata.Documentation(recorder.Domain))
		return nil, nil
	}
	return r, sp
}

// setupHistory sets up history when the config has it or default_config:
// on the recorder, its dependency, which failing fails history too.
func setupHistory(h *core.Hass, yamlCfg *config.Config, log *slog.Logger, notifications *persistentnotification.Notifications,
	in *Instance, srv *httpapi.Server) {
	_, hist := yamlCfg.Data.GetStr(history.Domain)
	_, dc := yamlCfg.Data.GetStr("default_config")
	if !hist && !dc {
		return
	}
	if in.Recorder == nil {
		log.Error("Unable to set up dependencies of '"+history.Domain+"'. Setup failed for dependencies: ['"+recorder.Domain+"']",
			"logger", "homeassistant.setup")
		log.Error("Setup failed for '"+history.Domain+"': Could not setup dependencies: "+recorder.Domain, "logger", "homeassistant.setup")
		notifications.NotifySetupError(history.Domain, metadata.Documentation(history.Domain))
		return
	}
	if err := history.Setup(history.Options{Hass: h, Recorder: in.Recorder, WS: in.WS, HTTP: srv, Frontend: in.Frontend,
		Log: log}); err != nil {
		log.Error("Error during setup of component history", "logger", "homeassistant.setup", "error", err)
		return
	}
	in.Config.Components().Add(history.Domain)
}

// setupEnergy sets up energy when the config has it or default_config:
// on the recorder, its dependency (with history and websocket_api).
//
// shortcut: the energy section is not validated (HA's
// empty_config_schema logs an error for one with options).
func setupEnergy(h *core.Hass, yamlCfg *config.Config, log *slog.Logger, notifications *persistentnotification.Notifications,
	in *Instance, reg *registry.Registries, cfg *coreconfig.Config) {
	_, en := yamlCfg.Data.GetStr(energy.Domain)
	_, dc := yamlCfg.Data.GetStr("default_config")
	if !en && !dc {
		return
	}
	if in.Recorder == nil {
		log.Error("Unable to set up dependencies of '"+energy.Domain+"'. Setup failed for dependencies: ['"+history.Domain+
			"', '"+recorder.Domain+"']", "logger", "homeassistant.setup")
		log.Error("Setup failed for '"+energy.Domain+"': Could not setup dependencies: "+history.Domain+", "+recorder.Domain,
			"logger", "homeassistant.setup")
		notifications.NotifySetupError(energy.Domain, metadata.Documentation(energy.Domain))
		return
	}
	if _, err := energy.Setup(energy.Options{Hass: h, Recorder: in.Recorder, WS: in.WS, Frontend: in.Frontend,
		Entities: in.Entities, Registry: reg.Entities, Sensors: in.sensorStats, Currency: cfg.Currency, Log: log}); err != nil {
		log.Error("Error during setup of component energy", "logger", "homeassistant.setup", "error", err)
		return
	}
	cfg.Components().Add(energy.Domain)
	cfg.Components().Add(sensor.Domain + "." + energy.Domain)
}

// runningProgress is the bootstrap progress kept for late subscribers
// once the instance runs: every integration was set up before that.
func runningProgress(cfg *coreconfig.Config, started, running time.Time) *pyval.Dict {
	n := int64(len(cfg.Components().All()))
	return pyval.DictOf("phase", "running", "elapsed", running.Sub(started).Seconds(),
		"integrations", pyval.DictOf("total", n, "done", n, "failed", pyval.NewList()), "active", pyval.NewDict())
}

// Stop runs the shutdown stages; storage is flushed at final write.
func (in *Instance) Stop(ctx context.Context) { in.Hass.Stop(ctx) }

// upgradeVersionFile is config.process_ha_config_upgrade without the
// pre-0.92 migrations: it records the pinned release in .HA_VERSION.
func upgradeVersionFile(h *core.Hass) error {
	path := filepath.Join(h.ConfigDir, VersionFile)
	prev := "0.7.7"
	hadFile := false
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		hadFile = true
		prev, _, _ = strings.Cut(string(b), "\n")
		prev = strings.TrimSpace(prev)
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if prev == compat.HAVersion {
		return nil
	}
	if hadFile {
		h.PreviousVersion = prev
	}
	h.Log.Info(fmt.Sprintf("Upgrading configuration directory from %s to %s", prev, compat.HAVersion))
	return os.WriteFile(path, []byte(compat.HAVersion), 0o644)
}

// setupLogbook sets up logbook when the config has it or default_config:
// on the recorder, its dependency, which failing fails logbook too.
func setupLogbook(h *core.Hass, yamlCfg *config.Config, log *slog.Logger, notifications *persistentnotification.Notifications,
	in *Instance, srv *httpapi.Server, reg *registry.Registries, entries *configentries.Manager) {
	_, lbk := yamlCfg.Data.GetStr(logbook.Domain)
	_, dc := yamlCfg.Data.GetStr("default_config")
	if !lbk && !dc {
		return
	}
	if in.Recorder == nil {
		log.Error("Unable to set up dependencies of '"+logbook.Domain+"'. Setup failed for dependencies: ['"+recorder.Domain+"']",
			"logger", "homeassistant.setup")
		log.Error("Setup failed for '"+logbook.Domain+"': Could not setup dependencies: "+recorder.Domain, "logger", "homeassistant.setup")
		notifications.NotifySetupError(logbook.Domain, metadata.Documentation(logbook.Domain))
		return
	}
	v, ok := yamlCfg.ProcessSetup(log, logbook.Domain, logbook.ConfigSchema)
	if !ok {
		return
	}
	sec, _ := v.(*pyval.Dict)
	if err := logbook.Setup(logbook.Options{Hass: h, Recorder: in.Recorder, WS: in.WS, HTTP: srv, Frontend: in.Frontend,
		Log: log, Entities: reg.Entities, Devices: reg.Devices, ConfigEntries: entries, Loaded: in.Config.Components().Has,
		Section: sec}); err != nil {
		log.Error("Error during setup of component logbook", "logger", "homeassistant.setup", "error", err)
		return
	}
	in.Config.Components().Add(logbook.Domain)
}

// section validates the section of an integration that always sets up
// (frontend, lovelace, logger, system_log). An invalid one is logged and
// notified as a failed setup ("Invalid config").
//
// shortcut: in HA an invalid section stops the integration, and with it
// the frontend; hago sets it up with the defaults so the UI stays
// reachable to fix it.
func section(c *config.Config, log *slog.Logger, domain string, sch schema.Validator) *pyval.Dict {
	v, ok := c.ProcessSetup(log, domain, sch)
	if !ok {
		return nil
	}
	d, _ := v.(*pyval.Dict) // nil for an absent section
	return d
}

// processCoreConfig applies the homeassistant section of configuration.yaml
// (async_process_ha_core_config in async_from_config_dict). An invalid
// section stops the start.
//
// shortcut: HA logs the error and comes up in recovery mode; hago has no
// recovery mode and refuses to start.
func processCoreConfig(cfg *coreconfig.Config, yamlCfg *config.Config, log *slog.Logger) error {
	const domain = "homeassistant"
	section, ok := yamlCfg.Data.GetStr(domain)
	if !ok {
		section = pyval.NewDict()
	}
	err := cfg.ProcessYAML(section)
	if _, ok := errors.AsType[*schema.Invalid](err); ok {
		msg := yamlCfg.SchemaErrorAt(err, []any{domain}, domain, "")
		log.Error(msg)
		return errors.New(msg)
	}
	return err
}
