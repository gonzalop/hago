// Package selectcomp is the select domain (homeassistant/components/select):
// entities whose state is one option of a list.
package selectcomp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the select domain.
const Domain = "select"

// ScanInterval is the polling interval of select platforms.
const ScanInterval = 30 * time.Second

// Attributes and service fields.
const (
	AttrOptions = "options"
	AttrCycle   = "cycle"
	AttrOption  = "option"
)

// Services.
const (
	ServiceSelectFirst    = "select_first"
	ServiceSelectLast     = "select_last"
	ServiceSelectNext     = "select_next"
	ServiceSelectOption   = "select_option"
	ServiceSelectPrevious = "select_previous"
)

// Description is SelectEntityDescription. Options nil is None.
type Description struct {
	entity.Description
	Options []string
}

// Optioner is the select properties (options, current_option). Entity
// implements it from its Attr fields; an integration may override either
// method to compute it.
type Optioner interface {
	// Options returns the selectable options; nil means unset, which
	// HA raises AttributeError for.
	Options() []string
	CurrentOption() *string
}

// OptionSelecter is async_select_option.
type OptionSelecter interface {
	SelectOption(ctx context.Context, option string) error
}

// Entity is the base of select entities (SelectEntity). Set AttrOptions
// (or the description's Options) and AttrCurrentOption, and implement
// OptionSelecter.
type Entity struct {
	entity.Base
	// EntityDescription is the select description; set it with
	// SetDescription.
	EntityDescription *Description

	// AttrOptions is _attr_options: nil is unset (an empty list is
	// []string{}).
	AttrOptions       []string
	AttrCurrentOption *string
}

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

// Options implements Optioner.
func (e *Entity) Options() []string {
	if e.AttrOptions != nil {
		return e.AttrOptions
	}
	if e.EntityDescription != nil && e.EntityDescription.Options != nil {
		return e.EntityDescription.Options
	}
	return nil
}

// CurrentOption implements Optioner.
func (e *Entity) CurrentOption() *string { return e.AttrCurrentOption }

// props returns the entity as added, so overrides are used.
func (e *Entity) props() Optioner {
	if s, ok := e.Self().(Optioner); ok {
		return s
	}
	return e
}

func errNoOptions() error {
	return &entity.StateError{Err: errors.New("AttributeError: options")}
}

// CapabilityAttributes is {"options": options}.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	return pyval.DictOf(AttrOptions, optionsList(e.props().Options()))
}

func optionsList(o []string) any {
	if o == nil {
		return nil
	}
	l := pyval.NewList()
	for _, s := range o {
		l.Items = append(l.Items, s)
	}
	return l
}

// State is the current option when it is one of the options (final). An
// entity without options fails its state write, as HA's raises.
func (e *Entity) State() any {
	p := e.props()
	opts := p.Options()
	if opts == nil {
		return errNoOptions()
	}
	cur := p.CurrentOption()
	if cur == nil || !slices.Contains(opts, *cur) {
		return nil
	}
	return *cur
}

// AddedToHass fails the add of an entity without options, as the first
// state write raising does in HA. An integration that implements its own
// AddedToHass must call this one.
func (e *Entity) AddedToHass(context.Context) error {
	var st any
	e.Mutate(func() { st = e.State() })
	if se, ok := st.(*entity.StateError); ok {
		return se.Err
	}
	return nil
}

// UnrecordedAttributes keeps options out of the recorder.
func (e *Entity) UnrecordedAttributes() []string { return []string{AttrOptions} }

func read(e entity.Entity) (opts []string, cur *string, err error) {
	p, ok := e.(Optioner)
	if !ok {
		return nil, nil, entity.ErrNotImplemented
	}
	e.EntityBase().Mutate(func() { opts, cur = p.Options(), p.CurrentOption() })
	return opts, cur, nil
}

// optionsOrRaise is _options_or_raise.
func optionsOrRaise(e entity.Entity, opts []string) error {
	if len(opts) == 0 {
		return &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "no_options",
			Placeholders:      map[string]string{"entity_id": e.EntityBase().EntityID()},
		}
	}
	return nil
}

// validOptionOrRaise is _valid_option_or_raise.
func validOptionOrRaise(e entity.Entity, opts []string, option string) error {
	if len(opts) == 0 || !slices.Contains(opts, option) {
		return &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "not_valid_option",
			Placeholders: map[string]string{
				"entity_id": e.EntityBase().EntityID(),
				"option":    option,
				"options":   strings.Join(opts, ", "),
			},
		}
	}
	return nil
}

// SelectOption calls the entity's SelectOption.
func SelectOption(ctx context.Context, e entity.Entity, option string) error {
	if s, ok := e.(OptionSelecter); ok {
		return s.SelectOption(ctx, option)
	}
	return entity.ErrNotImplemented
}

// HandleSelectOption validates the option and selects it
// (async_handle_select_option).
func HandleSelectOption(ctx context.Context, e entity.Entity, option string) error {
	opts, _, err := read(e)
	if err != nil {
		return err
	}
	if err := validOptionOrRaise(e, opts, option); err != nil {
		return err
	}
	return SelectOption(ctx, e, option)
}

// pymod is Python's a % n for n > 0.
func pymod(a, n int) int { return ((a % n) + n) % n }

// selectIndex is _async_select_index.
func selectIndex(ctx context.Context, e entity.Entity, idx int) error {
	opts, _, err := read(e)
	if err != nil {
		return err
	}
	if err := optionsOrRaise(e, opts); err != nil {
		return err
	}
	return SelectOption(ctx, e, opts[pymod(idx, len(opts))])
}

// offsetIndex is _async_offset_index.
func offsetIndex(ctx context.Context, e entity.Entity, offset int, cycle bool) error {
	opts, cur, err := read(e)
	if err != nil {
		return err
	}
	if err := optionsOrRaise(e, opts); err != nil {
		return err
	}
	i := 0
	if cur != nil {
		if j := slices.Index(opts, *cur); j >= 0 {
			i = j
		}
	}
	i += offset
	switch {
	case cycle:
		i = pymod(i, len(opts))
	case i < 0:
		i = 0
	case i >= len(opts):
		i = len(opts) - 1
	}
	return SelectOption(ctx, e, opts[i])
}

// First selects the first option (async_first).
func First(ctx context.Context, e entity.Entity) error { return selectIndex(ctx, e, 0) }

// Last selects the last option (async_last).
func Last(ctx context.Context, e entity.Entity) error { return selectIndex(ctx, e, -1) }

// Next selects the next option, or the first when there is no current
// option (async_next).
func Next(ctx context.Context, e entity.Entity, cycle bool) error {
	_, cur, err := read(e)
	if err != nil {
		return err
	}
	if cur == nil {
		return First(ctx, e)
	}
	return offsetIndex(ctx, e, 1, cycle)
}

// Previous selects the previous option, or the last when there is no
// current option (async_previous).
func Previous(ctx context.Context, e entity.Entity, cycle bool) error {
	_, cur, err := read(e)
	if err != nil {
		return err
	}
	if cur == nil {
		return Last(ctx, e)
	}
	return offsetIndex(ctx, e, -1, cycle)
}

// Setup creates the select component and registers its services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	cycleField := []schema.Field{schema.F(schema.Default(AttrCycle, true), schema.Bool)}
	cycle := func(call *core.ServiceCall) bool {
		v, _ := call.Data.GetStr(AttrCycle)
		return v == true
	}
	c.RegisterEntityService(ServiceSelectFirst, entity.Service{
		Func: func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
			return nil, First(ctx, e)
		},
	})
	c.RegisterEntityService(ServiceSelectLast, entity.Service{
		Func: func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
			return nil, Last(ctx, e)
		},
	})
	c.RegisterEntityService(ServiceSelectNext, entity.Service{
		Fields: cycleField,
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			return nil, Next(ctx, e, cycle(call))
		},
	})
	c.RegisterEntityService(ServiceSelectOption, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrOption), schema.String)},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			v, _ := call.Data.GetStr(AttrOption)
			s, _ := v.(string)
			return nil, HandleSelectOption(ctx, e, s)
		},
	})
	c.RegisterEntityService(ServiceSelectPrevious, entity.Service{
		Fields: cycleField,
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			return nil, Previous(ctx, e, cycle(call))
		},
	})
	return c
}
