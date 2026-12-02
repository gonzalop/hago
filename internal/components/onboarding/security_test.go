package onboarding

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	authcomp "github.com/gonzalop/hago/internal/components/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/registry"
)

func TestOnboardingWaitRejectedAfterOnboarded(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := Load(h, am)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(h, conf, httpapi.Options{Auth: am.HTTPAuth()})
	cfg := coreconfig.New(h, coreconfig.Options{})
	cfg.Components().Add("backup")
	regs := registry.New(h, registry.Options{})
	ac, err := authcomp.Setup(h, authcomp.Options{Auth: am, HTTP: srv})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Setup(Options{Auth: am, AuthComp: ac, HTTP: srv, Config: cfg, Areas: regs.Areas}); err != nil {
		t.Fatal(err)
	}

	// Before onboarding finishes, integration/wait works.
	body, _ := json.Marshal(map[string]string{"domain": "backup"})
	req := httptest.NewRequest(http.MethodPost, "/api/onboarding/integration/wait", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("before onboarded: status = %d, want 200", rec.Code)
	}

	// Mark all steps done.
	o.mu.Lock()
	for _, s := range steps {
		if !o.doneLocked(s) {
			o.appendDone(s)
		}
	}
	o.onboarded = true
	o.mu.Unlock()

	// After onboarding completes, unauthenticated integration/wait must be rejected.
	req2 := httptest.NewRequest(http.MethodPost, "/api/onboarding/integration/wait", bytes.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("after onboarded: status = %d, want 401", rec2.Code)
	}
}

func TestOnboardingUserAfterCallbackNoDeadlock(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := Load(h, am)
	if err != nil {
		t.Fatal(err)
	}
	// Mark all steps other than user done so completing user triggers listeners.
	o.mu.Lock()
	for _, s := range steps {
		if s != StepUser && !o.doneLocked(s) {
			o.appendDone(s)
		}
	}
	o.mu.Unlock()

	listenerCalled := false
	o.AddListener(func() {
		// Acquiring o.mu inside the listener would deadlock if user() held o.mu.
		_ = o.IsOnboarded()
		listenerCalled = true
	})

	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(h, conf, httpapi.Options{Auth: am.HTTPAuth()})
	cfg := coreconfig.New(h, coreconfig.Options{})
	regs := registry.New(h, registry.Options{})
	ac, err := authcomp.Setup(h, authcomp.Options{Auth: am, HTTP: srv})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Setup(Options{Auth: am, AuthComp: ac, HTTP: srv, Config: cfg, Areas: regs.Areas}); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]string{
		"name":      "Owner",
		"username":  "owner",
		"password":  "secret",
		"client_id": "http://localhost/",
		"language":  "en",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/onboarding/users", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/onboarding/users = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if !listenerCalled {
		t.Fatal("expected onboarding listener to be called")
	}
}

func TestMarkDoneRollbackOnSaveError(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := Load(h, am)
	if err != nil {
		t.Fatal(err)
	}

	// Replace .storage/onboarding with a directory so store.Save fails on rename/write.
	storagePath := filepath.Join(dir, ".storage", "onboarding")
	if err := os.MkdirAll(storagePath, 0o755); err != nil {
		t.Fatal(err)
	}

	o.mu.Lock()
	_, err = o.markDoneLocked(StepCoreConfig)
	done := o.doneLocked(StepCoreConfig)
	o.mu.Unlock()

	if err == nil {
		t.Fatal("expected Save error when storage target is a directory")
	}
	if done {
		t.Fatal("step should be rolled back when store.Save fails")
	}
}
