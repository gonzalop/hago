// Package homekitcontroller implements Home Assistant's homekit_controller
// integration (HomeKit Device) for HAP over IP (_hap._tcp) accessories.
//
// shortcut: IP (_hap._tcp) transport only (no BLE or Thread/CoAP _hap._udp yet).
// shortcut: entity platforms cover climate (Thermostat), light (Lightbulb),
// switch (Switch, Outlet, Faucet, Valve), lock (LockMechanism), cover
// (GarageDoorOpener, WindowCovering, Window), fan (Fan, FanV2, AirPurifier),
// sensor (temperature, humidity, battery), binary_sensor (occupancy, motion,
// contact, low battery, fault), select (temperature units, Ecobee mode), and
// button (identify, Ecobee clear hold); other HAP services (camera, media
// player, alarm, humidifier, etc.) are not mapped yet.
package homekitcontroller

import (
	"fmt"
	"strings"
)

// Domain is the Home Assistant integration domain.
const Domain = "homekit_controller"

// Device registry identifier types matching HA's homekit_controller.
const (
	IdentifierAccessoryID = "homekit_controller:accessory-id"
)

// Config entry data keys matching HA's aiohomekit IP pairing format.
const (
	KeyAccessoryPairingID = "AccessoryPairingID"
	KeyAccessoryIP        = "AccessoryIP"
	KeyAccessoryIPs       = "AccessoryIPs"
	KeyAccessoryPort      = "AccessoryPort"
	KeyAccessoryLTPK      = "AccessoryLTPK"
	KeyIOSPairingID       = "iOSPairingId"
	KeyIOSDeviceLTSK      = "iOSDeviceLTSK"
	KeyIOSDeviceLTPK      = "iOSDeviceLTPK"
	KeyConnection         = "Connection"
	ConnectionIP          = "IP"
)

const hapBaseUUIDSuffix = "-0000-1000-8000-0026BB765291"

// Standard HAP service UUIDs (normalized uppercase 36-char form).
const (
	SvcAccessoryInformation = "0000003E-0000-1000-8000-0026BB765291"
	SvcFan                  = "00000040-0000-1000-8000-0026BB765291"
	SvcGarageDoorOpener     = "00000041-0000-1000-8000-0026BB765291"
	SvcLightbulb            = "00000043-0000-1000-8000-0026BB765291"
	SvcLockMechanism        = "00000045-0000-1000-8000-0026BB765291"
	SvcOutlet               = "00000047-0000-1000-8000-0026BB765291"
	SvcSwitch               = "00000049-0000-1000-8000-0026BB765291"
	SvcThermostat           = "0000004A-0000-1000-8000-0026BB765291"
	SvcContactSensor        = "00000080-0000-1000-8000-0026BB765291"
	SvcHumiditySensor       = "00000082-0000-1000-8000-0026BB765291"
	SvcMotionSensor         = "00000085-0000-1000-8000-0026BB765291"
	SvcOccupancySensor      = "00000086-0000-1000-8000-0026BB765291"
	SvcTemperatureSensor    = "0000008A-0000-1000-8000-0026BB765291"
	SvcWindow               = "0000008B-0000-1000-8000-0026BB765291"
	SvcWindowCovering       = "0000008C-0000-1000-8000-0026BB765291"
	SvcBatteryService       = "00000096-0000-1000-8000-0026BB765291"
	SvcFanV2                = "000000B7-0000-1000-8000-0026BB765291"
	SvcAirPurifier          = "000000BB-0000-1000-8000-0026BB765291"
	SvcValve                = "000000D0-0000-1000-8000-0026BB765291"
	SvcFaucet               = "000000D7-0000-1000-8000-0026BB765291"
)

// Standard HAP characteristic UUIDs (normalized uppercase 36-char form).
const (
	CharBrightness               = "00000008-0000-1000-8000-0026BB765291"
	CharCoolingThresholdTemp     = "0000000D-0000-1000-8000-0026BB765291"
	CharCurrentDoorState         = "0000000E-0000-1000-8000-0026BB765291"
	CharCurrentHeatingCooling    = "0000000F-0000-1000-8000-0026BB765291"
	CharCurrentRelativeHumidity  = "00000010-0000-1000-8000-0026BB765291"
	CharCurrentTemperature       = "00000011-0000-1000-8000-0026BB765291"
	CharHeatingThresholdTemp     = "00000012-0000-1000-8000-0026BB765291"
	CharHue                      = "00000013-0000-1000-8000-0026BB765291"
	CharIdentify                 = "00000014-0000-1000-8000-0026BB765291"
	CharLockCurrentState         = "0000001D-0000-1000-8000-0026BB765291"
	CharLockTargetState          = "0000001E-0000-1000-8000-0026BB765291"
	CharManufacturer             = "00000020-0000-1000-8000-0026BB765291"
	CharModel                    = "00000021-0000-1000-8000-0026BB765291"
	CharMotionDetected           = "00000022-0000-1000-8000-0026BB765291"
	CharName                     = "00000023-0000-1000-8000-0026BB765291"
	CharObstructionDetected      = "00000024-0000-1000-8000-0026BB765291"
	CharOn                       = "00000025-0000-1000-8000-0026BB765291"
	CharOutletInUse              = "00000026-0000-1000-8000-0026BB765291"
	CharRotationDirection        = "00000028-0000-1000-8000-0026BB765291"
	CharRotationSpeed            = "00000029-0000-1000-8000-0026BB765291"
	CharSaturation               = "0000002F-0000-1000-8000-0026BB765291"
	CharSerialNumber             = "00000030-0000-1000-8000-0026BB765291"
	CharTargetDoorState          = "00000032-0000-1000-8000-0026BB765291"
	CharTargetHeatingCooling     = "00000033-0000-1000-8000-0026BB765291"
	CharTargetRelativeHumidity   = "00000034-0000-1000-8000-0026BB765291"
	CharTargetTemperature        = "00000035-0000-1000-8000-0026BB765291"
	CharTemperatureDisplayUnits  = "00000036-0000-1000-8000-0026BB765291"
	CharFirmwareRevision         = "00000052-0000-1000-8000-0026BB765291"
	CharHardwareRevision         = "00000053-0000-1000-8000-0026BB765291"
	CharBatteryLevel             = "00000068-0000-1000-8000-0026BB765291"
	CharContactSensorState       = "0000006A-0000-1000-8000-0026BB765291"
	CharCurrentHorizontalTilt    = "0000006C-0000-1000-8000-0026BB765291"
	CharCurrentPosition          = "0000006D-0000-1000-8000-0026BB765291"
	CharCurrentVerticalTilt      = "0000006E-0000-1000-8000-0026BB765291"
	CharHoldPosition             = "0000006F-0000-1000-8000-0026BB765291"
	CharOccupancyDetected        = "00000071-0000-1000-8000-0026BB765291"
	CharPositionState            = "00000072-0000-1000-8000-0026BB765291"
	CharStatusFault              = "00000077-0000-1000-8000-0026BB765291"
	CharStatusLowBattery         = "00000079-0000-1000-8000-0026BB765291"
	CharTargetHorizontalTilt     = "0000007B-0000-1000-8000-0026BB765291"
	CharTargetPosition           = "0000007C-0000-1000-8000-0026BB765291"
	CharTargetVerticalTilt       = "0000007D-0000-1000-8000-0026BB765291"
	CharTargetAirPurifierState   = "000000A8-0000-1000-8000-0026BB765291"
	CharCurrentFanState          = "000000AF-0000-1000-8000-0026BB765291"
	CharActive                   = "000000B0-0000-1000-8000-0026BB765291"
	CharSwingMode                = "000000B6-0000-1000-8000-0026BB765291"
	CharTargetFanState           = "000000BF-0000-1000-8000-0026BB765291"
	CharColorTemperature         = "000000CE-0000-1000-8000-0026BB765291"
	CharInUse                    = "000000D2-0000-1000-8000-0026BB765291"
	CharRemainingDuration        = "000000D4-0000-1000-8000-0026BB765291"
	CharIsConfigured             = "000000D6-0000-1000-8000-0026BB765291"
	CharVendorEcobeeCurrentMode  = "B7DDB9A3-54BB-4572-91D2-F1F5B0510F8C"
	CharVendorEcobeeSetHoldSched = "1B300BC2-CFFC-47FF-89F9-BD6CCF5F2853"
	CharVendorEcobeeClearHold    = "FA128DE6-9D7D-49A4-B6D8-4E4E234DEE38"
)

// normalizeUUID converts short HAP hex UUIDs (e.g. "4A", "F", "0011") and
// lowercase full UUIDs to uppercase 36-char canonical form.
func normalizeUUID(u string) string {
	u = strings.ToUpper(strings.TrimSpace(u))
	if len(u) == 0 {
		return ""
	}
	if !strings.Contains(u, "-") && len(u) <= 8 {
		return fmt.Sprintf("%08s%s", u, hapBaseUUIDSuffix)
	}
	return u
}

// normalizeHKID canonicalizes a HomeKit device ID (MAC-like hex) to lowercase
// matching HA's normalize_hkid.
func normalizeHKID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}
