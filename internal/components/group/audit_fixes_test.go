package group

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestGroupsConcurrentSetRemoveReload(t *testing.T) {
	h, m := newTestEnv(t)
	load := func() (*config.Config, error) {
		return config.Load(h.ConfigDir, slog.New(slog.DiscardHandler))
	}
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(context.Background(), m, cfg, load); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(3)
		oid := fmt.Sprintf("g%d", i%3)
		go func() {
			defer wg.Done()
			_, _ = h.Services.Call(ctx, Domain, "set", pyval.DictOf(
				"object_id", oid,
				"entities", pyval.NewList("light.a"),
			), core.CallOptions{})
		}()
		go func() {
			defer wg.Done()
			_, _ = h.Services.Call(ctx, Domain, "remove", pyval.DictOf(
				"object_id", oid,
			), core.CallOptions{})
		}()
		go func() {
			defer wg.Done()
			_, _ = h.Services.Call(ctx, Domain, "reload", pyval.NewDict(), core.CallOptions{})
		}()
	}
	wg.Wait()
}

func TestLightGroupEmptySupportedColorModes(t *testing.T) {
	h, m := newTestEnv(t)
	light.Setup(m)

	h.States.Set("light.a", "on", pyval.DictOf(
		light.AttrSupportedColorModes, pyval.NewList(),
		light.AttrColorMode, light.ColorModeOnOff,
	), core.SetOptions{})

	g := newLightGroup(h, new("uid_light_empty"), "Empty Modes", []string{"light.a"}, false)
	addGroupEntity(t, m, light.Domain, g)

	st := h.States.Get("light.empty_modes")
	if st == nil || st.State != "on" {
		t.Fatalf("state = %v, want on", st)
	}
}

func TestMeanCircleShortElements(t *testing.T) {
	if got := meanCircle([]any{pyval.NewList(), pyval.NewList(int64(10))}); got != nil {
		t.Fatalf("all short = %v, want nil", got)
	}
	got := meanCircle([]any{
		pyval.NewList(int64(10)),
		pyval.NewList(float64(90), float64(50)),
		pyval.NewList(float64(90), float64(100)),
	})
	tup, ok := got.(pyval.Tuple)
	if !ok || len(tup) != 2 {
		t.Fatalf("got %#v, want 2-tuple", got)
	}
	if tup[0] != float64(90) || tup[1] != float64(75) {
		t.Fatalf("got %v, want (90, 75)", tup)
	}
}
