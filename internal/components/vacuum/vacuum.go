// Package vacuum is the vacuum domain (homeassistant/components/vacuum):
// robotic vacuum cleaners (StateVacuumEntity) with an activity state,
// fan speed, cleanable segments, and vacuum services.
//
// shortcut: no conditions, triggers, device triggers/conditions/actions,
// intents, llm, or reproduce_state; deprecated TURN_ON, TURN_OFF and
// STATUS features are defined as constants only.
package vacuum

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the vacuum domain.
const Domain = "vacuum"

// ScanInterval is the polling interval of vacuum platforms.
const ScanInterval = 20 * time.Second

// Activities (VacuumActivity).
const (
	ActivityCleaning  = "cleaning"
	ActivityDocked    = "docked"
	ActivityIdle      = "idle"
	ActivityPaused    = "paused"
	ActivityReturning = "returning"
	ActivityError     = "error"
)

// Features (VacuumEntityFeature).
const (
	FeatureTurnOn      int64 = 1 // Deprecated
	FeatureTurnOff     int64 = 2 // Deprecated
	FeaturePause       int64 = 4
	FeatureStop        int64 = 8
	FeatureReturnHome  int64 = 16
	FeatureFanSpeed    int64 = 32
	FeatureStatus      int64 = 128 // Deprecated
	FeatureSendCommand int64 = 256
	FeatureLocate      int64 = 512
	FeatureCleanSpot   int64 = 1024
	FeatureMap         int64 = 2048
	FeatureState       int64 = 4096
	FeatureStart       int64 = 8192
	FeatureCleanArea   int64 = 16384
)

// Capability and state attributes (VacuumEntityCapabilityAttribute, VacuumEntityStateAttribute).
const (
	AttrFanSpeedList = "fan_speed_list"
	AttrFanSpeed     = "fan_speed"
)

// Services (VacuumService) and their arguments (VacuumServiceArgument).
const (
	ServiceCleanArea    = "clean_area"
	ServiceCleanSpot    = "clean_spot"
	ServiceLocate       = "locate"
	ServicePause        = "pause"
	ServiceReturnToBase = "return_to_base"
	ServiceSendCommand  = "send_command"
	ServiceSetFanSpeed  = "set_fan_speed"
	ServiceStart        = "start"
	ServiceStop         = "stop"

	AttrCleaningAreaID = "cleaning_area_id"
	AttrCommand        = "command"
	AttrParams         = "params"
)

const issueSegmentsChanged = "segments_changed"

var unrecorded = []string{AttrFanSpeedList}

// Segment is a cleanable segment reported by a vacuum.
type Segment struct {
	ID    string
	Name  string
	Group *string
}

func segmentDict(s Segment) *pyval.Dict {
	var grp any
	if s.Group != nil {
		grp = *s.Group
	}
	return pyval.DictOf("id", s.ID, "name", s.Name, "group", grp)
}

// Vacuum is a state vacuum entity (StateVacuumEntity): Entity's
// properties, which an integration overrides by defining the method on
// its own type.
type Vacuum interface {
	entity.Entity
	VacuumEntity() *Entity
	Activity() *string
	FanSpeed() any
	FanSpeedList() []string
}

// Action interfaces implemented by vacuum integrations.
type (
	// Starter handles start (async_start).
	Starter interface {
		Start(ctx context.Context) error
	}
	// Pauser handles pause (async_pause).
	Pauser interface {
		Pause(ctx context.Context) error
	}
	// Stopper handles stop (async_stop).
	Stopper interface {
		Stop(ctx context.Context) error
	}
	// Returner handles return_to_base (async_return_to_base).
	Returner interface {
		ReturnToBase(ctx context.Context) error
	}
	// SpotCleaner handles clean_spot (async_clean_spot).
	SpotCleaner interface {
		CleanSpot(ctx context.Context) error
	}
	// Locator handles locate (async_locate).
	Locator interface {
		Locate(ctx context.Context) error
	}
	// FanSpeedSetter handles set_fan_speed (async_set_fan_speed).
	FanSpeedSetter interface {
		SetFanSpeed(ctx context.Context, fanSpeed string) error
	}
	// CommandSender handles send_command (async_send_command).
	CommandSender interface {
		SendCommand(ctx context.Context, command string, params any) error
	}
	// SegmentProvider reports cleanable segments (async_get_segments).
	SegmentProvider interface {
		Segments(ctx context.Context) ([]Segment, error)
	}
	// SegmentCleaner cleans specific segments (async_clean_segments).
	SegmentCleaner interface {
		CleanSegments(ctx context.Context, segmentIDs []string) error
	}
)

// Entity is the base of state vacuum entities (StateVacuumEntity). Embed
// it, set AttrActivity / AttrFanSpeed / AttrFanSpeedList (or override
// Vacuum's methods), and implement the action interfaces of the
// supported features.
type Entity struct {
	entity.Base
	AttrActivity     *string
	AttrFanSpeed     any
	AttrFanSpeedList []string

	segMu                   sync.Mutex
	segmentsChangedLastSeen *pyval.List
}

var _ Vacuum = (*Entity)(nil)

// VacuumEntity implements Vacuum.
func (e *Entity) VacuumEntity() *Entity { return e }

// Activity implements Vacuum.
func (e *Entity) Activity() *string { return e.AttrActivity }

// FanSpeed implements Vacuum.
func (e *Entity) FanSpeed() any { return e.AttrFanSpeed }

// FanSpeedList implements Vacuum.
func (e *Entity) FanSpeedList() []string { return e.AttrFanSpeedList }

// SupportedFeatures is VacuumEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func (e *Entity) self() Vacuum {
	if v, ok := e.Self().(Vacuum); ok && v.VacuumEntity() == e {
		return v
	}
	return e
}

func (e *Entity) features(v Vacuum) int64 {
	if sf := v.SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

func optList(items []string) any {
	if items == nil {
		return nil
	}
	l := pyval.NewList()
	for _, s := range items {
		l.Items = append(l.Items, s)
	}
	return l
}

func fanSpeedVal(v any) any {
	if p, ok := v.(*string); ok {
		if p == nil {
			return nil
		}
		return *p
	}
	return v
}

// CapabilityAttributes implements entity.Entity.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	v := e.self()
	if e.features(v)&FeatureFanSpeed == 0 {
		return nil
	}
	return pyval.DictOf(AttrFanSpeedList, optList(v.FanSpeedList()))
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	v := e.self()
	if e.features(v)&FeatureFanSpeed == 0 {
		return pyval.NewDict()
	}
	return pyval.DictOf(AttrFanSpeed, fanSpeedVal(v.FanSpeed()))
}

// State is the current vacuum activity.
func (e *Entity) State() any {
	if a := e.self().Activity(); a != nil {
		return *a
	}
	return nil
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

func vacuumOptions(entry *registry.EntityEntry) *pyval.Dict {
	if entry == nil || entry.Options == nil {
		return nil
	}
	o, _ := entry.Options.GetStr(Domain)
	d, _ := o.(*pyval.Dict)
	return d
}

// LastSeenSegments returns the last_seen_segments stored in registry
// options, or nil if no mapping has been saved yet.
func (e *Entity) LastSeenSegments() ([]Segment, error) {
	entry := e.RegistryEntry()
	if entry == nil {
		return nil, fmt.Errorf("Cannot access last_seen_segments, registry entry is not set for %s", e.EntityID())
	}
	opts := vacuumOptions(entry)
	if opts == nil {
		return nil, nil
	}
	raw, ok := opts.GetStr("last_seen_segments")
	if !ok || raw == nil {
		return nil, nil
	}
	l, ok := raw.(*pyval.List)
	if !ok {
		return nil, nil
	}
	out := make([]Segment, 0, len(l.Items))
	for _, it := range l.Items {
		d, ok := it.(*pyval.Dict)
		if !ok {
			continue
		}
		id, _ := d.GetStr("id")
		name, _ := d.GetStr("name")
		var grp *string
		if g, ok := d.GetStr("group"); ok && g != nil {
			s := pyval.Str(g)
			grp = &s
		}
		out = append(out, Segment{ID: pyval.Str(id), Name: pyval.Str(name), Group: grp})
	}
	return out, nil
}

// CreateSegmentsIssue creates a repair issue when vacuum segments have changed.
func (e *Entity) CreateSegmentsIssue() error {
	entry := e.RegistryEntry()
	if entry == nil {
		return fmt.Errorf("Cannot create segments issue, registry entry is not set for %s", e.EntityID())
	}
	p := e.Platform()
	if p == nil {
		return nil
	}
	ir := p.Manager().Registries().Issues
	entityID := e.EntityID()
	issueID := issueSegmentsChanged + "_" + entry.ID
	_, _ = ir.GetOrCreate(Domain, issueID, registry.IssueCreate{
		Data:                    pyval.DictOf("entry_id", entry.ID, "entity_id", entityID),
		IsFixable:               false,
		Severity:                registry.SeverityWarning,
		TranslationKey:          issueSegmentsChanged,
		TranslationPlaceholders: pyval.DictOf("entity_id", entityID),
	})
	var lastSeen *pyval.List
	if opts := vacuumOptions(entry); opts != nil {
		if l, ok := opts.GetStr("last_seen_segments"); ok {
			lastSeen, _ = l.(*pyval.List)
		}
	}
	e.segMu.Lock()
	e.segmentsChangedLastSeen = lastSeen
	e.segMu.Unlock()
	return nil
}

// RegistryEntryUpdated implements entity.RegistryEntryUpdated: clears the
// segments_changed repair issue once CLEAN_AREA is removed or segments match.
func (e *Entity) RegistryEntryUpdated() {
	entry := e.RegistryEntry()
	if entry == nil {
		return
	}
	var sf int64
	e.Mutate(func() { sf = e.features(e.self()) })

	var lastRaw any
	if opts := vacuumOptions(entry); opts != nil {
		lastRaw, _ = opts.GetStr("last_seen_segments")
	}

	e.segMu.Lock()
	prev := e.segmentsChangedLastSeen
	clearIssue := prev != nil && (sf&FeatureCleanArea == 0 || !pyval.Equal(lastRaw, prev))
	if clearIssue {
		e.segmentsChangedLastSeen = nil
	}
	e.segMu.Unlock()

	if clearIssue {
		if p := e.Platform(); p != nil {
			p.Manager().Registries().Issues.Delete(Domain, issueSegmentsChanged+"_"+entry.ID)
		}
	}
}

func callNoArg[T any](fn func(context.Context, T) error) entity.ServiceFunc {
	return func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
		if t, ok := e.(T); ok {
			return nil, fn(ctx, t)
		}
		return nil, entity.ErrNotImplemented
	}
}

func setFanSpeed(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
	if s, ok := e.(FanSpeedSetter); ok {
		v, _ := call.Data.GetStr(AttrFanSpeed)
		return nil, s.SetFanSpeed(ctx, pyval.Str(v))
	}
	return nil, entity.ErrNotImplemented
}

func sendCommand(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
	if s, ok := e.(CommandSender); ok {
		cmd, _ := call.Data.GetStr(AttrCommand)
		params, _ := call.Data.GetStr(AttrParams)
		return nil, s.SendCommand(ctx, pyval.Str(cmd), params)
	}
	return nil, entity.ErrNotImplemented
}

func cleanArea(ctx context.Context, entities []entity.Entity, call *core.ServiceCall) (*pyval.Dict, error) {
	rawAreas, _ := call.Data.GetStr(AttrCleaningAreaID)
	areaList, _ := rawAreas.(*pyval.List)
	cleaningAreaIDs := make([]string, 0, len(areaList.Items))
	for _, a := range areaList.Items {
		cleaningAreaIDs = append(cleaningAreaIDs, pyval.Str(a))
	}

	type targetCall struct {
		e    entity.Entity
		segs []string
	}
	var calls []targetCall
	handledAreas := map[string]bool{}

	for _, e := range entities {
		entityID := e.EntityBase().EntityID()
		entry := e.EntityBase().RegistryEntry()
		if entry == nil {
			return nil, fmt.Errorf("Cannot perform area clean, registry entry is not set for %s", entityID)
		}
		var areaMapping *pyval.Dict
		if opts := vacuumOptions(entry); opts != nil {
			if am, ok := opts.GetStr("area_mapping"); ok {
				areaMapping, _ = am.(*pyval.Dict)
			}
		}
		if areaMapping == nil {
			return nil, &core.ServiceValidationError{
				TranslationDomain: Domain,
				TranslationKey:    "area_mapping_not_configured",
				Placeholders:      map[string]string{"entity_id": entityID},
				Order:             []string{"entity_id"},
			}
		}

		seen := map[string]bool{}
		var segIDs []string
		for _, areaID := range cleaningAreaIDs {
			segsVal, ok := areaMapping.GetStr(areaID)
			if !ok {
				continue
			}
			handledAreas[areaID] = true
			if segList, ok := segsVal.(*pyval.List); ok {
				for _, s := range segList.Items {
					sid := pyval.Str(s)
					if !seen[sid] {
						seen[sid] = true
						segIDs = append(segIDs, sid)
					}
				}
			}
		}
		if len(segIDs) == 0 {
			continue
		}
		calls = append(calls, targetCall{e, segIDs})
	}

	if len(calls) > 0 {
		errs := make([]error, len(calls))
		run := func(tc targetCall) error {
			tc.e.EntityBase().SetContext(call.Context)
			if sc, ok := tc.e.(SegmentCleaner); ok {
				return sc.CleanSegments(ctx, tc.segs)
			}
			return entity.ErrNotImplemented
		}
		if len(calls) == 1 {
			errs[0] = run(calls[0])
		} else {
			var wg sync.WaitGroup
			for i, tc := range calls {
				wg.Go(func() { errs[i] = run(tc) })
			}
			wg.Wait()
		}
		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
	}

	unhandledSet := map[string]bool{}
	for _, areaID := range cleaningAreaIDs {
		if !handledAreas[areaID] {
			unhandledSet[areaID] = true
		}
	}
	if len(unhandledSet) > 0 {
		unhandled := slices.Collect(maps.Keys(unhandledSet))
		sort.Strings(unhandled)
		return nil, &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "areas_not_mapped",
			Placeholders:      map[string]string{"areas": strings.Join(unhandled, ", ")},
			Order:             []string{"areas"},
		}
	}
	return nil, nil
}

// Setup registers the vacuum component and its entity services.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	f, req, opt := schema.F, schema.Required, schema.Optional
	reg := func(name string, feature int64, fn entity.ServiceFunc, fields ...schema.Field) {
		c.RegisterEntityService(name, entity.Service{
			RequiredFeatures: []int64{feature},
			Fields:           fields,
			Func:             fn,
		})
	}
	reg(ServiceStart, FeatureStart, callNoArg(func(ctx context.Context, s Starter) error { return s.Start(ctx) }))
	reg(ServicePause, FeaturePause, callNoArg(func(ctx context.Context, p Pauser) error { return p.Pause(ctx) }))
	reg(ServiceReturnToBase, FeatureReturnHome, callNoArg(func(ctx context.Context, r Returner) error { return r.ReturnToBase(ctx) }))
	reg(ServiceCleanSpot, FeatureCleanSpot, callNoArg(func(ctx context.Context, s SpotCleaner) error { return s.CleanSpot(ctx) }))
	c.RegisterEntityService(ServiceCleanArea, entity.Service{
		RequiredFeatures: []int64{FeatureCleanArea},
		Fields: []schema.Field{
			f(req(AttrCleaningAreaID), schema.All(schema.EnsureList, schema.ListOf(schema.String))),
		},
		Batched: cleanArea,
	})
	reg(ServiceLocate, FeatureLocate, callNoArg(func(ctx context.Context, l Locator) error { return l.Locate(ctx) }))
	reg(ServiceStop, FeatureStop, callNoArg(func(ctx context.Context, s Stopper) error { return s.Stop(ctx) }))
	reg(ServiceSetFanSpeed, FeatureFanSpeed, setFanSpeed, f(req(AttrFanSpeed), schema.String))
	reg(ServiceSendCommand, FeatureSendCommand, sendCommand,
		f(req(AttrCommand), schema.String),
		f(opt(AttrParams), schema.Any(schema.Mapping, schema.EnsureList)))
	return c
}
