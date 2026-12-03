package trace_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/automation"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	"github.com/gonzalop/hago/internal/components/trace"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
	"github.com/gonzalop/hago/internal/wsapi"
)

const goldenCtx = "01J0000000000000000000000A"

type goldenCase struct {
	Name, YAML string
	Storage    json.RawMessage
	Steps      []struct {
		Step json.RawMessage
	}
}

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

var (
	runIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	ulidRe  = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	// serviceNotFound is ServiceNotFound's message; HA's goldens have its
	// translation key (no translations are loaded there).
	serviceNotFound = regexp.MustCompile(`^Action \S+ not found\.?$`)
)

// normalizer is the recorder's normalize: run and context ids become
// {run:N} and {ctx:N} in first-seen order, dicts walked in order.
type normalizer struct {
	ids        map[string]string
	runs, ctxs int
}

func (n *normalizer) norm(v any) any {
	switch x := v.(type) {
	case string:
		if serviceNotFound.MatchString(x) {
			return "service_not_found"
		}
		if r, ok := n.ids[x]; ok {
			return r
		}
		switch {
		case x != goldenCtx && runIDRe.MatchString(x):
			n.ids[x] = "{run:" + pyval.Str(int64(n.runs)) + "}"
			n.runs++
			return n.ids[x]
		case x != goldenCtx && ulidRe.MatchString(x):
			n.ids[x] = "{ctx:" + pyval.Str(int64(n.ctxs)) + "}"
			n.ctxs++
			return n.ids[x]
		}
		return x
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			nk := n.norm(k)
			_ = out.Set(nk, n.norm(item))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, n.norm(item))
		}
		return out
	}
	return v
}

func fromJSON(t *testing.T, raw []byte) any {
	t.Helper()
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return v
}

// TestGolden replays testdata/golden/trace/cases.json (tools/golden/run.sh
// trace).
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/trace/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []goldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	var whole []json.RawMessage
	if err := json.Unmarshal(raw, &whole); err != nil {
		t.Fatal(err)
	}
	for i, gc := range cases {
		want := fromJSON(t, whole[i]).(*pyval.Dict)
		want.Delete("storage")
		t.Run(gc.Name, func(t *testing.T) { replay(t, gc, want) })
	}
}

func replay(t *testing.T, gc goldenCase, want *pyval.Dict) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(gc.YAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if gc.Storage != nil {
		if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, storage.Dir, "trace.saved_traces"), gc.Storage, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.DiscardHandler)
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	engine := script.Shared(h)
	engine.SetCV(acv.New(template.NewProductionEnv(h, testConfig{}, m)))
	engine.SetEntities(reg.Entities)

	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: httpapi.NewServer(h, sc, httpapi.Options{}), Config: coreconfig.New(h, coreconfig.Options{})})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	trace.Setup(h, ws)

	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if automation.HasConfig(cfg) {
		if _, err := automation.Setup(ctx, automation.Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load}); err != nil {
			t.Fatal(err)
		}
	}
	if scriptcomp.HasConfig(cfg) {
		if _, err := scriptcomp.Setup(ctx, scriptcomp.Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load}); err != nil {
			t.Fatal(err)
		}
	}
	h.Start()
	h.BlockTillDone()

	var mu sync.Mutex
	var sent []any
	lastRun := ""
	conn := ws.LocalConn(admin, func(b []byte) {
		m := fromJSON(t, b).(*pyval.Dict)
		if typ, _ := m.GetStr("type"); typ == "event" {
			if ev, ok := m.Get("event"); ok {
				if d, ok := ev.(*pyval.Dict); ok {
					if r, ok := d.GetStr("run_id"); ok {
						mu.Lock()
						lastRun = pyval.Str(r)
						mu.Unlock()
					}
				}
			}
		}
		mu.Lock()
		sent = append(sent, m)
		mu.Unlock()
	})
	take := func() []any {
		mu.Lock()
		defer mu.Unlock()
		out := sent
		sent = nil
		return out
	}
	var msgID int64
	send := func(msg *pyval.Dict) []any {
		msgID++
		d := pyval.DictOf("id", msgID)
		for i := range msg.Len() {
			k, v := msg.At(i)
			_ = d.Set(k, v)
		}
		conn.Handle(d)
		h.BlockTillDone()
		return take()
	}

	out := pyval.DictOf("name", gc.Name, "yaml", gc.YAML)
	steps := pyval.NewList()
	hctx := &core.Context{ID: goldenCtx}
	for _, gs := range gc.Steps {
		var step struct {
			Call    []json.RawMessage
			Spawn   []json.RawMessage
			Fire    []json.RawMessage
			Set     []string
			Advance float64
			WS      json.RawMessage
			Close   bool
		}
		if err := json.Unmarshal(gs.Step, &step); err != nil {
			t.Fatal(err)
		}
		rec := pyval.DictOf("step", fromJSON(t, gs.Step))
		call := func(ctx context.Context, parts []json.RawMessage) error {
			var domain, service string
			_ = json.Unmarshal(parts[0], &domain)
			_ = json.Unmarshal(parts[1], &service)
			_, err := h.Services.Call(ctx, domain, service, fromJSON(t, parts[2]).(*pyval.Dict), core.CallOptions{Blocking: true, Context: hctx})
			return err
		}
		var stepErr error
		switch {
		case step.Call != nil:
			stepErr = call(ctx, step.Call)
		case step.Spawn != nil:
			h.Go(ctx, func(ctx context.Context) { _ = call(ctx, step.Spawn) })
		case step.Fire != nil:
			var typ string
			_ = json.Unmarshal(step.Fire[0], &typ)
			_ = h.Bus.Fire(typ, fromJSON(t, step.Fire[1]).(*pyval.Dict), core.OriginLocal, hctx)
		case step.Set != nil:
			_ = h.States.Set(step.Set[0], step.Set[1], nil, core.SetOptions{Context: hctx})
		case step.Advance != 0:
			clk.Advance(time.Duration(step.Advance * float64(time.Second)))
		case step.WS != nil:
			mu.Lock()
			raw := strings.ReplaceAll(string(step.WS), `"@run"`, `"`+lastRun+`"`)
			mu.Unlock()
			_ = rec.Set("ws", pyval.NewList(send(fromJSON(t, []byte(raw)).(*pyval.Dict))...))
		case step.Close:
			conn.CancelSubscriptions()
		}
		h.BlockTillDone()
		if stepErr != nil {
			_ = rec.Set("error", stepErr.Error())
		}
		if more := take(); len(more) > 0 {
			l, _ := rec.GetStr("ws")
			ll, _ := l.(*pyval.List)
			if ll == nil {
				ll = pyval.NewList()
			}
			ll.Items = append(ll.Items, more...)
			_ = rec.Set("ws", ll)
		}
		steps.Items = append(steps.Items, rec)
	}
	_ = out.Set("steps", steps)
	lists := pyval.NewDict()
	gets := pyval.NewList()
	for _, domain := range []string{"automation", "script"} {
		l := send(pyval.DictOf("type", "trace/list", "domain", domain))[0].(*pyval.Dict)
		_ = lists.Set(domain, l)
		res, _ := l.GetStr("result")
		rl, _ := res.(*pyval.List)
		if rl == nil {
			continue
		}
		for _, x := range rl.Items {
			tr := x.(*pyval.Dict)
			item, _ := tr.GetStr("item_id")
			run, _ := tr.GetStr("run_id")
			gets.Items = append(gets.Items, send(pyval.DictOf("type", "trace/get", "domain", domain, "item_id", item, "run_id", run))[0])
		}
	}
	_ = out.Set("lists", lists)
	_ = out.Set("gets", gets)
	_ = out.Set("contexts", send(pyval.DictOf("type", "trace/contexts"))[0])
	h.Stop(ctx)
	if _, ok := want.GetStr("saved"); ok {
		b, err := os.ReadFile(filepath.Join(dir, storage.Dir, "trace.saved_traces"))
		if err != nil {
			t.Fatal(err)
		}
		d := fromJSON(t, b).(*pyval.Dict)
		data, _ := d.GetStr("data")
		_ = out.Set("saved", data)
	}

	got := (&normalizer{ids: map[string]string{}}).norm(out).(*pyval.Dict)
	compare(t, got, want)
}

// compare reports where the case differs: the first differing value of
// each top-level part, by path.
func compare(t *testing.T, got, want *pyval.Dict) {
	t.Helper()
	for i := range want.Len() {
		k, w := want.At(i)
		g, _ := got.Get(k)
		if p, gs, ws, ok := diff(pyval.Str(k), g, w); !ok {
			t.Errorf("%s:\n got %s\nwant %s", p, gs, ws)
		}
	}
}

func diff(path string, g, w any) (string, string, string, bool) {
	gd, gok := g.(*pyval.Dict)
	wd, wok := w.(*pyval.Dict)
	if gok && wok {
		gk, wk := pyval.Repr(keys(gd)), pyval.Repr(keys(wd))
		if gk != wk {
			return path + " keys", gk, wk, false
		}
		for i := range wd.Len() {
			k, wv := wd.At(i)
			gv, _ := gd.Get(k)
			if p, a, b, ok := diff(path+"/"+pyval.Str(k), gv, wv); !ok {
				return p, a, b, false
			}
		}
		return "", "", "", true
	}
	gl, gok := g.(*pyval.List)
	wl, wok := w.(*pyval.List)
	if gok && wok && len(gl.Items) == len(wl.Items) {
		for j := range wl.Items {
			if p, a, b, ok := diff(path+"["+pyval.Str(int64(j))+"]", gl.Items[j], wl.Items[j]); !ok {
				return p, a, b, false
			}
		}
		return "", "", "", true
	}
	gs, ws := pyval.Repr(g), pyval.Repr(w)
	return path, gs, ws, gs == ws
}

func keys(d *pyval.Dict) *pyval.List {
	l := pyval.NewList()
	for i := range d.Len() {
		k, _ := d.At(i)
		l.Items = append(l.Items, k)
	}
	return l
}
