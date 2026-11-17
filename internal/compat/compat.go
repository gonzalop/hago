// Package compat records the Home Assistant release hago is wire- and
// storage-compatible with. See compat/HA_VERSION for the source commits.
package compat

// HAVersion is reported to clients as the core version. The frontend gates
// features on it, so it must match the release the embedded frontend expects.
const HAVersion = "2026.12.0"
