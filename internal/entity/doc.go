// Package entity is the entity model: helpers/entity.py,
// helpers/entity_platform.py and helpers/entity_component.py.
//
// An integration's entity is a Go type that embeds Base and implements the
// Entity interface. Base supplies HA's default for every property from its
// Attr fields (HA's _attr_*) and its Description (HA's entity_description);
// a type overrides a property by defining the method. State writing always
// goes through the Entity interface value, so overrides are honoured.
//
// Concurrency: an entity's attributes (Attr and the fields its overriding
// methods read) are guarded by the entity's attribute lock. Change them
// inside Mutate or Apply (Apply also writes the state); the property
// methods run under that lock while the state is calculated, so they must
// only read fields and must not call Mutate, Apply or WriteState.
// Lifecycle hooks (AddedToHass, WillRemoveFromHass, ...) run without any
// entity lock held; those triggered by registry events run on the bus
// dispatcher and must not block.
//
// Writes are serialised per entity: a write requested while another is in
// progress (from another goroutine, or re-entrantly from a listener of the
// state change it fires) is folded into one more write after the current
// one, so the last state written always reflects the latest attributes.
package entity
