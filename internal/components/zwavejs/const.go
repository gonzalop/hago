// Package zwavejs implements Home Assistant's Z-Wave JS integration.
package zwavejs

// Domain and config entry constants for the Z-Wave JS integration.
const (
	Domain = "zwave_js"
	Title  = "Z-Wave JS"

	DefaultURL = "ws://localhost:3000"

	ConfURL                     = "url"
	ConfUseAddon                = "use_addon"
	ConfIntegrationCreatedAddon = "integration_created_addon"
	ConfNetworkKey              = "network_key"
	ConfS0LegacyKey             = "s0_legacy_key"

	ExampleServerURL         = "ws://localhost:3000"
	ServerInstructionsURL    = "https://www.home-assistant.io/integrations/zwave_js/#advanced-installation-instructions"
	ConfigFlowVersion        = 1
	ConfigFlowMinorVersion   = 2
	EventValueNotification   = Domain + "_value_notification"
	EventNotification        = Domain + "_notification"
	EventValueUpdated        = Domain + "_value_updated"
	EventDeviceAddedRegistry = Domain + "_device_added_to_registry"
)

// Event payload attribute keys matching Home Assistant's zwave_js/const.py.
const (
	AttrDomain             = "domain"
	AttrNodeID             = "node_id"
	AttrHomeID             = "home_id"
	AttrHomeIDHex          = "home_id_hex"
	AttrEndpoint           = "endpoint"
	AttrDeviceID           = "device_id"
	AttrEntityID           = "entity_id"
	AttrCommandClass       = "command_class"
	AttrCommandClassName   = "command_class_name"
	AttrLabel              = "label"
	AttrProperty           = "property"
	AttrPropertyName       = "property_name"
	AttrPropertyKey        = "property_key"
	AttrPropertyKeyName    = "property_key_name"
	AttrValue              = "value"
	AttrValueRaw           = "value_raw"
	AttrType               = "type"
	AttrEvent              = "event"
	AttrEventLabel         = "event_label"
	AttrParameters         = "parameters"
	AttrEventType          = "event_type"
	AttrEventTypeLabel     = "event_type_label"
	AttrDataType           = "data_type"
	AttrDataTypeLabel      = "data_type_label"
	AttrEventData          = "event_data"
	AttrUrgency            = "urgency"
	AttrTestNodeID         = "test_node_id"
	AttrStatus             = "status"
	AttrAcknowledgedFrames = "acknowledged_frames"
	AttrDirection          = "direction"
	AttrMeterType          = "meter_type"
	AttrMeterTypeName      = "meter_type_name"
	AttrReservedValues     = "reserved_values"
)

// Platforms lists all 15 entity platforms supported by Z-Wave JS.
var Platforms = []string{
	"binary_sensor",
	"button",
	"climate",
	"cover",
	"event",
	"fan",
	"humidifier",
	"light",
	"lock",
	"number",
	"select",
	"sensor",
	"siren",
	"switch",
	"update",
}
