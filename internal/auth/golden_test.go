package auth

import (
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

const goldenCases = "../../testdata/golden/auth/cases.json"

func loadCases(t *testing.T) *pyval.Dict {
	t.Helper()
	b, err := os.ReadFile(goldenCases)
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyval.FromJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyval.Dict)
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

func items(v any) []any { return v.(*pyval.List).Items }

func orjson(t *testing.T, v any) string {
	t.Helper()
	b, err := pyval.Orjson(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGoldenMerge(t *testing.T) {
	for _, c := range items(get(loadCases(t), "merge")) {
		d := c.(*pyval.Dict)
		got := MergePolicies(items(get(d, "policies")))
		if g, w := orjson(t, got), orjson(t, get(d, "result")); g != w {
			t.Errorf("merge %s: got %s, want %s", orjson(t, get(d, "policies")), g, w)
		}
	}
}

type mapLookup struct{ entities, areas *pyval.Dict }

func (l mapLookup) EntityDeviceID(id string) string {
	v, _ := l.entities.GetStr(id)
	s, _ := v.(string)
	return s
}

func (l mapLookup) DeviceEffectiveAreaID(id string) string {
	v, _ := l.areas.GetStr(id)
	s, _ := v.(string)
	return s
}

func TestGoldenEntityPolicies(t *testing.T) {
	cases := loadCases(t)
	lk := get(cases, "entity_lookup").(*pyval.Dict)
	l := mapLookup{get(lk, "entities").(*pyval.Dict), get(lk, "areas").(*pyval.Dict)}
	for _, c := range items(get(cases, "entity")) {
		d := c.(*pyval.Dict)
		pol := get(d, "policy")
		p := newPolicyPermissions(pyval.DictOf(CatEntities, pol), l)
		all := get(d, "access_all").(*pyval.Dict)
		for i := range all.Len() {
			k, v := all.At(i)
			if got := p.AccessAllEntities(k.(string)); got != v.(bool) {
				t.Errorf("policy %s: access_all %s = %v, want %v", orjson(t, pol), k, got, v)
			}
		}
		checks := get(d, "checks").(*pyval.Dict)
		for i := range checks.Len() {
			k, v := checks.At(i)
			ks := k.(string)
			var id, key string
			for j := len(ks) - 1; j >= 0; j-- {
				if ks[j] == '/' {
					id, key = ks[:j], ks[j+1:]
					break
				}
			}
			if got := p.CheckEntity(id, key); got != v.(bool) {
				t.Errorf("policy %s: check %s = %v, want %v", orjson(t, pol), ks, got, v)
			}
		}
	}
}

func TestGoldenBcrypt(t *testing.T) {
	for _, c := range items(get(loadCases(t), "bcrypt")) {
		d := c.(*pyval.Dict)
		h, pw, ok := get(d, "hash").(string), get(d, "password").(string), get(d, "ok").(bool)
		got := bcrypt.CompareHashAndPassword([]byte(h), truncate72(pw)) == nil
		if got != ok {
			t.Errorf("checkpw(%q, %s) = %v, want %v", pw, h, got, ok)
		}
	}
	// Hashes hago writes are what HA stores: base64 of a $2b$12$ hash.
	enc, err := hashPassword("x")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(enc)
	if cost, err := bcrypt.Cost(raw); string(raw[:4]) != "$2b$" || err != nil || cost != bcryptCost {
		t.Errorf("hash %q (cost %d, %v)", raw, cost, err)
	}
	if bcrypt.CompareHashAndPassword(raw, []byte("x")) != nil {
		t.Error("own hash does not verify")
	}
}

func TestGoldenUsernames(t *testing.T) {
	for _, c := range items(get(loadCases(t), "usernames")) {
		d := c.(*pyval.Dict)
		u, want := get(d, "username").(string), get(d, "normalized").(string)
		if got := NormalizeUsername(u); got != want {
			t.Errorf("normalize(%q) = %q, want %q", u, got, want)
		}
	}
}

func noTimers(t *testing.T) *core.Hass {
	t.Helper()
	return core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
}

func TestGoldenStore(t *testing.T) {
	cases := get(loadCases(t), "store").(*pyval.Dict)
	for i := range cases.Len() {
		k, v := cases.At(i)
		name, c := k.(string), v.(*pyval.Dict)
		t.Run(name, func(t *testing.T) {
			h := noTimers(t)
			if stored := get(c, "stored"); stored != nil {
				dir := filepath.Join(h.ConfigDir, storage.Dir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				env := orjson(t, pyval.DictOf("version", int64(1), "minor_version", int64(1), "key", "auth", "data", stored))
				if err := os.WriteFile(filepath.Join(dir, StorageKey), []byte(env), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			st := NewStore(h, nil)
			if err := st.Load(); err != nil {
				t.Fatal(err)
			}
			if g, w := orjson(t, st.dataToSave()), orjson(t, get(c, "saved")); g != w {
				t.Errorf("saved:\n got %s\nwant %s", g, w)
			}
			admins := get(c, "is_admin").(*pyval.Dict)
			for j := range admins.Len() {
				id, want := admins.At(j)
				if got := st.User(id.(string)).IsAdmin(); got != want.(bool) {
					t.Errorf("is_admin(%s) = %v, want %v", id, got, want)
				}
			}
		})
	}
}
