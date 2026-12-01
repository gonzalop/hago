package zwavejs

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

func buildEventEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	return []entity.Entity{newZWaveEventEntity(rt, info)}
}

func ccAndLabel(val *client.Value) string {
	ccName := val.CommandClassName
	if len(ccName) > 0 {
		ccName = strings.ToUpper(ccName[:1]) + strings.ToLower(ccName[1:])
	}
	label := strings.ToLower(val.Metadata.Label)
	return strings.TrimSpace(ccName + " " + label)
}

type zwaveEventEntity struct {
	event.Entity
	zwaveBase

	states map[int]string
}

func newZWaveEventEntity(rt *EntryRuntime, info *DiscoveryInfo) *zwaveEventEntity {
	e := &zwaveEventEntity{
		states: make(map[int]string),
	}
	e.initBase(&e.Base, rt, info)

	pv := info.PrimaryValue
	if len(pv.Metadata.States) > 0 {
		types := make([]string, 0, len(pv.Metadata.States))
		for k, v := range pv.Metadata.States {
			types = append(types, v)
			if n, err := strconv.Atoi(k); err == nil {
				e.states[n] = v
			}
		}
		sort.Strings(types)
		e.AttrEventTypes = types
	} else {
		e.AttrEventTypes = []string{ccAndLabel(pv)}
	}
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	return e
}

func (e *zwaveEventEntity) Available() bool { return e.available() }

func (e *zwaveEventEntity) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.addedToHass(e)
	e.OnRemove(e.info.Node.On("value notification", func(ev client.Event) {
		if ev.ValueNotification != nil {
			e.handleValueNotification(ev.ValueNotification)
		}
	}))
	return nil
}

func (e *zwaveEventEntity) handleValueNotification(vn *client.ValueNotificationEvent) {
	pv := e.primaryValue()
	if vn.CommandClass != pv.CommandClass ||
		vn.Endpoint != pv.Endpoint ||
		vn.Property != pv.Property ||
		!valueKeysEqual(vn.PropertyKey, pv.PropertyKey) ||
		vn.Value == nil {
		return
	}
	eventName := ccAndLabel(pv)
	if n, ok := toInt(vn.Value); ok {
		if name, found := e.states[n]; found {
			eventName = name
		}
	}
	attrs := pyval.NewDict()
	_ = attrs.Set(AttrValue, vn.Value)
	var err error
	e.Mutate(func() {
		err = e.TriggerEvent(eventName, attrs)
	})
	if err == nil {
		entity.WriteState(e)
	}
}

func valueKeysEqual(a, b *client.ValueKey) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
