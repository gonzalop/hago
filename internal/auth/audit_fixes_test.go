package auth

import (
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestStoreDecodeCorruptNonObjectItems(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	cases := []struct {
		name string
		data *pyval.Dict
	}{
		{"groups", pyval.DictOf("groups", pyval.NewList("not-a-dict"), "users", pyval.NewList(), "credentials", pyval.NewList(), "refresh_tokens", pyval.NewList())},
		{"users", pyval.DictOf("groups", pyval.NewList(), "users", pyval.NewList(int64(42)), "credentials", pyval.NewList(), "refresh_tokens", pyval.NewList())},
		{"credentials", pyval.DictOf("groups", pyval.NewList(), "users", pyval.NewList(), "credentials", pyval.NewList(nil), "refresh_tokens", pyval.NewList())},
		{"refresh_tokens", pyval.DictOf("groups", pyval.NewList(), "users", pyval.NewList(), "credentials", pyval.NewList(), "refresh_tokens", pyval.NewList(true))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &Store{
				hass:        h,
				groups:      map[string]*Group{},
				users:       map[string]*User{},
				tokenToUser: map[string]string{},
			}
			if err := st.decode(tc.data); err == nil {
				t.Fatalf("expected error decoding corrupt %s item", tc.name)
			}
		})
	}
}

func TestCreateRefreshTokenForRemovedUserRejected(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	m, err := New(h, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateUser("Owner", []string{GroupIDAdmin}, nil); err != nil {
		t.Fatal(err)
	}
	u, err := m.CreateUser("Temp", []string{GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.RemoveUser(u)
	cid := "http://localhost/"
	if rt, err := m.CreateRefreshToken(u, RefreshTokenCreate{ClientID: &cid}); err == nil || rt != nil {
		t.Fatalf("CreateRefreshToken on removed user = (%v, %v), want error", rt, err)
	}
}
