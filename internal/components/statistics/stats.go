// Package statistics implements Home Assistant's statistics sensor platform
// (homeassistant/components/statistics): rolling statistical characteristics
// over numeric sensor and binary_sensor state histories.
//
// shortcut: UI config entry helper flow (config_flow.py) is not implemented;
// YAML sensor platform (`sensor: - platform: statistics`) and
// `statistics.reload` are supported.
package statistics

import (
	"math"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// Domain is the statistics integration domain.
const Domain = "statistics"

// State characteristic constants matching homeassistant/components/statistics/sensor.py.
const (
	StatAverageLinear             = "average_linear"
	StatAverageStep               = "average_step"
	StatAverageTimeless           = "average_timeless"
	StatChange                    = "change"
	StatChangeSample              = "change_sample"
	StatChangeSecond              = "change_second"
	StatCount                     = "count"
	StatCountBinaryOn             = "count_on"
	StatCountBinaryOff            = "count_off"
	StatDatetimeNewest            = "datetime_newest"
	StatDatetimeOldest            = "datetime_oldest"
	StatDatetimeValueMax          = "datetime_value_max"
	StatDatetimeValueMin          = "datetime_value_min"
	StatDistance95P               = "distance_95_percent_of_values"
	StatDistance99P               = "distance_99_percent_of_values"
	StatDistanceAbsolute          = "distance_absolute"
	StatMean                      = "mean"
	StatMeanCircular              = "mean_circular"
	StatMedian                    = "median"
	StatNoisiness                 = "noisiness"
	StatPercentile                = "percentile"
	StatStandardDeviation         = "standard_deviation"
	StatSum                       = "sum"
	StatSumDifferences            = "sum_differences"
	StatSumDifferencesNonnegative = "sum_differences_nonnegative"
	StatTotal                     = "total"
	StatValueMax                  = "value_max"
	StatValueMin                  = "value_min"
	StatVariance                  = "variance"
)

type sample struct {
	num     float64
	bin     bool
	ageSecs float64 // unix timestamp in seconds (fractional)
}

type statFunc func(samples []sample, percentile int) any

var numericSupport = map[string]statFunc{
	StatAverageLinear:             statAverageLinear,
	StatAverageStep:               statAverageStep,
	StatAverageTimeless:           statMean,
	StatChange:                    statChange,
	StatChangeSample:              statChangeSample,
	StatChangeSecond:              statChangeSecond,
	StatCount:                     statCount,
	StatDatetimeNewest:            statDatetimeNewest,
	StatDatetimeOldest:            statDatetimeOldest,
	StatDatetimeValueMax:          statDatetimeValueMax,
	StatDatetimeValueMin:          statDatetimeValueMin,
	StatDistance95P:               statDistance95P,
	StatDistance99P:               statDistance99P,
	StatDistanceAbsolute:          statDistanceAbsolute,
	StatMean:                      statMean,
	StatMeanCircular:              statMeanCircular,
	StatMedian:                    statMedian,
	StatNoisiness:                 statNoisiness,
	StatPercentile:                statPercentile,
	StatStandardDeviation:         statStandardDeviation,
	StatSum:                       statSum,
	StatSumDifferences:            statSumDifferences,
	StatSumDifferencesNonnegative: statSumDifferencesNonnegative,
	StatTotal:                     statSum,
	StatValueMax:                  statValueMax,
	StatValueMin:                  statValueMin,
	StatVariance:                  statVariance,
}

var binarySupport = map[string]statFunc{
	StatAverageStep:     statBinaryAverageStep,
	StatAverageTimeless: statBinaryMean,
	StatCount:           statCount,
	StatCountBinaryOn:   statBinaryCountOn,
	StatCountBinaryOff:  statBinaryCountOff,
	StatDatetimeNewest:  statDatetimeNewest,
	StatDatetimeOldest:  statDatetimeOldest,
	StatMean:            statBinaryMean,
}

var statsNotANumber = map[string]bool{
	StatDatetimeNewest:   true,
	StatDatetimeOldest:   true,
	StatDatetimeValueMax: true,
	StatDatetimeValueMin: true,
}

var statsDatetime = statsNotANumber

var statsNumericRetainUnit = map[string]bool{
	StatAverageLinear:             true,
	StatAverageStep:               true,
	StatAverageTimeless:           true,
	StatChange:                    true,
	StatDistance95P:               true,
	StatDistance99P:               true,
	StatDistanceAbsolute:          true,
	StatMean:                      true,
	StatMeanCircular:              true,
	StatMedian:                    true,
	StatNoisiness:                 true,
	StatPercentile:                true,
	StatStandardDeviation:         true,
	StatSum:                       true,
	StatSumDifferences:            true,
	StatSumDifferencesNonnegative: true,
	StatTotal:                     true,
	StatValueMax:                  true,
	StatValueMin:                  true,
}

var statsBinaryPercentage = map[string]bool{
	StatAverageStep:     true,
	StatAverageTimeless: true,
	StatMean:            true,
}

func utcFromSeconds(sec float64) pyval.DateTime {
	ns := int64(math.Round(sec * 1e9))
	return pyval.NewDateTime(time.Unix(0, ns).UTC(), pyval.UTC)
}

func statAverageLinear(s []sample, p int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return s[0].num
	}
	var area float64
	for i := 1; i < len(s); i++ {
		area += 0.5 * (s[i].num + s[i-1].num) * (s[i].ageSecs - s[i-1].ageSecs)
	}
	span := s[len(s)-1].ageSecs - s[0].ageSecs
	if span == 0 {
		return statMean(s, p)
	}
	return area / span
}

func statAverageStep(s []sample, p int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return s[0].num
	}
	var area float64
	for i := 1; i < len(s); i++ {
		area += s[i-1].num * (s[i].ageSecs - s[i-1].ageSecs)
	}
	span := s[len(s)-1].ageSecs - s[0].ageSecs
	if span == 0 {
		return statMean(s, p)
	}
	return area / span
}

func statChange(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	return s[len(s)-1].num - s[0].num
}

func statChangeSample(s []sample, _ int) any {
	if len(s) < 2 {
		return nil
	}
	return (s[len(s)-1].num - s[0].num) / float64(len(s)-1)
}

func statChangeSecond(s []sample, _ int) any {
	if len(s) < 2 {
		return nil
	}
	span := s[len(s)-1].ageSecs - s[0].ageSecs
	if span <= 0 {
		return nil
	}
	return (s[len(s)-1].num - s[0].num) / span
}

func statCount(s []sample, _ int) any {
	return int64(len(s))
}

func statDatetimeNewest(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	return utcFromSeconds(s[len(s)-1].ageSecs)
}

func statDatetimeOldest(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	return utcFromSeconds(s[0].ageSecs)
}

func statDatetimeValueMax(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	bestIdx := 0
	for i := 1; i < len(s); i++ {
		if s[i].num > s[bestIdx].num {
			bestIdx = i
		}
	}
	return utcFromSeconds(s[bestIdx].ageSecs)
}

func statDatetimeValueMin(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	bestIdx := 0
	for i := 1; i < len(s); i++ {
		if s[i].num < s[bestIdx].num {
			bestIdx = i
		}
	}
	return utcFromSeconds(s[bestIdx].ageSecs)
}

func statDistance95P(s []sample, p int) any {
	if len(s) == 0 {
		return nil
	}
	return 2 * 1.96 * statStandardDeviation(s, p).(float64)
}

func statDistance99P(s []sample, p int) any {
	if len(s) == 0 {
		return nil
	}
	return 2 * 2.58 * statStandardDeviation(s, p).(float64)
}

func statDistanceAbsolute(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	mn, mx := s[0].num, s[0].num
	for _, x := range s[1:] {
		if x.num < mn {
			mn = x.num
		}
		if x.num > mx {
			mx = x.num
		}
	}
	return mx - mn
}

func statMean(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	var sum float64
	for _, x := range s {
		sum += x.num
	}
	return sum / float64(len(s))
}

func statMeanCircular(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	var sinSum, cosSum float64
	for _, x := range s {
		rad := x.num * math.Pi / 180.0
		sinSum += math.Sin(rad)
		cosSum += math.Cos(rad)
	}
	deg := math.Atan2(sinSum, cosSum) * 180.0 / math.Pi
	return math.Mod(deg+360.0, 360.0)
}

func statMedian(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	vals := make([]float64, len(s))
	for i, x := range s {
		vals[i] = x.num
	}
	slices.Sort(vals)
	n := len(vals)
	if n%2 == 1 {
		return vals[n/2]
	}
	return 0.5 * (vals[n/2-1] + vals[n/2])
}

func statNoisiness(s []sample, p int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return 0.0
	}
	return statSumDifferences(s, p).(float64) / float64(len(s)-1)
}

// statPercentile matches Python's statistics.quantiles(data, n=100, method="exclusive")[percentile-1].
func statPercentile(s []sample, percentile int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return s[0].num
	}
	vals := make([]float64, len(s))
	for i, x := range s {
		vals[i] = x.num
	}
	slices.Sort(vals)
	ld := len(vals)
	m := ld + 1
	idx := percentile * m
	j := idx / 100
	if j < 1 {
		j = 1
	} else if j > ld-1 {
		j = ld - 1
	}
	delta := idx - j*100
	return (vals[j-1]*float64(100-delta) + vals[j]*float64(delta)) / 100.0
}

func statVariance(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return 0.0
	}
	var sum float64
	for _, x := range s {
		sum += x.num
	}
	mean := sum / float64(len(s))
	var sq float64
	for _, x := range s {
		d := x.num - mean
		sq += d * d
	}
	return sq / float64(len(s)-1)
}

func statStandardDeviation(s []sample, p int) any {
	v := statVariance(s, p)
	if v == nil {
		return nil
	}
	return math.Sqrt(v.(float64))
}

func statSum(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	var sum float64
	for _, x := range s {
		sum += x.num
	}
	return sum
}

func statSumDifferences(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return 0.0
	}
	var sum float64
	for i := 1; i < len(s); i++ {
		sum += math.Abs(s[i].num - s[i-1].num)
	}
	return sum
}

func statSumDifferencesNonnegative(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		return 0.0
	}
	var sum float64
	for i := 1; i < len(s); i++ {
		if s[i].num >= s[i-1].num {
			sum += s[i].num - s[i-1].num
		} else {
			sum += s[i].num
		}
	}
	return sum
}

func statValueMax(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	mx := s[0].num
	for _, x := range s[1:] {
		if x.num > mx {
			mx = x.num
		}
	}
	return mx
}

func statValueMin(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	mn := s[0].num
	for _, x := range s[1:] {
		if x.num < mn {
			mn = x.num
		}
	}
	return mn
}

func statBinaryAverageStep(s []sample, p int) any {
	if len(s) == 0 {
		return nil
	}
	if len(s) == 1 {
		if s[0].bin {
			return 100.0
		}
		return 0.0
	}
	var onSecs float64
	for i := 1; i < len(s); i++ {
		if s[i-1].bin {
			onSecs += s[i].ageSecs - s[i-1].ageSecs
		}
	}
	span := s[len(s)-1].ageSecs - s[0].ageSecs
	if span == 0 {
		return statBinaryMean(s, p)
	}
	return 100.0 / span * onSecs
}

func statBinaryCountOn(s []sample, _ int) any {
	var n int64
	for _, x := range s {
		if x.bin {
			n++
		}
	}
	return n
}

func statBinaryCountOff(s []sample, _ int) any {
	var n int64
	for _, x := range s {
		if !x.bin {
			n++
		}
	}
	return n
}

func statBinaryMean(s []sample, _ int) any {
	if len(s) == 0 {
		return nil
	}
	var on int
	for _, x := range s {
		if x.bin {
			on++
		}
	}
	return 100.0 / float64(len(s)) * float64(on)
}
