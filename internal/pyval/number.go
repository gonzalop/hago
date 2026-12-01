package pyval

import (
	"math"
	"math/big"
	"strings"
)

// BinaryOper lets host types (datetime, timedelta, ...) take part in
// arithmetic. reflected is true when the receiver is the right operand. ok
// is false for NotImplemented.
type BinaryOper interface {
	PyBinary(op string, other any, reflected bool) (v any, ok bool, err error)
}

// maxRepeat bounds sequence repetition and integer power results so a
// template cannot exhaust memory.
const (
	maxRepeat  = 10_000_000
	maxPowBits = 1 << 20
)

func unsupported(op string, a, b any) error {
	return TypeError("unsupported operand type(s) for %s: '%s' and '%s'", op, QualName(a), QualName(b))
}

// Binary evaluates a op b for op in + - * / // % **.
func Binary(op string, a, b any) (any, error) {
	if IsNumber(a) && IsNumber(b) && op != "&" && op != "|" && op != "^" {
		return numeric(op, a, b)
	}
	switch op {
	case "+":
		switch x := a.(type) {
		case string:
			if y, ok := b.(string); ok {
				if len(x) > maxRepeat-len(y) {
					return nil, Errorf("MemoryError", "concatenated string is too long")
				}
				return x + y, nil
			}
			if _, isHost := b.(BinaryOper); !isHost {
				return nil, TypeError(`can only concatenate str (not "%s") to str`, QualName(b))
			}
		case *List:
			if y, ok := b.(*List); ok {
				if len(x.Items) > maxRepeat-len(y.Items) {
					return nil, Errorf("MemoryError", "concatenated list is too long")
				}
				return &List{Items: append(append(make([]any, 0, len(x.Items)+len(y.Items)), x.Items...), y.Items...)}, nil
			}
			return nil, TypeError(`can only concatenate list (not "%s") to list`, QualName(b))
		case Tuple:
			if y, ok := b.(Tuple); ok {
				if len(x) > maxRepeat-len(y) {
					return nil, Errorf("MemoryError", "concatenated tuple is too long")
				}
				return append(append(make(Tuple, 0, len(x)+len(y)), x...), y...), nil
			}
			return nil, TypeError(`can only concatenate tuple (not "%s") to tuple`, QualName(b))
		}
	case "*":
		if v, ok, err := repeat(a, b); ok {
			return v, err
		}
		if v, ok, err := repeat(b, a); ok {
			return v, err
		}
	case "%":
		if s, ok := a.(string); ok {
			return FormatPercent(s, b)
		}
	case "-", "|", "&", "^":
		if op != "-" {
			if v, ok := bitwise(op, a, b); ok {
				return v, nil
			}
		}
		if x, ok := a.(*Set); ok {
			if y, ok := b.(*Set); ok {
				return setOp(op, x, y), nil
			}
		}
	}
	if x, ok := a.(BinaryOper); ok {
		if v, ok, err := x.PyBinary(op, b, false); ok || err != nil {
			return v, err
		}
	}
	if y, ok := b.(BinaryOper); ok {
		if v, ok, err := y.PyBinary(op, a, true); ok || err != nil {
			return v, err
		}
	}
	if op == "*" {
		// sq_repeat: a sequence times a non-int.
		for _, p := range [][2]any{{a, b}, {b, a}} {
			switch p[0].(type) {
			case string, Bytes, *List, Tuple:
				return nil, TypeError("can't multiply sequence by non-int of type '%s'", QualName(p[1]))
			}
		}
	}
	return nil, unsupported(op, a, b)
}

func setOp(op string, x, y *Set) *Set {
	out, _ := NewSet()
	switch op {
	case "-":
		for _, item := range x.Items() {
			if !y.Has(item) {
				_ = out.Add(item)
			}
		}
	case "&":
		for _, item := range x.Items() {
			if y.Has(item) {
				_ = out.Add(item)
			}
		}
	case "|":
		for _, item := range x.Items() {
			_ = out.Add(item)
		}
		for _, item := range y.Items() {
			_ = out.Add(item)
		}
	case "^":
		for _, item := range x.Items() {
			if !y.Has(item) {
				_ = out.Add(item)
			}
		}
		for _, item := range y.Items() {
			if !x.Has(item) {
				_ = out.Add(item)
			}
		}
	}
	return out
}

func repeat(seq, count any) (v any, ok bool, err error) {
	n64, isInt := asInt64(count)
	if !isInt {
		return nil, false, nil
	}
	if n64 < 0 {
		n64 = 0
	}
	switch s := seq.(type) {
	case string:
		if len(s) == 0 || n64 == 0 {
			return "", true, nil
		}
		if n64 > int64(maxRepeat/len(s)) {
			return nil, true, Errorf("MemoryError", "repeated string is too long")
		}
		return strings.Repeat(s, int(n64)), true, nil
	case *List:
		if len(s.Items) == 0 || n64 == 0 {
			return &List{}, true, nil
		}
		if n64 > int64(maxRepeat/len(s.Items)) {
			return nil, true, Errorf("MemoryError", "repeated list is too long")
		}
		n := int(n64)
		out := make([]any, 0, n*len(s.Items))
		for range n {
			out = append(out, s.Items...)
		}
		return &List{Items: out}, true, nil
	case Tuple:
		if len(s) == 0 || n64 == 0 {
			return Tuple{}, true, nil
		}
		if n64 > int64(maxRepeat/len(s)) {
			return nil, true, Errorf("MemoryError", "repeated tuple is too long")
		}
		n := int(n64)
		out := make(Tuple, 0, n*len(s))
		for range n {
			out = append(out, s...)
		}
		return out, true, nil
	}
	return nil, false, nil
}

func zeroDivision() error { return Errorf("ZeroDivisionError", "division by zero") }

func numeric(op string, a, b any) (any, error) {
	_, aFloat := a.(float64)
	_, bFloat := b.(float64)
	if aFloat || bFloat || op == "/" {
		x, _ := AsFloat(a)
		y, _ := AsFloat(b)
		if op == "/" && !aFloat && !bFloat {
			return intTrueDiv(a, b)
		}
		return floatOp(op, x, y)
	}
	x, xSmall := asInt64(a)
	y, ySmall := asInt64(b)
	if xSmall && ySmall {
		if v, ok, err := smallIntOp(op, x, y); ok || err != nil {
			return v, err
		}
	}
	bx, _ := asBig(a)
	by, _ := asBig(b)
	return bigOp(op, bx, by)
}

func intTrueDiv(a, b any) (any, error) {
	x, _ := asBig(a)
	y, _ := asBig(b)
	if y.Sign() == 0 {
		return nil, zeroDivision()
	}
	if x.IsInt64() && y.IsInt64() {
		xi, yi := x.Int64(), y.Int64()
		if xi > -(1<<53) && xi < 1<<53 && yi > -(1<<53) && yi < 1<<53 {
			return float64(xi) / float64(yi), nil
		}
	}
	f, _ := new(big.Rat).SetFrac(x, y).Float64()
	if math.IsInf(f, 0) {
		return nil, Errorf("OverflowError", "integer division result too large for a float")
	}
	return f, nil
}

func floatOp(op string, x, y float64) (any, error) {
	switch op {
	case "+":
		return x + y, nil
	case "-":
		return x - y, nil
	case "*":
		return x * y, nil
	case "/":
		if y == 0 {
			return nil, zeroDivision()
		}
		return x / y, nil
	case "//":
		if y == 0 {
			return nil, zeroDivision()
		}
		return math.Floor(x / y), nil
	case "%":
		if y == 0 {
			return nil, zeroDivision()
		}
		m := math.Mod(x, y)
		if m != 0 && (m < 0) != (y < 0) {
			m += y
		}
		return m, nil
	case "**":
		if x == 0 && y < 0 {
			return nil, Errorf("ZeroDivisionError", "zero to a negative power")
		}
		if x < 0 && y != math.Trunc(y) {
			return nil, TypeError("complex numbers are not supported")
		}
		r := math.Pow(x, y)
		if math.IsInf(r, 0) && !math.IsInf(x, 0) && !math.IsInf(y, 0) {
			return nil, Errorf("OverflowError", "(34, 'Numerical result out of range')")
		}
		return r, nil
	}
	return nil, unsupported(op, x, y)
}

// smallIntOp computes on int64 operands; ok is false on overflow or when
// the operation needs the big path.
func smallIntOp(op string, x, y int64) (v any, ok bool, err error) {
	switch op {
	case "+":
		s := x + y
		if (s > x) == (y > 0) {
			return s, true, nil
		}
	case "-":
		d := x - y
		if (d < x) == (y > 0) {
			return d, true, nil
		}
	case "*":
		if x == 0 || y == 0 {
			return int64(0), true, nil
		}
		p := x * y
		if p/y == x && !(x == -1 && y == math.MinInt64) && !(y == -1 && x == math.MinInt64) {
			return p, true, nil
		}
	case "//", "%":
		if y == 0 {
			return nil, false, zeroDivision()
		}
		if x == math.MinInt64 && y == -1 {
			return nil, false, nil
		}
		q, r := x/y, x%y
		if r != 0 && (r < 0) != (y < 0) {
			q--
			r += y
		}
		if op == "//" {
			return q, true, nil
		}
		return r, true, nil
	}
	return nil, false, nil
}

func bigOp(op string, x, y *big.Int) (any, error) {
	z := new(big.Int)
	switch op {
	case "+":
		return normInt(z.Add(x, y)), nil
	case "-":
		return normInt(z.Sub(x, y)), nil
	case "*":
		return normInt(z.Mul(x, y)), nil
	case "//", "%":
		if y.Sign() == 0 {
			return nil, zeroDivision()
		}
		m := new(big.Int)
		z.DivMod(x, y, m) // Euclidean: m >= 0
		if m.Sign() != 0 && y.Sign() < 0 {
			z.Sub(z, big.NewInt(1))
			m.Add(m, y)
		}
		if op == "//" {
			return normInt(z), nil
		}
		return normInt(m), nil
	case "**":
		if y.Sign() < 0 {
			xf, _ := AsFloat(x)
			yf, _ := AsFloat(y)
			return floatOp("**", xf, yf)
		}
		if y.Sign() == 0 {
			return int64(1), nil
		}
		if x.Sign() == 0 {
			return int64(0), nil
		}
		if x.BitLen() == 1 {
			if x.Sign() > 0 || y.Bit(0) == 0 {
				return int64(1), nil
			}
			return int64(-1), nil
		}
		bits := int64(x.BitLen())
		if !y.IsInt64() || y.Int64() > maxPowBits/bits {
			return nil, Errorf("OverflowError", "integer power result too large")
		}
		return normInt(z.Exp(x, y, nil)), nil
	}
	return nil, unsupported(op, x, y)
}

// Neg returns -v.
func Neg(v any) (any, error) {
	switch v := v.(type) {
	case bool, int64, *big.Int:
		b, _ := asBig(v)
		return normInt(new(big.Int).Neg(b)), nil
	case float64:
		return -v, nil
	case BinaryOper:
		if r, ok, err := v.PyBinary("neg", nil, false); ok || err != nil {
			return r, err
		}
	}
	return nil, TypeError("bad operand type for unary -: '%s'", QualName(v))
}

// Pos returns +v.
func Pos(v any) (any, error) {
	switch v := v.(type) {
	case bool:
		i, _ := asInt64(v)
		return i, nil
	case int64, *big.Int, float64:
		return v, nil
	}
	return nil, TypeError("bad operand type for unary +: '%s'", QualName(v))
}

// bitwise implements & | ^ on ints and bools; bools combine to bools.
func bitwise(op string, a, b any) (any, bool) {
	ab, aBool := a.(bool)
	bb, bBool := b.(bool)
	if aBool && bBool {
		switch op {
		case "&":
			return ab && bb, true
		case "|":
			return ab || bb, true
		}
		return ab != bb, true
	}
	x, ok1 := asBig(a)
	y, ok2 := asBig(b)
	if !ok1 || !ok2 {
		return nil, false
	}
	z := new(big.Int)
	switch op {
	case "&":
		z.And(x, y)
	case "|":
		z.Or(x, y)
	default:
		z.Xor(x, y)
	}
	return normInt(z), true
}

// PyFloat implements float(v).
func PyFloat(v any) (float64, error) {
	switch x := v.(type) {
	case string:
		return ParseFloat(x)
	case Bytes:
		return ParseFloat(string(x))
	case *big.Int:
		f, _ := new(big.Float).SetInt(x).Float64()
		if math.IsInf(f, 0) {
			return 0, Errorf("OverflowError", "int too large to convert to float")
		}
		return f, nil
	}
	if f, ok := AsFloat(v); ok {
		return f, nil
	}
	if fl, ok := v.(interface{ PyFloat() (float64, error) }); ok {
		return fl.PyFloat()
	}
	return 0, TypeError("float() argument must be a string or a real number, not '%s'", QualName(v))
}

// Fsum implements math.fsum: an exactly rounded sum (Shewchuk's algorithm,
// as CPython does).
func Fsum(xs []float64) (float64, error) {
	var partials []float64
	specialSum, infSum := 0.0, 0.0
	for _, x := range xs {
		if math.IsInf(x, 0) || math.IsNaN(x) {
			if math.IsInf(x, 0) {
				infSum += x
			}
			specialSum += x
			continue
		}
		i := 0
		for _, y := range partials {
			if math.Abs(x) < math.Abs(y) {
				x, y = y, x
			}
			hi := x + y
			lo := y - (hi - x)
			if lo != 0 {
				partials[i] = lo
				i++
			}
			x = hi
		}
		if math.IsInf(x, 0) {
			return 0, Errorf("OverflowError", "intermediate overflow in fsum")
		}
		partials = append(partials[:i], x)
	}
	if specialSum != 0 || math.IsNaN(specialSum) {
		if math.IsNaN(infSum) {
			return 0, ValueError("-inf + inf in fsum")
		}
		return specialSum, nil
	}
	n := len(partials)
	if n == 0 {
		return 0, nil
	}
	hi := partials[n-1]
	n--
	lo := 0.0
	for n > 0 {
		x := hi
		y := partials[n-1]
		n--
		hi = x + y
		yr := hi - x
		lo = y - yr
		if lo != 0 {
			break
		}
	}
	if n > 0 && ((lo < 0 && partials[n-1] < 0) || (lo > 0 && partials[n-1] > 0)) {
		y := lo * 2
		x := hi + y
		yr := x - hi
		if y == yr {
			hi = x
		}
	}
	return hi, nil
}
