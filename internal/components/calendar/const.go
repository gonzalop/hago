// Package calendar is the calendar base entity platform
// (homeassistant/components/calendar): CalendarEntity, CalendarEvent,
// calendar.{create_event,get_events} services, REST /api/calendars views,
// and WebSocket calendar/event/{create,delete,update,subscribe} commands.
package calendar

import "time"

// Domain is the calendar domain.
const Domain = "calendar"

// ScanInterval is the default polling interval for calendar entities.
const ScanInterval = 60 * time.Second

// CalendarEntityFeature flags.
const (
	FeatureCreateEvent int64 = 1
	FeatureDeleteEvent int64 = 2
	FeatureUpdateEvent int64 = 4
)

// State attribute keys (CalendarEntityStateAttribute).
const (
	AttrMessage     = "message"
	AttrAllDay      = "all_day"
	AttrStartTime   = "start_time"
	AttrEndTime     = "end_time"
	AttrLocation    = "location"
	AttrDescription = "description"
)

// CalendarEventStatus values (RFC 5545 STATUS subset; cancelled events are filtered out).
const (
	StatusConfirmed = "confirmed"
	StatusTentative = "tentative"
)

// RFC 5545 / WebSocket event field names.
const (
	EventUID             = "uid"
	EventStart           = "dtstart"
	EventEnd             = "dtend"
	EventSummary         = "summary"
	EventDescription     = "description"
	EventLocation        = "location"
	EventRecurrenceID    = "recurrence_id"
	EventRecurrenceRange = "recurrence_range"
	EventRRule           = "rrule"
	EventStatus          = "status"
)

// Service names.
const (
	ServiceCreateEvent = "create_event"
	ServiceGetEvents   = "get_events"
)

// Service call argument names.
const (
	ArgSummary       = "summary"
	ArgDescription   = "description"
	ArgLocation      = "location"
	ArgStartDate     = "start_date"
	ArgEndDate       = "end_date"
	ArgStartDateTime = "start_date_time"
	ArgEndDateTime   = "end_date_time"
	ArgIn            = "in"
	ArgInDays        = "days"
	ArgInWeeks       = "weeks"
	ArgDuration      = "duration"
)

// dateStrFormat matches homeassistant.helpers.template.DATE_STR_FORMAT.
const dateStrFormat = "2006-01-02 15:04:05"

// eventListenerDebounceCooldown matches EVENT_LISTENER_DEBOUNCE_COOLDOWN.
const eventListenerDebounceCooldown = time.Second
