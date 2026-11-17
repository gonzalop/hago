package color

import (
	"math"
	"math/big"
)

// CPython calls the C library's pow() and log(); glibc's are correctly
// rounded in practice while Go's math.Pow and math.Log may be 1 ulp off.
// pow and log therefore evaluate in 160-bit precision and round once.

const prec = 160

var ln2 = func() *big.Float {
	third := new(big.Float).SetPrec(prec).Quo(newF(1), newF(3))
	return atanh2(third)
}()

func newF(x float64) *big.Float { return new(big.Float).SetPrec(prec).SetFloat64(x) }

// atanh2 returns 2*atanh(z) for small |z| by its series.
func atanh2(z *big.Float) *big.Float {
	z2 := new(big.Float).SetPrec(prec).Mul(z, z)
	term := new(big.Float).SetPrec(prec).Set(z)
	sum := new(big.Float).SetPrec(prec).Set(z)
	t := new(big.Float).SetPrec(prec)
	for k := int64(3); ; k += 2 {
		term.Mul(term, z2)
		t.Quo(term, new(big.Float).SetPrec(prec).SetInt64(k))
		if t.Sign() == 0 || t.MantExp(nil)-sum.MantExp(nil) < -prec-8 {
			break
		}
		sum.Add(sum, t)
	}
	return sum.Mul(sum, newF(2))
}

// bigLog is ln(x) for x > 0.
func bigLog(x float64) *big.Float {
	m, e := math.Frexp(x) // x = m * 2**e, m in [0.5, 1)
	bm := newF(m)
	z := new(big.Float).SetPrec(prec).Quo(
		new(big.Float).SetPrec(prec).Sub(bm, newF(1)),
		new(big.Float).SetPrec(prec).Add(bm, newF(1)),
	)
	r := atanh2(z)
	return r.Add(r, new(big.Float).SetPrec(prec).Mul(ln2, new(big.Float).SetPrec(prec).SetInt64(int64(e))))
}

// bigExp is e**v.
func bigExp(v *big.Float) *big.Float {
	q, _ := new(big.Float).SetPrec(prec).Quo(v, ln2).Float64()
	k := math.Round(q)
	r := new(big.Float).SetPrec(prec).Sub(v, new(big.Float).SetPrec(prec).Mul(ln2, newF(k)))
	const halvings = 12
	r.SetMantExp(r, -halvings)
	sum := newF(1)
	term := newF(1)
	for n := int64(1); ; n++ {
		term.Mul(term, r)
		term.Quo(term, new(big.Float).SetPrec(prec).SetInt64(n))
		if term.Sign() == 0 || term.MantExp(nil) < -prec-8 {
			break
		}
		sum.Add(sum, term)
	}
	for range halvings {
		sum.Mul(sum, sum)
	}
	return sum.SetMantExp(sum, int(k))
}

func pow(x, y float64) float64 {
	if x <= 0 || math.IsInf(x, 0) || math.IsNaN(x) || math.IsInf(y, 0) || math.IsNaN(y) || y == 0 {
		return math.Pow(x, y)
	}
	v := bigLog(x)
	v.Mul(v, newF(y))
	f, _ := bigExp(v).Float64()
	return f
}

func log(x float64) float64 {
	if x <= 0 || math.IsInf(x, 0) || math.IsNaN(x) {
		return math.Log(x)
	}
	f, _ := bigLog(x).Float64()
	return f
}

// powInt is Python's float ** int for small exponents: the exact power
// rounded once, OverflowError when it does not fit a float.
func powInt(x float64, n int) (float64, error) {
	b := new(big.Float).SetPrec(256).SetFloat64(x)
	r := new(big.Float).SetPrec(256).SetFloat64(1)
	for range n {
		r.Mul(r, b)
	}
	f, _ := r.Float64()
	if math.IsInf(f, 0) {
		return 0, &Error{Kind: "OverflowError", Msg: "(34, 'Numerical result out of range')"}
	}
	return f, nil
}
