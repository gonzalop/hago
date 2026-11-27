package history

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

// testdata/golden/recorder/history_<backend>.json is written by
// tools/golden/history_cases.py (run.sh recorder): states set at times
// relative to the recording, then history queries over the websocket
// API, the REST view and the recorder's helpers, with what HA answered.

type goldenOp struct {
	Op         string          `json:"op"`
	EntityID   string          `json:"entity_id"`
	State      string          `json:"state"`
	Attributes json.RawMessage `json:"attributes"`
	Time       float64         `json:"time"`
	Msg        json.RawMessage `json:"msg"`
	Path       string          `json:"path"`
	Sets       []goldenOp      `json:"sets"`
	Fn         string          `json:"fn"`
	Start      float64         `json:"start"`
	End        *float64        `json:"end"`
	Descending bool            `json:"descending"`
	Limit      int             `json:"limit"`
	NoAttrs    bool            `json:"no_attributes"`
	InclStart  *bool           `json:"include_start_time_state"`
	Number     int             `json:"number"`
}

type golden struct {
	Cases map[string]struct {
		Ops     []goldenOp        `json:"ops"`
		Now     float64           `json:"now"`
		TZ      string            `json:"tz"`
		Results []json.RawMessage `json:"results"`
		Logs    [][3]string       `json:"logs"`
	} `json:"cases"`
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
	if strings.HasPrefix(logger, "homeassistant.components.recorder") || strings.HasPrefix(logger, "homeassistant.components.history") {
		c.mu.Lock()
		c.lines = append(c.lines, [3]string{r.Level.String(), logger, r.Message})
		c.mu.Unlock()
	}
	return nil
}

// backend is where the case's database lives.
type backend interface {
	url(t *testing.T) string
}

type sqliteBackend struct{}

func (sqliteBackend) url(t *testing.T) string {
	return "sqlite:///" + filepath.Join(t.TempDir(), recorder.DefaultDBFile)
}

type mariadbBackend struct{ server string }

func (b mariadbBackend) url(t *testing.T) string {
	t.Helper()
	u, err := url.Parse(b.server)
	if err != nil {
		t.Fatal(err)
	}
	cfg := mysql.NewConfig()
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	cfg.Net, cfg.Addr = "tcp", u.Host
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{"DROP DATABASE IF EXISTS " + mariadbHistoryDB,
		"CREATE DATABASE " + mariadbHistoryDB + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return strings.TrimRight(b.server, "/") + "/" + mariadbHistoryDB + "?charset=utf8mb4"
}

// mariadbHistoryDB is not internal/recorder's hago_golden: go test runs
// the two packages at the same time on one server (run.sh
// recorder-interop).
const mariadbHistoryDB = "hago_golden_history"

func TestGoldenSQLite(t *testing.T) { replay(t, sqliteBackend{}, "sqlite") }

func TestGoldenMariaDB(t *testing.T) {
	s := os.Getenv("HAGO_MARIADB_URL")
	if s == "" {
		t.Skip("HAGO_MARIADB_URL not set (a throwaway MariaDB server, mysql://root:pw@127.0.0.1:3306)")
	}
	replay(t, mariadbBackend{server: s}, "mariadb")
}

func replay(t *testing.T, b backend, name string) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "recorder", "history_"+name+".json"))
	if err != nil {
		t.Skipf("no golden: %v", err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for cname, c := range g.Cases {
		t.Run(cname, func(t *testing.T) {
			if name == "sqlite" {
				t.Parallel()
			}
			got := runCase(t, b, c.Ops, c.Now, c.TZ)
			if len(got.results) != len(c.Results) {
				t.Fatalf("%d results, want %d", len(got.results), len(c.Results))
			}
			qi := 0
			for _, op := range c.Ops {
				if op.Op == "set" || op.Op == "commit" {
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

// normalize is the script's: a stream's end_time at the subscription
// time reads "<now>".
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

func runCase(t *testing.T, b backend, ops []goldenOp, now float64, tz string) caseResult {
	t.Helper()
	capture := &captureLog{}
	log := slog.New(capture)
	clock := core.NewManualClock(floatTime(now))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Log: log})
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	h.SetTimeZone(loc)
	r := recorder.New(recorder.Options{URL: b.url(t), CommitInterval: 5, RetryWait: time.Second, Log: log, Now: h.Now, Bus: h.Bus})
	r.Start()
	defer r.Stop(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder not ready: %q", capture.lines)
	}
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
	if err := Setup(Options{Hass: h, Recorder: r, WS: ws, Log: log}); err != nil {
		t.Fatal(err)
	}
	hi := &history{h: h, r: r, log: log}

	var mu sync.Mutex
	var sent [][]byte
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
	set := func(op goldenOp) {
		var attrs *pyval.Dict
		if len(op.Attributes) > 0 {
			v, err := pyval.FromJSON(op.Attributes)
			if err != nil {
				t.Fatal(err)
			}
			attrs, _ = v.(*pyval.Dict)
		}
		if err := h.States.Set(op.EntityID, op.State, attrs, core.SetOptions{Time: floatTime(op.Time)}); err != nil {
			t.Fatal(err)
		}
	}
	var res caseResult
	var msgID, streamID int64
	for _, op := range ops {
		switch op.Op {
		case "set":
			set(op)
		case "commit":
			if !r.Flush(ctx) {
				t.Fatal("flush")
			}
		case "ws":
			msgID++
			v, err := pyval.FromJSON(op.Msg)
			if err != nil {
				t.Fatal(err)
			}
			d := v.(*pyval.Dict)
			if typ, _ := d.GetStr("type"); typ == "history/stream" {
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
			for _, s := range op.Sets {
				set(s)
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
			if p, ok := strings.CutPrefix(path, "/api/history/period/"); ok {
				dt, _ = url.PathUnescape(p)
			}
			w := httptest.NewRecorder()
			if err := hi.period(w, req, dt); err != nil {
				t.Fatal(err)
			}
			res.results = append(res.results, map[string]any{"status": float64(w.Code), "body": decode(t, w.Body.Bytes())})
		case "call":
			var got map[string][]*core.State
			var err error
			if op.Fn == "state_changes_during_period" {
				var end time.Time
				if op.End != nil {
					end = floatTime(now - *op.End)
				}
				include := op.InclStart == nil || *op.InclStart
				got, err = r.StateChangesDuringPeriod(ctx, floatTime(now-op.Start), end, op.EntityID, op.NoAttrs, op.Descending,
					op.Limit, include)
			} else {
				got, err = r.LastStateChanges(ctx, op.Number, op.EntityID)
			}
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]any{}
			for k, states := range got {
				l := []any{}
				for _, s := range states {
					b, err := pyval.Orjson(pyval.DictOf("entity_id", s.EntityID, "state", s.State, "attributes", s.Attributes,
						"last_changed", core.IsoFormat(s.LastChanged), "last_updated", core.IsoFormat(s.LastUpdated),
						"last_reported", core.IsoFormat(s.LastReported())))
					if err != nil {
						t.Fatal(err)
					}
					l = append(l, decode(t, b))
				}
				out[k] = l
			}
			res.results = append(res.results, out)
		default:
			t.Fatalf("op %q", op.Op)
		}
	}
	capture.mu.Lock()
	res.logs = capture.lines
	capture.mu.Unlock()
	return res
}
