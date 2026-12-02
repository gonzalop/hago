package hayaml

import (
	"errors"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestExtractInputsAndSubstitute(t *testing.T) {
	yamlSrc := `
a: !input first
b:
  - !input second
  - plain
  - nested: !input first
`
	v, err := (&Loader{}).Parse("test.yaml", []byte(yamlSrc))
	if err != nil {
		t.Fatal(err)
	}
	py, err := ToPy(v, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := ExtractInputsSorted(py)
	if len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("ExtractInputsSorted = %v, want [first second]", got)
	}

	sub, err := Substitute(py, pyval.DictOf("first", "hello", "second", int64(42)))
	if err != nil {
		t.Fatal(err)
	}
	if repr := pyval.Repr(sub); repr != "{'a': 'hello', 'b': [42, 'plain', {'nested': 'hello'}]}" {
		t.Fatalf("Substitute = %s", repr)
	}

	if _, err := Substitute(py, pyval.DictOf("first", "hello")); err == nil {
		t.Fatal("expected UndefinedSubstitutionError")
	} else {
		var u *UndefinedSubstitutionError
		if !errors.As(err, &u) || u.Input != "second" {
			t.Fatalf("err = %T (%v), want UndefinedSubstitutionError(second)", err, err)
		}
	}

	dumped, err := Dump(FromPy(py))
	if err != nil {
		t.Fatal(err)
	}
	wantDump := "a: !input first\nb:\n- !input second\n- plain\n- nested: !input first\n"
	if string(dumped) != wantDump {
		t.Fatalf("Dump(FromPy(py)):\n got:\n%s\nwant:\n%s", dumped, wantDump)
	}
}

func TestSubstituteCycleGuard(t *testing.T) {
	// Cyclic list must return an error.
	cycList := pyval.NewList()
	cycList.Items = append(cycList.Items, cycList)
	if _, err := Substitute(cycList, nil); err == nil {
		t.Fatal("expected error for cyclic list")
	}

	// Cyclic dict must return an error.
	cycDict := pyval.NewDict()
	_ = cycDict.Set("self", cycDict)
	if _, err := Substitute(cycDict, nil); err == nil {
		t.Fatal("expected error for cyclic dict")
	}

	// Non-cyclic shared DAG alias must still succeed.
	shared := pyval.NewList(&InputRef{Name: "x"})
	dag := pyval.DictOf("a", shared, "b", shared)
	out, err := Substitute(dag, pyval.DictOf("x", "ok"))
	if err != nil {
		t.Fatalf("shared non-cyclic DAG failed: %v", err)
	}
	if repr := pyval.Repr(out); repr != "{'a': ['ok'], 'b': ['ok']}" {
		t.Fatalf("DAG Substitute = %s", repr)
	}
}
