// Package tuyalocal implements a native Home Assistant tuya_local integration
// speaking the Tuya Local LAN protocols v3.3, v3.4, and v3.5 directly over TCP.
package tuyalocal

import (
	binarysensor "github.com/gonzalop/hago/internal/components/binarysensor"
	numbercomp "github.com/gonzalop/hago/internal/components/number"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	timecomp "github.com/gonzalop/hago/internal/components/time"
)

// Domain is the Home Assistant integration domain (compatible with make-all/tuya-local).
const Domain = "tuya_local"

// Config entry data keys (matching make-all/tuya-local).
const (
	ConfHost            = "host"
	ConfDeviceID        = "device_id"
	ConfLocalKey        = "local_key"
	ConfProtocolVersion = "protocol_version"
	ConfType            = "type"
	ConfName            = "name"
	ConfPollOnly        = "poll_only"

	DefaultPort            = 6668
	DefaultProtocolVersion = "3.5"

	ProtocolVersionAuto = "auto"
	ProtocolVersion33   = "3.3"
	ProtocolVersion34   = "3.4"
	ProtocolVersion35   = "3.5"
)

// Tuya framing constants and command codes.
const (
	framePrefix55AA uint32 = 0x000055AA
	frameSuffix55AA uint32 = 0x0000AA55
	framePrefix6699 uint32 = 0x00006699
	frameSuffix6699 uint32 = 0x00009966

	cmdSessKeyNegStart  uint32 = 0x03
	cmdSessKeyNegResp   uint32 = 0x04
	cmdSessKeyNegFinish uint32 = 0x05
	cmdControl          uint32 = 0x07
	cmdStatus           uint32 = 0x08
	cmdHeartBeat        uint32 = 0x09
	cmdDPQuery          uint32 = 0x0a
	cmdControlNew       uint32 = 0x0d
	cmdDPQueryNew       uint32 = 0x10
	cmdUpdateDPs        uint32 = 0x12
)

// Protocol headers prepended to CONTROL / CONTROL_NEW payloads.
var (
	v33ProtocolHeader = []byte{'3', '.', '3', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	v34ProtocolHeader = []byte{'3', '.', '4', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	v35ProtocolHeader = []byte{'3', '.', '5', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
)

// supportedPlatforms are the entity platforms forwarded by tuya_local.
var supportedPlatforms = []string{
	switchcomp.Domain,
	numbercomp.Domain,
	binarysensor.Domain,
	timecomp.Domain,
}
