package entity

import (
	"fmt"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// The entity service schema (cv.make_entity_service_schema) built on
// internal/schema.

func invalid(msg string, path ...any) *schema.Invalid { return &schema.Invalid{Msg: msg, Path: path} }

// Target keys (TargetKey) and the exclude block.
const (
	KeyEntityID = "entity_id"
	KeyDeviceID = "device_id"
	KeyAreaID   = "area_id"
	KeyFloorID  = "floor_id"
	KeyLabelID  = "label_id"
	KeyExclude  = "exclude"
	MatchAll    = "all"
	MatchNone   = "none"
)

var targetIDKeys = []string{KeyEntityID, KeyDeviceID, KeyAreaID, KeyFloorID, KeyLabelID}

func entityIDValidator(v any) (string, error) {
	s, err := schema.String(v)
	if err != nil {
		return "", err
	}
	l := strings.ToLower(s.(string))
	if core.ValidEntityID(l) {
		return l, nil
	}
	return "", invalid(fmt.Sprintf("Entity ID %s is an invalid entity ID", pyval.Str(v)))
}

// IDValidator is cv.entity_id.
func IDValidator(v any) (any, error) { return entityIDValidator(v) }

// entityIDs is cv.entity_ids.
func entityIDs(v any) (any, error) {
	var items []any
	switch x := v.(type) {
	case nil:
		return nil, invalid("Entity IDs cannot be None")
	case string:
		for p := range strings.SplitSeq(x, ",") {
			items = append(items, strings.TrimSpace(p))
		}
	case *pyval.List:
		items = x.Items
	case []any:
		items = x
	default:
		return nil, invalid("Entity IDs must be a string or a list")
	}
	out := make([]any, len(items))
	for i, it := range items {
		id, err := entityIDValidator(it)
		if err != nil {
			return nil, err
		}
		out[i] = id
	}
	return pyval.NewList(out...), nil
}

// compEntityIDs is cv.comp_entity_ids.
func compEntityIDs(v any) (any, error) {
	out, err := entityIDs(v)
	if err == nil {
		return out, nil
	}
	if s := strings.ToLower(pyval.Str(v)); s == MatchAll || s == MatchNone {
		return s, nil
	}
	return nil, err
}

func ensureList(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case *pyval.List:
		return x.Items
	case []any:
		return x
	}
	return []any{v}
}

func strList(v any) (any, error) {
	items := ensureList(v)
	out := make([]any, len(items))
	for i, it := range items {
		s, ok := it.(string)
		if !ok {
			return nil, invalid("expected str", i)
		}
		out[i] = s
	}
	return pyval.NewList(out...), nil
}

func noneOrStrList(v any) (any, error) {
	if v == MatchNone {
		return v, nil
	}
	return strList(v)
}

func strictEntityIDList(v any) (any, error) {
	items := ensureList(v)
	out := make([]any, len(items))
	for i, it := range items {
		s, ok := it.(string)
		if !ok {
			return nil, invalid(fmt.Sprintf("Entity ID %s is not a string", pyval.Str(it)), i)
		}
		if !core.ValidEntityID(s) {
			return nil, invalid(fmt.Sprintf("Entity ID %s is not a valid entity ID", s), i)
		}
		out[i] = s
	}
	return pyval.NewList(out...), nil
}

// targetIDFields is cv.TARGET_ID_FIELDS.
var targetIDFields = []schema.Field{
	schema.F(schema.Optional(KeyEntityID), strictEntityIDList),
	schema.F(schema.Optional(KeyDeviceID), strList),
	schema.F(schema.Optional(KeyAreaID), strList),
	schema.F(schema.Optional(KeyFloorID), strList),
	schema.F(schema.Optional(KeyLabelID), strList),
}

// StrictEntityIDs is probatio.All(ensure_list, [cv.strict_entity_id]).
var StrictEntityIDs schema.Validator = strictEntityIDList

// ExcludeBlock is cv.TARGET_EXCLUDE_SCHEMA.
var ExcludeBlock schema.Validator = excludeBlock

var excludeBlock = schema.NewDict(schema.PreventExtra, targetIDFields...).Validate

// TargetFields validates a mapping against cv.TARGET_FIELDS.
var TargetFields = schema.NewDict(schema.PreventExtra,
	append(append([]schema.Field{}, targetIDFields...), schema.F(schema.Optional(KeyExclude), excludeBlock))...).Validate

// ID is cv.entity_id.
func ID(v any) (any, error) { return entityIDValidator(v) }

// EntityIDs is cv.entity_ids.
var EntityIDs schema.Validator = entityIDs

// entityServiceFields is cv.ENTITY_SERVICE_FIELDS.
var entityServiceFields = []schema.Field{
	schema.F(schema.Optional(KeyEntityID), compEntityIDs),
	schema.F(schema.Optional(KeyDeviceID), noneOrStrList),
	schema.F(schema.Optional(KeyAreaID), noneOrStrList),
	schema.F(schema.Optional(KeyFloorID), noneOrStrList),
	schema.F(schema.Optional(KeyLabelID), noneOrStrList),
	schema.F(schema.Optional(KeyExclude), excludeBlock),
}

// ServiceFields returns cv.ENTITY_SERVICE_FIELDS, for schemas that add
// their own fields.
func ServiceFields() []schema.Field { return append([]schema.Field{}, entityServiceFields...) }

// EntityServiceFields validates a mapping against cv.ENTITY_SERVICE_FIELDS.
var EntityServiceFields = schema.NewDict(schema.PreventExtra, entityServiceFields...).Validate

const noTargetMsg = "at least one of [<TargetKey.ENTITY_ID: 'entity_id'>, <TargetKey.DEVICE_ID: 'device_id'>, <TargetKey.AREA_ID: 'area_id'>, <TargetKey.FLOOR_ID: 'floor_id'>, <TargetKey.LABEL_ID: 'label_id'>] is required"

// ServiceSchema is cv.make_entity_service_schema(fields, extra): a
// "metadata" mapping removed, the service's own fields, the target fields
// (which win over same-named service fields), and at least one target key
// required.
func ServiceSchema(fields []schema.Field, extra schema.Extra) core.ServiceSchema {
	all := append([]schema.Field{schema.F(schema.Remove("metadata"), schema.Mapping)}, fields...)
	d := schema.NewDict(extra, append(all, entityServiceFields...)...)
	return func(data *pyval.Dict) (*pyval.Dict, error) {
		if data == nil {
			data = pyval.NewDict()
		}
		v, err := d.Validate(data)
		if err != nil {
			return nil, err
		}
		out := v.(*pyval.Dict)
		for _, k := range targetIDKeys {
			if _, ok := out.GetStr(k); ok {
				return out, nil
			}
		}
		return nil, invalid(noTargetMsg)
	}
}
