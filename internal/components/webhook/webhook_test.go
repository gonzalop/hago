package webhook

import (
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/httpapi"
)

func TestLocalOnlyAndRegister(t *testing.T) {
	wh := &Webhooks{log: slog.New(slog.DiscardHandler), hooks: map[string]*hook{}}
	called := 0
	h := func(w http.ResponseWriter, _ *http.Request, _ string) error {
		called++
		_, _ = io.WriteString(w, "ran")
		return nil
	}
	if err := wh.Register("d", "n", "local", h, true, nil); err != nil {
		t.Fatal(err)
	}
	if wh.Register("d", "n", "local", h, false, nil) == nil {
		t.Error("duplicate id registered")
	}
	if wh.Register("d", "n", "x", h, false, []string{"DELETE"}) == nil {
		t.Error("DELETE accepted")
	}
	for _, tc := range []struct {
		remote string
		ran    bool
	}{{"8.8.8.8", false}, {"", false}, {"192.168.1.5", true}, {"::1", true}} {
		called = 0
		var a netip.Addr
		if tc.remote != "" {
			a = netip.MustParseAddr(tc.remote)
		}
		r, _ := http.NewRequest("POST", "/api/webhook/local", strings.NewReader(""))
		rec := wh.handle(httpapi.WithInfo(r, &httpapi.RequestInfo{Remote: a}), "local", tc.remote)
		if (called == 1) != tc.ran || rec.status != http.StatusOK || (rec.body.String() == "ran") != tc.ran {
			t.Errorf("%q: called %d, status %d, body %q", tc.remote, called, rec.status, rec.body.String())
		}
	}
	wh.Unregister("local")
	if len(wh.ids) != 0 || len(wh.hooks) != 0 {
		t.Errorf("unregister left %v", wh.ids)
	}
}

func TestLocalOnlyNoMethodOracle(t *testing.T) {
	wh := &Webhooks{log: slog.New(slog.DiscardHandler), hooks: map[string]*hook{}}
	h := func(w http.ResponseWriter, _ *http.Request, _ string) error {
		_, _ = io.WriteString(w, "ran")
		return nil
	}
	if err := wh.Register("d", "n", "localpost", h, true, []string{http.MethodPost}); err != nil {
		t.Fatal(err)
	}
	// Remote GET against a POST-only local_only webhook must return 200 OK
	// (indistinguishable from an unregistered webhook), not 405.
	rRemote, _ := http.NewRequest(http.MethodGet, "/api/webhook/localpost", nil)
	recRemote := wh.handle(httpapi.WithInfo(rRemote, &httpapi.RequestInfo{Remote: netip.MustParseAddr("8.8.8.8")}), "localpost", "8.8.8.8")
	if recRemote.status != http.StatusOK || recRemote.body.String() != "" {
		t.Fatalf("remote GET on local_only POST webhook: status=%d body=%q, want 200 empty", recRemote.status, recRemote.body.String())
	}
	// Local GET still receives 405 Method Not Allowed.
	rLocal, _ := http.NewRequest(http.MethodGet, "/api/webhook/localpost", nil)
	recLocal := wh.handle(httpapi.WithInfo(rLocal, &httpapi.RequestInfo{Remote: netip.MustParseAddr("192.168.1.5")}), "localpost", "192.168.1.5")
	if recLocal.status != http.StatusMethodNotAllowed {
		t.Fatalf("local GET on local_only POST webhook: status=%d, want 405", recLocal.status)
	}
}
