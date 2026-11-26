package zwavejs

import (
	"fmt"

	"github.com/gonzalop/hago/internal/awesomeversion"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
)

// ValueType matches Home Assistant's zwave_js ValueType enum.
const (
	ValueTypeAny     = "any"
	ValueTypeBoolean = "boolean"
	ValueTypeNumber  = "number"
	ValueTypeString  = "string"
)

// ValueIDSpec identifies a Z-Wave value relative to a node, matching ZwaveValueID.
type ValueIDSpec struct {
	CommandClass client.CommandClass
	Property     client.ValueKey
	Endpoint     *int
	PropertyKey  *client.ValueKey
}

// Lookup finds the matching value on node.
func (s ValueIDSpec) Lookup(node *client.Node) *client.Value {
	if node == nil {
		return nil
	}
	ep := 0
	if s.Endpoint != nil {
		ep = *s.Endpoint
	}
	vid := client.ValueID{
		CommandClass: s.CommandClass,
		Endpoint:     ep,
		Property:     s.Property,
		PropertyKey:  s.PropertyKey,
	}.StringForNode(node.NodeID)
	v, _ := node.GetValue(vid)
	return v
}

// FirmwareVersionRange matches a node's firmware version within [Min, Max].
type FirmwareVersionRange struct {
	Min string
	Max string
}

// Matches reports whether firmwareVersion falls within [Min, Max].
func (r *FirmwareVersionRange) Matches(firmwareVersion string) bool {
	if r == nil {
		return true
	}
	if firmwareVersion == "" {
		return false
	}
	nodeVer := awesomeversion.New(firmwareVersion)
	if r.Min != "" {
		minVer := awesomeversion.New(r.Min)
		gt, err := minVer.Greater(nodeVer)
		if err != nil || gt {
			return false
		}
	}
	if r.Max != "" {
		maxVer := awesomeversion.New(r.Max)
		lt, err := maxVer.Less(nodeVer)
		if err != nil || lt {
			return false
		}
	}
	return true
}

// StatePair matches a (key, label) entry in ValueMetadata.States.
type StatePair struct {
	Key int
	Val string
}

// CCSpecificPair matches a (key, value) entry in ValueMetadata.CCSpecific.
type CCSpecificPair struct {
	Key string
	Val any
}

// ValueDiscoverySchema specifies matching conditions for a Z-Wave Value.
type ValueDiscoverySchema struct {
	CommandClass           []client.CommandClass
	Endpoint               []int
	Property               []client.ValueKey
	PropertyName           []string
	PropertyKey            []client.ValueKey // zero ValueKey (Valid==false) matches nil propertyKey
	NotPropertyKey         []client.ValueKey // zero ValueKey (Valid==false) matches nil propertyKey
	Type                   []string
	Readable               *bool
	Writeable              *bool
	AnyAvailableStates     []StatePair
	AnyAvailableStatesKeys []int
	AllAvailableCCSpecific []CCSpecificPair
	AnyAvailableCCSpecific []CCSpecificPair
	Value                  []any
	Stateful               *bool
}

// EntityDescription holds static entity description metadata for NewZWaveDiscoverySchema.
type EntityDescription struct {
	Key                          string
	Name                         string
	DeviceClass                  string
	StateClass                   string
	NativeUnit                   string
	EntityCategory               string
	EntityRegistryEnabledDefault *bool // nil means true
	// Notification / OpeningState binary sensor specifics:
	States           []int  // NotificationZWaveJSEntityDescription.states
	NotStates        []int  // NotificationZWaveJSEntityDescription.not_states
	StateKey         *int   // OpeningStateZWaveJSEntityDescription.state_key
	OpeningStateMode string // "open_or_tilted", "tilted", "closed", "open"
	OnStates         []string
	OffStates        []string
}

// EnabledDefault returns EntityRegistryEnabledDefault (defaulting to true when nil).
func (d *EntityDescription) EnabledDefault() bool {
	if d == nil || d.EntityRegistryEnabledDefault == nil {
		return true
	}
	return *d.EntityRegistryEnabledDefault
}

// DiscoverySchema describes a single discovery rule (either NewZWaveDiscoverySchema
// or legacy ZWaveDiscoverySchema).
type DiscoverySchema struct {
	// IsNew distinguishes NewZWaveDiscoverySchema from legacy ZWaveDiscoverySchema.
	IsNew bool

	Platform     string
	PrimaryValue ValueDiscoverySchema
	DataTemplate DiscoveryDataTemplate

	// Legacy schema fields:
	Hint                         string
	EntityRegistryEnabledDefault *bool // nil means true
	EntityCategory               string
	DiscoverySuppressed          bool

	// New schema fields:
	EntityClass       string
	EntityDescription *EntityDescription

	// Node / device filters:
	ManufacturerID        []int
	ProductID             []int
	ProductType           []int
	FirmwareVersionRange  *FirmwareVersionRange
	FirmwareVersion       []string
	DeviceClassBasic      []string
	DeviceClassGeneric    []string
	NotDeviceClassGeneric []string
	DeviceClassSpecific   []string

	// Additional value presence / absence requirements:
	RequiredValues []ValueDiscoverySchema
	AbsentValues   []ValueDiscoverySchema

	AllowMulti   bool
	AssumedState bool
}

// EnabledDefault returns the schema's entity_registry_enabled_default (defaulting to true).
func (s *DiscoverySchema) EnabledDefault() bool {
	if s.IsNew {
		return s.EntityDescription.EnabledDefault()
	}
	if s.EntityRegistryEnabledDefault == nil {
		return true
	}
	return *s.EntityRegistryEnabledDefault
}

// EndpointDeviceRef identifies an endpoint child device (either a single Endpoint
// or an EndpointGroup).
type EndpointDeviceRef struct {
	Endpoint *client.Endpoint
	Group    *client.EndpointGroup
}

// Identifier returns the Z-Wave JS device registry identifier for this endpoint device.
func (e *EndpointDeviceRef) Identifier(homeID uint32, nodeID int) [2]string {
	if e == nil {
		return GetDeviceIdentifier(homeID, nodeID)
	}
	if e.Group != nil {
		return [2]string{Domain, fmt.Sprintf("%d-%d-g%d", homeID, nodeID, e.Group.ID)}
	}
	return GetEndpointDeviceIdentifier(homeID, nodeID, e.Endpoint.Index)
}

// Label returns the human-readable label for this endpoint child device.
func (e *EndpointDeviceRef) Label() string {
	if e == nil {
		return ""
	}
	if e.Group != nil {
		return e.Group.Label
	}
	if e.Endpoint != nil {
		return e.Endpoint.EndpointLabel
	}
	return ""
}

// DiscoveryInfo is the output of discovering a Z-Wave value into a Home Assistant entity.
type DiscoveryInfo struct {
	Node                      *client.Node
	PrimaryValue              *client.Value
	AssumedState              bool
	Platform                  string
	AdditionalValueIDsToWatch map[string]struct{}
	DiscoverySuppressed       bool
	EndpointDevice            *EndpointDeviceRef

	PlatformData                 any
	PlatformDataTemplate         DiscoveryDataTemplate
	PlatformHint                 string
	EntityRegistryEnabledDefault bool
	EntityCategory               string

	// Populated when matched by a NewZWaveDiscoverySchema:
	IsNew             bool
	EntityClass       string
	EntityDescription *EntityDescription
}

// EndpointDevices maps primary value IDs to the endpoint child device their entity belongs on,
// matching Home Assistant's zwave_js.helpers.endpoint_devices.
func EndpointDevices(node *client.Node, infos []*DiscoveryInfo) map[string]*EndpointDeviceRef {
	result := make(map[string]*EndpointDeviceRef)
	if node == nil {
		return result
	}
	if len(node.EndpointGroups) > 0 {
		for _, info := range infos {
			epIdx := info.PrimaryValue.Endpoint
			if epIdx == 0 {
				continue
			}
			group := node.GetEndpointGroup(epIdx)
			if group != nil && !group.IsMainDevice {
				result[info.PrimaryValue.ID] = &EndpointDeviceRef{Group: group}
			}
		}
		return result
	}

	type valueSig struct {
		cc   client.CommandClass
		prop client.ValueKey
		pk   client.ValueKey
	}
	endpointsBySig := make(map[valueSig]map[int]struct{})
	for _, info := range infos {
		pv := info.PrimaryValue
		if pv.Endpoint == 0 {
			continue
		}
		var pk client.ValueKey
		if pv.PropertyKey != nil && pv.PropertyKey.Valid {
			pk = *pv.PropertyKey
		}
		sig := valueSig{cc: pv.CommandClass, prop: pv.Property, pk: pk}
		if endpointsBySig[sig] == nil {
			endpointsBySig[sig] = make(map[int]struct{})
		}
		endpointsBySig[sig][pv.Endpoint] = struct{}{}
	}

	colliding := make(map[int]struct{})
	for _, eps := range endpointsBySig {
		if len(eps) > 1 {
			for ep := range eps {
				colliding[ep] = struct{}{}
			}
		}
	}

	for _, info := range infos {
		epIdx := info.PrimaryValue.Endpoint
		if epIdx == 0 {
			continue
		}
		if _, ok := colliding[epIdx]; !ok {
			continue
		}
		if ep, ok := node.Endpoints[epIdx]; ok && ep.EndpointLabel != "" {
			result[info.PrimaryValue.ID] = &EndpointDeviceRef{Endpoint: ep}
		}
	}
	return result
}

// EndpointDeviceForLateValue resolves the child device for a value discovered after node ready,
// matching Home Assistant's zwave_js.helpers.endpoint_device_for_late_value.
func EndpointDeviceForLateValue(
	node *client.Node,
	existing map[string]*EndpointDeviceRef,
	pv *client.Value,
) *EndpointDeviceRef {
	if node == nil || pv == nil || pv.Endpoint == 0 {
		return nil
	}
	if len(node.EndpointGroups) > 0 {
		group := node.GetEndpointGroup(pv.Endpoint)
		if group != nil && !group.IsMainDevice {
			return &EndpointDeviceRef{Group: group}
		}
		return nil
	}
	for _, ref := range existing {
		if ref != nil && ref.Endpoint != nil && ref.Endpoint.Index == pv.Endpoint {
			return ref
		}
	}
	return nil
}

// Helper constructors for concise schema literals.
func sk(s string) client.ValueKey { return client.StringKey(s) }
func ik(i int) client.ValueKey    { return client.IntKey(i) }
func nilKey() client.ValueKey     { return client.ValueKey{} }
