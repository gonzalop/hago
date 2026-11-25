package wyzeapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wyze"
)

const (
	defaultPollInterval     = 30 * time.Second
	defaultLockPollInterval = 10 * time.Second
)

// Options configures the wyzeapi integration in bootstrap or tests.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	Log           *slog.Logger

	// Optional overrides for tests.
	PollInterval     time.Duration
	LockPollInterval time.Duration
	NewClient        func(ctx context.Context, entry *configentries.Entry, tokenCB wyze.TokenCallback) (*wyze.Client, error)
	NewAuth          func(email, password, keyID, apiKey string) (*wyze.AuthLib, error)
}

type hub struct {
	hass             *core.Hass
	ce               *configentries.Manager
	entry            *configentries.Entry
	client           *wyze.Client
	log              *slog.Logger
	pollInterval     time.Duration
	lockPollInterval time.Duration

	mu sync.Mutex

	// Initial device snapshots fetched during setup.
	bulbs        []wyze.Bulb
	switches     []wyze.Switch
	wallSwitches []wyze.WallSwitch
	cameras      []wyze.Camera
	locks        []wyze.Lock
	airPurifiers []wyze.AirPurifier
	irrigations  []wyze.Irrigation
	thermostats  []wyze.Thermostat
	sensors      []wyze.Sensor
	hmsID        string

	// Registered entity listeners keyed by device MAC.
	notifSwitch    *wyzeNotificationsSwitch
	bulbEnts       map[string]*wyzeBulbLight
	bulbMusicEnt   map[string]*wyzeLightstripMusicSwitch
	plugEnts       map[string]*wyzePlugSwitch
	wallEnts       map[string]*wyzeWallSwitch
	thermostatEnts map[string]*wyzeThermostat
	sensorEnts     map[string]*wyzeSensorBinary
	hmsEnt         *wyzeHomeMonitoring
	camListeners   map[string][]func(wyze.Camera)
	lockListener   map[string][]func(wyze.Lock)
	apListeners    map[string][]func(wyze.AirPurifier)
	irrListeners   map[string][]func(wyze.Irrigation)
	irrNumbers     map[string]*wyzeIrrigationDurationNumber // key: "<mac>-<zoneNum>"

	cancel context.CancelFunc
	done   chan struct{}
}

func newHub(o Options, entry *configentries.Entry, cli *wyze.Client) *hub {
	return &hub{
		hass:             o.Hass,
		ce:               o.ConfigEntries,
		entry:            entry,
		client:           cli,
		log:              o.Log,
		pollInterval:     o.PollInterval,
		lockPollInterval: o.LockPollInterval,
		bulbEnts:         map[string]*wyzeBulbLight{},
		bulbMusicEnt:     map[string]*wyzeLightstripMusicSwitch{},
		plugEnts:         map[string]*wyzePlugSwitch{},
		wallEnts:         map[string]*wyzeWallSwitch{},
		thermostatEnts:   map[string]*wyzeThermostat{},
		sensorEnts:       map[string]*wyzeSensorBinary{},
		camListeners:     map[string][]func(wyze.Camera){},
		lockListener:     map[string][]func(wyze.Lock){},
		apListeners:      map[string][]func(wyze.AirPurifier){},
		irrListeners:     map[string][]func(wyze.Irrigation){},
		irrNumbers:       map[string]*wyzeIrrigationDurationNumber{},
	}
}

func (h *hub) addCameraListener(mac string, fn func(wyze.Camera)) {
	h.mu.Lock()
	h.camListeners[mac] = append(h.camListeners[mac], fn)
	h.mu.Unlock()
}

func (h *hub) addLockListener(mac string, fn func(wyze.Lock)) {
	h.mu.Lock()
	h.lockListener[mac] = append(h.lockListener[mac], fn)
	h.mu.Unlock()
}

func (h *hub) addAirPurifierListener(mac string, fn func(wyze.AirPurifier)) {
	h.mu.Lock()
	h.apListeners[mac] = append(h.apListeners[mac], fn)
	h.mu.Unlock()
}

func (h *hub) addIrrigationListener(mac string, fn func(wyze.Irrigation)) {
	h.mu.Lock()
	h.irrListeners[mac] = append(h.irrListeners[mac], fn)
	h.mu.Unlock()
}

func (h *hub) dispatchCamera(cam wyze.Camera) {
	h.mu.Lock()
	fns := slices.Clone(h.camListeners[cam.MAC])
	h.mu.Unlock()
	for _, fn := range fns {
		fn(cam)
	}
}

func (h *hub) dispatchLock(l wyze.Lock) {
	h.mu.Lock()
	fns := slices.Clone(h.lockListener[l.MAC])
	h.mu.Unlock()
	for _, fn := range fns {
		fn(l)
	}
}

func (h *hub) dispatchAirPurifier(ap wyze.AirPurifier) {
	h.mu.Lock()
	fns := slices.Clone(h.apListeners[ap.MAC])
	h.mu.Unlock()
	for _, fn := range fns {
		fn(ap)
	}
}

func (h *hub) dispatchIrrigation(irr wyze.Irrigation) {
	h.mu.Lock()
	fns := slices.Clone(h.irrListeners[irr.MAC])
	h.mu.Unlock()
	for _, fn := range fns {
		fn(irr)
	}
}

func (h *hub) start() {
	runCtx, cancel := context.WithCancel(context.Background())
	h.mu.Lock()
	h.cancel = cancel
	h.done = make(chan struct{})
	h.mu.Unlock()

	go h.pollLoop(runCtx)
}

func (h *hub) stop() {
	h.mu.Lock()
	cancel := h.cancel
	done := h.done
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (h *hub) pollLoop(ctx context.Context) {
	defer close(h.done)

	// Run an initial poll immediately so entities become available quickly.
	h.pollGeneral(ctx)
	h.pollLocks(ctx)

	genTicker := time.NewTicker(h.pollInterval)
	defer genTicker.Stop()
	lockTicker := time.NewTicker(h.lockPollInterval)
	defer lockTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-genTicker.C:
			h.pollGeneral(ctx)
		case <-lockTicker.C:
			h.pollLocks(ctx)
		}
	}
}

func (h *hub) pollGeneral(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	h.mu.Lock()
	notif := h.notifSwitch
	bulbs := append([]wyze.Bulb(nil), h.bulbs...)
	plugs := append([]wyze.Switch(nil), h.switches...)
	walls := append([]wyze.WallSwitch(nil), h.wallSwitches...)
	cams := append([]wyze.Camera(nil), h.cameras...)
	aps := append([]wyze.AirPurifier(nil), h.airPurifiers...)
	irrs := append([]wyze.Irrigation(nil), h.irrigations...)
	therms := append([]wyze.Thermostat(nil), h.thermostats...)
	sensors := append([]wyze.Sensor(nil), h.sensors...)
	hmsID := h.hmsID
	hmsEnt := h.hmsEnt
	h.mu.Unlock()

	if notif != nil {
		if on, err := h.client.NotificationsAreOn(ctx); err == nil {
			notif.applyState(on)
		} else if ctx.Err() == nil {
			h.log.Debug("wyzeapi notifications poll failed", "err", err)
		}
	}

	for i, b := range bulbs {
		if ctx.Err() != nil {
			return
		}
		updated, err := h.client.UpdateBulb(ctx, b)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi bulb poll failed", "mac", b.MAC, "err", err)
			}
			continue
		}
		bulbs[i] = updated
		h.mu.Lock()
		ent := h.bulbEnts[updated.MAC]
		music := h.bulbMusicEnt[updated.MAC]
		h.mu.Unlock()
		if ent != nil {
			ent.applyBulb(updated)
		}
		if music != nil {
			music.applyBulb(updated)
		}
	}

	for i, sw := range plugs {
		if ctx.Err() != nil {
			return
		}
		if sw.ProductModel == outdoorPlugParentModel {
			continue
		}
		updated, err := h.client.UpdateSwitch(ctx, sw)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi plug poll failed", "mac", sw.MAC, "err", err)
			}
			continue
		}
		plugs[i] = updated
		h.mu.Lock()
		ent := h.plugEnts[updated.MAC]
		h.mu.Unlock()
		if ent != nil {
			ent.applySwitch(updated)
		}
	}

	for i, ws := range walls {
		if ctx.Err() != nil {
			return
		}
		updated, err := h.client.UpdateWallSwitch(ctx, ws)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi wall switch poll failed", "mac", ws.MAC, "err", err)
			}
			continue
		}
		walls[i] = updated
		h.mu.Lock()
		ent := h.wallEnts[updated.MAC]
		h.mu.Unlock()
		if ent != nil {
			ent.applyWallSwitch(updated)
		}
	}

	if len(cams) > 0 {
		events, err := h.client.GetCameraEvents(ctx, 10)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi camera events poll failed", "err", err)
			}
			events = []wyze.Event{}
		}
		for i, cam := range cams {
			if ctx.Err() != nil {
				return
			}
			updated, err := h.client.UpdateCamera(ctx, cam, events)
			if err != nil {
				if ctx.Err() == nil {
					h.log.Debug("wyzeapi camera poll failed", "mac", cam.MAC, "err", err)
				}
				continue
			}
			cams[i] = updated
			h.dispatchCamera(updated)
		}
	}

	for i, ap := range aps {
		if ctx.Err() != nil {
			return
		}
		updated, err := h.client.UpdateAirPurifier(ctx, ap)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi air purifier poll failed", "mac", ap.MAC, "err", err)
			}
			continue
		}
		aps[i] = updated
		h.dispatchAirPurifier(updated)
	}

	for i, irr := range irrs {
		if ctx.Err() != nil {
			return
		}
		updated, err := h.client.UpdateIrrigationProps(ctx, irr)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi irrigation poll failed", "mac", irr.MAC, "err", err)
			}
			continue
		}
		irrs[i] = updated
		h.dispatchIrrigation(updated)
	}

	for i, th := range therms {
		if ctx.Err() != nil {
			return
		}
		updated, err := h.client.UpdateThermostat(ctx, th)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi thermostat poll failed", "mac", th.MAC, "err", err)
			}
			continue
		}
		therms[i] = updated
		h.mu.Lock()
		ent := h.thermostatEnts[updated.MAC]
		h.mu.Unlock()
		if ent != nil {
			ent.applyThermostat(updated)
		}
	}

	for i, s := range sensors {
		if ctx.Err() != nil {
			return
		}
		updated, err := h.client.UpdateSensor(ctx, s)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi sensor poll failed", "mac", s.MAC, "err", err)
			}
			continue
		}
		sensors[i] = updated
		h.mu.Lock()
		ent := h.sensorEnts[updated.MAC]
		h.mu.Unlock()
		if ent != nil {
			ent.applySensor(updated)
		}
	}

	if hmsID != "" && hmsEnt != nil && ctx.Err() == nil {
		if mode, err := h.client.GetHMSMode(ctx, hmsID); err == nil {
			hmsEnt.applyMode(mode)
		} else if ctx.Err() == nil {
			h.log.Debug("wyzeapi HMS poll failed", "hms_id", hmsID, "err", err)
		}
	}

	h.mu.Lock()
	h.bulbs = bulbs
	h.switches = plugs
	h.wallSwitches = walls
	h.cameras = cams
	h.airPurifiers = aps
	h.irrigations = irrs
	h.thermostats = therms
	h.sensors = sensors
	h.mu.Unlock()
}

func (h *hub) pollLocks(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	h.mu.Lock()
	locks := append([]wyze.Lock(nil), h.locks...)
	h.mu.Unlock()

	for i, lk := range locks {
		if ctx.Err() != nil {
			return
		}
		if lk.ProductModel == "YD_BT1" {
			continue
		}
		updated, err := h.client.UpdateLock(ctx, lk)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Debug("wyzeapi lock poll failed", "mac", lk.MAC, "err", err)
			}
			continue
		}
		locks[i] = updated
		h.dispatchLock(updated)
	}

	h.mu.Lock()
	h.locks = locks
	h.mu.Unlock()
}

func (h *hub) loadInitialDevices(ctx context.Context) error {
	if _, err := h.client.GetObjectList(ctx); err != nil {
		return err
	}
	bulbs, err := h.client.GetBulbs(ctx)
	if err != nil {
		return err
	}
	switches, err := h.client.GetSwitches(ctx)
	if err != nil {
		return err
	}
	walls, err := h.client.GetWallSwitches(ctx)
	if err != nil {
		return err
	}
	cams, err := h.client.GetCameras(ctx)
	if err != nil {
		return err
	}
	locks, err := h.client.GetLocks(ctx)
	if err != nil {
		return err
	}
	aps, err := h.client.GetAirPurifiers(ctx)
	if err != nil {
		return err
	}
	irrs, err := h.client.GetIrrigations(ctx)
	if err != nil {
		return err
	}
	therms, err := h.client.GetThermostats(ctx)
	if err != nil {
		return err
	}
	sensors, err := h.client.GetSensors(ctx)
	if err != nil {
		return err
	}
	hmsID, err := h.client.GetHMSID(ctx)
	if err != nil {
		h.log.Debug("wyzeapi: HMS subscription check failed", "err", err)
		hmsID = ""
	}
	// Populate irrigation zones during setup so button/number entities are created for each enabled zone.
	for i, irr := range irrs {
		updated, err := h.client.UpdateIrrigation(ctx, irr)
		if err != nil {
			h.log.Warn("wyzeapi: failed to fetch irrigation zones during setup", "mac", irr.MAC, "err", err)
			continue
		}
		irrs[i] = updated
	}

	h.mu.Lock()
	h.bulbs = bulbs
	h.switches = switches
	h.wallSwitches = walls
	h.cameras = cams
	h.locks = locks
	h.airPurifiers = aps
	h.irrigations = irrs
	h.thermostats = therms
	h.sensors = sensors
	h.hmsID = hmsID
	h.mu.Unlock()
	return nil
}

func (h *hub) setupPlatform(ctx context.Context, domain string, p *entity.Platform) error {
	switch domain {
	case switchcomp.Domain:
		return h.setupSwitches(ctx, p)
	case light.Domain:
		return h.setupLights(ctx, p)
	case camera.Domain:
		return h.setupCameras(ctx, p)
	case siren.Domain:
		return h.setupSirens(ctx, p)
	case lock.Domain:
		return h.setupLocks(ctx, p)
	case fan.Domain:
		return h.setupFans(ctx, p)
	case button.Domain:
		return h.setupButtons(ctx, p)
	case number.Domain:
		return h.setupNumbers(ctx, p)
	case sensor.Domain:
		return h.setupSensors(ctx, p)
	case climate.Domain:
		return h.setupClimates(ctx, p)
	case cover.Domain:
		return h.setupCovers(ctx, p)
	case alarmcontrolpanel.Domain:
		return h.setupAlarmControlPanels(ctx, p)
	case binarysensor.Domain:
		return h.setupBinarySensors(ctx, p)
	default:
		return nil
	}
}

// Register wires the wyzeapi config flow, options flow, platforms, and setup/unload hooks.
func Register(o Options) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.PollInterval <= 0 {
		o.PollInterval = defaultPollInterval
	}
	if o.LockPollInterval <= 0 {
		o.LockPollInterval = defaultLockPollInterval
	}

	ce := o.ConfigEntries
	var mu sync.Mutex
	hubs := map[string]*hub{}

	platformSetup := func(domain string) configentries.PlatformSetup {
		return func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
			mu.Lock()
			h := hubs[entry.EntryID]
			mu.Unlock()
			if h == nil {
				return nil
			}
			return h.setupPlatform(ctx, domain, p)
		}
	}

	platforms := make(map[string]configentries.PlatformSetup, len(supportedPlatforms))
	for _, dom := range supportedPlatforms {
		platforms[dom] = platformSetup(dom)
	}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			Version:      1,
			MinorVersion: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &wyzeConfigFlow{
					cf:      cf,
					ce:      ce,
					newAuth: o.NewAuth,
				}
			},
			Options: func(of *configentries.OptionsFlow) flow.Handler {
				return &wyzeOptionsFlow{of: of}
			},
		},
		Migrate: func(_ context.Context, entry *configentries.Entry) error {
			ver, minor := 1, 1
			_, err := ce.Update(entry, configentries.Update{
				Version:      &ver,
				MinorVersion: &minor,
			})
			return err
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			tokenCB := func(_ context.Context, tok wyze.Token) error {
				cur := entry.Data()
				var next *pyval.Dict
				if cur != nil {
					next = cur.Copy()
				} else {
					next = pyval.NewDict()
				}
				_ = next.Set(ConfAccessToken, tok.AccessToken)
				_ = next.Set(ConfRefreshToken, tok.RefreshToken)
				_ = next.Set(ConfRefreshTime, strconv.FormatFloat(tok.RefreshTime, 'f', -1, 64))
				if _, err := ce.Update(entry, configentries.Update{Data: next}); err != nil {
					o.Log.Warn("wyzeapi: failed to persist refreshed token", "err", err)
				}
				return nil
			}

			var cli *wyze.Client
			var err error
			if o.NewClient != nil {
				cli, err = o.NewClient(ctx, entry, tokenCB)
			} else {
				cli, err = connectFromEntry(ctx, entry, tokenCB)
			}
			if err != nil {
				if errors.Is(err, wyze.ErrAccessToken) || errors.Is(err, wyze.ErrLogin) || errors.Is(err, wyze.ErrTwoFactorRequired) {
					return &core.ConfigEntryAuthFailed{Err: fmt.Errorf("wyzeapi: unable to login, please re-login: %w", err)}
				}
				return &core.ConfigEntryNotReady{Err: fmt.Errorf("wyzeapi: unable to connect: %w", err)}
			}

			cli.SetLocalBulbControl(dataBool(entry.Options(), ConfBulbLocalControl, DefaultBulbLocalControl))

			h := newHub(o, entry, cli)
			if err := h.loadInitialDevices(ctx); err != nil {
				if errors.Is(err, wyze.ErrAccessToken) || errors.Is(err, wyze.ErrLogin) {
					return &core.ConfigEntryAuthFailed{Err: fmt.Errorf("wyzeapi: authentication expired: %w", err)}
				}
				return &core.ConfigEntryNotReady{Err: fmt.Errorf("wyzeapi: initial device fetch failed: %w", err)}
			}

			mu.Lock()
			hubs[entry.EntryID] = h
			mu.Unlock()

			if err := ce.ForwardSetups(ctx, entry, supportedPlatforms); err != nil {
				mu.Lock()
				delete(hubs, entry.EntryID)
				mu.Unlock()
				return err
			}

			h.start()
			return nil
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			mu.Lock()
			h := hubs[entry.EntryID]
			delete(hubs, entry.EntryID)
			mu.Unlock()

			if h != nil {
				h.stop()
			}
			ce.UnloadPlatforms(ctx, entry, supportedPlatforms)
			return nil
		},
		Platforms: platforms,
	})
}

func connectFromEntry(ctx context.Context, entry *configentries.Entry, tokenCB wyze.TokenCallback) (*wyze.Client, error) {
	data := entry.Data()
	email := dataString(data, ConfUsername)
	password := dataString(data, ConfPassword)
	keyID := dataString(data, ConfKeyID)
	apiKey := dataString(data, ConfAPIKey)
	accessTok := dataString(data, ConfAccessToken)
	refreshTok := dataString(data, ConfRefreshToken)
	refreshTimeStr := dataString(data, ConfRefreshTime)

	opts := []wyze.AuthOption{
		wyze.WithCredentials(email, password, keyID, apiKey),
		wyze.WithTokenCallback(tokenCB),
	}
	var hasToken bool
	if accessTok != "" {
		rt, _ := strconv.ParseFloat(refreshTimeStr, 64)
		opts = append(opts, wyze.WithToken(wyze.NewToken(accessTok, refreshTok, rt)))
		hasToken = true
	}

	auth, err := wyze.NewAuthLib(opts...)
	if err != nil {
		return nil, err
	}
	if hasToken {
		if err := auth.Refresh(ctx); err != nil {
			return nil, err
		}
	} else {
		if _, err := auth.Login(ctx, email, password, keyID, apiKey); err != nil {
			return nil, err
		}
	}
	return wyze.NewClient(auth), nil
}

func dataString(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func dataBool(d *pyval.Dict, key string, def bool) bool {
	if d == nil {
		return def
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func standardDeviceInfo(mac, name, model string, withMACConn bool) *registry.DeviceInfo {
	mfr := "WyzeLabs"
	info := &registry.DeviceInfo{
		Identifiers:  [][2]string{{Domain, mac}},
		Name:         registry.Set(&name),
		Manufacturer: registry.Set(&mfr),
	}
	if model != "" {
		mod := model
		info.Model = registry.Set(&mod)
	}
	if withMACConn && mac != "" {
		info.Connections = [][2]string{{registry.ConnectionNetworkMAC, mac}}
	}
	return info
}

func writeStateIfAdded(e entity.Entity) {
	base := e.EntityBase()
	if base.Hass() != nil && base.EntityID() != "" {
		entity.WriteState(e)
	}
}
