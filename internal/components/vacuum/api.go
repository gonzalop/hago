package vacuum

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// RegisterAPI registers the vacuum websocket commands when the vacuum
// component is set up.
func RegisterAPI(m *entity.Manager, ws *wsapi.API) {
	if ws == nil {
		return
	}
	m.OnComponent(Domain, func(c *entity.Component) {
		ws.Register(&wsapi.Command{
			Type:  "vacuum/get_segments",
			Admin: true,
			Async: true,
			Fields: []schema.Field{
				schema.F(schema.Required("entity_id"), entity.ID),
			},
			Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
				eid, _ := msg.Data.GetStr("entity_id")
				entityID := eid.(string)
				e := c.Entity(entityID)
				if e == nil {
					conn.SendError(msg.ID, wsapi.ErrNotFound, fmt.Sprintf("Entity %s not found", entityID))
					return nil
				}
				v, ok := e.(Vacuum)
				var hasCleanArea bool
				if ok {
					e.EntityBase().Mutate(func() {
						hasCleanArea = e.EntityBase().SupportedFeatures() != nil && v.VacuumEntity().features(v)&FeatureCleanArea != 0
					})
				}
				if !hasCleanArea {
					conn.SendError(msg.ID, wsapi.ErrNotSupported, fmt.Sprintf("Entity %s not supported", entityID))
					return nil
				}
				sp, ok := e.(SegmentProvider)
				if !ok {
					return entity.ErrNotImplemented
				}
				segs, err := sp.Segments(context.Background())
				if err != nil {
					return err
				}
				items := pyval.NewList()
				for _, s := range segs {
					items.Items = append(items.Items, segmentDict(s))
				}
				conn.SendResult(msg.ID, pyval.DictOf("segments", items))
				return nil
			},
		})
	})
}
