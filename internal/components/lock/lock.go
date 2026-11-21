// Package lock is the lock domain (homeassistant/components/lock): locks
// that can be controlled remotely, with an optional code and default code.
//
// shortcut: no intents, reproduce_state, conditions, triggers, device
// automations or significant_change.
package lock

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the lock domain.
const Domain = "lock"

// ScanInterval is the polling interval of lock platforms.
const ScanInterval = 30 * time.Second

// Attributes, service arguments and options.
const (
	AttrChangedBy         = "changed_by"
	AttrCode              = "code"
	AttrCodeFormat        = "code_format"
	ConfDefaultCode       = "default_code"
	FeatureOpen     int64 = 1
)

// States (LockState).
const (
	StateJammed    = "jammed"
	StateOpening   = "opening"
	StateLocking   = "locking"
	StateOpen      = "open"
	StateUnlocking = "unlocking"
	StateLocked    = "locked"
	StateUnlocked  = "unlocked"
)

// Services (LockService).
const (
	ServiceLock   = "lock"
	ServiceOpen   = "open"
	ServiceUnlock = "unlock"
)

// StateAttributeNames are LockEntityStateAttribute's values.
var StateAttributeNames = []string{AttrChangedBy, AttrCodeFormat}

// Lock is a lock entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock.
type Lock interface {
	entity.Entity
	// LockEntity returns the embedded Entity.
	LockEntity() *Entity
	ChangedBy() *string
	CodeFormat() *string
	IsLocked() *bool
	IsLocking() *bool
	IsUnlocking() *bool
	IsOpen() *bool
	IsOpening() *bool
	IsJammed() *bool
}

// Lock entity methods; params is the service data without the target
// fields, with the code (or the default code) when there is one. HA raises
// NotImplementedError when one is missing.
type (
	// Locker is async_lock.
	Locker interface {
		Lock(ctx context.Context, params *pyval.Dict) error
	}
	// Unlocker is async_unlock.
	Unlocker interface {
		Unlock(ctx context.Context, params *pyval.Dict) error
	}
	// Opener is async_open.
	Opener interface {
		Open(ctx context.Context, params *pyval.Dict) error
	}
)

// Entity is the base of lock entities (LockEntity). Embed it, set the Attr
// fields (or override the Lock methods) and implement the method
// interfaces. An integration that implements AddedToHass or
// RegistryEntryUpdated must call Entity's.
type Entity struct {
	entity.Base
	AttrChangedBy   *string
	AttrCodeFormat  *string
	AttrIsLocked    *bool
	AttrIsLocking   *bool
	AttrIsUnlocking *bool
	AttrIsOpen      *bool
	AttrIsOpening   *bool
	AttrIsJammed    *bool

	// defaultCode is _lock_option_default_code.
	defaultCode string
}

var _ Lock = (*Entity)(nil)

// LockEntity implements Lock.
func (e *Entity) LockEntity() *Entity { return e }

// ChangedBy implements Lock.
func (e *Entity) ChangedBy() *string { return e.AttrChangedBy }

// CodeFormat implements Lock.
func (e *Entity) CodeFormat() *string { return e.AttrCodeFormat }

// IsLocked implements Lock.
func (e *Entity) IsLocked() *bool { return e.AttrIsLocked }

// IsLocking implements Lock.
func (e *Entity) IsLocking() *bool { return e.AttrIsLocking }

// IsUnlocking implements Lock.
func (e *Entity) IsUnlocking() *bool { return e.AttrIsUnlocking }

// IsOpen implements Lock.
func (e *Entity) IsOpen() *bool { return e.AttrIsOpen }

// IsOpening implements Lock.
func (e *Entity) IsOpening() *bool { return e.AttrIsOpening }

// IsJammed implements Lock.
func (e *Entity) IsJammed() *bool { return e.AttrIsJammed }

// self returns the entity embedding e (so that its overrides are used),
// or e itself before it is added.
func (e *Entity) self() Lock {
	if l, ok := e.Self().(Lock); ok && l.LockEntity() == e {
		return l
	}
	return e
}

func isTrue(b *bool) bool { return b != nil && *b }

// SupportedFeatures is LockEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

// State is the lock state (final).
func (e *Entity) State() any {
	l := e.self()
	switch {
	case isTrue(l.IsJammed()):
		return StateJammed
	case isTrue(l.IsOpening()):
		return StateOpening
	case isTrue(l.IsLocking()):
		return StateLocking
	case isTrue(l.IsOpen()):
		return StateOpen
	case isTrue(l.IsUnlocking()):
		return StateUnlocking
	}
	locked := l.IsLocked()
	if locked == nil {
		return nil
	}
	if *locked {
		return StateLocked
	}
	return StateUnlocked
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	l := e.self()
	data := pyval.NewDict()
	if v := l.ChangedBy(); v != nil {
		_ = data.Set(AttrChangedBy, *v)
	}
	if v := l.CodeFormat(); v != nil {
		_ = data.Set(AttrCodeFormat, *v)
	}
	return data
}

// codeMatches is code_format_cmp.match(code); ok is false without a
// code format.
//
// shortcut: an invalid code_format fails as no match, where HA raises
// re.error.
func codeMatches(format *string, code string) (match, ok bool) {
	if format == nil {
		return false, false
	}
	re, err := pyre.Compile(*format, 0)
	return err == nil && re.MatchString(code), true
}

// AddedToHass is async_internal_added_to_hass: it reads the default code.
func (e *Entity) AddedToHass(context.Context) error {
	e.readEntityOptions()
	return nil
}

// RegistryEntryUpdated implements entity.RegistryEntryUpdated.
func (e *Entity) RegistryEntryUpdated() { e.readEntityOptions() }

// readEntityOptions is _async_read_entity_options: the registry's
// default code when it matches the code format.
func (e *Entity) readEntityOptions() {
	entry := e.RegistryEntry()
	if entry == nil {
		return
	}
	if entry.Options != nil {
		opts, _ := entry.Options.GetStr(Domain)
		if d, ok := opts.(*pyval.Dict); ok {
			if v, _ := d.GetStr(ConfDefaultCode); pyval.Truthy(v) {
				e.Mutate(func() {
					if m, _ := codeMatches(e.self().CodeFormat(), pyval.Str(v)); m {
						e.defaultCode = pyval.Str(v)
					}
				})
				return
			}
		}
	}
	e.Mutate(func() { e.defaultCode = "" })
}

// addDefaultCode is add_default_code: params without an empty code, with
// the default code when none is given, checked against the code format.
func addDefaultCode(l Lock, params *pyval.Dict) (*pyval.Dict, error) {
	data := params.Copy()
	var code string
	if v, ok := data.GetStr(AttrCode); ok {
		data.Delete(AttrCode)
		code = pyval.Str(v)
	}
	var format *string
	l.EntityBase().Mutate(func() {
		if code == "" {
			code = l.LockEntity().defaultCode
		}
		format = l.CodeFormat()
	})
	if m, ok := codeMatches(format, code); ok && !m {
		return nil, &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "add_default_code",
			Placeholders: map[string]string{"entity_id": l.EntityBase().EntityID(), "code_format": *format},
			Order:        []string{"entity_id", "code_format"}}
	}
	if code != "" {
		_ = data.Set(AttrCode, code)
	}
	return data, nil
}

// Setup creates the lock component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	fields := []schema.Field{schema.F(schema.Optional(AttrCode), schema.String)}
	reg := func(name string, method func(e entity.Entity) func(context.Context, *pyval.Dict) error, features ...int64) {
		c.RegisterEntityService(name, entity.Service{Fields: fields, RequiredFeatures: features,
			Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
				l, ok := e.(Lock)
				if !ok {
					return nil, entity.ErrNotImplemented
				}
				params := call.Data
				if params == nil {
					params = pyval.NewDict()
				}
				data, err := addDefaultCode(l, params)
				if err != nil {
					return nil, err
				}
				fn := method(e)
				if fn == nil {
					return nil, entity.ErrNotImplemented
				}
				return nil, fn(ctx, data)
			}})
	}
	reg(ServiceUnlock, func(e entity.Entity) func(context.Context, *pyval.Dict) error {
		if u, ok := e.(Unlocker); ok {
			return u.Unlock
		}
		return nil
	})
	reg(ServiceLock, func(e entity.Entity) func(context.Context, *pyval.Dict) error {
		if u, ok := e.(Locker); ok {
			return u.Lock
		}
		return nil
	})
	reg(ServiceOpen, func(e entity.Entity) func(context.Context, *pyval.Dict) error {
		if u, ok := e.(Opener); ok {
			return u.Open
		}
		return nil
	}, FeatureOpen)
	return c
}
