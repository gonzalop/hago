package wsapi

import (
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func (a *API) handleGetTriggersForTarget(c *Conn, m *Msg) error {
	target, _ := m.Get("target").(*pyval.Dict)
	eg, _ := m.Get("expand_group").(bool)
	c.SendResult(m.ID, a.componentsForTarget(c.Hass, target, eg, a.TriggerDescriptions()))
	return nil
}

func (a *API) handleGetConditionsForTarget(c *Conn, m *Msg) error {
	target, _ := m.Get("target").(*pyval.Dict)
	eg, _ := m.Get("expand_group").(bool)
	c.SendResult(m.ID, a.componentsForTarget(c.Hass, target, eg, a.ConditionDescriptions()))
	return nil
}

func (a *API) handleGetServicesForTarget(c *Conn, m *Msg) error {
	target, _ := m.Get("target").(*pyval.Dict)
	eg, _ := m.Get("expand_group").(bool)
	c.SendResult(m.ID, a.componentsForTarget(c.Hass, target, eg, flattenServiceDescriptions(ServiceDescriptions(c.Hass))))
	return nil
}

func flattenServiceDescriptions(services *pyval.Dict) *pyval.Dict {
	out := pyval.NewDict()
	if services == nil {
		return out
	}
	for i := range services.Len() {
		domK, domV := services.At(i)
		dom, ok := domK.(string)
		if !ok {
			continue
		}
		domDict, ok := domV.(*pyval.Dict)
		if !ok || domDict == nil {
			continue
		}
		for j := range domDict.Len() {
			svcK, svcV := domDict.At(j)
			svc, ok := svcK.(string)
			if !ok {
				continue
			}
			_ = out.Set(dom+"."+svc, svcV)
		}
	}
	return out
}

type targetEntityFilter struct {
	integration       string
	domains           map[string]bool
	deviceClasses     map[string]bool
	supportedFeatures []int64
}

func (f *targetEntityFilter) matches(h *core.Hass, er *registry.EntityRegistry, entityID, domain, integration string) bool {
	if f.integration != "" && integration != f.integration {
		return false
	}
	if len(f.domains) > 0 && !f.domains[domain] {
		return false
	}
	if len(f.deviceClasses) > 0 {
		dc, err := entity.GetDeviceClass(h, er, entityID)
		if err != nil || dc == nil || !f.deviceClasses[*dc] {
			return false
		}
	}
	if len(f.supportedFeatures) > 0 {
		sf, err := entity.GetSupportedFeatures(h, er, entityID)
		if err != nil {
			return false
		}
		matched := false
		for _, feat := range f.supportedFeatures {
			if sf&feat == feat {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

type targetComponentMatcher struct {
	component           string
	filters             []targetEntityFilter
	primaryEntitiesOnly bool
}

func (m *targetComponentMatcher) matches(h *core.Hass, er *registry.EntityRegistry, entityID, domain, integration string, checkCategory bool) bool {
	if checkCategory && m.primaryEntitiesOnly && er != nil {
		if entry := er.Get(entityID); entry != nil && entry.EntityCategory != nil {
			return false
		}
	}
	if len(m.filters) == 0 {
		return true
	}
	for i := range m.filters {
		if m.filters[i].matches(h, er, entityID, domain, integration) {
			return true
		}
	}
	return false
}

func (a *API) componentsForTarget(h *core.Hass, target *pyval.Dict, expandGroup bool, descriptions *pyval.Dict) *pyval.List {
	out := pyval.NewList()
	if a.entities == nil || descriptions == nil {
		return out
	}

	sel := a.entities.ExtractReferenced(entity.NewTargetSelection(target), expandGroup, false)
	if len(sel.Referenced) == 0 && len(sel.IndirectlyReferenced) == 0 {
		return out
	}

	byDomain := map[string][]*targetComponentMatcher{}
	var anyDomain []*targetComponentMatcher
	total := 0

	for i := range descriptions.Len() {
		compK, descV := descriptions.At(i)
		comp, ok := compK.(string)
		if !ok {
			continue
		}
		desc, ok := descV.(*pyval.Dict)
		if !ok || desc == nil {
			continue
		}
		targetV, hasTarget := desc.GetStr("target")
		if !hasTarget || targetV == nil {
			continue
		}
		targetDict, ok := targetV.(*pyval.Dict)
		if !ok || targetDict == nil {
			continue
		}

		matcher := &targetComponentMatcher{
			component:           comp,
			primaryEntitiesOnly: true,
		}
		if po, ok := targetDict.GetStr("primary_entities_only"); ok {
			if b, ok := po.(bool); ok {
				matcher.primaryEntitiesOnly = b
			}
		}

		entFilters := dictList(targetDict, "entity")
		domains := map[string]bool{}
		hasWildcard := len(entFilters) == 0
		for _, ef := range entFilters {
			f := targetEntityFilter{
				domains:       strSet(ef, "domain"),
				deviceClasses: strSet(ef, "device_class"),
			}
			if integ, ok := ef.GetStr("integration"); ok {
				if s, ok := integ.(string); ok {
					f.integration = s
				}
			}
			if sf, ok := ef.GetStr("supported_features"); ok {
				f.supportedFeatures = int64Slice(sf)
			}
			matcher.filters = append(matcher.filters, f)

			if len(f.domains) == 0 && f.integration == "" {
				hasWildcard = true
			} else {
				if f.integration != "" {
					domains[f.integration] = true
				}
				for d := range f.domains {
					domains[d] = true
				}
			}
		}
		if hasWildcard {
			anyDomain = append(anyDomain, matcher)
		}
		for d := range domains {
			byDomain[d] = append(byDomain[d], matcher)
		}
		total++
	}

	if total == 0 {
		return out
	}

	var er *registry.EntityRegistry
	if reg := a.entities.Registries(); reg != nil {
		er = reg.Entities
	}
	_, srcs := a.entities.Sources()
	matched := map[string]bool{}

	matchSet := func(ids entity.IDSet, checkCategory bool) {
		for entityID := range ids {
			if len(matched) == total {
				return
			}
			src, ok := srcs[entityID]
			if !ok {
				continue
			}
			entDomain, _, _ := strings.Cut(entityID, ".")
			entIntegration := src.Domain
			for _, list := range [][]*targetComponentMatcher{byDomain[entDomain], byDomain[entIntegration], anyDomain} {
				for _, m := range list {
					if matched[m.component] {
						continue
					}
					if m.matches(h, er, entityID, entDomain, entIntegration, checkCategory) {
						matched[m.component] = true
					}
				}
			}
		}
	}

	matchSet(sel.Referenced, false)
	matchSet(sel.IndirectlyReferenced, true)

	res := make([]string, 0, len(matched))
	for k := range matched {
		res = append(res, k)
	}
	sort.Strings(res)
	for _, k := range res {
		out.Items = append(out.Items, k)
	}
	return out
}

func dictList(d *pyval.Dict, key string) []*pyval.Dict {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	if one, ok := v.(*pyval.Dict); ok {
		return []*pyval.Dict{one}
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]*pyval.Dict, 0, len(l.Items))
	for _, item := range l.Items {
		if dd, ok := item.(*pyval.Dict); ok && dd != nil {
			out = append(out, dd)
		}
	}
	return out
}

func strSet(d *pyval.Dict, key string) map[string]bool {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		return map[string]bool{s: true}
	}
	l, ok := v.(*pyval.List)
	if !ok || len(l.Items) == 0 {
		return nil
	}
	out := make(map[string]bool, len(l.Items))
	for _, item := range l.Items {
		if s, ok := item.(string); ok {
			out[s] = true
		}
	}
	return out
}

func int64Slice(v any) []int64 {
	if v == nil {
		return nil
	}
	if n, ok := v.(int64); ok {
		return []int64{n}
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(l.Items))
	for _, item := range l.Items {
		if n, ok := item.(int64); ok {
			out = append(out, n)
		}
	}
	return out
}
