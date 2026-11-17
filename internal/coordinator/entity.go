package coordinator

import (
	"context"

	"github.com/gonzalop/hago/internal/entity"
)

// UpdateHandler is implemented by coordinator entities that handle data
// updates themselves (_handle_coordinator_update). The default writes the
// state; an override typically sets attributes inside entity.Apply.
type UpdateHandler interface {
	HandleCoordinatorUpdate()
}

// Entity binds an entity to a coordinator (CoordinatorEntity). Embed it
// next to the entity's base and call Init in the constructor:
//
//	type mySensor struct {
//		entity.Base
//		coordinator.Entity[myData]
//	}
//
// The entity is not polled, its availability follows the coordinator's
// last update and it writes its state after every coordinator update. Its
// availability is kept in Attr.Available, so an Available override can
// combine it (e.Base.Available() && ...). An entity defining its own
// AddedToHass must call Entity.AddedToHass from it.
type Entity[T any] struct {
	Coordinator *Coordinator[T]
	// Context is passed to the coordinator with the listener (see
	// Coordinator.Contexts).
	Context any

	self entity.Entity
}

// Init binds self, the outer entity, to the coordinator.
func (c *Entity[T]) Init(self entity.Entity, coord *Coordinator[T], context any) {
	c.self, c.Coordinator, c.Context = self, coord, context
	self.EntityBase().Mutate(func() { self.EntityBase().Attr.ShouldPoll = entity.Set(false) })
}

// syncAvailable copies the coordinator's state into the availability.
func (c *Entity[T]) syncAvailable() {
	ok := c.Coordinator.LastUpdateSuccess()
	c.self.EntityBase().Mutate(func() { c.self.EntityBase().Attr.Available = entity.Set(ok) })
}

// AddedToHass starts listening to the coordinator.
func (c *Entity[T]) AddedToHass(context.Context) error {
	c.syncAvailable()
	remove := c.Coordinator.AddListener(func() {
		c.syncAvailable()
		if h, ok := c.self.(UpdateHandler); ok {
			h.HandleCoordinatorUpdate()
			return
		}
		entity.WriteState(c.self)
	}, c.Context)
	c.self.EntityBase().OnRemove(remove)
	return nil
}

// HandleCoordinatorUpdate writes the state (the default handler; call it
// from an override after updating attributes).
func (c *Entity[T]) HandleCoordinatorUpdate() { entity.WriteState(c.self) }

// Update requests a coordinator refresh unless the entity is disabled
// (used by update_entity and update-before-add).
func (c *Entity[T]) Update(ctx context.Context) error {
	if !c.self.EntityBase().Enabled() {
		return nil
	}
	return c.Coordinator.RequestRefresh(ctx)
}
