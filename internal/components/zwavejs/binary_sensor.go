package zwavejs

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
)

const (
	openingStateClosed = 0
	openingStateOpen   = 1
	openingStateTilted = 2

	doorStatusProperty = "doorStatus"
)

var migratedNotificationTypes = map[int]bool{
	1: true, // Smoke Alarm
	4: true, // Heat Alarm
	6: true, // Access Control
	8: true, // Power Management
}

type legacyNotificationDesc struct {
	notificationType int
	states           []int
	deviceClass      string
	entityCategory   string
}

var notificationSensorMappings = []legacyNotificationDesc{
	// NotificationType 2: Carbon Monoxide
	{notificationType: 2, states: []int{1, 2}, deviceClass: "carbon_monoxide"},
	{notificationType: 2, states: []int{4, 5, 7}, deviceClass: "problem", entityCategory: "diagnostic"},
	{notificationType: 2, entityCategory: "diagnostic"},
	// NotificationType 3: Carbon Dioxide
	{notificationType: 3, states: []int{1, 2}, deviceClass: "gas"},
	{notificationType: 3, states: []int{4, 5, 7}, deviceClass: "problem", entityCategory: "diagnostic"},
	{notificationType: 3, entityCategory: "diagnostic"},
	// NotificationType 5: Water
	{notificationType: 5, states: []int{1, 2, 3, 4, 6, 7, 8, 9, 10}, deviceClass: "moisture"},
	{notificationType: 5, states: []int{11}, deviceClass: "problem", entityCategory: "diagnostic"},
	{notificationType: 5, entityCategory: "diagnostic"},
	// NotificationType 7: Home Security
	{notificationType: 7, states: []int{1, 2}, deviceClass: "safety"},
	{notificationType: 7, states: []int{3, 4, 9}, deviceClass: "tamper", entityCategory: "diagnostic"},
	{notificationType: 7, states: []int{5, 6}, deviceClass: "problem"},
	{notificationType: 7, states: []int{7, 8}, deviceClass: "motion"},
	// NotificationType 9: System
	{notificationType: 9, states: []int{1, 2, 3, 4, 6, 7}, deviceClass: "problem", entityCategory: "diagnostic"},
	// NotificationType 10: Emergency
	{notificationType: 10, states: []int{1, 2, 3}, deviceClass: "problem"},
	// NotificationType 14: Siren
	{notificationType: 14, states: []int{1}, deviceClass: "sound"},
	// NotificationType 18: Gas
	{notificationType: 18, states: []int{1, 2, 3, 4}, deviceClass: "gas"},
	{notificationType: 18, states: []int{6}, deviceClass: "problem", entityCategory: "diagnostic"},
	{notificationType: 18, entityCategory: "diagnostic"},
}

type propertyBinarySensorDesc struct {
	onStates    []string
	deviceClass string
}

var propertyBinarySensorMappings = map[string]propertyBinarySensorDesc{
	doorStatusProperty: {
		onStates:    []string{"open"},
		deviceClass: "door",
	},
}

type booleanSensorKey struct {
	cc   client.CommandClass
	prop string
}

type booleanSensorDesc struct {
	deviceClass    string
	entityCategory string
	enabledDefault *bool
}

var booleanSensorMappings = map[booleanSensorKey]booleanSensorDesc{
	{client.CCBattery, "backup"}:       {entityCategory: "diagnostic", enabledDefault: new(false)},
	{client.CCBattery, "disconnected"}: {entityCategory: "diagnostic", enabledDefault: new(false)},
	{client.CCBattery, "isLow"}:        {deviceClass: "battery", entityCategory: "diagnostic"},
	{client.CCBattery, "lowFluid"}:     {entityCategory: "diagnostic", enabledDefault: new(false)},
	{client.CCBattery, "overheating"}:  {entityCategory: "diagnostic", enabledDefault: new(false)},
	{client.CCBattery, "rechargeable"}: {entityCategory: "diagnostic", enabledDefault: new(false)},
}

func isOpeningStateNotificationValue(val *client.Value) bool {
	if val == nil || val.CommandClass != client.CCNotification {
		return false
	}
	if val.Property != client.StringKey("Access Control") {
		return false
	}
	return val.PropertyKey != nil && *val.PropertyKey == client.StringKey("Opening state")
}

func getOpeningStateNotificationValue(node *client.Node, endpoint int) *client.Value {
	pk := client.StringKey("Opening state")
	vid := valueIDForNode(node.NodeID, client.CCNotification, endpoint, client.StringKey("Access Control"), &pk)
	v, _ := node.GetValue(vid)
	return v
}

func isValidNotificationBinarySensor(info *DiscoveryInfo) bool {
	if len(info.PrimaryValue.Metadata.States) == 0 {
		return false
	}
	if isOpeningStateNotificationValue(info.PrimaryValue) {
		return false
	}
	return len(info.PrimaryValue.Metadata.States) > 1
}

func sortedStateKeys(states map[string]string) []string {
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, erri := strconv.Atoi(keys[i])
		nj, errj := strconv.Atoi(keys[j])
		if erri == nil && errj == nil {
			return ni < nj
		}
		return keys[i] < keys[j]
	})
	return keys
}

func buildBinarySensorEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	if info.IsNew {
		switch info.EntityClass {
		case "ZWaveNotificationBinarySensor":
			if !isValidNotificationBinarySensor(info) || info.EntityDescription == nil {
				return nil
			}
			var out []entity.Entity
			for _, sk := range sortedStateKeys(info.PrimaryValue.Metadata.States) {
				n, err := strconv.Atoi(sk)
				if err != nil || n == 0 {
					continue
				}
				if slices.Contains(info.EntityDescription.NotStates, n) {
					continue
				}
				if len(info.EntityDescription.States) > 0 && !slices.Contains(info.EntityDescription.States, n) {
					continue
				}
				out = append(out, newNotificationBinarySensor(rt, info, sk, nil))
			}
			return out
		case "ZWaveBooleanBinarySensor":
			return []entity.Entity{newBooleanBinarySensor(rt, info)}
		case "ZWaveOpeningStateBinarySensor":
			return []entity.Entity{newOpeningStateBinarySensor(rt, info)}
		case "ZWaveLegacyDoorStateBinarySensor":
			// shortcut: skip repair issue creation for deprecated legacy door state entities
			return []entity.Entity{newLegacyDoorStateBinarySensor(rt, info)}
		default:
			return nil
		}
	}

	switch info.PlatformHint {
	case "notification":
		if !isValidNotificationBinarySensor(info) {
			return nil
		}
		ntRaw, ok := info.PrimaryValue.Metadata.CCSpecific["notificationType"]
		if !ok {
			return nil
		}
		nt, ok := toInt(ntRaw)
		if !ok || migratedNotificationTypes[nt] {
			return nil
		}
		var out []entity.Entity
		for _, sk := range sortedStateKeys(info.PrimaryValue.Metadata.States) {
			if sk == "0" {
				continue
			}
			n, err := strconv.Atoi(sk)
			if err != nil {
				continue
			}
			var matched *legacyNotificationDesc
			for i := range notificationSensorMappings {
				d := &notificationSensorMappings[i]
				if d.notificationType == nt && (len(d.states) == 0 || slices.Contains(d.states, n)) {
					matched = d
					break
				}
			}
			out = append(out, newNotificationBinarySensor(rt, info, sk, matched))
		}
		return out
	case "property":
		if desc, ok := propertyBinarySensorMappings[info.PrimaryValue.PropertyName]; ok {
			return []entity.Entity{newPropertyBinarySensor(rt, info, desc)}
		}
		return nil
	case "config_parameter":
		return []entity.Entity{newConfigParameterBinarySensor(rt, info)}
	default:
		return []entity.Entity{newBooleanBinarySensor(rt, info)}
	}
}

type booleanBinarySensor struct {
	binarysensor.Entity
	zwaveBase
}

func newBooleanBinarySensor(rt *EntryRuntime, info *DiscoveryInfo) *booleanBinarySensor {
	e := &booleanBinarySensor{}
	e.initBase(&e.Base, rt, info)

	if !info.IsNew {
		e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
		if !info.PrimaryValue.Property.IsInt && info.PrimaryValue.Property.Str != "" {
			if desc, found := booleanSensorMappings[booleanSensorKey{info.PrimaryValue.CommandClass, info.PrimaryValue.Property.Str}]; found {
				if desc.deviceClass != "" {
					e.Attr.DeviceClass = entity.Str(desc.deviceClass)
				}
				if desc.entityCategory != "" {
					e.Attr.EntityCategory = entity.Str(desc.entityCategory)
				}
				if desc.enabledDefault != nil {
					e.Attr.RegistryEnabledDefault = entity.Set(*desc.enabledDefault)
				}
			}
		}
	}
	return e
}

func newConfigParameterBinarySensor(rt *EntryRuntime, info *DiscoveryInfo) *booleanBinarySensor {
	e := newBooleanBinarySensor(rt, info)
	e.Attr.EntityCategory = entity.Str("diagnostic")
	var extra []string
	if info.PrimaryValue.PropertyKeyName != "" {
		extra = []string{info.PrimaryValue.PropertyKeyName}
	}
	e.Attr.Name = entity.Str(e.generateName(nameOpts{
		alternateValueName: info.PrimaryValue.PropertyName,
		additionalInfo:     extra,
	}))
	return e
}

func (e *booleanBinarySensor) Available() bool { return e.available() }

func (e *booleanBinarySensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *booleanBinarySensor) IsOn() *bool {
	v := e.primaryValue().Value
	if v == nil {
		return nil
	}
	b := toBool(v)
	return &b
}

type notificationBinarySensor struct {
	binarysensor.Entity
	zwaveBase

	stateKey    string
	stateKeyInt int
}

func newNotificationBinarySensor(rt *EntryRuntime, info *DiscoveryInfo, stateKey string, legacyDesc *legacyNotificationDesc) *notificationBinarySensor {
	e := &notificationBinarySensor{
		stateKey: stateKey,
	}
	e.stateKeyInt, _ = strconv.Atoi(stateKey)
	e.initBase(&e.Base, rt, info)

	if legacyDesc != nil {
		if legacyDesc.deviceClass != "" {
			e.Attr.DeviceClass = entity.Str(legacyDesc.deviceClass)
		}
		if legacyDesc.entityCategory != "" {
			e.Attr.EntityCategory = entity.Str(legacyDesc.entityCategory)
		}
	}

	if e.descName == "" {
		e.Attr.Name = entity.Str(e.generateName(nameOpts{
			alternateValueName: info.PrimaryValue.Metadata.States[stateKey],
		}))
	}
	uid := *e.Attr.UniqueID + "." + stateKey
	e.Attr.UniqueID = &uid
	return e
}

func (e *notificationBinarySensor) Available() bool { return e.available() }

func (e *notificationBinarySensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *notificationBinarySensor) IsOn() *bool {
	v := e.primaryValue().Value
	if v == nil {
		return nil
	}
	n, ok := toInt(v)
	if !ok {
		return nil
	}
	b := n == e.stateKeyInt
	return &b
}

func evalOpeningState(mode string, state int) bool {
	switch mode {
	case "closed":
		return state == openingStateClosed
	case "open":
		return state == openingStateOpen
	case "open_or_tilted":
		return state == openingStateOpen || state == openingStateTilted
	case "tilted":
		return state == openingStateTilted
	default:
		return false
	}
}

type openingStateBinarySensor struct {
	binarysensor.Entity
	zwaveBase

	mode        string
	stateKey    int
	knownMu     sync.Mutex
	knownStates map[string]struct{}
}

func newOpeningStateBinarySensor(rt *EntryRuntime, info *DiscoveryInfo) *openingStateBinarySensor {
	e := &openingStateBinarySensor{
		knownStates: make(map[string]struct{}),
	}
	e.initBase(&e.Base, rt, info)
	for k := range info.PrimaryValue.Metadata.States {
		e.knownStates[k] = struct{}{}
	}
	if info.EntityDescription != nil {
		e.mode = info.EntityDescription.OpeningStateMode
		if info.EntityDescription.StateKey != nil {
			e.stateKey = *info.EntityDescription.StateKey
			uid := *e.Attr.UniqueID + "." + strconv.Itoa(e.stateKey)
			e.Attr.UniqueID = &uid
		}
	}

	e.shouldRediscover = func() bool {
		tiltKey := strconv.Itoa(openingStateTilted)
		e.knownMu.Lock()
		_, hadTilt := e.knownStates[tiltKey]
		e.knownMu.Unlock()
		_, hasTilt := e.primaryValue().Metadata.States[tiltKey]
		return !hadTilt && hasTilt && e.stateKey == openingStateOpen
	}
	e.customRediscover = func(val *client.Value) {
		e.knownMu.Lock()
		e.knownStates[strconv.Itoa(openingStateTilted)] = struct{}{}
		e.knownMu.Unlock()
		e.rt.rediscoverValue(e.info.Node, val)
	}
	return e
}

func (e *openingStateBinarySensor) Available() bool { return e.available() }

func (e *openingStateBinarySensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *openingStateBinarySensor) IsOn() *bool {
	value := e.primaryValue().Value
	if value == nil {
		return nil
	}
	n, ok := toInt(value)
	if !ok {
		return nil
	}
	b := evalOpeningState(e.mode, n)
	return &b
}

type legacyDoorStateBinarySensor struct {
	binarysensor.Entity
	zwaveBase

	mode                string
	openingStateValueID string
}

func newLegacyDoorStateBinarySensor(rt *EntryRuntime, info *DiscoveryInfo) *legacyDoorStateBinarySensor {
	e := &legacyDoorStateBinarySensor{}
	e.initBase(&e.Base, rt, info)
	if osVal := getOpeningStateNotificationValue(info.Node, info.PrimaryValue.Endpoint); osVal != nil {
		e.openingStateValueID = osVal.ID
		e.watchedValueIDs[osVal.ID] = struct{}{}
	}
	if info.EntityDescription != nil {
		e.mode = info.EntityDescription.OpeningStateMode
		if info.EntityDescription.StateKey != nil {
			uid := *e.Attr.UniqueID + "." + strconv.Itoa(*info.EntityDescription.StateKey)
			e.Attr.UniqueID = &uid
		}
	}
	return e
}

func (e *legacyDoorStateBinarySensor) Available() bool { return e.available() }

func (e *legacyDoorStateBinarySensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *legacyDoorStateBinarySensor) IsOn() *bool {
	val, ok := e.info.Node.GetValue(e.openingStateValueID)
	if !ok || val == nil || val.Value == nil {
		return nil
	}
	n, ok := toInt(val.Value)
	if !ok {
		return nil
	}
	b := evalOpeningState(e.mode, n)
	return &b
}

type propertyBinarySensor struct {
	binarysensor.Entity
	zwaveBase

	onStates []string
}

func newPropertyBinarySensor(rt *EntryRuntime, info *DiscoveryInfo, desc propertyBinarySensorDesc) *propertyBinarySensor {
	e := &propertyBinarySensor{
		onStates: desc.onStates,
	}
	e.initBase(&e.Base, rt, info)
	if desc.deviceClass != "" {
		e.Attr.DeviceClass = entity.Str(desc.deviceClass)
	}
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	return e
}

func (e *propertyBinarySensor) Available() bool { return e.available() }

func (e *propertyBinarySensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *propertyBinarySensor) IsOn() *bool {
	v := e.primaryValue().Value
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	b := slices.Contains(e.onStates, s)
	return &b
}
