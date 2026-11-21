package lock

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenLock implements every lock method; a method the spec does not
// define raises NotImplementedError, as LockEntity's.
type goldenLock struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenLock) SetAttr(name string, v any) bool {
	switch name {
	case "changed_by":
		g.AttrChangedBy = platformtest.OptStr(v)
	case "code_format":
		g.AttrCodeFormat = platformtest.OptStr(v)
	case "is_locked":
		g.AttrIsLocked = platformtest.OptBool(v)
	case "is_locking":
		g.AttrIsLocking = platformtest.OptBool(v)
	case "is_unlocking":
		g.AttrIsUnlocking = platformtest.OptBool(v)
	case "is_open":
		g.AttrIsOpen = platformtest.OptBool(v)
	case "is_opening":
		g.AttrIsOpening = platformtest.OptBool(v)
	case "is_jammed":
		g.AttrIsJammed = platformtest.OptBool(v)
	default:
		return false
	}
	return true
}

func (g *goldenLock) call(method string, p *pyval.Dict) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, p)
}

func (g *goldenLock) Lock(_ context.Context, p *pyval.Dict) error   { return g.call("async_lock", p) }
func (g *goldenLock) Unlock(_ context.Context, p *pyval.Dict) error { return g.call("async_unlock", p) }
func (g *goldenLock) Open(_ context.Context, p *pyval.Dict) error   { return g.call("async_open", p) }

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenLock{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
