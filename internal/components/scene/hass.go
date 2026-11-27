package scene

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/reproducestate"
	"github.com/gonzalop/hago/internal/schema"
)

// HassDomain is the homeassistant scene platform name.
const HassDomain = "homeassistant"

// EventSceneReloaded is EVENT_SCENE_RELOADED.
const EventSceneReloaded = "scene_reloaded"

// Service names beyond turn_on.
const (
	ServiceReload = "reload"
	ServiceApply  = "apply"
	ServiceCreate = "create"
	ServiceDelete = "delete"
)

// HassDomainValidator is scene._hass_domain_validator: an entry without
// a platform key is wrapped as a homeassistant scene entry.
func HassDomainValidator(v any) any {
	if d, ok := v.(*pyval.Dict); ok {
		if _, ok := d.GetStr("platform"); ok {
			return d
		}
	}
	return pyval.DictOf("platform", HassDomain, "states", v)
}

// StatesSchema is homeassistant/scene.py's STATES_SCHEMA.
var StatesSchema = schema.All(schema.Mapping, convertStates)

func convertStates(v any) (any, error) {
	d := v.(*pyval.Dict)
	out := pyval.NewDict()
	for i := range d.Len() {
		k, info := d.At(i)
		ek, err := entity.IDValidator(k)
		if err != nil {
			return nil, err
		}
		entityID := ek.(string)
		var rawState any
		attrs := pyval.NewDict()
		if infoDict, ok := info.(*pyval.Dict); ok {
			for j := range infoDict.Len() {
				ak, av := infoDict.At(j)
				if ak == "state" {
					rawState = av
					continue
				}
				_ = attrs.Set(ak, av)
			}
		} else {
			rawState = info
		}
		var stateStr string
		switch s := rawState.(type) {
		case bool:
			if s {
				stateStr = "on"
			} else {
				stateStr = "off"
			}
		case string:
			stateStr = s
		default:
			return nil, schema.Errorf("State for " + entityID + " should be a string")
		}
		st, err := core.NewState(entityID, stateStr, attrs, time.Time{}, time.Time{}, time.Time{}, nil, time.Time{})
		if err != nil {
			return nil, err
		}
		_ = out.Set(entityID, st)
	}
	return out, nil
}

var sceneEntrySchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("id"), schema.String),
	schema.F(schema.Required("name"), schema.String),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Required("entities"), StatesSchema),
	schema.F(schema.Optional("metadata"), schema.Mapping),
)

var hassPlatformSchema = schema.NewDict(schema.AllowExtra,
	schema.F(schema.Required("platform"), schema.Literal(HassDomain)),
	schema.F(schema.Required("states"), schema.All(schema.EnsureList, schema.ListOf(sceneEntrySchema.Validate))),
)

// ValidatePlatform validates a homeassistant scene platform entry.
func ValidatePlatform(v any) (any, error) { return hassPlatformSchema.Validate(v) }

// ValidateEntry validates a raw scene entry (with HassDomainValidator).
func ValidateEntry(v any) error {
	wrapped := HassDomainValidator(v)
	base, err := schema.PlatformSchemaBase.Validate(wrapped)
	if err != nil {
		return err
	}
	p, _ := base.(*pyval.Dict).GetStr("platform")
	if p == HassDomain {
		_, err = ValidatePlatform(base)
		return err
	}
	return nil
}

var (
	transitionField = schema.F(schema.Optional(AttrTransition),
		schema.All(schema.CoerceFloat, schema.Clamp(int64(0), int64(6553))))

	applySchema = schema.NewDict(schema.PreventExtra,
		transitionField,
		schema.F(schema.Required("entities"), StatesSchema),
	)

	createSchema = schema.All(
		schema.Mapping,
		schema.AtLeastOneKey("entities", "snapshot_entities"),
		ensureNoIntersection,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("scene_id"), schema.Slug),
			schema.F(schema.Default("entities", pyval.NewDict()), StatesSchema),
			schema.F(schema.Default("snapshot_entities", pyval.NewList()), entity.EntityIDs),
		).Validate,
	)
)

func ensureNoIntersection(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return v, nil
	}
	entsRaw, hasEnts := d.GetStr("entities")
	snapRaw, hasSnap := d.GetStr("snapshot_entities")
	if !hasEnts || !hasSnap {
		return v, nil
	}
	ents, okE := entsRaw.(*pyval.Dict)
	snap, okS := snapRaw.(*pyval.List)
	if !okE || !okS {
		return v, nil
	}
	for i := range ents.Len() {
		k, _ := ents.At(i)
		if slices.Contains(snap.Items, k) {
			return nil, schema.Errorf("entities and snapshot_entities must not overlap")
		}
	}
	return v, nil
}

// IntegrationOptions configure SetupIntegration.
type IntegrationOptions struct {
	Entities         *entity.Manager
	Auth             *auth.Manager // nil disables admin enforcement in tests
	Load             func() (*config.Config, error)
	NotifySetupError func(component, link string)
}

// Integration is the set-up scene integration and its homeassistant
// scene platform (homeassistant/components/homeassistant/scene.py).
type Integration struct {
	m                *entity.Manager
	comp             *entity.Component
	platform         *entity.Platform
	auth             *auth.Manager
	load             func() (*config.Config, error)
	notifySetupError func(component, link string)
	reloadMu         sync.Mutex
}

var shared sync.Map // *core.Hass -> *Integration

// Get returns the set-up scene Integration for h, or nil.
func Get(h *core.Hass) *Integration {
	if v, ok := shared.Load(h); ok {
		return v.(*Integration)
	}
	return nil
}

// SetupIntegration sets up the scene component and ensures the
// homeassistant scene platform and its reload/apply/create/delete
// services are loaded.
func SetupIntegration(o IntegrationOptions) *Integration {
	h := o.Entities.Hass()
	if existing := Get(h); existing != nil {
		return existing
	}
	comp := o.Entities.Component(Domain)
	if comp == nil {
		comp = Setup(o.Entities)
	}
	plat := comp.YAMLPlatform(HassDomain, 0, nil, nil)
	in := &Integration{
		m:                o.Entities,
		comp:             comp,
		platform:         plat,
		auth:             o.Auth,
		load:             o.Load,
		notifySetupError: o.NotifySetupError,
	}
	if prev, loaded := shared.LoadOrStore(h, in); loaded {
		return prev.(*Integration)
	}
	in.registerServices()
	return in
}

// AddConfig processes one validated homeassistant scene platform
// entry (with "states": list of validated scene configs).
func (in *Integration) AddConfig(ctx context.Context, cfg *pyval.Dict) error {
	statesRaw, _ := cfg.GetStr("states")
	statesList, _ := statesRaw.(*pyval.List)
	if statesList == nil || len(statesList.Items) == 0 {
		return nil
	}
	h := in.m.Hass()
	entities := make([]entity.Entity, 0, len(statesList.Items))
	for _, item := range statesList.Items {
		sc := item.(*pyval.Dict)
		var id *string
		if v, ok := sc.GetStr("id"); ok {
			if s, ok := v.(string); ok {
				id = &s
			}
		}
		nameV, _ := sc.GetStr("name")
		name, _ := nameV.(string)
		var icon *string
		if v, ok := sc.GetStr("icon"); ok {
			if s, ok := v.(string); ok {
				icon = &s
			}
		}
		entDictRaw, _ := sc.GetStr("entities")
		states := statesFromDict(entDictRaw.(*pyval.Dict))
		entities = append(entities, newHassScene(h, id, name, icon, states, false))
	}
	return in.platform.AddEntities(ctx, entities, false, nil)
}

func statesFromDict(d *pyval.Dict) []*core.State {
	out := make([]*core.State, 0, d.Len())
	for i := range d.Len() {
		_, v := d.At(i)
		out = append(out, v.(*core.State))
	}
	return out
}

func (in *Integration) registerServices() {
	h := in.m.Hass()
	reloadHandler := func(call *core.ServiceCall) error {
		return in.reload(context.Background(), call.Context)
	}
	if in.auth != nil {
		in.auth.RegisterAdminService(Domain, ServiceReload, nil, reloadHandler)
	} else {
		noData := schema.NewDict(schema.PreventExtra)
		h.Services.Register(Domain, ServiceReload, &core.Service{
			Schema: func(d *pyval.Dict) (*pyval.Dict, error) {
				if d == nil {
					d = pyval.NewDict()
				}
				v, err := noData.Validate(d)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				return nil, reloadHandler(call)
			},
		})
	}

	h.Services.Register(Domain, ServiceApply, &core.Service{
		Schema: dictSchema(applySchema.Validate),
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			return nil, in.apply(ctx, call)
		},
	})
	h.Services.Register(Domain, ServiceCreate, &core.Service{
		Schema: dictSchema(createSchema),
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			return nil, in.create(ctx, call)
		},
	})
	h.Services.Register(Domain, ServiceDelete, &core.Service{
		Schema: entity.ServiceSchema(nil, 0),
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			return nil, in.delete(ctx, call)
		},
	})
}

func dictSchema(fn schema.Validator) core.ServiceSchema {
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		v, err := fn(d)
		if err != nil {
			return nil, err
		}
		return v.(*pyval.Dict), nil
	}
}

func (in *Integration) reload(ctx context.Context, callCtx *core.Context) error {
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	if in.load == nil {
		return nil
	}
	h := in.m.Hass()
	cfg, err := in.load()
	if err != nil {
		return &core.TranslatedError{Tr: core.Translation{
			Domain:       HassDomain,
			Key:          "scene_config_reload_failed",
			Placeholders: map[string]string{"error": err.Error()},
		}}
	}
	docs := metadata.Documentation(Domain)
	var validConfigs []*pyval.Dict
	for _, it := range cfg.PerPlatform(Domain) {
		wrapped := HassDomainValidator(it.Config)
		v, err := schema.PlatformSchemaBase.Validate(wrapped)
		if err != nil {
			h.Log.Error(cfg.SchemaErrorAt(err, it.Path, Domain, docs))
			if in.notifySetupError != nil {
				in.notifySetupError(Domain, docs)
			}
			continue
		}
		vd := v.(*pyval.Dict)
		p, _ := vd.GetStr("platform")
		plat, _ := p.(string)
		if !metadata.Integration(plat) {
			h.Log.Error("Platform error: " + Domain + " - Integration '" + plat + "' not found.")
			continue
		}
		if plat != HassDomain {
			continue
		}
		pv, err := ValidatePlatform(vd)
		if err != nil {
			h.Log.Error(cfg.SchemaErrorAt(err, it.Path, Domain, docs))
			if in.notifySetupError != nil {
				in.notifySetupError(Domain, docs)
			}
			continue
		}
		validConfigs = append(validConfigs, pv.(*pyval.Dict))
	}

	in.platform.Reset(ctx)
	for _, pc := range validConfigs {
		if err := in.AddConfig(ctx, pc); err != nil {
			return err
		}
	}
	_ = h.Bus.Fire(EventSceneReloaded, nil, core.OriginLocal, callCtx)
	return nil
}

func (in *Integration) apply(ctx context.Context, call *core.ServiceCall) error {
	var opts *pyval.Dict
	if tr, ok := call.Data.GetStr(AttrTransition); ok {
		opts = pyval.DictOf(AttrTransition, tr)
	}
	entsRaw, _ := call.Data.GetStr("entities")
	states := statesFromDict(entsRaw.(*pyval.Dict))
	return reproducestate.Reproduce(ctx, in.m.Hass(), call.Context, states, opts)
}

func (in *Integration) create(ctx context.Context, call *core.ServiceCall) error {
	h := in.m.Hass()
	entsRaw, _ := call.Data.GetStr("entities")
	ents := entsRaw.(*pyval.Dict)
	byID := map[string]*core.State{}
	var order []string
	for i := range ents.Len() {
		k, v := ents.At(i)
		id := k.(string)
		byID[id] = v.(*core.State)
		order = append(order, id)
	}
	snapRaw, _ := call.Data.GetStr("snapshot_entities")
	for _, it := range snapRaw.(*pyval.List).Items {
		id := it.(string)
		st := h.States.Get(id)
		if st == nil {
			h.Log.Warn("Entity " + id + " does not exist and therefore cannot be snapshotted")
			continue
		}
		if _, exists := byID[id]; !exists {
			order = append(order, id)
		}
		byID[id] = st
	}
	if len(order) == 0 {
		h.Log.Warn("Empty scenes are not allowed")
		return nil
	}
	states := make([]*core.State, 0, len(order))
	for _, id := range order {
		states = append(states, byID[id])
	}
	sceneIDRaw, _ := call.Data.GetStr("scene_id")
	sceneID := sceneIDRaw.(string)
	entityID := Domain + "." + sceneID
	if old := in.platform.Entity(entityID); old != nil {
		sc, ok := old.(*HassScene)
		if !ok || !sc.fromService {
			h.Log.Warn("The scene " + entityID + " already exists")
			return nil
		}
		in.platform.RemoveEntity(ctx, entityID)
	}
	return in.platform.AddEntities(ctx, []entity.Entity{newHassScene(h, nil, sceneID, nil, states, true)}, false, nil)
}

func (in *Integration) delete(ctx context.Context, call *core.ServiceCall) error {
	ids := maps.Keys(in.m.ExtractEntityIDs(call.Data, true))
	sorted := slices.Sorted(ids)
	for _, id := range sorted {
		ent := in.platform.Entity(id)
		if ent == nil {
			return &core.ServiceValidationError{
				TranslationDomain: Domain,
				TranslationKey:    "entity_not_scene",
				Placeholders:      map[string]string{"entity_id": id},
			}
		}
		sc, ok := ent.(*HassScene)
		if !ok || !sc.fromService {
			return &core.ServiceValidationError{
				TranslationDomain: Domain,
				TranslationKey:    "entity_not_dynamically_created",
				Placeholders:      map[string]string{"entity_id": id},
			}
		}
		in.platform.RemoveEntity(ctx, id)
	}
	return nil
}

// HassScene is HomeAssistantScene.
type HassScene struct {
	Entity
	hass        *core.Hass
	id          *string
	name        string
	icon        *string
	states      []*core.State
	fromService bool
}

func newHassScene(h *core.Hass, id *string, name string, icon *string, states []*core.State, fromService bool) *HassScene {
	s := &HassScene{
		hass:        h,
		id:          id,
		name:        name,
		icon:        icon,
		states:      states,
		fromService: fromService,
	}
	s.Attr.Name = entity.Set(&s.name)
	if icon != nil {
		s.Attr.Icon = entity.Set(icon)
	}
	if id != nil {
		s.Attr.UniqueID = id
	}
	return s
}

// ExtraStateAttributes implements entity.Entity.
func (s *HassScene) ExtraStateAttributes() *pyval.Dict {
	ids := make([]any, len(s.states))
	for i, st := range s.states {
		ids[i] = st.EntityID
	}
	d := pyval.DictOf("entity_id", pyval.NewList(ids...))
	if s.id != nil {
		_ = d.Set("id", *s.id)
	}
	return d
}

// Activate implements Activator.
func (s *HassScene) Activate(ctx context.Context, params *pyval.Dict) error {
	return reproducestate.Reproduce(ctx, s.hass, s.Context(), s.states, params)
}

// WithEntity returns scene entity IDs that include entityID (scenes_with_entity).
func (in *Integration) WithEntity(entityID string) []string {
	if in == nil || in.platform == nil {
		return nil
	}
	var out []string
	for _, e := range in.platform.Entities() {
		sc, ok := e.(*HassScene)
		if !ok {
			continue
		}
		for _, st := range sc.states {
			if st.EntityID == entityID {
				out = append(out, sc.EntityID())
				break
			}
		}
	}
	return out
}

// EntitiesIn returns the entity IDs configured in sceneEntityID (entities_in_scene).
func (in *Integration) EntitiesIn(sceneEntityID string) []string {
	if in == nil || in.platform == nil {
		return nil
	}
	for _, e := range in.platform.Entities() {
		sc, ok := e.(*HassScene)
		if !ok || sc.EntityID() != sceneEntityID {
			continue
		}
		out := make([]string, len(sc.states))
		for i, st := range sc.states {
			out[i] = st.EntityID
		}
		return out
	}
	return nil
}
