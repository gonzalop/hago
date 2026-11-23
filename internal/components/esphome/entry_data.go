package esphome

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/registry"
	"google.golang.org/protobuf/proto"
)

type infoKind string

const (
	infoBinarySensor infoKind = "binary_sensor"
	infoButton       infoKind = "button"
	infoClimate      infoKind = "climate"
	infoCover        infoKind = "cover"
	infoFan          infoKind = "fan"
	infoLight        infoKind = "light"
	infoLock         infoKind = "lock"
	infoNumber       infoKind = "number"
	infoSelect       infoKind = "select"
	infoSensor       infoKind = "sensor"
	infoSwitch       infoKind = "switch"
	infoText         infoKind = "text"
	infoTextSensor   infoKind = "text_sensor"
	infoValve        infoKind = "valve"
	infoWaterHeater  infoKind = "water_heater"
)

type stateKind string

const (
	stateKindNone         stateKind = ""
	stateKindBinarySensor stateKind = "binary_sensor"
	stateKindClimate      stateKind = "climate"
	stateKindCover        stateKind = "cover"
	stateKindFan          stateKind = "fan"
	stateKindLight        stateKind = "light"
	stateKindLock         stateKind = "lock"
	stateKindNumber       stateKind = "number"
	stateKindSelect       stateKind = "select"
	stateKindSensor       stateKind = "sensor"
	stateKindSwitch       stateKind = "switch"
	stateKindText         stateKind = "text"
	stateKindTextSensor   stateKind = "text_sensor"
	stateKindValve        stateKind = "valve"
	stateKindWaterHeater  stateKind = "water_heater"
)

type deviceEntityKey struct {
	deviceID uint32
	key      uint32
}

type stateSlot struct {
	kind     stateKind
	deviceID uint32
	key      uint32
}

type infoSlot struct {
	kind     infoKind
	deviceID uint32
	key      uint32
}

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

type commonInfo struct {
	infoKind          infoKind
	stateKind         stateKind
	platformDomain    string
	objectID          string
	key               uint32
	deviceID          uint32
	name              string
	icon              string
	disabledByDefault bool
	entityCategory    pb.EntityCategory
}

func extractCommonInfo(info proto.Message) (commonInfo, bool) {
	switch m := info.(type) {
	case *pb.ListEntitiesBinarySensorResponse:
		return commonInfo{
			infoKind: infoBinarySensor, stateKind: stateKindBinarySensor, platformDomain: "binary_sensor",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesSensorResponse:
		return commonInfo{
			infoKind: infoSensor, stateKind: stateKindSensor, platformDomain: "sensor",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesTextSensorResponse:
		return commonInfo{
			infoKind: infoTextSensor, stateKind: stateKindTextSensor, platformDomain: "sensor",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesSwitchResponse:
		return commonInfo{
			infoKind: infoSwitch, stateKind: stateKindSwitch, platformDomain: "switch",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesButtonResponse:
		return commonInfo{
			infoKind: infoButton, stateKind: stateKindNone, platformDomain: "button",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesNumberResponse:
		return commonInfo{
			infoKind: infoNumber, stateKind: stateKindNumber, platformDomain: "number",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesSelectResponse:
		return commonInfo{
			infoKind: infoSelect, stateKind: stateKindSelect, platformDomain: "select",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesTextResponse:
		return commonInfo{
			infoKind: infoText, stateKind: stateKindText, platformDomain: "text",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesLightResponse:
		return commonInfo{
			infoKind: infoLight, stateKind: stateKindLight, platformDomain: "light",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesCoverResponse:
		return commonInfo{
			infoKind: infoCover, stateKind: stateKindCover, platformDomain: "cover",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesFanResponse:
		return commonInfo{
			infoKind: infoFan, stateKind: stateKindFan, platformDomain: "fan",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesClimateResponse:
		return commonInfo{
			infoKind: infoClimate, stateKind: stateKindClimate, platformDomain: "climate",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesValveResponse:
		return commonInfo{
			infoKind: infoValve, stateKind: stateKindValve, platformDomain: "valve",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesLockResponse:
		return commonInfo{
			infoKind: infoLock, stateKind: stateKindLock, platformDomain: "lock",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	case *pb.ListEntitiesWaterHeaterResponse:
		return commonInfo{
			infoKind: infoWaterHeater, stateKind: stateKindWaterHeater, platformDomain: "water_heater",
			objectID: m.ObjectId, key: m.Key, deviceID: m.DeviceId, name: m.Name,
			icon: m.Icon, disabledByDefault: m.DisabledByDefault, entityCategory: m.EntityCategory,
		}, true
	default:
		return commonInfo{}, false
	}
}

func stateMeta(msg proto.Message) (stateSlot, bool) {
	switch m := msg.(type) {
	case *pb.BinarySensorStateResponse:
		return stateSlot{kind: stateKindBinarySensor, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.SensorStateResponse:
		return stateSlot{kind: stateKindSensor, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.TextSensorStateResponse:
		return stateSlot{kind: stateKindTextSensor, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.SwitchStateResponse:
		return stateSlot{kind: stateKindSwitch, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.NumberStateResponse:
		return stateSlot{kind: stateKindNumber, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.SelectStateResponse:
		return stateSlot{kind: stateKindSelect, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.TextStateResponse:
		return stateSlot{kind: stateKindText, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.LightStateResponse:
		return stateSlot{kind: stateKindLight, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.CoverStateResponse:
		return stateSlot{kind: stateKindCover, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.FanStateResponse:
		return stateSlot{kind: stateKindFan, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.ClimateStateResponse:
		return stateSlot{kind: stateKindClimate, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.ValveStateResponse:
		return stateSlot{kind: stateKindValve, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.LockStateResponse:
		return stateSlot{kind: stateKindLock, deviceID: m.DeviceId, key: m.Key}, true
	case *pb.WaterHeaterStateResponse:
		return stateSlot{kind: stateKindWaterHeater, deviceID: m.DeviceId, key: m.Key}, true
	default:
		return stateSlot{}, false
	}
}

func withDeviceID(msg proto.Message, deviceID uint32) proto.Message {
	cloned := proto.Clone(msg)
	switch m := cloned.(type) {
	case *pb.BinarySensorStateResponse:
		m.DeviceId = deviceID
	case *pb.SensorStateResponse:
		m.DeviceId = deviceID
	case *pb.TextSensorStateResponse:
		m.DeviceId = deviceID
	case *pb.SwitchStateResponse:
		m.DeviceId = deviceID
	case *pb.NumberStateResponse:
		m.DeviceId = deviceID
	case *pb.SelectStateResponse:
		m.DeviceId = deviceID
	case *pb.TextStateResponse:
		m.DeviceId = deviceID
	case *pb.LightStateResponse:
		m.DeviceId = deviceID
	case *pb.CoverStateResponse:
		m.DeviceId = deviceID
	case *pb.FanStateResponse:
		m.DeviceId = deviceID
	case *pb.ClimateStateResponse:
		m.DeviceId = deviceID
	case *pb.ValveStateResponse:
		m.DeviceId = deviceID
	case *pb.LockStateResponse:
		m.DeviceId = deviceID
	case *pb.WaterHeaterStateResponse:
		m.DeviceId = deviceID
	}
	return cloned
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

	mu                 sync.RWMutex
	Available          bool
	ExpectedDisconnect bool
	APIVersion         api.Version
	DeviceInfo         *pb.DeviceInfoResponse
	Entities           []proto.Message
	Services           []*pb.ListEntitiesServicesResponse
	States             map[stateSlot]proto.Message
	StaleStates        map[stateSlot]struct{}
	Info               map[infoKind]map[deviceEntityKey]proto.Message
	MainDeviceEntryID  string
	SubDeviceIDs       map[uint32]struct{}
	ChildDeviceIDs     map[uint32]struct{}
	Conn               *api.Conn
	Reconnect          *api.ReconnectClient
	Store              *EntryStore

	platformMu      sync.Mutex
	LoadedPlatforms map[string]struct{}

	subMu            sync.Mutex
	nextSubID        uint64
	staticInfoSubs   map[infoKind]map[uint64]func(context.Context, []proto.Message)
	keyInfoSubs      map[infoSlot]map[uint64]func(proto.Message)
	removalSubs      map[infoSlot]map[uint64]func()
	stateSubs        map[stateSlot]func()
	deviceUpdateSubs map[uint64]func()
}

func newRuntimeEntryData(entryID, title string, store *EntryStore) *RuntimeEntryData {
	return &RuntimeEntryData{
		EntryID:          entryID,
		Title:            title,
		States:           map[stateSlot]proto.Message{},
		StaleStates:      map[stateSlot]struct{}{},
		Info:             map[infoKind]map[deviceEntityKey]proto.Message{},
		SubDeviceIDs:     map[uint32]struct{}{},
		ChildDeviceIDs:   map[uint32]struct{}{},
		LoadedPlatforms:  map[string]struct{}{},
		staticInfoSubs:   map[infoKind]map[uint64]func(context.Context, []proto.Message){},
		keyInfoSubs:      map[infoSlot]map[uint64]func(proto.Message){},
		removalSubs:      map[infoSlot]map[uint64]func(){},
		stateSubs:        map[stateSlot]func(){},
		deviceUpdateSubs: map[uint64]func(){},
		Store:            store,
	}
}

func (d *RuntimeEntryData) setSubDevices(di *pb.DeviceInfoResponse) {
	d.SubDeviceIDs = map[uint32]struct{}{}
	d.ChildDeviceIDs = map[uint32]struct{}{}
	if di == nil {
		return
	}
	for _, sd := range di.Devices {
		switch sd.Relation {
		case pb.DeviceRelation_DEVICE_RELATION_VIA:
			d.SubDeviceIDs[sd.DeviceId] = struct{}{}
		case pb.DeviceRelation_DEVICE_RELATION_CHILD:
			d.SubDeviceIDs[sd.DeviceId] = struct{}{}
			d.ChildDeviceIDs[sd.DeviceId] = struct{}{}
		}
	}
}

func (d *RuntimeEntryData) loadedPlatformsList() []string {
	d.platformMu.Lock()
	defer d.platformMu.Unlock()
	out := make([]string, 0, len(d.LoadedPlatforms))
	for k := range d.LoadedPlatforms {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (d *RuntimeEntryData) snapshot() *EntrySnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	snap := &EntrySnapshot{
		DeviceInfo: d.DeviceInfo,
		APIVersion: d.APIVersion,
		Entities:   append([]proto.Message(nil), d.Entities...),
		Services:   append([]*pb.ListEntitiesServicesResponse(nil), d.Services...),
	}
	if d.DeviceInfo != nil && d.DeviceInfo.HasDeepSleep {
		snap.ExpectedDisconnect = d.ExpectedDisconnect
		for _, st := range d.States {
			snap.States = append(snap.States, st)
		}
	}
	return snap
}

func (d *RuntimeEntryData) subscribeStaticInfo(kind infoKind, fn func(context.Context, []proto.Message)) func() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.nextSubID++
	id := d.nextSubID
	m := d.staticInfoSubs[kind]
	if m == nil {
		m = map[uint64]func(context.Context, []proto.Message){}
		d.staticInfoSubs[kind] = m
	}
	m[id] = fn
	return func() {
		d.subMu.Lock()
		delete(d.staticInfoSubs[kind], id)
		d.subMu.Unlock()
	}
}

func (d *RuntimeEntryData) subscribeKeyInfo(slot infoSlot, fn func(proto.Message)) func() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.nextSubID++
	id := d.nextSubID
	m := d.keyInfoSubs[slot]
	if m == nil {
		m = map[uint64]func(proto.Message){}
		d.keyInfoSubs[slot] = m
	}
	m[id] = fn
	return func() {
		d.subMu.Lock()
		if subs := d.keyInfoSubs[slot]; subs != nil {
			delete(subs, id)
			if len(subs) == 0 {
				delete(d.keyInfoSubs, slot)
			}
		}
		d.subMu.Unlock()
	}
}

func (d *RuntimeEntryData) subscribeEntityRemoval(slot infoSlot, fn func()) func() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.nextSubID++
	id := d.nextSubID
	m := d.removalSubs[slot]
	if m == nil {
		m = map[uint64]func(){}
		d.removalSubs[slot] = m
	}
	m[id] = fn
	return func() {
		d.subMu.Lock()
		if subs := d.removalSubs[slot]; subs != nil {
			delete(subs, id)
			if len(subs) == 0 {
				delete(d.removalSubs, slot)
			}
		}
		d.subMu.Unlock()
	}
}

func (d *RuntimeEntryData) signalEntityRemoval(slot infoSlot) {
	d.subMu.Lock()
	var cbs []func()
	for _, fn := range d.removalSubs[slot] {
		cbs = append(cbs, fn)
	}
	d.subMu.Unlock()
	for _, fn := range cbs {
		fn()
	}
}

func (d *RuntimeEntryData) subscribeStateUpdate(slot stateSlot, fn func()) func() {
	d.subMu.Lock()
	d.stateSubs[slot] = fn
	d.subMu.Unlock()
	return func() {
		d.subMu.Lock()
		if cur, ok := d.stateSubs[slot]; ok && fmt.Sprintf("%p", cur) == fmt.Sprintf("%p", fn) {
			delete(d.stateSubs, slot)
		}
		d.subMu.Unlock()
	}
}

func (d *RuntimeEntryData) subscribeDeviceUpdate(fn func()) func() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.nextSubID++
	id := d.nextSubID
	d.deviceUpdateSubs[id] = fn
	return func() {
		d.subMu.Lock()
		delete(d.deviceUpdateSubs, id)
		d.subMu.Unlock()
	}
}

func (d *RuntimeEntryData) notifyDeviceUpdate() {
	d.subMu.Lock()
	cbs := make([]func(), 0, len(d.deviceUpdateSubs))
	for _, fn := range d.deviceUpdateSubs {
		cbs = append(cbs, fn)
	}
	d.subMu.Unlock()
	for _, fn := range cbs {
		fn()
	}
}

func (d *RuntimeEntryData) notifyKeyInfos(infos []proto.Message) {
	type pending struct {
		fn   func(proto.Message)
		info proto.Message
	}
	var list []pending
	d.subMu.Lock()
	for _, info := range infos {
		ci, ok := extractCommonInfo(info)
		if !ok {
			continue
		}
		slot := infoSlot{kind: ci.infoKind, deviceID: ci.deviceID, key: ci.key}
		for _, fn := range d.keyInfoSubs[slot] {
			list = append(list, pending{fn: fn, info: info})
		}
	}
	d.subMu.Unlock()
	for _, p := range list {
		p.fn(p.info)
	}
}

func (d *RuntimeEntryData) notifyRekeys(kind infoKind, rekeys [][2]proto.Message) {
	type pending struct {
		fn   func(proto.Message)
		info proto.Message
	}
	var list []pending
	d.subMu.Lock()
	for _, pair := range rekeys {
		oldCI, ok1 := extractCommonInfo(pair[0])
		if !ok1 {
			continue
		}
		slot := infoSlot{kind: kind, deviceID: oldCI.deviceID, key: oldCI.key}
		for _, fn := range d.keyInfoSubs[slot] {
			list = append(list, pending{fn: fn, info: pair[1]})
		}
	}
	d.subMu.Unlock()
	for _, p := range list {
		p.fn(p.info)
	}
}

func (d *RuntimeEntryData) markStatesStale() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for slot := range d.States {
		d.StaleStates[slot] = struct{}{}
	}
}

func (d *RuntimeEntryData) updateState(msg proto.Message, log *slog.Logger) {
	slot, ok := stateMeta(msg)
	if !ok {
		return
	}

	d.mu.Lock()
	prev := d.States[slot]
	_, stale := d.StaleStates[slot]
	forceUpdate := false
	if slot.kind == stateKindSensor {
		if sensorInfos := d.Info[infoSensor]; sensorInfos != nil {
			if si, ok := sensorInfos[deviceEntityKey{deviceID: slot.deviceID, key: slot.key}].(*pb.ListEntitiesSensorResponse); ok && si.ForceUpdate {
				forceUpdate = true
			}
		}
	}
	if prev != nil && proto.Equal(prev, msg) && !stale && !forceUpdate {
		d.mu.Unlock()
		return
	}
	delete(d.StaleStates, slot)
	d.States[slot] = msg
	d.mu.Unlock()

	d.subMu.Lock()
	fn := d.stateSubs[slot]
	d.subMu.Unlock()
	if fn != nil {
		defer func() {
			if r := recover(); r != nil && log != nil {
				log.Error("esphome state subscriber panicked", "recover", r)
			}
		}()
		fn()
	}
}

func (d *RuntimeEntryData) ensurePlatformsLoaded(ctx context.Context, e *ESPHome, entry *configentries.Entry, platforms []string) {
	if e == nil || e.o.ConfigEntries == nil || e.o.Entities == nil {
		return
	}
	d.platformMu.Lock()
	defer d.platformMu.Unlock()
	var needed []string
	for _, p := range platforms {
		if _, loaded := d.LoadedPlatforms[p]; !loaded {
			if e.o.Entities.Component(p) != nil {
				needed = append(needed, p)
			}
		}
	}
	if len(needed) == 0 {
		return
	}
	sort.Strings(needed)
	if err := e.o.ConfigEntries.ForwardSetups(ctx, entry, needed); err != nil {
		e.log.Debug("failed to forward esphome platforms", "platforms", needed, "error", err)
		return
	}
	for _, p := range needed {
		d.LoadedPlatforms[p] = struct{}{}
	}
}

func (d *RuntimeEntryData) updateStaticInfos(ctx context.Context, e *ESPHome, entry *configentries.Entry, infos []proto.Message, _ string) {
	d.mu.RLock()
	subDeviceIDs := d.SubDeviceIDs
	d.mu.RUnlock()

	neededSet := map[string]struct{}{}
	infosByKind := map[infoKind][]proto.Message{}
	var unsupported []uint32

	for _, info := range infos {
		ci, ok := extractCommonInfo(info)
		if !ok {
			continue
		}
		if ci.deviceID != 0 {
			if _, ok := subDeviceIDs[ci.deviceID]; !ok {
				unsupported = append(unsupported, ci.deviceID)
				continue
			}
		}
		neededSet[ci.platformDomain] = struct{}{}
		infosByKind[ci.infoKind] = append(infosByKind[ci.infoKind], info)
	}
	if len(unsupported) > 0 && e != nil {
		e.log.Warn("ignoring esphome entities on unsupported sub-devices", "device_ids", unsupported)
	}

	needed := make([]string, 0, len(neededSet))
	for p := range neededSet {
		needed = append(needed, p)
	}
	d.ensurePlatformsLoaded(ctx, e, entry, needed)

	d.subMu.Lock()
	type dispatchItem struct {
		cb    func(context.Context, []proto.Message)
		infos []proto.Message
	}
	var dispatches []dispatchItem
	for kind, subs := range d.staticInfoSubs {
		list := infosByKind[kind]
		for _, cb := range subs {
			dispatches = append(dispatches, dispatchItem{cb: cb, infos: list})
		}
	}
	d.subMu.Unlock()

	for _, item := range dispatches {
		item.cb(ctx, item.infos)
	}
}

func (d *RuntimeEntryData) deviceEntryFor(e *ESPHome, deviceID uint32) *registry.DeviceEntry {
	if e == nil || e.o.Registries == nil {
		return nil
	}
	dr := e.o.Registries.Devices
	d.mu.RLock()
	di := d.DeviceInfo
	mainID := d.MainDeviceEntryID
	_, isChild := d.ChildDeviceIDs[deviceID]
	d.mu.RUnlock()
	if di == nil {
		if mainID != "" && deviceID == 0 {
			return dr.Get(mainID)
		}
		return nil
	}
	if deviceID != 0 {
		ident := [2]string{Domain, fmt.Sprintf("%s_%d", di.MacAddress, deviceID)}
		if isChild {
			return dr.GetChildDeviceByIdentifier(ident, d.EntryID)
		}
		return dr.GetDeviceByIdentifier(ident, d.EntryID)
	}
	if dev := dr.GetDeviceByConnection([2]string{registry.ConnectionNetworkMAC, di.MacAddress}, d.EntryID); dev != nil {
		return dev
	}
	if mainID != "" {
		return dr.Get(mainID)
	}
	return nil
}

func (d *RuntimeEntryData) isAvailable() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.DeviceInfo != nil && d.DeviceInfo.HasDeepSleep {
		return d.ExpectedDisconnect
	}
	return d.Available
}
