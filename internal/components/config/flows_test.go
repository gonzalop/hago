package config

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
)

type testUser struct{ admin bool }

func (u *testUser) UserID() string  { return "u1" }
func (u *testUser) IsActive() bool  { return true }
func (u *testUser) IsAdmin() bool   { return u.admin }
func (u *testUser) LocalOnly() bool { return false }

func TestFlowResourceDeleteRequiresAdmin(t *testing.T) {
	v := &flowViews{}
	del := v.resource()["DELETE"]

	req := httptest.NewRequest(http.MethodDelete, "/api/config/config_entries/flow/abc", nil)
	req = httpapi.WithInfo(req, &httpapi.RequestInfo{User: &testUser{admin: false}})

	err := del(httptest.NewRecorder(), req)
	if _, ok := errors.AsType[*core.Unauthorized](err); !ok {
		t.Fatalf("expected *core.Unauthorized for non-admin DELETE, got %v", err)
	}
}
