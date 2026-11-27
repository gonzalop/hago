package logbook

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/wsapi"
)

// testdata/golden/recorder/logbook_<backend>.json is written by
// tools/golden/logbook_cases.py (run.sh recorder): states set and events
// fired at times relative to the recording, each with a named context,
// then logbook queries over the websocket API and the REST view, with
// what HA answered.

type goldenOp struct {
	Op         string          `json:"op"`
	EntityID   string          `json:"entity_id"`
	State      string          `json:"state"`
	Attributes json.RawMessage `json:"attributes"`
	EventType  string          `json:"event_type"`
	Data       json.RawMessage `json:"data"`
	Domain     string          `json:"domain"`
	Service    string          `json:"service"`
	Ctx        string          `json:"ctx"`
	Time       float64         `json:"time"`
	Msg        json.RawMessage `json:"msg"`
	Path       string          `json:"path"`
	Ops        []goldenOp      `json:"ops"`
}

type goldenCase struct {
	Config    json.RawMessage              `json:"config"`
	Ops       []goldenOp                   `json:"ops"`
	Now       float64                      `json:"now"`
	TZ        string                       `json:"tz"`
	Contexts  map[string]map[string]string `json:"contexts"`
	Described []string                     `json:"described"`
	Results   []json.RawMessage            `json:"results"`
	Logs      [][3]string                  `json:"logs"`
}

func floatTime(f float64) time.Time {
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(math.Round(frac*1e6))*1000).UTC()
}

type captureLog struct {
	mu    sync.Mutex
	lines [][3]string
}

func (c *captureLog) Enabled(context.Context, slog.Level) bool { return true }
func (c *captureLog) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *captureLog) WithGroup(string) slog.Handler            { return c }
func (c *captureLog) Handle(_ context.Context, r slog.Record) error {
	if r.Level < slog.LevelWarn {
		return nil
	}
	logger := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			logger = a.Value.String()
		}
		return true
	})
	if strings.HasPrefix(logger, "homeassistant.components.recorder") || strings.HasPrefix(logger, "homeassistant.components.logbook") {
		c.mu.Lock()
		c.lines = append(c.lines, [3]string{r.Level.String(), logger, r.Message})
		c.mu.Unlock()
	}
	return nil
}

type backend interface {
	url(t *testing.T) string
	// exec runs a statement on a second connection to the case's
	// database.
	exec(t *testing.T, q string)
}

type sqliteBackend struct{ path string }

func (b *sqliteBackend) url(t *testing.T) string {
	b.path = filepath.Join(t.TempDir(), recorder.DefaultDBFile)
	return "sqlite:///" + b.path
}

func (b *sqliteBackend) exec(t *testing.T, q string) { execOn(t, "sqlite", b.path, q) }

func execOn(t *testing.T, driver, dsn, q string) {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

// idGap is logbook_cases.ID_GAP: a blank states row that keeps the
// state ids clear of the event ids (_rows_ids_match compares a state's
// state_id with an event's event_id).
const idGap = "INSERT INTO states (state_id) VALUES (1000000)"

type mariadbBackend struct{ server string }

// mariadbLogbookDB is its own database: go test runs the recorder,
// history and logbook packages at the same time on one server.
const mariadbLogbookDB = "hago_golden_logbook"

func (b mariadbBackend) cfg(t *testing.T) *mysql.Config {
	t.Helper()
	u, err := url.Parse(b.server)
	if err != nil {
		t.Fatal(err)
	}
	cfg := mysql.NewConfig()
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	cfg.Net, cfg.Addr = "tcp", u.Host
	return cfg
}

func (b mariadbBackend) exec(t *testing.T, q string) {
	cfg := b.cfg(t)
	cfg.DBName = mariadbLogbookDB
	execOn(t, "mysql", cfg.FormatDSN(), q)
}

func (b mariadbBackend) url(t *testing.T) string {
	t.Helper()
	db, err := sql.Open("mysql", b.cfg(t).FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{"DROP DATABASE IF EXISTS " + mariadbLogbookDB,
		"CREATE DATABASE " + mariadbLogbookDB + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return strings.TrimRight(b.server, "/") + "/" + mariadbLogbookDB + "?charset=utf8mb4"
}

func TestGoldenSQLite(t *testing.T) { replay(t, &sqliteBackend{}, "sqlite") }

func TestGoldenMariaDB(t *testing.T) {
	s := os.Getenv("HAGO_MARIADB_URL")
	if s == "" {
		t.Skip("HAGO_MARIADB_URL not set (a throwaway MariaDB server, mysql://root:pw@127.0.0.1:3306)")
	}
	replay(t, mariadbBackend{server: s}, "mariadb")
}

func replay(t *testing.T, b backend, name string) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "recorder", "logbook_"+name+".json"))
	if err != nil {
		t.Skipf("no golden: %v", err)
	}
	var g struct {
		Cases map[string]goldenCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for cname, c := range g.Cases {
		t.Run(cname, func(t *testing.T) {
			cb := b
			if name == "sqlite" {
				t.Parallel()
				cb = &sqliteBackend{}
			}
			got, described := runCase(t, cb, c)
			if !reflect.DeepEqual(described, c.Described) {
				t.Errorf("described %q, want %q", described, c.Described)
			}
			if len(got.results) != len(c.Results) {
				t.Fatalf("%d results, want %d", len(got.results), len(c.Results))
			}
			qi := 0
			for _, op := range c.Ops {
				if op.Op == "set" || op.Op == "fire" || op.Op == "commit" {
					continue
				}
				var want any
				if err := json.Unmarshal(c.Results[qi], &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got.results[qi], want) {
					gb, _ := json.Marshal(got.results[qi])
					t.Errorf("op %d %s %s%s:\n got %s\nwant %s", qi, op.Op, op.Msg, op.Path, gb, c.Results[qi])
				}
				qi++
			}
			if len(got.logs) != len(c.Logs) {
				t.Errorf("logs %q, want %q", got.logs, c.Logs)
			}
		})
	}
}

type caseResult struct {
	results []any
	logs    [][3]string
}

// normalize is history_cases.normalize: a stream's end_time at the
// subscription time reads "<now>".
func normalize(v any, now float64) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if f, ok := e.(float64); ok && k == "end_time" && now-1 <= f && f <= now+30 {
				x[k] = "<now>"
				continue
			}
			x[k] = normalize(e, now)
		}
	case []any:
		for i, e := range x {
			x[i] = normalize(e, now)
		}
	}
	return v
}

func decode(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return v
}

func dict(t *testing.T, raw json.RawMessage) *pyval.Dict {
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

func runCase(t *testing.T, b backend, c goldenCase) (caseResult, []string) {
	t.Helper()
	now := c.Now
	capture := &captureLog{}
	log := slog.New(capture)
	clock := core.NewManualClock(floatTime(now))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Log: log})
	loc, err := time.LoadLocation(c.TZ)
	if err != nil {
		t.Fatal(err)
	}
	h.SetTimeZone(loc)
	conf := dict(t, c.Config)
	recSec, err := recorder.ConfigSchema(func(string) {}, func(any) string { return "" })(conf)
	if err != nil {
		t.Fatal(err)
	}
	ro := recorder.OptionsFromConfig(recSec.(*pyval.Dict), recorder.Options{Log: log, Now: h.Now, Bus: h.Bus})
	ro.URL, ro.CommitInterval, ro.RetryWait = b.url(t), 5, time.Second
	r := recorder.New(ro)
	r.Start()
	defer r.Stop(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder not ready: %q", capture.lines)
	}
	b.exec(t, idGap)
	_ = h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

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
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: httpapi.NewServer(h, sc, httpapi.Options{}), Config: coreconfig.New(h, coreconfig.Options{}), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	// After coreconfig.New, which sets the default time zone.
	h.SetTimeZone(loc)
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	loaded := map[string]bool{"homeassistant": true, "automation": true, "script": true, Domain: true}
	sec, err := ConfigSchema(conf)
	if err != nil {
		t.Fatal(err)
	}
	lbSec, _ := sec.(*pyval.Dict)
	lb, err := setup(Options{Hass: h, Recorder: r, WS: ws, Log: log, Loaded: func(d string) bool { return loaded[d] },
		Section: lbSec})
	if err != nil {
		t.Fatal(err)
	}
	var described []string
	for k := range lb.externalEvents() {
		described = append(described, k)
	}
	slices.Sort(described)

	contexts := map[string]*core.Context{}
	for k, v := range c.Contexts {
		contexts[k] = &core.Context{ID: v["id"], UserID: v["user_id"], ParentID: v["parent_id"]}
	}
	var mu sync.Mutex
	var sent [][]byte
	var entries []any
	if _, err := h.Bus.Listen(core.EventLogbookEntry, func(ev *core.Event) {
		mu.Lock()
		defer mu.Unlock()
		b, err := pyval.Orjson(pyval.DictOf("data", ev.Data, "context_id", ev.Context.ID, "user_id", nullable(ev.Context.UserID)))
		if err != nil {
			t.Error(err)
			return
		}
		entries = append(entries, decode(t, b))
	}, nil); err != nil {
		t.Fatal(err)
	}
	conn := ws.LocalConn(admin, func(b []byte) {
		mu.Lock()
		sent = append(sent, b)
		mu.Unlock()
	})
	defer conn.CancelSubscriptions()
	quiet := func() []any {
		n, stable := -1, 0
		for stable < 5 {
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			if len(sent) == n {
				stable++
			} else {
				stable, n = 0, len(sent)
			}
			mu.Unlock()
		}
		mu.Lock()
		defer mu.Unlock()
		out := make([]any, 0, len(sent))
		for _, m := range sent {
			out = append(out, normalize(decode(t, m), now))
		}
		sent = nil
		return out
	}
	apply := func(op goldenOp) {
		cx := contexts[op.Ctx]
		at := floatTime(op.Time)
		var err error
		if op.Op == "set" {
			err = h.States.Set(op.EntityID, op.State, dict(t, op.Attributes), core.SetOptions{Time: at, Context: cx})
		} else {
			err = h.Bus.FireAt(op.EventType, dict(t, op.Data), core.OriginLocal, cx, at)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var res caseResult
	var msgID, streamID int64
	for _, op := range c.Ops {
		switch op.Op {
		case "set", "fire":
			apply(op)
		case "commit":
			if !r.Flush(ctx) {
				t.Fatal("flush")
			}
		case "service":
			mu.Lock()
			entries = nil
			mu.Unlock()
			if _, err := h.Services.Call(ctx, op.Domain, op.Service, dict(t, op.Data),
				core.CallOptions{Blocking: true, Context: contexts[op.Ctx]}); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			got := append([]any{}, entries...)
			mu.Unlock()
			res.results = append(res.results, got)
		case "ws":
			msgID++
			v, err := pyval.FromJSON(op.Msg)
			if err != nil {
				t.Fatal(err)
			}
			d := v.(*pyval.Dict)
			if typ, _ := d.GetStr("type"); typ == "logbook/event_stream" {
				streamID = msgID
			}
			m := pyval.DictOf("id", msgID)
			for i := range d.Len() {
				k, x := d.At(i)
				_ = m.Set(k, x)
			}
			conn.Handle(m)
			res.results = append(res.results, quiet())
		case "live":
			for _, o := range op.Ops {
				apply(o)
			}
			time.Sleep(time.Second)
			res.results = append(res.results, quiet())
		case "unsub":
			msgID++
			conn.Handle(pyval.DictOf("id", msgID, "type", "unsubscribe_events", "subscription", streamID))
			res.results = append(res.results, quiet())
		case "rest":
			req := httptest.NewRequest("GET", op.Path, nil)
			req = httpapi.WithInfo(req, &httpapi.RequestInfo{Authenticated: true, User: admin})
			path, _, _ := strings.Cut(op.Path, "?")
			dt := ""
			if p, ok := strings.CutPrefix(path, "/api/logbook/"); ok {
				dt, _ = url.PathUnescape(p)
			}
			w := httptest.NewRecorder()
			if err := lb.get(w, req, dt); err != nil {
				t.Fatal(err)
			}
			res.results = append(res.results, map[string]any{"status": float64(w.Code), "body": decode(t, w.Body.Bytes())})
		default:
			t.Fatalf("op %q", op.Op)
		}
	}
	capture.mu.Lock()
	res.logs = capture.lines
	capture.mu.Unlock()
	return res, described
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
