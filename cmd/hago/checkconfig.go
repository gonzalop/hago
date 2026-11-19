package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
)

// runCheckConfig is scripts/check_config.py: it validates
// <dir>/configuration.yaml and exits 1 when there are errors (or
// warnings, with -fail-on-warnings).
//
// shortcut: no colors and no --info, --files or --secrets.
func runCheckConfig(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	failOnWarnings := fs.Bool("fail-on-warnings", false, "exit non-zero if warnings are present")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: hago check-config [-json] [-fail-on-warnings] <dir>")
		return 2
	}
	dir, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "hago:", err)
		return 1
	}
	if !*asJSON {
		fmt.Fprintln(stdout, "Testing configuration at", dir)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	res := checkconfig.Check(dir, log)
	errs, warns := res.Grouped()
	code := 0
	if errs.Len() > 0 || (*failOnWarnings && warns.Len() > 0) {
		code = 1
	}

	if *asJSON {
		components := pyval.NewList()
		for i := range res.Components.Len() {
			k, _ := res.Components.At(i)
			components.Items = append(components.Items, k)
		}
		out := pyval.DictOf("config_dir", dir, "total_errors", total(errs), "total_warnings", total(warns),
			"errors", errs, "warnings", warns, "components", components)
		s, err := pyval.JSONDumps(out, pyval.JSONOptions{Indent: 2, EnsureASCII: true})
		if err != nil {
			fmt.Fprintln(os.Stderr, "hago:", err)
			return 1
		}
		fmt.Fprintln(stdout, s)
		return code
	}

	d := &dumper{w: stdout, cfg: res.Config}
	var domainInfo []string
	for _, sec := range []struct {
		title  string
		groups *pyval.Dict
	}{{"Failed config", errs}, {"Incorrect config", warns}} {
		if sec.groups.Len() == 0 {
			continue
		}
		fmt.Fprintln(stdout, sec.title)
		for i := range sec.groups.Len() {
			k, v := sec.groups.At(i)
			domainInfo = append(domainInfo, k.(string))
			fmt.Fprintf(stdout, "  %s:\n", k)
			d.dump(v, 3, false)
			fmt.Fprintln(stdout)
		}
	}
	if len(domainInfo) > 0 {
		fmt.Fprintln(stdout, "Successful config (partial)")
		for _, dom := range domainInfo {
			if dom == checkconfig.GeneralErrors {
				continue
			}
			fmt.Fprintf(stdout, "  %s:\n", dom)
			v, _ := res.Components.GetStr(dom)
			d.dump(v, 3, false)
		}
	}
	return code
}

// total is total_errors: as in HA, the attached configs count too.
func total(groups *pyval.Dict) int64 {
	var n int64
	for i := range groups.Len() {
		_, v := groups.At(i)
		n += int64(len(v.(*pyval.List).Items))
	}
	return n
}

// dumper is dump_dict with line_info: a friendly print of a config.
type dumper struct {
	w   io.Writer
	cfg *config.Config
}

func (d *dumper) source(p hayaml.Pos, ok bool) string {
	if !ok {
		return "?"
	}
	return "[source " + p.File + ":" + strconv.Itoa(p.Line) + "]"
}

func (d *dumper) refs() *hayaml.Refs {
	if d.cfg == nil {
		return hayaml.NewRefs()
	}
	return d.cfg.Refs
}

// print is Python's print: the arguments joined by spaces.
func (d *dumper) print(args ...string) { fmt.Fprintln(d.w, strings.Join(args, " ")) }

func (d *dumper) dump(layer any, indent int, listi bool) {
	indentStr := strings.Repeat(" ", indent)
	_, isList := layer.(*pyval.List)
	if listi || isList {
		indentStr = indentStr[:len(indentStr)-1] + "-"
	}
	switch x := layer.(type) {
	case *pyval.Dict:
		type kv struct{ k, v any }
		items := make([]kv, x.Len())
		for i := range x.Len() {
			items[i].k, items[i].v = x.At(i)
		}
		sortKey := func(k any) string {
			s := strings.ToLower(pyval.Str(k))
			if s == "platform" {
				return "0"
			}
			return s
		}
		slices.SortStableFunc(items, func(a, b kv) int { return strings.Compare(sortKey(a.k), sortKey(b.k)) })
		for _, it := range items {
			switch it.v.(type) {
			case *pyval.Dict, *pyval.List:
				p, ok := d.refs().Of(it.v)
				d.print(indentStr, pyval.Str(it.k)+":", d.source(p, ok))
				d.dump(it.v, indent+2, false)
			default:
				p, ok := d.refs().Key(x, it.k)
				d.print(indentStr, pyval.Str(it.k)+":", pyval.Str(it.v), d.source(p, ok))
			}
			indentStr = strings.Repeat(" ", indent)
		}
	case *pyval.List:
		for _, it := range x.Items {
			if _, ok := it.(*pyval.Dict); ok {
				d.dump(it, indent+2, true)
			} else {
				d.print(" ", indentStr, pyval.Str(it))
			}
		}
	}
}
