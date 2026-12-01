package esphome

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
	"google.golang.org/protobuf/proto"
)

type entityAdapter interface {
	entity.Entity
	applyStaticInfo(info proto.Message)
	applyState(state proto.Message, hasState bool)
	writeOnDeviceUpdate() bool
}

type esphomeEntity struct {
	adapter  entityAdapter
	esp      *ESPHome
	rd       *RuntimeEntryData
	domain   string
	infoKind infoKind
	sk       stateKind
	deviceID uint32
	key      uint32
	info     proto.Message

	hasState bool
	state    proto.Message

	lastAvail bool
	subMu     sync.Mutex
	removed   bool
	keyUnsubs []func()
}

func (e *ESPHome) platformSetups() map[string]configentries.PlatformSetup {
	setupOne := func(domain string, kind infoKind, ctor func(*ESPHome, *RuntimeEntryData, proto.Message) entity.Entity) configentries.PlatformSetup {
		return func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
			rd := e.RuntimeData(entry.EntryID)
			if rd == nil {
				return nil
			}
			return e.platformSetupEntry(ctx, entry, p, rd, domain, kind, ctor)
		}
	}
	return map[string]configentries.PlatformSetup{
		"alarm_control_panel": setupOne("alarm_control_panel", infoAlarmControlPanel, newAlarmControlPanel),
		"binary_sensor":       setupOne("binary_sensor", infoBinarySensor, newBinarySensor),
		"button":              setupOne("button", infoButton, newButton),
		"camera":              setupOne("camera", infoCamera, newCamera),
		"climate":             setupOne("climate", infoClimate, newClimate),
		"cover":               setupOne("cover", infoCover, newCover),
		"date":                setupOne("date", infoDate, newDate),
		"datetime":            setupOne("datetime", infoDateTime, newDateTime),
		"event":               setupOne("event", infoEvent, newEvent),
		"fan":                 setupOne("fan", infoFan, newFan),
		"light":               setupOne("light", infoLight, newLight),
		"lock":                setupOne("lock", infoLock, newLock),
		"number":              setupOne("number", infoNumber, newNumber),
		"select":              setupOne("select", infoSelect, newSelect),
		"siren":               setupOne("siren", infoSiren, newSiren),
		"switch":              setupOne("switch", infoSwitch, newSwitch),
		"text":                setupOne("text", infoText, newText),
		"time":                setupOne("time", infoTime, newTime),
		"update":              setupOne("update", infoUpdate, newUpdate),
		"valve":               setupOne("valve", infoValve, newValve),
		"water_heater":        setupOne("water_heater", infoWaterHeater, newWaterHeater),
		"sensor": func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
			rd := e.RuntimeData(entry.EntryID)
			if rd == nil {
				return nil
			}
			if err := e.platformSetupEntry(ctx, entry, p, rd, "sensor", infoSensor, newSensor); err != nil {
				return err
			}
			return e.platformSetupEntry(ctx, entry, p, rd, "sensor", infoTextSensor, newTextSensor)
		},
	}
}

func (e *ESPHome) platformSetupEntry(
	_ context.Context,
	entry *configentries.Entry,
	p *entity.Platform,
	rd *RuntimeEntryData,
	domain string,
	kind infoKind,
	ctor func(*ESPHome, *RuntimeEntryData, proto.Message) entity.Entity,
) error {
	rd.mu.Lock()
	rd.Info[kind] = map[deviceEntityKey]proto.Message{}
	rd.mu.Unlock()

	unsub := rd.subscribeStaticInfo(kind, func(callCtx context.Context, infos []proto.Message) {
		e.staticInfoUpdated(callCtx, rd, p, domain, kind, ctor, infos)
	})
	entry.OnUnload(unsub)
	return nil
}

func (e *ESPHome) staticInfoUpdated(
	ctx context.Context,
	rd *RuntimeEntryData,
	p *entity.Platform,
	domain string,
	kind infoKind,
	ctor func(*ESPHome, *RuntimeEntryData, proto.Message) entity.Entity,
	infos []proto.Message,
) {
	rd.mu.Lock()
	di := rd.DeviceInfo
	if di == nil {
		rd.mu.Unlock()
		return
	}
	mac := di.MacAddress
	currentInfos := rd.Info[kind]
	firstInfos := len(currentInfos) == 0

	newInfos := make(map[deviceEntityKey]proto.Message, len(infos))
	uniqueIDs := make([]string, len(infos))
	newUniqueIDSet := make(map[string]struct{}, len(infos))
	for i, info := range infos {
		ci, ok := extractCommonInfo(info)
		if !ok {
			continue
		}
		newInfos[deviceEntityKey{deviceID: ci.deviceID, key: ci.key}] = info
		uid := BuildDeviceUniqueID(mac, info)
		uniqueIDs[i] = uid
		newUniqueIDSet[uid] = struct{}{}
	}

	oldInfoByUniqueID := make(map[string]deviceEntityKey, len(currentInfos))
	movableByName := map[string][]deviceEntityKey{}
	for k, existing := range currentInfos {
		ci, ok := extractCommonInfo(existing)
		if !ok {
			continue
		}
		oldUID := BuildDeviceUniqueID(mac, existing)
		oldInfoByUniqueID[oldUID] = k
		if _, kept := newUniqueIDSet[oldUID]; !kept {
			nameKey := ci.name
			if nameKey == "" {
				nameKey = ci.objectID
			}
			movableByName[nameKey] = append(movableByName[nameKey], k)
		}
	}

	var rekeys [][2]proto.Message
	type deferredInfo struct {
		info     proto.Message
		uniqueID string
	}
	var deferred []deferredInfo
	type slotMove struct {
		oldSlot deviceEntityKey
		newSlot deviceEntityKey
		sk      stateKind
	}
	var moves []slotMove
	var toRemoveSlots []infoSlot
	var addInfos []proto.Message
	var updateRegOps []func()
	newSlots := map[deviceEntityKey]struct{}{}

	var entReg *registry.EntityRegistry
	if e.o.Registries != nil {
		entReg = e.o.Registries.Entities
	}

	for i, info := range infos {
		uid := uniqueIDs[i]
		ci, ok := extractCommonInfo(info)
		if !ok {
			continue
		}
		if oldKey, found := oldInfoByUniqueID[uid]; found {
			delete(oldInfoByUniqueID, uid)
			matched := currentInfos[oldKey]
			delete(currentInfos, oldKey)
			mCI, _ := extractCommonInfo(matched)
			if mCI.key != ci.key {
				rekeys = append(rekeys, [2]proto.Message{matched, info})
			}
			continue
		}

		nameKey := ci.name
		if nameKey == "" {
			nameKey = ci.objectID
		}
		candidates := movableByName[nameKey]
		if len(candidates) == 0 {
			deferred = append(deferred, deferredInfo{info: info, uniqueID: uid})
			continue
		}
		idx := -1
		for j, ck := range candidates {
			if _, occupied := newInfos[ck]; !occupied {
				idx = j
				break
			}
		}
		if idx == -1 {
			idx = 0
		}
		pickedKey := candidates[idx]
		movableByName[nameKey] = append(candidates[:idx], candidates[idx+1:]...)
		oldInfo := currentInfos[pickedKey]
		delete(currentInfos, pickedKey)
		oldCI, _ := extractCommonInfo(oldInfo)

		moves = append(moves, slotMove{
			oldSlot: deviceEntityKey{deviceID: oldCI.deviceID, key: oldCI.key},
			newSlot: deviceEntityKey{deviceID: ci.deviceID, key: ci.key},
			sk:      ci.stateKind,
		})

		oldUID := BuildDeviceUniqueID(mac, oldInfo)
		if entReg != nil {
			entityID := entReg.GetEntityID(domain, Domain, oldUID)
			if entityID == "" {
				addInfos = append(addInfos, info)
				continue
			}
			if oldUID == uid || entReg.GetEntityID(domain, Domain, uid) == "" {
				dev := rd.deviceEntryForLocked(e, ci.deviceID)
				updateRegOps = append(updateRegOps, func() {
					var upd registry.EntityUpdate
					if oldUID != uid {
						upd.NewUniqueID = registry.Set(uid)
					}
					if dev != nil {
						upd.DeviceID = registry.Set(&dev.ID)
					}
					if upd.NewUniqueID.IsSet() || upd.DeviceID.IsSet() {
						_, _ = entReg.UpdateEntity(entityID, upd)
					}
				})
			}
		}
		toRemoveSlots = append(toRemoveSlots, infoSlot{kind: kind, deviceID: oldCI.deviceID, key: oldCI.key})
		addInfos = append(addInfos, info)
	}

	if len(moves) > 0 {
		carried := map[stateSlot]proto.Message{}
		for _, mv := range moves {
			if mv.sk == stateKindNone {
				continue
			}
			oldS := stateSlot{kind: mv.sk, deviceID: mv.oldSlot.deviceID, key: mv.oldSlot.key}
			newS := stateSlot{kind: mv.sk, deviceID: mv.newSlot.deviceID, key: mv.newSlot.key}
			if st, ok := rd.States[oldS]; ok {
				delete(rd.States, oldS)
				if mv.oldSlot.key == mv.newSlot.key {
					carried[newS] = withDeviceID(st, mv.newSlot.deviceID)
				}
			}
		}
		for _, mv := range moves {
			if mv.sk != stateKindNone {
				delete(rd.States, stateSlot{kind: mv.sk, deviceID: mv.newSlot.deviceID, key: mv.newSlot.key})
			}
		}
		maps.Copy(rd.States, carried)
	}

	for _, d := range deferred {
		ci, _ := extractCommonInfo(d.info)
		slotKey := deviceEntityKey{deviceID: ci.deviceID, key: ci.key}
		renamedInfo, found := currentInfos[slotKey]
		if !found {
			newSlots[slotKey] = struct{}{}
			addInfos = append(addInfos, d.info)
			continue
		}
		delete(currentInfos, slotKey)
		if entReg != nil {
			oldUID := BuildDeviceUniqueID(mac, renamedInfo)
			newUID := d.uniqueID
			updateRegOps = append(updateRegOps, func() {
				MigrateUniqueID(entReg, domain, oldUID, newUID)
			})
		}
	}

	var goneInfos []proto.Message
	for _, info := range currentInfos {
		goneInfos = append(goneInfos, info)
	}

	if !firstInfos && (len(rekeys) > 0 || len(goneInfos) > 0 || len(newSlots) > 0) {
		for slot := range rd.States {
			ciMatch := slotMatchesInfoKind(slot.kind, kind)
			if !ciMatch {
				continue
			}
			k := deviceEntityKey{deviceID: slot.deviceID, key: slot.key}
			_, inNew := newInfos[k]
			_, isBrandNew := newSlots[k]
			if !inNew || isBrandNew {
				delete(rd.States, slot)
			}
		}
		for slot := range rd.StaleStates {
			if !slotMatchesInfoKind(slot.kind, kind) {
				continue
			}
			k := deviceEntityKey{deviceID: slot.deviceID, key: slot.key}
			if _, inNew := newInfos[k]; !inNew {
				delete(rd.StaleStates, slot)
			}
		}
	}

	rd.Info[kind] = newInfos
	rd.mu.Unlock()

	for _, fn := range updateRegOps {
		fn()
	}
	for _, slot := range toRemoveSlots {
		rd.signalEntityRemoval(slot)
	}
	if len(rekeys) > 0 {
		rd.notifyRekeys(kind, rekeys)
	}
	for _, gi := range goneInfos {
		if entReg != nil {
			if entityID := entReg.GetEntityID(domain, Domain, BuildDeviceUniqueID(mac, gi)); entityID != "" {
				entReg.Remove(entityID)
				continue
			}
		}
		if gci, ok := extractCommonInfo(gi); ok {
			rd.signalEntityRemoval(infoSlot{kind: kind, deviceID: gci.deviceID, key: gci.key})
		}
	}
	if len(infos) > 0 {
		rd.notifyKeyInfos(infos)
	}
	if entReg != nil {
		for _, info := range addInfos {
			newUID := BuildDeviceUniqueID(mac, info)
			if newUID == "" || entReg.GetEntityID(domain, Domain, newUID) != "" {
				continue
			}
			for _, ver := range []int{2, 1} {
				oldUID := buildLegacyDeviceUniqueID(mac, info, ver)
				MigrateUniqueID(entReg, domain, oldUID, newUID)
			}
		}
	}
	if len(addInfos) > 0 && p != nil {
		addEntities := make([]entity.Entity, 0, len(addInfos))
		for _, info := range addInfos {
			addEntities = append(addEntities, ctor(e, rd, info))
		}
		if err := p.AddEntities(ctx, addEntities, false, nil); err != nil {
			e.log.Warn("failed to add esphome entities", "domain", domain, "error", err)
		}
	}
}

func slotMatchesInfoKind(sk stateKind, ik infoKind) bool {
	switch ik {
	case infoAlarmControlPanel:
		return sk == stateKindAlarmControlPanel
	case infoBinarySensor:
		return sk == stateKindBinarySensor
	case infoCamera:
		return sk == stateKindCamera
	case infoClimate:
		return sk == stateKindClimate
	case infoCover:
		return sk == stateKindCover
	case infoDate:
		return sk == stateKindDate
	case infoDateTime:
		return sk == stateKindDateTime
	case infoEvent:
		return sk == stateKindEvent
	case infoFan:
		return sk == stateKindFan
	case infoLight:
		return sk == stateKindLight
	case infoLock:
		return sk == stateKindLock
	case infoNumber:
		return sk == stateKindNumber
	case infoSelect:
		return sk == stateKindSelect
	case infoSensor:
		return sk == stateKindSensor
	case infoSiren:
		return sk == stateKindSiren
	case infoTextSensor:
		return sk == stateKindTextSensor
	case infoSwitch:
		return sk == stateKindSwitch
	case infoText:
		return sk == stateKindText
	case infoTime:
		return sk == stateKindTime
	case infoUpdate:
		return sk == stateKindUpdate
	case infoValve:
		return sk == stateKindValve
	case infoWaterHeater:
		return sk == stateKindWaterHeater
	default:
		return false
	}
}

func apiVersionLessThan(v api.Version, major, minor uint32) bool {
	if v.Major == 0 {
		return false
	}
	return v.Major < major || (v.Major == major && v.Minor < minor)
}

func (d *RuntimeEntryData) deviceEntryForLocked(e *ESPHome, deviceID uint32) *registry.DeviceEntry {
	if e == nil || e.o.Registries == nil {
		return nil
	}
	dr := e.o.Registries.Devices
	di := d.DeviceInfo
	_, isChild := d.ChildDeviceIDs[deviceID]
	if di == nil {
		if d.MainDeviceEntryID != "" && deviceID == 0 {
			return dr.Get(d.MainDeviceEntryID)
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
	if d.MainDeviceEntryID != "" {
		return dr.Get(d.MainDeviceEntryID)
	}
	return nil
}

func initEsphomeEntity(adapter entityAdapter, dst **esphomeEntity, esp *ESPHome, rd *RuntimeEntryData, domain string, info proto.Message) {
	ci, _ := extractCommonInfo(info)
	ee := &esphomeEntity{
		adapter:  adapter,
		esp:      esp,
		rd:       rd,
		domain:   domain,
		infoKind: ci.infoKind,
		sk:       ci.stateKind,
		deviceID: ci.deviceID,
		key:      ci.key,
		info:     info,
	}
	*dst = ee

	b := adapter.EntityBase()
	b.Attr.HasEntityName = entity.Set(true)
	b.Attr.ShouldPoll = entity.Set(false)
	b.SetDeviceEntry(rd.deviceEntryFor(esp, ci.deviceID))

	avail := rd.isAvailable()
	ee.lastAvail = avail
	b.Attr.Available = entity.Set(avail)

	ee.applyCommonStaticInfoLocked(info)
	adapter.applyStaticInfo(info)
	adapter.applyState(nil, false)
}

func (ee *esphomeEntity) applyCommonStaticInfoLocked(info proto.Message) {
	ci, ok := extractCommonInfo(info)
	if !ok {
		return
	}
	ee.rd.mu.RLock()
	di := ee.rd.DeviceInfo
	ee.rd.mu.RUnlock()

	b := ee.adapter.EntityBase()
	ee.info = info
	if di != nil {
		uid := BuildDeviceUniqueID(di.MacAddress, info)
		b.Attr.UniqueID = &uid
	}
	b.Attr.RegistryEnabledDefault = entity.Set(!ci.disabledByDefault)
	b.Attr.Name = entity.Set(optStrPtr(ci.name))
	b.Attr.EntityCategory = entity.Set(mapEntityCategory(ci.entityCategory))
	// shortcut: raw icon strings are passed through without cv.icon prefix validation.
	b.Attr.Icon = entity.Set(optStrPtr(ci.icon))
}

func (ee *esphomeEntity) currentKey() uint32 {
	var key uint32
	ee.adapter.EntityBase().Mutate(func() {
		key = ee.key
	})
	return key
}

func (ee *esphomeEntity) addedToHass() {
	b := ee.adapter.EntityBase()

	devUnsub := ee.rd.subscribeDeviceUpdate(ee.onDeviceUpdate)
	ee.setKeySubs(ee.currentKey(), false)

	b.OnRemove(func() {
		devUnsub()
		ee.markRemovedAndUnsubscribe()
	})

	b.Mutate(func() {
		ee.updateStateFromEntryDataLocked()
		ee.adapter.applyState(ee.state, ee.hasState)
	})
}

func (ee *esphomeEntity) setKeySubs(key uint32, requireExisting bool) {
	ee.subMu.Lock()
	if ee.removed || (requireExisting && len(ee.keyUnsubs) == 0) {
		ee.subMu.Unlock()
		return
	}
	old := ee.keyUnsubs
	var unsubs []func()
	if ee.sk != stateKindNone {
		unsubs = append(unsubs, ee.rd.subscribeStateUpdate(
			stateSlot{kind: ee.sk, deviceID: ee.deviceID, key: key},
			ee.onStateUpdate,
		))
	}
	slot := infoSlot{kind: ee.infoKind, deviceID: ee.deviceID, key: key}
	unsubs = append(unsubs,
		ee.rd.subscribeKeyInfo(slot, ee.onStaticInfoUpdate),
		ee.rd.subscribeEntityRemoval(slot, ee.onRemovalSignal),
	)
	ee.keyUnsubs = unsubs
	ee.subMu.Unlock()
	for _, fn := range old {
		fn()
	}
}

func (ee *esphomeEntity) markRemovedAndUnsubscribe() {
	ee.subMu.Lock()
	ee.removed = true
	old := ee.keyUnsubs
	ee.keyUnsubs = nil
	ee.subMu.Unlock()
	for _, fn := range old {
		fn()
	}
}

func (ee *esphomeEntity) onRemovalSignal() {
	entity.Remove(context.Background(), ee.adapter, false)
}

func (ee *esphomeEntity) onStaticInfoUpdate(info proto.Message) {
	ci, ok := extractCommonInfo(info)
	if !ok {
		return
	}
	var rekeyed bool
	ee.adapter.EntityBase().Mutate(func() {
		rekeyed = ci.key != ee.key
		ee.applyCommonStaticInfoLocked(info)
		if rekeyed {
			ee.key = ci.key
		}
		ee.adapter.applyStaticInfo(info)
	})
	if rekeyed {
		ee.setKeySubs(ee.currentKey(), true)
	}
}

func (ee *esphomeEntity) updateStateFromEntryDataLocked() {
	if ee.sk == stateKindNone {
		return
	}
	slot := stateSlot{kind: ee.sk, deviceID: ee.deviceID, key: ee.key}
	ee.rd.mu.RLock()
	st, ok := ee.rd.States[slot]
	ee.rd.mu.RUnlock()
	ee.hasState = ok
	ee.state = st
}

func (ee *esphomeEntity) onStateUpdate() {
	ee.adapter.EntityBase().Mutate(func() {
		ee.updateStateFromEntryDataLocked()
		ee.adapter.applyState(ee.state, ee.hasState)
	})
	entity.WriteState(ee.adapter)
}

func (ee *esphomeEntity) onDeviceUpdate() {
	avail := ee.rd.isAvailable()
	var changed bool
	ee.adapter.EntityBase().Mutate(func() {
		changed = ee.lastAvail != avail
		ee.lastAvail = avail
		ee.adapter.EntityBase().Attr.Available = entity.Set(avail)
	})
	if l, ok := ee.adapter.(interface{ onDeviceUpdated(bool) }); ok {
		l.onDeviceUpdated(avail)
	}
	if !avail || changed || ee.adapter.writeOnDeviceUpdate() {
		entity.WriteState(ee.adapter)
	}
}

func (ee *esphomeEntity) sendCommand(msg proto.Message) error {
	ee.rd.mu.RLock()
	conn := ee.rd.Conn
	di := ee.rd.DeviceInfo
	ee.rd.mu.RUnlock()
	devName := ee.rd.Title
	if di != nil && di.Name != "" {
		devName = di.Name
	}
	if conn == nil {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Error communicating with %s: not connected", devName)}
	}
	if err := conn.Send(msg); err != nil {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Error communicating with %s: %v", devName, err)}
	}
	return nil
}

func optStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func mapEntityCategory(cat pb.EntityCategory) *string {
	switch cat {
	case pb.EntityCategory_ENTITY_CATEGORY_CONFIG:
		s := "config"
		return &s
	case pb.EntityCategory_ENTITY_CATEGORY_DIAGNOSTIC:
		s := "diagnostic"
		return &s
	default:
		return nil
	}
}

func tryParseDeviceClass(valid []string, raw string) *string {
	if raw == "" {
		return nil
	}
	v := strings.ToLower(raw)
	if slices.Contains(valid, v) {
		return &v
	}
	return nil
}
