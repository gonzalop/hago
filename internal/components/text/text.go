// Package text is the text domain (homeassistant/components/text):
// entities holding a text value that can be set.
package text

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the text domain.
const Domain = "text"

// ScanInterval is the polling interval of text platforms.
const ScanInterval = 30 * time.Second

// MaxLengthState is MAX_LENGTH_STATE_STATE.
const MaxLengthState = 255

// Capability attributes and service fields.
const (
	AttrMode    = "mode"
	AttrMin     = "min"
	AttrMax     = "max"
	AttrPattern = "pattern"
	AttrValue   = "value"
)

// ServiceSetValue is the set_value service.
const ServiceSetValue = "set_value"

// Modes (TextMode).
const (
	ModePassword = "password"
	ModeText     = "text"
)

// Description is TextEntityDescription. The zero value has HA's
// defaults: Mode "" is "text" and a nil NativeMax is MaxLengthState.
type Description struct {
	entity.Description
	NativeMin int64
	NativeMax *int64
	Mode      string
	Pattern   *string
}

// Properties are the text properties (mode, native_value, native_min,
// native_max, pattern). Entity implements them from its Attr fields; an
// integration may override any of them.
type Properties interface {
	Mode() string
	// NativeValue is unset when HA's _attr_native_value is missing,
	// which fails the state write (AttributeError).
	NativeValue() entity.Opt[*string]
	NativeMin() int64
	NativeMax() int64
	Pattern() *string
}

// ValueSetter is async_set_value.
type ValueSetter interface {
	SetValue(ctx context.Context, value string) error
}

// Entity is the base of text entities (TextEntity). Set the Attr fields
// (or the description) and implement ValueSetter.
type Entity struct {
	entity.Base
	// EntityDescription is the text description; set it with
	// SetDescription.
	EntityDescription *Description

	AttrMode        entity.Opt[string]
	AttrNativeValue entity.Opt[*string]
	AttrNativeMin   entity.Opt[int64]
	AttrNativeMax   entity.Opt[int64]
	AttrPattern     entity.Opt[*string]
}

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

// Mode implements Properties.
func (e *Entity) Mode() string {
	if v, ok := e.AttrMode.Get(); ok {
		return v
	}
	if e.EntityDescription != nil && e.EntityDescription.Mode != "" {
		return e.EntityDescription.Mode
	}
	return ModeText
}

// NativeValue implements Properties.
func (e *Entity) NativeValue() entity.Opt[*string] { return e.AttrNativeValue }

// NativeMin implements Properties.
func (e *Entity) NativeMin() int64 {
	if v, ok := e.AttrNativeMin.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.NativeMin
	}
	return 0
}

// NativeMax implements Properties.
func (e *Entity) NativeMax() int64 {
	if v, ok := e.AttrNativeMax.Get(); ok {
		return v
	}
	if e.EntityDescription != nil && e.EntityDescription.NativeMax != nil {
		return *e.EntityDescription.NativeMax
	}
	return MaxLengthState
}

// Pattern implements Properties.
func (e *Entity) Pattern() *string {
	if v, ok := e.AttrPattern.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.Pattern
	}
	return nil
}

// props returns the entity as added, so overrides are used.
func (e *Entity) props() Properties {
	if s, ok := e.Self().(Properties); ok {
		return s
	}
	return e
}

// Min is the minimum length: max(native_min, 0).
func Min(p Properties) int64 { return max(p.NativeMin(), 0) }

// Max is the maximum length: min(native_max, MAX_LENGTH_STATE_STATE).
func Max(p Properties) int64 { return min(p.NativeMax(), MaxLengthState) }

// CapabilityAttributes are mode, min, max and pattern.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	p := e.props()
	var pat any
	if s := p.Pattern(); s != nil {
		pat = *s
	}
	return pyval.DictOf(AttrMode, p.Mode(), AttrMin, Min(p), AttrMax, Max(p), AttrPattern, pat)
}

// matches is pattern_cmp.match: true when there is no pattern.
func matches(p Properties, value string) (bool, error) {
	pat := p.Pattern()
	if pat == nil {
		return true, nil
	}
	re, err := pyre.Compile(*pat, 0)
	if err != nil {
		return false, err
	}
	m, err := re.Match(value)
	return m != nil, err
}

// State is the native value (final). A value outside the length limits
// or not matching the pattern fails the state write, as HA's raises.
func (e *Entity) State() any {
	p := e.props()
	v, set := p.NativeValue().Get()
	if !set {
		return &entity.StateError{Err: errors.New("AttributeError: native_value")}
	}
	if v == nil {
		return nil
	}
	fail := func(format string, args ...any) any {
		return &entity.StateError{Err: fmt.Errorf("Entity %s provides state %s which "+format, append([]any{e.EntityID(), *v}, args...)...)}
	}
	n := int64(utf8.RuneCountInString(*v))
	if n < Min(p) {
		return fail("is too short (minimum length %d)", Min(p))
	}
	if n > Max(p) {
		return fail("is too long (maximum length %d)", Max(p))
	}
	ok, err := matches(p, *v)
	if err != nil {
		return &entity.StateError{Err: err}
	}
	if !ok {
		return fail("does not match expected pattern %s", *p.Pattern())
	}
	return *v
}

// AddedToHass fails the add when the state cannot be calculated, as the
// first state write raising does in HA. An integration that implements
// its own AddedToHass must call this one.
func (e *Entity) AddedToHass(context.Context) error {
	var st any
	e.Mutate(func() { st = e.State() })
	if se, ok := st.(*entity.StateError); ok {
		return se.Err
	}
	return nil
}

// UnrecordedAttributes keeps the capability attributes out of the
// recorder.
func (e *Entity) UnrecordedAttributes() []string {
	return []string{AttrMax, AttrMin, AttrMode, AttrPattern}
}

func svError(key string, ph map[string]string) error {
	return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: key, Placeholders: ph}
}

// HandleSetValue validates the value and sets it (_async_set_value).
func HandleSetValue(ctx context.Context, e entity.Entity, value string) error {
	p, ok := e.(Properties)
	if !ok {
		return entity.ErrNotImplemented
	}
	var lo, hi int64
	var pat *string
	var match bool
	var err error
	n := int64(utf8.RuneCountInString(value))
	e.EntityBase().Mutate(func() {
		lo, hi, pat = Min(p), Max(p), p.Pattern()
		if n >= lo && n <= hi {
			match, err = matches(p, value)
		}
	})
	id := e.EntityBase().EntityID()
	switch {
	case n < lo:
		return svError("value_too_short", map[string]string{"value": value, "entity_id": id, "min": strconv.FormatInt(lo, 10)})
	case n > hi:
		return svError("value_too_long", map[string]string{"value": value, "entity_id": id, "max": strconv.FormatInt(hi, 10)})
	case err != nil:
		return err
	case !match:
		return svError("value_pattern_mismatch", map[string]string{"value": value, "entity_id": id, "pattern": *pat})
	}
	if s, ok := e.(ValueSetter); ok {
		return s.SetValue(ctx, value)
	}
	return entity.ErrNotImplemented
}

// Setup creates the text component and registers set_value (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSetValue, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrValue), schema.String)},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			v, _ := call.Data.GetStr(AttrValue)
			s, _ := v.(string)
			return nil, HandleSetValue(ctx, e, s)
		},
	})
	return c
}

// ExtraStoredData is TextExtraStoredData, the extra data a RestoreText
// saves.
type ExtraStoredData struct {
	NativeValue *string
	NativeMin   int64
	NativeMax   int64
}

// AsDict implements entity.ExtraStoredData.
func (d *ExtraStoredData) AsDict() *pyval.Dict {
	var v any
	if d.NativeValue != nil {
		v = *d.NativeValue
	}
	return pyval.DictOf("native_value", v, "native_min", d.NativeMin, "native_max", d.NativeMax)
}

// ExtraStoredDataFromDict is TextExtraStoredData.from_dict: nil when a key
// is missing (or, unlike Python, has the wrong type).
func ExtraStoredDataFromDict(d *pyval.Dict) *ExtraStoredData {
	v, ok1 := d.GetStr("native_value")
	lo, ok2 := d.GetStr("native_min")
	hi, ok3 := d.GetStr("native_max")
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	out := &ExtraStoredData{}
	switch x := v.(type) {
	case nil:
	case string:
		out.NativeValue = &x
	default:
		return nil
	}
	var okLo, okHi bool
	out.NativeMin, okLo = lo.(int64)
	out.NativeMax, okHi = hi.(int64)
	if !okLo || !okHi {
		return nil
	}
	return out
}

// RestoreText is a text entity that saves its value, min and max for the
// next run (RestoreText).
type RestoreText struct {
	Entity
	entity.Restore
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (r *RestoreText) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	p := r.props()
	v, _ := p.NativeValue().Get()
	return &ExtraStoredData{NativeValue: v, NativeMin: p.NativeMin(), NativeMax: p.NativeMax()}, nil
}

// LastTextData returns the text data saved by the previous run
// (async_get_last_text_data), or nil.
func (r *RestoreText) LastTextData() *ExtraStoredData {
	d := r.LastExtraData()
	if d == nil {
		return nil
	}
	return ExtraStoredDataFromDict(d.AsDict())
}
