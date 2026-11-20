package auth

import (
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/pyval"
)

// Policy categories, subcategories and keys (auth/permissions/const.py).
const (
	CatEntities      = "entities"
	CatConfigEntries = "config_entries"
	SubcatAll        = "all"

	PolicyRead    = "read"
	PolicyControl = "control"
	PolicyEdit    = "edit"
)

// Entity policy subcategories (permissions/entities.py).
const (
	entityDomains   = "domains"
	entityAreas     = "area_ids"
	entityDeviceIDs = "device_ids"
	entityEntityIDs = "entity_ids"
)

// System policies (permissions/system_policies.py). Policies are JSON-shaped
// values: true, nil or *pyval.Dict.
func adminPolicy() any { return pyval.DictOf(CatEntities, true) }
func userPolicy() any  { return pyval.DictOf(CatEntities, true) }
func readOnlyPolicy() any {
	return pyval.DictOf(CatEntities, pyval.DictOf(SubcatAll, pyval.DictOf(PolicyRead, true)))
}

// PermissionLookup resolves what entity policies need from the registries
// (permissions/models.py PermissionLookup).
type PermissionLookup interface {
	// EntityDeviceID returns the registry entry's device id ("" if none or
	// not registered).
	EntityDeviceID(entityID string) string
	// DeviceEffectiveAreaID returns the device's effective area id ("" if
	// none or no such device).
	DeviceEffectiveAreaID(deviceID string) string
}

// Permissions answers entity access questions for a user.
type Permissions interface {
	// AccessAllEntities reports access of kind key to all entities.
	AccessAllEntities(key string) bool
	// CheckEntity reports access of kind key to one entity.
	CheckEntity(entityID, key string) bool
}

type ownerPermissions struct{}

func (ownerPermissions) AccessAllEntities(string) bool   { return true }
func (ownerPermissions) CheckEntity(string, string) bool { return true }

// policyPermissions is PolicyPermissions.
type policyPermissions struct {
	policy *pyval.Dict
	lookup PermissionLookup

	once  sync.Once
	check func(entityID, key string) bool
}

func newPolicyPermissions(policy *pyval.Dict, lookup PermissionLookup) *policyPermissions {
	return &policyPermissions{policy: policy, lookup: lookup}
}

func (p *policyPermissions) category() any {
	v, _ := p.policy.GetStr(CatEntities)
	return v
}

func (p *policyPermissions) AccessAllEntities(key string) bool {
	return testAll(p.category(), key)
}

func (p *policyPermissions) CheckEntity(entityID, key string) bool {
	p.once.Do(func() { p.check = compileEntities(p.category(), p.lookup) })
	return p.check(entityID, key)
}

// MergePolicies is merge_policies: the most permissive wins (true > dict >
// nothing), dicts merged key by key.
func MergePolicies(policies []any) *pyval.Dict {
	out := pyval.NewDict()
	seen := map[string]bool{}
	for _, p := range policies {
		d, ok := p.(*pyval.Dict)
		if !ok {
			continue
		}
		for _, k := range d.Keys() {
			ks, _ := k.(string)
			if seen[ks] {
				continue
			}
			seen[ks] = true
			srcs := make([]any, len(policies))
			for i, q := range policies {
				if qd, ok := q.(*pyval.Dict); ok {
					srcs[i], _ = qd.GetStr(ks)
				}
			}
			_ = out.Set(ks, mergeSources(srcs))
		}
	}
	return out
}

func mergeSources(sources []any) any {
	var policy *pyval.Dict
	seen := map[string]bool{}
	for _, src := range sources {
		switch s := src.(type) {
		case nil:
			continue
		case bool:
			if s {
				return true
			}
			continue
		case *pyval.Dict:
			if policy == nil {
				policy = pyval.NewDict()
			}
			for _, k := range s.Keys() {
				ks, _ := k.(string)
				if seen[ks] {
					continue
				}
				seen[ks] = true
				var keySrcs []any
				for _, o := range sources {
					if od, ok := o.(*pyval.Dict); ok {
						v, _ := od.GetStr(ks)
						keySrcs = append(keySrcs, v)
					}
				}
				_ = policy.Set(ks, mergeSources(keySrcs))
			}
		}
	}
	if policy == nil {
		return nil
	}
	return policy
}

// truthy is Python truthiness for policy values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case *pyval.Dict:
		return x.Len() > 0
	}
	return pyval.Truthy(v)
}

// testAll is test_all.
func testAll(policy any, key string) bool {
	d, ok := policy.(*pyval.Dict)
	if !ok {
		return truthy(policy)
	}
	all, _ := d.GetStr(SubcatAll)
	ad, ok := all.(*pyval.Dict)
	if !ok {
		return truthy(all)
	}
	v, _ := ad.GetStr(key)
	return truthy(v)
}

type lookupFunc func(l PermissionLookup, d *pyval.Dict, entityID string) any

func lookupDomain(_ PermissionLookup, d *pyval.Dict, entityID string) any {
	domain, _, _ := strings.Cut(entityID, ".")
	v, _ := d.GetStr(domain)
	return v
}

func lookupArea(l PermissionLookup, d *pyval.Dict, entityID string) any {
	if l == nil {
		return nil
	}
	dev := l.EntityDeviceID(entityID)
	if dev == "" {
		return nil
	}
	area := l.DeviceEffectiveAreaID(dev)
	if area == "" {
		return nil
	}
	v, _ := d.GetStr(area)
	return v
}

func lookupDevice(l PermissionLookup, d *pyval.Dict, entityID string) any {
	if l == nil {
		return nil
	}
	dev := l.EntityDeviceID(entityID)
	if dev == "" {
		return nil
	}
	v, _ := d.GetStr(dev)
	return v
}

func lookupEntityID(_ PermissionLookup, d *pyval.Dict, entityID string) any {
	v, _ := d.GetStr(entityID)
	return v
}

// lookupAll: for "all" the subcategory dict is itself the value.
func lookupAll(_ PermissionLookup, d *pyval.Dict, _ string) any { return d }

// compileEntities is compile_entities: subcategories by priority.
func compileEntities(policy any, l PermissionLookup) func(string, string) bool {
	return compilePolicy(policy, []subcat{
		{entityEntityIDs, lookupEntityID},
		{entityDeviceIDs, lookupDevice},
		{entityAreas, lookupArea},
		{entityDomains, lookupDomain},
		{SubcatAll, lookupAll},
	}, l)
}

type subcat struct {
	key    string
	lookup lookupFunc
}

// compilePolicy is util.compile_policy.
func compilePolicy(policy any, subs []subcat, l PermissionLookup) func(string, string) bool {
	if !truthy(policy) {
		return func(string, string) bool { return false }
	}
	d, ok := policy.(*pyval.Dict)
	if !ok {
		// True (any other truthy non-dict value fails HA's assert).
		return func(string, string) bool { return true }
	}
	var funcs []func(string, string) (bool, bool)
	for _, s := range subs {
		v, _ := d.GetStr(s.key)
		if _, isBool := v.(bool); isBool {
			return func(string, string) bool { return true }
		}
		if vd, ok := v.(*pyval.Dict); ok {
			funcs = append(funcs, dictTestFunc(l, s.lookup, vd))
		}
	}
	if len(funcs) == 1 {
		f := funcs[0]
		return func(id, key string) bool {
			v, set := f(id, key)
			return set && v
		}
	}
	return func(id, key string) bool {
		for _, f := range funcs {
			if v, set := f(id, key); set {
				return v
			}
		}
		return false
	}
}

// dictTestFunc is _gen_dict_test_func; the second result is false for
// None (no opinion).
func dictTestFunc(l PermissionLookup, lookup lookupFunc, d *pyval.Dict) func(string, string) (bool, bool) {
	return func(id, key string) (bool, bool) {
		switch s := lookup(l, d, id).(type) {
		case nil:
			return false, false
		case bool:
			return s, true
		case *pyval.Dict:
			v, ok := s.GetStr(key)
			if !ok || v == nil {
				return false, false
			}
			b, isBool := v.(bool)
			if !isBool {
				// schema.get(key) of a non-bool value: truthy values count
				// as a result in a multi-func chain.
				return truthy(v), true
			}
			return b, true
		}
		return false, false
	}
}
