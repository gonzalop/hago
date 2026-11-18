// Package inputbutton is the input_button helper: buttons the user presses,
// kept in the input_button storage collection.
package inputbutton

import (
	"context"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "input_button"

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Optional("icon"), schema.Icon),
}

// InputButton is an input_button entity.
type InputButton struct {
	button.Entity
}

func newInputButton(config *pyval.Dict) collection.Entity {
	e := &InputButton{}
	collection.HelperAttrs(&e.Base, config)
	return e
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*InputButton) UnrecordedAttributes() []string { return []string{"editable"} }

// Press implements button.Presser: an input button does nothing itself.
func (*InputButton) Press(context.Context) error { return nil }

// UpdateConfig implements collection.Entity.
func (e *InputButton) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() { collection.HelperAttrs(&e.Base, config) })
}

// Setup sets up the component (async_setup).
func Setup(m *entity.Manager, am *auth.Manager, ws *wsapi.API) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.NewDict(schema.PreventExtra, storageFields...).Validate)
	comp, coll, err := collection.SetupHelper(m, ws, Domain, 1, hooks, storageFields, newInputButton)
	if err != nil {
		return nil, err
	}
	collection.RegisterReload(am, Domain)
	comp.RegisterEntityService(button.ServicePress, entity.Service{
		Func: func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
			return nil, button.HandlePress(ctx, e)
		},
	})
	return coll, nil
}
