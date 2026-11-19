// Package inputbutton is the input_button helper: buttons the user presses,
// kept in the input_button storage collection.
package inputbutton

import (
	"context"
	"log/slog"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the component's domain.
const Domain = "input_button"

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Optional("icon"), schema.Icon),
}

// yamlItem is the value schema of CONFIG_SCHEMA.
var yamlItem = schema.Any(schema.NewDict(schema.PreventExtra, collection.YAMLFields(storageFields)...).Validate, schema.Literal(nil))

// InputButton is an input_button entity.
type InputButton struct {
	button.Entity
	editable bool
}

func newInputButton(config *pyval.Dict, editable bool) collection.Entity {
	e := &InputButton{editable: editable}
	collection.HelperAttrs(&e.Base, config, editable)
	return e
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*InputButton) UnrecordedAttributes() []string { return []string{"editable"} }

// Press implements button.Presser: an input button does nothing itself.
func (*InputButton) Press(context.Context) error { return nil }

// UpdateConfig implements collection.Entity.
func (e *InputButton) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() { collection.HelperAttrs(&e.Base, config, e.editable) })
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
func Setup(env collection.Env) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.NewDict(schema.PreventExtra, storageFields...).Validate)
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, Create: newInputButton})
	if comp == nil {
		return nil, err
	}
	comp.RegisterEntityService(button.ServicePress, entity.Service{
		Func: func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
			return nil, button.HandlePress(ctx, e)
		},
	})
	return coll, nil
}
