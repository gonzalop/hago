package flow

import (
	"errors"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

// testHooks start flows at the step named by the handler key.
type testHooks struct{ new func(f *Flow) Handler }

func (h testHooks) CreateFlow(f *Flow, _, _ *pyval.Dict) (Handler, error) {
	f.InitStep = f.Handler.(string)
	return h.new(f), nil
}
func (testHooks) FinishFlow(_ *Flow, r *Result) (*Result, error) { return r, nil }
func (testHooks) Removed(*Flow)                                  {}

type namedSteps struct{ Steps }

func (namedSteps) ClassName() string { return "TestFlow" }

// TestEngine covers what the flow golden does not: unknown steps, step
// type transitions and a flow removed while its step runs.
func TestEngine(t *testing.T) {
	var m *Manager
	m = NewManager(Options{Hooks: testHooks{func(f *Flow) Handler {
		return namedSteps{Steps{
			"ext": func(in *pyval.Dict) (*Result, error) {
				if in == nil {
					return f.ExternalStep("ext", "https://x", nil), nil
				}
				return f.ShowForm(FormOpts{StepID: "ext"}), nil
			},
			"gone": func(*pyval.Dict) (*Result, error) {
				_ = m.Abort(f.ID)
				return f.ShowForm(FormOpts{StepID: "gone"}), nil
			},
			"jump": func(*pyval.Dict) (*Result, error) { return f.ShowForm(FormOpts{StepID: "nope"}), nil },
		}}
	}}})
	r, err := m.Init("ext", nil, nil)
	if err != nil || r.Type != ExternalStep {
		t.Fatalf("init: %v %+v", err, r)
	}
	if _, err := m.Configure(r.FlowID, pyval.NewDict()); err == nil ||
		err.Error() != "External step can only transition to external step or external step done." {
		t.Fatalf("transition: %v", err)
	}
	if _, err := m.Init("gone", nil, nil); !isType[*UnknownFlow](err) {
		t.Errorf("removed during step: %v", err)
	}
	for step, want := range map[string]string{"jump": "nope", "missing": "missing"} {
		_, err := m.Init(step, nil, nil)
		us, ok := errors.AsType[*UnknownStep](err)
		if !ok || us.Msg != "Handler TestFlow doesn't support step "+want {
			t.Errorf("%s: %v", step, err)
		}
	}
	if got := len(m.Progress(true)); got != 1 {
		t.Errorf("flows in progress: %d, want the external one", got)
	}
}

func isType[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}
