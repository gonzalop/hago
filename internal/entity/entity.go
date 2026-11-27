package entity

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// State attribute names written by the entity model.
const (
	AttrAssumedState      = "assumed_state"
	AttrAttribution       = "attribution"
	AttrDeviceClass       = "device_class"
	AttrEntityPicture     = "entity_picture"
	AttrFriendlyName      = "friendly_name"
	AttrIcon              = "icon"
	AttrRestored          = "restored"
	AttrSupportedFeatures = "supported_features"
	AttrUnitOfMeasurement = "unit_of_measurement"
)

// State values.
const (
	StateOn          = "on"
	StateOff         = "off"
	StateUnknown     = core.StateUnknown
	StateUnavailable = "unavailable"
)

const (
	// ContextRecentTime is how long a context set with SetContext applies
	// to state writes (CONTEXT_RECENT_TIME_SECONDS).
	ContextRecentTime = 5 * time.Second
	// CapabilitiesUpdateLimit is how many capability changes per hour are
	// allowed before a warning (CAPABILITIES_UPDATE_LIMIT).
	CapabilitiesUpdateLimit = 100
	// SlowUpdateWarning is when a slow update is logged (SLOW_UPDATE_WARNING).
	SlowUpdateWarning = 10 * time.Second
	// floatPrecision is FLOAT_PRECISION: significant digits of float states.
	floatPrecision = 15
)

// Opt is an optional value: unset, or set (possibly to nil for pointer
// types, which is Python's None). It is HA's hasattr / UNDEFINED.
type Opt[T any] = registry.Opt[T]

// Set returns a set Opt.
func Set[T any](v T) Opt[T] { return registry.Set(v) }

// Str returns an Opt holding a string.
func Str(s string) Opt[*string] { return registry.Str(s) }

// None returns an Opt set to None.
func None() Opt[*string] { return registry.Null() }

// Ptr returns a pointer to v.
//
//go:fix inline
func Ptr[T any](v T) *T { return new(v) }

// Description is HA's EntityDescription. The zero value has HA's defaults
// except for the two registry defaults, which are inverted so that the zero
// value means enabled and visible.
type Description struct {
	Key                     string
	DeviceClass             *string
	EntityCategory          *string
	DisabledByDefault       bool // !entity_registry_enabled_default
	HiddenByDefault         bool // !entity_registry_visible_default
	ForceUpdate             bool
	Icon                    *string
	HasEntityName           bool
	Name                    Opt[*string] // unset is UNDEFINED
	TranslationKey          *string
	TranslationPlaceholders map[string]string
	UnitOfMeasurement       *string
}

// Attr holds an entity's _attr_* values. Opt fields are the ones HA reads
// with hasattr; the rest have HA's class defaults as zero values, except
// Available and ShouldPoll, which default to true when unset.
type Attr struct {
	AssumedState            bool
	Attribution             *string
	Available               Opt[bool]
	CapabilityAttributes    *pyval.Dict
	DeviceClass             Opt[*string]
	DeviceInfo              *registry.DeviceInfo
	EntityCategory          Opt[*string]
	HasEntityName           Opt[bool]
	EntityPicture           *string
	RegistryEnabledDefault  Opt[bool]
	RegistryVisibleDefault  Opt[bool]
	ExtraStateAttributes    Opt[*pyval.Dict]
	ForceUpdate             Opt[bool]
	Icon                    Opt[*string]
	Name                    Opt[*string]
	ShouldPoll              Opt[bool]
	State                   any // nil is unknown
	SupportedFeatures       *int64
	TranslationKey          Opt[*string]
	TranslationPlaceholders Opt[map[string]string]
	UniqueID                *string
	UnitOfMeasurement       Opt[*string]
}

// Entity is an entity. Implementations embed Base, which provides every
// method; override a method to compute a property dynamically.
type Entity interface {
	EntityBase() *Base

	ShouldPoll() bool
	UniqueID() *string
	HasEntityName() bool
	// State returns the state: nil (unknown), a string, a bool-free number
	// (int64, float64, ...) or any value pyval can str().
	State() any
	CapabilityAttributes() *pyval.Dict
	StateAttributes() *pyval.Dict
	ExtraStateAttributes() *pyval.Dict
	DeviceInfo() *registry.DeviceInfo
	DeviceClass() *string
	UnitOfMeasurement() *string
	Icon() *string
	EntityPicture() *string
	Available() bool
	AssumedState() bool
	ForceUpdate() bool
	SupportedFeatures() *int64
	RegistryEnabledDefault() bool
	RegistryVisibleDefault() bool
	Attribution() *string
	EntityCategory() *string
	TranslationKey() *string
	TranslationPlaceholders() map[string]string
}

// Optional interfaces an entity may implement.
type (
	// Namer replaces HA's name computation (an overridden name property).
	// It is used for the suggested object id too.
	Namer interface{ Name() Opt[*string] }
	// DeviceClassNamer is _default_to_device_class_name.
	DeviceClassNamer interface{ DefaultToDeviceClassName() bool }
	// InitialOptioner is get_initial_entity_options.
	InitialOptioner interface{ InitialEntityOptions() *pyval.Dict }
	// Updater is a polled entity's update (async_update / update).
	Updater interface {
		Update(ctx context.Context) error
	}
	// PreparingToAdd is async_prepare_to_add_to_hass.
	PreparingToAdd interface {
		PrepareToAddToHass(ctx context.Context) error
	}
	// AddedToHass is async_added_to_hass.
	AddedToHass interface {
		AddedToHass(ctx context.Context) error
	}
	// WillRemoveFromHass is async_will_remove_from_hass.
	WillRemoveFromHass interface{ WillRemoveFromHass(ctx context.Context) }
	// RemovedFromRegistry is async_removed_from_registry.
	RemovedFromRegistry interface{ RemovedFromRegistry(ctx context.Context) }
	// RegistryEntryUpdated is async_registry_entry_updated.
	RegistryEntryUpdated interface{ RegistryEntryUpdated() }
	// IDChanged is async_entity_id_changed.
	IDChanged interface{ EntityIDChanged(oldEntityID string) }
	// StateCalculator runs before each state calculation (a write or a
	// preview), with the attribute lock held: an override of
	// _async_write_ha_state and _async_calculate_state.
	StateCalculator interface{ BeforeCalculateState() }
	// UnrecordedAttributes lists attributes the recorder must not store
	// (_entity_component_unrecorded_attributes | _unrecorded_attributes).
	UnrecordedAttributes interface{ UnrecordedAttributes() []string }
	// DeviceRegistrar registers the entity's device itself (for entities
	// that manage both a parent and child device, like MQTT).
	DeviceRegistrar interface {
		RegisterDevice(configEntryID string, subentry *string) (*registry.DeviceEntry, error)
	}
)

type platformState uint8

const (
	notAdded platformState = iota
	adding
	added
	removed
)

// Base is embedded by every entity.
type Base struct {
	Attr        Attr
	Description *Description

	attrMu sync.Mutex // guards Attr and the embedding type's fields

	mu                   sync.Mutex // guards the fields below
	entityID             string
	suggestedObjectID    *string // internal_integration_suggested_object_id
	suggestedSet         bool
	platform             *Platform
	pstate               platformState
	registryEntry        *registry.EntityEntry
	previewRegistry      *registry.EntityRegistry // a preview's, for its registryEntry
	deviceEntry          *registry.DeviceEntry
	removedFromRegistry  bool
	restoreRegID         string // registry id when added (RestoreEntity)
	friendlyCache        *friendlyName
	onRemove             []func()
	unsubRegistry        func()
	unsubDevice          func()
	ctx                  *core.Context
	ctxSet               time.Time
	writing, dirty       bool
	updateStaged         bool
	removing             chan struct{}
	capUpdates           []time.Time
	capReported          bool
	disabledReported     bool
	placeholdersReported bool
	sem                  chan struct{}
	seq                  uint64 // add order, for HA's dict ordering
	self                 Entity // the embedding entity, set when added
}

func (b *Base) addSeq() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

type friendlyName struct {
	original *string
	name     *string
}

// EntityBase implements Entity.
func (b *Base) EntityBase() *Base { return b }

// Mutate runs fn with the entity's attribute lock held.
func (b *Base) Mutate(fn func()) {
	b.attrMu.Lock()
	defer b.attrMu.Unlock()
	fn()
}

// EntityID returns the entity id ("" before it is assigned).
func (b *Base) EntityID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.entityID
}

// SetEntityID lets an integration suggest the entity id before the entity
// is added (setting entity_id in HA).
func (b *Base) SetEntityID(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entityID = id
}

// RegistryEntry returns the entity's registry entry, if any.
func (b *Base) RegistryEntry() *registry.EntityEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registryEntry
}

// DeviceEntry returns the entity's device, if any.
func (b *Base) DeviceEntry() *registry.DeviceEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deviceEntry
}

// SetDeviceEntry sets the device used when the entity has no DeviceInfo.
func (b *Base) SetDeviceEntry(d *registry.DeviceEntry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deviceEntry = d
}

// SuggestReportIssue is Entity._suggest_report_issue for a built-in
// integration.
func (b *Base) SuggestReportIssue() string {
	tracker := "https://github.com/home-assistant/core/issues?q=is%3Aopen+is%3Aissue"
	if p := b.Platform(); p != nil {
		tracker += "+label%3A%22integration%3A+" + p.PlatformName() + "%22"
	}
	return "create a bug report at " + tracker
}

// Platform returns the platform the entity belongs to.
func (b *Base) Platform() *Platform {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.platform
}

// Hass returns the instance the entity is added to, or nil.
func (b *Base) Hass() *core.Hass {
	if p := b.Platform(); p != nil {
		return p.hass
	}
	return nil
}

// Enabled reports whether the registry entry (if any) is enabled.
func (b *Base) Enabled() bool {
	e := b.RegistryEntry()
	return e == nil || !e.Disabled()
}

// Added reports whether the entity has finished being added.
func (b *Base) Added() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pstate == added
}

// SetContext sets the context subsequent state writes use, for
// ContextRecentTime (async_set_context).
func (b *Base) SetContext(ctx *core.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ctx = ctx
	if p := b.platform; p != nil {
		b.ctxSet = p.hass.Clock.Now()
	} else {
		b.ctxSet = time.Now()
	}
}

// SetPreview makes e, which embeds b and is not added, a preview: Self
// is e, and its state is calculated with the registry entry
// (registry_entry, nil for none).
func (b *Base) SetPreview(e Entity, entry *registry.EntityEntry, er *registry.EntityRegistry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.self, b.registryEntry, b.previewRegistry = e, entry, er
}

// Context is the context SetContext last set (_context), nil if none.
func (b *Base) Context() *core.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ctx
}

// OnRemove registers fn to run when the entity is removed or its add is
// aborted (async_on_remove).
func (b *Base) OnRemove(fn func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onRemove = append(b.onRemove, fn)
}

// CallOnRemove runs the OnRemove callbacks (_call_on_remove_callbacks),
// last registered first, as a preview's cancel does.
func (b *Base) CallOnRemove() { b.callOnRemove() }

func (b *Base) callOnRemove() {
	for {
		b.mu.Lock()
		n := len(b.onRemove)
		if n == 0 {
			b.mu.Unlock()
			return
		}
		fn := b.onRemove[n-1]
		b.onRemove = b.onRemove[:n-1]
		b.mu.Unlock()
		fn()
	}
}

// Property defaults (Entity implementation).

// ShouldPoll implements Entity.
func (b *Base) ShouldPoll() bool {
	v, ok := b.Attr.ShouldPoll.Get()
	return !ok || v
}

// UniqueID implements Entity.
func (b *Base) UniqueID() *string { return b.Attr.UniqueID }

// HasEntityName implements Entity.
func (b *Base) HasEntityName() bool {
	if v, ok := b.Attr.HasEntityName.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.HasEntityName
	}
	return false
}

// State implements Entity.
func (b *Base) State() any { return b.Attr.State }

// CapabilityAttributes implements Entity.
func (b *Base) CapabilityAttributes() *pyval.Dict { return b.Attr.CapabilityAttributes }

// StateAttributes implements Entity; base components override it.
func (b *Base) StateAttributes() *pyval.Dict { return nil }

// ExtraStateAttributes implements Entity.
func (b *Base) ExtraStateAttributes() *pyval.Dict {
	v, _ := b.Attr.ExtraStateAttributes.Get()
	return v
}

// DeviceInfo implements Entity.
func (b *Base) DeviceInfo() *registry.DeviceInfo { return b.Attr.DeviceInfo }

// DeviceClass implements Entity.
func (b *Base) DeviceClass() *string {
	if v, ok := b.Attr.DeviceClass.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.DeviceClass
	}
	return nil
}

// UnitOfMeasurement implements Entity.
func (b *Base) UnitOfMeasurement() *string {
	if v, ok := b.Attr.UnitOfMeasurement.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.UnitOfMeasurement
	}
	return nil
}

// Icon implements Entity.
func (b *Base) Icon() *string {
	if v, ok := b.Attr.Icon.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.Icon
	}
	return nil
}

// EntityPicture implements Entity.
func (b *Base) EntityPicture() *string { return b.Attr.EntityPicture }

// Available implements Entity.
func (b *Base) Available() bool {
	v, ok := b.Attr.Available.Get()
	return !ok || v
}

// AssumedState implements Entity.
func (b *Base) AssumedState() bool { return b.Attr.AssumedState }

// ForceUpdate implements Entity.
func (b *Base) ForceUpdate() bool {
	if v, ok := b.Attr.ForceUpdate.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.ForceUpdate
	}
	return false
}

// SupportedFeatures implements Entity.
func (b *Base) SupportedFeatures() *int64 { return b.Attr.SupportedFeatures }

// RegistryEnabledDefault implements Entity.
func (b *Base) RegistryEnabledDefault() bool {
	if v, ok := b.Attr.RegistryEnabledDefault.Get(); ok {
		return v
	}
	if b.Description != nil {
		return !b.Description.DisabledByDefault
	}
	return true
}

// RegistryVisibleDefault implements Entity.
func (b *Base) RegistryVisibleDefault() bool {
	if v, ok := b.Attr.RegistryVisibleDefault.Get(); ok {
		return v
	}
	if b.Description != nil {
		return !b.Description.HiddenByDefault
	}
	return true
}

// Attribution implements Entity.
func (b *Base) Attribution() *string { return b.Attr.Attribution }

// EntityCategory implements Entity.
func (b *Base) EntityCategory() *string {
	if v, ok := b.Attr.EntityCategory.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.EntityCategory
	}
	return nil
}

// TranslationKey implements Entity.
func (b *Base) TranslationKey() *string {
	if v, ok := b.Attr.TranslationKey.Get(); ok {
		return v
	}
	if b.Description != nil {
		return b.Description.TranslationKey
	}
	return nil
}

// TranslationPlaceholders implements Entity.
func (b *Base) TranslationPlaceholders() map[string]string {
	if v, ok := b.Attr.TranslationPlaceholders.Get(); ok {
		return v
	}
	if b.Description != nil && b.Description.TranslationPlaceholders != nil {
		return b.Description.TranslationPlaceholders
	}
	return map[string]string{}
}

// Name computation (entity.py _name_internal and friends).

func defaultToDeviceClassName(e Entity) bool {
	if n, ok := e.(DeviceClassNamer); ok {
		return n.DefaultToDeviceClassName()
	}
	return false
}

func deviceClassName(e Entity, pd *PlatformData, translations map[string]string) *string {
	if pd == nil || !e.HasEntityName() {
		return nil
	}
	key := "_"
	if dc := e.DeviceClass(); dc != nil && *dc != "" {
		key = *dc
	}
	if v, ok := translations["component."+pd.Domain+".entity_component."+key+".name"]; ok {
		return &v
	}
	return nil
}

func (b *Base) nameInternal(e Entity, pd *PlatformData, dcName *string, platformTranslations map[string]string) Opt[*string] {
	if b.Attr.Name.IsSet() {
		return b.Attr.Name
	}
	if e.HasEntityName() && pd != nil {
		if tk := e.TranslationKey(); tk != nil {
			key := "component." + pd.PlatformName + ".entity." + pd.Domain + "." + *tk + ".name"
			if name, ok := platformTranslations[key]; ok {
				s := b.substitutePlaceholders(e, name)
				return Str(s)
			}
		}
	}
	if b.Description != nil {
		if !b.Description.Name.IsSet() && defaultToDeviceClassName(e) {
			return Set(dcName)
		}
		return b.Description.Name
	}
	if defaultToDeviceClassName(e) {
		return Set(dcName)
	}
	return Opt[*string]{}
}

func (b *Base) substitutePlaceholders(e Entity, name string) string {
	ph := e.TranslationPlaceholders()
	out, err := formatPlaceholders(name, ph)
	if err != nil {
		b.mu.Lock()
		report := !b.placeholdersReported
		b.placeholdersReported = true
		id, p := b.entityID, b.platform
		b.mu.Unlock()
		if report && p != nil {
			p.log.Warn(fmt.Sprintf("Entity %s has translation placeholders '%v' which do not match the name '%s'", id, ph, name))
		}
		return name
	}
	return out
}

// formatPlaceholders is str.format(**placeholders) for the {name} fields
// used in translated names.
func formatPlaceholders(s string, ph map[string]string) (string, error) {
	kw := make([]pyval.Kwarg, 0, len(ph))
	for k, v := range ph {
		kw = append(kw, pyval.Kwarg{Name: k, Value: v})
	}
	return pyval.StrFormat(s, nil, kw)
}

// name returns the entity's name property.
func name(e Entity, pd *PlatformData) Opt[*string] {
	if n, ok := e.(Namer); ok {
		return n.Name()
	}
	b := e.EntityBase()
	if pd == nil {
		return b.nameInternal(e, nil, nil, nil)
	}
	tr := pd.translations()
	return b.nameInternal(e, pd, deviceClassName(e, pd, tr.component), tr.platform)
}

// suggestedObjectID is the suggested_object_id property.
func suggestedObjectID(e Entity, pd *PlatformData) *string {
	var n Opt[*string]
	if _, ok := e.(Namer); ok || pd == nil {
		n = name(e, pd)
	} else {
		tr := pd.translations()
		n = e.EntityBase().nameInternal(e, pd, deviceClassName(e, pd, tr.objectIDComponent), tr.objectIDPlatform)
	}
	v, _ := n.Get()
	return v
}

// stringifyState is _stringify_state.
func stringifyState(e Entity, available bool) (string, error) {
	if !available {
		return StateUnavailable, nil
	}
	var st any
	if t, ok := e.(ToggleEntity); ok {
		st = ToggleState(t.IsOn())
	} else {
		st = e.State()
	}
	switch s := st.(type) {
	case nil:
		return StateUnknown, nil
	case *StateError:
		return "", s.Err
	case string:
		return s, nil
	case float64:
		out, err := pyval.StrFormat(fmt.Sprintf("{:.%d}", floatPrecision), []any{s}, nil)
		if err == nil {
			return out, nil
		}
		return pyval.Str(s), nil
	case float32:
		out, _ := pyval.StrFormat(fmt.Sprintf("{:.%d}", floatPrecision), []any{float64(s)}, nil)
		return out, nil
	case int:
		return pyval.Str(int64(s)), nil
	default:
		return pyval.Str(s), nil
	}
}

// calculated is the result of __async_calculate_state.
type calculated struct {
	state               string
	attrs               *pyval.Dict
	originalName        *string
	capabilities        *pyval.Dict
	originalDeviceClass *string
	supportedFeatures   *int64
	forceUpdate         bool
	stateErr            error // the state property raised
}

func mergeInto(dst, src *pyval.Dict) {
	if src == nil {
		return
	}
	for i := range src.Len() {
		k, v := src.At(i)
		_ = dst.Set(k, v)
	}
}

// calculate runs with the attribute lock held.
func calculate(e Entity, b *Base, pd *PlatformData, entry *registry.EntityEntry, er *registry.EntityRegistry) calculated {
	if c, ok := e.(StateCalculator); ok {
		c.BeforeCalculateState()
	}
	capAttr := e.CapabilityAttributes()
	attrs := pyval.NewDict()
	mergeInto(attrs, capAttr)

	available := e.Available()
	state, stateErr := stringifyState(e, available)
	if available {
		mergeInto(attrs, e.StateAttributes())
		mergeInto(attrs, e.ExtraStateAttributes())
	}
	if u := e.UnitOfMeasurement(); u != nil {
		_ = attrs.Set(AttrUnitOfMeasurement, *u)
	}
	if e.AssumedState() {
		_ = attrs.Set(AttrAssumedState, true)
	}
	if a := e.Attribution(); a != nil {
		_ = attrs.Set(AttrAttribution, *a)
	}
	origDC := e.DeviceClass()
	dc := origDC
	if entry != nil && entry.DeviceClass != nil && *entry.DeviceClass != "" {
		dc = entry.DeviceClass
	}
	if dc != nil {
		_ = attrs.Set(AttrDeviceClass, *dc)
	}
	if p := e.EntityPicture(); p != nil {
		_ = attrs.Set(AttrEntityPicture, *p)
	}
	icon := e.Icon()
	if entry != nil && entry.Icon != nil && *entry.Icon != "" {
		icon = entry.Icon
	}
	if icon != nil {
		_ = attrs.Set(AttrIcon, *icon)
	}

	origName, _ := name(e, pd).Get()

	b.mu.Lock()
	cached := b.friendlyCache
	b.mu.Unlock()
	var friendly *string
	if cached != nil && ptrEq(cached.original, origName) {
		friendly = cached.name
	} else {
		if entry == nil || er == nil {
			friendly = origName
		} else {
			s := er.LegacyFriendlyNameFor(entry, Set(origName))
			friendly = &s
		}
		b.mu.Lock()
		b.friendlyCache = &friendlyName{original: origName, name: friendly}
		b.mu.Unlock()
	}
	if friendly != nil && *friendly != "" {
		_ = attrs.Set(AttrFriendlyName, *friendly)
	}
	sf := e.SupportedFeatures()
	if sf != nil {
		_ = attrs.Set(AttrSupportedFeatures, *sf)
	}
	return calculated{
		state: state, attrs: attrs, originalName: origName, capabilities: capAttr,
		originalDeviceClass: origDC, supportedFeatures: sf, forceUpdate: e.ForceUpdate(),
		stateErr: stateErr,
	}
}

func ptrEq(a, b *string) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

// CalculateState returns the state string and attributes the entity would
// write now (_async_calculate_state).
func CalculateState(e Entity) (string, *pyval.Dict) {
	b := e.EntityBase()
	b.mu.Lock()
	p, entry, previewReg := b.platform, b.registryEntry, b.previewRegistry
	b.mu.Unlock()
	var pd *PlatformData
	var er *registry.EntityRegistry
	if p != nil {
		pd = p.data
		er = p.m.reg.Entities
	} else if entry != nil {
		er = previewReg
	}
	b.attrMu.Lock()
	defer b.attrMu.Unlock()
	c := calculate(e, b, pd, entry, er)
	return c.state, c.attrs
}

// Apply runs fn under the attribute lock and then writes the state.
func Apply(e Entity, fn func()) {
	e.EntityBase().Mutate(fn)
	WriteState(e)
}

// WriteState writes the entity's state to the state machine
// (async_write_ha_state). It does nothing unless the entity is added.
func WriteState(e Entity) {
	b := e.EntityBase()
	if err := WriteStateErr(e); err != nil {
		if p := b.Platform(); p != nil {
			p.log.Error("Error writing state of "+b.EntityID(), "error", err)
		}
	}
}

// WriteStateErr is WriteState returning the StateError the entity's State
// raised, as async_write_ha_state raises to its caller; nothing is written
// then. A write folded into one already in progress returns nil.
func WriteStateErr(e Entity) error {
	b := e.EntityBase()
	b.mu.Lock()
	if b.writing {
		b.dirty = true
		b.mu.Unlock()
		return nil
	}
	b.writing = true
	b.mu.Unlock()
	ret := b.writeOnce(e)
	for {
		b.mu.Lock()
		if !b.dirty {
			b.writing = false
			b.mu.Unlock()
			return ret
		}
		b.dirty = false
		b.mu.Unlock()
		if err := b.writeOnce(e); err != nil {
			if p := b.Platform(); p != nil {
				p.log.Error("Error writing state of "+b.EntityID(), "error", err)
			}
		}
	}
}

func (b *Base) writeOnce(e Entity) error {
	b.mu.Lock()
	p, entry, st, id := b.platform, b.registryEntry, b.pstate, b.entityID
	if p == nil || st != added {
		if p != nil && entry != nil && entry.DisabledBy != nil && !b.disabledReported {
			b.disabledReported = true
			b.mu.Unlock()
			p.log.Warn(fmt.Sprintf("Entity %s is incorrectly being triggered for updates while it is disabled. This is a bug in the %s integration", id, p.data.PlatformName))
			return nil
		}
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	m := p.m
	now := p.hass.Clock.Now()

	b.attrMu.Lock()
	c := calculate(e, b, p.data, entry, m.reg.Entities)
	var unrecorded []string // state_info
	if u, ok := e.(UnrecordedAttributes); ok {
		unrecorded = u.UnrecordedAttributes()
	}
	b.attrMu.Unlock()
	if c.stateErr != nil {
		return c.stateErr
	}

	if entry != nil {
		sf := int64(0)
		if c.supportedFeatures != nil {
			sf = *c.supportedFeatures
		}
		if !dictEqual(c.capabilities, entry.Capabilities) ||
			!ptrEq(c.originalDeviceClass, entry.OriginalDeviceClass) ||
			sf != entry.SupportedFeatures ||
			!ptrEq(c.originalName, entry.OriginalName) {
			b.noteCapabilityUpdate(p, id, now)
			if ne, err := m.reg.Entities.UpdateEntity(id, registry.EntityUpdate{
				Capabilities:        registry.Set(c.capabilities),
				OriginalDeviceClass: registry.Set(c.originalDeviceClass),
				OriginalName:        registry.Set(c.originalName),
				SupportedFeatures:   registry.Set(sf),
			}); err == nil {
				b.mu.Lock()
				b.registryEntry = ne
				b.mu.Unlock()
			} else {
				p.log.Error("updating entity registry", "entity_id", id, "error", err)
			}
		}
	}

	if custom := m.customize(id); custom != nil {
		mergeInto(c.attrs, custom)
	}

	b.mu.Lock()
	if b.ctx != nil && now.Sub(b.ctxSet) > ContextRecentTime {
		b.ctx = nil
	}
	ctx := b.ctx
	b.mu.Unlock()

	if err := p.hass.States.Set(id, c.state, c.attrs, core.SetOptions{ForceUpdate: c.forceUpdate, Context: ctx, Time: now,
		Unrecorded: unrecorded}); err != nil {
		p.log.Error("writing state", "entity_id", id, "error", err)
	}
	return nil
}

func (b *Base) noteCapabilityUpdate(p *Platform, id string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.capReported {
		return
	}
	b.capUpdates = append(b.capUpdates, now)
	for len(b.capUpdates) > 0 && now.Sub(b.capUpdates[0]) > time.Hour {
		b.capUpdates = b.capUpdates[1:]
	}
	if len(b.capUpdates) > CapabilitiesUpdateLimit {
		b.capReported = true
		p.log.Warn(fmt.Sprintf("Entity %s is updating its capabilities too often", id))
	}
}

func dictEqual(a, b *pyval.Dict) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return pyval.Equal(a, b)
}

// UpdateState refreshes the entity (if it is an Updater) and writes its
// state (async_update_ha_state(force_refresh=True)).
func UpdateState(ctx context.Context, e Entity) {
	b := e.EntityBase()
	if err := DeviceUpdate(ctx, e, true); err != nil {
		if p := b.Platform(); p != nil {
			p.log.Error(fmt.Sprintf("Update for %s fails", b.EntityID()), "error", err)
		}
		return
	}
	WriteState(e)
}

// DeviceUpdate runs the entity's Update once at a time, honouring the
// platform's parallel-updates limit (async_device_update).
func DeviceUpdate(ctx context.Context, e Entity, warn bool) error {
	u, ok := e.(Updater)
	b := e.EntityBase()
	b.mu.Lock()
	if b.updateStaged || !ok {
		b.mu.Unlock()
		return nil
	}
	b.updateStaged = true
	sem, p := b.sem, b.platform
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.updateStaged = false
		b.mu.Unlock()
	}()
	if sem != nil {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() { <-sem }()
	}
	if warn && p != nil {
		cancel := p.hass.CallLater(SlowUpdateWarning, func(time.Time) {
			p.log.Warn(fmt.Sprintf("Update of %s is taking over %d seconds", b.EntityID(), int(SlowUpdateWarning/time.Second)))
		})
		defer cancel()
	}
	return u.Update(ctx)
}

// String is the entity's repr.
func String(e Entity) string {
	b := e.EntityBase()
	if !b.Added() {
		return "<entity unknown.unknown=unknown>"
	}
	b.attrMu.Lock()
	s, _ := stringifyState(e, e.Available())
	b.attrMu.Unlock()
	return "<entity " + b.EntityID() + "=" + s + ">"
}

// ToggleEntity is an entity whose state is derived from IsOn (HA's
// ToggleEntity, whose state property is final). Embed Toggle to get one.
type ToggleEntity interface {
	Entity
	IsOn() *bool
	isToggle()
}

// Toggle is the base of toggle entities: it embeds Base and keeps is_on.
type Toggle struct {
	Base
	AttrIsOn *bool
}

func (*Toggle) isToggle() {}

// IsOn is the is_on property; override it to compute is_on.
func (t *Toggle) IsOn() *bool { return t.AttrIsOn }

// ToggleState maps is_on to "on", "off" or nil.
func ToggleState(on *bool) any {
	if on == nil {
		return nil
	}
	if *on {
		return StateOn
	}
	return StateOff
}

// ErrNotImplemented is returned when a service calls an entity method the
// entity does not implement (Python's NotImplementedError).
var ErrNotImplemented = errors.New("NotImplementedError")

// Toggle entity methods (async_turn_on, async_turn_off, async_toggle);
// params is the service data without the target fields.
type (
	// TurnOner is async_turn_on.
	TurnOner interface {
		TurnOn(ctx context.Context, params *pyval.Dict) error
	}
	// TurnOffer is async_turn_off.
	TurnOffer interface {
		TurnOff(ctx context.Context, params *pyval.Dict) error
	}
	// Toggler overrides the default toggle (turn off when on, else on).
	Toggler interface {
		ToggleOnOff(ctx context.Context, params *pyval.Dict) error
	}
)

// TurnOn calls the entity's TurnOn.
func TurnOn(ctx context.Context, e Entity, params *pyval.Dict) error {
	if t, ok := e.(TurnOner); ok {
		return t.TurnOn(ctx, params)
	}
	return ErrNotImplemented
}

// TurnOff calls the entity's TurnOff.
func TurnOff(ctx context.Context, e Entity, params *pyval.Dict) error {
	if t, ok := e.(TurnOffer); ok {
		return t.TurnOff(ctx, params)
	}
	return ErrNotImplemented
}

// DoToggle is async_toggle: the entity's ToggleOnOff, or TurnOff when it
// is on and TurnOn otherwise.
func DoToggle(ctx context.Context, e ToggleEntity, params *pyval.Dict) error {
	if t, ok := e.(Toggler); ok {
		return t.ToggleOnOff(ctx, params)
	}
	b := e.EntityBase()
	b.attrMu.Lock()
	on := e.IsOn()
	b.attrMu.Unlock()
	if on != nil && *on {
		return TurnOff(ctx, e, params)
	}
	return TurnOn(ctx, e, params)
}

// ToggleServices registers turn_on, turn_off and toggle without fields on
// a component of toggle entities (switch, input_boolean, ...).
func ToggleServices(c *Component) {
	call := func(fn func(context.Context, ToggleEntity, *pyval.Dict) error) ServiceFunc {
		return func(ctx context.Context, e Entity, call *core.ServiceCall) (any, error) {
			t, ok := e.(ToggleEntity)
			if !ok {
				return nil, ErrNotImplemented
			}
			return nil, fn(ctx, t, call.Data)
		}
	}
	c.RegisterEntityService(ServiceTurnOn, Service{Func: call(func(ctx context.Context, e ToggleEntity, p *pyval.Dict) error { return TurnOn(ctx, e, p) })})
	c.RegisterEntityService(ServiceTurnOff, Service{Func: call(func(ctx context.Context, e ToggleEntity, p *pyval.Dict) error { return TurnOff(ctx, e, p) })})
	c.RegisterEntityService(ServiceToggle, Service{Func: call(DoToggle)})
}

// Common service names.
const (
	ServiceTurnOn  = "turn_on"
	ServiceTurnOff = "turn_off"
	ServiceToggle  = "toggle"
)
