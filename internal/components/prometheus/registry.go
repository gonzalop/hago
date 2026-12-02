package prometheus

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

type metricKind int

const (
	kindGauge metricKind = iota
	kindCounter
)

type labelPair struct {
	name  string
	value string
}

type sampleEntry struct {
	key    string // null-separated label values
	values []string
	val    float64
}

type metricFamily struct {
	// fullName is the sanitized metric name (without _total for counters).
	fullName   string
	kind       metricKind
	help       string
	labelNames []string
	labelOrder []int // indices into labelNames sorted alphabetically
	// samples keeps insertion order like Python dicts in prometheus_client.
	samples []sampleEntry
	index   map[string]int
}

type metricStore struct {
	families map[string]*metricFamily // keyed by sanitized fullName
	order    []string                 // fullNames in creation order
}

func newMetricStore() *metricStore {
	return &metricStore{
		families: make(map[string]*metricFamily),
	}
}

func labelValuesKey(vals []string) string {
	return strings.Join(vals, "\x00")
}

func (s *metricStore) ensureFamily(fullName string, kind metricKind, help string, labelNames []string) *metricFamily {
	if f, ok := s.families[fullName]; ok {
		return f
	}
	ln := make([]string, len(labelNames))
	copy(ln, labelNames)
	order := make([]int, len(ln))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		return ln[order[i]] < ln[order[j]]
	})
	f := &metricFamily{
		fullName:   fullName,
		kind:       kind,
		help:       help,
		labelNames: ln,
		labelOrder: order,
		index:      make(map[string]int),
	}
	s.families[fullName] = f
	s.order = append(s.order, fullName)
	return f
}

func (f *metricFamily) set(vals []string, v float64) {
	key := labelValuesKey(vals)
	if idx, ok := f.index[key]; ok {
		f.samples[idx].val = v
		return
	}
	cp := make([]string, len(vals))
	copy(cp, vals)
	f.index[key] = len(f.samples)
	f.samples = append(f.samples, sampleEntry{key: key, values: cp, val: v})
}

func (f *metricFamily) inc(vals []string) {
	key := labelValuesKey(vals)
	if idx, ok := f.index[key]; ok {
		f.samples[idx].val++
		return
	}
	cp := make([]string, len(vals))
	copy(cp, vals)
	f.index[key] = len(f.samples)
	f.samples = append(f.samples, sampleEntry{key: key, values: cp, val: 1})
}

func (f *metricFamily) remove(vals []string) {
	key := labelValuesKey(vals)
	idx, ok := f.index[key]
	if !ok {
		return
	}
	delete(f.index, key)
	// Preserve relative order of remaining samples.
	f.samples = append(f.samples[:idx], f.samples[idx+1:]...)
	for i := idx; i < len(f.samples); i++ {
		f.index[f.samples[i].key] = i
	}
}

// WriteExposition writes all metrics in Prometheus text exposition format 0.0.4,
// matching prometheus_client.generate_latest.
func (s *metricStore) WriteExposition(buf *bytes.Buffer) {
	for _, fullName := range s.order {
		f := s.families[fullName]
		exposedName := f.fullName
		typeStr := "gauge"
		if f.kind == kindCounter {
			if !strings.HasSuffix(exposedName, "_total") {
				exposedName += "_total"
			}
			typeStr = "counter"
		}
		buf.WriteString("# HELP ")
		buf.WriteString(exposedName)
		buf.WriteByte(' ')
		writeEscapedHelp(buf, f.help)
		buf.WriteByte('\n')
		buf.WriteString("# TYPE ")
		buf.WriteString(exposedName)
		buf.WriteByte(' ')
		buf.WriteString(typeStr)
		buf.WriteByte('\n')

		for _, sample := range f.samples {
			buf.WriteString(exposedName)
			if len(f.labelNames) > 0 {
				buf.WriteByte('{')
				for pos, idx := range f.labelOrder {
					if pos > 0 {
						buf.WriteByte(',')
					}
					buf.WriteString(f.labelNames[idx])
					buf.WriteString(`="`)
					writeEscapedLabelValue(buf, sample.values[idx])
					buf.WriteByte('"')
				}
				buf.WriteByte('}')
			}
			buf.WriteByte(' ')
			buf.WriteString(formatFloat(sample.val))
			buf.WriteByte('\n')
		}
	}
}

func writeEscapedHelp(buf *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			buf.WriteString(`\\`)
		case '\n':
			buf.WriteString(`\n`)
		default:
			buf.WriteByte(s[i])
		}
	}
}

func writeEscapedLabelValue(buf *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			buf.WriteString(`\\`)
		case '"':
			buf.WriteString(`\"`)
		case '\n':
			buf.WriteString(`\n`)
		default:
			buf.WriteByte(s[i])
		}
	}
}

// formatFloat formats a float64 like prometheus_client.utils.floatToGoString.
func formatFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// sanitizeMetricName mirrors PrometheusMetrics._sanitize_metric_name.
func sanitizeMetricName(metric string) string {
	metric = strings.ReplaceAll(metric, "\u03bc", "\u00b5")
	var b strings.Builder
	b.Grow(len(metric))
	for _, r := range metric {
		if isAllowedMetricChar(r) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "u0x%x", r)
		}
	}
	return b.String()
}

func isAllowedMetricChar(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '_' || r == ':'
}
