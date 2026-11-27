package group

import (
	"math"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// findAttrs is find_state_attributes: the states' non-None values of key.
func findAttrs(states []*core.State, key string) []any {
	var out []any
	for _, st := range states {
		if v, _ := st.Attributes.GetStr(key); v != nil {
			out = append(out, v)
		}
	}
	return out
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case int:
		return float64(x), true
	}
	return 0, false
}

func seq(v any) []any {
	switch x := v.(type) {
	case *pyval.List:
		return x.Items
	case pyval.Tuple:
		return x
	}
	return nil
}

// reduceAttr is reduce_attribute: def without values, the value itself
// when there is one, else reduce of them.
func reduceAttr(states []*core.State, key string, def any, reduce func([]any) any) any {
	attrs := findAttrs(states, key)
	switch len(attrs) {
	case 0:
		return def
	case 1:
		return attrs[0]
	}
	return reduce(attrs)
}

// meanInt is mean_int: int(sum / len).
func meanInt(vs []any) any {
	return int64(pySum(floats(vs, id)) / float64(len(vs)))
}

// meanTuple is mean_tuple: the column means (zip stops at the shortest).
func meanTuple(vs []any) any {
	n := -1
	for _, v := range vs {
		if l := len(seq(v)); n < 0 || l < n {
			n = l
		}
	}
	out := make(pyval.Tuple, n)
	for i := range n {
		out[i] = pySum(floats(vs, func(v any) any { return seq(v)[i] })) / float64(len(vs))
	}
	return out
}

// CPython's math.radians and math.degrees factors, computed in float64.
var (
	pi       = math.Pi
	degToRad = pi / 180
	radToDeg = 180 / pi
)

// pySum is Python's sum() of numbers: Neumaier's compensated sum, as
// CPython 3.12+ sums floats.
func pySum(vs []float64) float64 {
	var sum, c float64
	for _, x := range vs {
		t := sum + x
		if math.Abs(sum) >= math.Abs(x) {
			c += (sum - t) + x
		} else {
			c += (x - t) + sum
		}
		sum = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		sum += c
	}
	return sum
}

func floats(vs []any, f func(any) any) []float64 {
	out := make([]float64, len(vs))
	for i, v := range vs {
		out[i], _ = toFloat(f(v))
	}
	return out
}

func id(v any) any { return v }

// meanCircle is mean_circle: the circular mean of the hues and the mean
// saturation of hs pairs.
func meanCircle(vs []any) any {
	hues := floats(vs, func(v any) any { return seq(v)[0] })
	xs, ys := make([]float64, len(hues)), make([]float64, len(hues))
	for i, h := range hues {
		xs[i], ys[i] = math.Cos(h*degToRad), math.Sin(h*degToRad)
	}
	sat := pySum(floats(vs, func(v any) any { return seq(v)[1] }))
	angle := math.Mod(math.Atan2(pySum(ys), pySum(xs))*radToDeg, 360)
	if angle < 0 {
		angle += 360
	} else if angle == 0 {
		angle = 0 // Python's -0.0 % 360 is 0.0
	}
	return pyval.Tuple{angle, sat / float64(len(vs))}
}

func reduceMin(vs []any) any { return pick(vs, func(a, b float64) bool { return a < b }) }
func reduceMax(vs []any) any { return pick(vs, func(a, b float64) bool { return a > b }) }

// pick is min/max: the first value no other beats.
func pick(vs []any, better func(a, b float64) bool) any {
	best := vs[0]
	bf, _ := toFloat(best)
	for _, v := range vs[1:] {
		if f, _ := toFloat(v); better(f, bf) {
			best, bf = v, f
		}
	}
	return best
}

// counter is collections.Counter of strings, in insertion order.
type counter struct {
	keys   []string
	counts map[string]int
}

func newCounter(vs []any) *counter {
	c := &counter{counts: map[string]int{}}
	for _, v := range vs {
		s, ok := v.(string)
		if !ok {
			continue
		}
		if _, seen := c.counts[s]; !seen {
			c.keys = append(c.keys, s)
		}
		c.counts[s]++
	}
	return c
}

func (c *counter) has(k string) bool { _, ok := c.counts[k]; return ok }

func (c *counter) pop(k string) {
	if !c.has(k) {
		return
	}
	delete(c.counts, k)
	for i, x := range c.keys {
		if x == k {
			c.keys = append(c.keys[:i:i], c.keys[i+1:]...)
			break
		}
	}
}

// mostCommon is most_common(1)[0][0]: the first key with the top count.
func (c *counter) mostCommon() (string, bool) {
	if len(c.keys) == 0 {
		return "", false
	}
	best := c.keys[0]
	for _, k := range c.keys[1:] {
		if c.counts[k] > c.counts[best] {
			best = k
		}
	}
	return best, true
}

// attributeEqual is group/util.py's attribute_equal: true if all non-nil
// values of key across states are equal (and true when none are found).
func attributeEqual(states []*core.State, key string) bool {
	attrs := findAttrs(states, key)
	if len(attrs) <= 1 {
		return true
	}
	first := attrs[0]
	for _, v := range attrs[1:] {
		if !pyval.Equal(first, v) {
			return false
		}
	}
	return true
}

// mostFrequentAttr is group/util.py's most_frequent_attribute: the value of
// key occurring most often across states, or nil when none are found.
func mostFrequentAttr(states []*core.State, key string) any {
	attrs := findAttrs(states, key)
	if len(attrs) == 0 {
		return nil
	}
	var uniq []any
	var counts []int
	for _, v := range attrs {
		found := false
		for i, u := range uniq {
			if pyval.Equal(u, v) {
				counts[i]++
				found = true
				break
			}
		}
		if !found {
			uniq = append(uniq, v)
			counts = append(counts, 1)
		}
	}
	bestIdx := 0
	for i := 1; i < len(uniq); i++ {
		if counts[i] > counts[bestIdx] {
			bestIdx = i
		}
	}
	return uniq[bestIdx]
}
