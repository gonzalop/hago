package metadata

// Built-in hago integrations that do not exist in upstream Home Assistant Core.
type hagoMeta struct {
	integrationType string
	files           map[string][]byte
}

var hagoIntegrations = map[string]hagoMeta{
	"sidecar": {
		integrationType: "hub",
		files: map[string][]byte{
			"manifest.json": []byte(`{
  "domain": "sidecar",
  "name": "Home Assistant Sidecar",
  "codeowners": [],
  "config_flow": true,
  "documentation": "https://github.com/gonzalop/hago",
  "integration_type": "hub",
  "iot_class": "local_push",
  "single_config_entry": true
}`),
			"strings.json": []byte(`{
  "title": "Home Assistant Sidecar",
  "config": {
    "step": {
      "user": {
        "title": "Connect to Home Assistant Sidecar",
        "description": "Connect to an upstream Home Assistant Core instance to mirror its integrations and entities.",
        "data": {
          "url": "URL",
          "token": "Long-Lived Access Token",
          "verify_ssl": "Verify SSL certificate",
          "include_domains": "Include domains",
          "exclude_domains": "Exclude domains",
          "forward_events": "Forward events"
        }
      },
      "reconfigure": {
        "title": "Reconfigure Home Assistant Sidecar",
        "description": "Update sidecar connection settings or domain filters.",
        "data": {
          "url": "URL",
          "token": "Long-Lived Access Token",
          "verify_ssl": "Verify SSL certificate",
          "include_domains": "Include domains",
          "exclude_domains": "Exclude domains",
          "forward_events": "Forward events"
        }
      }
    },
    "error": {
      "cannot_connect": "Failed to connect",
      "invalid_auth": "Invalid access token",
      "invalid_url": "Invalid URL"
    },
    "abort": {
      "single_instance_allowed": "Already configured. Only a single configuration possible.",
      "reconfigure_successful": "Re-configuration was successful"
    }
  }
}`),
			"icons.json": []byte(`{
  "services": {},
  "entity_component": {}
}`),
		},
	},
	"tuya_local": {
		integrationType: "device",
		files: map[string][]byte{
			"manifest.json": []byte(`{
  "domain": "tuya_local",
  "name": "Tuya Local",
  "codeowners": [],
  "config_flow": true,
  "documentation": "https://github.com/make-all/tuya-local",
  "integration_type": "device",
  "iot_class": "local_push"
}`),
			"strings.json": []byte(`{
  "title": "Tuya Local",
  "config": {
    "step": {
      "user": {
        "title": "Add Tuya Local device",
        "description": "Connect to a Tuya device directly over your local network (protocol v3.5).",
        "data": {
          "host": "Host / IP address",
          "device_id": "Device ID",
          "local_key": "Local key",
          "protocol_version": "Protocol version",
          "type": "Device profile",
          "name": "Name"
        }
      }
    },
    "error": {
      "invalid_host": "Host is required",
      "invalid_device_id": "Device ID is required",
      "invalid_local_key": "Local key must be 16 characters",
      "unknown_type": "Unknown device profile"
    },
    "abort": {
      "already_configured": "Device is already configured"
    }
  }
}`),
			"icons.json": []byte(`{
  "services": {},
  "entity_component": {}
}`),
		},
	},
}

func hagoFile(domain, name string) ([]byte, bool) {
	m, ok := hagoIntegrations[domain]
	if !ok {
		return nil, false
	}
	b, ok := m.files[name]
	return b, ok
}
