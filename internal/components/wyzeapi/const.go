// Package wyzeapi implements a native Home Assistant wyzeapi integration
// backed by internal/wyze, compatible with SecKatie/ha-wyzeapi config entries
// and entity unique IDs.
package wyzeapi

import (
	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
)

// Domain is the Home Assistant integration domain name.
const Domain = "wyzeapi"

// Config entry data and option keys (matching SecKatie/ha-wyzeapi).
const (
	ConfUsername         = "username"
	ConfPassword         = "password"
	ConfKeyID            = "key_id"
	ConfAPIKey           = "api_key"
	ConfAccessToken      = "access_token"
	ConfRefreshToken     = "refresh_token"
	ConfRefreshTime      = "refresh_time"
	ConfBulbLocalControl = "bulb_local_control"

	DefaultBulbLocalControl = true
)

// Entity / event constants matching ha-wyzeapi.
const (
	WyzeNotificationToggle = Domain + ".wyze.notification.toggle"
	WyzeCameraEvent        = "wyze_camera_event"
	Attribution            = "Data provided by Wyze"

	outdoorPlugParentModel = "WLPPO"
	outdoorPlugSubModel    = "WLPPO-SUB"
)

// supportedPlatforms are the entity platforms forwarded by wyzeapi.
var supportedPlatforms = []string{
	light.Domain,
	switchcomp.Domain,
	fan.Domain,
	lock.Domain,
	climate.Domain,
	alarmcontrolpanel.Domain,
	sensor.Domain,
	binarysensor.Domain,
	siren.Domain,
	cover.Domain,
	number.Domain,
	button.Domain,
	camera.Domain,
}

var (
	motionSwitchUnsupported = map[string]bool{
		"GW_BE1": true,
		"GW_GC1": true,
		"GW_GC2": true,
	}
	powerSwitchUnsupported = map[string]bool{
		"GW_BE1": true,
	}
	notificationSwitchUnsupported = map[string]bool{
		"GW_GC1": true,
		"GW_GC2": true,
	}
	sirenUnsupported = map[string]bool{
		"WYZECP1_JEF": true,
		"WYZEC1-JZ":   true,
		"GW_BE1":      true,
	}
	camerasWithBatteries = map[string]bool{
		"WVOD1":   true,
		"HL_WCO2": true,
		"AN_RSCW": true,
		"GW_BE1":  true,
		"GW_DBD":  true,
	}
)
