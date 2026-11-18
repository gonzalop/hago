package platformtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/storage"
)

// RestoreEnv is NewEnv on a config dir whose core.restore_state holds the
// state of entityID, with extraData (JSON, "null" for none), as a previous
// run saved it.
func RestoreEnv(t *testing.T, entityID, state, attrs, extraData string) *Env {
	t.Helper()
	item := `{"state":{"entity_id":"` + entityID + `","state":"` + state + `","attributes":` + attrs + `,` +
		`"last_changed":"2026-06-14T10:00:00+00:00","last_reported":"2026-06-14T10:00:00+00:00",` +
		`"last_updated":"2026-06-14T10:00:00+00:00","context":{"id":"01J0000000000000000000000A","parent_id":null,"user_id":null}},` +
		`"extra_data":` + extraData + `,"last_seen":"2026-06-15T11:00:00+00:00","entity_registry_id":null}`
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	data := `{"version":1,"minor_version":1,"key":"core.restore_state","data":[` + item + `]}`
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, entity.RestoreStorageKey), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	env := newEnvIn(t, dir)
	if err := env.M.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	return env
}
