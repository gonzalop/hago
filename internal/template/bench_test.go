package template

import (
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

// Typical template-sensor workloads, rendered from a compiled template.
var benchTemplates = map[string]string{
	"value":     "{{ value_json.temperature | float(0) | round(1) }}",
	"condition": "{% if value_json.state == 'ON' %}on{% else %}off{% endif %}",
	"loop":      "{% set ns = namespace(total=0) %}{% for r in value_json.readings %}{% set ns.total = ns.total + r %}{% endfor %}{{ (ns.total / value_json.readings|length) | round(2) }}",
	"filters":   "{{ value_json.readings | select('gt', 10) | map('string') | join(', ') }}",
}

func BenchmarkRender(b *testing.B) {
	env := NewHAEnv()
	readings := &pyval.List{}
	for i := range 24 {
		readings.Items = append(readings.Items, int64(i))
	}
	vars := map[string]any{"value_json": pyval.DictOf("temperature", "21.456", "state", "ON", "readings", readings)}
	for name, src := range benchTemplates {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, _, err := env.RenderHA(src, vars, RenderOptions{ParseResult: true}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
