package zwavejs

import (
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strconv"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
)

// errUnknownValueData mirrors zwave_js_server.exceptions.UnknownValueData.
var errUnknownValueData = errors.New("unknown zwave value data")

// DiscoverNodeValues runs discovery across all values on node and returns matching
// DiscoveryInfo entries. discovered tracks already-processed value IDs per device ID.
func DiscoverNodeValues(
	node *client.Node,
	deviceID string,
	discovered map[string]map[string]struct{},
) []*DiscoveryInfo {
	if node == nil {
		return nil
	}
	if discovered[deviceID] == nil {
		discovered[deviceID] = make(map[string]struct{})
	}
	vals := node.AllValues()
	sort.Slice(vals, func(i, j int) bool { return vals[i].ID < vals[j].ID })

	var out []*DiscoveryInfo
	for _, v := range vals {
		if _, seen := discovered[deviceID][v.ID]; seen {
			continue
		}
		out = append(out, DiscoverSingleValue(v, node, deviceID, discovered)...)
	}
	return out
}

// DiscoverSingleValue runs discovery on a single Z-Wave value and returns matching
// DiscoveryInfo entries, matching Home Assistant's async_discover_single_value.
func DiscoverSingleValue(
	val *client.Value,
	node *client.Node,
	deviceID string,
	discovered map[string]map[string]struct{},
) []*DiscoveryInfo {
	if val == nil || node == nil {
		return nil
	}
	if discovered[deviceID] == nil {
		discovered[deviceID] = make(map[string]struct{})
	}

	var allNodeVals []*client.Value
	getNodeVals := func() []*client.Value {
		if allNodeVals == nil {
			allNodeVals = node.AllValues()
		}
		return allNodeVals
	}

	var out []*DiscoveryInfo
	checkSchemas := func(schemas []DiscoverySchema) {
		for i := range schemas {
			schema := &schemas[i]
			if _, seen := discovered[deviceID][val.ID]; seen {
				continue
			}
			if !matchNodeFilters(val, node, schema) {
				continue
			}
			if !CheckValue(val, &schema.PrimaryValue, nil) {
				continue
			}
			if len(schema.RequiredValues) > 0 && !matchRequiredValues(val, getNodeVals(), schema.RequiredValues) {
				continue
			}
			if len(schema.AbsentValues) > 0 && matchAnyAbsentValue(val, getNodeVals(), schema.AbsentValues) {
				continue
			}

			var resolved any
			additional := make(map[string]struct{})
			if schema.DataTemplate != nil {
				var err error
				resolved, err = schema.DataTemplate.ResolveData(node, val)
				if err != nil {
					if errors.Is(err, errUnknownValueData) {
						slog.Error("zwave_js: discovery skipped for value with unknown data",
							"value_id", val.ID, "node_id", node.NodeID, "err", err)
						continue
					}
					slog.Error("zwave_js: discovery data template failed",
						"value_id", val.ID, "node_id", node.NodeID, "err", err)
					continue
				}
				for _, wv := range schema.DataTemplate.ValuesToWatch(resolved) {
					if wv != nil {
						additional[wv.ID] = struct{}{}
					}
				}
			}

			info := &DiscoveryInfo{
				Node:                      node,
				PrimaryValue:              val,
				AssumedState:              schema.AssumedState,
				Platform:                  schema.Platform,
				AdditionalValueIDsToWatch: additional,
				PlatformData:              resolved,
				PlatformDataTemplate:      schema.DataTemplate,
			}
			if schema.IsNew {
				info.IsNew = true
				info.EntityClass = schema.EntityClass
				info.EntityDescription = schema.EntityDescription
				info.EntityRegistryEnabledDefault = schema.EntityDescription.EnabledDefault()
				if schema.EntityDescription != nil {
					info.EntityCategory = schema.EntityDescription.EntityCategory
				}
			} else {
				info.PlatformHint = schema.Hint
				info.EntityRegistryEnabledDefault = schema.EnabledDefault()
				info.EntityCategory = schema.EntityCategory
				info.DiscoverySuppressed = schema.DiscoverySuppressed
			}

			out = append(out, info)

			if !schema.AllowMulti {
				discovered[deviceID][val.ID] = struct{}{}
			}
		}
	}

	checkSchemas(newDiscoverySchemas)
	checkSchemas(legacyDiscoverySchemas)

	// Prevent re-discovery of the primary value after all schemas have been checked.
	discovered[deviceID][val.ID] = struct{}{}

	if val.CommandClass == client.CCConfiguration {
		out = append(out, DiscoverSingleConfigurationValue(client.ConfigurationValue{Value: val}, node)...)
	}

	return out
}

// DiscoverSingleConfigurationValue maps a Configuration CC value to its entity platform,
// matching Home Assistant's async_discover_single_configuration_value.
func DiscoverSingleConfigurationValue(cv client.ConfigurationValue, node *client.Node) []*DiscoveryInfo {
	if cv.Value == nil {
		return nil
	}
	var platform string
	if cv.Metadata.Writeable && cv.Metadata.Readable {
		switch cv.ConfigurationValueType() {
		case client.ConfigTypeEnumerated:
			platform = "select"
		case client.ConfigTypeRange, client.ConfigTypeManualEntry:
			platform = "number"
		case client.ConfigTypeBoolean:
			platform = "switch"
		}
	} else if !cv.Metadata.Writeable && cv.Metadata.Readable {
		if cv.ConfigurationValueType() == client.ConfigTypeBoolean {
			platform = "binary_sensor"
		} else {
			platform = "sensor"
		}
	}
	if platform == "" {
		return nil
	}
	return []*DiscoveryInfo{{
		Node:                         node,
		PrimaryValue:                 cv.Value,
		AssumedState:                 false,
		Platform:                     platform,
		PlatformHint:                 "config_parameter",
		AdditionalValueIDsToWatch:    make(map[string]struct{}),
		EntityRegistryEnabledDefault: false,
	}}
}

func matchNodeFilters(val *client.Value, node *client.Node, schema *DiscoverySchema) bool {
	if len(schema.ManufacturerID) > 0 {
		if node.ManufacturerID == nil || !slices.Contains(schema.ManufacturerID, *node.ManufacturerID) {
			return false
		}
	}
	if len(schema.ProductID) > 0 {
		if node.ProductID == nil || !slices.Contains(schema.ProductID, *node.ProductID) {
			return false
		}
	}
	if len(schema.ProductType) > 0 {
		if node.ProductType == nil || !slices.Contains(schema.ProductType, *node.ProductType) {
			return false
		}
	}
	if schema.FirmwareVersionRange != nil {
		if !schema.FirmwareVersionRange.Matches(node.FirmwareVersion) {
			return false
		}
	}

	var epDC *client.DeviceClass
	if ep, ok := node.Endpoints[val.Endpoint]; ok && ep != nil {
		epDC = ep.DeviceClass
	}
	nodeDC := node.DeviceClass

	if len(schema.DeviceClassGeneric) > 0 {
		epMatch := epDC != nil && slices.Contains(schema.DeviceClassGeneric, epDC.Generic.Label)
		nodeMatch := nodeDC != nil && slices.Contains(schema.DeviceClassGeneric, nodeDC.Generic.Label)
		if !epMatch && !nodeMatch {
			return false
		}
	}
	if len(schema.NotDeviceClassGeneric) > 0 {
		epMatch := epDC != nil && slices.Contains(schema.NotDeviceClassGeneric, epDC.Generic.Label)
		nodeMatch := nodeDC != nil && slices.Contains(schema.NotDeviceClassGeneric, nodeDC.Generic.Label)
		if epMatch || nodeMatch {
			return false
		}
	}
	if len(schema.DeviceClassSpecific) > 0 {
		epMatch := epDC != nil && slices.Contains(schema.DeviceClassSpecific, epDC.Specific.Label)
		nodeMatch := nodeDC != nil && slices.Contains(schema.DeviceClassSpecific, nodeDC.Specific.Label)
		if !epMatch && !nodeMatch {
			return false
		}
	}
	return true
}

func matchRequiredValues(primary *client.Value, nodeVals []*client.Value, reqs []ValueDiscoverySchema) bool {
	for i := range reqs {
		found := false
		for _, v := range nodeVals {
			if CheckValue(v, &reqs[i], primary) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func matchAnyAbsentValue(primary *client.Value, nodeVals []*client.Value, abs []ValueDiscoverySchema) bool {
	for i := range abs {
		for _, v := range nodeVals {
			if CheckValue(v, &abs[i], primary) {
				return true
			}
		}
	}
	return false
}

// CheckValue checks if val matches schema, matching Home Assistant's check_value.
func CheckValue(val *client.Value, schema *ValueDiscoverySchema, primary *client.Value) bool {
	if len(schema.CommandClass) > 0 && !slices.Contains(schema.CommandClass, val.CommandClass) {
		return false
	}
	if len(schema.Endpoint) > 0 {
		if !slices.Contains(schema.Endpoint, val.Endpoint) {
			return false
		}
	} else if primary != nil && val.Endpoint != primary.Endpoint {
		return false
	}
	if len(schema.Property) > 0 && !slices.Contains(schema.Property, val.Property) {
		return false
	}
	if len(schema.PropertyName) > 0 && !slices.Contains(schema.PropertyName, val.PropertyName) {
		return false
	}

	var valPK client.ValueKey
	if val.PropertyKey != nil && val.PropertyKey.Valid {
		valPK = *val.PropertyKey
	}
	if len(schema.PropertyKey) > 0 && !slices.Contains(schema.PropertyKey, valPK) {
		return false
	}
	if len(schema.NotPropertyKey) > 0 && slices.Contains(schema.NotPropertyKey, valPK) {
		return false
	}
	if len(schema.Type) > 0 && !slices.Contains(schema.Type, val.Metadata.Type) {
		return false
	}
	if schema.Readable != nil && val.Metadata.Readable != *schema.Readable {
		return false
	}
	if schema.Writeable != nil && val.Metadata.Writeable != *schema.Writeable {
		return false
	}
	if len(schema.AnyAvailableStates) > 0 {
		matched := false
		for _, pair := range schema.AnyAvailableStates {
			if s, ok := val.Metadata.States[strconv.Itoa(pair.Key)]; ok && s == pair.Val {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(schema.AnyAvailableStatesKeys) > 0 {
		matched := false
		for _, k := range schema.AnyAvailableStatesKeys {
			if _, ok := val.Metadata.States[strconv.Itoa(k)]; ok {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(schema.AllAvailableCCSpecific) > 0 {
		if val.Metadata.CCSpecific == nil {
			return false
		}
		for _, pair := range schema.AllAvailableCCSpecific {
			got, ok := val.Metadata.CCSpecific[pair.Key]
			if !ok || !zwaveValuesEqual(got, pair.Val) {
				return false
			}
		}
	}
	if len(schema.AnyAvailableCCSpecific) > 0 {
		if val.Metadata.CCSpecific == nil {
			return false
		}
		matched := false
		for _, pair := range schema.AnyAvailableCCSpecific {
			if got, ok := val.Metadata.CCSpecific[pair.Key]; ok && zwaveValuesEqual(got, pair.Val) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(schema.Value) > 0 {
		matched := false
		for _, candidate := range schema.Value {
			if zwaveValuesEqual(val.Value, candidate) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if schema.Stateful != nil {
		// In zwave-js-server, metadata.stateful defaults to true when absent.
		stateful := true
		if val.Metadata.Stateful != nil {
			stateful = *val.Metadata.Stateful
		}
		if stateful != *schema.Stateful {
			return false
		}
	}
	return true
}

func zwaveValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if af, ok := toFloat64(a); ok {
		if bf, ok := toFloat64(b); ok {
			return af == bf
		}
		return false
	}
	return a == b
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	default:
		return 0, false
	}
}
