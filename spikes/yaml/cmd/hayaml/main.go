// Command hayaml loads a Home Assistant configuration file with the spike
// loader and prints the resolved tree with source positions.
//
//	go run ./cmd/hayaml testdata/config/configuration.yaml
//	go run ./cmd/hayaml -dump testdata/config/automations.yaml
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	hayaml "github.com/gonzalop/hago/spikes/yaml"
)

func main() {
	dump := flag.Bool("dump", false, "write the tree back as YAML the way HA's dumper would")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: hayaml [-dump] <file.yaml>")
		os.Exit(2)
	}
	path, err := filepath.Abs(flag.Arg(0))
	if err != nil {
		fatal(err)
	}
	dir := filepath.Dir(path)
	l := &hayaml.Loader{ConfigDir: dir}
	v, err := l.LoadFile(path)
	if err != nil {
		fatal(err)
	}
	if *dump {
		out, err := hayaml.Dump(v)
		if err != nil {
			fatal(err)
		}
		os.Stdout.Write(out)
	} else {
		print(v, dir, "", 0)
	}
	for _, w := range l.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w.Msg)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

func rel(dir string, p hayaml.Pos) string {
	if p.IsZero() {
		return "-"
	}
	if r, err := filepath.Rel(dir, p.File); err == nil {
		p.File = r
	}
	return p.String()
}

func print(v *hayaml.Value, dir, label string, depth int) {
	pad := strings.Repeat("  ", depth)
	where := "  @" + rel(dir, v.Pos)
	if v.Ref != (hayaml.Pos{}) && (v.Ref.File != v.Pos.File || v.Ref.Line != v.Pos.Line) {
		where += " (HA: " + rel(dir, v.Ref) + ")"
	}
	switch v.Kind {
	case hayaml.Map:
		fmt.Printf("%s%smap%s\n", pad, label, where)
		for _, p := range v.Map {
			print(p.Value, dir, scalar(p.Key)+": ", depth+1)
		}
	case hayaml.Seq:
		fmt.Printf("%s%sseq%s\n", pad, label, where)
		for _, item := range v.Seq {
			print(item, dir, "- ", depth+1)
		}
	default:
		fmt.Printf("%s%s%s%s\n", pad, label, scalar(v), where)
	}
}

func scalar(v *hayaml.Value) string {
	switch v.Kind {
	case hayaml.String, hayaml.Input, hayaml.Bytes:
		return fmt.Sprintf("%s(%q)", v.Kind, v.S)
	case hayaml.Null:
		return "null"
	}
	return fmt.Sprintf("%s(%s)", v.Kind, v.Text())
}
