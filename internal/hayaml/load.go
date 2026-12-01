package hayaml

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// SecretYAML is the file name HA looks secrets up in.
const SecretYAML = "secrets.yaml"

// Warning is a non-fatal finding; HA logs these.
type Warning struct {
	Pos Pos
	Msg string
}

// Error is a load error with the position it refers to.
type Error struct {
	Pos Pos
	Msg string
	Err error
}

func (e *Error) Error() string {
	if e.Pos.IsZero() {
		return e.Msg
	}
	return e.Pos.String() + ": " + e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// Loader loads HA configuration files. It is not safe for concurrent use;
// create one per load (HA also creates one Secrets cache per load).
type Loader struct {
	// ConfigDir enables !secret, !include*, and default os.LookupEnv for
	// !env_var. All !include* targets are confined to ConfigDir, and
	// secrets.yaml files are searched from the requesting file's directory up
	// to ConfigDir. When empty, !secret, !include*, and default !env_var are
	// disabled so untrusted YAML (e.g. imported blueprints) cannot read host
	// files or process environment variables.
	ConfigDir string
	// LookupEnv backs !env_var; defaults to os.LookupEnv when ConfigDir is set.
	LookupEnv func(string) (string, bool)
	// Warnings collects duplicate-key warnings.
	Warnings []Warning

	secrets map[string]*Value
	loading map[string]bool
}

// LoadFile loads a YAML file, resolving all HA tags. An empty file yields a
// Null value (HA's load_yaml returns None; load_yaml_dict turns it into {}).
func (l *Loader) LoadFile(path string) (*Value, error) {
	return l.loadFile(path, l.ConfigDir != "")
}

// Parse loads YAML from memory. name is used in positions and as the base
// for relative includes.
func (l *Loader) Parse(name string, data []byte) (*Value, error) {
	return l.parse(name, data, l.ConfigDir != "")
}

func (l *Loader) loadFile(path string, secrets bool) (*Value, error) {
	canon := canonicalPath(path)
	if l.loading[canon] {
		return nil, &Error{Pos: Pos{File: path}, Msg: "Circular include detected: " + path}
	}
	if l.loading == nil {
		l.loading = map[string]bool{}
	}
	l.loading[canon] = true
	defer delete(l.loading, canon)

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err // callers test errors.Is(err, fs.ErrNotExist), as HA does
	}
	return l.parse(path, data, secrets)
}

func (l *Loader) parse(name string, data []byte, secrets bool) (*Value, error) {
	if !utf8.Valid(data) {
		return nil, &Error{Pos: Pos{File: name}, Msg: "file is not valid UTF-8"}
	}
	yl, err := yaml.NewLoader(bytes.NewReader(data), yaml.WithUniqueKeys(false))
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	if err := yl.Load(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return &Value{Kind: Null}, nil
		}
		return nil, &Error{Pos: Pos{File: name}, Msg: err.Error(), Err: err}
	}
	var extra yaml.Node
	if err := yl.Load(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, &Error{Pos: Pos{File: name}, Msg: err.Error(), Err: err}
		}
		return nil, &Error{
			Pos: Pos{name, extra.Line, extra.Column},
			Msg: "expected a single document in the stream, but found another document",
		}
	}
	d := &doc{
		l:          l,
		name:       name,
		secrets:    secrets,
		done:       map[*yaml.Node]*Value{},
		nodeWeight: map[*yaml.Node]int{},
		busy:       map[*yaml.Node]bool{},
		flat:       map[*yaml.Node][]*yaml.Node{},
		flatBusy:   map[*yaml.Node]bool{},
	}
	n := &root
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return &Value{Kind: Null}, nil
		}
		n = n.Content[0]
	}
	return d.construct(n)
}

const (
	maxFlattenPairs  = 100_000
	maxExpandedNodes = 250_000
)

// doc is the per-file construction state (PyYAML's loader instance).
type doc struct {
	l             *Loader
	name          string
	secrets       bool
	done          map[*yaml.Node]*Value // PyYAML constructed_objects: aliases share objects
	nodeWeight    map[*yaml.Node]int
	busy          map[*yaml.Node]bool
	flat          map[*yaml.Node][]*yaml.Node
	flatBusy      map[*yaml.Node]bool
	flatPairs     int
	expandedNodes int
}

func (d *doc) pos(n *yaml.Node) Pos { return Pos{d.name, n.Line, n.Column} }
func (d *doc) ref(n *yaml.Node) Pos { return Pos{File: d.name, Line: n.Line} }

func (d *doc) errf(n *yaml.Node, format string, args ...any) error {
	return &Error{Pos: d.pos(n), Msg: fmt.Sprintf(format, args...)}
}

const quotedStyles = yaml.SingleQuotedStyle | yaml.DoubleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle

// tagOf returns the tag the PyYAML resolver would give n. The tag go-yaml
// resolved (YAML 1.2-ish core schema) is ignored unless written explicitly.
func tagOf(n *yaml.Node) string {
	if n.Style&yaml.TaggedStyle != 0 && n.Tag != "" && n.Tag != "!" {
		return n.ShortTag()
	}
	switch n.Kind {
	case yaml.MappingNode:
		return "!!map"
	case yaml.SequenceNode:
		return "!!seq"
	}
	if n.Style&quotedStyles != 0 || n.Tag == "!" {
		return tagStr // quoted, or the non-specific "!" tag
	}
	return ResolvePlain(n.Value)
}

func (d *doc) construct(n *yaml.Node) (*Value, error) {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if v, ok := d.done[n]; ok {
		w := d.nodeWeight[n]
		if w > maxExpandedNodes-d.expandedNodes {
			return nil, d.errf(n, "YAML alias expansion exceeds maximum (%d nodes)", maxExpandedNodes)
		}
		d.expandedNodes += w
		return v, nil
	}
	if d.busy[n] {
		return nil, d.errf(n, "found unconstructable recursive node")
	}
	if d.expandedNodes >= maxExpandedNodes {
		return nil, d.errf(n, "YAML document exceeds maximum (%d nodes)", maxExpandedNodes)
	}
	before := d.expandedNodes
	d.expandedNodes++
	d.busy[n] = true
	defer delete(d.busy, n)

	var v *Value
	var err error
	tag := tagOf(n)
	switch {
	case strings.HasPrefix(tag, "!") && !strings.HasPrefix(tag, "!!"):
		v, err = d.constructCustom(tag, n)
	case n.Kind == yaml.MappingNode && tag == "!!map":
		v, err = d.constructMap(n)
	case n.Kind == yaml.SequenceNode && tag == "!!seq":
		v = &Value{Kind: Seq, Pos: d.pos(n), Ref: d.ref(n), Seq: make([]*Value, 0, len(n.Content))}
		for _, c := range n.Content {
			item, cerr := d.construct(c)
			if cerr != nil {
				return nil, cerr
			}
			v.Seq = append(v.Seq, item)
		}
	case n.Kind == yaml.ScalarNode:
		v, err = construct(tag, n.Value)
		if err != nil {
			err = d.errf(n, "%s", err)
		} else {
			v.Pos = d.pos(n)
			if v.Kind == String {
				v.Ref = d.ref(n) // HA only wraps str (NodeStrClass)
			}
		}
	default:
		err = d.errf(n, "could not determine a constructor for the tag %q", longTag(tag))
	}
	if err != nil {
		return nil, err
	}
	d.done[n] = v
	d.nodeWeight[n] = d.expandedNodes - before
	return v, nil
}

// flatten returns the key/value node pairs of a mapping with merge keys
// expanded exactly like PyYAML's flatten_mapping: merged pairs come first (so
// explicit keys win when the pairs are inserted in order) and, for a list of
// mappings, earlier mappings win over later ones.
func (d *doc) flatten(n *yaml.Node, depth int) ([]*yaml.Node, error) {
	if cached, ok := d.flat[n]; ok {
		return cached, nil
	}
	if d.flatBusy[n] {
		return nil, d.errf(n, "recursive merge key")
	}
	if depth > 100 {
		return nil, d.errf(n, "merge keys nested too deeply")
	}
	d.flatBusy[n] = true
	defer delete(d.flatBusy, n)

	var merge, own []*yaml.Node
	addPairs := func(dst *[]*yaml.Node, src []*yaml.Node) error {
		d.flatPairs += len(src) / 2
		if d.flatPairs > maxFlattenPairs {
			return d.errf(n, "merge key expansion exceeds maximum (%d pairs)", maxFlattenPairs)
		}
		*dst = append(*dst, src...)
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || tagOf(k) != tagMerge {
			d.flatPairs++
			if d.flatPairs > maxFlattenPairs {
				return nil, d.errf(n, "merge key expansion exceeds maximum (%d pairs)", maxFlattenPairs)
			}
			own = append(own, k, v)
			continue
		}
		if v.Kind == yaml.AliasNode {
			v = v.Alias
		}
		switch v.Kind {
		case yaml.MappingNode:
			sub, err := d.flatten(v, depth+1)
			if err != nil {
				return nil, err
			}
			if err := addPairs(&merge, sub); err != nil {
				return nil, err
			}
		case yaml.SequenceNode:
			for _, m := range slices.Backward(v.Content) {
				if m.Kind == yaml.AliasNode {
					m = m.Alias
				}
				if m.Kind != yaml.MappingNode {
					return nil, d.errf(m, "expected a mapping for merging")
				}
				sub, err := d.flatten(m, depth+1)
				if err != nil {
					return nil, err
				}
				if err := addPairs(&merge, sub); err != nil {
					return nil, err
				}
			}
		default:
			return nil, d.errf(v, "expected a mapping or list of mappings for merging, but found scalar")
		}
	}
	res := append(merge, own...)
	d.flat[n] = res
	return res, nil
}

func (d *doc) constructMap(n *yaml.Node) (*Value, error) {
	pairs, err := d.flatten(n, 0)
	if err != nil {
		return nil, err
	}
	v := &Value{Kind: Map, Pos: d.pos(n), Ref: d.ref(n), Map: make([]Pair, 0, len(pairs)/2)}
	index := make(map[string]int, len(pairs)/2)
	seen := make(map[string]int, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		kn := pairs[i]
		var key *Value
		if kn.Kind == yaml.ScalarNode && tagOf(kn) == tagValue {
			// PyYAML retags a "=" key as a string.
			key = &Value{Kind: String, S: kn.Value, Pos: d.pos(kn), Ref: d.ref(kn)}
		} else if key, err = d.construct(kn); err != nil {
			return nil, err
		}
		val, err := d.construct(pairs[i+1])
		if err != nil {
			return nil, err
		}
		id, hashable := key.keyID()
		if !hashable {
			return nil, d.errf(kn, "invalid key: %s is not hashable", key.Kind)
		}
		var dup bool
		if v.Map, dup = setPair(v.Map, index, key, val); dup {
			// Not an error in HA: the last value wins and a warning is logged.
			// A merge key overridden by an explicit key lands here too.
			d.l.Warnings = append(d.l.Warnings, Warning{
				Pos: d.pos(kn),
				Msg: fmt.Sprintf("YAML file %s contains duplicate key %q. Check lines %d and %d",
					d.name, key.pyStr(), seen[id]-1, kn.Line-1), // HA prints 0-based lines here
			})
		}
		seen[id] = kn.Line
	}
	return v, nil
}

// withRef returns a shallow copy of v attributed to the tag at n, as
// annotatedyaml's _add_reference does for dicts, lists and strings.
func (d *doc) withRef(v *Value, n *yaml.Node) *Value {
	switch v.Kind {
	case Map, Seq, String:
		c := *v
		c.Ref = d.ref(n)
		return &c
	}
	return v
}

func (d *doc) constructCustom(tag string, n *yaml.Node) (*Value, error) {
	if n.Kind != yaml.ScalarNode {
		return nil, d.errf(n, "%s expects a scalar argument", tag)
	}
	arg := n.Value
	switch tag {
	case "!input":
		return &Value{Kind: Input, S: arg, Pos: d.pos(n)}, nil
	case "!secret":
		return d.secret(n)
	case "!env_var":
		return d.envVar(n)
	case "!include", "!include_dir_list", "!include_dir_merge_list", "!include_dir_named", "!include_dir_merge_named":
	default:
		return nil, d.errf(n, "could not determine a constructor for the tag %q", tag)
	}
	if arg == "" {
		return nil, d.errf(n, "%s needs an argument.", tag)
	}
	if d.l.ConfigDir == "" {
		return nil, d.errf(n, "%s not supported in this YAML file", tag)
	}
	target := pyJoin(pyDirname(d.name), arg)
	realRoot, err := d.l.checkWithinConfigDir(target)
	if err != nil {
		return nil, &Error{Pos: d.pos(n), Msg: fmt.Sprintf("%s path escapes config directory: %s", tag, arg), Err: err}
	}
	if tag == "!include" {
		v, err := d.l.loadFile(target, d.secrets)
		if errors.Is(err, os.ErrNotExist) {
			return nil, &Error{Pos: d.pos(n), Msg: "Unable to read file " + target, Err: err}
		} else if err != nil {
			return nil, err
		}
		if v.Kind == Null {
			v = &Value{Kind: Map} // an empty include is an empty dict
		}
		return d.withRef(v, n), nil
	}

	var files []string
	findFiles(target, realRoot, &files)
	out := &Value{Pos: d.pos(n)}
	index := map[string]int{}
	for _, f := range files {
		v, err := d.l.loadFile(f, d.secrets)
		if err != nil {
			return nil, err
		}
		switch tag {
		case "!include_dir_list":
			if v.Kind != Null {
				out.Seq = append(out.Seq, v)
			}
		case "!include_dir_merge_list":
			if v.Kind == Seq {
				out.Seq = append(out.Seq, v.Seq...)
			}
		case "!include_dir_named":
			if v.Kind == Null {
				v = &Value{Kind: Map}
			}
			base := f[strings.LastIndexByte(f, '/')+1:]
			key := &Value{Kind: String, S: strings.TrimSuffix(base, ".yaml")}
			out.Map, _ = setPair(out.Map, index, key, v)
		case "!include_dir_merge_named":
			if v.Kind == Map {
				for _, p := range v.Map {
					out.Map, _ = setPair(out.Map, index, p.Key, p.Value)
				}
			}
		}
	}
	switch tag {
	case "!include_dir_list": // a plain Python list: HA attaches no reference
		out.Kind = Seq
	case "!include_dir_merge_list":
		out.Kind, out.Ref = Seq, d.ref(n)
	default:
		out.Kind, out.Ref = Map, d.ref(n)
	}
	return out, nil
}

func (d *doc) envVar(n *yaml.Node) (*Value, error) {
	lookup := d.l.LookupEnv
	if lookup == nil {
		if d.l.ConfigDir == "" {
			return nil, d.errf(n, "!env_var not supported in this YAML file")
		}
		lookup = os.LookupEnv
	}
	args := strings.Fields(n.Value)
	if len(args) == 0 {
		return nil, d.errf(n, "!env_var needs an argument.")
	}
	val, ok := lookup(args[0])
	switch {
	case ok:
	case len(args) > 1:
		val = strings.Join(args[1:], " ") // note: runs of whitespace collapse
	default:
		return nil, d.errf(n, "Environment variable %s not defined", n.Value)
	}
	// Always a plain str in HA, never re-resolved ("123" stays a string).
	return &Value{Kind: String, S: val, Pos: d.pos(n)}, nil
}

// secret mirrors annotatedyaml.loader.Secrets.get: walk from the requesting
// file's directory up to the config dir, first secrets.yaml that has the key
// wins. Paths are compared lexically, like pathlib does.
func (d *doc) secret(n *yaml.Node) (*Value, error) {
	if !d.secrets {
		return nil, d.errf(n, "Secrets not supported in this YAML file")
	}
	root := pathParts(filepath.Clean(d.l.ConfigDir))
	cleanName := filepath.Clean(d.name)
	dir := pathParts(cleanName)
	abs := strings.HasPrefix(cleanName, "/")
	for len(dir) > 0 {
		dir = dir[:len(dir)-1]
		if len(dir) < len(root) || !equalParts(dir[:len(root)], root) {
			break // went above the config dir
		}
		secrets, err := d.l.loadSecrets(joinParts(dir, abs))
		if err != nil {
			return nil, err
		}
		if v := secrets.Get(n.Value); v != nil {
			return v, nil
		}
	}
	return nil, d.errf(n, "Secret %s not defined", n.Value)
}

func (l *Loader) loadSecrets(dir string) (*Value, error) {
	path := pyJoin(dir, SecretYAML)
	if v, ok := l.secrets[path]; ok {
		return v, nil
	}
	v, err := l.loadFile(path, false) // secrets.yaml itself cannot use !secret
	switch {
	case errors.Is(err, os.ErrNotExist):
		v = &Value{Kind: Map}
	case err != nil:
		return nil, err
	case v.Kind != Map:
		return nil, &Error{Pos: Pos{File: path}, Msg: "Secrets is not a dictionary"}
	default:
		// "logger: debug" is a logging switch, not a secret.
		c := *v
		c.Map = nil
		for _, p := range v.Map {
			if p.Key.Kind != String || p.Key.S != "logger" {
				c.Map = append(c.Map, p)
			}
		}
		v = &c
	}
	if l.secrets == nil {
		l.secrets = map[string]*Value{}
	}
	l.secrets[path] = v
	return v, nil
}

// findFiles mirrors annotatedyaml's _find_files(dir, "*.yaml"): recursive,
// dot files and dot directories skipped, files of a directory (sorted) before
// its subdirectories, secrets.yaml excluded by the callers. A missing
// directory yields nothing. os.walk leaves the subdirectory order to the
// filesystem; we sort for determinism.
func findFiles(dir, realRoot string, out *[]string) {
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		return
	}
	var dirs []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			realPath, err := filepath.EvalSymlinks(pyJoin(dir, name))
			if err != nil {
				continue
			}
			if realRoot != "" && !withinDir(realPath, realRoot) {
				continue // do not follow symlinks escaping ConfigDir
			}
			if st, err := os.Stat(realPath); err == nil && st.IsDir() {
				continue // os.walk does not follow directory symlinks
			}
		}
		switch {
		case isDir:
			dirs = append(dirs, name)
		case strings.HasSuffix(name, ".yaml") && name != SecretYAML:
			*out = append(*out, pyJoin(dir, name))
		}
	}
	sort.Strings(dirs)
	for _, sub := range dirs {
		findFiles(pyJoin(dir, sub), realRoot, out)
	}
}

func (l *Loader) checkWithinConfigDir(target string) (string, error) {
	absRoot, err := filepath.Abs(l.ConfigDir)
	if err != nil {
		return "", err
	}
	realRoot := absRoot
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		realRoot = resolved
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	if !withinDir(absTarget, absRoot) {
		return "", fmt.Errorf("path %q outside config directory %q", absTarget, absRoot)
	}
	if realTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
		if !withinDir(realTarget, realRoot) {
			return "", fmt.Errorf("resolved path %q outside config directory %q", realTarget, realRoot)
		}
	}
	return realRoot, nil
}

func withinDir(path, root string) bool {
	if path == root {
		return true
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// pyDirname and pyJoin mirror os.path.dirname/join: unlike path/filepath they
// do not clean "..", and HA's reported file names keep them.
func pyDirname(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return ""
	}
	head := p[:i+1]
	if trimmed := strings.TrimRight(head, "/"); trimmed != "" {
		return trimmed
	}
	return head
}

func pyJoin(dir, name string) string {
	switch {
	case strings.HasPrefix(name, "/") || dir == "":
		return name
	case strings.HasSuffix(dir, "/"):
		return dir + name
	}
	return dir + "/" + name
}

// pathParts splits like pathlib.PurePosixPath.parts (minus the root): empty
// and "." components are dropped, ".." is kept.
func pathParts(p string) []string {
	var parts []string
	for s := range strings.SplitSeq(p, "/") {
		if s != "" && s != "." {
			parts = append(parts, s)
		}
	}
	return parts
}

func equalParts(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func joinParts(parts []string, abs bool) string {
	s := strings.Join(parts, "/")
	if abs {
		return "/" + s
	}
	return s
}
