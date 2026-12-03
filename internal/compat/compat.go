// Package compat records the Home Assistant release hago is wire- and
// storage-compatible with. See compat/HA_VERSION for the source commits.
package compat

// HAVersion is reported to clients as the core version. The frontend gates
// features on it, so it must match the release the embedded frontend expects.
const HAVersion = "2026.12.0"

// PinnedVersion is the exact core version in compat/HA_VERSION (including any
// .dev0 suffix while tracking a pre-release commit). Golden tests use it to
// match artifacts produced by the pinned checkout.
const PinnedVersion = "2026.12.0.dev0"
