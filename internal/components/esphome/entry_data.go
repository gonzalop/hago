package esphome

import (
	"fmt"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/registry"
	"google.golang.org/protobuf/proto"
)

// ComponentTypeAndObjectID returns the ESPHome component type (matching
// aioesphomeapi's COMPONENT_TYPE_TO_INFO keys) and object_id for a
// ListEntities*Response message.
func ComponentTypeAndObjectID(info proto.Message) (componentType, objectID string, deviceID uint32, ok bool) {
	switch m := info.(type) {
	case *pb.ListEntitiesAlarmControlPanelResponse:
		return "alarm_control_panel", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesBinarySensorResponse:
		return "binary_sensor", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesButtonResponse:
		return "button", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesCameraResponse:
		return "camera", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesClimateResponse:
		return "climate", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesCoverResponse:
		return "cover", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesDateResponse:
		return "date", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesDateTimeResponse:
		return "datetime", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesEventResponse:
		return "event", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesFanResponse:
		return "fan", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesInfraredResponse:
		return "infrared", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesLightResponse:
		return "light", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesLockResponse:
		return "lock", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesMediaPlayerResponse:
		return "media_player", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesNumberResponse:
		return "number", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesSelectResponse:
		return "select", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesSensorResponse:
		return "sensor", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesSirenResponse:
		return "siren", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesSwitchResponse:
		return "switch", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesTextResponse:
		return "text", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesTextSensorResponse:
		return "text_sensor", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesTimeResponse:
		return "time", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesUpdateResponse:
		return "update", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesValveResponse:
		return "valve", m.ObjectId, m.DeviceId, true
	case *pb.ListEntitiesWaterHeaterResponse:
		return "water_heater", m.ObjectId, m.DeviceId, true
	default:
		return "", "", 0, false
	}
}

// BuildDeviceUniqueID builds the HA entity unique_id matching
// aioesphomeapi.build_device_unique_id: "<MAC>-<component>-<object_id>" (or
// "<MAC>-<device_id>-<component>-<object_id>" when device_id != 0).
func BuildDeviceUniqueID(mac string, info proto.Message) string {
	comp, objID, devID, ok := ComponentTypeAndObjectID(info)
	if !ok {
		return ""
	}
	upperMAC := strings.ToUpper(FormatMAC(mac))
	if devID != 0 {
		return fmt.Sprintf("%s-%d-%s-%s", upperMAC, devID, comp, objID)
	}
	return fmt.Sprintf("%s-%s-%s", upperMAC, comp, objID)
}

// MigrateUniqueID updates an entity registry entry's unique_id from oldUniqueID
// to newUniqueID if oldUniqueID exists and newUniqueID is not already claimed.
func MigrateUniqueID(entReg *registry.EntityRegistry, platformDomain, oldUniqueID, newUniqueID string) {
	if oldUniqueID == "" || newUniqueID == "" || oldUniqueID == newUniqueID {
		return
	}
	entityID := entReg.GetEntityID(platformDomain, Domain, oldUniqueID)
	if entityID == "" {
		return
	}
	if entReg.GetEntityID(platformDomain, Domain, newUniqueID) != "" {
		return
	}
	_, _ = entReg.UpdateEntity(entityID, registry.EntityUpdate{
		NewUniqueID: registry.Set(newUniqueID),
	})
}

// RuntimeEntryData holds runtime state for one ESPHome config entry.
type RuntimeEntryData struct {
	EntryID string
	Title   string

	mu                sync.RWMutex
	Available         bool
	APIVersion        api.Version
	DeviceInfo        *pb.DeviceInfoResponse
	Entities          []proto.Message
	Services          []*pb.ListEntitiesServicesResponse
	States            map[[2]uint32]proto.Message // (device_id, key) -> last state
	MainDeviceEntryID string
	SubDeviceIDs      map[uint32]struct{}
	Conn              *api.Conn
	Reconnect         *api.ReconnectClient
	Store             *EntryStore
}

func newRuntimeEntryData(entryID, title string, store *EntryStore) *RuntimeEntryData {
	return &RuntimeEntryData{
		EntryID:      entryID,
		Title:        title,
		States:       map[[2]uint32]proto.Message{},
		SubDeviceIDs: map[uint32]struct{}{},
		Store:        store,
	}
}

func (d *RuntimeEntryData) setSubDevices(di *pb.DeviceInfoResponse) {
	d.SubDeviceIDs = map[uint32]struct{}{}
	if di == nil {
		return
	}
	for _, sd := range di.Devices {
		if sd.Relation == pb.DeviceRelation_DEVICE_RELATION_VIA || sd.Relation == pb.DeviceRelation_DEVICE_RELATION_CHILD {
			d.SubDeviceIDs[sd.DeviceId] = struct{}{}
		}
	}
}

func (d *RuntimeEntryData) snapshot() *EntrySnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	snap := &EntrySnapshot{
		DeviceInfo: d.DeviceInfo,
		Entities:   append([]proto.Message(nil), d.Entities...),
		Services:   append([]*pb.ListEntitiesServicesResponse(nil), d.Services...),
	}
	for _, st := range d.States {
		snap.States = append(snap.States, st)
	}
	return snap
}
