package templatecomp

import (
	"context"

	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Select is TemplateSelect and TriggerSelectEntity.
type Select struct {
	selectcomp.Entity
	entity.Restore
	common
}

func newSelect(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string, coord *coordinator) *Select {
	s := &Select{}
	s.init(s, env, h, conf, selectcomp.Domain, []string{selectcomp.AttrOptions}, true, "state", coord)
	s.Attr.UniqueID = uid
	s.Attr.ShouldPoll = entity.Set(false)
	s.AttrOptions = []string{}
	s.setupStateTemplate("_attr_current_option", s.string, nil, func(v any) { s.AttrCurrentOption = optStr(v) })
	s.setupTemplate("options", "_attr_options", s.listOfStrings, func(v any) {
		l, _ := v.([]string)
		s.AttrOptions = l
	})
	s.scripts = s.addScripts(conf, "select_option")
	return s
}

// string is tcv.string for the state.
func (s *Select) string(res any) any {
	if res == nil {
		return nil
	}
	v, err := schema.String(res)
	if err != nil {
		s.logResultError("state", res, "expected a string")
		return nil
	}
	return v
}

// listOfStrings is tcv.list_of_strings for the options.
func (s *Select) listOfStrings(res any) (any, error) {
	if res == nil {
		return nil, nil
	}
	l, ok := res.(*pyval.List)
	if !ok {
		s.logResultError("options", res, "expected a list of strings")
		return nil, nil
	}
	out := make([]string, len(l.Items))
	for i, v := range l.Items {
		out[i] = pyval.Str(v)
	}
	return out, nil
}

// SelectOption implements selectcomp.OptionSelecter (async_select_option).
func (s *Select) SelectOption(ctx context.Context, option string) error {
	var assumed bool
	s.Mutate(func() { assumed = s.assumedState })
	if assumed {
		entity.Apply(s, func() { s.AttrCurrentOption = &option })
	}
	return s.runScript(ctx, "select_option", pyval.DictOf("option", option))
}

// selectExtraData is SelectExtraStoredData.
type selectExtraData struct {
	currentOption, options any
}

// AsDict implements entity.ExtraStoredData.
func (x *selectExtraData) AsDict() *pyval.Dict {
	return pyval.DictOf("current_option", x.currentOption, "options", x.options)
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (s *Select) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	var cur any
	if s.AttrCurrentOption != nil {
		cur = *s.AttrCurrentOption
	}
	opts := pyval.NewList()
	for _, o := range s.AttrOptions {
		opts.Items = append(opts.Items, o)
	}
	return &selectExtraData{cur, opts}, nil
}

func (s *Select) restoredSet() bool                      { return s.AttrCurrentOption != nil }
func (s *Select) restoreLastStateState(*core.State) bool { return true }
func (s *Select) extraFromDict(d *pyval.Dict) any {
	cur, ok1 := d.GetStr("current_option")
	opts, ok2 := d.GetStr("options")
	if !ok1 || !ok2 {
		return nil
	}
	return &selectExtraData{cur, opts}
}

// restoreExtraData is restore_extra_data.
// shortcut: stored options that are not a list become no options; HA
// keeps whatever was stored.
func (s *Select) restoreExtraData(extra any) {
	x := extra.(*selectExtraData)
	s.AttrCurrentOption = optStr(x.currentOption)
	s.AttrOptions = []string{}
	if l, ok := x.options.(*pyval.List); ok {
		for _, o := range l.Items {
			s.AttrOptions = append(s.AttrOptions, pyval.Str(o))
		}
	}
}

// AddedToHass implements entity.AddedToHass.
func (s *Select) AddedToHass(ctx context.Context) error {
	if err := s.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	s.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (s *Select) EntityIDChanged(string) { s.entityIDChanged() }
