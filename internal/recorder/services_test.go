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
