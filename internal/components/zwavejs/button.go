package zwavejs

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
)

func buildButtonEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	if info.PlatformHint == "notification idle" {
		return []entity.Entity{newNotificationIdleButton(rt, info)}
	}
	return []entity.Entity{newBooleanNodeButton(rt, info)}
}

type booleanNodeButton struct {
	button.Entity
	zwaveBase
}

func newBooleanNodeButton(rt *EntryRuntime, info *DiscoveryInfo) *booleanNodeButton {
	e := &booleanNodeButton{}
	e.initBase(&e.Base, rt, info)
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	return e
}

func (e *booleanNodeButton) Available() bool { return e.available() }

func (e *booleanNodeButton) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.addedToHass(e)
	return nil
}

func (e *booleanNodeButton) Press(ctx context.Context) error {
	return e.setValue(ctx, e.info.PrimaryValue, true, nil)
}

type notificationIdleButton struct {
	button.Entity
	zwaveBase
}

func newNotificationIdleButton(rt *EntryRuntime, info *DiscoveryInfo) *notificationIdleButton {
	e := &notificationIdleButton{}
	e.initBase(&e.Base, rt, info)
	e.Attr.EntityCategory = entity.Str("config")
	e.Attr.Name = entity.Str(e.generateName(nameOpts{
		alternateValueName: info.PrimaryValue.PropertyName,
		additionalInfo:     []string{info.PrimaryValue.PropertyKeyName},
		namePrefix:         "Idle",
	}))
	uid := *e.Attr.UniqueID + ".notification_idle"
	e.Attr.UniqueID = &uid
	return e
}

func (e *notificationIdleButton) Available() bool { return e.available() }

func (e *notificationIdleButton) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.addedToHass(e)
	return nil
}

func (e *notificationIdleButton) Press(ctx context.Context) error {
	if err := e.rt.client.ManuallyIdleNotificationValue(ctx, e.info.Node.NodeID, e.info.PrimaryValue.ValueID()); err != nil {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Unable to idle notification value %s: %v", e.info.PrimaryValue.ID, err)}
	}
	return nil
}

type nodePingButton struct {
	button.Entity
	zwaveNodeBase
}

func newNodePingButton(rt *EntryRuntime, node *client.Node) *nodePingButton {
	e := &nodePingButton{}
	e.initNodeBase(&e.Base, rt, node)
	e.Attr.EntityCategory = entity.Str("config")
	e.Attr.TranslationKey = entity.Str("ping")
	uid := e.baseUniqueID + ".ping"
	e.Attr.UniqueID = &uid
	return e
}

func (e *nodePingButton) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.addedToHass(e)
	return nil
}

func (e *nodePingButton) Press(_ context.Context) error {
	go func() {
		_, _ = e.rt.client.Ping(context.Background(), e.node.NodeID)
	}()
	return nil
}
