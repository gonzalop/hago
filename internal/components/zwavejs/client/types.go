package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// VersionInfo is sent by zwave-js-server immediately upon WebSocket connection.
type VersionInfo struct {
	Type             string `json:"type"`
	DriverVersion    string `json:"driverVersion"`
	ServerVersion    string `json:"serverVersion"`
	HomeID           uint32 `json:"homeId"`
	MinSchemaVersion int    `json:"minSchemaVersion"`
	MaxSchemaVersion int    `json:"maxSchemaVersion"`
}

// ValueKey represents a Z-Wave value property or propertyKey, which may be
// either a string or an integer on the wire.
type ValueKey struct {
	Str   string
	Int   int
	IsInt bool
	Valid bool
}

// StringKey creates a string ValueKey.
func StringKey(s string) ValueKey {
	return ValueKey{Str: s, Valid: true}
}

// IntKey creates an integer ValueKey.
func IntKey(i int) ValueKey {
	return ValueKey{Str: strconv.Itoa(i), Int: i, IsInt: true, Valid: true}
}

// String returns the canonical string form used in value IDs.
func (k ValueKey) String() string {
	if !k.Valid {
		return ""
	}
	if k.IsInt {
		return strconv.Itoa(k.Int)
	}
	return k.Str
}

// Equal reports whether two ValueKeys match (comparing int value if both int, else string).
func (k ValueKey) Equal(other ValueKey) bool {
	if !k.Valid && !other.Valid {
		return true
	}
	if k.Valid != other.Valid {
		return false
	}
	if k.IsInt && other.IsInt {
		return k.Int == other.Int
	}
	return k.String() == other.String()
}

// UnmarshalJSON accepts a JSON string, integer, or null.
func (k *ValueKey) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*k = ValueKey{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*k = StringKey(s)
		return nil
	}
	var i int
	if err := json.Unmarshal(trimmed, &i); err == nil {
		*k = IntKey(i)
		return nil
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil {
		return fmt.Errorf("invalid ValueKey %s: %w", string(trimmed), err)
	}
	*k = IntKey(int(f))
	return nil
}

// MarshalJSON preserves integer vs string encoding on the wire.
func (k ValueKey) MarshalJSON() ([]byte, error) {
	if !k.Valid {
		return []byte("null"), nil
	}
	if k.IsInt {
		return json.Marshal(k.Int)
	}
	return json.Marshal(k.Str)
}

// FlexBool unmarshals a boolean or a string such as "unknown", "1000ms", "250ms".
type FlexBool struct {
	Bool  bool
	Raw   string
	IsSet bool
}

// UnmarshalJSON parses bool, string, or null.
func (b *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*b = FlexBool{}
		return nil
	}
	var v bool
	if err := json.Unmarshal(trimmed, &v); err == nil {
		*b = FlexBool{Bool: v, IsSet: true}
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		// In zwave-js, isFrequentListening can be "1000ms"/"250ms" (truthy)
		// and isSecure can be "unknown" (falsy).
		truthy := s != "" && s != "unknown" && s != "false"
		*b = FlexBool{Bool: truthy, Raw: s, IsSet: true}
		return nil
	}
	return fmt.Errorf("invalid FlexBool %s", string(trimmed))
}

// MarshalJSON serializes FlexBool as bool, string, or null.
func (b FlexBool) MarshalJSON() ([]byte, error) {
	if !b.IsSet {
		return []byte("null"), nil
	}
	if b.Raw != "" {
		return json.Marshal(b.Raw)
	}
	return json.Marshal(b.Bool)
}

// FlexInt unmarshals an integer or a hex/decimal string such as "0x0003".
type FlexInt struct {
	Int   int
	Valid bool
}

// UnmarshalJSON parses int, hex/decimal string, or null.
func (fi *FlexInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*fi = FlexInt{}
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*fi = FlexInt{Int: n, Valid: true}
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		parsed, err := strconv.ParseInt(strings.TrimSpace(s), 0, 64)
		if err != nil {
			return fmt.Errorf("invalid FlexInt %q: %w", s, err)
		}
		*fi = FlexInt{Int: int(parsed), Valid: true}
		return nil
	}
	return fmt.Errorf("invalid FlexInt %s", string(trimmed))
}

// MarshalJSON serializes FlexInt as int or null.
func (fi FlexInt) MarshalJSON() ([]byte, error) {
	if !fi.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(fi.Int)
}

// FlexString unmarshals either a JSON string or a JSON number into a string.
type FlexString string

// UnmarshalJSON parses string, number, or null.
func (fs *FlexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*fs = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*fs = FlexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*fs = FlexString(n.String())
		return nil
	}
	return fmt.Errorf("invalid FlexString %s", string(trimmed))
}

// ValueID uniquely identifies a value on a node for commands.
type ValueID struct {
	CommandClass CommandClass `json:"commandClass"`
	Endpoint     int          `json:"endpoint"`
	Property     ValueKey     `json:"property"`
	PropertyKey  *ValueKey    `json:"propertyKey,omitempty"`
}

// StringForNode formats the canonical zwave-js-server value_id string:
// "{nodeId}-{commandClass}-{endpoint}-{property}" with optional "-{propertyKey}".
func (v ValueID) StringForNode(nodeID int) string {
	if v.PropertyKey != nil && v.PropertyKey.Valid {
		return fmt.Sprintf("%d-%d-%d-%s-%s", nodeID, int(v.CommandClass), v.Endpoint, v.Property.String(), v.PropertyKey.String())
	}
	return fmt.Sprintf("%d-%d-%d-%s", nodeID, int(v.CommandClass), v.Endpoint, v.Property.String())
}

// ValueMetadata holds metadata for a Z-Wave Value.
type ValueMetadata struct {
	Type               string            `json:"type"`
	Readable           bool              `json:"readable"`
	Writeable          bool              `json:"writeable"`
	Label              string            `json:"label,omitempty"`
	Description        string            `json:"description,omitempty"`
	Unit               string            `json:"unit,omitempty"`
	Min                *float64          `json:"min,omitempty"`
	Max                *float64          `json:"max,omitempty"`
	Steps              *float64          `json:"steps,omitempty"`
	Default            any               `json:"default,omitempty"`
	States             map[string]string `json:"states,omitempty"`
	CCSpecific         map[string]any    `json:"ccSpecific,omitempty"`
	ValueChangeOptions []string          `json:"valueChangeOptions,omitempty"`
	Stateful           *bool             `json:"stateful,omitempty"`
	Secret             bool              `json:"secret,omitempty"`

	// Configuration CC specific metadata fields.
	ValueSize        *int                      `json:"valueSize,omitempty"`
	Format           *ConfigurationValueFormat `json:"format,omitempty"`
	AllowManualEntry *bool                     `json:"allowManualEntry,omitempty"`
	IsFromConfig     *bool                     `json:"isFromConfig,omitempty"`
}

// Clone returns a deep copy of ValueMetadata.
func (m ValueMetadata) Clone() ValueMetadata {
	cp := m
	if m.Min != nil {
		v := *m.Min
		cp.Min = &v
	}
	if m.Max != nil {
		v := *m.Max
		cp.Max = &v
	}
	if m.Steps != nil {
		v := *m.Steps
		cp.Steps = &v
	}
	if m.Stateful != nil {
		v := *m.Stateful
		cp.Stateful = &v
	}
	if m.ValueSize != nil {
		v := *m.ValueSize
		cp.ValueSize = &v
	}
	if m.Format != nil {
		v := *m.Format
		cp.Format = &v
	}
	if m.AllowManualEntry != nil {
		v := *m.AllowManualEntry
		cp.AllowManualEntry = &v
	}
	if m.IsFromConfig != nil {
		v := *m.IsFromConfig
		cp.IsFromConfig = &v
	}
	if m.States != nil {
		cp.States = maps.Clone(m.States)
	}
	if m.CCSpecific != nil {
		cp.CCSpecific = maps.Clone(m.CCSpecific)
	}
	if m.ValueChangeOptions != nil {
		cp.ValueChangeOptions = slices.Clone(m.ValueChangeOptions)
	}
	return cp
}

// ValueState is the wire representation of a value inside NodeState or value events.
type ValueState struct {
	Endpoint         int           `json:"endpoint"`
	CommandClass     CommandClass  `json:"commandClass"`
	CommandClassName string        `json:"commandClassName,omitempty"`
	Property         ValueKey      `json:"property"`
	PropertyName     string        `json:"propertyName,omitempty"`
	PropertyKey      *ValueKey     `json:"propertyKey,omitempty"`
	PropertyKeyName  string        `json:"propertyKeyName,omitempty"`
	CCVersion        int           `json:"ccVersion,omitempty"`
	Metadata         ValueMetadata `json:"metadata"`
	Value            any           `json:"value,omitempty"`
}

// ValueID returns the ValueID struct for this ValueState.
func (vs ValueState) ValueID() ValueID {
	var pk *ValueKey
	if vs.PropertyKey != nil && vs.PropertyKey.Valid {
		v := *vs.PropertyKey
		pk = &v
	}
	return ValueID{
		CommandClass: vs.CommandClass,
		Endpoint:     vs.Endpoint,
		Property:     vs.Property,
		PropertyKey:  pk,
	}
}

// Value represents a live Z-Wave value attached to a Node.
type Value struct {
	NodeID           int
	ID               string // canonical "{nodeId}-{cc}-{endpoint}-{property}[-{propertyKey}]"
	Endpoint         int
	CommandClass     CommandClass
	CommandClassName string
	Property         ValueKey
	PropertyName     string
	PropertyKey      *ValueKey
	PropertyKeyName  string
	CCVersion        int
	Metadata         ValueMetadata
	Value            any
	PrevValue        any
}

// ValueID returns the wire ValueID for command calls.
func (v *Value) ValueID() ValueID {
	var pk *ValueKey
	if v.PropertyKey != nil && v.PropertyKey.Valid {
		cp := *v.PropertyKey
		pk = &cp
	}
	return ValueID{
		CommandClass: v.CommandClass,
		Endpoint:     v.Endpoint,
		Property:     v.Property,
		PropertyKey:  pk,
	}
}

// Clone returns a copy of Value safe for concurrent reading.
func (v *Value) Clone() *Value {
	if v == nil {
		return nil
	}
	cp := *v
	cp.Metadata = v.Metadata.Clone()
	if v.PropertyKey != nil {
		pk := *v.PropertyKey
		cp.PropertyKey = &pk
	}
	return &cp
}

// IsConfiguration reports whether this value belongs to the Configuration CC (112).
func (v *Value) IsConfiguration() bool {
	return v.CommandClass == CCConfiguration
}

// ConfigurationValue wraps a Configuration CC (112) Value with typed helpers.
type ConfigurationValue struct {
	*Value
}

// ConfigurationValueType classifies a Configuration CC parameter's input type,
// matching zwave_js_server.model.value.ConfigurationValue.configuration_value_type.
func (cv ConfigurationValue) ConfigurationValueType() ConfigurationValueType {
	minVal := cv.Metadata.Min
	maxVal := cv.Metadata.Max
	hasStates := len(cv.Metadata.States) > 0
	allowManual := cv.Metadata.AllowManualEntry != nil && *cv.Metadata.AllowManualEntry
	bothZero := minVal != nil && maxVal != nil && *minVal == 0 && *maxVal == 0

	if ((maxVal != nil && minVal != nil && *maxVal == 1 && *minVal == 0) || cv.Metadata.Type == "boolean") && !hasStates {
		return ConfigTypeBoolean
	}
	if allowManual && !bothZero && !(maxVal == nil && minVal == nil) {
		return ConfigTypeManualEntry
	}
	if hasStates {
		return ConfigTypeEnumerated
	}
	if (maxVal != nil || minVal != nil) && !bothZero {
		return ConfigTypeRange
	}
	return ConfigTypeUndefined
}

// CommandClassInfo describes a command class supported on an endpoint.
type CommandClassInfo struct {
	ID       CommandClass `json:"id"`
	Name     string       `json:"name"`
	Version  int          `json:"version"`
	IsSecure bool         `json:"isSecure"`
}

// DeviceClassItem is a single basic/generic/specific Z-Wave device class entry.
type DeviceClassItem struct {
	Key   int    `json:"key"`
	Label string `json:"label"`
}

// DeviceClass holds a node or endpoint's Z-Wave device classes.
type DeviceClass struct {
	Basic                  DeviceClassItem `json:"basic"`
	Generic                DeviceClassItem `json:"generic"`
	Specific               DeviceClassItem `json:"specific"`
	MandatorySupportedCCs  []ValueKey      `json:"mandatorySupportedCCs,omitempty"`
	MandatoryControlledCCs []ValueKey      `json:"mandatoryControlledCCs,omitempty"`
}

// EndpointState is the wire representation of a node endpoint.
type EndpointState struct {
	NodeID         int                `json:"nodeId"`
	Index          int                `json:"index"`
	InstallerIcon  int                `json:"installerIcon,omitempty"`
	UserIcon       int                `json:"userIcon,omitempty"`
	EndpointLabel  string             `json:"endpointLabel,omitempty"`
	DeviceClass    *DeviceClass       `json:"deviceClass,omitempty"`
	CommandClasses []CommandClassInfo `json:"commandClasses,omitempty"`
}

// Endpoint represents an endpoint on a Node.
type Endpoint struct {
	NodeID         int
	Index          int
	InstallerIcon  int
	UserIcon       int
	EndpointLabel  string
	DeviceClass    *DeviceClass
	CommandClasses []CommandClassInfo
}

// DeviceConfigDevice is an entry in DeviceConfig.Devices.
type DeviceConfigDevice struct {
	ProductType FlexInt `json:"productType"`
	ProductID   FlexInt `json:"productId"`
}

// DeviceConfigMetadata holds documentation links for a device config.
type DeviceConfigMetadata struct {
	Wakeup    string `json:"wakeup,omitempty"`
	Inclusion string `json:"inclusion,omitempty"`
	Exclusion string `json:"exclusion,omitempty"`
	Reset     string `json:"reset,omitempty"`
	Manual    string `json:"manual,omitempty"`
	Comments  any    `json:"comments,omitempty"`
}

// DeviceConfig holds the Z-Wave JS device database configuration for a node.
type DeviceConfig struct {
	Filename        string                `json:"filename,omitempty"`
	IsEmbedded      bool                  `json:"isEmbedded,omitempty"`
	Manufacturer    string                `json:"manufacturer,omitempty"`
	ManufacturerID  int                   `json:"manufacturerId,omitempty"`
	Label           string                `json:"label,omitempty"`
	Description     string                `json:"description,omitempty"`
	Devices         []DeviceConfigDevice  `json:"devices,omitempty"`
	FirmwareVersion map[string]string     `json:"firmwareVersion,omitempty"`
	Metadata        *DeviceConfigMetadata `json:"metadata,omitempty"`
}

// NodeState is the wire representation of a Z-Wave node.
type NodeState struct {
	NodeID               int                  `json:"nodeId"`
	Index                int                  `json:"index"`
	InstallerIcon        int                  `json:"installerIcon,omitempty"`
	UserIcon             int                  `json:"userIcon,omitempty"`
	Status               NodeStatus           `json:"status"`
	Ready                bool                 `json:"ready"`
	DeviceClass          *DeviceClass         `json:"deviceClass,omitempty"`
	IsListening          *bool                `json:"isListening,omitempty"`
	IsFrequentListening  FlexBool             `json:"isFrequentListening"`
	IsRouting            *bool                `json:"isRouting,omitempty"`
	MaxDataRate          int                  `json:"maxDataRate,omitempty"`
	SupportedDataRates   []int                `json:"supportedDataRates,omitempty"`
	IsSecure             FlexBool             `json:"isSecure"`
	ProtocolVersion      int                  `json:"protocolVersion,omitempty"`
	IsBeaming            *bool                `json:"isBeaming,omitempty"`
	ManufacturerID       *int                 `json:"manufacturerId,omitempty"`
	ProductID            *int                 `json:"productId,omitempty"`
	ProductType          *int                 `json:"productType,omitempty"`
	FirmwareVersion      string               `json:"firmwareVersion,omitempty"`
	ZWavePlusVersion     *int                 `json:"zwavePlusVersion,omitempty"`
	ZWavePlusNodeType    *int                 `json:"zwavePlusNodeType,omitempty"`
	ZWavePlusRoleType    *int                 `json:"zwavePlusRoleType,omitempty"`
	Name                 string               `json:"name,omitempty"`
	Location             string               `json:"location,omitempty"`
	Label                string               `json:"label,omitempty"`
	DSK                  string               `json:"dsk,omitempty"`
	DeviceDatabaseURL    string               `json:"deviceDatabaseUrl,omitempty"`
	DeviceConfig         *DeviceConfig        `json:"deviceConfig,omitempty"`
	InterviewAttempts    int                  `json:"interviewAttempts,omitempty"`
	InterviewStage       FlexString           `json:"interviewStage,omitempty"`
	KeepAwake            bool                 `json:"keepAwake,omitempty"`
	Endpoints            []EndpointState      `json:"endpoints,omitempty"`
	EndpointGroups       []EndpointGroupState `json:"endpointGroups,omitempty"`
	Values               []ValueState         `json:"values,omitempty"`
	Statistics           map[string]any       `json:"statistics,omitempty"`
	HighestSecurityClass *int                 `json:"highestSecurityClass,omitempty"`
	Protocol             *int                 `json:"protocol,omitempty"`
}

// EndpointGroupState is the wire representation of a node's endpoint group.
type EndpointGroupState struct {
	ID              int    `json:"id"`
	Label           string `json:"label"`
	IsMainDevice    bool   `json:"isMainDevice"`
	EndpointIndices []int  `json:"endpointIndices"`
}

// EndpointGroup represents a semantic group of endpoints defined in the device config.
type EndpointGroup struct {
	ID              int
	Label           string
	IsMainDevice    bool
	EndpointIndices []int
}

// Node represents a live Z-Wave node in the Driver state model.
type Node struct {
	driver *Driver
	events *EventEmitter

	NodeID               int
	Status               NodeStatus
	Ready                bool
	DeviceClass          *DeviceClass
	IsListening          *bool
	IsFrequentListening  FlexBool
	IsRouting            *bool
	IsSecure             FlexBool
	ManufacturerID       *int
	ProductID            *int
	ProductType          *int
	FirmwareVersion      string
	Name                 string
	Location             string
	Label                string
	DSK                  string
	DeviceDatabaseURL    string
	DeviceConfig         *DeviceConfig
	InterviewAttempts    int
	InterviewStage       string
	KeepAwake            bool
	HighestSecurityClass *int
	Statistics           map[string]any
	// Protocol is the node's protocol (0 Z-Wave, 1 Z-Wave Long Range).
	Protocol *int
	// FirmwareUpdateProgress is the node's OTA update progress while one
	// runs (the event's progress), nil otherwise.
	FirmwareUpdateProgress map[string]any

	Endpoints      map[int]*Endpoint
	EndpointGroups map[int]*EndpointGroup
	Values         map[string]*Value
}

func newNode(driver *Driver, state NodeState) *Node {
	n := &Node{
		driver:         driver,
		events:         newEventEmitter(),
		Endpoints:      make(map[int]*Endpoint),
		EndpointGroups: make(map[int]*EndpointGroup),
		Values:         make(map[string]*Value),
	}
	n.applyStateLocked(state)
	return n
}

func (n *Node) applyStateLocked(state NodeState) {
	n.NodeID = state.NodeID
	n.Status = state.Status
	n.Ready = state.Ready
	n.DeviceClass = state.DeviceClass
	n.IsListening = state.IsListening
	n.IsFrequentListening = state.IsFrequentListening
	n.IsRouting = state.IsRouting
	n.IsSecure = state.IsSecure
	n.ManufacturerID = state.ManufacturerID
	n.ProductID = state.ProductID
	n.ProductType = state.ProductType
	n.FirmwareVersion = state.FirmwareVersion
	n.Name = state.Name
	n.Location = state.Location
	n.Label = state.Label
	n.DSK = state.DSK
	n.DeviceDatabaseURL = state.DeviceDatabaseURL
	n.DeviceConfig = state.DeviceConfig
	n.InterviewAttempts = state.InterviewAttempts
	n.InterviewStage = string(state.InterviewStage)
	n.KeepAwake = state.KeepAwake
	n.HighestSecurityClass = state.HighestSecurityClass
	n.Protocol = state.Protocol
	if state.Statistics != nil {
		n.Statistics = maps.Clone(state.Statistics)
	}

	n.Endpoints = make(map[int]*Endpoint, len(state.Endpoints))
	for _, ep := range state.Endpoints {
		n.Endpoints[ep.Index] = &Endpoint{
			NodeID:         state.NodeID,
			Index:          ep.Index,
			InstallerIcon:  ep.InstallerIcon,
			UserIcon:       ep.UserIcon,
			EndpointLabel:  ep.EndpointLabel,
			DeviceClass:    ep.DeviceClass,
			CommandClasses: slices.Clone(ep.CommandClasses),
		}
	}

	n.EndpointGroups = make(map[int]*EndpointGroup, len(state.EndpointGroups))
	for _, eg := range state.EndpointGroups {
		n.EndpointGroups[eg.ID] = &EndpointGroup{
			ID:              eg.ID,
			Label:           eg.Label,
			IsMainDevice:    eg.IsMainDevice,
			EndpointIndices: slices.Clone(eg.EndpointIndices),
		}
	}

	n.Values = make(map[string]*Value, len(state.Values))
	for _, vs := range state.Values {
		v := valueFromState(state.NodeID, vs)
		n.Values[v.ID] = v
	}
}

func valueFromState(nodeID int, vs ValueState) *Value {
	var pk *ValueKey
	if vs.PropertyKey != nil && vs.PropertyKey.Valid {
		cp := *vs.PropertyKey
		pk = &cp
	}
	vid := vs.ValueID().StringForNode(nodeID)
	return &Value{
		NodeID:           nodeID,
		ID:               vid,
		Endpoint:         vs.Endpoint,
		CommandClass:     vs.CommandClass,
		CommandClassName: vs.CommandClassName,
		Property:         vs.Property,
		PropertyName:     vs.PropertyName,
		PropertyKey:      pk,
		PropertyKeyName:  vs.PropertyKeyName,
		CCVersion:        vs.CCVersion,
		Metadata:         vs.Metadata.Clone(),
		Value:            vs.Value,
	}
}

// On subscribes to node-scoped events ("ready", "alive", "dead", "wake up", "sleep",
// "value added", "value updated", "value removed", "metadata updated", "notification",
// "value notification", "interview started", "interview completed", etc.).
func (n *Node) On(event string, fn EventHandler) func() {
	return n.events.On(event, fn)
}

// Once subscribes to a single firing of a node-scoped event.
func (n *Node) Once(event string, fn EventHandler) func() {
	return n.events.Once(event, fn)
}

// GetValue returns a snapshot copy of the value with the given canonical value ID.
func (n *Node) GetValue(valueID string) (*Value, bool) {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	v, ok := n.Values[valueID]
	if !ok {
		return nil, false
	}
	return v.Clone(), true
}

// AllValues returns snapshot copies of all values on this node.
func (n *Node) AllValues() []*Value {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	out := make([]*Value, 0, len(n.Values))
	for _, v := range n.Values {
		out = append(out, v.Clone())
	}
	return out
}

// ConfigurationValues returns snapshot copies of all Configuration CC (112) values on this node.
func (n *Node) ConfigurationValues() map[string]ConfigurationValue {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	out := make(map[string]ConfigurationValue)
	for id, v := range n.Values {
		if v.IsConfiguration() {
			out[id] = ConfigurationValue{Value: v.Clone()}
		}
	}
	return out
}

// NewNodeFromState builds a standalone Node from a NodeState snapshot (useful for tests/fixtures).
func NewNodeFromState(state NodeState) *Node {
	return newNode(&Driver{}, state)
}

// GetEndpointGroup returns the endpoint group containing endpointIndex, or nil.
func (n *Node) GetEndpointGroup(endpointIndex int) *EndpointGroup {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	for _, g := range n.EndpointGroups {
		if slices.Contains(g.EndpointIndices, endpointIndex) {
			return g
		}
	}
	return nil
}

// StatisticsSnapshot returns a copy of the node's statistics.
func (n *Node) StatisticsSnapshot() map[string]any {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	return maps.Clone(n.Statistics)
}

// FirmwareProgress returns a copy of FirmwareUpdateProgress.
func (n *Node) FirmwareProgress() map[string]any {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	return maps.Clone(n.FirmwareUpdateProgress)
}

// InterviewStageSnapshot returns the node's interview stage.
func (n *Node) InterviewStageSnapshot() string {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	return n.InterviewStage
}

// GetStatus returns the node's current status and ready flag safely.
func (n *Node) GetStatus() (NodeStatus, bool) {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	return n.Status, n.Ready
}

// GetEndpoint returns the endpoint at index safely.
func (n *Node) GetEndpoint(index int) (*Endpoint, bool) {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	ep, ok := n.Endpoints[index]
	return ep, ok
}

// NodeStatusSnapshot is a concurrency-safe snapshot of a node's status fields.
type NodeStatusSnapshot struct {
	NodeID               int
	Status               NodeStatus
	Ready                bool
	IsRouting            *bool
	IsSecure             FlexBool
	HighestSecurityClass *int
	HasFirmwareUpdateCC  bool
}

// StatusSnapshot returns a consistent snapshot of status fields under the driver lock.
func (n *Node) StatusSnapshot() NodeStatusSnapshot {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	snap := NodeStatusSnapshot{
		NodeID:               n.NodeID,
		Status:               n.Status,
		Ready:                n.Ready,
		IsRouting:            n.IsRouting,
		IsSecure:             n.IsSecure,
		HighestSecurityClass: n.HighestSecurityClass,
	}
	for _, ep := range n.Endpoints {
		for _, cc := range ep.CommandClasses {
			if cc.ID == CCFirmwareUpdateMD {
				snap.HasFirmwareUpdateCC = true
				return snap
			}
		}
	}
	return snap
}

// EndpointsSnapshot returns a shallow copy of the node's endpoints map safely.
func (n *Node) EndpointsSnapshot() map[int]*Endpoint {
	n.driver.mu.RLock()
	defer n.driver.mu.RUnlock()
	out := make(map[int]*Endpoint, len(n.Endpoints))
	maps.Copy(out, n.Endpoints)
	return out
}

// ControllerState is the wire representation of the Z-Wave controller.
type ControllerState struct {
	LibraryVersion                string           `json:"libraryVersion,omitempty"`
	Type                          int              `json:"type,omitempty"`
	HomeID                        uint32           `json:"homeId"`
	OwnNodeID                     int              `json:"ownNodeId"`
	IsSecondary                   bool             `json:"isSecondary,omitempty"`
	IsUsingHomeIDFromOtherNetwork bool             `json:"isUsingHomeIdFromOtherNetwork,omitempty"`
	IsSISPresent                  bool             `json:"isSISPresent,omitempty"`
	WasRealPrimary                bool             `json:"wasRealPrimary,omitempty"`
	IsStaticUpdateController      bool             `json:"isStaticUpdateController,omitempty"`
	IsSlave                       bool             `json:"isSlave,omitempty"`
	SerialAPIVersion              string           `json:"serialApiVersion,omitempty"`
	SDKVersion                    string           `json:"sdkVersion,omitempty"`
	ManufacturerID                int              `json:"manufacturerId,omitempty"`
	ProductType                   int              `json:"productType,omitempty"`
	ProductID                     int              `json:"productId,omitempty"`
	SupportedFunctionTypes        []int            `json:"supportedFunctionTypes,omitempty"`
	SUCNodeID                     int              `json:"sucNodeId,omitempty"`
	SupportsTimers                bool             `json:"supportsTimers,omitempty"`
	SupportsLongRange             bool             `json:"supportsLongRange,omitempty"`
	IsHealNetworkActive           bool             `json:"isHealNetworkActive,omitempty"`
	IsRebuildingRoutes            bool             `json:"isRebuildingRoutes,omitempty"`
	RebuildRoutesProgress         map[string]any   `json:"rebuildRoutesProgress,omitempty"`
	InclusionState                InclusionState   `json:"inclusionState,omitempty"`
	Status                        ControllerStatus `json:"status,omitempty"`
	RFRegion                      *int             `json:"rfRegion,omitempty"`
	Statistics                    map[string]any   `json:"statistics,omitempty"`
}

// Controller represents the Z-Wave controller and its node table.
type Controller struct {
	driver *Driver
	events *EventEmitter

	State ControllerState
	Nodes map[int]*Node
	// RebuildRoutesProgress is the status of each node's route rebuild
	// while one runs (rebuild_routes_progress), nil otherwise.
	RebuildRoutesProgress map[int]string
}

// StateSnapshot returns a shallow copy of the controller's state safely.
func (c *Controller) StateSnapshot() ControllerState {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	st := c.State
	if st.SupportedFunctionTypes != nil {
		st.SupportedFunctionTypes = append([]int(nil), st.SupportedFunctionTypes...)
	}
	return st
}

// SetState replaces the controller's cached state under the driver lock.
func (c *Controller) SetState(st ControllerState) {
	c.driver.mu.Lock()
	c.State = st
	c.driver.mu.Unlock()
}

// StatisticsSnapshot returns a copy of the controller's statistics.
func (c *Controller) StatisticsSnapshot() map[string]any {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	return maps.Clone(c.State.Statistics)
}

// InclusionStateSnapshot is the controller's inclusion state, kept by the
// "inclusion state changed" events.
func (c *Controller) InclusionStateSnapshot() InclusionState {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	return c.State.InclusionState
}

// RebuildRoutesStatus returns a copy of RebuildRoutesProgress.
func (c *Controller) RebuildRoutesStatus() map[int]string {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	if c.RebuildRoutesProgress == nil {
		return nil
	}
	return maps.Clone(c.RebuildRoutesProgress)
}

// rebuildRoutesStatus is _generate_rebuild_routes_status: the node ids of
// the server's map as ints.
func rebuildRoutesStatus(m map[string]any) map[int]string {
	out := make(map[int]string, len(m))
	for k, v := range m {
		id, err := strconv.Atoi(k)
		if err != nil {
			continue
		}
		s, _ := v.(string)
		out[id] = s
	}
	return out
}

// On subscribes to controller-scoped events ("node added", "node removed", "identify", etc.).
func (c *Controller) On(event string, fn EventHandler) func() {
	return c.events.On(event, fn)
}

// Once subscribes to a single firing of a controller-scoped event.
func (c *Controller) Once(event string, fn EventHandler) func() {
	return c.events.Once(event, fn)
}

// OwnNode returns the controller's own node, if present.
func (c *Controller) OwnNode() *Node {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	return c.Nodes[c.State.OwnNodeID]
}

// Node returns a node by ID, or nil if not found.
func (c *Controller) Node(nodeID int) *Node {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	return c.Nodes[nodeID]
}

// AllNodes returns a slice of all known nodes.
func (c *Controller) AllNodes() []*Node {
	c.driver.mu.RLock()
	defer c.driver.mu.RUnlock()
	out := make([]*Node, 0, len(c.Nodes))
	for _, n := range c.Nodes {
		out = append(out, n)
	}
	return out
}

// LogConfig represents driver log configuration.
type LogConfig struct {
	Enabled      bool       `json:"enabled"`
	Level        FlexString `json:"level"`
	LogToFile    bool       `json:"logToFile"`
	Filename     string     `json:"filename"`
	ForceConsole bool       `json:"forceConsole"`
}

// DriverData is the wire driver object inside start_listening's state.
type DriverData struct {
	LogConfig         LogConfig `json:"logConfig"`
	StatisticsEnabled bool      `json:"statisticsEnabled"`
}

// ServerState is the full state payload returned by start_listening.
type ServerState struct {
	Driver     DriverData      `json:"driver"`
	Controller ControllerState `json:"controller"`
	Nodes      []NodeState     `json:"nodes"`
}

// Driver is the root state model for a connected zwave-js-server instance.
type Driver struct {
	mu     sync.RWMutex
	events *EventEmitter

	Data          DriverData
	Controller    *Controller
	AllNodesReady bool
	// FirmwareUpdateProgress is the controller's OTW update progress while
	// one runs (the event's progress), nil otherwise.
	FirmwareUpdateProgress map[string]any
}

// LogConfigSnapshot returns the driver's current log config.
func (d *Driver) LogConfigSnapshot() LogConfig {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.Data.LogConfig
}

// FirmwareProgress returns a copy of FirmwareUpdateProgress.
func (d *Driver) FirmwareProgress() map[string]any {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return maps.Clone(d.FirmwareUpdateProgress)
}

// NewDriver constructs a Driver state model from a ServerState snapshot.
func NewDriver(state ServerState) *Driver {
	d := &Driver{
		events: newEventEmitter(),
		Data:   state.Driver,
	}
	ctrl := &Controller{
		driver: d,
		events: newEventEmitter(),
		State:  state.Controller,
		Nodes:  make(map[int]*Node, len(state.Nodes)),
	}
	if state.Controller.RebuildRoutesProgress != nil {
		ctrl.RebuildRoutesProgress = rebuildRoutesStatus(state.Controller.RebuildRoutesProgress)
	}
	for _, ns := range state.Nodes {
		ctrl.Nodes[ns.NodeID] = newNode(d, ns)
	}
	d.Controller = ctrl
	return d
}

// On subscribes to driver-scoped events ("driver ready", "all nodes ready", "logging").
func (d *Driver) On(event string, fn EventHandler) func() {
	return d.events.On(event, fn)
}

// Once subscribes to a single firing of a driver-scoped event.
func (d *Driver) Once(event string, fn EventHandler) func() {
	return d.events.Once(event, fn)
}

// SetValueResult is the structured result returned by node.set_value / multicast_group.set_value.
type SetValueResult struct {
	Status            SetValueStatus `json:"status"`
	RemainingDuration string         `json:"remainingDuration,omitempty"`
	Message           string         `json:"message,omitempty"`
}

// FirmwareUpdateFile describes a downloadable firmware image.
type FirmwareUpdateFile struct {
	Target    int    `json:"target"`
	URL       string `json:"url"`
	Integrity string `json:"integrity"`
}

// FirmwareUpdateInfo describes an available firmware update for a node.
type FirmwareUpdateInfo struct {
	Device            map[string]any       `json:"device,omitempty"`
	Version           string               `json:"version"`
	Changelog         string               `json:"changelog,omitempty"`
	Channel           string               `json:"channel,omitempty"`
	Files             []FirmwareUpdateFile `json:"files,omitempty"`
	Downgrade         bool                 `json:"downgrade,omitempty"`
	NormalizedVersion string               `json:"normalizedVersion,omitempty"`
}

// FirmwareUpdateResult is returned by controller.firmware_update_ota / node.update_firmware.
type FirmwareUpdateResult struct {
	Status      int    `json:"status"`
	Success     bool   `json:"success"`
	WaitTime    *int   `json:"waitTime,omitempty"`
	ReInterview bool   `json:"reInterview,omitempty"`
	Message     string `json:"message,omitempty"`
}

// NotificationEvent is the payload of a node "notification" event.
type NotificationEvent struct {
	NodeID       int            `json:"nodeId"`
	Endpoint     int            `json:"endpointIndex"`
	CommandClass CommandClass   `json:"ccId"`
	Args         map[string]any `json:"args"`
}

// ValueNotificationEvent is the payload of a node "value notification" event
// (e.g., Central Scene / Scene Activation).
type ValueNotificationEvent struct {
	NodeID           int          `json:"nodeId"`
	Endpoint         int          `json:"endpoint"`
	CommandClass     CommandClass `json:"commandClass"`
	CommandClassName string       `json:"commandClassName,omitempty"`
	Property         ValueKey     `json:"property"`
	PropertyName     string       `json:"propertyName,omitempty"`
	PropertyKey      *ValueKey    `json:"propertyKey,omitempty"`
	PropertyKeyName  string       `json:"propertyKeyName,omitempty"`
	Value            any          `json:"value"`
}
