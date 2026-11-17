package entity

// Self returns the entity that embeds b, as it was passed to AddEntities,
// or nil before it is added. A domain base type (whose methods are
// promoted to the integration's type) uses it to call the integration's
// overrides of the domain properties, as HA's dynamic dispatch does.
func (b *Base) Self() Entity {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.self
}

// StateError is returned by an entity's State to fail the state write, as
// HA's state property raising does: the write is logged and skipped, so
// the previous state is kept.
type StateError struct{ Err error }

func (e *StateError) Error() string { return e.Err.Error() }
