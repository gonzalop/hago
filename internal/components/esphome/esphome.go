package esphome

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"google.golang.org/protobuf/proto"
)

// Domain is the ESPHome integration domain.
const Domain = "esphome"

// Default configuration constants matching Home Assistant's esphome/const.py.
const (
	DefaultPort                       = 6053
	ClientInfo                        = "Home Assistant 2026.1.0"
	ConfAllowServiceCalls             = "allow_service_calls"
	ConfSubscribeLogs                 = "subscribe_logs"
	ConfDeviceName                    = "device_name"
	ConfNoisePSK                      = "noise_psk"
	ConfHost                          = "host"
	ConfPort                          = "port"
	ConfPassword                      = "password"
	DefaultAllowServiceCalls          = true
	DefaultNewConfigAllowServiceCalls = false
)

// Options configures the ESPHome integration.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	Registries    *registry.Registries
	Entities      *entity.Manager
	Templates     *template.Env
	Store         storage.Options
	Zeroconf      *zeroconf.Zeroconf
	MQTT          *mqtt.MQTT
	Log           *slog.Logger
}

// ESPHome coordinates ESPHome config entries, storage, and discovery.
type ESPHome struct {
	o       Options
	log     *slog.Logger
	encKeys *EncryptionKeyStorage

	mu       sync.Mutex
	managers map[string]*EntryManager
	data     map[string]*RuntimeEntryData
	mqttSub  func()
}

// Register registers the ESPHome integration with ConfigEntries.
func Register(o Options) *ESPHome {
	log := o.Log
	if log == nil {
		if o.Hass != nil && o.Hass.Log != nil {
			log = o.Hass.Log
		} else {
			log = slog.Default()
		}
	}
	log = log.With("logger", "homeassistant.components."+Domain)

	e := &ESPHome{
		o:        o,
		log:      log,
		encKeys:  NewEncryptionKeyStorage(o.Hass, o.Store),
		managers: map[string]*EntryManager{},
		data:     map[string]*RuntimeEntryData{},
	}

	o.ConfigEntries.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			Version:             1,
			SupportsReconfigure: true,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return newConfigFlow(e, cf)
			},
			Options: func(of *configentries.OptionsFlow) flow.Handler {
				of.AutomaticReload = true
				return &optionsFlow{of: of}
			},
		},
		Setup:     e.setupEntry,
		Unload:    e.unloadEntry,
		Remove:    e.removeEntry,
		Platforms: e.platformSetups(),
	})

	return e
}

// SetupMQTTDiscovery subscribes to MQTT esphome/discover/# when MQTT is enabled.
func (e *ESPHome) SetupMQTTDiscovery() {
	if e.o.MQTT == nil {
		return
	}
	e.mu.Lock()
	if e.mqttSub != nil {
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()

	unsub, err := e.o.MQTT.Subscribe("esphome/discover/#", 0, e.onMQTTDiscovery)
	if err != nil {
		e.log.Debug("mqtt discovery subscribe skipped", "error", err)
		return
	}
	e.mu.Lock()
	if e.mqttSub == nil {
		e.mqttSub = unsub
	} else {
		unsub()
	}
	e.mu.Unlock()
}

func (e *ESPHome) onMQTTDiscovery(msg mqtt.Message) {
	if len(msg.Payload) == 0 || e.o.ConfigEntries == nil {
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(msg.Payload, &raw); err != nil {
		return
	}
	data := pyval.DictOf(
		"topic", msg.Topic,
		"payload", string(msg.Payload),
	)
	dk := configentries.DiscoveryKey("mqtt", msg.Topic, 1)
	ctx := pyval.DictOf("source", "mqtt", "discovery_key", dk)
	e.o.ConfigEntries.CreateDiscoveryFlow(Domain, ctx, data)
}

// RuntimeData returns the RuntimeEntryData for entryID, if loaded.
func (e *ESPHome) RuntimeData(entryID string) *RuntimeEntryData {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.data[entryID]
}

func (e *ESPHome) setupEntry(_ context.Context, entry *configentries.Entry) error {
	store := NewEntryStore(e.o.Hass, entry.EntryID, e.o.Store)
	rd := newRuntimeEntryData(entry.EntryID, entry.Title(), store)
	mgr := newEntryManager(e, entry, rd)

	e.mu.Lock()
	e.managers[entry.EntryID] = mgr
	e.data[entry.EntryID] = rd
	e.mu.Unlock()

	return mgr.start()
}

func (e *ESPHome) unloadEntry(ctx context.Context, entry *configentries.Entry) error {
	e.mu.Lock()
	mgr := e.managers[entry.EntryID]
	rd := e.data[entry.EntryID]
	delete(e.managers, entry.EntryID)
	delete(e.data, entry.EntryID)
	e.mu.Unlock()

	if rd != nil && e.o.ConfigEntries != nil {
		if loaded := rd.loadedPlatformsList(); len(loaded) > 0 {
			e.o.ConfigEntries.UnloadPlatforms(ctx, entry, loaded)
		}
	}
	if mgr != nil {
		mgr.stop()
	}
	return nil
}

func (e *ESPHome) removeEntry(ctx context.Context, entry *configentries.Entry) error {
	store := NewEntryStore(e.o.Hass, entry.EntryID, e.o.Store)
	_ = store.Remove()
	e.clearDynamicEncryptionKey(ctx, entry)
	return nil
}

func (e *ESPHome) clearDynamicEncryptionKey(ctx context.Context, entry *configentries.Entry) {
	uid := strAny(entry.UniqueID())
	if uid == "" {
		return
	}
	psk := entry.Data().Str(ConfNoisePSK)
	if psk == "" {
		return
	}
	stored, err := e.encKeys.GetKey(uid)
	if err != nil || stored == "" {
		return
	}
	host := entry.Data().Str(ConfHost)
	port := intFromDict(entry.Data(), ConfPort, DefaultPort)
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := api.Dial(ctx, api.Config{
		Address:    hostPort(host, port),
		Resolve:    func(context.Context) []string { return e.resolveAddresses(host, port) },
		NoisePSK:   psk,
		ClientInfo: ClientInfo,
		Logger:     e.log,
	})
	if err != nil {
		e.log.Debug("could not connect to clear dynamic encryption key", "unique_id", uid, "error", err)
		return
	}
	defer func() { _ = conn.Close() }()

	resp, err := conn.Call(ctx, &pb.NoiseEncryptionSetKeyRequest{Key: nil}, func(m proto.Message) bool {
		_, ok := m.(*pb.NoiseEncryptionSetKeyResponse)
		return ok
	})
	if err != nil {
		e.log.Debug("failed to clear dynamic encryption key", "unique_id", uid, "error", err)
		return
	}
	if setResp, ok := resp.(*pb.NoiseEncryptionSetKeyResponse); !ok || !setResp.Success {
		e.log.Debug("device rejected dynamic encryption key removal", "unique_id", uid)
		return
	}
	_ = e.encKeys.RemoveKey(uid)
}

// IsEntryAvailable reports whether the config entry currently has an active
// connection to its ESPHome node.
func (e *ESPHome) IsEntryAvailable(entryID string) bool {
	e.mu.Lock()
	rd := e.data[entryID]
	e.mu.Unlock()
	if rd == nil {
		return false
	}
	rd.mu.RLock()
	avail := rd.Available
	rd.mu.RUnlock()
	return avail
}

// resolveAddresses returns host:port candidates for host, expanding .local
// hostnames via zeroconf when cached addresses are available.
func (e *ESPHome) resolveAddresses(host string, port int) []string {
	if e.o.Zeroconf != nil && isLocalHost(host) {
		if ips := e.o.Zeroconf.LookupHost(host); len(ips) > 0 {
			out := make([]string, 0, len(ips))
			for _, ip := range ips {
				out = append(out, hostPort(ip.String(), port))
			}
			return out
		}
	}
	return []string{hostPort(host, port)}
}
