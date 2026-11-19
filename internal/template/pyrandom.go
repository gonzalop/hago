package template

import (
	"crypto/sha512"
	"math"
	"math/big"
	"math/bits"

	"github.com/gonzalop/hago/internal/pyval"
)

// pyRandom is CPython's random.Random: MT19937 seeded with init_by_array,
// so seeded shuffles give the same order as Home Assistant.
type pyRandom struct {
	mt  [624]uint32
	idx int
}

// newPyRandom is random.Random(seed) for seeds of type int, bool, float,
// str and bytes.
func newPyRandom(seed any) (*pyRandom, error) {
	var n *big.Int
	switch s := seed.(type) {
	case bool:
		n = big.NewInt(0)
		if s {
			n.SetInt64(1)
		}
	case int64:
		n = big.NewInt(s)
	case *big.Int:
		n = new(big.Int).Set(s)
	case float64:
		n = big.NewInt(pyHashFloat(s))
	case string:
		b := []byte(s)
		sum := sha512.Sum512(b)
		n = new(big.Int).SetBytes(append(b, sum[:]...))
	default:
		return nil, pyval.TypeError("The only supported seed types are:\nNone, int, float, str, bytes, and bytearray.")
	}
	n.Abs(n)
	// Little-endian 32-bit words, at least one.
	var key []uint32
	for _, w := range n.Bits() {
		key = append(key, uint32(w))
		if bits.UintSize == 64 {
			key = append(key, uint32(uint64(w)>>32))
		}
	}
	for len(key) > 1 && key[len(key)-1] == 0 {
		key = key[:len(key)-1]
	}
	if len(key) == 0 {
		key = []uint32{0}
	}
	r := &pyRandom{}
	r.initByArray(key)
	return r, nil
}

func (r *pyRandom) initGenrand(s uint32) {
	r.mt[0] = s
	for i := 1; i < len(r.mt); i++ {
		r.mt[i] = 1812433253*(r.mt[i-1]^(r.mt[i-1]>>30)) + uint32(i)
	}
	r.idx = len(r.mt)
}

func (r *pyRandom) initByArray(key []uint32) {
	const n = 624
	r.initGenrand(19650218)
	i, j := 1, 0
	for k := max(n, len(key)); k > 0; k-- {
		r.mt[i] = (r.mt[i] ^ ((r.mt[i-1] ^ (r.mt[i-1] >> 30)) * 1664525)) + key[j] + uint32(j)
		i++
		j++
		if i >= n {
			r.mt[0] = r.mt[n-1]
			i = 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k := n - 1; k > 0; k-- {
		r.mt[i] = (r.mt[i] ^ ((r.mt[i-1] ^ (r.mt[i-1] >> 30)) * 1566083941)) - uint32(i)
		i++
		if i >= n {
			r.mt[0] = r.mt[n-1]
			i = 1
		}
	}
	r.mt[0] = 0x80000000
}

func (r *pyRandom) uint32() uint32 {
	const n, m = 624, 397
	mag := [2]uint32{0, 0x9908b0df}
	if r.idx >= n {
		for k := range n {
			y := (r.mt[k] & 0x80000000) | (r.mt[(k+1)%n] & 0x7fffffff)
			r.mt[k] = r.mt[(k+m)%n] ^ (y >> 1) ^ mag[y&1]
		}
		r.idx = 0
	}
	y := r.mt[r.idx]
	r.idx++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// below is Random._randbelow_with_getrandbits for n < 2**32.
func (r *pyRandom) below(n int) int {
	k := bits.Len(uint(n))
	for {
		if v := int(r.uint32() >> (32 - k)); v < n {
			return v
		}
	}
}

// shuffle is Random.shuffle.
func (r *pyRandom) shuffle(x []any) {
	for i := len(x) - 1; i > 0; i-- {
		j := r.below(i + 1)
		x[i], x[j] = x[j], x[i]
	}
}

// pyHashFloat is CPython's hash(float) for finite values (_Py_HashDouble).
func pyHashFloat(v float64) int64 {
	const bitsP = 61
	const p = uint64(1)<<bitsP - 1
	switch {
	case math.IsInf(v, 1):
		return 314159
	case math.IsInf(v, -1):
		return -314159
	case math.IsNaN(v):
		return 0
	}
	m, e := math.Frexp(v)
	sign := int64(1)
	if m < 0 {
		sign, m = -1, -m
	}
	var x uint64
	for m != 0 {
		x = ((x << 28) & p) | x>>(bitsP-28)
		m *= 268435456.0
		e -= 28
		y := uint64(m)
		m -= float64(y)
		x += y
		if x >= p {
			x -= p
		}
	}
	if e >= 0 {
		e %= bitsP
	} else {
		e = bitsP - 1 - ((-1 - e) % bitsP)
	}
	x = ((x << uint(e)) & p) | x>>(bitsP-uint(e))
	h := int64(x) * sign
	if h == -1 {
		h = -2
	}
	return h
}
