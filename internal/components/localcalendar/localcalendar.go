package localcalendar

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/components/fileupload"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/slug"
)

// Domain is the local_calendar integration domain.
const Domain = "local_calendar"

// Config entry and flow keys.
const (
	ConfCalendarName  = "calendar_name"
	ConfICSFile       = "ics_file"
	ConfImport        = "import"
	ConfStorageKey    = "storage_key"
	AttrCreateEmpty   = "create_empty"
	AttrImportICSFile = "import_ics_file"
)

// Options configures the local_calendar integration.
type Options struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Uploads       *fileupload.Store
	Log           *slog.Logger
}

type runtimeData struct {
	store *fileStore
	cal   *icsCalendar
}

// Register wires local_calendar's config flow, setup, unload, remove, and
// calendar platform on ConfigEntries.
func Register(o Options) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries

	var mu sync.Mutex
	runtimes := map[string]*runtimeData{}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &localCalendarFlow{cf: cf, o: o}
			},
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			data := entry.Data()
			name, _ := data.StrOK(ConfCalendarName)
			key, ok := data.StrOK(ConfStorageKey)
			if !ok || key == "" {
				key = slug.Slugify(name, "_")
				upd := data.Copy()
				_ = upd.Set(ConfStorageKey, key)
				if _, err := ce.Update(entry, configentries.Update{Data: upd}); err != nil {
					return err
				}
			}

			st := newFileStore(o.Hass.ConfigDir, key)
			raw, err := st.load()
			if err != nil {
				return fmt.Errorf("failed to load calendar file: %w", err)
			}
			cal, err := parseICS(raw)
			if err != nil {
				return fmt.Errorf("failed to parse calendar file: %w", err)
			}
			cal.ProdID = prodID

			mu.Lock()
			runtimes[entry.EntryID] = &runtimeData{store: st, cal: cal}
			mu.Unlock()

			return ce.ForwardSetups(ctx, entry, []string{calendar.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{calendar.Domain})
			mu.Lock()
			delete(runtimes, entry.EntryID)
			mu.Unlock()
			return nil
		},
		Remove: func(_ context.Context, entry *configentries.Entry) error {
			data := entry.Data()
			key, _ := data.StrOK(ConfStorageKey)
			if key == "" {
				name, _ := data.StrOK(ConfCalendarName)
				key = slug.Slugify(name, "_")
			}
			st := newFileStore(o.Hass.ConfigDir, key)
			return st.remove()
		},
		Platforms: map[string]configentries.PlatformSetup{
			calendar.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				mu.Lock()
				rt := runtimes[entry.EntryID]
				mu.Unlock()
				if rt == nil {
					return fmt.Errorf("local_calendar runtime not initialized for %s", entry.EntryID)
				}
				name, _ := entry.Data().StrOK(ConfCalendarName)
				ent := NewEntity(rt.store, rt.cal, name, entry.EntryID)
				return p.AddEntities(ctx, []entity.Entity{ent}, true, nil)
			},
		},
	})
}

// maxLookaheadEvents matches HA's MAX_LOOKAHEAD_EVENTS for cached state lookahead.
const maxLookaheadEvents = 20

// Entity is a calendar.Entity backed by an in-memory icsCalendar
// persisted to .storage/local_calendar.<key>.ics.
type Entity struct {
	calendar.Entity

	store *fileStore

	mu       sync.Mutex
	cal      *icsCalendar
	timeline []calendar.Event
}

// NewEntity constructs an Entity.
func NewEntity(store *fileStore, cal *icsCalendar, name, uniqueID string) *Entity {
	e := &Entity{
		store: store,
		cal:   cal,
	}
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.Name = entity.Set(&name)
	e.Attr.UniqueID = &uniqueID
	feats := calendar.FeatureCreateEvent | calendar.FeatureDeleteEvent | calendar.FeatureUpdateEvent
	e.Attr.SupportedFeatures = &feats
	return e
}

func (e *Entity) loc() *time.Location {
	if h := e.Hass(); h != nil {
		return h.TimeZone()
	}
	return time.UTC
}

func (e *Entity) now() time.Time {
	if h := e.Hass(); h != nil {
		return h.Now().In(h.TimeZone())
	}
	return time.Now()
}

func (e *Entity) refreshTimelineLocked(now time.Time, loc *time.Location) {
	evs := e.cal.overlappingEvents(now, now.Add(maxLookaheadTime), loc)
	if len(evs) > maxLookaheadEvents {
		evs = evs[:maxLookaheadEvents]
	}
	e.timeline = evs
}

func (e *Entity) saveLocked() error {
	if e.store == nil {
		return nil
	}
	return e.store.save(serializeICS(e.cal))
}

// Event returns the next upcoming (or currently active) calendar event from the
// materialized timeline.
func (e *Entity) Event() *calendar.Event {
	now := e.now()
	loc := e.loc()
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.timeline {
		if e.timeline[i].EndLocal(loc).After(now) {
			ev := e.timeline[i]
			return &ev
		}
	}
	return nil
}

// Update materializes the bounded timeline of upcoming events.
func (e *Entity) Update(context.Context) error {
	now := e.now()
	loc := e.loc()
	e.mu.Lock()
	e.refreshTimelineLocked(now, loc)
	e.mu.Unlock()
	return nil
}

// GetEvents returns all non-cancelled events overlapping [start, end).
func (e *Entity) GetEvents(_ context.Context, start, end time.Time) ([]calendar.Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	loc := start.Location()
	if loc == nil {
		loc = e.loc()
	}
	return e.cal.overlappingEvents(start, end, loc), nil
}

// CreateEvent adds a new event, persists the ICS file, and refreshes entity state.
func (e *Entity) CreateEvent(_ context.Context, in calendar.EventInput) error {
	loc := e.loc()
	now := e.now()
	ev, err := eventFromInput(in, loc, now)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.cal.addEvent(ev)
	err = e.saveLocked()
	e.refreshTimelineLocked(now, loc)
	e.mu.Unlock()
	if err != nil {
		return err
	}
	entity.WriteState(e)
	return nil
}

// DeleteEvent removes an event (or recurrence instance / this-and-future), persists, and refreshes state.
func (e *Entity) DeleteEvent(_ context.Context, uid, recurrenceID, recurrenceRange string) error {
	loc := e.loc()
	now := e.now()
	e.mu.Lock()
	err := e.cal.deleteEvent(uid, recurrenceID, recurrenceRange, loc)
	if err != nil {
		e.mu.Unlock()
		return &core.HomeAssistantError{Msg: err.Error()}
	}
	saveErr := e.saveLocked()
	e.refreshTimelineLocked(now, loc)
	e.mu.Unlock()
	if saveErr != nil {
		return saveErr
	}
	entity.WriteState(e)
	return nil
}

// UpdateEvent edits an event (or recurrence instance / this-and-future), persists, and refreshes state.
func (e *Entity) UpdateEvent(_ context.Context, uid string, in calendar.EventInput, recurrenceID, recurrenceRange string) error {
	loc := e.loc()
	now := e.now()
	newEv, err := eventFromInput(in, loc, now)
	if err != nil {
		return &core.HomeAssistantError{Msg: err.Error()}
	}
	e.mu.Lock()
	err = e.cal.editEvent(uid, newEv, recurrenceID, recurrenceRange, loc)
	if err != nil {
		e.mu.Unlock()
		return &core.HomeAssistantError{Msg: err.Error()}
	}
	saveErr := e.saveLocked()
	e.refreshTimelineLocked(now, loc)
	e.mu.Unlock()
	if saveErr != nil {
		return saveErr
	}
	entity.WriteState(e)
	return nil
}

// Config flow implementation.

type localCalendarFlow struct {
	cf   *configentries.ConfigFlow
	o    Options
	data *pyval.Dict
}

func (f *localCalendarFlow) Step(stepID string) flow.StepFunc {
	switch stepID {
	case configentries.SourceUser:
		return f.stepUser
	case "import_ics_file":
		return f.stepImportICSFile
	default:
		return nil
	}
}

func (f *localCalendarFlow) userSchema() *form.Schema {
	importSel := selector.Must("select", pyval.DictOf(
		"options", pyval.NewList(AttrCreateEmpty, AttrImportICSFile),
		"translation_key", ConfImport,
	))
	return form.New(
		form.Field{Key: schema.Required(ConfCalendarName), Value: form.Str},
		form.Field{Key: schema.Default(ConfImport, AttrCreateEmpty), Value: form.Selector(importSel)},
	)
}

func (f *localCalendarFlow) stepUser(userInput *pyval.Dict) (*flow.Result, error) {
	if userInput == nil {
		return f.cf.ShowForm(flow.FormOpts{
			StepID: configentries.SourceUser,
			Schema: f.userSchema(),
		}), nil
	}
	name, _ := userInput.StrOK(ConfCalendarName)
	key := slug.Slugify(name, "_")

	// Abort if an existing entry matches storage_key.
	for _, existing := range f.o.ConfigEntries.Entries(Domain, false, false) {
		if ek, ok := existing.Data().StrOK(ConfStorageKey); ok && ek == key {
			return f.cf.Abort("already_configured", nil, nil), nil
		}
	}

	data := userInput.Copy()
	_ = data.Set(ConfStorageKey, key)
	imp, _ := data.StrOK(ConfImport)
	if imp == AttrImportICSFile {
		f.data = data
		return f.stepImportICSFile(nil)
	}
	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title: name,
		Data:  data,
	})
}

func (f *localCalendarFlow) importSchema() *form.Schema {
	fileSel := selector.Must("file", pyval.DictOf("accept", ".ics"))
	return form.New(
		form.Field{Key: schema.Required(ConfICSFile), Value: form.Selector(fileSel)},
	)
}

func (f *localCalendarFlow) stepImportICSFile(userInput *pyval.Dict) (*flow.Result, error) {
	errorsDict := pyval.NewDict()
	if userInput != nil {
		fileID, _ := userInput.StrOK(ConfICSFile)
		if f.o.Uploads == nil {
			_ = errorsDict.Set(ConfICSFile, "invalid_ics_file")
		} else if raw, err := f.o.Uploads.Take(fileID); err != nil {
			_ = errorsDict.Set(ConfICSFile, "invalid_ics_file")
		} else if _, err := parseICS(string(raw)); err != nil {
			_ = errorsDict.Set(ConfICSFile, "invalid_ics_file")
		} else {
			key, _ := f.data.StrOK(ConfStorageKey)
			st := newFileStore(f.o.Hass.ConfigDir, key)
			if err := st.save(string(raw)); err != nil {
				_ = errorsDict.Set(ConfICSFile, "invalid_ics_file")
			} else {
				name, _ := f.data.StrOK(ConfCalendarName)
				return f.cf.CreateEntry(configentries.ConfigEntryOpts{
					Title: name,
					Data:  f.data,
				})
			}
		}
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID: "import_ics_file",
		Schema: f.importSchema(),
		Errors: errorsDict,
	}), nil
}
