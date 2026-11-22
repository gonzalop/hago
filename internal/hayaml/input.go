package hayaml

import (
	"sort"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// UndefinedSubstitutionError is annotatedyaml.input.UndefinedSubstitution.
type UndefinedSubstitutionError struct {
	Input string
}

func (e *UndefinedSubstitutionError) Error() string {
	return "No substitution found for input " + e.Input
}

func (e *UndefinedSubstitutionError) Unwrap() error {
	return &core.HomeAssistantError{Msg: e.Error()}
}

// ExtractInputs is annotatedyaml.input.extract_inputs: all !input names in obj.
func ExtractInputs(obj any) map[string]bool {
	found := map[string]bool{}
	extractInputs(obj, found)
	return found
}

// ExtractInputsSorted returns ExtractInputs sorted for deterministic error messages.
func ExtractInputsSorted(obj any) []string {
	m := ExtractInputs(obj)
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func extractInputs(obj any, found map[string]bool) {
	switch x := obj.(type) {
	case InputRef:
		found[x.Name] = true
	case *InputRef:
		if x != nil {
			found[x.Name] = true
		}
	case *pyval.List:
		if x == nil {
			return
		}
		for _, v := range x.Items {
			extractInputs(v, found)
		}
	case *pyval.Dict:
		if x == nil {
			return
		}
		for i := range x.Len() {
			_, v := x.At(i)
			extractInputs(v, found)
		}
	}
}

// Substitute is annotatedyaml.input.substitute: replaces !input nodes using subs.
func Substitute(obj any, subs *pyval.Dict) (any, error) {
	switch x := obj.(type) {
	case InputRef:
		if subs != nil {
			if v, ok := subs.GetStr(x.Name); ok {
				return v, nil
			}
		}
		return nil, &UndefinedSubstitutionError{Input: x.Name}
	case *InputRef:
		if x == nil {
			return nil, nil
		}
		if subs != nil {
			if v, ok := subs.GetStr(x.Name); ok {
				return v, nil
			}
		}
		return nil, &UndefinedSubstitutionError{Input: x.Name}
	case *pyval.List:
		if x == nil {
			return nil, nil
		}
		out := pyval.NewList()
		out.Items = make([]any, len(x.Items))
		for i, v := range x.Items {
			sv, err := Substitute(v, subs)
			if err != nil {
				return nil, err
			}
			out.Items[i] = sv
		}
		return out, nil
	case *pyval.Dict:
		if x == nil {
			return nil, nil
		}
		out := pyval.NewDict()
		for i := range x.Len() {
			k, v := x.At(i)
			sv, err := Substitute(v, subs)
			if err != nil {
				return nil, err
			}
			if err := out.Set(k, sv); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return obj, nil
}
