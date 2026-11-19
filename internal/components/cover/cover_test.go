package cover

import (
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestToggleDirection(t *testing.T) {
	yes, no := true, false
	e := &Entity{}
	e.AttrIsClosed = &no
	if got := toggleFunc(e); got != "close" {
		t.Fatalf("partly open, no direction: %s, want close", got)
	}
	// Reported closing, then stopped part way: open next.
	e.AttrIsClosing = &yes
	if s := e.State(); s != StateClosing {
		t.Fatalf("state %v", s)
	}
	if got := toggleFunc(e); got != "stop" {
		t.Fatalf("closing: %s, want stop", got)
	}
	e.AttrIsClosing = &no
	if s := e.State(); s != StateOpen {
		t.Fatalf("state %v", s)
	}
	if got := toggleFunc(e); got != "open" {
		t.Fatalf("stopped after closing: %s, want open", got)
	}
	// A closed cover resets the direction.
	e.AttrIsClosed = &yes
	e.State()
	e.AttrIsClosed = &no
	if got := toggleFunc(e); got != "close" {
		t.Fatalf("after closed: %s, want close", got)
	}
	e.AttrCurrentCoverPosition = 100.0
	if got := toggleFunc(e); got != "close" {
		t.Fatalf("fully open: %s, want close", got)
	}
}

func TestFeaturesAndSpeeds(t *testing.T) {
	e := &Entity{AttrCurrentCoverTiltPosition: int64(5), AttrSupportedSpeeds: []string{"slow"}}
	want := FeatureOpen | FeatureClose | FeatureStop | FeatureSpeed | FeatureOpenTilt | FeatureCloseTilt |
		FeatureStopTilt | FeatureSetTiltPosition
	if got := *e.SupportedFeatures(); got != want {
		t.Errorf("features %d, want %d", got, want)
	}
	p := pyval.DictOf(AttrSpeed, "fast", AttrPosition, int64(3))
	if out := withoutUnsupportedSpeed(e, p); out.Len() != 1 || p.Len() != 2 {
		t.Errorf("unsupported speed kept: %s", pyval.Repr(out))
	}
	if out := withoutUnsupportedSpeed(e, pyval.DictOf(AttrSpeed, "slow")); out.Len() != 1 {
		t.Errorf("supported speed dropped")
	}
}
