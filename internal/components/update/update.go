// Package update is the update domain (homeassistant/components/update):
// the installed and latest versions of a device's or service's software,
// with install, skip and clear_skipped.
//
// shortcut: no update/release_notes websocket command (no hago
// integration has RELEASE_NOTES), no restart-required flag after an
// install, no conditions, triggers or significant_change.
package update

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/awesomeversion"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the update domain.
const Domain = "update"

// ScanInterval is the polling interval of update platforms.
const ScanInterval = 15 * time.Minute

// Attributes (UpdateEntityStateAttribute) and service arguments.
const (
	AttrAutoUpdate       = "auto_update"
	AttrDisplayPrecision = "display_precision"
	AttrInstalledVersion = "installed_version"
	AttrInProgress       = "in_progress"
	AttrLatestVersion    = "latest_version"
	AttrReleaseSummary   = "release_summary"
	AttrReleaseURL       = "release_url"
	AttrSkippedVersion   = "skipped_version"
	AttrTitle            = "title"
	AttrUpdatePercentage = "update_percentage"
	AttrBackup           = "backup"
	AttrVersion          = "version"
)

// Features (UpdateEntityFeature).
const (
	FeatureInstall         int64 = 1
	FeatureSpecificVersion int64 = 2
	FeatureProgress        int64 = 4
	FeatureBackup          int64 = 8
	FeatureReleaseNotes    int64 = 16
)

// Services (UpdateService).
const (
	ServiceClearSkipped = "clear_skipped"
	ServiceInstall      = "install"
	ServiceSkip         = "skip"
)

// Entity categories.
const (
	categoryConfig     = "config"
	categoryDiagnostic = "diagnostic"
)

// DeviceClasses lists UpdateDeviceClass.
var DeviceClasses = []string{"firmware"}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("UpdateDeviceClass", DeviceClasses...))

// unrecorded is _entity_component_unrecorded_attributes.
var unrecorded = []string{AttrDisplayPrecision, entity.AttrEntityPicture, AttrInProgress, AttrReleaseSummary,
	AttrUpdatePercentage}

// Update is an update entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock.
type Update interface {
	entity.Entity
	// UpdateEntity returns the embedded Entity.
	UpdateEntity() *Entity
	AutoUpdate() bool
	InstalledVersion() *string
	LatestVersion() *string
	// InProgress is nil for None.
	InProgress() *bool
	ReleaseSummary() *string
	ReleaseURL() *string
	Title() *string
	// UpdatePercentage is nil, an int64 or a float64.
	UpdatePercentage() any
	DisplayPrecision() int64
	// HasUpdate is has_update: by default the latest version is newer.
	HasUpdate() bool
}

// Installer is async_install; version is nil for the latest. HA raises
// NotImplementedError when it is missing.
type Installer interface {
	Install(ctx context.Context, version *string, backup bool) error
}

// Description is UpdateEntityDescription. Its entity category defaults
// to config: create it with NewDescription.
type Description struct {
	entity.Description
	DisplayPrecision int64
	RestartRequired  bool
}

// NewDescription returns a description with HA's defaults.
func NewDescription(key string) *Description {
	c := categoryConfig
	return &Description{Key: key, EntityCategory: &c}
}

// Entity is the base of update entities (UpdateEntity, a RestoreEntity).
// Embed it, set the Attr fields (or override the Update methods) and
// implement Installer. An integration that implements AddedToHass must
// call Entity's.
type Entity struct {
	entity.Base
	entity.Restore
	// EntityDescription is the update description; set it with
	// SetDescription.
	EntityDescription *Description

	AttrAutoUpdate       bool
	AttrInstalledVersion *string
	AttrLatestVersion    *string
	// AttrInProgress is false when unset; set to nil it is None.
	AttrInProgress       entity.Opt[*bool]
	AttrReleaseSummary   *string
	AttrReleaseURL       *string
	AttrTitle            *string
	AttrUpdatePercentage any
	AttrDisplayPrecision *int64
	AttrRestartRequired  *bool

	// skippedVersion and inProgress are __skipped_version and
	// __in_progress.
	skippedVersion *string
	inProgress     bool
}

var _ Update = (*Entity)(nil)

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

// UpdateEntity implements Update.
func (e *Entity) UpdateEntity() *Entity { return e }

// AutoUpdate implements Update.
func (e *Entity) AutoUpdate() bool { return e.AttrAutoUpdate }

// InstalledVersion implements Update.
func (e *Entity) InstalledVersion() *string { return e.AttrInstalledVersion }

// LatestVersion implements Update.
func (e *Entity) LatestVersion() *string { return e.AttrLatestVersion }

// InProgress implements Update.
func (e *Entity) InProgress() *bool {
	if v, ok := e.AttrInProgress.Get(); ok {
		return v
	}
	f := false
	return &f
}

// ReleaseSummary implements Update.
func (e *Entity) ReleaseSummary() *string { return e.AttrReleaseSummary }

// ReleaseURL implements Update.
func (e *Entity) ReleaseURL() *string { return e.AttrReleaseURL }

// Title implements Update.
func (e *Entity) Title() *string { return e.AttrTitle }

// UpdatePercentage implements Update.
func (e *Entity) UpdatePercentage() any { return e.AttrUpdatePercentage }

// DisplayPrecision implements Update.
func (e *Entity) DisplayPrecision() int64 {
	if e.AttrDisplayPrecision != nil {
		return *e.AttrDisplayPrecision
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.DisplayPrecision
	}
	return 0
}

// RestartRequired is restart_required.
func (e *Entity) RestartRequired() bool {
	if e.AttrRestartRequired != nil {
		return *e.AttrRestartRequired
	}
	return e.EntityDescription != nil && e.EntityDescription.RestartRequired
}

// SupportedFeatures is UpdateEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func supports(u Update, f int64) bool {
	sf := u.SupportedFeatures()
	return sf != nil && *sf&f == f
}

// EntityCategory is config for an entity that can install, diagnostic
// otherwise, unless the entity or its description sets one.
func (e *Entity) EntityCategory() *string {
	if v, ok := e.Attr.EntityCategory.Get(); ok {
		return v
	}
	if e.Description != nil {
		return e.Description.EntityCategory
	}
	c := categoryDiagnostic
	if supports(e.self(), FeatureInstall) {
		c = categoryConfig
	}
	return &c
}

// EntityPicture is the brand icon of the integration.
func (e *Entity) EntityPicture() *string {
	p := e.Platform()
	if p == nil {
		return nil
	}
	s := "/api/brands/integration/" + p.PlatformName() + "/icon.png"
	return &s
}

// DefaultToDeviceClassName names an unnamed entity after its device class
// when it has one (_default_to_device_class_name).
func (e *Entity) DefaultToDeviceClassName() bool { return e.self().DeviceClass() != nil }

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

// self returns the entity embedding e (so that its overrides are used),
// or e itself before it is added.
func (e *Entity) self() Update {
	if u, ok := e.Self().(Update); ok && u.UpdateEntity() == e {
		return u
	}
	return e
}

// VersionIsNewer is version_is_newer (_version_is_newer): AwesomeVersion
// ordering, except that a special version (such as "latest") is only
// compared for equality.
func VersionIsNewer(latest, installed string) (bool, error) {
	l, i := awesomeversion.New(latest), awesomeversion.New(installed)
	if l.Strategy() == awesomeversion.SpecialContainer || i.Strategy() == awesomeversion.SpecialContainer {
		return !l.Equal(i), nil
	}
	return l.Greater(i)
}

// HasUpdate implements Update.
func (e *Entity) HasUpdate() bool {
	u := e.self()
	installed, latest := u.InstalledVersion(), u.LatestVersion()
	if installed == nil || latest == nil {
		return false
	}
	newer, err := VersionIsNewer(*latest, *installed)
	// Can't compare versions, already tried exact match.
	return err != nil || newer
}

func eq(a, b *string) bool { return a != nil && b != nil && *a == *b }

// State is on when an update is available (final).
func (e *Entity) State() any {
	u := e.self()
	installed, latest := u.InstalledVersion(), u.LatestVersion()
	if installed == nil || latest == nil {
		return nil
	}
	if eq(latest, e.skippedVersion) || *latest == *installed {
		return entity.StateOff
	}
	if u.HasUpdate() {
		return entity.StateOn
	}
	return entity.StateOff
}

// StateAttributes implements entity.Entity (final). It forgets a skipped
// version that is installed or no longer the latest.
func (e *Entity) StateAttributes() *pyval.Dict {
	u := e.self()
	var summary any
	if s := u.ReleaseSummary(); s != nil {
		summary = truncate(*s, 255)
	}
	var inProgress, percentage any
	if supports(u, FeatureProgress) {
		if p := u.InProgress(); p != nil {
			inProgress = *p
			if *p {
				percentage = u.UpdatePercentage()
			}
		}
	} else {
		inProgress = e.inProgress
	}
	installed, latest := u.InstalledVersion(), u.LatestVersion()
	if s := e.skippedVersion; s != nil && (eq(installed, s) || latest != nil && *s != *latest) {
		e.skippedVersion = nil
	}
	return pyval.DictOf(
		AttrAutoUpdate, u.AutoUpdate(),
		AttrDisplayPrecision, u.DisplayPrecision(),
		AttrInstalledVersion, pyval.Ptr(installed),
		AttrInProgress, inProgress,
		AttrLatestVersion, pyval.Ptr(latest),
		AttrReleaseSummary, summary,
		AttrReleaseURL, pyval.Ptr(u.ReleaseURL()),
		AttrSkippedVersion, pyval.Ptr(e.skippedVersion),
		AttrTitle, pyval.Ptr(u.Title()),
		AttrUpdatePercentage, percentage,
	)
}

// truncate is s[:n] on code points.
func truncate(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// AddedToHass restores the skipped version (async_internal_added_to_hass).
func (e *Entity) AddedToHass(context.Context) error {
	st := e.LastState()
	if st == nil || st.Attributes == nil {
		return nil
	}
	if v, _ := st.Attributes.GetStr(AttrSkippedVersion); v != nil {
		s := pyval.Str(v)
		e.Mutate(func() { e.skippedVersion = &s })
	}
	return nil
}

func translated(key string, u Update) error {
	return &core.TranslatedError{Tr: core.Translation{Domain: Domain, Key: key,
		Placeholders: map[string]string{"entity_id": u.EntityBase().EntityID()}}}
}

// install is _async_install and async_install_with_progress.
func install(ctx context.Context, u Update, call *core.ServiceCall) error {
	data := call.Data
	if data == nil {
		data = pyval.NewDict()
	}
	var version *string
	if v, ok := data.GetStr(AttrVersion); ok && v != nil {
		s := pyval.Str(v)
		version = &s
	}
	b, _ := data.GetStr(AttrBackup)
	backup := pyval.Truthy(b)
	e := u.UpdateEntity()
	var err error
	var markProgress bool
	e.Mutate(func() {
		installed, latest := u.InstalledVersion(), u.LatestVersion()
		switch {
		case version == nil && (latest == nil || installed != nil && *installed == *latest):
			err = translated("no_update_available", u)
		case version != nil && !supports(u, FeatureSpecificVersion):
			err = translated("specific_version_not_supported", u)
		case backup && !supports(u, FeatureBackup):
			err = translated("backup_not_supported", u)
		default:
			if p := u.InProgress(); e.inProgress || p == nil || *p {
				err = translated("update_in_progress", u)
			} else if !supports(u, FeatureProgress) {
				e.inProgress = true
				markProgress = true
			}
		}
	})
	if err != nil {
		return err
	}
	if markProgress {
		entity.WriteState(u)
	}
	inst, ok := u.(Installer)
	if ok {
		err = inst.Install(ctx, version, backup)
	} else {
		err = entity.ErrNotImplemented
	}
	entity.Apply(u, func() {
		e.AttrInProgress = entity.Opt[*bool]{}
		e.inProgress = false
	})
	return err
}

// skip is _async_skip and async_skip.
func skip(u Update) error {
	e := u.UpdateEntity()
	var err error
	e.Mutate(func() {
		installed, latest := u.InstalledVersion(), u.LatestVersion()
		switch {
		case u.AutoUpdate():
			err = translated("skip_not_supported", u)
		case latest == nil:
			err = translated("unknown_version_to_skip", u)
		case eq(installed, latest):
			err = translated("no_update_available_to_skip", u)
		default:
			s := *latest
			e.skippedVersion = &s
		}
	})
	if err == nil {
		entity.WriteState(u)
	}
	return err
}

// clearSkipped is _async_clear_skipped and async_clear_skipped.
func clearSkipped(u Update) error {
	e := u.UpdateEntity()
	var err error
	e.Mutate(func() {
		if u.AutoUpdate() {
			err = translated("clear_skipped_not_supported", u)
			return
		}
		e.skippedVersion = nil
	})
	if err == nil {
		entity.WriteState(u)
	}
	return err
}

// Setup creates the update component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	wrap := func(fn func(context.Context, Update, *core.ServiceCall) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			u, ok := e.(Update)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, fn(ctx, u, call)
		}
	}
	c.RegisterEntityService(ServiceInstall, entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Optional(AttrVersion), schema.String),
			schema.F(schema.Default(AttrBackup, false), schema.Boolean),
		},
		RequiredFeatures: []int64{FeatureInstall}, AdminOnly: true, Func: wrap(install)})
	c.RegisterEntityService(ServiceSkip, entity.Service{AdminOnly: true,
		Func: wrap(func(_ context.Context, u Update, _ *core.ServiceCall) error { return skip(u) })})
	c.RegisterEntityService(ServiceClearSkipped, entity.Service{AdminOnly: true,
		Func: wrap(func(_ context.Context, u Update, _ *core.ServiceCall) error { return clearSkipped(u) })})
	return c
}
