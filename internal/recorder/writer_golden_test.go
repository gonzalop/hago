package recorder

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/ulid"
)

// testdata/golden/recorder/writer_<backend>.json is written by
// tools/golden/recorder_writer_cases.py (run.sh recorder): per case, a
// recorder config, operations on the state machine and the bus, and the
// rows and log lines HA's recorder wrote for them.

type writerGolden struct {
	Cases map[string]struct {
		Config json.RawMessage   `json:"config"`
		Ops    []json.RawMessage `json:"ops"`
		Rows   json.RawMessage   `json:"rows"`
		Logs   [][3]string       `json:"logs"`
	} `json:"cases"`
}

type writerOp struct {
	Op          string              `json:"op"`
	EntityID    string              `json:"entity_id"`
	State       string              `json:"state"`
	Attributes  json.RawMessage     `json:"attributes"`
	Time        *float64            `json:"time"`
	Context     *map[string]*string `json:"context"`
	ForceUpdate bool                `json:"force_update"`
	Unrecorded  []string            `json:"unrecorded"`
	EventType   string              `json:"event_type"`
	Data        json.RawMessage     `json:"data"`
	Origin      string              `json:"origin"`
	Old         string              `json:"old"`
	New         string              `json:"new"`
	Config      json.RawMessage     `json:"config"`
	Service     string              `json:"service"`
	Error       *string             `json:"error"`
	At          string              `json:"at"`
}

func jsonDict(t *testing.T, raw json.RawMessage) *pyval.Dict {
	t.Helper()
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := v.(*pyval.Dict)
	return d
}

func opContext(op writerOp) *core.Context {
	if op.Context == nil {
		return nil
	}
	s := func(k string) string {
		if v := (*op.Context)[k]; v != nil {
			return *v
		}
		return ""
	}
	return &core.Context{ID: s("id"), UserID: s("user_id"), ParentID: s("parent_id")}
}

func floatTime(f float64) time.Time {
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(math.Round(frac*1e6))*1000).UTC()
}

// writerHarness is a bus and state machine with a recorder on them.
type writerHarness struct {
	t       *testing.T
	b       backend
	o       Options
	clock   *core.ManualClock
	bus     *core.Bus
	states  *core.StateMachine
	r       *Recorder
	capture *captureLog
	svc     *core.ServiceRegistry
}

// writerOptions is the recorder's Options for a case's config.
func writerOptions(t *testing.T, b backend, raw json.RawMessage, capture *captureLog) Options {
	t.Helper()
	conf := jsonDict(t, raw)
	if conf == nil {
		conf = pyval.NewDict()
	}
	_ = conf.Set("db_url", b.url())
	sec, err := ConfigSchema(func(string) {}, func(any) string { return "" })(pyval.DictOf(Domain, conf))
	if err != nil {
		t.Fatal(err)
	}
	o := OptionsFromConfig(sec.(*pyval.Dict), Options{RetryWait: time.Second, Log: slog.New(capture)})
	if o.URL == "" {
		t.Fatal("no db_url")
	}
	return o
}

func (h *writerHarness) start() {
	h.t.Helper()
	o := h.o
	o.Bus, o.Log, o.Now = h.bus, slog.New(h.capture), h.clock.Now
	h.r = New(o)
	h.r.Start()
	h.svc = core.NewServiceRegistry(h.bus, slog.New(h.capture))
	h.r.SetupServices(func(service string, sch core.ServiceSchema, resp core.SupportsResponse, fn func(context.Context, *core.ServiceCall) (*pyval.Dict, error)) {
		h.svc.Register(Domain, service, &core.Service{Schema: sch, SupportsResponse: resp, Handler: fn})
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !h.r.WaitReady(ctx) {
		h.t.Fatalf("recorder not ready: %q", h.capture.snapshot())
	}
	_ = h.bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)
	h.flush()
}

func (h *writerHarness) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h.r.Stop(ctx)
}

func (h *writerHarness) flush() {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !h.r.Flush(ctx) {
		h.t.Fatal("flush failed")
	}
}

// at sets the clock; times the operation does not give are well away
// from the case's.
func (h *writerHarness) at(f *float64) {
	target := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if f != nil {
		target = floatTime(*f)
	}
	h.clock.Jump(target.Sub(h.clock.Now()))
}

func (h *writerHarness) run(op writerOp) {
	h.t.Helper()
	switch op.Op {
	case "set":
		h.at(op.Time)
		o := core.SetOptions{ForceUpdate: op.ForceUpdate, Context: opContext(op), Unrecorded: op.Unrecorded}
		if op.Time != nil {
			o.Time = floatTime(*op.Time)
		}
		if err := h.states.Set(op.EntityID, op.State, jsonDict(h.t, op.Attributes), o); err != nil {
			h.t.Fatal(err)
		}
	case "remove":
		h.at(nil)
		h.states.Remove(op.EntityID, opContext(op))
	case "fire":
		h.at(op.Time)
		origin := core.OriginLocal
		if op.Origin == "REMOTE" {
			origin = core.OriginRemote
		}
		if err := h.bus.Fire(op.EventType, jsonDict(h.t, op.Data), origin, opContext(op)); err != nil {
			h.t.Fatal(err)
		}
	case "rename":
		h.at(op.Time)
		_ = h.bus.Fire("entity_registry_updated", pyval.DictOf("action", "update", "entity_id", op.New,
			"changes", pyval.NewDict(), "old_entity_id", op.Old), core.OriginLocal, opContext(op))
	case "commit":
		h.flush()
	case "restart":
		h.flush()
		h.stop()
		if len(op.Config) > 0 {
			h.o = writerOptions(h.t, h.b, op.Config, h.capture)
		}
		h.start()
	case "call", "nightly":
		h.flush()
		h.at(op.Time)
		if op.Op == "nightly" {
			at, err := time.Parse("2006-01-02T15:04:05", op.At)
			if err != nil {
				h.t.Fatal(err)
			}
			h.r.nightly(at)
		} else {
			_, err := h.svc.Call(context.Background(), Domain, op.Service, jsonDict(h.t, op.Data), core.CallOptions{Blocking: true})
			got, want := "", ""
			if err != nil {
				got = err.Error()
			}
			if op.Error != nil {
				want = *op.Error
			}
			if got != want {
				h.t.Errorf("%s %s: error %q, want %q", op.Service, op.Data, got, want)
			}
		}
		// A purge that is not done queues itself again.
		for range 5 {
			h.flush()
		}
	default:
		h.t.Fatalf("op %s", op.Op)
	}
}

var writerTables = []struct {
	name, id string
	cols     []string
}{
	{"events", "event_id", []string{"event_id", "event_type_id", "data_id", "origin_idx", "time_fired_ts", "context_id_bin",
		"context_user_id_bin", "context_parent_id_bin"}},
	{"event_types", "event_type_id", []string{"event_type_id", "event_type"}},
	{"event_data", "data_id", []string{"data_id", "hash", "shared_data"}},
	{"states", "state_id", []string{"state_id", "metadata_id", "state", "attributes_id", "old_state_id", "last_updated_ts",
		"last_changed_ts", "last_reported_ts", "origin_idx", "context_id_bin", "context_user_id_bin", "context_parent_id_bin"}},
	{"states_meta", "metadata_id", []string{"metadata_id", "entity_id"}},
	{"state_attributes", "attributes_id", []string{"attributes_id", "hash", "shared_attrs"}},
}

// writerColumn reads a column the way the golden has it.
func writerColumn(col string) any {
	switch {
	case col == "state" || col == "event_type" || col == "entity_id" || col == "shared_data" || col == "shared_attrs":
		return &sql.NullString{}
	case len(col) > 4 && col[len(col)-4:] == "_bin":
		return &[]byte{}
	case len(col) > 3 && col[len(col)-3:] == "_ts":
		return &sql.NullFloat64{}
	}
	return &sql.NullInt64{}
}

// dumpWriter is recorder_writer_cases.dump.
func dumpWriter(t *testing.T, b backend, ops []writerOp) map[string]any {
	t.Helper()
	ctxBins := map[string]bool{}
	keepNull := false
	times := map[float64]bool{}
	for _, op := range ops {
		if c := opContext(op); c != nil {
			if bin, ok := ulid.ToBytes(c.ID); ok {
				ctxBins[string(bin)] = true
			} else if c.ID != "" {
				keepNull = true
			}
		}
		if op.Time != nil {
			times[*op.Time] = true
		}
	}
	db := b.db(t)
	defer func() { _ = db.Close() }()
	raw := map[string][]map[string]any{}
	for _, tb := range writerTables {
		q := "SELECT "
		for i, c := range tb.cols {
			if i > 0 {
				q += ", "
			}
			q += c
		}
		rows, err := db.Query(q + " FROM " + tb.name + " ORDER BY " + tb.id)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			dest := make([]any, len(tb.cols))
			for i, c := range tb.cols {
				dest[i] = writerColumn(c)
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{}
			for i, c := range tb.cols {
				switch v := dest[i].(type) {
				case *sql.NullString:
					row[c] = nil
					if v.Valid {
						row[c] = v.String
					}
				case *sql.NullFloat64:
					row[c] = nil
					if v.Valid {
						row[c] = v.Float64
					}
				case *sql.NullInt64:
					row[c] = nil
					if v.Valid {
						row[c] = v.Int64
					}
				case *[]byte:
					row[c] = nil
					if *v != nil {
						row[c] = append([]byte(nil), *v...)
					}
				}
			}
			raw[tb.name] = append(raw[tb.name], row)
		}
		_ = rows.Close()
	}
	ours := func(r map[string]any) bool {
		bin, _ := r["context_id_bin"].([]byte)
		return (bin != nil && ctxBins[string(bin)]) || (bin == nil && keepNull)
	}
	kept := map[string][]map[string]any{}
	for _, tb := range []string{"events", "states"} {
		for _, r := range raw[tb] {
			if ours(r) {
				kept[tb] = append(kept[tb], r)
			}
		}
	}
	used := func(tb, col string) map[any]bool {
		m := map[any]bool{}
		for _, r := range kept[tb] {
			m[r[col]] = true
		}
		return m
	}
	refs := map[string]map[any]bool{
		"event_types": used("events", "event_type_id"), "event_data": used("events", "data_id"),
		"states_meta": used("states", "metadata_id"), "state_attributes": used("states", "attributes_id"),
	}
	idCol := map[string]string{}
	for _, tb := range writerTables {
		idCol[tb.name] = tb.id
		if refs[tb.name] != nil {
			for _, r := range raw[tb.name] {
				if refs[tb.name][r[tb.id]] {
					kept[tb.name] = append(kept[tb.name], r)
				}
			}
		}
	}
	renum := map[string]map[any]int{}
	for tb, rs := range kept {
		renum[tb] = map[any]int{}
		for i, r := range rs {
			renum[tb][r[idCol[tb]]] = i + 1
		}
	}
	ref := func(tb string, v any) any {
		if v == nil {
			return nil
		}
		if n, ok := renum[tb][v]; ok {
			return n
		}
		return "<other>"
	}
	tsv := func(v any) any {
		if v == nil {
			return nil
		}
		if times[v.(float64)] {
			return v
		}
		return "<now>"
	}
	out := map[string]any{}
	for _, tb := range writerTables {
		rs := []any{}
		for _, r := range kept[tb.name] {
			o := map[string]any{}
			maps.Copy(o, r)
			o[tb.id] = renum[tb.name][r[tb.id]]
			switch tb.name {
			case "events":
				o["event_type_id"] = ref("event_types", r["event_type_id"])
				o["data_id"] = ref("event_data", r["data_id"])
				o["time_fired_ts"] = tsv(r["time_fired_ts"])
			case "states":
				o["metadata_id"] = ref("states_meta", r["metadata_id"])
				o["attributes_id"] = ref("state_attributes", r["attributes_id"])
				o["old_state_id"] = ref("states", r["old_state_id"])
				for _, c := range []string{"last_updated_ts", "last_changed_ts", "last_reported_ts"} {
					o[c] = tsv(r[c])
				}
			}
			for k, v := range o {
				if bin, ok := v.([]byte); ok {
					o[k] = hex.EncodeToString(bin)
				}
			}
			rs = append(rs, o)
		}
		out[tb.name] = rs
	}
	// present: the operations' entity ids and event types still in
	// states_meta and event_types.
	present := map[string]any{}
	for key, q := range map[string]string{"entity_ids": "SELECT entity_id FROM states_meta",
		"event_types": "SELECT event_type FROM event_types"} {
		in := map[string]bool{}
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s sql.NullString
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			in[s.String] = true
		}
		_ = rows.Close()
		names := map[string]bool{}
		for _, op := range ops {
			n := op.EntityID
			if key == "event_types" {
				n = op.EventType
			}
			if n != "" && in[n] {
				names[n] = true
			}
		}
		present[key] = append([]string{}, slices.Sorted(maps.Keys(names))...)
	}
	out["present"] = present
	return out
}

func replayWriter(t *testing.T, b backend, name string) {
	raw, err := os.ReadFile(filepath.Join("../../testdata/golden/recorder", "writer_"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g writerGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for cname, c := range g.Cases {
		t.Run(cname, func(t *testing.T) {
			cb := b
			if name == "sqlite" {
				t.Parallel()
				dir := t.TempDir()
				cb = &sqliteBackend{dir: dir, path: filepath.Join(dir, DefaultDBFile)}
			}
			cb.reset(t)
			capture := &captureLog{}
			o := writerOptions(t, cb, c.Config, capture)
			clock := core.NewManualClock(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
			bus := core.NewBus(clock, slog.New(capture))
			h := &writerHarness{t: t, b: cb, o: o, clock: clock, bus: bus, states: core.NewStateMachine(bus, clock, slog.New(capture)),
				capture: capture}
			h.start()
			var ops []writerOp
			for _, rawOp := range c.Ops {
				var op writerOp
				if err := json.Unmarshal(rawOp, &op); err != nil {
					t.Fatal(err)
				}
				ops = append(ops, op)
				h.run(op)
			}
			h.flush()
			h.stop()
			if got, want := canon(t, dumpWriter(t, cb, ops)), canon(t, c.Rows); got != want {
				t.Errorf("rows:\n%s\nwant:\n%s", got, want)
			}
			logs := capture.lines
			if logs == nil {
				logs = [][3]string{}
			}
			if got, want := canon(t, logs), canon(t, c.Logs); got != want {
				t.Errorf("logs:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestGoldenWriterSQLite(t *testing.T) {
	dir := t.TempDir()
	replayWriter(t, &sqliteBackend{dir: dir, path: filepath.Join(dir, DefaultDBFile)}, "sqlite")
}
