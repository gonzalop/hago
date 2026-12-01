package zwavejs

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
)

// nameOpts mirrors HA's ZWaveBaseEntity.generate_name() parameters.
type nameOpts struct {
	includeValueName   bool
	alternateValueName string
	additionalInfo     []string
	namePrefix         string
}

// zwaveBase holds shared state and lifecycle logic for all value-backed Z-Wave entities.
type zwaveBase struct {
	rt   *EntryRuntime
	info *DiscoveryInfo

	mu                  sync.Mutex
	watchedValueIDs     map[string]struct{}
	primaryValueRemoved bool

	descName         string
	onValueUpdate    func()
	shouldRediscover func() bool
	customRediscover func(*client.Value)
}

func (z *zwaveBase) initBase(base *entity.Base, rt *EntryRuntime, info *DiscoveryInfo) {
	z.rt = rt
	z.info = info
	z.watchedValueIDs = map[string]struct{}{
		info.PrimaryValue.ID: {},
	}
	for id := range info.AdditionalValueIDsToWatch {
		z.watchedValueIDs[id] = struct{}{}
	}

	base.Attr.HasEntityName = entity.Set(true)
	base.Attr.ShouldPoll = entity.Set(false)
	base.Attr.AssumedState = info.AssumedState

	uid := GetUniqueID(rt.driver.Controller.State.HomeID, info.PrimaryValue.ID)
	base.Attr.UniqueID = &uid

	if info.EntityDescription != nil {
		z.applyEntityDescription(base, info.EntityDescription)
	} else {
		if !info.EntityRegistryEnabledDefault {
			base.Attr.RegistryEnabledDefault = entity.Set(false)
		}
		if info.EntityCategory != "" {
			base.Attr.EntityCategory = entity.Str(info.EntityCategory)
		}
	}

	base.Attr.DeviceInfo = z.buildDeviceInfo()
	base.Attr.Name = entity.Str(z.generateName(nameOpts{}))
}

func (z *zwaveBase) applyEntityDescription(base *entity.Base, desc *EntityDescription) {
	if desc == nil {
		return
	}
	if desc.Name != "" {
		z.descName = desc.Name
	}
	if desc.DeviceClass != "" {
		base.Attr.DeviceClass = entity.Str(desc.DeviceClass)
	}
	if desc.EntityCategory != "" {
		base.Attr.EntityCategory = entity.Str(desc.EntityCategory)
	}
	if desc.EntityRegistryEnabledDefault != nil {
		base.Attr.RegistryEnabledDefault = entity.Set(*desc.EntityRegistryEnabledDefault)
	}
}

func (z *zwaveBase) buildDeviceInfo() *registry.DeviceInfo {
	homeID := z.rt.driver.Controller.State.HomeID
	if z.info.EndpointDevice == nil {
		id := GetDeviceIdentifier(homeID, z.info.Node.NodeID)
		return &registry.DeviceInfo{
			Identifiers: [][2]string{id},
		}
	}
	parentID := z.rt.deviceIDForNode(z.info.Node.NodeID)
	return GetDeviceInfo(homeID, z.info.Node, z.info.EndpointDevice, parentID)
}

// generateName mirrors HA's ZWaveBaseEntity.generate_name().
func (z *zwaveBase) generateName(opts nameOpts) string {
	pv := z.info.PrimaryValue
	name := z.descName

	if opts.namePrefix != "" {
		name = strings.TrimSpace(opts.namePrefix + " " + name)
	}

	var valueName string
	if opts.alternateValueName != "" {
		valueName = opts.alternateValueName
	} else if opts.includeValueName {
		switch {
		case pv.Metadata.Label != "":
			valueName = pv.Metadata.Label
		case pv.PropertyKeyName != "":
			valueName = pv.PropertyKeyName
		case pv.PropertyName != "":
			valueName = pv.PropertyName
		}
	}

	name = strings.TrimSpace(name + " " + valueName)

	var extra []string
	for _, item := range opts.additionalInfo {
		if item != "" {
			extra = append(extra, item)
		}
	}
	if len(extra) > 0 {
		name = strings.TrimSpace(name + " " + strings.Join(extra, " "))
	}

	ep := pv.Endpoint
	if ep != 0 {
		var siblings []int
		epDev := z.info.EndpointDevice
		if epDev == nil {
			siblings = make([]int, ep)
			for i := range ep {
				siblings[i] = i
			}
		} else if epDev.Group != nil {
			for _, gepIdx := range epDev.Group.EndpointIndices {
				if gepIdx != ep {
					siblings = append(siblings, gepIdx)
				}
			}
		}

		for _, sib := range siblings {
			sibID := valueIDForNode(z.info.Node.NodeID, pv.CommandClass, sib, pv.Property, pv.PropertyKey)
			if _, ok := z.info.Node.GetValue(sibID); ok {
				name = strings.TrimSpace(name + " " + z.endpointNameSuffix(ep))
				break
			}
		}
	}

	return strings.TrimSpace(name)
}

func (z *zwaveBase) endpointNameSuffix(endpoint int) string {
	if z.info.EndpointDevice != nil && z.info.EndpointDevice.Group != nil {
		if ep := z.info.Node.Endpoints[endpoint]; ep != nil && ep.EndpointLabel != "" {
			label := ep.EndpointLabel
			groupLabel := z.info.EndpointDevice.Group.Label
			if groupLabel != "" && strings.HasPrefix(label, groupLabel) {
				label = strings.TrimSpace(label[len(groupLabel):])
			}
			if label != "" {
				return label
			}
		}
	}
	return fmt.Sprintf("(%d)", endpoint)
}

func (z *zwaveBase) primaryValue() *client.Value {
	z.mu.Lock()
	pv := z.info.PrimaryValue
	z.mu.Unlock()
	return pv
}

// freshValue returns the latest snapshot of v from the node's value map,
// falling back to v itself if not found.
func (z *zwaveBase) freshValue(v *client.Value) *client.Value {
	if v == nil {
		return nil
	}
	if cur, ok := z.info.Node.GetValue(v.ID); ok && cur != nil {
		return cur
	}
	return v
}

func (z *zwaveBase) available() bool {
	z.mu.Lock()
	removed := z.primaryValueRemoved
	z.mu.Unlock()
	_, ready := z.info.Node.GetStatus()
	return z.rt.client.Connected() && ready && !removed
}

func (z *zwaveBase) getZWaveValue(
	prop client.ValueKey,
	cc *client.CommandClass,
	endpoint *int,
	propKey *client.ValueKey,
	addToWatched bool,
	checkAllEndpoints bool,
) *client.Value {
	pv := z.info.PrimaryValue
	targetCC := pv.CommandClass
	if cc != nil {
		targetCC = *cc
	}
	targetEP := pv.Endpoint
	if endpoint != nil {
		targetEP = *endpoint
	}

	vid := valueIDForNode(z.info.Node.NodeID, targetCC, targetEP, prop, propKey)
	val, _ := z.info.Node.GetValue(vid)

	if val == nil && checkAllEndpoints {
		for epIdx := range z.info.Node.Endpoints {
			if epIdx == pv.Endpoint {
				continue
			}
			altID := valueIDForNode(z.info.Node.NodeID, targetCC, epIdx, prop, propKey)
			if v, ok := z.info.Node.GetValue(altID); ok && v != nil {
				val = v
				break
			}
		}
	}

	if val != nil && addToWatched {
		z.mu.Lock()
		z.watchedValueIDs[val.ID] = struct{}{}
		z.mu.Unlock()
	}
	return val
}

func (z *zwaveBase) setValue(ctx context.Context, val *client.Value, newVal any, opts map[string]any) error {
	_, err := z.setValueResult(ctx, val, newVal, opts)
	return err
}

func (z *zwaveBase) setValueResult(ctx context.Context, val *client.Value, newVal any, opts map[string]any) (*client.SetValueResult, error) {
	if val == nil {
		return nil, &core.HomeAssistantError{Msg: "Missing target value on device"}
	}
	res, err := z.rt.client.SetValue(ctx, z.info.Node.NodeID, val.ValueID(), newVal, opts)
	if err != nil {
		return res, &core.HomeAssistantError{Msg: fmt.Sprintf("Unable to set value %s: %v", val.ID, err)}
	}
	return res, nil
}

func (z *zwaveBase) addedToHass(self entity.Entity) {
	base := self.EntityBase()
	node := z.info.Node

	base.OnRemove(node.On("value updated", func(ev client.Event) {
		if ev.Value == nil {
			return
		}
		z.mu.Lock()
		_, watched := z.watchedValueIDs[ev.Value.ID]
		if watched && ev.Value.ID == z.info.PrimaryValue.ID {
			z.info.PrimaryValue = ev.Value
		}
		z.mu.Unlock()
		if !watched {
			return
		}
		if z.onValueUpdate != nil {
			z.onValueUpdate()
		}
		entity.WriteState(self)
	}))

	base.OnRemove(node.On("value removed", func(ev client.Event) {
		if ev.Value == nil || ev.Value.ID != z.info.PrimaryValue.ID {
			return
		}
		z.mu.Lock()
		z.primaryValueRemoved = true
		z.mu.Unlock()
		entity.WriteState(self)
	}))

	base.OnRemove(node.On("value added", func(ev client.Event) {
		if ev.Value == nil || ev.Value.ID != z.info.PrimaryValue.ID {
			return
		}
		z.mu.Lock()
		z.info.PrimaryValue = ev.Value
		z.primaryValueRemoved = false
		z.mu.Unlock()
		if z.onValueUpdate != nil {
			z.onValueUpdate()
		}
		entity.WriteState(self)
	}))

	base.OnRemove(node.On("metadata updated", func(ev client.Event) {
		if ev.Value == nil || ev.Value.ID != z.info.PrimaryValue.ID {
			return
		}
		z.mu.Lock()
		z.info.PrimaryValue = ev.Value
		z.mu.Unlock()
		if z.shouldRediscover == nil || !z.shouldRediscover() {
			return
		}
		val := ev.Value
		go func() {
			if z.customRediscover != nil {
				z.customRediscover(val)
				return
			}
			entity.Remove(context.Background(), self, false)
			z.rt.rediscoverValue(node, val)
		}()
	}))

	for _, evt := range []string{"ready", "dead", "alive"} {
		base.OnRemove(node.On(evt, func(_ client.Event) {
			entity.WriteState(self)
		}))
	}

	removeFn := func() {
		go func() {
			entity.Remove(context.Background(), self, false)
		}()
	}
	base.OnRemove(z.rt.onNodeRemove(node.NodeID, removeFn))
	base.OnRemove(z.rt.onNodeReinterview(node.NodeID, removeFn))

	if uid := base.UniqueID(); uid != nil && *uid != "" {
		base.OnRemove(z.rt.registerPollCallback(*uid, func(ctx context.Context, all bool) {
			z.pollValue(ctx, all)
		}))
	}
}

func (z *zwaveBase) pollValue(ctx context.Context, refreshAll bool) {
	if !refreshAll {
		pv := z.primaryValue()
		if _, err := z.rt.client.PollValue(ctx, z.info.Node.NodeID, pv.ValueID()); err != nil {
			z.rt.z.log.Error("Error while refreshing value", "value_id", pv.ID, "err", err)
		}
		return
	}
	z.mu.Lock()
	ids := make([]string, 0, len(z.watchedValueIDs))
	for id := range z.watchedValueIDs {
		ids = append(ids, id)
	}
	z.mu.Unlock()
	for _, id := range ids {
		if v, ok := z.info.Node.GetValue(id); ok && v != nil {
			if _, err := z.rt.client.PollValue(ctx, z.info.Node.NodeID, v.ValueID()); err != nil {
				z.rt.z.log.Error("Error while refreshing value", "value_id", id, "err", err)
			}
		}
	}
}

// zwaveNodeBase holds shared state for node-level (non-value) Z-Wave entities.
type zwaveNodeBase struct {
	rt                  *EntryRuntime
	node                *client.Node
	baseUniqueID        string
	removeOnReinterview bool
}

func (z *zwaveNodeBase) initNodeBase(base *entity.Base, rt *EntryRuntime, node *client.Node) {
	z.rt = rt
	z.node = node
	homeID := rt.driver.Controller.State.HomeID
	z.baseUniqueID = GetValuelessBaseUniqueID(homeID, node.NodeID)

	base.Attr.HasEntityName = entity.Set(true)
	base.Attr.ShouldPoll = entity.Set(false)
	base.Attr.DeviceInfo = GetDeviceInfo(homeID, node, nil, "")
}

func (z *zwaveNodeBase) addedToHass(self entity.Entity) {
	base := self.EntityBase()
	removeFn := func() {
		go func() {
			entity.Remove(context.Background(), self, false)
		}()
	}
	base.OnRemove(z.rt.onNodeRemove(z.node.NodeID, removeFn))
	if z.removeOnReinterview {
		base.OnRemove(z.rt.onNodeReinterview(z.node.NodeID, removeFn))
	}
}

func valueIDForNode(nodeID int, cc client.CommandClass, endpoint int, prop client.ValueKey, propKey *client.ValueKey) string {
	return (client.ValueID{
		CommandClass: cc,
		Endpoint:     endpoint,
		Property:     prop,
		PropertyKey:  propKey,
	}).StringForNode(nodeID)
}

// toInt converts a JSON-decoded Z-Wave value to int.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case float32:
		return int(n), true
	default:
		return 0, false
	}
}

// toBool converts a Z-Wave value to bool matching Python truthiness.
func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case string:
		return x != ""
	default:
		return v != nil
	}
}
