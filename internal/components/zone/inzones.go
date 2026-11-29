package zone

import (
	"slices"
	"sort"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// distance is util.location.distance in meters; false when it cannot be
// calculated.
func distance(lat1, lon1 float64, attrs *pyval.Dict) (float64, bool) {
	lat2, ok1 := num(attrs.Value("latitude"))
	lon2, ok2 := num(attrs.Value("longitude"))
	if !ok1 || !ok2 {
		return 0, false
	}
	km, ok := template.Vincenty(lat1, lon1, lat2, lon2)
	return km * 1000, ok
}

// zoneStates are the available zone states (DATA_ZONE_ENTITY_IDS, kept
// sorted).
func zoneStates(h *core.Hass) []*core.State {
	all := h.States.All(Domain)
	sort.Slice(all, func(i, j int) bool { return all[i].EntityID < all[j].EntityID })
	return slices.DeleteFunc(all, func(s *core.State) bool { return s.State == entity.StateUnavailable })
}

type found struct {
	id           string
	dist, radius float64
}

func sorted(zones []found) []string {
	sort.SliceStable(zones, func(i, j int) bool {
		if zones[i].radius != zones[j].radius {
			return zones[i].radius < zones[j].radius
		}
		return zones[i].dist < zones[j].dist
	})
	out := make([]string, len(zones))
	for i, z := range zones {
		out[i] = z.id
	}
	return out
}

// InZones is async_in_zones: the active zone (the smallest non-passive zone
// containing the point, the closest center breaking ties; nil when none)
// and every zone containing it, smallest and closest first.
func InZones(h *core.Hass, lat, lon, radius float64) (*core.State, []string) {
	var active *core.State
	var minRadius, minDist float64
	zones := []found{}
	for _, z := range zoneStates(h) {
		d, ok := distance(lat, lon, z.Attributes)
		if !ok {
			continue
		}
		r, _ := num(z.Attributes.Value("radius"))
		if !(d-r < radius) {
			continue
		}
		zones = append(zones, found{z.EntityID, d, r})
		if pyval.Truthy(z.Attributes.Value("passive")) {
			continue
		}
		if active != nil && !(r < minRadius || (r == minRadius && d < minDist)) {
			continue
		}
		minRadius, minDist, active = r, d, z
	}
	return active, sorted(zones)
}

// EnclosingZones is async_get_enclosing_zones: the zones (passive ones
// too) that fully contain the given zone, smallest and closest first.
func EnclosingZones(h *core.Hass, zoneID string) []string {
	in := h.States.Get(zoneID)
	if in == nil || in.State == entity.StateUnavailable {
		return []string{}
	}
	lat, _ := num(in.Attributes.Value("latitude"))
	lon, _ := num(in.Attributes.Value("longitude"))
	ir, _ := num(in.Attributes.Value("radius"))
	zones := []found{}
	for _, z := range zoneStates(h) {
		if z.EntityID == zoneID {
			continue
		}
		d, ok := distance(lat, lon, z.Attributes)
		if !ok {
			continue
		}
		r, _ := num(z.Attributes.Value("radius"))
		if !(d+ir <= r) {
			continue
		}
		zones = append(zones, found{z.EntityID, d, r})
	}
	return sorted(zones)
}
