// Package ulid generates ULIDs as Home Assistant does for context and
// registry ids: 26 upper-case Crockford base32 characters, a 48-bit
// millisecond timestamp followed by 80 random bits.
package ulid

import (
	"crypto/rand"
	"fmt"
	"time"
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
