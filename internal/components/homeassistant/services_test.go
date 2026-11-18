package homeassistant

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// The websocket golden cannot stop HA, so stop and restart are checked
// here.
func TestStopRestart(t *testing.T) {
	env := platformtest.NewEnv(t)
	am, err := auth.New(env.Hass, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var got []bool
	SetupServices(Options{Auth: am, Entities: env.M, Stop: func(restart bool) { got = append(got, restart) }})
	call := func(service string, data *pyval.Dict) {
		t.Helper()
		if _, err := env.Hass.Services.Call(context.Background(), Domain, service, data,
			core.CallOptions{Blocking: true, Context: core.NewContext("", "")}); err != nil {
			t.Fatalf("%s: %v", service, err)
		}
	}
	call("stop", nil)
	call("restart", pyval.DictOf("safe_mode", true))
	call("check_config", nil)
	if len(got) != 2 || got[0] || !got[1] {
		t.Errorf("stop handler calls %v, want [false true]", got)
	}
}
