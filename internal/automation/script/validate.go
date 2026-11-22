package script

import (
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Validators are the second validation pass of the blocks an action
// nests (condition.async_validate_conditions_config and friends). A nil
// one returns the block unchanged.
type Validators struct {
	Conditions func(*pyval.List) (*pyval.List, error)
	Condition  func(*pyval.Dict) (*pyval.Dict, error)
	Triggers   func(*pyval.List) (*pyval.List, error)
	Device     func(*pyval.Dict) (*pyval.Dict, error)
}

// shortcut: until conditions (5b), triggers (5d) and device automations
// (5j) are ported, their blocks keep their static validation.
func (e *Engine) validators() Validators { return e.Validators }

type blockKind int

const (
	blockActions blockKind = iota
	blockConditions
	blockTriggers
)

// layout is _Layout: a block, a dict of layouts or a list of one.
type layout struct {
	block    bool
	kind     blockKind
	optional bool
	keys     []string // dict layout keys, in order
	sub      map[string]*layout
	list     *layout // the item layout of a list
}

func block(kind blockKind, optional bool) *layout {
	return &layout{block: true, kind: kind, optional: optional}
}

func keyed(pairs ...any) *layout {
	l := &layout{sub: map[string]*layout{}}
	for i := 0; i < len(pairs); i += 2 {
		k := pairs[i].(string)
		l.keys = append(l.keys, k)
		l.sub[k] = pairs[i+1].(*layout)
	}
	return l
}

func listOf(item *layout) *layout { return &layout{list: item} }

// nestedBlocks is _NESTED_BLOCKS.
var nestedBlocks = map[string]*layout{
	cv.ActionChoose: keyed(
		"default", block(blockActions, true),
		"choose", listOf(keyed("conditions", block(blockConditions, false), "sequence", block(blockActions, false))),
	),
	cv.ActionIf: keyed(
		"if", block(blockConditions, false),
		"then", block(blockActions, false),
		"else", block(blockActions, true),
	),
	cv.ActionParallel: keyed("parallel", listOf(keyed("sequence", block(blockActions, false)))),
	cv.ActionRepeat: keyed("repeat", keyed(
		"until", block(blockConditions, true),
		"while", block(blockConditions, true),
		"sequence", block(blockActions, false),
	)),
	cv.ActionSequence:       keyed("sequence", block(blockActions, false)),
	cv.ActionWaitForTrigger: keyed("wait_for_trigger", block(blockTriggers, false)),
}

// staticActions is STATIC_VALIDATION_ACTION_TYPES.
var staticActions = map[string]bool{
	cv.ActionScene: true, cv.ActionCallService: true, cv.ActionDelay: true, cv.ActionEvent: true,
	cv.ActionSetConversationResponse: true, cv.ActionStop: true, cv.ActionVariables: true, cv.ActionWaitTemplate: true,
}

// ValidateActions is script.async_validate_actions_config, on actions
// already validated by cv.SCRIPT_SCHEMA.
func (e *Engine) ValidateActions(actions *pyval.List) (*pyval.List, error) {
	out := pyval.NewList()
	for i, a := range actions.Items {
		v, err := e.ValidateAction(a.(*pyval.Dict))
		if err != nil {
			if _, ok := err.(*schema.Invalid); ok {
				return nil, schema.Prepend(err, int64(i))
			}
			return nil, err
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

// ValidateAction is async_validate_action_config.
func (e *Engine) ValidateAction(config *pyval.Dict) (*pyval.Dict, error) {
	t := cv.DetermineAction(config)
	if staticActions[t] {
		return config, nil
	}
	vs := e.validators()
	switch t {
	case cv.ActionDevice:
		if vs.Device == nil {
			return config, nil
		}
		return vs.Device(config)
	case cv.ActionCondition:
		if vs.Condition == nil {
			return config, nil
		}
		return vs.Condition(config)
	}
	l := nestedBlocks[t]
	out := config.Copy()
	if err := e.validateNested(out, l, nil); err != nil {
		return nil, err
	}
	return out, nil
}

func (e *Engine) validateBlock(kind blockKind, b *pyval.List) (*pyval.List, error) {
	vs := e.validators()
	switch kind {
	case blockTriggers:
		if vs.Triggers == nil {
			return b, nil
		}
		return vs.Triggers(b)
	case blockConditions:
		if vs.Conditions == nil {
			return b, nil
		}
		return vs.Conditions(b)
	}
	return e.ValidateActions(b)
}

// validateNested is _async_validate_nested_blocks, in place on copies.
func (e *Engine) validateNested(config *pyval.Dict, l *layout, path []any) error {
	for _, key := range l.keys {
		nested := l.sub[key]
		val, ok := config.GetStr(key)
		switch {
		case nested.block:
			if nested.optional && !ok {
				continue
			}
			list, _ := val.(*pyval.List)
			if list == nil {
				list = pyval.NewList()
			}
			v, err := e.validateBlock(nested.kind, list)
			if err != nil {
				if _, ok := err.(*schema.Invalid); ok {
					return schema.Prepend(err, append(append([]any{}, path...), key)...)
				}
				return err
			}
			_ = config.Set(key, v)
		case nested.list != nil:
			items := val.(*pyval.List)
			out := pyval.NewList()
			for i, item := range items.Items {
				d := item.(*pyval.Dict).Copy()
				if err := e.validateNested(d, nested.list, append(append([]any{}, path...), key, int64(i))); err != nil {
					return err
				}
				out.Items = append(out.Items, d)
			}
			_ = config.Set(key, out)
		default:
			d := val.(*pyval.Dict).Copy()
			if err := e.validateNested(d, nested, append(append([]any{}, path...), key)); err != nil {
				return err
			}
			_ = config.Set(key, d)
		}
	}
	return nil
}
