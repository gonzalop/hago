// Package client implements a WebSocket client for zwave-js-server.
package client

import (
	"maps"
	"slices"
)

// API schema version bounds supported by this client.
const (
	DefaultMinSchemaVersion = 34
	DefaultMaxSchemaVersion = 45
)

// CommandClass identifies a Z-Wave Command Class ID.
type CommandClass int

// Standard Z-Wave Command Class IDs used by Home Assistant.
const (
	CCBasic                         CommandClass = 32
	CCControllerReplication         CommandClass = 33
	CCApplicationStatus             CommandClass = 34
	CCSwitchBinary                  CommandClass = 37
	CCSwitchMultilevel              CommandClass = 38
	CCSwitchAll                     CommandClass = 39
	CCSceneActivation               CommandClass = 43
	CCSceneActuatorConfiguration    CommandClass = 44
	CCSceneControllerConfiguration  CommandClass = 45
	CCSensorBinary                  CommandClass = 48
	CCSensorMultilevel              CommandClass = 49
	CCMeter                         CommandClass = 50
	CCColorSwitch                   CommandClass = 51
	CCMeterPulse                    CommandClass = 53
	CCThermostatHeating             CommandClass = 56
	CCThermostatMode                CommandClass = 64
	CCThermostatOperatingState      CommandClass = 66
	CCThermostatSetpoint            CommandClass = 67
	CCThermostatFanMode             CommandClass = 68
	CCThermostatFanState            CommandClass = 69
	CCClimateControlSchedule        CommandClass = 70
	CCThermostatSetback             CommandClass = 71
	CCBasicWindowCovering           CommandClass = 80
	CCCentralScene                  CommandClass = 91
	CCMultiChannel                  CommandClass = 96
	CCDoorLock                      CommandClass = 98
	CCUserCode                      CommandClass = 99
	CCHumidityControlSetpoint       CommandClass = 100
	CCBarrierOperator               CommandClass = 102
	CCWindowCovering                CommandClass = 106
	CCHumidityControlMode           CommandClass = 109
	CCHumidityControlOperatingState CommandClass = 110
	CCEntryControl                  CommandClass = 111
	CCConfiguration                 CommandClass = 112
	CCNotification                  CommandClass = 113
	CCManufacturerSpecific          CommandClass = 114
	CCPowerlevel                    CommandClass = 115
	CCProtection                    CommandClass = 117
	CCLock                          CommandClass = 118
	CCNodeNaming                    CommandClass = 119
	CCSoundSwitch                   CommandClass = 121
	CCFirmwareUpdateMD              CommandClass = 122
	CCBattery                       CommandClass = 128
	CCClock                         CommandClass = 129
	CCWakeUp                        CommandClass = 132
	CCAssociation                   CommandClass = 133
	CCVersion                       CommandClass = 134
	CCIndicator                     CommandClass = 135
	CCMultiChannelAssociation       CommandClass = 142
	CCEnergyProduction              CommandClass = 144
	CCManufacturerProprietary       CommandClass = 145
	CCSensorAlarm                   CommandClass = 156
	CCUserCredential                CommandClass = 131
)

// NodeStatus represents the communication status of a Z-Wave node.
type NodeStatus int

// NodeStatus values matching zwave-js-server.
const (
	NodeStatusUnknown NodeStatus = 0
	NodeStatusAsleep  NodeStatus = 1
	NodeStatusAwake   NodeStatus = 2
	NodeStatusDead    NodeStatus = 3
	NodeStatusAlive   NodeStatus = 4
)

// String returns the canonical lowercase name matching HA / zwave-js-server.
func (s NodeStatus) String() string {
	switch s {
	case NodeStatusAsleep:
		return "asleep"
	case NodeStatusAwake:
		return "awake"
	case NodeStatusDead:
		return "dead"
	case NodeStatusAlive:
		return "alive"
	default:
		return "unknown"
	}
}

// SetValueStatus is the result status returned by node.set_value / multicast_group.set_value.
type SetValueStatus int

// SetValueStatus values returned by set_value commands.
const (
	SetValueStatusNoDeviceSupport     SetValueStatus = 0
	SetValueStatusWorking             SetValueStatus = 1
	SetValueStatusFail                SetValueStatus = 2
	SetValueStatusEndpointNotFound    SetValueStatus = 3
	SetValueStatusNotImplemented      SetValueStatus = 4
	SetValueStatusInvalidValue        SetValueStatus = 5
	SetValueStatusSuccessUnsupervised SetValueStatus = 254
	SetValueStatusSuccess             SetValueStatus = 255
)

// Success reports whether the set_value call succeeded (or is in progress).
func (s SetValueStatus) Success() bool {
	return s == SetValueStatusWorking ||
		s == SetValueStatusSuccessUnsupervised ||
		s == SetValueStatusSuccess
}

// ConfigurationValueFormat describes the wire format of a Configuration CC parameter.
type ConfigurationValueFormat int

// ConfigurationValueFormat values for Configuration CC parameters.
const (
	ConfigFormatSignedInteger   ConfigurationValueFormat = 0
	ConfigFormatUnsignedInteger ConfigurationValueFormat = 1
	ConfigFormatEnumerated      ConfigurationValueFormat = 2
	ConfigFormatBitField        ConfigurationValueFormat = 3
)

// ConfigurationValueType classifies how a configuration parameter should be presented/validated.
type ConfigurationValueType string

// ConfigurationValueType values for Configuration CC parameters.
const (
	ConfigTypeManualEntry ConfigurationValueType = "manual_entry"
	ConfigTypeEnumerated  ConfigurationValueType = "enumerated"
	ConfigTypeRange       ConfigurationValueType = "range"
	ConfigTypeBoolean     ConfigurationValueType = "boolean"
	ConfigTypeUndefined   ConfigurationValueType = "undefined"
)

// ControllerStatus represents the RF status of the Z-Wave controller.
type ControllerStatus int

// ControllerStatus values.
const (
	ControllerStatusReady        ControllerStatus = 0
	ControllerStatusAwake        ControllerStatus = 1
	ControllerStatusUnresponsive ControllerStatus = 2
)

// String returns the canonical lowercase name matching HA / zwave-js-server.
func (s ControllerStatus) String() string {
	switch s {
	case ControllerStatusAwake:
		return "awake"
	case ControllerStatusUnresponsive:
		return "unresponsive"
	default:
		return "ready"
	}
}

// InclusionState represents the controller's inclusion/exclusion state.
type InclusionState int

// InclusionState values.
const (
	InclusionStateIdle       InclusionState = 0
	InclusionStateIncluding  InclusionState = 1
	InclusionStateExcluding  InclusionState = 2
	InclusionStateBusy       InclusionState = 3
	InclusionStateSmartStart InclusionState = 4
)

// knownCommandClasses are the values of zwave-js-server-python's
// CommandClass enum.
var knownCommandClasses = map[int]bool{}

func init() {
	for _, id := range []int{0, 32, 33, 34, 35, 37, 38, 39, 40, 41, 43, 44, 45, 48, 49, 50, 51, 52, 53, 54, 55, 57, 58, 59,
		60, 61, 62, 63, 64, 65, 66, 67, 68, 69, 70, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81, 82, 83, 84, 85, 86, 87, 88,
		89, 90, 91, 92, 93, 94, 95, 96, 97, 98, 99, 100, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111, 112, 113, 114,
		115, 116, 117, 118, 119, 120, 121, 122, 123, 124, 125, 126, 128, 129, 130, 132, 133, 134, 135, 136, 137, 138, 139,
		140, 142, 143, 144, 145, 146, 147, 148, 152, 154, 155, 156, 157, 158, 159, 160, 161, 162, 163, 239, 61696} {
		knownCommandClasses[id] = true
	}
}

// KnownCommandClass reports whether id is a CommandClass of the Python
// client (CommandClass(id) does not raise).
func KnownCommandClass(id int) bool { return knownCommandClasses[id] }

// KnownCommandClasses are the CommandClass values, sorted.
func KnownCommandClasses() []int { return slices.Sorted(maps.Keys(knownCommandClasses)) }
