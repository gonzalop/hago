package hayaml

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math"
	"strings"

	"go.yaml.in/yaml/v4"
)

const maxDumpNodes = 200_000

// Dump renders v the way HA's annotatedyaml.dumper.dump does:
//
//	yaml.dump(data, default_flow_style=False, allow_unicode=True,
//	          sort_keys=False, Dumper=CSafeDumper).replace(": null\n", ":\n")
//
// The Go library is used purely as an emitter. Tags are left empty and the
// scalar style is chosen here with the PyYAML resolver, so go-yaml's own
// YAML 1.2 resolver never decides what gets quoted.
func Dump(v *Value) ([]byte, error) {
	n, err := toNode(v)
	if err != nil {
		return nil, err
	}
	out, err := yaml.Dump(n,
		yaml.WithIndent(2),
		yaml.WithCompactSeqIndent(),
		yaml.WithLineWidth(80),
		yaml.WithUnicode(true),
	)
	if err != nil {
		return nil, err
	}
	// HA's textual null elision, bug for bug: it also rewrites a string that
	// happens to contain ": null\n" (see the write-up).
	return bytes.ReplaceAll(out, []byte(": null\n"), []byte(":\n")), nil
}

func plain(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: s} }

func toNode(v *Value) (*yaml.Node, error) {
	budget := maxDumpNodes
	return toNodeBudget(v, &budget)
}

func toNodeBudget(v *Value, budget *int) (*yaml.Node, error) {
	*budget--
	if *budget < 0 {
		return nil, fmt.Errorf("YAML dump exceeds maximum node count (%d)", maxDumpNodes)
	}
	switch v.Kind {
	case Null:
		return plain("null"), nil
	case Bool:
		if v.B {
			return plain("true"), nil
		}
		return plain("false"), nil
	case Int, Date:
		return plain(v.pyStr()), nil
	case DateTime:
		return plain(strings.Replace(v.isoformat(), "T", " ", 1)), nil
	case Float:
		return plain(yamlFloat(v.F)), nil
	case String:
		n := plain(v.S)
		// PyYAML emits a str plain only if the plain form resolves back to
		// str and has no line break; otherwise it single-quotes it (the
		// emitter falls back to double quotes when single is impossible).
		if ResolvePlain(v.S) != tagStr || strings.ContainsAny(v.S, "\n\r\u0085\u2028\u2029") {
			n.Style = yaml.SingleQuotedStyle
		}
		return n, nil
	case Bytes:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!binary", Style: yaml.TaggedStyle | yaml.LiteralStyle,
			Value: base64.StdEncoding.EncodeToString([]byte(v.S)) + "\n"}, nil
	case Input:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!input", Style: yaml.TaggedStyle, Value: v.S}, nil
	case Seq:
		n := &yaml.Node{Kind: yaml.SequenceNode}
		if len(v.Seq) == 0 {
			n.Style = yaml.FlowStyle
		}
		for _, item := range v.Seq {
			c, err := toNodeBudget(item, budget)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, c)
		}
		return n, nil
	case Map:
		n := &yaml.Node{Kind: yaml.MappingNode}
		if len(v.Map) == 0 {
			n.Style = yaml.FlowStyle
		}
		for _, p := range v.Map {
			k, err := toNodeBudget(p.Key, budget)
			if err != nil {
				return nil, err
			}
			c, err := toNodeBudget(p.Value, budget)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, k, c)
		}
		return n, nil
	}
	return nil, fmt.Errorf("cannot dump %s", v.Kind)
}

// yamlFloat mirrors SafeRepresenter.represent_float.
func yamlFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return ".nan"
	case math.IsInf(f, 1):
		return ".inf"
	case math.IsInf(f, -1):
		return "-.inf"
	}
	s := pyFloatRepr(f)
	if !strings.Contains(s, ".") && strings.Contains(s, "e") {
		s = strings.Replace(s, "e", ".0e", 1)
	}
	return s
}
