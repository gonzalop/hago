package prometheus_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/prometheus"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type goldenFile struct {
	Cases []goldenCase `json:"cases"`
}

type goldenCase struct {
	Name         string           `json:"name"`
	Config       map[string]any   `json:"config"`
	PreSteps     []map[string]any `json:"pre_steps"`
	Steps        []map[string]any `json:"steps"`
	RequiresAuth bool             `json:"requires_auth"`
	Snapshots    []goldenSnapshot `json:"snapshots"`
}

type goldenSnapshot struct {
	Label string `json:"label"`
	Body  string `json:"body"`
}

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

func TestPrometheusGolden(t *testing.T) {
	path := filepath.Join("..", "..", "..", "testdata", "golden", "prometheus", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var gf goldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("unmarshal golden: %v", err)
	}
	if len(gf.Cases) == 0 {
		t.Fatal("golden file has no cases")
	}

	for _, tc := range gf.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			runGoldenCase(t, tc)
		})
	}
}

type fakeConfigEntries map[string]*registry.ConfigEntry

func (f fakeConfigEntries) Get(entryID string) *registry.ConfigEntry { return f[entryID] }

func runGoldenCase(t *testing.T, tc goldenCase) {
	t.Helper()

	clk := &fakeClock{now: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)}
	h := core.New(core.Options{
		ConfigDir: t.TempDir(),
		Clock:     clk,
	})
	regs := registry.New(h, registry.Options{
		ConfigEntries: fakeConfigEntries{
			"cfg1": {EntryID: "cfg1", Domain: "test", Title: "Test"},
		},
	})
	if err := regs.Load(); err != nil {
		t.Fatalf("load registries: %v", err)
	}

	ids := map[string]string{}

	applyStep := func(step map[string]any) {
		op, _ := step["op"].(string)
		switch op {
		case "advance_time":
			secs := int64(step["seconds"].(float64))
			clk.now = clk.now.Add(time.Duration(secs) * time.Second)
		case "create_floor":
			name, _ := step["name"].(string)
			var o registry.FloorCreate
			if lv, ok := step["level"].(float64); ok {
				v := int64(lv)
				o.Level = &v
			}
			f, err := regs.Floors.Create(name, o)
			if err != nil {
				t.Fatalf("create floor %s: %v", name, err)
			}
			ids[step["id"].(string)] = f.FloorID
		case "update_floor":
			fid := ids[step["id"].(string)]
			var u registry.FloorUpdate
			if name, ok := step["name"].(string); ok {
				u.Name = registry.Set(name)
			}
			if lv, ok := step["level"].(float64); ok {
				v := int64(lv)
				u.Level = registry.Set(&v)
			}
			if _, err := regs.Floors.Update(fid, u); err != nil {
				t.Fatalf("update floor %s: %v", fid, err)
			}
		case "delete_floor":
			fid := ids[step["id"].(string)]
			if err := regs.Floors.Delete(fid); err != nil {
				t.Fatalf("delete floor %s: %v", fid, err)
			}
		case "create_area":
			name, _ := step["name"].(string)
			var o registry.AreaCreate
			if fl, ok := step["floor"].(string); ok && fl != "" {
				fid := ids[fl]
				o.FloorID = &fid
			}
			a, err := regs.Areas.Create(name, o)
			if err != nil {
				t.Fatalf("create area %s: %v", name, err)
			}
			ids[step["id"].(string)] = a.ID
		case "update_area":
			aid := ids[step["id"].(string)]
			var u registry.AreaUpdate
			if name, ok := step["name"].(string); ok {
				u.Name = registry.Set(name)
			}
			if fl, exists := step["floor"]; exists {
				if s, ok := fl.(string); ok && s != "" {
					fid := ids[s]
					u.FloorID = registry.Set(&fid)
				} else {
					u.FloorID = registry.Set[*string](nil)
				}
			}
			if _, err := regs.Areas.Update(aid, u); err != nil {
				t.Fatalf("update area %s: %v", aid, err)
			}
		case "delete_area":
			aid := ids[step["id"].(string)]
			if err := regs.Areas.Delete(aid); err != nil {
				t.Fatalf("delete area %s: %v", aid, err)
			}
		case "create_device":
			name, _ := step["name"].(string)
			if name == "" {
				name = step["id"].(string)
			}
			dev, err := regs.Devices.GetOrCreate("cfg1", registry.DeviceInfo{
				Identifiers: [][2]string{{"test", step["id"].(string)}},
				Name:        registry.Set(&name),
			})
			if err != nil {
				t.Fatalf("create device %s: %v", name, err)
			}
			ids[step["id"].(string)] = dev.ID
			if a, ok := step["area"].(string); ok && a != "" {
				aid := ids[a]
				if _, err := regs.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Set(&aid)}); err != nil {
					t.Fatalf("set device area: %v", err)
				}
			}
		case "create_child_device":
			name, _ := step["name"].(string)
			if name == "" {
				name = step["id"].(string)
			}
			dev, err := regs.Devices.GetOrCreateChild("cfg1", registry.ChildDeviceInfo{
				ParentDeviceID: ids[step["parent"].(string)],
				Identifiers:    [][2]string{{"test", step["id"].(string)}},
				Name:           registry.Set(&name),
			})
			if err != nil {
				t.Fatalf("create child device %s: %v", name, err)
			}
			ids[step["id"].(string)] = dev.ID
		case "update_device_area":
			did := ids[step["id"].(string)]
			var u registry.DeviceUpdate
			if a, ok := step["area"].(string); ok && a != "" {
				aid := ids[a]
				u.AreaID = registry.Set(&aid)
			} else {
				u.AreaID = registry.Set[*string](nil)
			}
			if _, err := regs.Devices.UpdateDevice(did, u); err != nil {
				t.Fatalf("update device area: %v", err)
			}
		case "create_entity":
			dom := step["domain"].(string)
			uid := step["unique_id"].(string)
			objID, _ := step["object_id"].(string)
			var o registry.EntityCreate
			if objID != "" {
				o.SuggestedObjectID = registry.Set(&objID)
			}
			if d, ok := step["device"].(string); ok && d != "" {
				did := ids[d]
				o.DeviceID = registry.Set(&did)
			}
			ent, err := regs.Entities.GetOrCreate(dom, "test", uid, o)
			if err != nil {
				t.Fatalf("create entity %s.%s: %v", dom, objID, err)
			}
			if a, ok := step["area"].(string); ok && a != "" {
				aid := ids[a]
				if _, err := regs.Entities.UpdateEntity(ent.EntityID, registry.EntityUpdate{AreaID: registry.Set(&aid)}); err != nil {
					t.Fatalf("set entity area: %v", err)
				}
			}
			if key, ok := step["id"].(string); ok && key != "" {
				ids[key] = ent.EntityID
			}
		case "update_entity":
			eid := step["entity_id"].(string)
			if mapped, ok := ids[eid]; ok {
				eid = mapped
			}
			var u registry.EntityUpdate
			if nid, ok := step["new_entity_id"].(string); ok {
				u.NewEntityID = registry.Set(nid)
			}
			if db, exists := step["disabled_by"]; exists {
				if s, ok := db.(string); ok && s != "" {
					u.DisabledBy = registry.Set(&s)
				} else {
					u.DisabledBy = registry.Set[*string](nil)
				}
			}
			if a, exists := step["area"]; exists {
				if s, ok := a.(string); ok && s != "" {
					aid := ids[s]
					u.AreaID = registry.Set(&aid)
				} else {
					u.AreaID = registry.Set[*string](nil)
				}
			}
			if _, err := regs.Entities.UpdateEntity(eid, u); err != nil {
				t.Fatalf("update entity %s: %v", eid, err)
			}
		case "remove_entity":
			eid := step["entity_id"].(string)
			if mapped, ok := ids[eid]; ok {
				eid = mapped
			}
			regs.Entities.Remove(eid)
		case "set_state":
			eid := step["entity_id"].(string)
			st := step["state"].(string)
			var attrs *pyval.Dict
			if rawAttrs, ok := step["attributes"].(map[string]any); ok {
				attrs = toPyDict(rawAttrs)
			}
			if err := h.States.Set(eid, st, attrs, core.SetOptions{}); err != nil {
				t.Fatalf("set state %s: %v", eid, err)
			}
		default:
			t.Fatalf("unknown op %q", op)
		}
	}

	for _, step := range tc.PreSteps {
		applyStep(step)
	}

	root := pyval.DictOf(prometheus.Domain, toPyVal(tc.Config))
	parsed, err := prometheus.ParseConfig(root)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if parsed.RequiresAuth != tc.RequiresAuth {
		t.Fatalf("RequiresAuth = %v, want %v", parsed.RequiresAuth, tc.RequiresAuth)
	}

	promInt, err := prometheus.Setup(prometheus.Options{
		Hass:       h,
		Registries: regs,
		Config:     &config.Config{Data: root},
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer promInt.Stop()

	snapIdx := 0
	for _, step := range tc.Steps {
		if step["op"] == "snapshot" {
			got := string(promInt.Metrics().Exposition())
			want := tc.Snapshots[snapIdx]
			snapIdx++
			compareExposition(t, want.Label, got, want.Body)
			continue
		}
		applyStep(step)
	}

	got := string(promInt.Metrics().Exposition())
	want := tc.Snapshots[snapIdx]
	compareExposition(t, want.Label, got, want.Body)
}

type parsedExposition struct {
	help    map[string]string
	typ     map[string]string
	samples map[string]float64 // "metric_name{k=\"v\",...}" -> value
}

func parseExposition(body string) parsedExposition {
	out := parsedExposition{
		help:    make(map[string]string),
		typ:     make(map[string]string),
		samples: make(map[string]float64),
	}
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if after, ok := strings.CutPrefix(line, "# HELP "); ok {
			rest := after
			name, doc, _ := strings.Cut(rest, " ")
			if strings.HasSuffix(name, "_created") {
				continue
			}
			out.help[name] = doc
			continue
		}
		if after, ok := strings.CutPrefix(line, "# TYPE "); ok {
			rest := after
			name, kind, _ := strings.Cut(rest, " ")
			if strings.HasSuffix(name, "_created") {
				continue
			}
			out.typ[name] = kind
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.LastIndexByte(line, ' ')
		if idx < 0 {
			continue
		}
		key := line[:idx]
		valStr := line[idx+1:]
		metricName := key
		if before, _, ok := strings.Cut(key, "{"); ok {
			metricName = before
		}
		if strings.HasSuffix(metricName, "_created") {
			continue
		}
		val, err := strconv.ParseFloat(valStr, 64)
		if err != nil {
			continue
		}
		out.samples[key] = val
	}
	return out
}

func compareExposition(t *testing.T, label, gotBody, wantBody string) {
	t.Helper()
	got := parseExposition(gotBody)
	want := parseExposition(wantBody)

	for name, wHelp := range want.help {
		if gHelp, ok := got.help[name]; !ok {
			t.Errorf("[%s] missing HELP for %s", label, name)
		} else if gHelp != wHelp {
			t.Errorf("[%s] HELP %s = %q, want %q", label, name, gHelp, wHelp)
		}
	}
	for name := range got.help {
		if _, ok := want.help[name]; !ok {
			t.Errorf("[%s] unexpected HELP for %s", label, name)
		}
	}

	for name, wType := range want.typ {
		if gType, ok := got.typ[name]; !ok {
			t.Errorf("[%s] missing TYPE for %s", label, name)
		} else if gType != wType {
			t.Errorf("[%s] TYPE %s = %q, want %q", label, name, gType, wType)
		}
	}
	for name := range got.typ {
		if _, ok := want.typ[name]; !ok {
			t.Errorf("[%s] unexpected TYPE for %s", label, name)
		}
	}

	for k, wVal := range want.samples {
		gVal, ok := got.samples[k]
		if !ok {
			t.Errorf("[%s] missing sample %s (want %g)", label, k, wVal)
			continue
		}
		if !floatClose(gVal, wVal) {
			t.Errorf("[%s] sample %s = %g, want %g", label, k, gVal, wVal)
		}
	}
	for k, gVal := range got.samples {
		if _, ok := want.samples[k]; !ok {
			t.Errorf("[%s] unexpected sample %s = %g", label, k, gVal)
		}
	}
}

func floatClose(a, b float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	if math.IsInf(a, 1) && math.IsInf(b, 1) {
		return true
	}
	if math.IsInf(a, -1) && math.IsInf(b, -1) {
		return true
	}
	diff := math.Abs(a - b)
	scale := math.Max(1.0, math.Max(math.Abs(a), math.Abs(b)))
	return diff <= 1e-9*scale
}

func toPyDict(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	for k, v := range m {
		_ = d.Set(k, toPyVal(v))
	}
	return d
}

func toPyVal(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return toPyDict(x)
	case []any:
		items := make([]any, len(x))
		for i, it := range x {
			items[i] = toPyVal(it)
		}
		return pyval.NewList(items...)
	case float64:
		if x == math.Trunc(x) && x >= math.MinInt64 && x <= math.MaxInt64 {
			return int64(x)
		}
		return x
	default:
		return x
	}
}
