package blueprint_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/compat"
	automationcomp "github.com/gonzalop/hago/internal/components/automation"
	"github.com/gonzalop/hago/internal/components/blueprint"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	templatecomp "github.com/gonzalop/hago/internal/components/template"
	tracecomp "github.com/gonzalop/hago/internal/components/trace"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
	"github.com/gonzalop/hago/internal/wsapi"
)

const goldenCtx = "01J0000000000000000000000A"

type goldenFile struct {
	Imports          map[string]importMock `json:"imports"`
	ModelCases       []modelCase           `json:"model_cases"`
	IntegrationCases []integrationCase     `json:"integration_cases"`
}

type importMock struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type modelCase struct {
	Name            string          `json:"name"`
	YAML            string          `json:"yaml"`
	ExpectedDomain  string          `json:"expected_domain"`
	Error           string          `json:"error"`
	Domain          string          `json:"domain"`
	BPName          string          `json:"bp_name"`
	Inputs          json.RawMessage `json:"inputs"`
	InputVisibility json.RawMessage `json:"input_visibility"`
	ValidationErrs  json.RawMessage `json:"validation_errors"`
	YAMLDump        string          `json:"yaml_dump"`
	Substitutions   []struct {
		Name              string          `json:"name"`
		Input             json.RawMessage `json:"input"`
		InputsWithDefault json.RawMessage `json:"inputs_with_default"`
		Substituted       json.RawMessage `json:"substituted"`
		Error             string          `json:"error"`
	} `json:"substitutions"`
}

type integrationStep struct {
	Step            json.RawMessage `json:"step"`
	WSResult        json.RawMessage `json:"ws_result"`
	BlueprintInputs json.RawMessage `json:"blueprint_inputs"`
	Status          int             `json:"status"`
	Body            json.RawMessage `json:"body"`
	Error           string          `json:"error"`
	Logs            []string        `json:"logs"`
	Events          json.RawMessage `json:"events"`
	States          json.RawMessage `json:"states"`
	Issues          json.RawMessage `json:"issues"`
}

type integrationCase struct {
	Name  string            `json:"name"`
	YAML  string            `json:"yaml"`
	Files map[string]string `json:"files"`
	Steps []integrationStep `json:"steps"`
}

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

type mockTransport struct {
	mocks map[string]importMock
}

func (mt *mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL.String()
	m, ok := mt.mocks[u]
	if !ok {
		return &http.Response{
			StatusCode: 404,
			Body:       io.NopCloser(strings.NewReader("Not found")),
			Header:     make(http.Header),
		}, nil
	}
	return &http.Response{
		StatusCode: m.Status,
		Body:       io.NopCloser(strings.NewReader(m.Body)),
		Header:     make(http.Header),
	}, nil
}

type capture struct {
	mu    sync.Mutex
	dir   string
	lines []string
}

func (c *capture) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	name := "?"
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			name = a.Value.String()
		}
		return true
	})
	level := "WARNING"
	if r.Level >= slog.LevelError {
		level = "ERROR"
	}
	c.mu.Lock()
	c.lines = append(c.lines, level+" "+name+": "+strings.ReplaceAll(r.Message, c.dir, "<config>"))
	c.mu.Unlock()
	return nil
}
func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }
func (c *capture) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.lines
	c.lines = nil
	return out
}

func fromJSON(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatalf("FromJSON %s: %v", raw, err)
	}
	return v
}

func parseTestYAML(t *testing.T, s string) *pyval.Dict {
	t.Helper()
	v, err := (&hayaml.Loader{}).Parse("<yaml>", []byte(s))
	if err != nil {
		t.Fatal(err)
	}
	py, err := hayaml.ToPy(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	return py.(*pyval.Dict)
}

func jsonable(v any) any {
	switch x := v.(type) {
	case hayaml.InputRef:
		return pyval.DictOf("__input__", x.Name)
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(pyval.Str(k), jsonable(val))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, jsonable(it))
		}
		return out
	}
	return v
}

func normRepr(t *testing.T, v any) string {
	t.Helper()
	s, err := pyval.JSONDumps(jsonable(v), pyval.JSONOptions{Indent: -1})
	if err != nil {
		t.Fatal(err)
	}
	return pyval.Repr(fromJSON(t, json.RawMessage(s)))
}

func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/blueprint/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var gf goldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatal(err)
	}

	t.Run("models", func(t *testing.T) {
		for _, mc := range gf.ModelCases {
			t.Run(mc.Name, func(t *testing.T) {
				replayModel(t, mc)
			})
		}
	})
	for _, ic := range gf.IntegrationCases {
		t.Run(ic.Name, func(t *testing.T) {
			replayIntegration(t, ic, gf.Imports)
		})
	}
}

func replayModel(t *testing.T, mc modelCase) {
	data := parseTestYAML(t, mc.YAML)
	bp, err := blueprint.NewBlueprint(data, blueprint.SpecOptions{
		Path:           "test.yaml",
		ExpectedDomain: mc.ExpectedDomain,
		Schema:         blueprint.BlueprintSchema,
	})
	if mc.Error != "" {
		if err == nil {
			t.Fatalf("got nil error, want %q", mc.Error)
		}
		if err.Error() != mc.Error {
			t.Errorf("error:\n got %q\nwant %q", err.Error(), mc.Error)
		}
		return
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mc.Name == "valid_sections_visibility_defaults_and_yaml" {
		src := "https://example.org/bp.yaml"
		bp.UpdateMetadata(&src)
	}
	if bp.Domain != mc.Domain {
		t.Errorf("domain = %q, want %q", bp.Domain, mc.Domain)
	}
	if bp.Name() != mc.BPName {
		t.Errorf("name = %q, want %q", bp.Name(), mc.BPName)
	}
	if got, want := normRepr(t, bp.Inputs()), pyval.Repr(fromJSON(t, mc.Inputs)); got != want {
		t.Errorf("inputs:\n got %s\nwant %s", got, want)
	}
	visDict := pyval.NewDict()
	for _, fv := range bp.InputVisibility() {
		_ = visDict.Set(fv.Name, fv.Visible)
	}
	if got, want := normRepr(t, visDict), pyval.Repr(fromJSON(t, mc.InputVisibility)); got != want {
		t.Errorf("input_visibility:\n got %s\nwant %s", got, want)
	}
	var valErrs any
	if errs := bp.Validate(compat.PinnedVersion); len(errs) > 0 {
		l := pyval.NewList()
		for _, e := range errs {
			l.Items = append(l.Items, e)
		}
		valErrs = l
	}
	if got, want := normRepr(t, valErrs), pyval.Repr(fromJSON(t, mc.ValidationErrs)); got != want {
		t.Errorf("validation_errors:\n got %s\nwant %s", got, want)
	}
	dumped, err := bp.YAML()
	if err != nil {
		t.Fatal(err)
	}
	if dumped != mc.YAMLDump {
		t.Errorf("yaml_dump:\n got:\n%s\nwant:\n%s", dumped, mc.YAMLDump)
	}

	for _, sc := range mc.Substitutions {
		t.Run(sc.Name, func(t *testing.T) {
			inp := fromJSON(t, sc.Input)
			bi := blueprint.NewInputs(bp, pyval.DictOf("use_blueprint", pyval.DictOf("path", "test.yaml", "input", inp)))
			err := bi.Validate()
			if err == nil {
				if got, want := normRepr(t, bi.InputsWithDefault()), pyval.Repr(fromJSON(t, sc.InputsWithDefault)); got != want {
					t.Errorf("inputs_with_default:\n got %s\nwant %s", got, want)
				}
				sub, serr := bi.Substitute()
				if serr != nil {
					err = serr
				} else if got, want := normRepr(t, sub), pyval.Repr(fromJSON(t, sc.Substituted)); got != want {
					t.Errorf("substituted:\n got %s\nwant %s", got, want)
				}
			}
			if sc.Error != "" {
				if err == nil {
					t.Fatalf("got nil error, want %q", sc.Error)
				}
				if err.Error() != sc.Error {
					t.Errorf("error:\n got %q\nwant %q", err.Error(), sc.Error)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func replayIntegration(t *testing.T, gc integrationCase, mocks map[string]importMock) {
	dir := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(config.YAMLFile, gc.YAML)
	for rel, content := range gc.Files {
		write(rel, content)
	}

	logs := &capture{dir: dir}
	log := slog.New(logs)
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}

	m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	tplEnv := template.NewProductionEnv(h, testConfig{}, m)
	engine := script.Shared(h)
	engine.SetCV(acv.New(tplEnv))
	engine.SetEntities(reg.Entities)

	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	cc := coreconfig.New(h, coreconfig.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{
		Auth: am, HTTP: httpapi.NewServer(h, sc, httpapi.Options{}), Config: cc, Entities: m, Log: log, Templates: tplEnv,
	})
	if err != nil {
		t.Fatal(err)
	}
	tracecomp.Setup(h, ws)
	bpReg := blueprint.SetupWithOptions(blueprint.Options{
		Hass:       h,
		WS:         ws,
		HTTPClient: &http.Client{Transport: &mockTransport{mocks: mocks}},
	})
	bpReg.SetHAVersion(compat.PinnedVersion)

	var mu sync.Mutex
	var events []any
	for _, typ := range []string{"test_event", automationcomp.EventAutomationReloaded, "event_template_reloaded"} {
		h.Bus.Listen(typ, func(ev *core.Event) {
			data := pyval.NewDict()
			if ev.Data != nil {
				for i := range ev.Data.Len() {
					k, v := ev.Data.At(i)
					if k == "run_id" {
						continue
					}
					_ = data.Set(k, v)
				}
			}
			mu.Lock()
			events = append(events, pyval.DictOf("type", ev.Type, "data", data))
			mu.Unlock()
		}, nil)
	}

	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	views := map[string]*configedit.View{}
	a, err := automationcomp.Setup(ctx, automationcomp.Options{Entities: m, Issues: reg.Issues, WS: ws, Config: cfg, Load: load})
	if err != nil {
		t.Fatal(err)
	}
	views["automation"] = a.Editor(reg.Entities)
	s, err := scriptcomp.Setup(ctx, scriptcomp.Options{Entities: m, Issues: reg.Issues, WS: ws, Config: cfg, Load: load})
	if err != nil {
		t.Fatal(err)
	}
	views["script"] = s.Editor(reg.Entities)
	if _, err := templatecomp.Setup(ctx, templatecomp.Options{Entities: m, Templates: tplEnv, Config: cfg, Load: load}); err != nil {
		t.Fatal(err)
	}
	h.Start()
	h.BlockTillDone()

	var wsMu sync.Mutex
	var wsSent []string
	lc := ws.LocalConn(admin, func(b []byte) {
		wsMu.Lock()
		wsSent = append(wsSent, string(b))
		wsMu.Unlock()
	})
	wsID := int64(0)
	callWS := func(reqJSON json.RawMessage) *pyval.Dict {
		wsID++
		req := fromJSON(t, reqJSON).(*pyval.Dict)
		_ = req.Set("id", wsID)
		lc.Handle(req)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			h.BlockTillDone()
			wsMu.Lock()
			msgs := wsSent
			wsSent = nil
			wsMu.Unlock()
			for _, rawMsg := range msgs {
				msg := fromJSON(t, []byte(rawMsg)).(*pyval.Dict)
				if idVal, ok := msg.GetStr("id"); ok && pyval.Equal(idVal, wsID) {
					msg.Delete("id")
					return msg
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for WS response to %s", reqJSON)
		return nil
	}

	gotStates := func() *pyval.Dict {
		out := pyval.NewDict()
		all := h.States.All()
		slices.SortFunc(all, func(a, b *core.State) int { return strings.Compare(a.EntityID, b.EntityID) })
		for _, s := range all {
			dom, _, _ := strings.Cut(s.EntityID, ".")
			if dom != "automation" && dom != "script" && dom != "sensor" && dom != "binary_sensor" {
				continue
			}
			attrs := pyval.NewDict()
			for i := range s.Attributes.Len() {
				k, v := s.Attributes.At(i)
				if k == "last_triggered" {
					continue
				}
				_ = attrs.Set(k, v)
			}
			_ = out.Set(s.EntityID, pyval.DictOf("state", s.State, "attributes", attrs))
		}
		return out
	}

	gotIssues := func() *pyval.Dict {
		out := pyval.NewDict()
		byDom := map[string][]*registry.IssueEntry{}
		for _, it := range reg.Issues.List() {
			if !it.Active || (it.Domain != "automation" && it.Domain != "script") {
				continue
			}
			byDom[it.Domain] = append(byDom[it.Domain], it)
		}
		for _, dom := range []string{"automation", "script"} {
			items := byDom[dom]
			slices.SortFunc(items, func(a, b *registry.IssueEntry) int { return strings.Compare(a.IssueID, b.IssueID) })
			if len(items) == 0 {
				continue
			}
			l := pyval.NewList()
			for _, it := range items {
				ph := it.TranslationPlaceholders
				if ph == nil {
					ph = pyval.NewDict()
				}
				var sev, tkey any
				if it.Severity != nil {
					sev = *it.Severity
				}
				if it.TranslationKey != nil {
					tkey = *it.TranslationKey
				}
				l.Items = append(l.Items, pyval.DictOf(
					"id", it.IssueID,
					"severity", sev,
					"translation_key", tkey,
					"placeholders", ph,
				))
			}
			_ = out.Set(dom, l)
		}
		return out
	}

	checkStep := func(where string, gs integrationStep) {
		t.Helper()
		h.BlockTillDone()
		if gs.Logs != nil {
			got := filterGoldenLogs(logs.take(), gs.Logs)
			want := filterGoldenLogs(gs.Logs, got)
			if !logsEqual(got, want) {
				t.Errorf("%s logs:\n got %q\nwant %q", where, got, want)
			}
		} else {
			logs.take()
		}

		mu.Lock()
		evList := &pyval.List{Items: events}
		events = nil
		mu.Unlock()
		if got, want := normRepr(t, evList), pyval.Repr(fromJSON(t, gs.Events)); got != want {
			t.Errorf("%s events:\n got %s\nwant %s", where, got, want)
		}
		if got, want := normRepr(t, gotStates()), pyval.Repr(fromJSON(t, gs.States)); got != want {
			t.Errorf("%s states:\n got %s\nwant %s", where, got, want)
		}
		if got, want := normRepr(t, gotIssues()), pyval.Repr(fromJSON(t, gs.Issues)); got != want {
			t.Errorf("%s issues:\n got %s\nwant %s", where, got, want)
		}
	}

	checkStep("start", gc.Steps[0])

	for i, gs := range gc.Steps[1:] {
		step := fromJSON(t, gs.Step).(*pyval.Dict)
		where := "step[" + pyval.Str(int64(i)) + "]"
		switch {
		case hasKey(step, "ws"):
			wsReq, _ := step.GetStr("ws")
			reqDict := wsReq.(*pyval.Dict)
			reqRaw, err := pyval.JSONDumps(reqDict, pyval.JSONOptions{Indent: -1})
			if err != nil {
				t.Fatal(err)
			}
			res := callWS(json.RawMessage(reqRaw))
			typ, _ := reqDict.GetStr("type")
			if typ == "trace/list" {
				if resList, ok := res.GetStr("result"); ok {
					if l, ok := resList.(*pyval.List); ok && len(l.Items) > 0 {
						first := l.Items[0].(*pyval.Dict)
						itemID, _ := first.GetStr("item_id")
						runID, _ := first.GetStr("run_id")
						dom, _ := reqDict.GetStr("domain")
						trReq, _ := pyval.JSONDumps(pyval.DictOf("type", "trace/get", "domain", dom, "item_id", itemID, "run_id", runID), pyval.JSONOptions{Indent: -1})
						trRes := callWS(json.RawMessage(trReq))
						if r, ok := trRes.GetStr("result"); ok {
							if rd, ok := r.(*pyval.Dict); ok {
								bpIn, _ := rd.GetStr("blueprint_inputs")
								if got, want := normRepr(t, bpIn), pyval.Repr(fromJSON(t, gs.BlueprintInputs)); got != want {
									t.Errorf("%s trace blueprint_inputs:\n got %s\nwant %s", where, got, want)
								}
							}
						}
						for _, item := range l.Items {
							d := item.(*pyval.Dict)
							d.Delete("run_id")
							if c, ok := d.GetStr("context"); ok {
								if cd, ok := c.(*pyval.Dict); ok {
									cd.Delete("id")
								}
							}
						}
					}
				}
			}
			if typ == "blueprint/import" && hasKey(res, "error") {
				// Compare error code; YAML parser wording differs slightly between libyaml and go-yaml.
				wantErr := fromJSON(t, gs.WSResult).(*pyval.Dict)
				checkImportError(t, where, res, wantErr)
			} else {
				if got, want := normWSStep(t, typ, res), pyval.Repr(fromJSON(t, gs.WSResult)); got != want {
					t.Errorf("%s ws_result (%v):\n got %s\nwant %s", where, typ, got, want)
				}
			}
		case hasKey(step, "fire"):
			v, _ := step.GetStr("fire")
			args := v.(*pyval.List).Items
			et := pyval.Str(args[0])
			var data *pyval.Dict
			if len(args) > 1 {
				data, _ = args[1].(*pyval.Dict)
			}
			_ = h.Bus.Fire(et, data, core.OriginLocal, core.NewContext(goldenCtx, ""))
		case hasKey(step, "set"):
			v, _ := step.GetStr("set")
			args := v.(*pyval.List).Items
			var attrs *pyval.Dict
			if len(args) > 2 {
				attrs, _ = args[2].(*pyval.Dict)
			}
			_ = h.States.Set(pyval.Str(args[0]), pyval.Str(args[1]), attrs, core.SetOptions{Context: core.NewContext(goldenCtx, "")})
		case hasKey(step, "call"):
			v, _ := step.GetStr("call")
			args := v.(*pyval.List).Items
			d, _ := args[2].(*pyval.Dict)
			_, err := h.Services.Call(ctx, pyval.Str(args[0]), pyval.Str(args[1]), d, core.CallOptions{Blocking: true, Context: core.NewContext(goldenCtx, "")})
			if gs.Error != "" {
				if err == nil {
					t.Errorf("%s error: got nil, want %q", where, gs.Error)
				}
			} else if err != nil {
				t.Errorf("%s unexpected error: %v", where, err)
			}
		case hasKey(step, "write"):
			v, _ := step.GetStr("write")
			args := v.(*pyval.List).Items
			write(pyval.Str(args[0]), pyval.Str(args[1]))
		case hasKey(step, "edit"):
			v, _ := step.GetStr("edit")
			args := v.(*pyval.List).Items
			dom, method, key := pyval.Str(args[0]), pyval.Str(args[1]), pyval.Str(args[2])
			view := views[dom]
			var status int
			var body any
			var err error
			if method == "POST" {
				b, _ := pyval.JSONDumps(args[3], pyval.JSONOptions{Indent: -1})
				status, body, err = view.Post(h, key, bytes.NewBufferString(b))
			} else {
				status, body, err = view.Delete(h, key)
			}
			if err != nil {
				t.Fatalf("%s edit error: %v", where, err)
			}
			if status != gs.Status {
				t.Errorf("%s status = %d, want %d", where, status, gs.Status)
			}
			if got, want := normRepr(t, body), pyval.Repr(fromJSON(t, gs.Body)); got != want {
				t.Errorf("%s edit body:\n got %s\nwant %s", where, got, want)
			}
		}
		checkStep(where, gs)
	}
}

func hasKey(d *pyval.Dict, k string) bool {
	_, ok := d.GetStr(k)
	return ok
}

func normWSStep(t *testing.T, typ any, res *pyval.Dict) string {
	t.Helper()
	// Normalize dict key order on blueprint/list if multiple blueprints exist.
	if typ == "blueprint/list" {
		if r, ok := res.GetStr("result"); ok {
			if rd, ok := r.(*pyval.Dict); ok {
				keys := make([]string, 0, rd.Len())
				for i := range rd.Len() {
					k, _ := rd.At(i)
					keys = append(keys, pyval.Str(k))
				}
				slices.Sort(keys)
				sorted := pyval.NewDict()
				for _, k := range keys {
					v, _ := rd.GetStr(k)
					_ = sorted.Set(k, v)
				}
				copied := res.Copy()
				_ = copied.Set("result", sorted)
				return normRepr(t, copied)
			}
		}
	}
	return normRepr(t, res)
}

func checkImportError(t *testing.T, where string, got, want *pyval.Dict) {
	t.Helper()
	if ge, _ := got.GetStr("success"); ge != false {
		t.Fatalf("%s expected failure, got %s", where, pyval.Repr(got))
	}
	gErr, _ := got.GetStr("error")
	wErr, _ := want.GetStr("error")
	gd, _ := gErr.(*pyval.Dict)
	wd, _ := wErr.(*pyval.Dict)
	if gd == nil || wd == nil {
		t.Fatalf("%s ws_result error mismatch:\n got %s\nwant %s", where, pyval.Repr(got), pyval.Repr(want))
	}
	gCode, _ := gd.GetStr("code")
	wCode, _ := wd.GetStr("code")
	if !pyval.Equal(gCode, wCode) {
		t.Errorf("%s error code = %v, want %v", where, gCode, wCode)
	}
	if wCode == "invalid_format" {
		gMsg, _ := gd.GetStr("message")
		wMsg, _ := wd.GetStr("message")
		if !pyval.Equal(gMsg, wMsg) {
			t.Errorf("%s error message = %v, want %v", where, gMsg, wMsg)
		}
	}
}

func filterGoldenLogs(lines, other []string) []string {
	var out []string
	for _, l := range lines {
		// Skip HA's extra annotatedyaml.loader error line on YAML parse failure,
		// and wsapi's YAML error message wording difference on bad_yaml.yaml.
		if strings.HasPrefix(l, "ERROR annotatedyaml.loader: ") {
			continue
		}
		if strings.Contains(l, "Error handling message:") && strings.Contains(l, "home_assistant_error") {
			if strings.Contains(l, "while parsing") || strings.Contains(l, "yaml: line") {
				out = append(out, "ERROR ws: yaml parse error")
				continue
			}
		}
		// Normalize go-yaml vs libyaml Blueprint in use ws logger name difference
		if strings.HasPrefix(l, "ERROR golden.ws: Error handling message: Blueprint in use") ||
			strings.HasPrefix(l, "ERROR ?: Error handling message: Blueprint in use") {
			out = append(out, "ERROR ws: Error handling message: Blueprint in use (home_assistant_error)")
			continue
		}
		out = append(out, l)
	}
	_ = other
	return out
}

func logsEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] == want[i] {
			continue
		}
		// Match ignoring logger name when hago's wsapi logs with "?"
		gLev, gRest, ok1 := strings.Cut(got[i], ": ")
		wLev, wRest, ok2 := strings.Cut(want[i], ": ")
		if ok1 && ok2 {
			gWord, _, _ := strings.Cut(gLev, " ")
			wWord, _, _ := strings.Cut(wLev, " ")
			if gWord == wWord && gRest == wRest {
				continue
			}
		}
		return false
	}
	return true
}
