// Package ulid generates ULIDs as Home Assistant does for context and
// registry ids: 26 upper-case Crockford base32 characters, a 48-bit
// millisecond timestamp followed by 80 random bits.
package ulid

import (
	"crypto/rand"
	"fmt"
	"time"
	"unicode/utf8"
)

const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// Now returns a ULID for the current time.
func Now() string { return At(time.Now()) }

// At returns a ULID whose timestamp part is t.
func At(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:])
	return encode(b)
}

// FromBytes is ulid_transform's bytes_to_ulid: the ULID of 16 bytes.
func FromBytes(b []byte) string {
	var a [16]byte
	copy(a[:], b)
	return encode(a)
}

func encode(b [16]byte) string {
	var out [26]byte
	// 128 bits -> 26 base32 digits; the first digit holds the top 3 bits.
	var acc uint64
	var hi = uint64(b[0])<<40 | uint64(b[1])<<32 | uint64(b[2])<<24 | uint64(b[3])<<16 | uint64(b[4])<<8 | uint64(b[5])
	// Timestamp: 48 bits -> 10 digits (top 2 bits of digit 0 are zero).
	for i := 9; i >= 0; i-- {
		out[i] = alphabet[hi&31]
		hi >>= 5
	}
	// Randomness: 80 bits -> 16 digits.
	bits := 0
	pos := 10
	for i := 6; i < 16; i++ {
		acc = acc<<8 | uint64(b[i])
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[pos] = alphabet[(acc>>uint(bits))&31]
			pos++
		}
	}
	return string(out[:])
}

// Time returns the timestamp encoded in a ULID; ok is false if s is not a
// ULID.
func Time(s string) (t time.Time, ok bool) {
	if len(s) != 26 {
		return time.Time{}, false
	}
	var ms uint64
	for i := range 10 {
		v := decodeChar(s[i])
		if v < 0 {
			return time.Time{}, false
		}
		ms = ms<<5 | uint64(v)
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}

func decodeChar(c byte) int {
	if c >= 'a' && c <= 'z' {
		c -= 'a' - 'A'
	}
	for i := range len(alphabet) {
		if alphabet[i] == c {
			return i
		}
	}
	return -1
}

// HexAt is ulid_hex: the timestamp and randomness as 32 lower-case hex
// digits.
func HexAt(t time.Time) string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%012x%x", uint64(t.UnixMilli()), b)
}

// ToBytes is ulid_transform's ulid_to_bytes: the 16 bytes of a 26
// character ULID, case-insensitive, I and L read as 1 and O as 0; like
// ulid_transform, an invalid character reads as all bits set.
func ToBytes(s string) ([]byte, bool) {
	if utf8.RuneCountInString(s) != 26 || len(s) != 26 {
		return nil, false
	}
	var v [26]byte
	for i := range v {
		c := s[i]
		switch c {
		case 'I', 'i', 'L', 'l':
			v[i] = 1
		case 'O', 'o':
			v[i] = 0
		default:
			if d := decodeChar(c); d >= 0 {
				v[i] = byte(d)
			} else {
				v[i] = 0xff
			}
		}
	}
	return []byte{
		v[0]<<5 | v[1],
		v[2]<<3 | v[3]>>2,
		v[3]<<6 | v[4]<<1 | v[5]>>4,
		v[5]<<4 | v[6]>>1,
		v[6]<<7 | v[7]<<2 | v[8]>>3,
		v[8]<<5 | v[9],
		v[10]<<3 | v[11]>>2,
		v[11]<<6 | v[12]<<1 | v[13]>>4,
		v[13]<<4 | v[14]>>1,
		v[14]<<7 | v[15]<<2 | v[16]>>3,
		v[16]<<5 | v[17],
		v[18]<<3 | v[19]>>2,
		v[19]<<6 | v[20]<<1 | v[21]>>4,
		v[21]<<4 | v[22]>>1,
		v[22]<<7 | v[23]<<2 | v[24]>>3,
		v[24]<<5 | v[25],
	}, true
}
