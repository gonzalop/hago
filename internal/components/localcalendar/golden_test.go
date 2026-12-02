package localcalendar

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type fixedClock struct {
	t time.Time
}

func (c fixedClock) Now() time.Time { return c.t }

type goldenFile struct {
	Timezone  string            `json:"timezone"`
	FrozenNow string            `json:"frozen_now"`
	Cases     []json.RawMessage `json:"cases"`
}

func newTestEnv(t *testing.T, frozenNow time.Time, loc *time.Location) (*core.Hass, *entity.Manager, *configentries.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	h := core.New(core.Options{
		ConfigDir: dir,
		Clock:     fixedClock{t: frozenNow.UTC()},
	})
	h.SetTimeZone(loc)
	ce := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: ce})
	m := entity.NewManager(h, reg, entity.Options{})
	calendar.Setup(m)
	ce.Attach(configentries.Env{Entities: m, Registries: reg, Component: m.Component})
	Register(Options{
		Hass:          h,
		Entities:      m,
		ConfigEntries: ce,
	})
	return h, m, ce, dir
}

func setupEntry(t *testing.T, ce *configentries.Manager, id, name, storageKey string) string {
	t.Helper()
	_, err := ce.Add(context.Background(), configentries.NewEntry{
		EntryID: id,
		Domain:  Domain,
		Title:   name,
		Source:  configentries.SourceUser,
		Data:    pyval.DictOf(ConfCalendarName, name, ConfStorageKey, storageKey),
		Version: 1,
	})
	if err != nil {
		t.Fatalf("add config entry: %v", err)
	}
	return "calendar." + storageKey
}

func snapshotState(h *core.Hass, eid string) map[string]any {
	st := h.States.Get(eid)
	if st == nil {
		return map[string]any{"missing": true}
	}
	return map[string]any{
		"state":      st.State,
		"attributes": toJSONValue(st.Attributes),
	}
}

func toJSONValue(v any) any {
	b, err := json.Marshal(pyToGo(v))
	if err != nil {
		return nil
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func pyToGo(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		if x == nil {
			return nil
		}
		m := make(map[string]any, x.Len())
		for i := range x.Len() {
			k, val := x.At(i)
			m[pyval.Str(k)] = pyToGo(val)
		}
		return m
	case *pyval.List:
		if x == nil {
			return nil
		}
		s := make([]any, len(x.Items))
		for i, item := range x.Items {
			s[i] = pyToGo(item)
		}
		return s
	default:
		return v
	}
}

func callService(h *core.Hass, domain, service string, data *pyval.Dict, retResp bool) (any, error) {
	return h.Services.Call(context.Background(), domain, service, data, core.CallOptions{
		Blocking:       true,
		ReturnResponse: retResp,
	})
}

func TestCalendarGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "calendar", "cases.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var gf goldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("unmarshal golden: %v", err)
	}
	loc, err := time.LoadLocation(gf.Timezone)
	if err != nil {
		t.Fatalf("load tz %s: %v", gf.Timezone, err)
	}
	frozenNow, err := time.Parse(time.RFC3339, gf.FrozenNow)
	if err != nil {
		t.Fatalf("parse frozen_now: %v", err)
	}
	frozenNow = frozenNow.In(loc)

	for _, rawCase := range gf.Cases {
		var hdr struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(rawCase, &hdr)
		t.Run(hdr.Name, func(t *testing.T) {
			switch hdr.Name {
			case "basic_events_and_states":
				replayBasicCase(t, rawCase, frozenNow, loc)
			case "recurring_rrule_and_edits":
				replayRecurringCase(t, rawCase, frozenNow, loc)
			case "ics_import_and_status":
				replayImportedICSCase(t, rawCase, frozenNow, loc)
			default:
				t.Fatalf("unknown golden case %q", hdr.Name)
			}
		})
	}
}

func replayBasicCase(t *testing.T, raw json.RawMessage, frozenNow time.Time, loc *time.Location) {
	var tc struct {
		Steps []struct {
			Op     string         `json:"op"`
			State  map[string]any `json:"state"`
			Result struct {
				OK       bool           `json:"ok"`
				Response map[string]any `json:"response"`
			} `json:"result"`
			OK *bool `json:"ok"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		t.Fatalf("unmarshal basic case: %v", err)
	}

	h, _, ce, _ := newTestEnv(t, frozenNow, loc)
	eid := setupEntry(t, ce, "lc1", "Personal", "personal")

	for _, step := range tc.Steps {
		switch step.Op {
		case "initial_state":
			got := snapshotState(h, eid)
			if !reflect.DeepEqual(got, step.State) {
				t.Fatalf("initial_state mismatch:\ngot:  %#v\nwant: %#v", got, step.State)
			}
		case "create_active_timed":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid,
				"summary", "Morning Standup",
				"description", "Daily sync",
				"location", "Room 1",
				"start_date_time", "2026-06-15 09:30:00",
				"end_date_time", "2026-06-15 11:00:00",
			), false)
			if (err == nil) != step.Result.OK {
				t.Fatalf("create_active_timed ok=%v err=%v want=%v", err == nil, err, step.Result.OK)
			}
			got := snapshotState(h, eid)
			if !reflect.DeepEqual(got, step.State) {
				t.Fatalf("create_active_timed state mismatch:\ngot:  %#v\nwant: %#v", got, step.State)
			}
		case "create_all_day":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid,
				"summary", "Company Holiday",
				"start_date", "2026-06-16",
				"end_date", "2026-06-17",
			), false)
			if (err == nil) != step.Result.OK {
				t.Fatalf("create_all_day err=%v", err)
			}
		case "create_in_days":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid,
				"summary", "In 3 Days",
				"in", pyval.DictOf("days", int64(3)),
			), false)
			if (err == nil) != step.Result.OK {
				t.Fatalf("create_in_days err=%v", err)
			}
		case "create_in_weeks":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid,
				"summary", "In 1 Week",
				"in", pyval.DictOf("weeks", int64(1)),
			), false)
			if (err == nil) != step.Result.OK {
				t.Fatalf("create_in_weeks err=%v", err)
			}
		case "get_events_range":
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-15 00:00:00",
				"end_date_time", "2026-06-25 00:00:00",
			), true)
			if err != nil {
				t.Fatalf("get_events_range err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("get_events_range mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		case "get_events_duration":
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"duration", pyval.DictOf("hours", int64(36)),
			), true)
			if err != nil {
				t.Fatalf("get_events_duration err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("get_events_duration mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		case "bad_create_missing_time":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf("entity_id", eid, "summary", "Bad"), false)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		case "bad_create_both_date_and_dt":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid, "summary", "Bad",
				"start_date", "2026-06-16", "end_date", "2026-06-17",
				"start_date_time", "2026-06-16 10:00:00", "end_date_time", "2026-06-16 11:00:00",
			), false)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		case "bad_create_zero_duration_date":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid, "summary", "Bad",
				"start_date", "2026-06-16", "end_date", "2026-06-16",
			), false)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		case "bad_create_end_before_start_dt":
			_, err := callService(h, "calendar", "create_event", pyval.DictOf(
				"entity_id", eid, "summary", "Bad",
				"start_date_time", "2026-06-16 11:00:00", "end_date_time", "2026-06-16 10:00:00",
			), false)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		case "bad_get_missing_end_and_dur":
			_, err := callService(h, "calendar", "get_events", pyval.DictOf("entity_id", eid), true)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		case "bad_get_both_end_and_dur":
			_, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"end_date_time", "2026-06-16 10:00:00",
				"duration", pyval.DictOf("hours", int64(1)),
			), true)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		case "bad_get_end_before_start":
			_, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-16 12:00:00",
				"end_date_time", "2026-06-16 10:00:00",
			), true)
			if (err == nil) != *step.OK {
				t.Fatalf("%s ok=%v want=%v", step.Op, err == nil, *step.OK)
			}
		default:
			t.Fatalf("unhandled op %q", step.Op)
		}
	}
}

func replayRecurringCase(t *testing.T, raw json.RawMessage, frozenNow time.Time, loc *time.Location) {
	var tc struct {
		Steps []struct {
			Op     string `json:"op"`
			Result struct {
				OK       bool           `json:"ok"`
				Response map[string]any `json:"response"`
			} `json:"result"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		t.Fatalf("unmarshal recurring case: %v", err)
	}

	h, m, ce, _ := newTestEnv(t, frozenNow, loc)
	eid := setupEntry(t, ce, "lc2", "Recurring", "recurring")
	ent := m.Component(calendar.Domain).Entity(eid).(*Entity)

	rDaily := "FREQ=DAILY;COUNT=4"
	if err := ent.CreateEvent(context.Background(), calendar.EventInput{
		Summary: "Daily Check",
		Start:   time.Date(2026, 6, 15, 14, 0, 0, 0, loc),
		End:     time.Date(2026, 6, 15, 14, 30, 0, 0, loc),
		RRule:   &rDaily,
	}); err != nil {
		t.Fatalf("create daily: %v", err)
	}
	rMWF := "FREQ=WEEKLY;BYDAY=MO,WE,FR;COUNT=5"
	if err := ent.CreateEvent(context.Background(), calendar.EventInput{
		Summary: "MWF Workout",
		Start:   time.Date(2026, 6, 15, 7, 0, 0, 0, loc),
		End:     time.Date(2026, 6, 15, 8, 0, 0, 0, loc),
		RRule:   &rMWF,
	}); err != nil {
		t.Fatalf("create mwf: %v", err)
	}
	rMonthly := "FREQ=MONTHLY;COUNT=3"
	if err := ent.CreateEvent(context.Background(), calendar.EventInput{
		Summary:   "Payday",
		AllDay:    true,
		StartDate: pyval.Date{Year: 2026, Month: 6, Day: 15},
		EndDate:   pyval.Date{Year: 2026, Month: 6, Day: 16},
		RRule:     &rMonthly,
	}); err != nil {
		t.Fatalf("create monthly: %v", err)
	}

	rawEvs, err := ent.GetEvents(context.Background(),
		time.Date(2026, 6, 15, 0, 0, 0, 0, loc),
		time.Date(2026, 6, 20, 0, 0, 0, 0, loc),
	)
	if err != nil {
		t.Fatalf("get events: %v", err)
	}
	var dailyEvs, mwfEvs []calendar.Event
	for _, ev := range rawEvs {
		switch ev.Summary {
		case "Daily Check":
			dailyEvs = append(dailyEvs, ev)
		case "MWF Workout":
			mwfEvs = append(mwfEvs, ev)
		}
	}

	for _, step := range tc.Steps {
		switch step.Op {
		case "after_create_recurring":
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-15 00:00:00",
				"end_date_time", "2026-09-01 00:00:00",
			), true)
			if err != nil {
				t.Fatalf("after_create_recurring err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("after_create_recurring mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		case "after_edit_single":
			if err := ent.UpdateEvent(context.Background(), *dailyEvs[0].UID, calendar.EventInput{
				Summary: "Daily Check Special",
				Start:   time.Date(2026, 6, 16, 15, 0, 0, 0, loc),
				End:     time.Date(2026, 6, 16, 15, 45, 0, 0, loc),
			}, *dailyEvs[1].RecurrenceID, ""); err != nil {
				t.Fatalf("edit single: %v", err)
			}
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-15 00:00:00",
				"end_date_time", "2026-06-20 00:00:00",
			), true)
			if err != nil {
				t.Fatalf("after_edit_single err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("after_edit_single mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		case "after_delete_this_and_future":
			if err := ent.DeleteEvent(context.Background(), *dailyEvs[0].UID, *dailyEvs[2].RecurrenceID, rangeThisAndFuture); err != nil {
				t.Fatalf("delete this_and_future: %v", err)
			}
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-15 00:00:00",
				"end_date_time", "2026-06-20 00:00:00",
			), true)
			if err != nil {
				t.Fatalf("after_delete_this_and_future err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("after_delete_this_and_future mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		case "after_delete_single_mwf":
			if err := ent.DeleteEvent(context.Background(), *mwfEvs[0].UID, *mwfEvs[1].RecurrenceID, ""); err != nil {
				t.Fatalf("delete single mwf: %v", err)
			}
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-15 00:00:00",
				"end_date_time", "2026-06-26 00:00:00",
			), true)
			if err != nil {
				t.Fatalf("after_delete_single_mwf err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("after_delete_single_mwf mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		case "after_edit_this_and_future":
			allPaydays, err := ent.GetEvents(context.Background(),
				time.Date(2026, 6, 15, 0, 0, 0, 0, loc),
				time.Date(2026, 9, 1, 0, 0, 0, 0, loc),
			)
			if err != nil {
				t.Fatalf("get paydays: %v", err)
			}
			var paydays []calendar.Event
			for _, ev := range allPaydays {
				if ev.Summary == "Payday" {
					paydays = append(paydays, ev)
				}
			}
			rNew := "FREQ=MONTHLY;UNTIL=20260831"
			if err := ent.UpdateEvent(context.Background(), *paydays[0].UID, calendar.EventInput{
				Summary:   "Payday Shifted",
				AllDay:    true,
				StartDate: pyval.Date{Year: 2026, Month: 7, Day: 16},
				EndDate:   pyval.Date{Year: 2026, Month: 7, Day: 17},
				RRule:     &rNew,
			}, *paydays[1].RecurrenceID, rangeThisAndFuture); err != nil {
				t.Fatalf("edit this_and_future: %v", err)
			}
			res, err := callService(h, "calendar", "get_events", pyval.DictOf(
				"entity_id", eid,
				"start_date_time", "2026-06-15 00:00:00",
				"end_date_time", "2026-09-01 00:00:00",
			), true)
			if err != nil {
				t.Fatalf("after_edit_this_and_future err=%v", err)
			}
			got := toJSONValue(res)
			if !reflect.DeepEqual(got, step.Result.Response) {
				t.Fatalf("after_edit_this_and_future mismatch:\ngot:  %#v\nwant: %#v", got, step.Result.Response)
			}
		default:
			t.Fatalf("unhandled op %q", step.Op)
		}
	}
}

func replayImportedICSCase(t *testing.T, raw json.RawMessage, frozenNow time.Time, loc *time.Location) {
	var tc struct {
		ICS              string         `json:"ics"`
		State            map[string]any `json:"state"`
		ServiceGetEvents struct {
			OK       bool           `json:"ok"`
			Response map[string]any `json:"response"`
		} `json:"service_get_events"`
		APIEvents []any `json:"api_events"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		t.Fatalf("unmarshal imported case: %v", err)
	}

	h, m, ce, dir := newTestEnv(t, frozenNow, loc)
	storageDir := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatalf("mkdir storage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(storageDir, "local_calendar.imported.ics"), []byte(tc.ICS), 0o644); err != nil {
		t.Fatalf("write ics: %v", err)
	}

	eid := setupEntry(t, ce, "lc3", "Imported", "imported")

	gotState := snapshotState(h, eid)
	if !reflect.DeepEqual(gotState, tc.State) {
		t.Fatalf("imported state mismatch:\ngot:  %#v\nwant: %#v", gotState, tc.State)
	}

	res, err := callService(h, "calendar", "get_events", pyval.DictOf(
		"entity_id", eid,
		"start_date_time", "2026-06-15 00:00:00",
		"end_date_time", "2026-06-22 00:00:00",
	), true)
	if err != nil {
		t.Fatalf("imported get_events err=%v", err)
	}
	gotSvc := toJSONValue(res)
	if !reflect.DeepEqual(gotSvc, tc.ServiceGetEvents.Response) {
		t.Fatalf("imported service_get_events mismatch:\ngot:  %#v\nwant: %#v", gotSvc, tc.ServiceGetEvents.Response)
	}

	ent := m.Component(calendar.Domain).Entity(eid).(*Entity)
	evs, err := ent.GetEvents(context.Background(),
		time.Date(2026, 6, 15, 0, 0, 0, 0, loc),
		time.Date(2026, 6, 22, 0, 0, 0, 0, loc),
	)
	if err != nil {
		t.Fatalf("imported raw GetEvents err=%v", err)
	}
	gotAPI := make([]any, len(evs))
	for i, ev := range evs {
		gotAPI[i] = toJSONValue(ev.AsAPIDict(loc))
	}
	if !reflect.DeepEqual(gotAPI, tc.APIEvents) {
		t.Fatalf("imported api_events mismatch:\ngot:  %#v\nwant: %#v", gotAPI, tc.APIEvents)
	}
}
