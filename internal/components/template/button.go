package templatecomp

import (
	"context"

	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// Button is StateButtonEntity.
type Button struct {
	button.Entity
	common
}

func newButton(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *Button {
	b := &Button{}
	b.init(b, env, h, conf, button.Domain, []string{"device_class"}, false, "state", nil)
	b.Attr.UniqueID = uid
	b.Attr.ShouldPoll = entity.Set(false)
	dc, _ := conf.GetStr("device_class")
	b.Attr.DeviceClass = entity.Set(optStr(dc))
	b.scripts = b.addScripts(conf, "press")
	return b
}

// Press implements button.Presser (async_press).
func (b *Button) Press(ctx context.Context) error { return b.runScript(ctx, "press", nil) }

func (b *Button) restoredSet() bool                      { return false }
func (b *Button) restoreLastStateState(*core.State) bool { return true }

// AddedToHass implements entity.AddedToHass.
func (b *Button) AddedToHass(ctx context.Context) error {
	if err := b.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	b.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (b *Button) EntityIDChanged(string) { b.entityIDChanged() }
