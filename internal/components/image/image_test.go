package image

import (
	"fmt"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenImage struct {
	Entity
	t *testing.T
}

func (g *goldenImage) SetAttr(name string, v any) bool {
	if name != "image_last_updated" {
		return false
	}
	if v == nil {
		g.AttrImageLastUpdated = nil
		return true
	}
	dt, ok := dtutil.ParseDatetime(pyval.Str(v))
	if !ok {
		g.t.Fatalf("bad image_last_updated %v", v)
	}
	g.AttrImageLastUpdated = &dt
	return true
}

func (g *goldenImage) CallMethod(name string, _ []any) error {
	if name != "async_update_token" {
		return pyval.Errorf("AttributeError", "%s", name)
	}
	g.UpdateToken()
	return nil
}

// counterTokens makes the tokens 1000, 1001, ... as platform_image.py.
func counterTokens(t *testing.T) {
	n := 0x1000
	old := newToken
	newToken = func() string { n++; return fmt.Sprintf("%x", n-1) }
	t.Cleanup(func() { newToken = old })
}

func TestGolden(t *testing.T) {
	counterTokens(t)
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, _ *platformtest.Recorder) platformtest.Settable {
		g := &goldenImage{t: t}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
