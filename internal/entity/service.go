package entity

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// ServiceFunc handles an entity service for one entity. The call's data
// has the target fields removed (remove_entity_service_fields). The
// response is the entity's part of the response data (nil for none).
type ServiceFunc func(ctx context.Context, e Entity, call *core.ServiceCall) (any, error)

// BatchedServiceFunc handles an entity service once for all targeted
// entities.
type BatchedServiceFunc func(ctx context.Context, entities []Entity, call *core.ServiceCall) (*pyval.Dict, error)

// ServiceProxy may be implemented by entities (such as sidecar proxy entities)
// whose entity service calls are forwarded remotely instead of running the
// local ServiceFunc/Batched handler.
type ServiceProxy interface {
	ProxyEntityService(ctx context.Context, targets []Entity, call *core.ServiceCall) (*pyval.Dict, error)
}

// Service describes an entity service (async_register_entity_service).
type Service struct {
	// Fields are the service's own fields; Extra is the policy for
	// unknown keys. Target fields are always accepted.
	Fields []schema.Field
	Extra  schema.Extra
	// Validate, when set, checks the validated data as a whole (the
	// validators that follow make_entity_service_schema in an All).
	Validate func(*pyval.Dict) (*pyval.Dict, error)
	// Before, when set, checks the raw data before the schema (the
	// validators that precede make_entity_service_schema in an All).
	Before schema.Validator
	// RequiredFeatures: an entity qualifies when its supported_features
	// contain all bits of at least one element.
	RequiredFeatures []int64
	// DeviceClasses, when non-nil, restricts the service to these device
	// classes (a nil element matches no device class).
	DeviceClasses    []*string
	SupportsResponse core.SupportsResponse
	// AdminOnly refuses calls from users that are not admins.
	AdminOnly bool
	// RawData passes Func the call data with the target fields, as HA
	// does for a service function (not a method name).
	RawData bool
	Func    ServiceFunc
	Batched BatchedServiceFunc
}

// entityServiceFieldKeys is cv.ENTITY_SERVICE_FIELDS' keys.
var entityServiceFieldKeys = []string{KeyEntityID, KeyDeviceID, KeyAreaID, KeyFloorID, KeyLabelID, KeyExclude}

func removeEntityServiceFields(d *pyval.Dict) *pyval.Dict {
	out := pyval.NewDict()
	for i := range d.Len() {
		k, v := d.At(i)
		if ks, _ := k.(string); slices.Contains(entityServiceFieldKeys, ks) {
			continue
		}
		_ = out.Set(k, v)
	}
	return out
}

func (m *Manager) registerEntityService(domain, name string, entities func() []Entity, s Service) {
	if s.SupportsResponse == "" {
		s.SupportsResponse = core.ResponseNone
	}
	sch := ServiceSchema(s.Fields, s.Extra)
	if s.Before != nil {
		base := sch
		sch = func(data *pyval.Dict) (*pyval.Dict, error) {
			if _, err := s.Before(data); err != nil {
				return nil, err
			}
			return base(data)
		}
	}
	if s.Validate != nil {
		base := sch
		sch = func(data *pyval.Dict) (*pyval.Dict, error) {
			out, err := base(data)
			if err != nil {
				return nil, err
			}
			return s.Validate(out)
		}
	}
	m.hass.Services.Register(domain, name, &core.Service{
		Schema:           sch,
		SupportsResponse: s.SupportsResponse,
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			return m.entityServiceCall(ctx, entities, s, call)
		},
	})
}

// RegisterEntityService registers a service on the component's domain
// that runs on the targeted entities of the domain.
func (c *Component) RegisterEntityService(name string, s Service) {
	c.m.registerEntityService(c.domain, name, c.Entities, s)
}

// RegisterEntityService registers a service on the platform's integration
// domain for its entities in this entity domain (shared by all platforms
// of the integration; registered once).
func (p *Platform) RegisterEntityService(name string, s Service) {
	if p.hass.Services.Has(p.data.PlatformName, name) {
		return
	}
	k := [2]string{p.data.Domain, p.data.PlatformName}
	m := p.m
	m.registerEntityService(p.data.PlatformName, name, func() []Entity {
		m.mu.Lock()
		defer m.mu.Unlock()
		out := make([]Entity, 0, len(m.domainPlatforms[k]))
		for _, e := range m.domainPlatforms[k] {
			out = append(out, e)
		}
		return out
	}, s)
}

// resolveEntities is _resolve_entity_service_call_entities.
func (m *Manager) resolveEntities(entities func() []Entity, s Service, call *core.ServiceCall) ([]Entity, error) {
	control, err := m.checkUser(s, call)
	if err != nil {
		return nil, err
	}
	data := call.Data
	if data == nil {
		data = pyval.NewDict()
	}
	v, _ := data.GetStr(KeyEntityID)
	targetAll := v == MatchAll
	candidates := entities()
	sortByAdd(candidates)

	var ref *SelectedEntities
	if !targetAll {
		ref = m.ExtractReferenced(NewTargetSelection(data), true, true)
		all := ref.All()
		// _get_permissible_entity_candidates: every referenced entity must
		// be controllable (sorted here; HA walks a set).
		if control != nil {
			for _, id := range slices.Sorted(maps.Keys(all)) {
				if !control(id) {
					return nil, &core.Unauthorized{Context: call.Context, EntityID: id, Permission: policyControl}
				}
			}
		}
		candidates = slices.DeleteFunc(candidates, func(e Entity) bool {
			_, ok := all[e.EntityBase().EntityID()]
			return !ok
		})
	}
	if targetAll && control != nil {
		// Targeting all selects the entities the user may control.
		candidates = slices.DeleteFunc(candidates, func(e Entity) bool { return !control(e.EntityBase().EntityID()) })
	}
	candidates = slices.DeleteFunc(candidates, func(e Entity) bool { return !available(e) })
	if targetAll {
		if excluded := m.ExtractExcluded(NewTargetSelection(data), true); len(excluded) > 0 {
			candidates = slices.DeleteFunc(candidates, func(e Entity) bool {
				_, ex := excluded[e.EntityBase().EntityID()]
				return ex
			})
		}
	} else {
		missing := maps.Clone(ref.Referenced)
		for _, e := range candidates {
			delete(missing, e.EntityBase().EntityID())
		}
		ref.LogMissing(missing, m.log)
	}

	var out []Entity
	for _, e := range candidates {
		id := e.EntityBase().EntityID()
		explicit := false
		if ref != nil {
			_, explicit = ref.Referenced[id]
		}
		b := e.EntityBase()
		b.attrMu.Lock()
		dc, sf := e.DeviceClass(), e.SupportedFeatures()
		b.attrMu.Unlock()
		if s.DeviceClasses != nil && !slices.ContainsFunc(s.DeviceClasses, func(c *string) bool { return pyval.PtrEqual(c, dc) }) {
			if explicit {
				return nil, notSupported(call, id)
			}
			continue
		}
		if s.RequiredFeatures != nil && (sf == nil || !slices.ContainsFunc(s.RequiredFeatures, func(f int64) bool { return *sf&f == f })) {
			if explicit {
				return nil, notSupported(call, id)
			}
			continue
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		if call.ReturnResponse {
			return nil, &core.HomeAssistantError{Msg: "Service call requested response data but did not match any entities"}
		}
		return nil, nil
	}
	return out, nil
}

func notSupported(call *core.ServiceCall, entityID string) error {
	return &core.ServiceValidationError{
		TranslationDomain: "homeassistant",
		TranslationKey:    "service_not_supported",
		Placeholders:      map[string]string{"domain": call.Domain, "service": call.Service, "entity_id": entityID},
	}
}

// UserLookup finds the user of an entity service call by id: whether it
// exists, whether it is an admin, and (for a non-admin) whether it may
// control an entity (check_entity with POLICY_CONTROL).
type UserLookup func(userID string) (found, admin bool, control func(entityID string) bool)

// policyControl is POLICY_CONTROL, the permission Unauthorized names.
const policyControl = "control"

// SetUserLookup sets how entity service calls find their user; without it
// calls are not checked.
func (m *Manager) SetUserLookup(f UserLookup) {
	m.mu.Lock()
	m.users = f
	m.mu.Unlock()
}

// Templates is the template engine entity services use: Check is
// cv.template's compile check and Render Template.async_render.
type Templates struct {
	Check  func(src string) error
	Render func(src string) (any, error)
}

// SetTemplates sets the template engine of entity services.
func (m *Manager) SetTemplates(t Templates) {
	m.mu.Lock()
	m.templates = t
	m.mu.Unlock()
}

// Templates returns the template engine of entity services; its funcs are
// nil before SetTemplates.
func (m *Manager) Templates() Templates {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.templates
}

// IsAllowedPath is hass.config.is_allowed_path; false without the option.
func (m *Manager) IsAllowedPath(path string) bool {
	return m.opts.IsAllowedPath != nil && m.opts.IsAllowedPath(path)
}

// checkUser raises UnknownUser for a call from a user that does not exist
// and Unauthorized for an admin-only service called by a non-admin. For
// another non-admin it returns the user's control check (entity_perms);
// nil means every entity may be controlled.
func (m *Manager) checkUser(s Service, call *core.ServiceCall) (func(string) bool, error) {
	m.mu.Lock()
	users := m.users
	m.mu.Unlock()
	if users == nil || call.Context == nil || call.Context.UserID == "" {
		return nil, nil
	}
	found, admin, control := users(call.Context.UserID)
	if !found {
		return nil, &core.Unauthorized{Context: call.Context, UserID: call.Context.UserID} // UnknownUser
	}
	if admin {
		return nil, nil
	}
	if s.AdminOnly {
		return nil, &core.Unauthorized{Context: call.Context}
	}
	return control, nil
}

// entityServiceCall is entity_service_call / batched_entity_service_call.
func (m *Manager) entityServiceCall(ctx context.Context, entities func() []Entity, s Service, call *core.ServiceCall) (*pyval.Dict, error) {
	targets, err := m.resolveEntities(entities, s, call)
	if err != nil || targets == nil {
		return nil, err
	}
	var native, proxied []Entity
	for _, e := range targets {
		if _, ok := e.(ServiceProxy); ok {
			proxied = append(proxied, e)
		} else {
			native = append(native, e)
		}
	}

	stripped := *call
	if !s.RawData {
		stripped.Data = removeEntityServiceFields(call.Data)
	}
	runNative := func() (*pyval.Dict, error) {
		if s.Batched != nil {
			resp, err := s.Batched(ctx, native, &stripped)
			if !call.ReturnResponse {
				return nil, err
			}
			return resp, err
		}
		resp, err := handleEntityCalls(ctx, native, s.Func, &stripped)
		if err != nil || !call.ReturnResponse {
			return nil, err
		}
		return resp, nil
	}
	if len(proxied) == 0 {
		return runNative()
	}

	proxyCall := *call
	proxyCall.Data = removeEntityServiceFields(call.Data)
	proxy := proxied[0].(ServiceProxy)
	if len(native) == 0 {
		resp, err := proxy.ProxyEntityService(ctx, proxied, &proxyCall)
		if err != nil || !call.ReturnResponse {
			return nil, err
		}
		return resp, nil
	}

	var (
		nativeResp, proxyResp *pyval.Dict
		nativeErr, proxyErr   error
		wg                    sync.WaitGroup
	)
	wg.Go(func() { nativeResp, nativeErr = runNative() })
	wg.Go(func() { proxyResp, proxyErr = proxy.ProxyEntityService(ctx, proxied, &proxyCall) })
	wg.Wait()
	if nativeErr != nil {
		return nil, nativeErr
	}
	if proxyErr != nil {
		return nil, proxyErr
	}
	if !call.ReturnResponse {
		return nil, nil
	}
	return mergeEntityServiceResponses(targets, nativeResp, proxyResp), nil
}

func mergeEntityServiceResponses(targets []Entity, nativeResp, proxyResp *pyval.Dict) *pyval.Dict {
	out := pyval.NewDict()
	seen := make(map[string]bool, len(targets))
	for _, e := range targets {
		id := e.EntityBase().EntityID()
		if seen[id] {
			continue
		}
		if proxyResp != nil {
			if v, ok := proxyResp.GetStr(id); ok {
				_ = out.Set(id, v)
				seen[id] = true
				continue
			}
		}
		if nativeResp != nil {
			if v, ok := nativeResp.GetStr(id); ok {
				_ = out.Set(id, v)
				seen[id] = true
			}
		}
	}
	for _, src := range []*pyval.Dict{nativeResp, proxyResp} {
		if src == nil {
			continue
		}
		for i := range src.Len() {
			k, v := src.At(i)
			if ks, ok := k.(string); ok && !seen[ks] {
				_ = out.Set(ks, v)
				seen[ks] = true
			}
		}
	}
	return out
}

// requestCall runs fn under the entity's parallel-updates limit
// (async_request_call).
func requestCall(ctx context.Context, e Entity, fn func() (any, error)) (any, error) {
	b := e.EntityBase()
	b.mu.Lock()
	sem := b.sem
	b.mu.Unlock()
	if sem != nil {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { <-sem }()
	}
	return fn()
}

// handleEntityCalls is _async_handle_entity_calls.
func handleEntityCalls(ctx context.Context, targets []Entity, fn ServiceFunc, call *core.ServiceCall) (*pyval.Dict, error) {
	run := func(e Entity) (any, error) {
		e.EntityBase().SetContext(call.Context)
		return requestCall(ctx, e, func() (any, error) { return fn(ctx, e, call) })
	}
	results := make([]any, len(targets))
	errs := make([]error, len(targets))
	if len(targets) == 1 {
		results[0], errs[0] = run(targets[0])
	} else {
		var wg sync.WaitGroup
		for i, e := range targets {
			wg.Go(func() { results[i], errs[i] = run(e) })
		}
		wg.Wait()
	}
	resp := pyval.NewDict()
	for i, e := range targets {
		if errs[i] != nil {
			return nil, errs[i]
		}
		_ = resp.Set(e.EntityBase().EntityID(), results[i])
	}
	var polled []Entity
	for _, e := range targets {
		if shouldPoll(e) {
			polled = append(polled, e)
		}
	}
	var wg sync.WaitGroup
	for _, e := range polled {
		wg.Go(func() {
			e.EntityBase().SetContext(call.Context)
			UpdateState(ctx, e)
		})
	}
	wg.Wait()
	return resp, nil
}

// ExtractFromService returns the component's available entities targeted
// by a service call (async_extract_from_service).
func (c *Component) ExtractFromService(call *core.ServiceCall, expandGroup bool) []Entity {
	return c.m.ExtractEntities(c.Entities(), call.Data, expandGroup)
}

// ExtractFromService is Component.ExtractFromService for one platform.
func (p *Platform) ExtractFromService(call *core.ServiceCall, expandGroup bool) []Entity {
	return p.m.ExtractEntities(p.Entities(), call.Data, expandGroup)
}
