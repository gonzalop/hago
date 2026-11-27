package recorderws

import (
	"encoding/json"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder/statstest"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

// testdata/golden/recorder/statistics_ws_<backend>.json is written by
// tools/golden/statistics_cases.py (WS_CASES): the statistics of the
// sensor golden's states, then the recorder's websocket commands through
// an admin's connection, the tables and the sensor's repairs issues.

func TestGoldenStatisticsWSSQLite(t *testing.T) { replay(t, "sqlite") }

// TestGoldenStatisticsWSMariaDB needs HAGO_MARIADB_URL (a throwaway server).
func TestGoldenStatisticsWSMariaDB(t *testing.T) { replay(t, "mariadb") }

func replay(t *testing.T, backend string) {
	statstest.Replay(t, "statistics_ws", backend, func(t *testing.T) statstest.Hooks {
		var reg *registry.Registries
		var conn *wsapi.Conn
		var mu sync.Mutex
		var sent [][]byte
		var msgID int64
		return statstest.Hooks{
			Platforms: func(e *statstest.Env) {
				msgID, sent = 0, nil
				reg = registry.New(e.H, registry.Options{})
				if err := reg.Load(); err != nil {
					t.Fatal(err)
				}
				p := sensor.NewRecorderPlatform(e.H, e.R, e.Log, nil)
				p.SetIssueRegistry(reg.Issues)
				e.R.RegisterPlatform(sensor.Domain, p)
			},
			Ready: func(e *statstest.Env) {
				loc := e.H.TimeZone()
				am, err := auth.New(e.H, auth.Options{})
				if err != nil {
					t.Fatal(err)
				}
				cs, err := httpapi.LoadConfigStore(e.H)
				if err != nil {
					t.Fatal(err)
				}
				sc, err := httpapi.ParseServerConfig(cs.Default())
				if err != nil {
					t.Fatal(err)
				}
				ws, err := wsapi.Setup(e.H, wsapi.Options{Auth: am, HTTP: httpapi.NewServer(e.H, sc, httpapi.Options{}),
					Config: coreconfig.New(e.H, coreconfig.Options{}), Log: e.Log})
				if err != nil {
					t.Fatal(err)
				}
				// After coreconfig.New, which sets the default time zone.
				e.H.SetTimeZone(loc)
				admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
				if err != nil {
					t.Fatal(err)
				}
				Setup(Options{Hass: e.H, Recorder: e.R, WS: ws, Log: e.Log})
				conn = ws.LocalConn(admin, func(b []byte) {
					mu.Lock()
					sent = append(sent, b)
					mu.Unlock()
				})
			},
			Normalize: func(op statstest.Op, v any) any {
				if op.Op != "ws" {
					return v
				}
				b, _ := json.Marshal(v)
				var out any
				_ = json.Unmarshal(unitList.ReplaceAll(b, []byte("value must be one of […] at")), &out)
				// recorder/info's backlog is the queue's length at that moment.
				if l, ok := out.([]any); ok && len(l) == 1 {
					if m, ok := l[0].(map[string]any); ok {
						if res, ok := m["result"].(map[string]any); ok && res["max_backlog"] != nil {
							res["backlog"] = 0.0
						}
					}
				}
				return out
			},
			Op: func(e *statstest.Env, op statstest.Op) (any, bool) {
				switch op.Op {
				case "ws":
					msgID++
					v, err := pyval.FromJSON(op.Msg)
					if err != nil {
						t.Fatal(err)
					}
					d := v.(*pyval.Dict)
					m := pyval.DictOf("id", msgID)
					for i := range d.Len() {
						k, x := d.At(i)
						_ = m.Set(k, x)
					}
					conn.Handle(m)
					return quiet(t, e, &mu, &sent), true
				case "issues":
					e.Flush()
					out := []any{}
					for _, is := range reg.Issues.List() {
						if is.Domain != sensor.Domain {
							continue
						}
						out = append(out, map[string]any{"issue_id": is.IssueID, "data": statstest.ToAny(t, is.Data),
							"is_fixable": *is.IsFixable, "severity": *is.Severity, "translation_key": *is.TranslationKey,
							"translation_placeholders": statstest.ToAny(t, is.TranslationPlaceholders)})
					}
					return out, true
				}
				return nil, false
			},
		}
	})
}

// unitList is the units of an invalid unit's error: HA lists its unit
// enum members (see unitSchema).
var unitList = regexp.MustCompile(`value must be one of \[[^\]]*\] at`)

// quiet waits until the connection has sent nothing for a while: what it
// sent, decoded.
func quiet(t *testing.T, e *statstest.Env, mu *sync.Mutex, sent *[][]byte) []any {
	n, stable := -1, 0
	for stable < 3 {
		e.Flush()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		if len(*sent) == n {
			stable++
		} else {
			stable, n = 0, len(*sent)
		}
		mu.Unlock()
	}
	mu.Lock()
	defer mu.Unlock()
	out := make([]any, 0, len(*sent))
	for _, b := range *sent {
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	*sent = nil
	return out
}
