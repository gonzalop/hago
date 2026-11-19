package hayaml

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Typed JSON form shared with testdata/gen_expected.py.
type jnode struct {
	T     string          `json:"t"`
	V     any             `json:"v,omitempty"`
	File  string          `json:"file,omitempty"`
	Line  int             `json:"line,omitempty"`
	Items json.RawMessage `json:"items,omitempty"`
}

func readFixture(t *testing.T, name string, cases any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	wrapper := struct {
		Cases any `json:"cases"`
	}{cases}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		t.Fatal(err)
	}
}

// diff compares a Go value against the PyYAML-produced description and
// returns the path of the first difference, or "".
func diff(path string, got *Value, want *jnode, refs bool, rel func(string) string) string {
	if got.Kind.String() != want.T {
		return fmt.Sprintf("%s: kind %s, PyYAML has %s (%v)", path, got.Kind, want.T, want.V)
	}
	if refs {
		file := got.Ref.File
		if file != "" {
			file = rel(file)
		}
		if file != want.File || got.Ref.Line != want.Line {
			return fmt.Sprintf("%s: ref %s:%d, HA has %s:%d", path, file, got.Ref.Line, want.File, want.Line)
		}
	}
	bad := func(g any) string { return fmt.Sprintf("%s: %s %v, PyYAML has %v", path, got.Kind, g, want.V) }
	switch got.Kind {
	case Bool:
		if got.B != want.V.(bool) {
			return bad(got.B)
		}
	case Int:
		if got.pyStr() != want.V.(string) {
			return bad(got.pyStr())
		}
	case Float:
		w, err := strconv.ParseFloat(want.V.(string), 64)
		if err != nil {
			return path + ": bad fixture float"
		}
		if math.Float64bits(got.F) != math.Float64bits(w) && !(math.IsNaN(got.F) && math.IsNaN(w)) {
			return bad(got.F)
		}
		if pyFloatRepr(got.F) != want.V.(string) {
			return fmt.Sprintf("%s: pyFloatRepr %s, Python repr %v", path, pyFloatRepr(got.F), want.V)
		}
	case String, Input:
		if got.S != want.V.(string) {
			return bad(got.S)
		}
	case Bytes, Date, DateTime:
		g := got.pyStr()
		if got.Kind == Bytes {
			g = b64(got.S)
		}
		if g != want.V.(string) {
			return bad(g)
		}
	case Seq:
		var items []jnode
		if err := json.Unmarshal(want.Items, &items); err != nil {
			return path + ": " + err.Error()
		}
		if len(items) != len(got.Seq) {
			return fmt.Sprintf("%s: %d items, PyYAML has %d", path, len(got.Seq), len(items))
		}
		for i := range items {
			if d := diff(fmt.Sprintf("%s[%d]", path, i), got.Seq[i], &items[i], refs, rel); d != "" {
				return d
			}
		}
	case Map:
		var items [][2]jnode
		if err := json.Unmarshal(want.Items, &items); err != nil {
			return path + ": " + err.Error()
		}
		if len(items) != len(got.Map) {
			return fmt.Sprintf("%s: %d keys, PyYAML has %d", path, len(got.Map), len(items))
		}
		for i := range items {
			p := fmt.Sprintf("%s.%v", path, items[i][0].V)
			if d := diff(p+"(key)", got.Map[i].Key, &items[i][0], refs, rel); d != "" {
				return d
			}
			if d := diff(p, got.Map[i].Value, &items[i][1], refs, rel); d != "" {
				return d
			}
		}
	}
	return ""
}

func same(s string) string { return s }

func check(t *testing.T, label string, got *Value, err error, want *jnode, refs bool) {
	t.Helper()
	switch {
	case want.T == "error" && err == nil:
		t.Errorf("%s: got %s %q, PyYAML fails with %v", label, got.Kind, got.pyStr(), want.V)
	case want.T == "error":
	case err != nil:
		t.Errorf("%s: error %v, PyYAML has %s %v", label, err, want.T, want.V)
	default:
		if d := diff("", got, want, refs, same); d != "" {
			t.Errorf("%s%s", label, d)
		}
	}
}

// TestScalars checks YAML 1.1 scalar resolution, as values and as mapping
// keys, against what HA's loader (PyYAML CSafeLoader) produced.
func TestScalars(t *testing.T) {
	var cases []struct {
		In    string `json:"in"`
		Value jnode  `json:"value"`
		Key   *jnode `json:"key"`
	}
	readFixture(t, "scalars.json", &cases)
	if len(cases) < 150 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		var l Loader
		v, err := l.Parse("<unicode string>", []byte("v: "+c.In+"\n"))
		if err == nil {
			v = v.Map[0].Value
		}
		check(t, fmt.Sprintf("value %q", c.In), v, err, &c.Value, false)
		if c.Key == nil {
			continue
		}
		v, err = l.Parse("<unicode string>", []byte(c.In+": 1\n"))
		if err == nil && v.Kind != Map {
			// "#fff: 1" is a comment; the generator fails on None.keys().
			err = fmt.Errorf("document is %s, not a mapping", v.Kind)
		} else if err == nil {
			v = v.Map[0].Key
		}
		check(t, fmt.Sprintf("key %q", c.In), v, err, c.Key, false)
	}
}

// TestDocs checks merge keys, duplicate keys, anchors, errors and the
// __config_file__/__line__ annotations on small documents.
func TestDocs(t *testing.T) {
	var cases []struct {
		Name  string `json:"name"`
		In    string `json:"in"`
		Value jnode  `json:"value"`
	}
	readFixture(t, "docs.json", &cases)
	env := func(k string) (string, bool) { return "/home/spike", k == "HAGO_SPIKE_HOME" }
	for _, c := range cases {
		l := Loader{LookupEnv: env}
		v, err := l.Parse("<unicode string>", []byte(c.In))
		check(t, c.Name, v, err, &c.Value, true)
		if strings.HasPrefix(c.Name, "dup_") && len(l.Warnings) == 0 {
			t.Errorf("%s: no duplicate key warning", c.Name)
		}
	}
}

func loadConfig(t *testing.T) (*Value, *Loader, string) {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "config"))
	if err != nil {
		t.Fatal(err)
	}
	l := &Loader{ConfigDir: dir, LookupEnv: func(k string) (string, bool) {
		return "/home/spike", k == "HAGO_SPIKE_HOME"
	}}
	v, err := l.LoadFile(filepath.Join(dir, "configuration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return v, l, dir
}

// TestConfigTree loads the fixture config directory (every tag, secrets in
// two directories, packages, merge keys) and compares the whole resolved tree
// including HA's file/line annotations with what annotatedyaml produced.
func TestConfigTree(t *testing.T) {
	var want jnode
	readFixture(t, "tree.json", &want)
	got, l, dir := loadConfig(t)
	rel := func(file string) string {
		r, err := filepath.Rel(dir, file)
		if err != nil {
			return file
		}
		return r
	}
	if d := diff("", got, &want, true, rel); d != "" {
		t.Error(d)
	}
	// "duplicate" has a real duplicate; the two overriding merges warn too.
	if len(l.Warnings) != 3 {
		t.Errorf("warnings: %+v", l.Warnings)
	}
}

// TestPositions checks the physical positions (which HA does not have:
// columns, and positions of non-string scalars).
func TestPositions(t *testing.T) {
	got, _, dir := loadConfig(t)
	for _, c := range []struct {
		path []string
		kind Kind
		pos  string
	}{
		{[]string{"homeassistant", "elevation"}, Int, "configuration.yaml:5:14"},
		{[]string{"http", "server_port"}, Int, "secrets.yaml:2:12"},
		{[]string{"mqtt", "password"}, String, "secrets.yaml:4:16"},
		{[]string{"homeassistant", "customize", "light.kitchen", "hidden"}, Bool, "customize.yaml:3:11"},
		{[]string{"homeassistant", "packages", "deep", "input_number", "deep", "max"}, Int, "packages/nested/deep.yaml:4:10"},
		{[]string{"sub", "local"}, String, "sub/secrets.yaml:1:9"},
		{[]string{"blueprint_like", "entity"}, Input, "configuration.yaml:62:11"},
		{[]string{"text", "when"}, DateTime, "configuration.yaml:80:9"},
	} {
		v := got.Path(c.path...)
		if v == nil {
			t.Errorf("%v: missing", c.path)
			continue
		}
		pos := v.Pos
		pos.File, _ = filepath.Rel(dir, pos.File)
		if v.Kind != c.kind || pos.String() != c.pos {
			t.Errorf("%v: %s at %s, want %s at %s", c.path, v.Kind, pos, c.kind, c.pos)
		}
	}
}

func TestErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	main := write("main.yaml", "a: 1\nb: !include missing.yaml\n")
	l := &Loader{ConfigDir: dir}
	_, err := l.LoadFile(main)
	if err == nil || !strings.Contains(err.Error(), "main.yaml:2:4: Unable to read file") {
		t.Errorf("missing include: %v", err)
	}
	_, err = l.LoadFile(write("s.yaml", "a:\n  - !secret nope\n"))
	if err == nil || !strings.Contains(err.Error(), "s.yaml:2:5: Secret nope not defined") {
		t.Errorf("missing secret: %v", err)
	}
	_, err = l.LoadFile(write("r.yaml", "a: &a [*a]\n"))
	if err == nil {
		t.Error("recursive alias accepted")
	}
}

// fromJSON decodes JSON into a Value keeping object key order.
func fromJSON(dec *json.Decoder) (*Value, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch x := tok.(type) {
	case nil:
		return &Value{Kind: Null}, nil
	case bool:
		return &Value{Kind: Bool, B: x}, nil
	case string:
		return &Value{Kind: String, S: x}, nil
	case json.Number:
		if strings.ContainsAny(x.String(), ".eE") {
			return constructFloat(x.String())
		}
		return constructInt(x.String())
	case json.Delim:
		if x == '[' {
			v := &Value{Kind: Seq}
			for dec.More() {
				item, err := fromJSON(dec)
				if err != nil {
					return nil, err
				}
				v.Seq = append(v.Seq, item)
			}
			_, err = dec.Token()
			return v, err
		}
		v := &Value{Kind: Map}
		for dec.More() {
			k, err := fromJSON(dec)
			if err != nil {
				return nil, err
			}
			val, err := fromJSON(dec)
			if err != nil {
				return nil, err
			}
			v.Map = append(v.Map, Pair{k, val})
		}
		_, err = dec.Token()
		return v, err
	}
	return nil, fmt.Errorf("unexpected token %v", tok)
}

// TestDump compares Dump byte for byte with annotatedyaml.dumper.dump, and
// checks that what we write loads back to the same data.
func TestDump(t *testing.T) {
	var cases []struct {
		Name string          `json:"name"`
		Data json.RawMessage `json:"data"`
		YAML string          `json:"yaml"`
	}
	readFixture(t, "dump.json", &cases)
	for _, c := range cases {
		dec := json.NewDecoder(bytes.NewReader(c.Data))
		dec.UseNumber()
		v, err := fromJSON(dec)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if v.Kind != Map || c.Name == "automations" || c.Name == "scripts" || len(v.Map) == 0 {
			compareDump(t, c.Name, v, c.YAML)
			continue
		}
		// Compare entry by entry so one difference does not hide the rest.
		rest := c.YAML
		for i, p := range v.Map {
			one := &Value{Kind: Map, Map: []Pair{p}}
			want := rest
			if i+1 < len(v.Map) {
				next, err := Dump(&Value{Kind: Map, Map: []Pair{{v.Map[i+1].Key, &Value{Kind: Int}}}})
				if err != nil {
					t.Fatal(err)
				}
				marker := "\n" + strings.TrimSuffix(string(next), " 0\n")
				idx := strings.Index(rest, marker)
				if idx < 0 {
					t.Fatalf("%s: cannot find key %q in the PyYAML output", c.Name, v.Map[i+1].Key.S)
				}
				want, rest = rest[:idx+1], rest[idx+1:]
			}
			compareDump(t, c.Name+"/"+p.Key.S, one, want)
		}
	}
}

func compareDump(t *testing.T, name string, v *Value, want string) {
	t.Helper()
	got, err := Dump(v)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	if string(got) != want && string(got) == knownEmitterDiff(want) {
		t.Logf("%s: differs from PyYAML only in the indent of the closing quote", name)
	} else if string(got) != want {
		t.Errorf("%s:\n--- go\n%s--- pyyaml\n%s", name, got, want)
	}
}

func b64(s string) string {
	v := &Value{Kind: Bytes, S: s}
	n, _ := toNode(v)
	return strings.TrimSpace(n.Value)
}

// knownEmitterDiff rewrites PyYAML output into what go-yaml's emitter (v3 and
// v4) produces for the one divergence found: for a single-quoted scalar that
// ends in a line break, libyaml indents the closing quote and go-yaml does
// not. Both forms load to the same string (TestDumpRoundTrip).
func knownEmitterDiff(want string) string {
	lines := strings.Split(want, "\n")
	for i, line := range lines {
		if i > 0 && lines[i-1] == "" && strings.TrimLeft(line, " ") == "'" {
			lines[i] = "'"
		}
	}
	return strings.Join(lines, "\n")
}

// TestDumpRoundTrip checks that Dump output loads back to the same data with
// the same types, i.e. quoting decisions agree with the YAML 1.1 resolver.
func TestDumpRoundTrip(t *testing.T) {
	var cases []struct {
		Name string          `json:"name"`
		Data json.RawMessage `json:"data"`
	}
	readFixture(t, "dump.json", &cases)
	for _, c := range cases {
		if c.Name == "null_replace_quirk" {
			continue // HA's ": null\n" replacement corrupts this one, by design
		}
		dec := json.NewDecoder(bytes.NewReader(c.Data))
		dec.UseNumber()
		v, err := fromJSON(dec)
		if err != nil {
			t.Fatal(err)
		}
		out, err := Dump(v)
		if err != nil {
			t.Fatal(err)
		}
		var l Loader
		back, err := l.Parse(c.Name, out)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if a, b := describe(v), describe(back); a != b {
			t.Errorf("%s: round trip changed data\n--- in\n%s\n--- out\n%s", c.Name, a, b)
		}
	}
	// The fixture config itself survives load -> dump -> load.
	tree, _, _ := loadConfig(t)
	tree.Map = tree.Map[:len(tree.Map)-2] // drop blueprint_like (!input in flow) and text (bytes)
	out, err := Dump(tree)
	if err != nil {
		t.Fatal(err)
	}
	var l Loader
	back, err := l.Parse("dumped", out)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := describe(tree), describe(back); a != b {
		t.Errorf("config round trip changed data\n--- in\n%s\n--- out\n%s", a, b)
	}
}

func describe(v *Value) string {
	var sb strings.Builder
	var walk func(v *Value)
	walk = func(v *Value) {
		switch v.Kind {
		case Seq:
			sb.WriteString("[")
			for _, item := range v.Seq {
				walk(item)
				sb.WriteString(",")
			}
			sb.WriteString("]")
		case Map:
			sb.WriteString("{")
			for _, p := range v.Map {
				walk(p.Key)
				sb.WriteString(":")
				walk(p.Value)
				sb.WriteString(",")
			}
			sb.WriteString("}")
		case String, Input, Bytes:
			fmt.Fprintf(&sb, "%s(%q)", v.Kind, v.S)
		default:
			fmt.Fprintf(&sb, "%s(%s)", v.Kind, v.pyStr())
		}
	}
	walk(v)
	return sb.String()
}
