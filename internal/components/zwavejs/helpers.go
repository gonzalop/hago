package zwavejs

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/registry"
)

// FormatHomeID formats a Z-Wave home ID as a 0x-prefixed 8-digit lowercase hex string,
// matching HA's format_home_id_for_display.
func FormatHomeID(homeID uint32) string {
	return fmt.Sprintf("0x%08x", homeID)
}

// GetUniqueID returns the entity unique_id for a Z-Wave value: "{homeId}.{valueId}".
func GetUniqueID(homeID uint32, valueID string) string {
	return fmt.Sprintf("%d.%s", homeID, valueID)
}

// GetValuelessBaseUniqueID returns the base unique_id for an entity not backed by a
// single Z-Wave value: "{homeId}.{nodeId}".
func GetValuelessBaseUniqueID(homeID uint32, nodeID int) string {
	return fmt.Sprintf("%d.%d", homeID, nodeID)
}

// GetValueIDFromUniqueID extracts the value_id portion from a zwave_js unique_id,
// or returns "" if the unique_id is not value-backed.
func GetValueIDFromUniqueID(uniqueID string) string {
	parts := strings.Split(uniqueID, ".")
	if len(parts) < 2 {
		return ""
	}
	if strings.Contains(parts[1], "-") {
		return parts[1]
	}
	return ""
}

// GetStateKeyFromUniqueID extracts the trailing numeric state key from a notification
// unique_id (e.g. "{homeId}.{valueId}.{stateKey}"), if present.
func GetStateKeyFromUniqueID(uniqueID string) (int, bool) {
	parts := strings.Split(uniqueID, ".")
	if len(parts) <= 2 {
		return 0, false
	}
	n, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return 0, false
	}
	return n, true
}

// GetDeviceIdentifier returns the primary device registry identifier for a node:
// ("zwave_js", "{homeId}-{nodeId}").
func GetDeviceIdentifier(homeID uint32, nodeID int) [2]string {
	return [2]string{Domain, fmt.Sprintf("%d-%d", homeID, nodeID)}
}

// GetDeviceIdentifierExt returns the hardware-qualified device registry identifier:
// ("zwave_js", "{homeId}-{nodeId}-{manufacturerId}:{productType}:{productId}"),
// or ok=false if any of the three hardware fields are missing.
func GetDeviceIdentifierExt(homeID uint32, node *client.Node) ([2]string, bool) {
	if node == nil || node.ManufacturerID == nil || node.ProductType == nil || node.ProductID == nil {
		return [2]string{}, false
	}
	return [2]string{
		Domain,
		fmt.Sprintf("%d-%d-%d:%d:%d", homeID, node.NodeID, *node.ManufacturerID, *node.ProductType, *node.ProductID),
	}, true
}

// GetEndpointDeviceIdentifier returns the child device registry identifier for a single
// endpoint: ("zwave_js", "{homeId}-{nodeId}-{endpoint}").
func GetEndpointDeviceIdentifier(homeID uint32, nodeID, endpoint int) [2]string {
	return [2]string{Domain, fmt.Sprintf("%d-%d-%d", homeID, nodeID, endpoint)}
}

// GetEndpointDeviceRefIdentifier returns the child device registry identifier for an
// EndpointDeviceRef: ("zwave_js", "{homeId}-{nodeId}-g{groupId}") for a group or
// ("zwave_js", "{homeId}-{nodeId}-{endpoint}") for a single endpoint.
func GetEndpointDeviceRefIdentifier(homeID uint32, nodeID int, ep *EndpointDeviceRef) [2]string {
	if ep != nil && ep.Group != nil {
		return [2]string{Domain, fmt.Sprintf("%d-%d-g%d", homeID, nodeID, ep.Group.ID)}
	}
	idx := 0
	if ep != nil && ep.Endpoint != nil {
		idx = ep.Endpoint.Index
	}
	return GetEndpointDeviceIdentifier(homeID, nodeID, idx)
}

// GetDeviceInfo returns a registry.DeviceInfo for a node or one of its endpoint child devices.
func GetDeviceInfo(homeID uint32, node *client.Node, ep *EndpointDeviceRef, parentDeviceID string) *registry.DeviceInfo {
	if ep == nil {
		id := GetDeviceIdentifier(homeID, node.NodeID)
		nodeName := node.Name
		if nodeName == "" && node.DeviceConfig != nil {
			nodeName = node.DeviceConfig.Description
		}
		if nodeName == "" {
			nodeName = fmt.Sprintf("Node %d", node.NodeID)
		}
		info := &registry.DeviceInfo{
			Identifiers: [][2]string{id},
			Name:        registry.Str(nodeName),
		}
		if node.FirmwareVersion != "" {
			info.SWVersion = registry.Str(node.FirmwareVersion)
		}
		if node.DeviceConfig != nil {
			if node.DeviceConfig.Label != "" {
				info.Model = registry.Str(node.DeviceConfig.Label)
			}
			if node.DeviceConfig.Manufacturer != "" {
				info.Manufacturer = registry.Str(node.DeviceConfig.Manufacturer)
			}
		}
		if node.Location != "" {
			info.SuggestedArea = registry.Str(node.Location)
		}
		return info
	}

	childID := GetEndpointDeviceRefIdentifier(homeID, node.NodeID, ep)
	var name string
	if ep.Group != nil {
		name = ep.Group.Label
	} else if ep.Endpoint != nil {
		name = ep.Endpoint.EndpointLabel
	}
	info := &registry.DeviceInfo{
		Identifiers: [][2]string{childID},
	}
	if name != "" {
		info.Name = registry.Str(name)
	}
	if parentDeviceID != "" {
		info.ViaDeviceID = registry.Str(parentDeviceID)
	}
	return info
}

// GetHomeAndNodeIDFromDevice extracts (homeID, nodeID) from a zwave_js device registry entry.
func GetHomeAndNodeIDFromDevice(dev *registry.DeviceEntry) (string, int, bool) {
	if dev == nil {
		return "", 0, false
	}
	for _, id := range dev.Identifiers {
		if len(id) != 2 || id[0] != Domain {
			continue
		}
		if strings.HasPrefix(id[1], "provision_") {
			continue
		}
		parts := strings.Split(id[1], "-")
		if len(parts) < 2 {
			continue
		}
		// Skip hardware identifiers ({manufacturer_id}:{product_type}:{product_id}):
		// a device kept after a node replace only has that identifier, and its node
		// ID now belongs to the replacement node.
		if len(parts) > 2 && strings.Contains(parts[2], ":") {
			continue
		}
		nodeID, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		return parts[0], nodeID, true
	}
	return "", 0, false
}

func sortedNumericStateKeys(states map[string]string) []string {
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, ei := strconv.Atoi(keys[i])
		nj, ej := strconv.Atoi(keys[j])
		if ei == nil && ej == nil {
			return ni < nj
		}
		return keys[i] < keys[j]
	})
	return keys
}

func formatStateKey(v any) string {
	if i, ok := toInt(v); ok {
		return strconv.Itoa(i)
	}
	return fmt.Sprint(v)
}
