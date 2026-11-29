package hayaml

import (
	"fmt"
	"sort"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

const maxSubstituteNodes = 200_000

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
	extractInputs(obj, found, map[any]bool{})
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

func extractInputs(obj any, found map[string]bool, seen map[any]bool) {
	switch x := obj.(type) {
	case InputRef:
		found[x.Name] = true
	case *InputRef:
		if x != nil {
			found[x.Name] = true
		}
	case *pyval.List:
		if x == nil || seen[x] {
			return
		}
		seen[x] = true
		for _, v := range x.Items {
			extractInputs(v, found, seen)
		}
	case *pyval.Dict:
		if x == nil || seen[x] {
			return
		}
		seen[x] = true
		for i := range x.Len() {
			_, v := x.At(i)
			extractInputs(v, found, seen)
		}
	}
}

// Substitute is annotatedyaml.input.substitute: replaces !input nodes using subs.
func Substitute(obj any, subs *pyval.Dict) (any, error) {
	s := &substituter{
		subs: subs,
		done: map[any]any{},
		busy: map[any]bool{},
	}
	return s.walk(obj)
}

type substituter struct {
	subs  *pyval.Dict
	done  map[any]any
	busy  map[any]bool
	nodes int
}

func (s *substituter) walk(obj any) (any, error) {
	s.nodes++
	if s.nodes > maxSubstituteNodes {
		return nil, fmt.Errorf("YAML substitution exceeds maximum node count (%d)", maxSubstituteNodes)
	}
	switch x := obj.(type) {
	case InputRef:
		if s.subs != nil {
			if v, ok := s.subs.GetStr(x.Name); ok {
				return v, nil
			}
		}
		return nil, &UndefinedSubstitutionError{Input: x.Name}
	case *InputRef:
		if x == nil {
			return nil, nil
		}
		if s.subs != nil {
			if v, ok := s.subs.GetStr(x.Name); ok {
				return v, nil
			}
		}
		return nil, &UndefinedSubstitutionError{Input: x.Name}
	case *pyval.List:
		if x == nil {
			return nil, nil
		}
		if out, ok := s.done[x]; ok {
			return out, nil
		}
		if s.busy[x] {
			return nil, fmt.Errorf("recursive list in YAML substitution")
		}
		s.busy[x] = true
		out := pyval.NewList()
		out.Items = make([]any, len(x.Items))
		s.done[x] = out
		for i, v := range x.Items {
			sv, err := s.walk(v)
			if err != nil {
				delete(s.busy, x)
				return nil, err
			}
			out.Items[i] = sv
		}
		delete(s.busy, x)
		return out, nil
	case *pyval.Dict:
		if x == nil {
			return nil, nil
		}
		if out, ok := s.done[x]; ok {
			return out, nil
		}
		if s.busy[x] {
			return nil, fmt.Errorf("recursive dict in YAML substitution")
		}
		s.busy[x] = true
		out := pyval.NewDict()
		s.done[x] = out
		for i := range x.Len() {
			k, v := x.At(i)
			sv, err := s.walk(v)
			if err != nil {
				delete(s.busy, x)
				return nil, err
			}
			if err := out.Set(k, sv); err != nil {
				delete(s.busy, x)
				return nil, err
			}
		}
		delete(s.busy, x)
		return out, nil
	}
	return obj, nil
}
