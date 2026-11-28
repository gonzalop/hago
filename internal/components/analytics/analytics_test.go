package analytics

import (
	"io"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestAnalyticsLabsSnapshotsSubscription(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := core.New(core.Options{ConfigDir: dir, Log: log})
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
	a, err := Setup(h, ws, nil)
	if err != nil {
		t.Fatal(err)
	}

	if v, _ := a.preferences().GetStr("snapshots"); v != false {
		t.Fatalf("initial snapshots = %v, want false", v)
	}

	_ = h.Bus.Fire("labs_updated", pyval.DictOf("domain", "analytics", "preview_feature", "snapshots", "enabled", true), core.OriginLocal, nil)
	h.BlockTillDone()
	if v, _ := a.preferences().GetStr("snapshots"); v != true {
		t.Fatalf("after enable, snapshots = %v, want true", v)
	}

	_ = h.Bus.Fire("labs_updated", pyval.DictOf("domain", "other", "preview_feature", "snapshots", "enabled", false), core.OriginLocal, nil)
	h.BlockTillDone()
	if v, _ := a.preferences().GetStr("snapshots"); v != true {
		t.Fatalf("unrelated domain changed snapshots to %v", v)
	}

	_ = h.Bus.Fire("labs_updated", pyval.DictOf("domain", "analytics", "preview_feature", "snapshots", "enabled", false), core.OriginLocal, nil)
	h.BlockTillDone()
	if v, _ := a.preferences().GetStr("snapshots"); v != false {
		t.Fatalf("after disable, snapshots = %v, want false", v)
	}
}
