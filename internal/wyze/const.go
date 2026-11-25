// Package wyze is a standalone Go client for the Wyze API.
//
// It is a Go port of wyzeapy with zero dependencies on hago internals.
package wyze

// Wyze API base URLs and client identification constants.
const (
	// PhoneSystemType identifies the mobile OS type sent to Wyze endpoints.
	PhoneSystemType = "1"
	// DefaultAPIURL is the primary Wyze "/app" API base URL.
	DefaultAPIURL = "https://app.wyzecam.com"
	// DefaultAuthURL is the Wyze authentication API base URL.
	DefaultAuthURL = "https://auth-prod.api.wyze.com"
	// DefaultPlatformURL is the Wyze platform service base URL.
	DefaultPlatformURL = "https://wyze-platform-service.wyzecam.com"
	// DefaultDeviceMgmtURL is the Wyze device management service base URL.
	DefaultDeviceMgmtURL = "https://devicemgmt-service-beta.wyze.com"
	// DefaultSubscriptionURL is the Wyze subscription/toggle management base URL.
	DefaultSubscriptionURL = "https://ai-subscription-service-beta.wyzecam.com"
	// DefaultHMSURL is the Wyze Home Monitoring System base URL.
	DefaultHMSURL = "https://hms.api.wyze.com"
	// DefaultMembershipURL is the Wyze membership service base URL.
	DefaultMembershipURL = "https://wyze-membership-service.wyzecam.com"
	// DefaultLockURL is the Wyze lock (Ford) service base URL.
	DefaultLockURL = "https://yd-saas-toc.wyzecam.com"
)

// App metadata and API keys sent to Wyze endpoints.
const (
	APIKey      = "WMXHYf79Nr5gIlt3r0r7p9Tcw5bvs6BB4U8O8nGJ"
	AppVersion  = "2.18.43"
	AppVer      = "com.hualai.WyzeCam___2.18.43"
	AppName     = "com.hualai.WyzeCam"
	AppInfo     = "wyze_android_2.19.14"
	SC          = "9f275790cab94a72bd206c8876429f3c"
	SV          = "9d74946e652647e9b6c9d59326aef104"
	ClientVer   = "2"
	Source      = "ios/WZCameraSDK"
	AppPlatform = "ios"
	WebAppInfo  = "wyze_web_2.3.1"
)

// Signing secrets required by Wyze's API protocols.
const (
	OliveSigningSecret = "wyze_app_secret_key_132"
	OliveAppID         = "9319141212m2ik"
	FordAppKey         = "275965684684dbdaf29a0ed9"
	FordAppSecret      = "4deekof1ba311c5c33a9cb8e12787e8c"
	WebSigningSecret   = "gbJojEBViLklgwyyDikx5ztSvKBXI5oU"
	WebAppID           = "strv_e7f78e9e7738dc50"
)
