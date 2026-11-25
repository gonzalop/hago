package wyze

import (
	"fmt"
	"strconv"
)

// DeviceType identifies the Wyze product_type value.
type DeviceType string

// Known Wyze product_type values.
const (
	DeviceTypeLight               DeviceType = "Light"
	DeviceTypePlug                DeviceType = "Plug"
	DeviceTypeOutdoorPlug         DeviceType = "OutdoorPlug"
	DeviceTypeMeshLight           DeviceType = "MeshLight"
	DeviceTypeCamera              DeviceType = "Camera"
	DeviceTypeChimeSensor         DeviceType = "ChimeSensor"
	DeviceTypeContactSensor       DeviceType = "ContactSensor"
	DeviceTypeMotionSensor        DeviceType = "MotionSensor"
	DeviceTypeLeakSensor          DeviceType = "LeakSensor"
	DeviceTypeTemperatureHumidity DeviceType = "TemperatureHumidity"
	DeviceTypeWrist               DeviceType = "Wrist"
	DeviceTypeBaseStation         DeviceType = "BaseStation"
	DeviceTypeScale               DeviceType = "WyzeScale"
	DeviceTypeLock                DeviceType = "Lock"
	DeviceTypeGateway             DeviceType = "gateway"
	DeviceTypeCommon              DeviceType = "Common"
	DeviceTypeVacuum              DeviceType = "JA_RO2"
	DeviceTypeHeadphones          DeviceType = "JA.SC"
	DeviceTypeThermostat          DeviceType = "Thermostat"
	DeviceTypeGatewayV2           DeviceType = "GateWay"
	DeviceTypeUnknown             DeviceType = "Unknown"
	DeviceTypeSenseV2Gateway      DeviceType = "S1Gateway"
	DeviceTypeKeypad              DeviceType = "Keypad"
	DeviceTypeLightStrip          DeviceType = "LightStrip"
	DeviceTypeIrrigation          DeviceType = "Common"
)

var knownDeviceTypes = map[DeviceType]struct{}{
	DeviceTypeLight:               {},
	DeviceTypePlug:                {},
	DeviceTypeOutdoorPlug:         {},
	DeviceTypeMeshLight:           {},
	DeviceTypeCamera:              {},
	DeviceTypeChimeSensor:         {},
	DeviceTypeContactSensor:       {},
	DeviceTypeMotionSensor:        {},
	DeviceTypeLeakSensor:          {},
	DeviceTypeTemperatureHumidity: {},
	DeviceTypeWrist:               {},
	DeviceTypeBaseStation:         {},
	DeviceTypeScale:               {},
	DeviceTypeLock:                {},
	DeviceTypeGateway:             {},
	DeviceTypeCommon:              {},
	DeviceTypeVacuum:              {},
	DeviceTypeHeadphones:          {},
	DeviceTypeThermostat:          {},
	DeviceTypeGatewayV2:           {},
	DeviceTypeUnknown:             {},
	DeviceTypeSenseV2Gateway:      {},
	DeviceTypeKeypad:              {},
	DeviceTypeLightStrip:          {},
}

// PropertyID identifies a Wyze device property (pid).
type PropertyID string

// Known Wyze property IDs.
const (
	PropNotification          PropertyID = "P1"
	PropOn                    PropertyID = "P3"
	PropAvailable             PropertyID = "P5"
	PropBrightness            PropertyID = "P1501"
	PropColorTemp             PropertyID = "P1502"
	PropColor                 PropertyID = "P1507"
	PropColorMode             PropertyID = "P1508"
	PropLightstripEffects     PropertyID = "P1522"
	PropLightstripMusicMode   PropertyID = "P1535"
	PropDoorOpen              PropertyID = "P2001"
	PropContactState          PropertyID = "P1301"
	PropMotionState           PropertyID = "P1302"
	PropCameraSiren           PropertyID = "P1049"
	PropAccessory             PropertyID = "P1056"
	PropSunMatch              PropertyID = "P1528"
	PropMotionDetection       PropertyID = "P1047"
	PropMotionDetectionToggle PropertyID = "P1001"
	PropWCOMotionDetection    PropertyID = "P1029"
)

var knownPropertyIDs = map[PropertyID]struct{}{
	PropNotification:          {},
	PropOn:                    {},
	PropAvailable:             {},
	PropBrightness:            {},
	PropColorTemp:             {},
	PropColor:                 {},
	PropColorMode:             {},
	PropLightstripEffects:     {},
	PropLightstripMusicMode:   {},
	PropDoorOpen:              {},
	PropContactState:          {},
	PropMotionState:           {},
	PropCameraSiren:           {},
	PropAccessory:             {},
	PropSunMatch:              {},
	PropMotionDetection:       {},
	PropMotionDetectionToggle: {},
	PropWCOMotionDetection:    {},
}

// WallSwitchProp identifies a Wyze Wall Switch IoT property.
type WallSwitchProp string

// Known Wyze Wall Switch IoT properties.
const (
	WallSwitchIoTState        WallSwitchProp = "iot_state"
	WallSwitchPower           WallSwitchProp = "switch-power"
	WallSwitchIoT             WallSwitchProp = "switch-iot"
	WallSwitchSinglePressType WallSwitchProp = "single_press_type"
)

// IrrigationProp identifies a Wyze Sprinkler IoT property.
type IrrigationProp string

// Known Wyze Sprinkler IoT properties.
const (
	IrrigationIoTState IrrigationProp = "iot_state"
	IrrigationRSSI     IrrigationProp = "RSSI"
	IrrigationIP       IrrigationProp = "IP"
	IrrigationSN       IrrigationProp = "sn"
	IrrigationSSID     IrrigationProp = "ssid"
)

// AirPurifierProp identifies a Wyze Air Purifier IoT property.
type AirPurifierProp string

// Known Wyze Air Purifier IoT properties.
const (
	AirPurifierAQI        AirPurifierProp = "aqi"
	AirPurifierIoTState   AirPurifierProp = "iot_state"
	AirPurifierFanMode    AirPurifierProp = "fan_mode"
	AirPurifierAppVersion AirPurifierProp = "app_version"
	AirPurifierSN         AirPurifierProp = "sn"
	AirPurifierWiFiMAC    AirPurifierProp = "wifi_mac"
)

// ResponseCode represents standard Wyze API response codes.
const (
	CodeSuccess          = "1"
	CodeParameterError   = "1001"
	CodeAccessTokenError = "2001"
	CodeDeviceOffline    = "3019"
)

// HMSStatus represents the Wyze Home Monitoring System arming state.
type HMSStatus string

// Known HMS arming statuses.
const (
	HMSDisarmed HMSStatus = "disarmed"
	HMSHome     HMSStatus = "home"
	HMSAway     HMSStatus = "away"
)

// DeviceMgmtToggle identifies a camera toggle in the device management API.
type DeviceMgmtToggle struct {
	PageID   string
	ToggleID string
}

// Known device-management camera toggles.
var (
	ToggleEventRecording = DeviceMgmtToggle{PageID: "cam_event_recording", ToggleID: "ge.motion_detect_recording"}
	ToggleNotification   = DeviceMgmtToggle{PageID: "cam_device_notify", ToggleID: "ge.push_switch"}
)

// PIDPair is a property ID/value pair for set_property_list and run_action_list.
type PIDPair struct {
	PID    string `json:"pid"`
	PValue string `json:"pvalue"`
}

// CreatePIDPair builds a PIDPair from a PropertyID and string value.
func CreatePIDPair(pid PropertyID, value string) PIDPair {
	return PIDPair{PID: string(pid), PValue: value}
}

// PropertyValue is a parsed property returned by GetPropertyList.
type PropertyValue struct {
	PID   PropertyID
	Value any
}

// Group represents a Wyze device group.
type Group struct {
	GroupID   string
	GroupName string
	Raw       map[string]any
}

// Device represents a Wyze device returned by get_object_list.
type Device struct {
	ProductType  string
	ProductModel string
	MAC          string
	Nickname     string
	DeviceParams map[string]any
	Raw          map[string]any
	Available    bool
}

// DeviceFromMap constructs a Device from a decoded JSON object.
func DeviceFromMap(m map[string]any) Device {
	d := Device{
		ProductType:  strVal(m["product_type"]),
		ProductModel: strVal(m["product_model"]),
		MAC:          strVal(m["mac"]),
		Nickname:     strVal(m["nickname"]),
		Raw:          m,
	}
	if dp, ok := m["device_params"].(map[string]any); ok {
		d.DeviceParams = dp
	} else {
		d.DeviceParams = map[string]any{}
	}
	return d
}

// Type returns the parsed DeviceType, or DeviceTypeUnknown if unrecognized.
func (d Device) Type() DeviceType {
	dt := DeviceType(d.ProductType)
	if _, ok := knownDeviceTypes[dt]; ok {
		return dt
	}
	return DeviceTypeUnknown
}

// ParamString returns a string parameter from DeviceParams (or "").
func (d Device) ParamString(key string) string {
	return strVal(d.DeviceParams[key])
}

// ParamInt returns an int parameter from DeviceParams.
func (d Device) ParamInt(key string) (int, bool) {
	return intVal(d.DeviceParams[key])
}

// File represents a media file attached to a Wyze camera event.
type File struct {
	FileID      string
	Type        string // "Image" or "Video"
	URL         string
	Status      int
	EnAlgorithm int
	EnPassword  string
	IsAI        int
	AITagList   []any
	AIURL       string
	FileParams  map[string]any
	Raw         map[string]any
}

// FileFromMap constructs a File from a decoded JSON object.
func FileFromMap(m map[string]any) File {
	f := File{
		FileID:     strVal(m["file_id"]),
		URL:        strVal(m["url"]),
		EnPassword: strVal(m["en_password"]),
		AIURL:      strVal(m["ai_url"]),
		Raw:        m,
	}
	if t, ok := intVal(m["type"]); ok && t == 1 {
		f.Type = "Image"
	} else {
		f.Type = "Video"
	}
	if v, ok := intVal(m["status"]); ok {
		f.Status = v
	}
	if v, ok := intVal(m["en_algorithm"]); ok {
		f.EnAlgorithm = v
	}
	if v, ok := intVal(m["is_ai"]); ok {
		f.IsAI = v
	}
	if v, ok := m["ai_tag_list"].([]any); ok {
		f.AITagList = v
	}
	if v, ok := m["file_params"].(map[string]any); ok {
		f.FileParams = v
	}
	return f
}

// Event represents a Wyze device event returned by get_event_list.
type Event struct {
	EventID                string
	DeviceMAC              string
	DeviceModel            string
	EventCategory          int
	EventValue             string
	EventTS                int64
	EventAckResult         int
	IsFeedbackCorrect      int
	IsFeedbackFace         int
	IsFeedbackPerson       int
	FileList               []map[string]any
	EventParams            map[string]any
	RecognizedInstanceList []any
	TagList                []any
	ReadState              int
	Raw                    map[string]any
}

// EventFromMap constructs an Event from a decoded JSON object.
func EventFromMap(m map[string]any) Event {
	e := Event{
		EventID:     strVal(m["event_id"]),
		DeviceMAC:   strVal(m["device_mac"]),
		DeviceModel: strVal(m["device_model"]),
		EventValue:  strVal(m["event_value"]),
		Raw:         m,
	}
	if v, ok := intVal(m["event_category"]); ok {
		e.EventCategory = v
	}
	if v, ok := int64Val(m["event_ts"]); ok {
		e.EventTS = v
	}
	if v, ok := intVal(m["event_ack_result"]); ok {
		e.EventAckResult = v
	}
	if v, ok := intVal(m["is_feedback_correct"]); ok {
		e.IsFeedbackCorrect = v
	}
	if v, ok := intVal(m["is_feedback_face"]); ok {
		e.IsFeedbackFace = v
	}
	if v, ok := intVal(m["is_feedback_person"]); ok {
		e.IsFeedbackPerson = v
	}
	if v, ok := intVal(m["read_state"]); ok {
		e.ReadState = v
	}
	if list, ok := m["file_list"].([]any); ok {
		for _, item := range list {
			if fm, ok := item.(map[string]any); ok {
				e.FileList = append(e.FileList, fm)
			}
		}
	}
	if v, ok := m["event_params"].(map[string]any); ok {
		e.EventParams = v
	}
	if v, ok := m["recognized_instance_list"].([]any); ok {
		e.RecognizedInstanceList = v
	}
	if v, ok := m["tag_list"].([]any); ok {
		e.TagList = v
	}
	return e
}

// ReturnEventForDevice returns the first event whose DeviceMAC matches dev.MAC.
func ReturnEventForDevice(dev Device, events []Event) *Event {
	for i := range events {
		if events[i].DeviceMAC == dev.MAC {
			return &events[i]
		}
	}
	return nil
}

func strVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

func intVal(v any) (int, bool) {
	n, ok := int64Val(v)
	return int(n), ok
}

func int64Val(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}
