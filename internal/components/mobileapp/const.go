// Package mobileapp implements Home Assistant's mobile_app integration.
package mobileapp

const (
	// Domain is the mobile_app integration domain.
	Domain = "mobile_app"

	storageKey          = Domain
	storageVersion      = 1
	storageMinorVersion = 2

	confSecret   = "secret"
	confUserID   = "user_id"
	confWebhook  = "webhook_id"
	confCloudURL = "cloudhook_url"
	confRemoteUI = "remote_ui_url"

	attrAppData            = "app_data"
	attrAppID              = "app_id"
	attrAppName            = "app_name"
	attrAppVersion         = "app_version"
	attrDeviceID           = "device_id"
	attrDeviceName         = "device_name"
	attrManufacturer       = "manufacturer"
	attrModel              = "model"
	attrNoLegacyEncryption = "no_legacy_encryption"
	attrOSName             = "os_name"
	attrOSVersion          = "os_version"
	attrPushToken          = "push_token"
	attrPushURL            = "push_url"
	attrPushWSChannel      = "push_websocket_channel"
	attrStartLiveActivity  = "start_live_activity_token"
	attrSupportsEncryption = "supports_encryption"

	attrWebhookData          = "data"
	attrWebhookEncrypted     = "encrypted"
	attrWebhookEncryptedData = "encrypted_data"
	attrWebhookType          = "type"

	errEncryptionAlreadyEnabled = "encryption_already_enabled"
	errEncryptionRequired       = "encryption_required"
	errSensorNotRegistered      = "not_registered"
	errInvalidFormat            = "invalid_format"

	attrSensorAttributes     = "attributes"
	attrSensorDeviceClass    = "device_class"
	attrSensorDisabled       = "disabled"
	attrSensorEntityCategory = "entity_category"
	attrSensorIcon           = "icon"
	attrSensorName           = "name"
	attrSensorState          = "state"
	attrSensorStateClass     = "state_class"
	attrSensorType           = "type"
	attrSensorTypeBinary     = "binary_sensor"
	attrSensorTypeSensor     = "sensor"
	attrSensorUniqueID       = "unique_id"
	attrSensorUOM            = "unit_of_measurement"

	dataDeletedIDs         = "deleted_ids"
	dataLiveActivityTokens = "live_activity_tokens"

	defaultSensorIcon = "mdi:cellphone"
)
