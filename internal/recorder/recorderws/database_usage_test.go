package recorderws

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/wsapi"
)

func makeDict(kv ...any) *pyval.Dict {
	d := pyval.NewDict()
	for i := 0; i < len(kv); i += 2 {
		_ = d.Set(kv[i], kv[i+1])
	}
	return d
}

func TestDatabaseUsageAndEntityOptionsWS(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	r := recorder.New(recorder.Options{
		ConfigDir: dir,
		Bus:       h.Bus,
		Log:       log,
		EntityFilter: func(entityID string) bool {
			return entityID != "sensor.excluded"
		},
	})
	r.Start()
	defer r.Stop(context.Background())
	if !r.WaitReady(context.Background()) {
		t.Fatal("recorder did not become ready")
	}
	_ = h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

	attrs := makeDict("unit_of_measurement", "°C")
	if err := h.States.Set("sensor.temp", "21.5", attrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.States.Set("sensor.temp", "22.0", attrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()
	if !r.Flush(context.Background()) {
		t.Fatal("recorder flush failed")
	}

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
	ws, err := wsapi.Setup(h, wsapi.Options{
		Auth:   am,
		HTTP:   httpapi.NewServer(h, sc, httpapi.Options{}),
		Config: coreconfig.New(h, coreconfig.Options{}),
		Log:    log,
	})
	if err != nil {
		t.Fatal(err)
	}
	Setup(Options{Hass: h, Recorder: r, WS: ws, Log: log})

	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nonAdmin, err := am.CreateUser("User", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}

	newCaller := func(u *auth.User) (func(*pyval.Dict) *pyval.Dict, func()) {
		ch := make(chan *pyval.Dict, 8)
		conn := ws.LocalConn(u, func(b []byte) {
			if v, err := pyval.FromJSON(b); err == nil {
				if d, ok := v.(*pyval.Dict); ok {
					ch <- d
				}
			}
		})
		call := func(msg *pyval.Dict) *pyval.Dict {
			t.Helper()
			wantID, _ := msg.GetStr("id")
			conn.Handle(msg)
			deadline := time.After(5 * time.Second)
			for {
				select {
				case d := <-ch:
					if id, _ := d.GetStr("id"); id == wantID {
						return d
					}
				case <-deadline:
					t.Fatalf("timed out waiting for response id=%v", wantID)
				}
			}
		}
		return call, conn.CancelSubscriptions
	}

	adminCall, closeAdmin := newCaller(admin)
	defer closeAdmin()
	userCall, closeUser := newCaller(nonAdmin)
	defer closeUser()

	// 1. Admin required for both commands.
	res := userCall(makeDict("id", int64(1), "type", "recorder/database_usage"))
	if ok, _ := res.GetStr("success"); ok != false {
		t.Fatalf("expected non-admin database_usage to fail, got %v", res)
	}
	res = userCall(makeDict("id", int64(2), "type", "recorder/entity_options/get", "entity_id", "sensor.temp"))
	if ok, _ := res.GetStr("success"); ok != false {
		t.Fatalf("expected non-admin entity_options/get to fail, got %v", res)
	}

	// 2. recorder/database_usage with refresh=false before any run returns null.
	res = adminCall(makeDict("id", int64(3), "type", "recorder/database_usage"))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("database_usage(refresh=false) failed: %v", res)
	}
	if val, _ := res.GetStr("result"); val != nil {
		t.Fatalf("expected nil result before first refresh, got %v", val)
	}

	// 3. recorder/database_usage with refresh=true analyzes the DB.
	res = adminCall(makeDict("id", int64(4), "type", "recorder/database_usage", "refresh", true))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("database_usage(refresh=true) failed: %v", res)
	}
	rawReport, _ := res.GetStr("result")
	report, ok := rawReport.(*pyval.Dict)
	if !ok {
		t.Fatalf("expected dict result, got %v", res)
	}
	if total, _ := report.GetStr("total_bytes"); total == nil || total.(int64) <= 0 {
		t.Fatalf("expected positive total_bytes, got %v", total)
	}
	entitiesVal, _ := report.GetStr("entities")
	if entitiesVal == nil {
		t.Fatalf("missing entities in %v", report)
	}
	entities := entitiesVal.(*pyval.List)
	found := false
	for _, item := range entities.Items {
		ed := item.(*pyval.Dict)
		if eid, _ := ed.GetStr("entity_id"); eid == "sensor.temp" {
			found = true
			if st, _ := ed.GetStr("states"); st != int64(2) {
				t.Fatalf("expected 2 states for sensor.temp, got %v", st)
			}
		}
	}
	if !found {
		t.Fatalf("sensor.temp not found in entities: %v", entities)
	}

	// 4. Subsequent refresh=false returns cached report.
	res = adminCall(makeDict("id", int64(5), "type", "recorder/database_usage", "refresh", false))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("cached database_usage failed: %v", res)
	}
	if cached, _ := res.GetStr("result"); cached == nil {
		t.Fatalf("expected cached report, got nil")
	}

	// 5. recorder/entity_options/get for recorded and excluded entities + invalid entity_id.
	res = adminCall(makeDict("id", int64(6), "type", "recorder/entity_options/get", "entity_id", "sensor.temp"))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("entity_options/get recorded failed: %v", res)
	}
	optRes, _ := res.GetStr("result")
	if v, has := optRes.(*pyval.Dict).GetStr("recording_disabled_by"); !has || v != nil {
		t.Fatalf("expected recording_disabled_by=nil for recorded entity, got %v", optRes)
	}

	res = adminCall(makeDict("id", int64(7), "type", "recorder/entity_options/get", "entity_id", "sensor.excluded"))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("entity_options/get excluded failed: %v", res)
	}
	optRes, _ = res.GetStr("result")
	if v, _ := optRes.(*pyval.Dict).GetStr("recording_disabled_by"); v != "user" {
		t.Fatalf("expected recording_disabled_by=user for excluded entity, got %v", optRes)
	}

	res = adminCall(makeDict("id", int64(8), "type", "recorder/entity_options/get", "entity_id", "not_an_entity"))
	if ok, _ := res.GetStr("success"); ok != false {
		t.Fatalf("expected invalid entity_id to fail, got %v", res)
	}
}
