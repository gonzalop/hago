package collection

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

func TestCollection(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	ids := &IDManager{}
	hooks := Hooks{
		Create:      func(d *pyval.Dict) (*pyval.Dict, error) { return d, nil },
		SuggestedID: func(d *pyval.Dict) string { v, _ := d.GetStr("name"); return v.(string) },
		Update: func(item, d *pyval.Dict) (*pyval.Dict, error) {
			out := item.Copy()
			for i := range d.Len() {
				k, v := d.At(i)
				_ = out.Set(k, v)
			}
			return out, nil
		},
	}
	a := New(storage.New(h, 1, 1, "a", storage.Options{}), hooks, ids)
	b := New(storage.New(h, 1, 1, "b", storage.Options{}), hooks, ids)
	var log []string
	a.Listen(func(ch Change) func() {
		log = append(log, "l:"+ch.Type)
		return func() { log = append(log, "after:"+ch.Type) }
	})
	a.ListenSet(func([]Change) { log = append(log, "set") })
	x, _ := a.Create(pyval.DictOf("name", "My Item"))
	y, _ := b.Create(pyval.DictOf("name", "My Item")) // shared id space
	if get(x, "id") != "my_item" || get(y, "id") != "my_item_2" {
		t.Fatalf("ids %v %v", get(x, "id"), get(y, "id"))
	}
	if got := strings.Join(log, " "); got != "l:added set after:added" {
		t.Fatalf("order: %s", got)
	}
	if _, err := a.Update("my_item", pyval.DictOf("id", "x")); err == nil || err.Error() != "Cannot update ID" {
		t.Fatalf("update id: %v", err)
	}
	if u, err := a.Update("my_item", pyval.DictOf("name", "New")); err != nil || get(u, "name") != "New" {
		t.Fatalf("update: %v %v", u, err)
	}
	if err := a.Delete("nope"); err == nil || err.Error() != "Item nope not found." {
		t.Fatalf("delete: %v", err)
	}
	if err := a.Delete("my_item"); err != nil || len(a.Items()) != 0 {
		t.Fatalf("delete: %v", err)
	}
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}
