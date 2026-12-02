package calendar

import (
	"context"
	"fmt"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const minNewEventDuration = time.Second

// Setup creates the calendar component and registers its entity services.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	locFn := func() *time.Location {
		if m != nil && m.Hass() != nil {
			return m.Hass().TimeZone()
		}
		return time.UTC
	}

	c.RegisterEntityService(ServiceCreateEvent, entity.Service{
		Fields:           createEventFields(),
		Validate:         validateCreateEvent(locFn),
		RequiredFeatures: []int64{FeatureCreateEvent},
		Func:             handleCreateEventService,
	})

	c.RegisterEntityService(ServiceGetEvents, entity.Service{
		Fields:           getEventsFields(),
		Validate:         validateGetEvents(locFn),
		SupportsResponse: core.ResponseOnly,
		Func:             handleGetEventsService,
	})

	return c
}

func createEventFields() []schema.Field {
	inSchema := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Exclusive(ArgInDays, "event_types"), schema.All(schema.Int, schema.Range(schema.RangeOpts{Min: int64(1)}))),
		schema.F(schema.Exclusive(ArgInWeeks, "event_types"), schema.All(schema.Int, schema.Range(schema.RangeOpts{Min: int64(1)}))),
	)
	return []schema.Field{
		schema.F(schema.Required(ArgSummary), schema.Str),
		schema.F(schema.Default(ArgDescription, ""), schema.Str),
		schema.F(schema.Optional(ArgLocation), schema.Str),
		schema.F(schema.Inclusive(ArgStartDate, "dates"), schema.Date),
		schema.F(schema.Inclusive(ArgEndDate, "dates"), schema.Date),
		schema.F(schema.Inclusive(ArgStartDateTime, "datetimes"), schema.Datetime),
		schema.F(schema.Inclusive(ArgEndDateTime, "datetimes"), schema.Datetime),
		schema.F(schema.Optional(ArgIn), inSchema.Validate),
	}
}

func validateCreateEvent(locFn func() *time.Location) func(*pyval.Dict) (*pyval.Dict, error) {
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		hasStartDate := d.HasStr(ArgStartDate)
		hasStartDT := d.HasStr(ArgStartDateTime)
		hasIn := d.HasStr(ArgIn)
		count := 0
		if hasStartDate {
			count++
		}
		if hasStartDT {
			count++
		}
		if hasIn {
			count++
		}
		if count == 0 {
			return nil, schema.Errorf("must contain at least one of start_date, start_date_time, in.")
		}
		if count > 1 {
			return nil, schema.Errorf("must contain at most one of start_date, start_date_time, in.")
		}
		if hasStartDate {
			sd := toDate(d.Value(ArgStartDate))
			ed := toDate(d.Value(ArgEndDate))
			st := time.Date(sd.Year, sd.Month, sd.Day, 0, 0, 0, 0, time.UTC)
			et := time.Date(ed.Year, ed.Month, ed.Day, 0, 0, 0, 0, time.UTC)
			if et.Sub(st) < minNewEventDuration {
				return nil, schema.Errorf(fmt.Sprintf("Expected minimum event duration of 0:00:01 (%s, %s)", sd.PyStr(), ed.PyStr()))
			}
		}
		if hasStartDT {
			sdt := d.Value(ArgStartDateTime).(pyval.DateTime)
			edt := d.Value(ArgEndDateTime).(pyval.DateTime)
			if !consistentTZ(sdt, edt) {
				return nil, schema.Errorf("Expected all values to have the same timezone")
			}
			loc := locFn()
			st := dtToLocal(sdt, loc)
			et := dtToLocal(edt, loc)
			if et.Sub(st) < minNewEventDuration {
				return nil, schema.Errorf(fmt.Sprintf("Expected minimum event duration of 0:00:01 (%s, %s)", st.Format(time.RFC3339), et.Format(time.RFC3339)))
			}
		}
		return d, nil
	}
}

func getEventsFields() []schema.Field {
	return []schema.Field{
		schema.F(schema.Optional(ArgStartDateTime), schema.Datetime),
		schema.F(schema.Optional(ArgEndDateTime), schema.Datetime),
		schema.F(schema.Optional(ArgDuration), schema.All(schema.TimePeriod, positiveTimeDelta)),
	}
}

func positiveTimeDelta(v any) (any, error) {
	td, ok := v.(pyval.TimeDelta)
	if !ok || td.Duration() <= 0 {
		return nil, schema.Errorf("Time period should be greater than zero")
	}
	return td, nil
}

func validateGetEvents(locFn func() *time.Location) func(*pyval.Dict) (*pyval.Dict, error) {
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		hasEnd := d.HasStr(ArgEndDateTime)
		hasDur := d.HasStr(ArgDuration)
		if !hasEnd && !hasDur {
			return nil, schema.Errorf("must contain at least one of end_date_time, duration.")
		}
		if hasEnd && hasDur {
			return nil, schema.Errorf("must contain at most one of end_date_time, duration.")
		}
		if hasEnd && d.HasStr(ArgStartDateTime) {
			sdt := d.Value(ArgStartDateTime).(pyval.DateTime)
			edt := d.Value(ArgEndDateTime).(pyval.DateTime)
			loc := locFn()
			st := dtToLocal(sdt, loc)
			et := dtToLocal(edt, loc)
			if !et.After(st) {
				return nil, schema.Errorf("Expected end time to be after start time")
			}
		}
		return d, nil
	}
}

func handleCreateEventService(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
	creator, ok := e.(EventCreator)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	cal, ok := e.(Calendar)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	ce := cal.CalendarEntity()
	loc := ce.location()
	now := ce.now()

	summary, _ := call.Data.StrOK(ArgSummary)
	in := EventInput{Summary: summary}
	if desc, ok := call.Data.StrOK(ArgDescription); ok {
		in.Description = &desc
	}
	if locStr, ok := call.Data.StrOK(ArgLocation); ok {
		in.Location = &locStr
	}

	switch {
	case call.Data.HasStr(ArgIn):
		inDict, _ := call.Data.DictOK(ArgIn)
		days := 0
		if d, ok := inDict.GetStr(ArgInDays); ok {
			days = int(d.(int64))
		} else if w, ok := inDict.GetStr(ArgInWeeks); ok {
			days = 7 * int(w.(int64))
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		startD := today.AddDate(0, 0, days)
		endD := today.AddDate(0, 0, days+1)
		in.AllDay = true
		in.StartDate = pyval.Date{Year: startD.Year(), Month: startD.Month(), Day: startD.Day()}
		in.EndDate = pyval.Date{Year: endD.Year(), Month: endD.Month(), Day: endD.Day()}
	case call.Data.HasStr(ArgStartDate):
		in.AllDay = true
		in.StartDate = toDate(call.Data.Value(ArgStartDate))
		in.EndDate = toDate(call.Data.Value(ArgEndDate))
	case call.Data.HasStr(ArgStartDateTime):
		in.Start = dtToLocal(call.Data.Value(ArgStartDateTime).(pyval.DateTime), loc)
		in.End = dtToLocal(call.Data.Value(ArgEndDateTime).(pyval.DateTime), loc)
	default:
		return nil, fmt.Errorf("Missing required fields to set start or end date/datetime")
	}

	return nil, creator.CreateEvent(ctx, in)
}

func handleGetEventsService(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
	cal, ok := e.(Calendar)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	ce := cal.CalendarEntity()
	loc := ce.location()

	start := ce.now()
	if call.Data.HasStr(ArgStartDateTime) {
		start = dtToLocal(call.Data.Value(ArgStartDateTime).(pyval.DateTime), loc)
	}
	var end time.Time
	if call.Data.HasStr(ArgDuration) {
		td := call.Data.Value(ArgDuration).(pyval.TimeDelta)
		end = start.Add(td.Duration())
	} else {
		end = dtToLocal(call.Data.Value(ArgEndDateTime).(pyval.DateTime), loc)
	}
	if !end.After(start) {
		return nil, schema.Errorf("Expected end time to be after start time")
	}

	events, err := ce.GetEvents(ctx, start, end)
	if err != nil {
		return nil, err
	}
	items := make([]any, len(events))
	for i, ev := range events {
		items[i] = ev.AsServiceDict(loc)
	}
	return pyval.DictOf("events", pyval.NewList(items...)), nil
}

func toDate(v any) pyval.Date {
	switch x := v.(type) {
	case pyval.Date:
		return x
	case pyval.DateTime:
		w := x.Wall()
		return pyval.Date{Year: w.Year(), Month: w.Month(), Day: w.Day()}
	}
	return pyval.Date{}
}

func dtToLocal(dt pyval.DateTime, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	if dt.TZ == nil {
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc)
	}
	return dt.Instant().In(loc)
}

func consistentTZ(a, b pyval.DateTime) bool {
	if a.TZ == nil && b.TZ == nil {
		return true
	}
	if a.TZ == nil || b.TZ == nil {
		return false
	}
	if a.TZ.Key != "" && b.TZ.Key != "" {
		return a.TZ.Key == b.TZ.Key
	}
	return a.TZ.Offset == b.TZ.Offset
}
