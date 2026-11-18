package metadata

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/gonzalop/hago/internal/pyval"
)

// YAML returns an embedded YAML file (services.yaml, triggers.yaml, ...)
// as Python values, the way HA's loader reads it. These files are plain
// data: mappings, sequences and scalars, no custom tags.
func YAML(domain, name string) (any, bool, error) {
	b, ok := File(domain, name)
	if !ok {
		return nil, false, nil
	}
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		return nil, true, err
	}
	if n.Kind == 0 {
		return nil, true, nil // empty file
	}
	v, err := fromNode(&n)
	return v, true, err
}

func fromNode(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		return fromNode(n.Content[0])
	case yaml.AliasNode:
		return fromNode(n.Alias)
	case yaml.SequenceNode:
		l := pyval.NewList()
		for _, c := range n.Content {
			v, err := fromNode(c)
			if err != nil {
				return nil, err
			}
			l.Items = append(l.Items, v)
		}
		return l, nil
	case yaml.MappingNode:
		d := pyval.NewDict()
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := fromNode(n.Content[i])
			if err != nil {
				return nil, err
			}
			v, err := fromNode(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			if err := d.Set(k, v); err != nil {
				return nil, err
			}
		}
		return d, nil
	case yaml.ScalarNode:
		if n.Style != 0 && n.Style&yaml.TaggedStyle == 0 {
			return n.Value, nil // quoted or block scalar
		}
		return plainScalar(n.Value)
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}

// PyYAML's implicit resolvers (yaml/resolver.py) for the scalar kinds
// metadata files use; 1e3 without a dot stays a string, as in HA.
var (
	boolRe  = regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)
	floatRe = regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	intRe   = regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+)$`)
	nullRe  = regexp.MustCompile(`^(?:~|null|Null|NULL|)$`)
)

func plainScalar(s string) (any, error) {
	switch {
	case boolRe.MatchString(s):
		switch strings.ToLower(s) {
		case "yes", "true", "on":
			return true, nil
		}
		return false, nil
	case floatRe.MatchString(s):
		t := strings.ToLower(strings.ReplaceAll(s, "_", ""))
		switch strings.TrimLeft(t, "+-") {
		case ".inf":
			if strings.HasPrefix(t, "-") {
				return math.Inf(-1), nil
			}
			return math.Inf(1), nil
		case ".nan":
			return math.NaN(), nil
		}
		return strconv.ParseFloat(t, 64)
	case intRe.MatchString(s):
		t := strings.ReplaceAll(s, "_", "")
		neg := strings.HasPrefix(t, "-")
		t = strings.TrimLeft(t, "+-")
		base := 10
		switch {
		case strings.HasPrefix(t, "0b"):
			t, base = t[2:], 2
		case strings.HasPrefix(t, "0x"):
			t, base = t[2:], 16
		case len(t) > 1 && t[0] == '0':
			base = 8
		}
		if neg {
			t = "-" + t // so the minimum int64 parses
		}
		return strconv.ParseInt(t, base, 64)
	case nullRe.MatchString(s):
		return nil, nil
	}
	return s, nil
}
