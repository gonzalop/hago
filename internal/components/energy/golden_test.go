package energy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder/statstest"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

// testdata/golden/recorder/energy_<backend>.json is written by
// tools/golden/statistics_cases.py (ENERGY_CASES): the statistics of the
// sources' sensors, then the energy websocket commands through an admin's
// connection, the cost and power sensors' states and the energy platform's
// registry entries. HA's checkout has no built translations, so its
// sensors have no names: the replay translates nothing either
// (TestSensorNames checks the names).

func TestGoldenEnergySQLite(t *testing.T) { replay(t, "sqlite") }

// TestGoldenEnergyMariaDB needs HAGO_MARIADB_URL (a throwaway server).
func TestGoldenEnergyMariaDB(t *testing.T) { replay(t, "mariadb") }

func noTranslations(string, string, string) map[string]string { return nil }

func replay(t *testing.T, backend string) {
	statstest.Replay(t, "energy", backend, func(t *testing.T) statstest.Hooks {
		var reg *registry.Registries
		var m *entity.Manager
		var sp *sensor.RecorderPlatform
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
				m = entity.NewManager(e.H, reg, entity.Options{Log: e.Log, Translator: noTranslations})
				sensor.Setup(m)
				sp = sensor.NewRecorderPlatform(e.H, e.R, e.Log, nil)
				sp.SetIssueRegistry(reg.Issues)
				e.R.RegisterPlatform(sensor.Domain, sp)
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
				if _, err := Setup(Options{Hass: e.H, Recorder: e.R, WS: ws, Entities: m, Registry: reg.Entities, Sensors: sp,
					Log: e.Log}); err != nil {
					t.Fatal(err)
				}
				conn = ws.LocalConn(admin, func(b []byte) {
					mu.Lock()
					sent = append(sent, b)
					mu.Unlock()
				})
			},
			Normalize: normalize,
			Op: func(e *statstest.Env, op statstest.Op) (any, bool) {
				switch op.Op {
				case "ws":
					msgID++
					v, err := pyval.FromJSON(op.Msg)
					if err != nil {
						t.Fatal(err)
					}
					d := v.(*pyval.Dict)
					msg := pyval.DictOf("id", msgID)
					for i := range d.Len() {
						k, x := d.At(i)
						_ = msg.Set(k, x)
					}
					conn.Handle(msg)
					return quiet(t, e, &mu, &sent), true
				case "state":
					e.Flush()
					s := e.H.States.Get(op.EntityID)
					if s == nil {
						return nil, true
					}
					return statstest.ToAny(t, pyval.DictOf("state", s.State, "attributes", s.Attributes)), true
				case "entities":
					e.Flush()
					var entries []*registry.EntityEntry
					for _, x := range reg.Entities.List() {
						if x.Platform == Domain {
							entries = append(entries, x)
						}
					}
					sort.Slice(entries, func(i, j int) bool { return entries[i].EntityID < entries[j].EntityID })
					out := []any{}
					for _, x := range entries {
						var hidden any
						if x.HiddenBy != nil {
							hidden = *x.HiddenBy
						}
						out = append(out, pyval.DictOf("entity_id", x.EntityID, "unique_id", x.UniqueID,
							"hidden_by", hidden, "translation_key", ptr(x.TranslationKey), "has_entity_name", x.HasEntityName,
							"original_name", ptr(x.OriginalName), "original_device_class", ptr(x.OriginalDeviceClass),
							"unit_of_measurement", ptr(x.UnitOfMeasurement), "device_id", ptr(x.DeviceID)))
					}
					return statstest.ToAny(t, pyval.DictOf("l", pyval.NewList(out...))).(map[string]any)["l"], true
				}
				return nil, false
			},
		}
	})
}

func ptr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

var isoTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?\+00:00$`)

// normalize reduces the cost sensors' last_reset (the time of a reset)
// to its shape, and sorts the affected entities of the validation issues
// (a set in HA).
func normalize(op statstest.Op, v any) any {
	switch op.Op {
	case "state":
		if m, ok := v.(map[string]any); ok {
			if a, ok := m["attributes"].(map[string]any); ok {
				if s, ok := a["last_reset"].(string); ok && isoTime.MatchString(s) {
					a["last_reset"] = "<time>"
				}
			}
		}
	case "ws":
		var walk func(x any)
		walk = func(x any) {
			switch y := x.(type) {
			case map[string]any:
				if aff, ok := y["affected_entities"].([]any); ok {
					sort.Slice(aff, func(i, j int) bool { return fmt.Sprint(aff[i]) < fmt.Sprint(aff[j]) })
				}
				for _, z := range y {
					walk(z)
				}
			case []any:
				for _, z := range y {
					walk(z)
				}
			}
		}
		walk(v)
	}
	return v
}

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
