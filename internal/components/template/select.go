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

// Select is TemplateSelect.
type Select struct {
	selectcomp.Entity
	common
}

func newSelect(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *Select {
	s := &Select{}
	s.init(s, env, h, conf, selectcomp.Domain, []string{selectcomp.AttrOptions}, true, "state")
	s.Attr.UniqueID = uid
	s.Attr.ShouldPoll = entity.Set(false)
	s.AttrOptions = []string{}
	s.setupStateTemplate("_attr_current_option", s.string, nil, func(v any) { s.AttrCurrentOption = optStr(v) })
	s.setupTemplate("options", "_attr_options", s.listOfStrings, func(v any) {
		l, _ := v.([]string)
		s.AttrOptions = l
	})
	s.scripts = scriptOptions(conf, "select_option")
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
func (s *Select) SelectOption(_ context.Context, option string) error {
	var assumed bool
	s.Mutate(func() { assumed = s.assumedState })
	if assumed {
		entity.Apply(s, func() { s.AttrCurrentOption = &option })
	}
	return s.runScript("select_option")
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
