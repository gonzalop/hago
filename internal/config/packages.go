package config

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// listMerge are the integrations whose package sections merge as lists
// besides the entity platforms: config platforms with PACKAGE_MERGE_HINT
// "list" and CONFIG_SCHEMAs that _identify_config_schema calls "list".
//
// shortcut: for integrations hago does not implement, HA reads the hint
// from the integration's module; here only entity platforms (which have a
// PLATFORM_SCHEMA) merge as lists.
var listMerge = map[string]bool{"automation": true, "person": true, "template": true, "zone": true}

func mergeList(domain string) bool {
	return listMerge[domain] || slices.Contains(metadata.EntityPlatforms, domain)
}

// mergePackages is the package step of async_hass_config_yaml.
func (c *Config) mergePackages(log *slog.Logger) error {
	core, ok := c.Data.GetStr("homeassistant")
	if !ok {
		return nil
	}
	coreConf, ok := core.(*pyval.Dict)
	if !ok {
		return errors.New("'homeassistant' section is not a dictionary")
	}
	packages, ok := coreConf.GetStr("packages")
	if !ok {
		return nil
	}
	logErr := func(name, _ any, msg string) {
		prefix := "Setup of package '" + pyval.Str(name) + "'"
		if p, ok := c.findAnnotation([]any{"homeassistant", "packages", name}); ok {
			prefix += c.at(p)
		}
		log.Error(prefix + " failed: " + msg)
	}
	if err := c.MergePackagesConfig(packages, logErr); err != nil {
		var iv *schema.Invalid
		if !errors.As(err, &iv) {
			return err
		}
		suffix := ""
		if p, ok := c.findAnnotation(append([]any{"homeassistant", "packages"}, iv.Path...)); ok {
			suffix = c.at(p)
		}
		log.Error("Invalid package configuration 'packages'" + suffix + ": " + iv.Error())
		_ = coreConf.Set("packages", pyval.NewDict())
	}
	return nil
}

func (c *Config) at(p hayaml.Pos) string {
	return " at " + c.rel(p.File) + ", line " + strconv.Itoa(p.Line)
}

// MergePackagesConfig is merge_packages_config: the packages merge into
// c.Data. pkgErr is _log_pkg_error, given the package name, the
// integration key (nil for the whole package) and the message. A
// *schema.Invalid error means packages itself is invalid.
func (c *Config) MergePackagesConfig(packages any, pkgErr func(name, comp any, msg string)) error {
	pkgs, ok := packages.(*pyval.Dict)
	if !ok {
		return schema.Errorf("expected a mapping")
	}
	for i := range pkgs.Len() {
		k, v := pkgs.At(i)
		switch v.(type) {
		case *pyval.Dict, *pyval.List:
		default:
			return &schema.Invalid{Msg: "expected dict or list", Path: []any{k}}
		}
	}
	var invalid []any
	for i := range pkgs.Len() {
		name, v := pkgs.At(i)
		if err := validatePackage(name, v); err != nil {
			pkgErr(name, nil, fmt.Sprintf("Invalid package definition '%s': %s. Package will not be initialized", pyval.Str(name), err))
			invalid = append(invalid, name)
			continue
		}
		pack := v.(*pyval.Dict)
		for j := range pack.Len() {
			comp, conf := pack.At(j)
			if comp == "homeassistant" {
				continue
			}
			if !validDomainKey(comp) {
				pkgErr(name, comp, "Invalid domain '"+pyval.Str(comp)+"'")
				continue
			}
			key := comp.(string)
			domain := DomainOf(key)
			if !metadata.Integration(domain) {
				pkgErr(name, comp, "Integration '"+domain+"' not found.")
				continue
			}
			if mergeList(domain) {
				main, _ := c.Data.GetStr(key)
				_ = c.setNew(c.Data, key, c.joinLists(c.Data, key, main, pack, key, conf), pack)
				continue
			}
			if conf == nil {
				conf = pyval.NewDict()
			}
			compConf, ok := conf.(*pyval.Dict)
			if !ok {
				pkgErr(name, comp, "integration '"+key+"' cannot be merged, expected a dict")
				continue
			}
			main, ok := c.Data.GetStr(key)
			if !ok || main == nil {
				main = pyval.NewDict()
				_ = c.setNew(c.Data, key, main, pack)
			}
			mainConf, ok := main.(*pyval.Dict)
			if !ok {
				pkgErr(name, comp, "integration '"+key+"' cannot be merged, dict expected in main config")
				continue
			}
			dup, err := c.recursiveMerge(mainConf, compConf)
			if err != nil {
				return &schema.Raise{Err: err}
			}
			if dup != nil {
				pkgErr(name, comp, "integration '"+key+"' has duplicate key '"+pyval.Str(dup)+"'")
			}
		}
	}
	for _, name := range invalid {
		pkgs.Delete(name)
	}
	return nil
}

// validatePackage is _validate_package_definition.
func validatePackage(name, conf any) error {
	if _, err := schema.Slug(name); err != nil {
		return err
	}
	d, ok := conf.(*pyval.Dict)
	if !ok {
		return schema.Errorf("expected a mapping")
	}
	for i := range d.Len() {
		k, v := d.At(i)
		switch v.(type) {
		case nil, *pyval.Dict, *pyval.List:
		default:
			return &schema.Invalid{Msg: "expected dict or list or None", Path: []any{k}}
		}
	}
	return nil
}

// DomainOf is the domain of a valid domain key (cv.domain_key).
func DomainOf(key string) string {
	for i := range len(key) {
		if key[i] == ' ' {
			return key[:i]
		}
	}
	return key
}

// recursiveMerge is _recursive_merge: it returns a duplicate key, or nil.
// As in HA, a duplicate found in a nested dict is lost when a later key of
// the same dict merges cleanly.
func (c *Config) recursiveMerge(conf, pack *pyval.Dict) (any, error) {
	var dup any
	for i := range pack.Len() {
		k, v := pack.At(i)
		cur, _ := conf.Get(k)
		switch x := v.(type) {
		case *pyval.Dict:
			if x.Len() == 0 {
				continue
			}
			if cur == nil {
				cur = pyval.NewDict()
				if err := c.setNew(conf, k, cur, pack); err != nil {
					return nil, err
				}
			}
			d, ok := cur.(*pyval.Dict)
			if !ok {
				return nil, fmt.Errorf("cannot merge package key '%s' into %s", pyval.Str(k), pyval.TypeName(cur))
			}
			var err error
			if dup, err = c.recursiveMerge(d, x); err != nil {
				return nil, err
			}
		case *pyval.List:
			if err := c.setNew(conf, k, c.joinLists(conf, k, cur, pack, k, v), pack); err != nil {
				return nil, err
			}
		default:
			if cur != nil {
				return k, nil
			}
			if err := c.setNew(conf, k, v, pack); err != nil {
				return nil, err
			}
			if p, ok := c.Refs.Item(pack, k); ok {
				c.Refs.SetItem(conf, k, p)
			}
		}
	}
	return dup, nil
}

// setNew sets d[k] = v; a key new to d brings its annotation from src.
func (c *Config) setNew(d *pyval.Dict, k, v any, src *pyval.Dict) error {
	if _, ok := d.Get(k); !ok {
		if p, ok := c.Refs.Key(src, k); ok {
			c.Refs.SetKey(d, k.(string), p)
		}
	}
	return d.Set(k, v)
}

// joinLists is cv.remove_falsy(ensure_list(a) + ensure_list(b)), where a
// is parentA[keyA] and b is parentB[keyB]; strings keep their annotations.
func (c *Config) joinLists(parentA *pyval.Dict, keyA, a any, parentB *pyval.Dict, keyB, b any) *pyval.List {
	out := pyval.NewList()
	add := func(parent, k, v any) {
		if !pyval.Truthy(v) {
			return
		}
		if p, ok := c.Refs.Item(parent, k); ok {
			c.Refs.SetItem(out, int64(len(out.Items)), p)
		}
		out.Items = append(out.Items, v)
	}
	for _, src := range []struct {
		parent *pyval.Dict
		k, v   any
	}{{parentA, keyA, a}, {parentB, keyB, b}} {
		switch x := src.v.(type) {
		case nil:
		case *pyval.List:
			for i, item := range x.Items {
				add(x, int64(i), item)
			}
		default:
			add(src.parent, src.k, x)
		}
	}
	return out
}
