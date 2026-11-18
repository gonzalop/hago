// Command hagen copies declarative integration metadata out of a Home
// Assistant Core checkout into internal/metadata so it can be embedded.
//
// For every domain listed in <out>/domains.txt it copies manifest.json,
// services.yaml, icons.json, triggers.yaml and conditions.yaml verbatim, and
// writes strings.json with all [%key:...%] references resolved. It also
// generates platforms_gen.go from core's generated entity platform list.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

var verbatim = []string{"manifest.json", "services.yaml", "icons.json", "triggers.yaml", "conditions.yaml"}

func main() {
	core := flag.String("core", "scratch/github.com/home-assistant/core", "path to a Home Assistant Core checkout")
	out := flag.String("out", "internal/metadata", "output package directory")
	unidecode := flag.String("unidecode", "", "text_unidecode package directory from the pinned HA environment; copies its table to -unidecode-out")
	unidecodeOut := flag.String("unidecode-out", "internal/slug/unidecode", "destination of the text_unidecode table")
	flag.Parse()
	if *unidecode != "" {
		if err := copyUnidecode(*unidecode, *unidecodeOut); err != nil {
			fmt.Fprintln(os.Stderr, "hagen:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(*core, *out); err != nil {
		fmt.Fprintln(os.Stderr, "hagen:", err)
		os.Exit(1)
	}
}

func run(core, out string) error {
	ha := filepath.Join(core, "homeassistant")
	domains, err := readDomains(filepath.Join(out, "domains.txt"))
	if err != nil {
		return err
	}
	res, err := newResolver(ha)
	if err != nil {
		return err
	}
	data := filepath.Join(out, "data")
	if err := os.RemoveAll(data); err != nil {
		return err
	}
	for _, d := range domains {
		src := filepath.Join(ha, "components", d)
		if _, err := os.Stat(filepath.Join(src, "manifest.json")); err != nil {
			return fmt.Errorf("domain %q: %w", d, err)
		}
		dst := filepath.Join(data, d)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		for _, name := range verbatim {
			b, err := os.ReadFile(filepath.Join(src, name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dst, name), b, 0o644); err != nil {
				return err
			}
		}
		if tree, ok := res.components[d]; ok {
			resolved, err := res.resolve(tree, "component::"+d)
			if err != nil {
				return err
			}
			if err := writeJSON(filepath.Join(dst, "strings.json"), resolved); err != nil {
				return err
			}
		}
	}
	common, err := res.resolve(res.common, "common")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(data, "_core"), 0o755); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(data, "_core", "strings.json"), common); err != nil {
		return err
	}
	if err := writeLabs(filepath.Join(ha, "generated", "labs.py"), filepath.Join(data, "_core", "labs.json")); err != nil {
		return err
	}
	return writePlatforms(filepath.Join(ha, "generated", "entity_platforms.py"), filepath.Join(out, "platforms_gen.go"))
}

// writeLabs converts core's generated LABS_PREVIEW_FEATURES literal into
// JSON (the built-in lab preview features of every integration).
func writeLabs(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	_, lit, ok := strings.Cut(string(b), "LABS_PREVIEW_FEATURES = ")
	if !ok {
		return fmt.Errorf("%s: LABS_PREVIEW_FEATURES not found", src)
	}
	v, err := pyval.LiteralEval(strings.TrimSpace(lit))
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	out, err := pyval.JSONDumps(v, pyval.JSONOptions{Indent: 2})
	if err != nil {
		return err
	}
	return os.WriteFile(dst, []byte(out+"\n"), 0o644)
}

func readDomains(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var domains []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if line = strings.TrimSpace(line); line != "" {
			domains = append(domains, line)
		}
	}
	sort.Strings(domains)
	return domains, sc.Err()
}

func writeJSON(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// resolver expands [%key:a::b::c%] references the way core's translation
// tooling does: "common::..." points into homeassistant/strings.json and
// "component::<domain>::..." into that component's strings.json.
type resolver struct {
	common     map[string]any
	components map[string]map[string]any
}

func newResolver(ha string) (*resolver, error) {
	r := &resolver{components: map[string]map[string]any{}}
	root, err := readJSON(filepath.Join(ha, "strings.json"))
	if err != nil {
		return nil, err
	}
	r.common, _ = root["common"].(map[string]any)
	paths, err := filepath.Glob(filepath.Join(ha, "components", "*", "strings.json"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		tree, err := readJSON(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		r.components[filepath.Base(filepath.Dir(p))] = tree
	}
	return r, nil
}

func readJSON(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

var keyRef = regexp.MustCompile(`\[%key:([a-z0-9_]+(?:::(?:[a-z0-9-_])+)+)%\]`)

func (r *resolver) resolve(v any, where string) (any, error) {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			c, err := r.resolve(child, where+"::"+k)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case string:
		return r.resolveString(v, where, 0)
	default:
		return v, nil
	}
}

func (r *resolver) resolveString(s, where string, depth int) (string, error) {
	if depth > 10 {
		return "", fmt.Errorf("%s: reference loop in %q", where, s)
	}
	var firstErr error
	out := keyRef.ReplaceAllStringFunc(s, func(m string) string {
		key := keyRef.FindStringSubmatch(m)[1]
		target, ok := r.lookup(strings.Split(key, "::"))
		if !ok {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: unresolved reference %q", where, key)
			}
			return m
		}
		resolved, err := r.resolveString(target, where, depth+1)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return resolved
	})
	return out, firstErr
}

func (r *resolver) lookup(parts []string) (string, bool) {
	var node any
	switch {
	case parts[0] == "common":
		node, parts = r.common, parts[1:]
	case parts[0] == "component" && len(parts) > 2:
		tree, ok := r.components[parts[1]]
		if !ok {
			return "", false
		}
		node, parts = tree, parts[2:]
	default:
		return "", false
	}
	for _, p := range parts {
		m, ok := node.(map[string]any)
		if !ok {
			return "", false
		}
		if node, ok = m[p]; !ok {
			return "", false
		}
	}
	s, ok := node.(string)
	return s, ok
}

var platformLine = regexp.MustCompile(`(?m)^\s+[A-Z0-9_]+ = "([a-z0-9_]+)"$`)

func writePlatforms(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	matches := platformLine.FindAllSubmatch(b, -1)
	if len(matches) == 0 {
		return fmt.Errorf("%s: no platforms found", src)
	}
	var buf bytes.Buffer
	buf.WriteString("// Code generated by hagen. DO NOT EDIT.\n\npackage metadata\n\n")
	buf.WriteString("// EntityPlatforms lists the base entity platform domains known to the pinned Home Assistant release.\n")
	buf.WriteString("var EntityPlatforms = []string{\n")
	for _, m := range matches {
		fmt.Fprintf(&buf, "\t%q,\n", m[1])
	}
	buf.WriteString("}\n")
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return err
	}
	return os.WriteFile(dst, formatted, 0o644)
}

// copyUnidecode copies text_unidecode's transliteration table and licence.
// The table is Artistic License / GPL; it is kept in its own directory with
// its licence (decision D5).
func copyUnidecode(pkgDir, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(pkgDir, "data.bin"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dst, "data.bin"), data, 0o644); err != nil {
		return err
	}
	lic, err := filepath.Glob(filepath.Join(filepath.Dir(pkgDir), "text_unidecode-*.dist-info", "LICENSE.txt"))
	if err != nil || len(lic) != 1 {
		return fmt.Errorf("text_unidecode LICENSE.txt not found next to %s", pkgDir)
	}
	b, err := os.ReadFile(lic[0])
	if err != nil {
		return err
	}
	notice := "The file data.bin in this directory is the transliteration table of\n" +
		"text-unidecode " + filepath.Base(filepath.Dir(lic[0])) + " (https://github.com/kmike/text-unidecode),\n" +
		"a port of Perl's Text::Unidecode, as used by Home Assistant through\n" +
		"python-slugify. It is distributed under the Artistic License or the GPL,\n" +
		"reproduced below. It is copied here by tools/hagen -unidecode.\n\n"
	return os.WriteFile(filepath.Join(dst, "LICENSE"), append([]byte(notice), b...), 0o644)
}
