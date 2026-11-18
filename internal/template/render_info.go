package template

import (
	"strings"
	"time"
)

// Rate limits of templates that iterate all states or a domain
// (ALL_STATES_RATE_LIMIT, DOMAIN_STATES_RATE_LIMIT).
const (
	AllStatesRateLimit    = 60 * time.Second
	DomainStatesRateLimit = time.Second
)

// RenderInfo is what a render depended on (helpers/template/render_info.py):
// the entities and domains it read, whether it iterated all states or
// read the clock.
type RenderInfo struct {
	HasTime bool
	// AllStates is set by iterating states; AllStatesLifecycle by len(states).
	AllStates          bool
	AllStatesLifecycle bool
	Entities           map[string]bool
	Domains            map[string]bool
	DomainsLifecycle   map[string]bool
	// RateLimit is the minimum time between re-renders; 0 for none.
	RateLimit time.Duration
	IsStatic  bool
	// Result is the rendered value; Err the render error.
	Result any
	Err    error
}

// NewRenderInfo returns an empty RenderInfo ready to collect.
func NewRenderInfo() *RenderInfo {
	return &RenderInfo{Entities: map[string]bool{}, Domains: map[string]bool{}, DomainsLifecycle: map[string]bool{}}
}

// freeze is RenderInfo._freeze: it sets the default rate limit.
func (i *RenderInfo) freeze() {
	if i.RateLimit != 0 {
		return
	}
	if i.AllStates || i.Err != nil {
		i.RateLimit = AllStatesRateLimit
	} else if len(i.Domains) > 0 || len(i.DomainsLifecycle) > 0 {
		i.RateLimit = DomainStatesRateLimit
	}
}

// freezeStatic is RenderInfo._freeze_static.
func (i *RenderInfo) freezeStatic() {
	i.IsStatic = true
	i.AllStates = false
}

// Filter reports whether a state change of entityID should re-render the
// template (RenderInfo.filter).
func (i *RenderInfo) Filter(entityID string) bool {
	if i.Err != nil || i.AllStates {
		return true
	}
	if len(i.Domains) > 0 {
		domain, _, _ := strings.Cut(entityID, ".")
		return i.Domains[domain] || i.Entities[entityID]
	}
	return i.Entities[entityID]
}

// FilterLifecycle reports whether adding or removing entityID should
// re-render the template (RenderInfo.filter_lifecycle).
func (i *RenderInfo) FilterLifecycle(entityID string) bool {
	if i.Err != nil || i.AllStatesLifecycle {
		return true
	}
	domain, _, _ := strings.Cut(entityID, ".")
	return i.DomainsLifecycle[domain]
}

// usesTime records that the render read the clock (render_info.has_time).
func (r *Renderer) usesTime() {
	if r.Info != nil {
		r.Info.HasTime = true
	}
}

func (r *Renderer) collectEntity(entityID string) {
	if r.Info != nil {
		r.Info.Entities[entityID] = true
	}
}

func (r *Renderer) collectDomain(domain string, lifecycle bool) {
	if r.Info == nil {
		return
	}
	if lifecycle {
		r.Info.DomainsLifecycle[domain] = true
	} else {
		r.Info.Domains[domain] = true
	}
}

func (r *Renderer) collectAll(lifecycle bool) {
	if r.Info == nil {
		return
	}
	if lifecycle {
		r.Info.AllStatesLifecycle = true
	} else {
		r.Info.AllStates = true
	}
}
