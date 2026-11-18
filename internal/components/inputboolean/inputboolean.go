// Package inputboolean is the input_boolean helper: booleans the user
// controls, kept in the input_boolean storage collection.
package inputboolean

import (
	"context"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "input_boolean"

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Optional("initial"), schema.Boolean),
	schema.F(schema.Optional("icon"), schema.Icon),
}

// InputBoolean is an input_boolean entity.
type InputBoolean struct {
	entity.Toggle
	entity.Restore
	config *pyval.Dict // guarded by the attribute lock
}

func newInputBoolean(config *pyval.Dict) collection.Entity {
	e := &InputBoolean{}
	initial, _ := config.GetStr("initial")
	on, _ := initial.(bool)
	e.AttrIsOn = &on
	e.applyConfig(config)
	return e
}

func (e *InputBoolean) applyConfig(config *pyval.Dict) {
	e.config = config
	collection.HelperAttrs(&e.Base, config)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*InputBoolean) UnrecordedAttributes() []string { return []string{"editable"} }

// AddedToHass restores the last state unless the config sets an initial
// value.
func (e *InputBoolean) AddedToHass(context.Context) error {
	var initial any
	e.Mutate(func() { initial, _ = e.config.GetStr("initial") })
	if initial != nil {
		return nil
	}
	st := e.LastState()
	on := st != nil && st.State == entity.StateOn
	e.Mutate(func() { e.AttrIsOn = &on })
	return nil
}

func (e *InputBoolean) set(on bool) { entity.Apply(e, func() { e.AttrIsOn = &on }) }

// TurnOn implements entity.TurnOner.
func (e *InputBoolean) TurnOn(context.Context, *pyval.Dict) error {
	e.set(true)
	return nil
}

// TurnOff implements entity.TurnOffer.
func (e *InputBoolean) TurnOff(context.Context, *pyval.Dict) error {
	e.set(false)
	return nil
}

// UpdateConfig implements collection.Entity.
func (e *InputBoolean) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() { e.applyConfig(config) })
}

// Setup sets up the component (async_setup).
func Setup(m *entity.Manager, am *auth.Manager, ws *wsapi.API) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.NewDict(schema.PreventExtra, storageFields...).Validate)
	comp, coll, err := collection.SetupHelper(m, ws, Domain, 1, hooks, storageFields, newInputBoolean)
	if err != nil {
		return nil, err
	}
	collection.RegisterReload(am, Domain)
	entity.ToggleServices(comp)
	return coll, nil
}
