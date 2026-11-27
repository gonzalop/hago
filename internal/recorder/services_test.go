package recorder

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestGetStatisticsService(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	r := New(Options{
		ConfigDir:      dir,
		Bus:            h.Bus,
		State:          h.States.Get,
		TimeZone:       h.TimeZone,
		CommitInterval: 3600,
	})
	r.Start()
	defer func() { r.Stop(context.Background()) }()
	r.SetupServices(func(service string, sch core.ServiceSchema, resp core.SupportsResponse, fn func(context.Context, *core.ServiceCall) (*pyval.Dict, error)) {
		h.Services.Register(Domain, service, &core.Service{Schema: sch, SupportsResponse: resp, Handler: fn})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatal("recorder not ready")
	}
	_ = h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	mean := 21.5
	minV := 20.0
	maxV := 23.0
	if err := r.ImportStatistics(StatisticMetaData{
		StatisticID: "sensor.temp",
		Source:      Domain,
		Unit:        new("°C"),
		MeanType:    MeanArithmetic,
	}, false, []StatisticData{{
		Start: t0,
		Mean:  &mean,
		Min:   &minV,
		Max:   &maxV,
	}}, nil); err != nil {
		t.Fatalf("ImportStatistics: %v", err)
	}
	r.Flush(ctx)

	resp, err := h.Services.Call(ctx, Domain, "get_statistics", pyval.DictOf(
		"start_time", "2026-01-01T09:00:00+00:00",
		"end_time", "2026-01-01T12:00:00+00:00",
		"statistic_ids", pyval.NewList("sensor.temp"),
		"period", "hour",
		"types", pyval.NewList("mean", "min", "max"),
	), core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("get_statistics: %v", err)
	}
	statsV, ok := resp.GetStr("statistics")
	if !ok {
		t.Fatalf("missing statistics key in response: %v", resp)
	}
	statsD := statsV.(*pyval.Dict)
	rowsV, ok := statsD.GetStr("sensor.temp")
	if !ok {
		t.Fatalf("missing sensor.temp in statistics: %v", statsD)
	}
	rows := rowsV.(*pyval.List)
	if len(rows.Items) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows.Items))
	}
	row := rows.Items[0].(*pyval.Dict)
	if got, _ := row.GetStr("start"); got != "2026-01-01T10:00:00+00:00" {
		t.Errorf("start = %v, want 2026-01-01T10:00:00+00:00", got)
	}
	if got, _ := row.GetStr("mean"); got != 21.5 {
		t.Errorf("mean = %v, want 21.5", got)
	}
}

func TestRenameEntityRenamesStatistics(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	r := New(Options{
		ConfigDir:      dir,
		Bus:            h.Bus,
		State:          h.States.Get,
		TimeZone:       h.TimeZone,
		CommitInterval: 3600,
	})
	r.Start()
	defer func() { r.Stop(context.Background()) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatal("recorder not ready")
	}
	_ = h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	mean := 19.5
	for _, id := range []string{"sensor.old_temp", "sensor.occupied"} {
		if err := r.ImportStatistics(StatisticMetaData{
			StatisticID: id,
			Source:      Domain,
			Unit:        new("°C"),
			MeanType:    MeanArithmetic,
		}, false, []StatisticData{{Start: t0, Mean: &mean}}, nil); err != nil {
			t.Fatalf("ImportStatistics(%s): %v", id, err)
		}
	}
	r.Flush(ctx)

	// Rename sensor.old_temp -> sensor.new_temp via entity_registry_updated.
	_ = h.Bus.Fire("entity_registry_updated", pyval.DictOf(
		"action", "update",
		"entity_id", "sensor.new_temp",
		"old_entity_id", "sensor.old_temp",
	), core.OriginLocal, nil)
	r.Flush(ctx)

	_, res, err := r.StatisticsDuringPeriod(ctx, t0.Add(-time.Hour), t0.Add(time.Hour),
		[]string{"sensor.old_temp", "sensor.new_temp"}, "hour", nil, ParseTypes([]string{"mean"}))
	if err != nil {
		t.Fatalf("StatisticsDuringPeriod: %v", err)
	}
	if len(res["sensor.old_temp"]) != 0 {
		t.Errorf("expected no stats under sensor.old_temp, got %d", len(res["sensor.old_temp"]))
	}
	if len(res["sensor.new_temp"]) != 1 {
		t.Fatalf("sensor.new_temp stats = %d rows, want 1", len(res["sensor.new_temp"]))
	}
	if got, ok := res["sensor.new_temp"][0].Get("mean"); !ok || got == nil || *got != 19.5 {
		t.Errorf("sensor.new_temp mean = %v, want 19.5", got)
	}

	// Renaming into an already-in-use statistic_id must leave both intact.
	_ = h.Bus.Fire("entity_registry_updated", pyval.DictOf(
		"action", "update",
		"entity_id", "sensor.occupied",
		"old_entity_id", "sensor.new_temp",
	), core.OriginLocal, nil)
	r.Flush(ctx)

	_, res, err = r.StatisticsDuringPeriod(ctx, t0.Add(-time.Hour), t0.Add(time.Hour),
		[]string{"sensor.new_temp", "sensor.occupied"}, "hour", nil, ParseTypes([]string{"mean"}))
	if err != nil {
		t.Fatalf("StatisticsDuringPeriod after collision: %v", err)
	}
	if len(res["sensor.new_temp"]) != 1 || len(res["sensor.occupied"]) != 1 {
		t.Errorf("collision should preserve both: new_temp=%d occupied=%d", len(res["sensor.new_temp"]), len(res["sensor.occupied"]))
	}
}
