package utilitymeter

import (
	"math/big"
	"strings"
)

// dec is an exact base-10 fixed-scale decimal matching Python's Decimal
// behavior for addition, subtraction, and string formatting.
type dec struct {
	val   *big.Int // unscaled integer: value = val * 10^(-scale)
	scale int      // >= 0
}

func decZero() dec {
	return dec{val: big.NewInt(0), scale: 0}
}

func parseDec(s string) (dec, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return dec{}, false
	}
	neg := false
	if strings.HasPrefix(t, "+") {
		t = t[1:]
	} else if strings.HasPrefix(t, "-") {
		neg = true
		t = t[1:]
	}
	low := strings.ToLower(t)
	if strings.HasPrefix(low, "inf") || strings.HasPrefix(low, "nan") || strings.HasPrefix(low, "snan") {
		return dec{}, false
	}

	// Split optional scientific exponent.
	exp := 0
	if idx := strings.IndexAny(t, "eE"); idx >= 0 {
		expStr := t[idx+1:]
		t = t[:idx]
		eVal, ok := new(big.Int).SetString(expStr, 10)
		if !ok || !eVal.IsInt64() {
			return dec{}, false
		}
		exp = int(eVal.Int64())
	}

	var digits string
	scale := 0
	if dot := strings.IndexByte(t, '.'); dot >= 0 {
		intPart := t[:dot]
		fracPart := t[dot+1:]
		if strings.ContainsRune(fracPart, '.') {
			return dec{}, false
		}
		digits = intPart + fracPart
		scale = len(fracPart)
	} else {
		digits = t
	}
	if digits == "" {
		return dec{}, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return dec{}, false
		}
	}
	bi, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return dec{}, false
	}
	if neg && bi.Sign() != 0 {
		bi.Neg(bi)
	}
	scale -= exp
	if scale < 0 {
		pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-scale)), nil)
		bi.Mul(bi, pow)
		scale = 0
	}
	return dec{val: bi, scale: scale}, true
}

func (d dec) align(other dec) (*big.Int, *big.Int, int) {
	a := new(big.Int).Set(d.val)
	b := new(big.Int).Set(other.val)
	scale := d.scale
	if d.scale < other.scale {
		pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(other.scale-d.scale)), nil)
		a.Mul(a, pow)
		scale = other.scale
	} else if other.scale < d.scale {
		pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(d.scale-other.scale)), nil)
		b.Mul(b, pow)
	}
	return a, b, scale
}

func (d dec) add(other dec) dec {
	a, b, scale := d.align(other)
	return dec{val: a.Add(a, b), scale: scale}
}

func (d dec) sub(other dec) dec {
	a, b, scale := d.align(other)
	return dec{val: a.Sub(a, b), scale: scale}
}

func (d dec) sign() int {
	if d.val == nil {
		return 0
	}
	return d.val.Sign()
}

func (d dec) String() string {
	if d.val == nil {
		return "0"
	}
	neg := d.val.Sign() < 0
	abs := new(big.Int).Abs(d.val)
	s := abs.String()
	var sb strings.Builder
	if neg {
		sb.WriteByte('-')
	}
	if d.scale <= 0 {
		sb.WriteString(s)
		return sb.String()
	}
	if len(s) <= d.scale {
		sb.WriteString("0.")
		sb.WriteString(strings.Repeat("0", d.scale-len(s)))
		sb.WriteString(s)
	} else {
		split := len(s) - d.scale
		sb.WriteString(s[:split])
		sb.WriteByte('.')
		sb.WriteString(s[split:])
	}
	return sb.String()
}
