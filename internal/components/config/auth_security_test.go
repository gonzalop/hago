package config

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestNonOwnerAdminCannotUpdateOwner(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := am.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := am.CreateUser("OtherAdmin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	comp := &Component{auth: am}
	conn := &wsapi.Conn{User: otherAdmin, Hass: h}
	msg := &wsapi.Msg{
		ID: 1,
		Data: pyval.DictOf(
			"user_id", owner.ID,
			"group_ids", pyval.NewList(auth.GroupIDUser),
			"local_only", true,
		),
	}
	err = comp.authUpdate(conn, msg)
	if _, ok := errors.AsType[*core.Unauthorized](err); !ok {
		t.Fatalf("authUpdate by non-owner admin on owner returned %v, want *core.Unauthorized", err)
	}
	if !owner.IsAdmin() || owner.LocalOnly() {
		t.Fatalf("owner was modified despite unauthorized error: admin=%v localOnly=%v", owner.IsAdmin(), owner.LocalOnly())
	}
}
