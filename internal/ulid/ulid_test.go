package ulid

import (
	"fmt"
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

// TestToBytes uses ulid_transform's answers (the pinned venv).
func TestToBytes(t *testing.T) {
	for s, want := range map[string]string{
		"01KAQ3V4N5Q9X0J5Z8W2M7T6RA": "019aae3d92a5ba7a0917e8e0a87d1b0a",
		"7ZZZZZZZZZZZZZZZZZZZZZZZZZ": "ffffffffffffffffffffffffffffffff",
		"!!!!!!!!!!!!!!!!!!!!!!!!!!": "ffffffffffffffffffffffffffffffff",
		"0U0U0U0U0U0U0U0U0U0U0U0U0U": "ff3fcff0fcff3fcff0fcff3fcff0fcff",
		"ilo-ILO_uU#01234567890abcd": "213fc210fffff8022190a63a12052d8d",
		"abc":                        "",
	} {
		b, ok := ToBytes(s)
		if got := fmt.Sprintf("%x", b); got != want || ok != (want != "") {
			t.Errorf("%s: %s %v, want %s", s, got, ok, want)
		}
	}
}
