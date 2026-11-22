package cv

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// positiveTimedelta is cv.positive_timedelta.
func positiveTimedelta(v any) (any, error) {
	if v.(pyval.TimeDelta).Days < 0 {
		return nil, schema.Errorf("Time period should be positive")
	}
	return v, nil
}

// PositiveTimePeriod is cv.positive_time_period.
var PositiveTimePeriod = schema.All(schema.TimePeriod, positiveTimedelta)

// PositiveTimePeriodDict matches cv.positive_time_period_dict.
var PositiveTimePeriodDict = schema.All(schema.TimePeriodDict, positiveTimedelta)

// Service is cv.service: "<domain>.<name>", lower-cased.
func Service(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	l := strings.ToLower(s.(string))
	if core.ValidEntityID(l) {
		return l, nil
	}
	return nil, schema.Errorf(fmt.Sprintf("Service %s does not match format <domain>.<name>", pyval.Str(v)))
}

var fakeUUID4Hex = regexp.MustCompile(`^[0-9a-f]{32}$`)

// EntityIDOrUUID is cv.entity_id_or_uuid.
func EntityIDOrUUID(v any) (any, error) {
	if id, err := entity.ID(v); err == nil {
		return id, nil
	}
	if s, ok := v.(string); ok && fakeUUID4Hex.MatchString(s) {
		return s, nil
	}
	return nil, schema.Errorf(fmt.Sprintf("Entity %s is neither a valid entity ID nor a valid UUID", pyval.Str(v)))
}

// entityIDsWith is cv._entity_ids.
func entityIDsWith(item schema.Validator) schema.Validator {
	return func(v any) (any, error) {
		var items []any
		switch x := v.(type) {
		case nil:
			return nil, schema.Errorf("Entity IDs cannot be None")
		case string:
			for p := range strings.SplitSeq(x, ",") {
				items = append(items, strings.TrimSpace(p))
			}
		case *pyval.List:
			items = x.Items
		case pyval.Tuple:
			items = x
		case *pyval.Dict:
			items = x.Keys()
		default:
			return nil, schema.Errorf("Entity IDs must be a string or a list")
		}
		out := make([]any, len(items))
		for i, it := range items {
			id, err := item(it)
			if err != nil {
				return nil, err
			}
			out[i] = id
		}
		return pyval.NewList(out...), nil
	}
}

// EntityIDs is cv.entity_ids; EntityIDsOrUUIDs is cv.entity_ids_or_uuids.
var (
	EntityIDs        = entityIDsWith(entity.ID)
	EntityIDsOrUUIDs = entityIDsWith(EntityIDOrUUID)
)

func compWith(ids schema.Validator) schema.Validator {
	return schema.Any(ids, schema.All(schema.Lower, schema.In(entity.MatchAll, entity.MatchNone)))
}

// CompEntityIDs is cv.comp_entity_ids; CompEntityIDsOrUUIDs is
// cv.comp_entity_ids_or_uuids.
var (
	CompEntityIDs        = compWith(EntityIDs)
	CompEntityIDsOrUUIDs = compWith(EntityIDsOrUUIDs)
)

// EntitiesDomain is cv.entities_domain.
func EntitiesDomain(domains ...string) schema.Validator {
	name := domains[0]
	if len(domains) > 1 {
		ds := make([]any, len(domains))
		for i, d := range domains {
			ds[i] = d
		}
		name = pyval.Str(pyval.NewList(ds...))
	}
	return func(v any) (any, error) {
		out, err := EntityIDs(v)
		if err != nil {
			return nil, err
		}
		for _, id := range out.(*pyval.List).Items {
			d, _, _ := core.SplitEntityID(id.(string))
			ok := false
			for _, want := range domains {
				ok = ok || d == want
			}
			if !ok {
				return nil, schema.Errorf(fmt.Sprintf("Entity ID '%s' does not belong to domain '%s'", id, name))
			}
		}
		return out, nil
	}
}

// EntityDomain is cv.entity_domain.
func EntityDomain(domains ...string) schema.Validator {
	ents := EntitiesDomain(domains...)
	return func(v any) (any, error) {
		out, err := ents(v)
		if err != nil {
			return nil, err
		}
		l := out.(*pyval.List)
		if len(l.Items) != 1 {
			return nil, schema.Errorf(fmt.Sprintf("Expected exactly 1 entity, got %d", len(l.Items)))
		}
		return l.Items[0], nil
	}
}

// Weekdays is cv.weekdays.
var Weekdays = schema.All(schema.EnsureList, schema.ListOf(schema.In("mon", "tue", "wed", "thu", "fri", "sat", "sun")))

// MatchAll is cv.match_all.
func MatchAll(v any) (any, error) { return v, nil }

// ListOf is cv._list_of: a list of items, or one item wrapped in a list
// (its errors have no index); None is [].
func ListOf(item schema.Validator) schema.Validator {
	list := schema.ListOf(item)
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return pyval.NewList(), nil
		case *pyval.List:
			return list(v)
		}
		out, err := item(v)
		if err != nil {
			return nil, err
		}
		return pyval.NewList(out), nil
	}
}

// KeyValueSchemas is cv.key_value_schemas: the schema chosen by the value
// of key. Keys lists the alternatives in order; def may be nil.
func KeyValueSchemas(key string, keys []string, schemas map[string]schema.Validator, def schema.Validator, defDescription string, listAlternatives bool) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("Expected a dictionary")
		}
		kv, _ := d.GetStr(key)
		if s, ok := kv.(string); ok {
			if f, ok := schemas[s]; ok {
				return f(v)
			}
		}
		if def != nil {
			if out, err := def(v); err == nil {
				return out, nil
			}
		}
		alternatives := defDescription
		if listAlternatives {
			alternatives = strings.Join(keys, ", ")
			if defDescription != "" {
				alternatives += ", " + defDescription
			}
		}
		return nil, schema.Errorf(fmt.Sprintf("Unexpected value for %s: '%s'. Expected %s", key, pyval.Str(kv), alternatives))
	}
}

// KeyDependency is cv.key_dependency.
func KeyDependency(key, dependency string) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("key dependencies require a dict")
		}
		_, hasKey := d.GetStr(key)
		_, hasDep := d.GetStr(dependency)
		if hasKey && !hasDep {
			return nil, schema.Errorf(fmt.Sprintf("dependency violation - key \"%s\" requires key \"%s\" to exist", key, dependency))
		}
		return v, nil
	}
}

// isDict is the dict type check of probatio.All(dict, ...).
func isDict(v any) (any, error) {
	if _, ok := v.(*pyval.Dict); !ok {
		return nil, schema.Errorf("expected dict")
	}
	return v, nil
}

// isList is the list type check of probatio.All(list, ...).
func isList(v any) (any, error) {
	if _, ok := v.(*pyval.List); !ok {
		return nil, schema.Errorf("expected list")
	}
	return v, nil
}
