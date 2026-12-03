package tuyalocal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	binarysensor "github.com/gonzalop/hago/internal/components/binarysensor"
	numbercomp "github.com/gonzalop/hago/internal/components/number"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	defaultRetryInitial = 2 * time.Second
	defaultRetryMax     = 30 * time.Second
	defaultHeartbeat    = 10 * time.Second
	defaultReadTimeout  = 35 * time.Second
)

// Options configures the Tuya Local integration in bootstrap or tests.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	ConfigDir     string
	Log           *slog.Logger

	// Optional timing overrides for tests.
	RetryInitial time.Duration
	RetryMax     time.Duration
	Heartbeat    time.Duration
	ReadTimeout  time.Duration
}

type deviceRunner struct {
	host            string
	deviceID        string
	localKey        string
	protocolVersion string
	deviceName      string
	profile         *Profile
	log             *slog.Logger

	retryInitial time.Duration
	retryMax     time.Duration
	heartbeat    time.Duration
	readTimeout  time.Duration

	mu        sync.Mutex
	cli       *client
	connected bool
	dps       map[string]any
	entities  []tuyaEntity
	platforms map[string]*entity.Platform

	cancel context.CancelFunc
	done   chan struct{}
}

func (r *deviceRunner) deviceInfo() *registry.DeviceInfo {
	name := r.deviceName
	if name == "" && r.profile != nil {
		name = r.profile.Name
	}
	if name == "" {
		name = r.deviceID
	}
	info := &registry.DeviceInfo{
		Identifiers: [][2]string{{Domain, r.deviceID}},
		Name:        registry.Set(&name),
	}
	if r.profile != nil && len(r.profile.Products) > 0 {
		prod := r.profile.Products[0]
		if prod.Manufacturer != "" {
			m := prod.Manufacturer
			info.Manufacturer = registry.Set(&m)
		}
		if prod.Model != "" {
			m := prod.Model
			info.Model = registry.Set(&m)
		}
		if prod.ModelID != "" {
			m := prod.ModelID
			info.ModelID = registry.Set(&m)
		}
	}
	return info
}

func (r *deviceRunner) addPlatformEntities(ctx context.Context, domain string, p *entity.Platform) error {
	var created []entity.Entity
	var tuyaEnts []tuyaEntity
	for i := range r.profile.Entities {
		spec := &r.profile.Entities[i]
		if spec.Entity != domain {
			continue
		}
		var te tuyaEntity
		switch domain {
		case switchcomp.Domain:
			te = newTuyaSwitch(r, spec)
		case numbercomp.Domain:
			te = newTuyaNumber(r, spec)
		case binarysensor.Domain:
			te = newTuyaBinarySensor(r, spec)
		case timecomp.Domain:
			te = newTuyaTime(r, spec)
		}
		if te != nil {
			created = append(created, te)
			tuyaEnts = append(tuyaEnts, te)
		}
	}
	if len(created) > 0 {
		if err := p.AddEntities(ctx, created, false, nil); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.platforms[domain] = p
	r.entities = append(r.entities, tuyaEnts...)
	dpsCopy := maps.Clone(r.dps)
	avail := r.connected
	r.mu.Unlock()

	if avail {
		for _, te := range tuyaEnts {
			te.applyState(dpsCopy, true)
		}
	}
	return nil
}

func (r *deviceRunner) start() {
	runCtx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	r.cancel = cancel
	r.done = make(chan struct{})
	r.mu.Unlock()

	go r.loop(runCtx)
}

func (r *deviceRunner) stop() {
	r.mu.Lock()
	cancel := r.cancel
	cli := r.cli
	done := r.done
	r.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cli != nil {
		_ = cli.Close()
	}
	if done != nil {
		<-done
	}
}

func (r *deviceRunner) setDPs(ctx context.Context, dps map[string]any) error {
	r.mu.Lock()
	cli := r.cli
	r.mu.Unlock()
	if cli == nil {
		return errors.New("tuya_local: device is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return cli.SetDPs(dps)
}

func (r *deviceRunner) notifyEntities(dps map[string]any, available bool) {
	r.mu.Lock()
	ents := slices.Clone(r.entities)
	r.mu.Unlock()
	for _, te := range ents {
		te.applyState(dps, available)
	}
}

func (r *deviceRunner) loop(ctx context.Context) {
	defer close(r.done)

	backoff := r.retryInitial
	for {
		if ctx.Err() != nil {
			return
		}

		cli, err := dial(ctx, r.host, r.deviceID, r.localKey, r.protocolVersion)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.log.Debug("tuya_local connect failed", "device_id", r.deviceID, "host", r.host, "err", err)
			r.markDisconnected()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > r.retryMax {
				backoff = r.retryMax
			}
			continue
		}

		backoff = r.retryInitial
		r.runSession(ctx, cli)
		r.markDisconnected()

		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

func (r *deviceRunner) markDisconnected() {
	r.mu.Lock()
	wasConnected := r.connected
	r.connected = false
	if r.cli != nil {
		_ = r.cli.Close()
		r.cli = nil
	}
	dpsCopy := maps.Clone(r.dps)
	r.mu.Unlock()

	if wasConnected {
		r.notifyEntities(dpsCopy, false)
	}
}

func (r *deviceRunner) runSession(ctx context.Context, cli *client) {
	r.mu.Lock()
	r.cli = cli
	r.connected = true
	dpsCopy := maps.Clone(r.dps)
	r.mu.Unlock()

	// Query initial DPs and any force/optional DPs (e.g. 2, 102, 103, 104 on the pool pump).
	if err := cli.QueryDPs(); err != nil {
		r.log.Debug("tuya_local initial query failed", "device_id", r.deviceID, "err", err)
		return
	}
	if ids := r.profile.forceUpdateDPIDs(); len(ids) > 0 {
		if err := cli.UpdateDPs(ids); err != nil {
			r.log.Debug("tuya_local updatedps failed", "device_id", r.deviceID, "err", err)
			return
		}
	}
	if len(dpsCopy) > 0 {
		r.notifyEntities(dpsCopy, true)
	}

	hbStop := make(chan struct{})
	defer close(hbStop)
	go func() {
		ticker := time.NewTicker(r.heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = cli.Close()
				return
			case <-hbStop:
				return
			case <-ticker.C:
				if err := cli.Heartbeat(); err != nil {
					_ = cli.Close()
					return
				}
			}
		}
	}()

	for {
		frame, err := cli.ReadFrame(r.readTimeout)
		if err != nil {
			if ctx.Err() == nil {
				r.log.Debug("tuya_local read ended", "device_id", r.deviceID, "err", err)
			}
			return
		}
		switch frame.cmd {
		case cmdDPQueryNew, cmdDPQuery, cmdStatus, cmdControlNew, cmdControl, cmdUpdateDPs:
			if dps, ok := parseDPsPayload(frame.payload); ok {
				r.mu.Lock()
				maps.Copy(r.dps, dps)
				merged := maps.Clone(r.dps)
				r.mu.Unlock()
				r.notifyEntities(merged, true)
			}
		case cmdHeartBeat:
			// Alive; nothing to update.
		}
	}
}

// Register wires the tuya_local config flow, platforms, and setup/unload hooks.
func Register(o Options) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.RetryInitial <= 0 {
		o.RetryInitial = defaultRetryInitial
	}
	if o.RetryMax <= 0 {
		o.RetryMax = defaultRetryMax
	}
	if o.Heartbeat <= 0 {
		o.Heartbeat = defaultHeartbeat
	}
	if o.ReadTimeout <= 0 {
		o.ReadTimeout = defaultReadTimeout
	}

	ce := o.ConfigEntries
	var mu sync.Mutex
	runners := map[string]*deviceRunner{}

	platformSetup := func(domain string) configentries.PlatformSetup {
		return func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
			mu.Lock()
			r := runners[entry.EntryID]
			mu.Unlock()
			if r == nil {
				return nil
			}
			return r.addPlatformEntities(ctx, domain, p)
		}
	}

	platforms := make(map[string]configentries.PlatformSetup, len(supportedPlatforms))
	for _, dom := range supportedPlatforms {
		platforms[dom] = platformSetup(dom)
	}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			// Match make-all/tuya-local ConfigFlow VERSION / MINOR_VERSION so
			// imported HA entries load without failing migration.
			Version:      13,
			MinorVersion: 25,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &tuyaLocalFlow{
					cf:        cf,
					configDir: o.ConfigDir,
				}
			},
		},
		Migrate: func(_ context.Context, entry *configentries.Entry) error {
			ver, minor := 13, 25
			_, err := ce.Update(entry, configentries.Update{
				Version:      &ver,
				MinorVersion: &minor,
			})
			return err
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			data := entry.Data()
			host := dataString(data, ConfHost)
			deviceID := dataString(data, ConfDeviceID)
			localKey := dataString(data, ConfLocalKey)
			protoVer, err := normalizeProtocolVersion(dataString(data, ConfProtocolVersion))
			if err != nil {
				return err
			}
			profType := dataString(data, ConfType)
			name := dataString(data, ConfName)
			if name == "" {
				name = entry.Title()
			}
			if host == "" || deviceID == "" || len(localKey) != 16 {
				return fmt.Errorf("tuya_local: invalid config entry %s (host/device_id/local_key)", entry.EntryID)
			}
			profiles := loadProfiles(o.ConfigDir)
			prof, ok := profiles[profType]
			if !ok {
				return fmt.Errorf("tuya_local: unknown device profile %q", profType)
			}

			r := &deviceRunner{
				host:            host,
				deviceID:        deviceID,
				localKey:        localKey,
				protocolVersion: protoVer,
				deviceName:      name,
				profile:         prof,
				log:             o.Log,
				retryInitial:    o.RetryInitial,
				retryMax:        o.RetryMax,
				heartbeat:       o.Heartbeat,
				readTimeout:     o.ReadTimeout,
				dps:             map[string]any{},
				platforms:       map[string]*entity.Platform{},
			}
			mu.Lock()
			runners[entry.EntryID] = r
			mu.Unlock()

			if err := ce.ForwardSetups(ctx, entry, supportedPlatforms); err != nil {
				mu.Lock()
				delete(runners, entry.EntryID)
				mu.Unlock()
				return err
			}

			r.start()
			return nil
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			mu.Lock()
			r := runners[entry.EntryID]
			delete(runners, entry.EntryID)
			mu.Unlock()

			if r != nil {
				r.stop()
			}
			ce.UnloadPlatforms(ctx, entry, supportedPlatforms)
			return nil
		},
		Platforms: platforms,
	})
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

// --- Config Flow ---

type tuyaLocalFlow struct {
	cf        *configentries.ConfigFlow
	configDir string
}

func (f *tuyaLocalFlow) Step(stepID string) flow.StepFunc {
	if stepID == "user" {
		return f.stepUser
	}
	return nil
}

func (f *tuyaLocalFlow) stepUser(input *pyval.Dict) (*flow.Result, error) {
	profiles := loadProfiles(f.configDir)
	profileNames := make([]string, 0, len(profiles))
	for k := range profiles {
		profileNames = append(profileNames, k)
	}
	slices.Sort(profileNames)
	defaultType := ""
	if len(profileNames) > 0 {
		defaultType = profileNames[0]
	}

	typeChoices := make([]any, len(profileNames))
	for i, n := range profileNames {
		typeChoices[i] = n
	}

	errs := pyval.NewDict()
	if input != nil {
		host := dataString(input, ConfHost)
		deviceID := dataString(input, ConfDeviceID)
		localKey := dataString(input, ConfLocalKey)
		protoVer, protoErr := normalizeProtocolVersion(dataString(input, ConfProtocolVersion))
		profType := dataString(input, ConfType)
		name := dataString(input, ConfName)

		if host == "" {
			_ = errs.Set(ConfHost, "invalid_host")
		}
		if deviceID == "" {
			_ = errs.Set(ConfDeviceID, "invalid_device_id")
		}
		if len(localKey) != 16 {
			_ = errs.Set(ConfLocalKey, "invalid_local_key")
		}
		if protoErr != nil {
			_ = errs.Set(ConfProtocolVersion, "invalid_protocol_version")
		}
		prof, ok := profiles[profType]
		if !ok {
			_ = errs.Set(ConfType, "unknown_type")
		}
		if errs.Len() == 0 {
			if _, err := f.cf.SetUniqueID(&deviceID, false); err != nil {
				return nil, err
			}
			if abort := f.cf.AbortIfUniqueIDConfigured(nil, false); abort != nil {
				return nil, abort
			}
			if name == "" {
				name = prof.Name
			}
			if name == "" {
				name = deviceID
			}
			return f.cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: name,
				Data: pyval.DictOf(
					ConfHost, host,
					ConfDeviceID, deviceID,
					ConfLocalKey, localKey,
					ConfProtocolVersion, protoVer,
					ConfType, profType,
					ConfName, name,
				),
			})
		}
	}

	s := form.New(
		form.Field{Key: schema.Required(ConfHost), Value: form.Str},
		form.Field{Key: schema.Required(ConfDeviceID), Value: form.Str},
		form.Field{Key: schema.Required(ConfLocalKey), Value: form.Str},
		form.Field{
			Key:   schema.Optional(ConfProtocolVersion).WithDefault(DefaultProtocolVersion),
			Value: form.In(ProtocolVersionAuto, ProtocolVersion35, ProtocolVersion34, ProtocolVersion33),
		},
		form.Field{Key: schema.Required(ConfType).WithDefault(defaultType), Value: form.In(typeChoices...)},
		form.Field{Key: schema.Optional(ConfName).WithDefault(""), Value: form.Str},
	)
	return f.cf.ShowForm(flow.FormOpts{
		StepID: "user",
		Schema: s,
		Errors: errs,
	}), nil
}
