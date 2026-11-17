package ulid

import (
	"testing"
	"time"
)

func TestULID(t *testing.T) {
	ts := time.Date(2026, 6, 15, 12, 34, 56, 789_000_000, time.UTC)
	id := At(ts)
	if len(id) != 26 {
		t.Fatalf("len %d", len(id))
	}
	// Python: ulid_transform.ulid_at_time(1781526896.789)[:10] == "01KV5ME84N"
	if id[:10] != "01KV5ME84N" {
		t.Errorf("timestamp part %s", id[:10])
	}
	got, ok := Time(id)
	if !ok || !got.Equal(ts) {
		t.Errorf("Time = %v %v", got, ok)
	}
	if At(ts) == id {
		t.Error("random part repeated")
	}
}
