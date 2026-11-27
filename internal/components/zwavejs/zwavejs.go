package zwavejs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Options configures the Z-Wave JS integration.
type Options struct {
	Hass             *core.Hass
	ConfigEntries    *configentries.Manager
	Registries       *registry.Registries
	Entities         *entity.Manager
	WS               *wsapi.API
	HTTP             *httpapi.Server
	DeviceAutomation *deviceautomation.Env
	Triggers         *trigger.Env
	Conditions       *condition.Env
	Log              *slog.Logger

	// GetServerVersion optionally overrides client.GetServerVersion (for tests).
	GetServerVersion func(ctx context.Context, url string) (*client.VersionInfo, error)
}

// ZWaveJS coordinates zwave_js config entries, server connections, and registries.
type ZWaveJS struct {
	o   Options
	log *slog.Logger

	setupOnce sync.Once
	mu        sync.RWMutex
	entries   map[string]*EntryRuntime

	// deviceAdded are the EVENT_DEVICE_ADDED_TO_REGISTRY listeners.
	deviceAdded deviceAddedListeners
}

// ensureSetup registers integration-wide services, WS commands, triggers,
// conditions, and device automations once when the first zwave_js entry sets up
// (matching HA's async_setup, so unconfigured instances don't expose zwave_js services).
func (z *ZWaveJS) ensureSetup() {
	z.setupOnce.Do(func() {
		z.RegisterServices()
		if z.o.WS != nil {
			z.RegisterWS(z.o.WS)
		}
		if z.o.HTTP != nil {
			if err := z.registerFirmwareUploadView(z.o.HTTP); err != nil {
				z.log.Error("Registering the firmware upload view failed", "err", err)
			}
		}
		if z.o.Triggers != nil {
			z.RegisterTriggers(z.o.Triggers)
		}
		if z.o.Conditions != nil {
			z.RegisterConditions(z.o.Conditions)
		}
		if z.o.DeviceAutomation != nil {
			z.RegisterDeviceAutomations(z.o.DeviceAutomation)
		}
	})
}

// Register registers the zwave_js integration with the config entries manager.
func Register(o Options) *ZWaveJS {
	log := o.Log
	if log == nil {
		if o.Hass != nil && o.Hass.Log != nil {
			log = o.Hass.Log
		} else {
			log = slog.Default()
		}
	}
	log = log.With("logger", "homeassistant.components."+Domain)

	z := &ZWaveJS{
		o:       o,
		log:     log,
		entries: make(map[string]*EntryRuntime),
	}

	o.ConfigEntries.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			Version:             ConfigFlowVersion,
			MinorVersion:        ConfigFlowMinorVersion,
			SupportsReconfigure: true,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return newConfigFlow(z, cf)
			},
		},
		Setup:     z.setupEntry,
		Unload:    z.unloadEntry,
		Migrate:   z.migrateEntry,
		Platforms: z.platformSetups(),
	})

	return z
}

// Runtime returns the active EntryRuntime for a loaded config entry, or nil.
func (z *ZWaveJS) Runtime(entryID string) *EntryRuntime {
	z.mu.RLock()
	defer z.mu.RUnlock()
	return z.entries[entryID]
}

// NodeForDevice resolves a device registry ID to its active Driver and Node.
func (z *ZWaveJS) NodeForDevice(deviceID string) (*client.Driver, *client.Node, error) {
	if z.o.Registries == nil {
		return nil, nil, errors.New("device registry unavailable")
	}
	dev, ce := z.o.Registries.Devices.ForDomain(deviceID, Domain)
	if dev == nil {
		return nil, nil, fmt.Errorf("Device ID %s is not valid", deviceID)
	}
	if ce == nil {
		return nil, nil, fmt.Errorf("Device %s is not from an existing zwave_js config entry", deviceID)
	}
	rt := z.Runtime(ce.EntryID)
	if rt == nil {
		return nil, nil, fmt.Errorf("Device %s config entry is not loaded", deviceID)
	}
	drv := rt.Driver()
	if drv == nil {
		return nil, nil, errors.New("Driver is not ready.")
	}
	_, nodeID, ok := GetHomeAndNodeIDFromDevice(dev)
	if !ok {
		return nil, nil, fmt.Errorf("Node for device %s can't be found", deviceID)
	}
	node := drv.Controller.Node(nodeID)
	if node == nil {
		return nil, nil, fmt.Errorf("Node for device %s can't be found", deviceID)
	}
	return drv, node, nil
}

func (z *ZWaveJS) getServerVersion(ctx context.Context, url string) (*client.VersionInfo, error) {
	if z.o.GetServerVersion != nil {
		return z.o.GetServerVersion(ctx, url)
	}
	return client.GetServerVersion(ctx, url)
}

func (z *ZWaveJS) migrateEntry(_ context.Context, entry *configentries.Entry) error {
	ver, minor := entry.Version()
	if ver == 1 && minor < 2 {
		data := entry.Data().Copy()
		if nk, ok := data.GetStr(ConfNetworkKey); ok {
			data.Delete(ConfNetworkKey)
			if cur, has := data.GetStr(ConfS0LegacyKey); !has || cur == nil || cur == "" {
				_ = data.Set(ConfS0LegacyKey, nk)
			}
		}
		mv := 2
		_, err := z.o.ConfigEntries.Update(entry, configentries.Update{
			Data:         data,
			MinorVersion: &mv,
		})
		if err != nil {
			return err
		}
	}
	return nil
}
