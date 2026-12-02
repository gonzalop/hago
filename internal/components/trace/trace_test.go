package trace

import (
	"context"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestStopBeforeQueryPreservesSavedTraces(t *testing.T) {
	dir := t.TempDir()

	// Session 1: store a trace and stop cleanly so it is persisted.
	h1 := core.New(core.Options{ConfigDir: dir})
	tr1 := Setup(h1, nil)
	ctx1, at := NewActionTrace(context.Background(), h1, "automation", new("test"), pyval.DictOf("id", "test"), nil, core.NewContext("", ""))
	at.Finished(ctx1)
	tr1.Store(at, 5)
	_ = h1.Bus.Fire(core.EventHomeAssistantStop, nil, core.OriginLocal, nil)

	// Session 2: start and immediately stop without querying traces.
	h2 := core.New(core.Options{ConfigDir: dir})
	Setup(h2, nil)
	_ = h2.Bus.Fire(core.EventHomeAssistantStop, nil, core.OriginLocal, nil)

	// Session 3: saved trace from session 1 must still be present.
	h3 := core.New(core.Options{ConfigDir: dir})
	tr3 := Setup(h3, nil)
	got := tr3.Get("automation.test", at.RunID())
	if got == nil {
		t.Fatal("saved trace was wiped on restart without trace queries")
	}
}

func TestRestoreConcurrentWaitsForLoad(t *testing.T) {
	dir := t.TempDir()

	h1 := core.New(core.Options{ConfigDir: dir})
	tr1 := Setup(h1, nil)
	ctx1, at := NewActionTrace(context.Background(), h1, "automation", new("conc"), pyval.DictOf("id", "conc"), nil, core.NewContext("", ""))
	at.Finished(ctx1)
	tr1.Store(at, 5)
	_ = h1.Bus.Fire(core.EventHomeAssistantStop, nil, core.OriginLocal, nil)

	h2 := core.New(core.Options{ConfigDir: dir})
	tr2 := Setup(h2, nil)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if tr2.Get("automation.conc", at.RunID()) == nil {
				t.Errorf("concurrent Get missed restored trace")
			}
		})
	}
	wg.Wait()
}

func TestExtendedDictConcurrentFinish(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	defer h.Stop(context.Background())

	for range 50 {
		ctx, at := NewActionTrace(context.Background(), h, "automation", new("race"), pyval.DictOf("id", "race"), nil, core.NewContext("", ""))
		var wg sync.WaitGroup
		wg.Go(func() {
			_ = at.ExtendedDict()
		})
		wg.Go(func() {
			at.Finished(ctx)
		})
		wg.Wait()

		final := at.ExtendedDict()
		if st := final.Value("state"); st != "stopped" {
			t.Fatalf("cached ExtendedDict state = %v, want stopped", st)
		}
	}
}
