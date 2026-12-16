package thread

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"net/netip"
	"unicode/utf8"
)

// MeshCoP Operational Dataset TLV tags (Thread 1.3/1.4 specification).
const (
	TLVChannel          uint8 = 0x00
	TLVPanID            uint8 = 0x01
	TLVExtPanID         uint8 = 0x02
	TLVNetworkName      uint8 = 0x03
	TLVPSKc             uint8 = 0x04
	TLVNetworkKey       uint8 = 0x05
	TLVMeshLocalPrefix  uint8 = 0x07
	TLVSecurityPolicy   uint8 = 0x0c
	TLVActiveTimestamp  uint8 = 0x0e
	TLVPendingTimestamp uint8 = 0x33
	TLVDelayTimer       uint8 = 0x34
	TLVChannelMask      uint8 = 0x35
	TLVWakeupChannel    uint8 = 0x4a
)

// securityPolicyBeaconsFlag is bit 0x08 of the first security policy flags byte
// (byte index 2). Removed in Thread 1.2.1; ignored when comparing datasets.
const securityPolicyBeaconsFlag = 0x08

// TLVError indicates a malformed MeshCoP Operational Dataset TLV string.
type TLVError struct {
	Msg string
}

func (e *TLVError) Error() string { return e.Msg }

// Dataset is a parsed MeshCoP Operational Dataset keyed by TLV tag.
type Dataset map[uint8][]byte

// ParseTLV parses a hex-encoded Thread Operational Dataset TLV string.
func ParseTLV(hexStr string) (Dataset, error) {
	raw, err := hex.DecodeString(hexStr)
	if err != nil {
		return nil, &TLVError{Msg: fmt.Sprintf("invalid hex: %v", err)}
	}
	ds := make(Dataset)
	for pos := 0; pos < len(raw); {
		if pos+2 > len(raw) {
			return nil, &TLVError{Msg: fmt.Sprintf("truncated TLV header at offset %d", pos)}
		}
		tag := raw[pos]
		length := int(raw[pos+1])
		pos += 2
		rem := len(raw) - pos
		if rem < length {
			return nil, &TLVError{Msg: fmt.Sprintf("expected %d bytes for tag %d, got %d", length, tag, rem)}
		}
		if _, dup := ds[tag]; dup {
			return nil, &TLVError{Msg: fmt.Sprintf("duplicated tag %d", tag)}
		}
		val := make([]byte, length)
		copy(val, raw[pos:pos+length])
		pos += length
		if err := validateTLVItem(tag, val); err != nil {
			return nil, err
		}
		ds[tag] = val
	}
	return ds, nil
}

func validateTLVItem(tag uint8, val []byte) error {
	switch tag {
	case TLVChannel, TLVWakeupChannel:
		if len(val) != 3 {
			return &TLVError{Msg: fmt.Sprintf("expected 3 bytes for tag %d, got %d", tag, len(val))}
		}
	case TLVPanID:
		if len(val) != 2 {
			return &TLVError{Msg: fmt.Sprintf("expected 2 bytes for tag %d, got %d", tag, len(val))}
		}
	case TLVExtPanID, TLVActiveTimestamp, TLVPendingTimestamp, TLVMeshLocalPrefix:
		if len(val) != 8 {
			return &TLVError{Msg: fmt.Sprintf("expected 8 bytes for tag %d, got %d", tag, len(val))}
		}
	case TLVNetworkName:
		if !utf8.Valid(val) {
			return &TLVError{Msg: "invalid UTF-8 in network name"}
		}
	}
	return nil
}

// Channel returns the IEEE 802.15.4 channel number, or nil if absent.
func (d Dataset) Channel() *int {
	v, ok := d[TLVChannel]
	if !ok || len(v) != 3 {
		return nil
	}
	ch := int(binary.BigEndian.Uint16(v[1:3]))
	return &ch
}

// ExtPanID returns the extended PAN ID as a lowercase hex string.
func (d Dataset) ExtPanID() string {
	v, ok := d[TLVExtPanID]
	if !ok {
		return ""
	}
	return hex.EncodeToString(v)
}

// PanID returns the PAN ID as a lowercase hex string, or nil if absent.
func (d Dataset) PanID() *string {
	v, ok := d[TLVPanID]
	if !ok {
		return nil
	}
	s := hex.EncodeToString(v)
	return &s
}

// NetworkName returns the UTF-8 network name, or nil if absent.
func (d Dataset) NetworkName() *string {
	v, ok := d[TLVNetworkName]
	if !ok {
		return nil
	}
	s := string(v)
	return &s
}

// ActiveTimestamp returns the 48-bit seconds and 15-bit ticks from the
// Active Timestamp TLV.
func (d Dataset) ActiveTimestamp() (seconds uint64, ticks uint16, ok bool) {
	v, exists := d[TLVActiveTimestamp]
	if !exists || len(v) != 8 {
		return 0, 0, false
	}
	raw := binary.BigEndian.Uint64(v)
	return raw >> 16, uint16((raw >> 1) & 0x7fff), true
}

// MeshLocalPrefix returns the /64 mesh-local IPv6 prefix address (zero-padded
// to 16 bytes, without prefix length), matching HA's diagnostics output.
func (d Dataset) MeshLocalPrefix() (netip.Addr, bool) {
	v, ok := d[TLVMeshLocalPrefix]
	if !ok || len(v) > 16 {
		return netip.Addr{}, false
	}
	var b [16]byte
	copy(b[:], v)
	return netip.AddrFrom16(b), true
}

// Equal reports whether two parsed datasets have identical tags and byte values.
func (d Dataset) Equal(other Dataset) bool {
	return maps.EqualFunc(d, other, bytes.Equal)
}

// NormalizedEqual reports whether two datasets are functionally equivalent,
// ignoring WakeupChannel and the legacy Beacons bit in SecurityPolicy.
func (d Dataset) NormalizedEqual(other Dataset) bool {
	return normalizeDataset(d).Equal(normalizeDataset(other))
}

func normalizeDataset(d Dataset) Dataset {
	out := make(Dataset, len(d))
	for k, v := range d {
		if k == TLVWakeupChannel {
			continue
		}
		if k == TLVSecurityPolicy && len(v) > 2 {
			cp := make([]byte, len(v))
			copy(cp, v)
			cp[2] &^= securityPolicyBeaconsFlag
			out[k] = cp
			continue
		}
		out[k] = v
	}
	return out
}

func compareTimestamps(aSec uint64, aTicks uint16, bSec uint64, bTicks uint16) int {
	if aSec < bSec {
		return -1
	}
	if aSec > bSec {
		return 1
	}
	if aTicks < bTicks {
		return -1
	}
	if aTicks > bTicks {
		return 1
	}
	return 0
}
