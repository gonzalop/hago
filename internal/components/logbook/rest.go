package logbook

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
)

// views are LogbookView at /api/logbook and its extra url with the start
// time.
func (lb *logbook) views() []*httpapi.View {
	return []*httpapi.View{
		{URL: "/api/logbook", Name: "api:logbook", Methods: map[string]httpapi.HandlerFunc{
			"GET": func(w http.ResponseWriter, r *http.Request) error { return lb.get(w, r, "") }}},
		{URL: "/api/logbook/{datetime}", Name: "api:logbook", Methods: map[string]httpapi.HandlerFunc{
			"GET": func(w http.ResponseWriter, r *http.Request) error { return lb.get(w, r, r.PathValue("datetime")) }}},
	}
}

// parseRaw is dt_util.parse_datetime without as_utc: a naive time is read
// in the process's local time zone, as datetime.timestamp() does.
func parseRaw(s string) (t time.Time, naive, ok bool) {
	dt, ok := dtutil.ParseDatetime(s)
	if !ok {
		return time.Time{}, false, false
	}
	if dt.Naive() {
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), time.Local), true, true
	}
	return dt.Instant(), false, true
}

// get is LogbookView.get. An invalid period or entity is HA's unhandled
// exception: an internal server error.
func (lb *logbook) get(w http.ResponseWriter, r *http.Request, datetime string) error {
	var start time.Time
	naive := false
	if datetime != "" {
		t, nv, ok := parseRaw(datetime)
		if !ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid datetime", "")
		}
		start, naive = t, nv
	} else {
		n := lb.h.Now().In(lb.h.TimeZone())
		start = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, lb.h.TimeZone())
	}
	q := r.URL.Query()
	period := 1
	if s := q.Get("period"); q.Has("period") {
		n, err := strconv.Atoi(s)
		if err != nil {
			return fmt.Errorf("invalid literal for int() with base 10: %q", s)
		}
		period = n
	}
	var entityIDs []string
	if s := q.Get("entity"); s != "" {
		v, err := entity.EntityIDs(s)
		if err != nil {
			return fmt.Errorf("Invalid entity id(s) encountered: %s. Format should be <domain>.<object_id>", s)
		}
		for _, x := range v.(*pyval.List).Items {
			entityIDs = append(entityIDs, x.(string))
		}
	}
	var end time.Time
	if !q.Has("end_time") {
		if naive {
			// as_utc: a naive time is in the instance's time zone.
			start = time.Date(start.Year(), start.Month(), start.Day(), start.Hour(), start.Minute(), start.Second(),
				start.Nanosecond(), lb.h.TimeZone())
		}
		start = start.UTC().AddDate(0, 0, -(period - 1))
		end = start.AddDate(0, 0, period)
	} else {
		t, _, ok := parseRaw(q.Get("end_time"))
		if !ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid end_time", "")
		}
		end = t
	}
	contextID := q.Get("context_id")
	if len(entityIDs) > 0 && contextID != "" {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Can't combine entity with context_id", "")
	}
	p := lb.newProcessor(lb.determineEventTypes(entityIDs, nil), entityIDs, nil, contextID, false, true, false, false)
	events, err := p.getEvents(r.Context(), start, end)
	if err != nil {
		return err
	}
	return httpapi.JSON(w, r, http.StatusOK, events)
}
