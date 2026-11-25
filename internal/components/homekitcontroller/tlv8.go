package homekitcontroller

import (
	"bytes"
	"fmt"
)

// HAP TLV8 tags (HAP Specification Table 4-6).
const (
	tlvMethod        byte = 0x00
	tlvIdentifier    byte = 0x01
	tlvSalt          byte = 0x02
	tlvPublicKey     byte = 0x03
	tlvProof         byte = 0x04
	tlvEncryptedData byte = 0x05
	tlvState         byte = 0x06
	tlvError         byte = 0x07
	tlvRetryDelay    byte = 0x08
	tlvSignature     byte = 0x0A
	tlvSeparator     byte = 0xFF
)

// HAP pairing methods.
const (
	methodPairSetup byte = 0x00
)

// HAP TLV8 error codes (HAP Specification Table 4-5).
const (
	tlvErrUnknown        byte = 0x01
	tlvErrAuthentication byte = 0x02
	tlvErrBackoff        byte = 0x03
	tlvErrMaxPeers       byte = 0x04
	tlvErrMaxTries       byte = 0x05
	tlvErrUnavailable    byte = 0x06
	tlvErrBusy           byte = 0x07
)

type tlvItem struct {
	Tag byte
	Val []byte
}

// encodeTLV8 encodes items into HAP TLV8 format, automatically fragmenting
// values longer than 255 bytes into consecutive items with the same tag.
func encodeTLV8(items ...tlvItem) []byte {
	var buf bytes.Buffer
	for _, item := range items {
		val := item.Val
		if len(val) == 0 {
			buf.WriteByte(item.Tag)
			buf.WriteByte(0)
			continue
		}
		for len(val) > 0 {
			n := min(len(val), 255)
			buf.WriteByte(item.Tag)
			buf.WriteByte(byte(n))
			buf.Write(val[:n])
			val = val[n:]
		}
	}
	return buf.Bytes()
}

// decodeTLV8 decodes HAP TLV8 bytes into a map of tag -> concatenated value.
// Consecutive items with the same tag are concatenated per HAP §14.1.
func decodeTLV8(data []byte) (map[byte][]byte, error) {
	out := make(map[byte][]byte)
	i := 0
	for i < len(data) {
		if i+2 > len(data) {
			return nil, fmt.Errorf("tlv8: truncated header at offset %d", i)
		}
		tag := data[i]
		length := int(data[i+1])
		i += 2
		if i+length > len(data) {
			return nil, fmt.Errorf("tlv8: truncated value for tag 0x%02x (need %d, have %d)", tag, length, len(data)-i)
		}
		if tag != tlvSeparator {
			out[tag] = append(out[tag], data[i:i+length]...)
		}
		i += length
	}
	return out, nil
}

func tlvErrorString(code byte) string {
	switch code {
	case tlvErrUnknown:
		return "unknown"
	case tlvErrAuthentication:
		return "authentication"
	case tlvErrBackoff:
		return "backoff"
	case tlvErrMaxPeers:
		return "max peers"
	case tlvErrMaxTries:
		return "max tries"
	case tlvErrUnavailable:
		return "unavailable"
	case tlvErrBusy:
		return "busy"
	default:
		return fmt.Sprintf("0x%02x", code)
	}
}
