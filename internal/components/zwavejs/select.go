package zwavejs

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
)

const (
	doorLockTargetModeProperty = "targetMode"
	soundSwitchToneIDProperty  = "toneId"
	soundSwitchToneIDOff       = 0
	soundSwitchToneIDDefault   = 255
)

func buildSelectEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch info.PlatformHint {
	case "Default tone":
		return []entity.Entity{newDefaultToneSelectEntity(rt, info)}
	case "multilevel_switch":
		return []entity.Entity{newMultilevelSwitchSelectEntity(rt, info)}
	case "config_parameter":
		return []entity.Entity{newConfigParameterSelectEntity(rt, info)}
	case "door_lock":
		return []entity.Entity{newDoorLockSelectEntity(rt, info)}
	default:
		return []entity.Entity{newZWaveSelectEntity(rt, info)}
	}
}

func sortedStateValues(states map[string]string, skip func(int) bool) []string {
	type pair struct {
		num   int
		key   string
		val   string
		isNum bool
	}
	pairs := make([]pair, 0, len(states))
	for k, v := range states {
		n, err := strconv.Atoi(k)
		if err == nil && skip != nil && skip(n) {
			continue
		}
		pairs = append(pairs, pair{num: n, key: k, val: v, isNum: err == nil})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].isNum && pairs[j].isNum {
			return pairs[i].num < pairs[j].num
		}
		return pairs[i].key < pairs[j].key
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.val
	}
	return out
}

func formatValueKeyString(v any) string {
	if i, ok := toInt(v); ok {
		return strconv.Itoa(i)
	}
	return fmt.Sprint(v)
}

func findStateKeyInt(states map[string]string, option string) (int, bool) {
	for k, v := range states {
		if v == option {
			if n, err := strconv.Atoi(k); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

type zwaveSelectEntity struct {
	selectent.Entity
	zwaveBase

	targetValue *client.Value
}

func newZWaveSelectEntity(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSelectEntity {
	e := &zwaveSelectEntity{
		targetValue: info.PrimaryValue,
	}
	e.initBase(&e.Base, rt, info)
	e.Attr.EntityCategory = entity.Str("config")
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	e.onValueUpdate = e.syncState
	e.syncState()
	return e
}

func newDoorLockSelectEntity(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSelectEntity {
	e := newZWaveSelectEntity(rt, info)
	e.targetValue = e.getZWaveValue(client.StringKey(doorLockTargetModeProperty), nil, nil, nil, true, false)
	return e
}

func newConfigParameterSelectEntity(rt *EntryRuntime, info *DiscoveryInfo) *zwaveSelectEntity {
	e := newZWaveSelectEntity(rt, info)
	e.Attr.EntityCategory = entity.Str("config")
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

func (e *zwaveSelectEntity) syncState() {
	pv := e.info.PrimaryValue
	e.AttrOptions = sortedStateValues(pv.Metadata.States, nil)
	if pv.Value == nil {
		e.AttrCurrentOption = nil
		return
	}
	key := formatValueKeyString(pv.Value)
	if label, ok := pv.Metadata.States[key]; ok {
		e.AttrCurrentOption = &label
		return
	}
	e.AttrCurrentOption = &key
}

func (e *zwaveSelectEntity) Available() bool { return e.available() }

func (e *zwaveSelectEntity) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveSelectEntity) SelectOption(ctx context.Context, option string) error {
	key, ok := findStateKeyInt(e.info.PrimaryValue.Metadata.States, option)
	if !ok {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Invalid option %q", option)}
	}
	return e.setValue(ctx, e.targetValue, key, nil)
}

type defaultToneSelectEntity struct {
	selectent.Entity
	zwaveBase

	tonesValue *client.Value
}

func newDefaultToneSelectEntity(rt *EntryRuntime, info *DiscoveryInfo) *defaultToneSelectEntity {
	e := &defaultToneSelectEntity{}
	e.initBase(&e.Base, rt, info)
	e.Attr.EntityCategory = entity.Str("config")
	cc := client.CCSoundSwitch
	e.tonesValue = e.getZWaveValue(client.StringKey(soundSwitchToneIDProperty), &cc, nil, nil, true, false)
	e.Attr.Name = entity.Str(e.generateName(nameOpts{alternateValueName: info.PlatformHint}))
	e.onValueUpdate = e.syncState
	e.syncState()
	return e
}

func (e *defaultToneSelectEntity) syncState() {
	if e.tonesValue == nil {
		e.AttrOptions = nil
		e.AttrCurrentOption = nil
		return
	}
	e.AttrOptions = sortedStateValues(e.tonesValue.Metadata.States, func(n int) bool {
		return n == soundSwitchToneIDDefault || n == soundSwitchToneIDOff
	})
	if e.info.PrimaryValue.Value == nil {
		e.AttrCurrentOption = nil
		return
	}
	key := formatValueKeyString(e.info.PrimaryValue.Value)
	if label, ok := e.tonesValue.Metadata.States[key]; ok {
		e.AttrCurrentOption = &label
		return
	}
	e.AttrCurrentOption = &key
}

func (e *defaultToneSelectEntity) Available() bool { return e.available() }

func (e *defaultToneSelectEntity) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *defaultToneSelectEntity) SelectOption(ctx context.Context, option string) error {
	if e.tonesValue == nil {
		return &core.HomeAssistantError{Msg: "Missing toneId value on device"}
	}
	key, ok := findStateKeyInt(e.tonesValue.Metadata.States, option)
	if !ok {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Invalid option %q", option)}
	}
	return e.setValue(ctx, e.info.PrimaryValue, key, nil)
}

type multilevelSwitchSelectEntity struct {
	selectent.Entity
	zwaveBase

	targetValue *client.Value
	lookupMap   map[int]string
}

func newMultilevelSwitchSelectEntity(rt *EntryRuntime, info *DiscoveryInfo) *multilevelSwitchSelectEntity {
	e := &multilevelSwitchSelectEntity{
		lookupMap: make(map[int]string),
	}
	e.initBase(&e.Base, rt, info)
	e.targetValue = e.getZWaveValue(client.StringKey(targetValueProperty), nil, nil, nil, true, false)

	if m, ok := info.PlatformData.(map[int]string); ok {
		e.lookupMap = m
	} else if st, ok := info.PlatformDataTemplate.(*StaticDataTemplate); ok {
		if m, ok := st.StaticData().(map[int]string); ok {
			e.lookupMap = m
		}
	}

	keys := make([]int, 0, len(e.lookupMap))
	for k := range e.lookupMap {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	opts := make([]string, len(keys))
	for i, k := range keys {
		opts[i] = e.lookupMap[k]
	}
	e.AttrOptions = opts

	e.onValueUpdate = e.syncState
	e.syncState()
	return e
}

func (e *multilevelSwitchSelectEntity) syncState() {
	if e.info.PrimaryValue.Value == nil {
		e.AttrCurrentOption = nil
		return
	}
	if n, ok := toInt(e.info.PrimaryValue.Value); ok {
		if label, found := e.lookupMap[n]; found {
			e.AttrCurrentOption = &label
			return
		}
	}
	s := formatValueKeyString(e.info.PrimaryValue.Value)
	e.AttrCurrentOption = &s
}

func (e *multilevelSwitchSelectEntity) Available() bool { return e.available() }

func (e *multilevelSwitchSelectEntity) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *multilevelSwitchSelectEntity) SelectOption(ctx context.Context, option string) error {
	for k, v := range e.lookupMap {
		if v == option {
			return e.setValue(ctx, e.targetValue, k, nil)
		}
	}
	return &core.HomeAssistantError{Msg: fmt.Sprintf("Invalid option %q", option)}
}
