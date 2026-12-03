package sidecar

import (
	"context"
	"errors"
	"strings"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/pyval"
)

type transKey struct {
	language string
	category string
	domain   string
}

type iconKey struct {
	category string
	domain   string
}

// HasActive reports whether at least one sidecar entry runtime is active.
func (s *Sidecar) HasActive() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries) > 0
}

func (s *Sidecar) activeRuntimes() []*EntryRuntime {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.entries) == 0 {
		return nil
	}
	out := make([]*EntryRuntime, 0, len(s.entries))
	for _, rt := range s.entries {
		out = append(out, rt)
	}
	return out
}

func (rt *EntryRuntime) clearMetadataCache() {
	rt.metaMu.Lock()
	rt.manifestCache = make(map[string]*pyval.Dict)
	rt.transCache = make(map[transKey]*pyval.Dict)
	rt.iconCache = make(map[iconKey]any)
	rt.metaMu.Unlock()
}

// Manifest resolves an integration manifest missing from hago's embedded
// metadata by querying active sidecar instances and caching the result.
func (s *Sidecar) Manifest(ctx context.Context, domain string) (*pyval.Dict, bool, error) {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return nil, false, nil
	}
	for _, rt := range s.activeRuntimes() {
		mf, ok, err := rt.manifest(ctx, domain)
		if err != nil {
			return nil, false, err
		}
		if ok && mf != nil {
			return mf, true, nil
		}
	}
	return nil, false, nil
}

func (rt *EntryRuntime) manifest(ctx context.Context, domain string) (*pyval.Dict, bool, error) {
	if !rt.filter.AllowDomain(domain) {
		return nil, false, nil
	}
	rt.metaMu.Lock()
	if rt.manifestCache == nil {
		rt.manifestCache = make(map[string]*pyval.Dict)
	}
	if cached, seen := rt.manifestCache[domain]; seen {
		rt.metaMu.Unlock()
		if cached == nil {
			return nil, false, nil
		}
		return cached.Copy(), true, nil
	}
	rt.metaMu.Unlock()

	raw, err := rt.client.Call(ctx, "manifest/get", map[string]any{"integration": domain})
	if err != nil {
		if he, ok := errors.AsType[*client.HAError](err); ok && (he.Code == "not_found" || isUnknownCommandErr(err)) {
			if he.Code == "not_found" {
				rt.metaMu.Lock()
				if rt.manifestCache == nil {
					rt.manifestCache = make(map[string]*pyval.Dict)
				}
				rt.manifestCache[domain] = nil
				rt.metaMu.Unlock()
			}
			return nil, false, nil
		}
		return nil, false, err
	}

	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, false, err
	}
	mf, ok := val.(*pyval.Dict)
	if !ok {
		return nil, false, nil
	}

	rt.metaMu.Lock()
	if rt.manifestCache == nil {
		rt.manifestCache = make(map[string]*pyval.Dict)
	}
	rt.manifestCache[domain] = mf.Copy()
	rt.metaMu.Unlock()
	return mf, true, nil
}

// Translations fetches and caches missing category translations from active
// sidecar instances for the requested integration domains.
func (s *Sidecar) Translations(ctx context.Context, language, category string, domains []string) (*pyval.Dict, error) {
	out := pyval.NewDict()
	if len(domains) == 0 {
		return out, nil
	}
	rts := s.activeRuntimes()
	if len(rts) == 0 {
		return out, nil
	}
	res, err := rts[0].translations(ctx, language, category, domains)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (rt *EntryRuntime) translations(ctx context.Context, language, category string, domains []string) (*pyval.Dict, error) {
	out := pyval.NewDict()
	var uncached []string
	seen := make(map[string]bool, len(domains))

	rt.metaMu.Lock()
	if rt.transCache == nil {
		rt.transCache = make(map[transKey]*pyval.Dict)
	}
	for _, d := range domains {
		if d == "" || seen[d] || !rt.filter.AllowDomain(d) {
			continue
		}
		seen[d] = true
		k := transKey{language: language, category: category, domain: d}
		if cached, ok := rt.transCache[k]; ok {
			copyDictInto(out, cached)
		} else {
			uncached = append(uncached, d)
		}
	}
	rt.metaMu.Unlock()

	if len(uncached) == 0 {
		return out, nil
	}

	raw, err := rt.client.Call(ctx, "frontend/get_translations", map[string]any{
		"language":    language,
		"category":    category,
		"integration": uncached,
	})
	if err != nil {
		if isUnknownCommandErr(err) {
			return out, nil
		}
		return nil, err
	}

	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	root, _ := val.(*pyval.Dict)
	var resources *pyval.Dict
	if root != nil {
		if rVal, ok := root.GetStr("resources"); ok {
			resources, _ = rVal.(*pyval.Dict)
		}
	}

	perDomain := make(map[string]*pyval.Dict, len(uncached))
	for _, d := range uncached {
		perDomain[d] = pyval.NewDict()
	}
	if resources != nil {
		for i := range resources.Len() {
			kAny, v := resources.At(i)
			kStr, ok := kAny.(string)
			if !ok {
				continue
			}
			rest, hasPrefix := strings.CutPrefix(kStr, "component.")
			if !hasPrefix {
				continue
			}
			dom, after, hasDot := strings.Cut(rest, ".")
			if !hasDot {
				continue
			}
			if after != category && !strings.HasPrefix(after, category+".") {
				continue
			}
			if bucket := perDomain[dom]; bucket != nil {
				_ = bucket.Set(kStr, v)
			}
		}
	}

	rt.metaMu.Lock()
	if rt.transCache == nil {
		rt.transCache = make(map[transKey]*pyval.Dict)
	}
	for _, d := range uncached {
		bucket := perDomain[d]
		rt.transCache[transKey{language: language, category: category, domain: d}] = bucket.Copy()
		copyDictInto(out, bucket)
	}
	rt.metaMu.Unlock()

	return out, nil
}

// Icons fetches and caches missing category icons from active sidecar
// instances for the requested integration domains.
func (s *Sidecar) Icons(ctx context.Context, category string, domains []string) (*pyval.Dict, error) {
	out := pyval.NewDict()
	if len(domains) == 0 {
		return out, nil
	}
	rts := s.activeRuntimes()
	if len(rts) == 0 {
		return out, nil
	}
	return rts[0].icons(ctx, category, domains)
}

func (rt *EntryRuntime) icons(ctx context.Context, category string, domains []string) (*pyval.Dict, error) {
	out := pyval.NewDict()
	var uncached []string
	seen := make(map[string]bool, len(domains))

	rt.metaMu.Lock()
	if rt.iconCache == nil {
		rt.iconCache = make(map[iconKey]any)
	}
	for _, d := range domains {
		if d == "" || seen[d] || !rt.filter.AllowDomain(d) {
			continue
		}
		seen[d] = true
		k := iconKey{category: category, domain: d}
		if cached, ok := rt.iconCache[k]; ok {
			if cached != nil {
				_ = out.Set(d, copyPyVal(cached))
			}
		} else {
			uncached = append(uncached, d)
		}
	}
	rt.metaMu.Unlock()

	if len(uncached) == 0 {
		return out, nil
	}

	raw, err := rt.client.Call(ctx, "frontend/get_icons", map[string]any{
		"category":    category,
		"integration": uncached,
	})
	if err != nil {
		if isUnknownCommandErr(err) {
			return out, nil
		}
		return nil, err
	}

	val, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, err
	}
	root, _ := val.(*pyval.Dict)
	var resources *pyval.Dict
	if root != nil {
		if rVal, ok := root.GetStr("resources"); ok {
			resources, _ = rVal.(*pyval.Dict)
		}
	}

	rt.metaMu.Lock()
	if rt.iconCache == nil {
		rt.iconCache = make(map[iconKey]any)
	}
	for _, d := range uncached {
		var iconVal any
		if resources != nil {
			iconVal, _ = resources.GetStr(d)
		}
		k := iconKey{category: category, domain: d}
		if iconVal != nil {
			rt.iconCache[k] = copyPyVal(iconVal)
			_ = out.Set(d, copyPyVal(iconVal))
		} else {
			rt.iconCache[k] = nil
		}
	}
	rt.metaMu.Unlock()

	return out, nil
}

// CustomIntegrationDescriptions queries active sidecars for their custom
// integration and helper descriptions, filtering out domains excluded by the
// sidecar's domain filter (e.g. native hago integrations).
func (s *Sidecar) CustomIntegrationDescriptions(ctx context.Context) (*pyval.Dict, error) {
	integrations := pyval.NewDict()
	helpers := pyval.NewDict()
	for _, rt := range s.activeRuntimes() {
		raw, err := rt.client.Call(ctx, "integration/descriptions", nil)
		if err != nil {
			continue
		}
		val, err := pyval.FromJSON(raw)
		if err != nil {
			continue
		}
		root, ok := val.(*pyval.Dict)
		if !ok {
			continue
		}
		customVal, ok := root.GetStr("custom")
		if !ok {
			continue
		}
		custom, ok := customVal.(*pyval.Dict)
		if !ok {
			continue
		}
		mergeAllowed := func(dst *pyval.Dict, key string) {
			subVal, ok := custom.GetStr(key)
			if !ok {
				return
			}
			sub, ok := subVal.(*pyval.Dict)
			if !ok {
				return
			}
			for i := range sub.Len() {
				k, v := sub.At(i)
				dom, ok := k.(string)
				if !ok || !rt.filter.AllowDomain(dom) {
					continue
				}
				if _, exists := dst.GetStr(dom); !exists {
					_ = dst.Set(dom, copyPyVal(v))
				}
			}
		}
		mergeAllowed(integrations, "integration")
		mergeAllowed(helpers, "helper")
	}
	return pyval.DictOf("integration", integrations, "helper", helpers), nil
}

func copyDictInto(dst, src *pyval.Dict) {
	if dst == nil || src == nil {
		return
	}
	for i := range src.Len() {
		k, v := src.At(i)
		_ = dst.Set(k, copyPyVal(v))
	}
}

func copyPyVal(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		return x.Copy()
	case *pyval.List:
		out := pyval.NewList()
		out.Items = make([]any, len(x.Items))
		for i, item := range x.Items {
			out.Items[i] = copyPyVal(item)
		}
		return out
	default:
		return v
	}
}
