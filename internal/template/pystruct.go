package template

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// maxStructSize caps the total packed size of a struct format to prevent OOM.
const maxStructSize = 1 << 20

// structError is struct.error.
func structError(format string, args ...any) error {
	return pyval.Errorf("error", format, args...)
}

// structItem is one code of a struct format.
type structItem struct {
	code   byte
	count  int // repeat count, or the length of s and p
	size   int
	offset int
}

// structFormat is a compiled struct format string (CPython's Struct).
type structFormat struct {
	order binary.ByteOrder
	items []structItem
	size  int
}

func (f *structFormat) values() int {
	n := 0
	for _, it := range f.items {
		switch it.code {
		case 'x':
		case 's', 'p':
			n++
		default:
			n += it.count
		}
	}
	return n
}

// parseStruct compiles a struct format for a 64-bit little-endian Linux
// host, where native sizes and alignment are those of amd64 and arm64.
func parseStruct(s string) (*structFormat, error) {
	f := &structFormat{order: binary.LittleEndian}
	native := true
	if s != "" {
		switch s[0] {
		case '@':
			s = s[1:]
		case '=', '<':
			native, s = false, s[1:]
		case '>', '!':
			native, s, f.order = false, s[1:], binary.BigEndian
		}
	}
	std := map[byte]int{'x': 1, 'c': 1, 'b': 1, 'B': 1, '?': 1, 'h': 2, 'H': 2, 'i': 4, 'I': 4, 'l': 4, 'L': 4, 'q': 8, 'Q': 8, 'e': 2, 'f': 4, 'd': 8, 's': 1, 'p': 1}
	nativeOnly := map[byte]int{'n': 8, 'N': 8, 'P': 8}
	for i := 0; i < len(s); {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
			i++
			continue
		}
		count, hasCount := 0, false
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			count = count*10 + int(s[i]-'0')
			hasCount = true
			if count > math.MaxInt32 {
				return nil, structError("total struct size too long")
			}
			i++
		}
		if i == len(s) {
			if hasCount {
				return nil, structError("repeat count given without format specifier")
			}
			break
		}
		c = s[i]
		i++
		if !hasCount {
			count = 1
		}
		size, ok := std[c]
		if n, nat := nativeOnly[c]; nat {
			if !native {
				return nil, structError("bad char in struct format")
			}
			size, ok = n, true
		}
		if !ok {
			return nil, structError("bad char in struct format")
		}
		if native && (c == 'l' || c == 'L') {
			size = 8
		}
		if native && size > 1 && c != 's' && c != 'p' {
			f.size = (f.size + size - 1) / size * size
		}
		if f.size > maxStructSize {
			return nil, structError("total struct size too long")
		}
		it := structItem{code: c, count: count, size: size, offset: f.size}
		if c == 's' || c == 'p' {
			if count > maxStructSize-f.size {
				return nil, structError("total struct size too long")
			}
			f.size += count
		} else {
			if count > (maxStructSize-f.size)/size {
				return nil, structError("total struct size too long")
			}
			f.size += size * count
		}
		f.items = append(f.items, it)
	}
	return f, nil
}

// structPack is struct.pack(format, *values).
func structPack(format string, values ...any) (pyval.Bytes, error) {
	f, err := parseStruct(format)
	if err != nil {
		return nil, err
	}
	if n := f.values(); n != len(values) {
		return nil, structError("pack expected %d items for packing (got %d)", n, len(values))
	}
	out := make([]byte, f.size)
	vi := 0
	for _, it := range f.items {
		switch it.code {
		case 'x':
			continue
		case 's', 'p':
			b, ok := values[vi].(pyval.Bytes)
			if !ok {
				return nil, structError("argument for '%c' must be a bytes object", it.code)
			}
			vi++
			dst := out[it.offset : it.offset+it.count]
			if it.code == 'p' && it.count > 0 {
				n := min(len(b), it.count-1, 255)
				dst[0] = byte(n)
				copy(dst[1:], b[:n])
			} else {
				copy(dst, b)
			}
			continue
		}
		for k := range it.count {
			if err := packOne(f.order, out[it.offset+k*it.size:], it.code, it.size, values[vi]); err != nil {
				return nil, err
			}
			vi++
		}
	}
	return out, nil
}

func packOne(order binary.ByteOrder, dst []byte, code byte, size int, v any) error {
	switch code {
	case '?':
		dst[0] = 0
		if pyval.Truthy(v) {
			dst[0] = 1
		}
		return nil
	case 'c':
		b, ok := v.(pyval.Bytes)
		if !ok || len(b) != 1 {
			return structError("char format requires a bytes object of length 1")
		}
		dst[0] = b[0]
		return nil
	case 'e', 'f', 'd':
		x, ok := v.(float64)
		if !ok {
			if !pyval.IsNumber(v) {
				return structError("required argument is not a float")
			}
			x, _ = pyval.AsFloat(v)
		}
		switch code {
		case 'e':
			h, ok := float16Bits(x)
			if !ok {
				return pyval.Errorf("OverflowError", "float too large to pack with e format")
			}
			order.PutUint16(dst, h)
		case 'f':
			if !math.IsInf(x, 0) && !math.IsNaN(x) && math.Abs(x) > math.MaxFloat32 {
				return pyval.Errorf("OverflowError", "float too large to pack with f format")
			}
			order.PutUint32(dst, math.Float32bits(float32(x)))
		default:
			order.PutUint64(dst, math.Float64bits(x))
		}
		return nil
	}
	var n *big.Int
	switch x := v.(type) {
	case bool:
		n = big.NewInt(0)
		if x {
			n.SetInt64(1)
		}
	case int64:
		n = big.NewInt(x)
	case *big.Int:
		n = x
	default:
		return structError("required argument is not an integer")
	}
	signed := code >= 'a' && code <= 'z'
	bitsN := uint(size * 8)
	lo, hi := big.NewInt(0), new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), bitsN), big.NewInt(1))
	if signed {
		lo = new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), bitsN-1))
		hi = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), bitsN-1), big.NewInt(1))
	}
	if n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
		if code == 'b' || code == 'B' || code == 'h' || code == 'H' {
			return structError("%s", rangeMsg(code, lo, hi))
		}
		return structError("'%c' format requires %s <= number <= %s", code, lo, hi)
	}
	u := new(big.Int).And(n, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), bitsN), big.NewInt(1))).Uint64()
	switch size {
	case 1:
		dst[0] = byte(u)
	case 2:
		order.PutUint16(dst, uint16(u))
	case 4:
		order.PutUint32(dst, uint32(u))
	default:
		order.PutUint64(dst, u)
	}
	return nil
}

func rangeMsg(code byte, lo, hi *big.Int) string {
	switch code {
	case 'b':
		return "byte format requires -128 <= number <= 127"
	case 'B':
		return "ubyte format requires 0 <= number <= 255"
	case 'h':
		return "short format requires -32768 <= number <= 32767"
	}
	return fmt.Sprintf("ushort format requires %s <= number <= %s", lo, hi)
}

// structUnpackFrom is struct.unpack_from(format, buffer, offset).
func structUnpackFrom(format string, buf any, offset int) (pyval.Tuple, error) {
	f, err := parseStruct(format)
	if err != nil {
		return nil, err
	}
	var data []byte
	switch b := buf.(type) {
	case pyval.Bytes:
		data = b
	default:
		return nil, pyval.TypeError("a bytes-like object is required, not '%s'", pyval.TypeName(buf))
	}
	if offset < 0 {
		if offset+len(data) < 0 {
			return nil, structError("offset %d out of range for %d-byte buffer", offset, len(data))
		}
		offset += len(data)
	}
	if len(data)-offset < f.size {
		if offset > len(data) {
			return nil, structError("offset %d out of range for %d-byte buffer", offset, len(data))
		}
		return nil, structError("unpack_from requires a buffer of at least %d bytes for unpacking %d bytes at offset %d (actual buffer size is %d)", f.size+offset, f.size, offset, len(data))
	}
	data = data[offset:]
	var out pyval.Tuple
	for _, it := range f.items {
		switch it.code {
		case 'x':
			continue
		case 's':
			out = append(out, pyval.Bytes(append([]byte(nil), data[it.offset:it.offset+it.count]...)))
			continue
		case 'p':
			b := data[it.offset : it.offset+it.count]
			n := 0
			if len(b) > 0 {
				n = min(int(b[0]), len(b)-1)
				b = b[1:]
			}
			out = append(out, pyval.Bytes(append([]byte(nil), b[:n]...)))
			continue
		}
		for k := range it.count {
			out = append(out, unpackOne(f.order, data[it.offset+k*it.size:], it.code, it.size))
		}
	}
	return out, nil
}

func unpackOne(order binary.ByteOrder, src []byte, code byte, size int) any {
	switch code {
	case '?':
		return src[0] != 0
	case 'c':
		return pyval.Bytes{src[0]}
	case 'e':
		return float16Value(order.Uint16(src))
	case 'f':
		return float64(math.Float32frombits(order.Uint32(src)))
	case 'd':
		return math.Float64frombits(order.Uint64(src))
	}
	var u uint64
	switch size {
	case 1:
		u = uint64(src[0])
	case 2:
		u = uint64(order.Uint16(src))
	case 4:
		u = uint64(order.Uint32(src))
	default:
		u = order.Uint64(src)
	}
	if code >= 'a' && code <= 'z' { // signed
		shift := 64 - uint(size*8)
		return int64(u<<shift) >> shift
	}
	if u > math.MaxInt64 {
		return new(big.Int).SetUint64(u)
	}
	return int64(u)
}

// float16Bits is IEEE 754 binary16 with round-half-even.
func float16Bits(x float64) (uint16, bool) {
	b := math.Float64bits(x)
	sign := uint16(b>>48) & 0x8000
	if math.IsNaN(x) {
		return sign | 0x7e00, true
	}
	if math.IsInf(x, 0) {
		return sign | 0x7c00, true
	}
	a := math.Abs(x)
	if a == 0 {
		return sign, true
	}
	// Scale to an integer mantissa with round-half-even.
	exp := math.Ilogb(a)
	if exp < -14 { // subnormal: units of 2**-24
		m := math.RoundToEven(a * (1 << 24))
		return sign | uint16(m), true
	}
	m := math.RoundToEven(math.Ldexp(a, 10-exp))
	if m == 2048 {
		m, exp = 1024, exp+1
	}
	if exp > 15 {
		return 0, false
	}
	return sign | uint16(exp+15)<<10 | (uint16(m) & 0x3ff), true
}

func float16Value(h uint16) float64 {
	sign := 1.0
	if h&0x8000 != 0 {
		sign = -1
	}
	exp := int(h>>10) & 0x1f
	m := float64(h & 0x3ff)
	switch exp {
	case 0:
		return sign * math.Ldexp(m, -24)
	case 0x1f:
		if m == 0 {
			return math.Inf(int(sign))
		}
		return math.NaN()
	}
	return sign * math.Ldexp(1024+m, exp-25)
}

// fromHex is bytes.fromhex.
func fromHex(v any) (pyval.Bytes, error) {
	s, ok := v.(string)
	if !ok {
		return nil, pyval.TypeError("fromhex() argument must be str, not %s", pyval.TypeName(v))
	}
	out := pyval.Bytes{}
	hexVal := func(c byte) int {
		switch {
		case c >= '0' && c <= '9':
			return int(c - '0')
		case c >= 'a' && c <= 'f':
			return int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			return int(c-'A') + 10
		}
		return -1
	}
	for i := 0; i < len(s); {
		if strings.IndexByte(" \t\n\r\v\f", s[i]) >= 0 {
			i++
			continue
		}
		hi := hexVal(s[i])
		if hi < 0 {
			return nil, pyval.ValueError("non-hexadecimal number found in fromhex() arg at position %d", i)
		}
		if i+1 >= len(s) || hexVal(s[i+1]) < 0 {
			return nil, pyval.ValueError("non-hexadecimal number found in fromhex() arg at position %d", i+1)
		}
		out = append(out, byte(hi<<4|hexVal(s[i+1])))
		i += 2
	}
	return out, nil
}
