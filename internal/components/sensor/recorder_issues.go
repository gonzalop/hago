package sensor

import (
	"context"
	"math"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/registry"
)

// The sensor recorder platform's list_statistic_ids, validate_statistics
// and update_statistics_issues (sensor/recorder.py).

// The statistics repairs issue types.
const (
	issueStateClassRemoved = "state_class_removed"
	issueUnitsChanged      = "units_changed"
	issueMeanTypeChanged   = "mean_type_changed"
)

// SetIssueRegistry is the issue registry update_statistics_issues
// creates its issues in (nil: none are created).
func (p *RecorderPlatform) SetIssueRegistry(ir *registry.IssueRegistry) {
	p.mu.Lock()
	p.issues = ir
	p.mu.Unlock()
}

// ListStatisticIDs is list_statistic_ids.
func (p *RecorderPlatform) ListStatisticIDs(statisticIDs []string, statisticType string) []recorder.StatisticMetaData {
	var out []recorder.StatisticMetaData
	for _, s := range p.sensorStates() {
		if statisticIDs != nil && !slices.Contains(statisticIDs, s.EntityID) {
			continue
		}
		cfg := defaultStatistics[stateClassOf(s)]
		switch statisticType {
		case "mean":
			if !cfg.mean {
				continue
			}
		case "sum":
			if !cfg.sum {
				continue
			}
		}
		meanType := recorder.MeanNone
		if cfg.mean {
			meanType = cfg.meanType
		}
		unit, _ := unitAttr(s.Attributes)
		deviceClass, _ := deviceClassAttr(s.Attributes)
		out = append(out, recorder.StatisticMetaData{MeanType: meanType, HasSum: cfg.sum, Source: recorder.Domain,
			StatisticID: s.EntityID, UnitClass: unitClassFor(deviceClass, unit), Unit: unit})
	}
	return out
}

// isNumeric is _is_numeric.
func isNumeric(s *core.State) bool {
	f, err := pyval.ParseFloat(s.State)
	return err == nil && !math.IsInf(f, 0) && !math.IsNaN(f)
}

// stateUnitClass is _get_unit_class of a state's raw attributes.
func stateUnitClass(attrs *pyval.Dict) any {
	dc, _ := attrs.GetStr("device_class")
	u, _ := attrs.GetStr("unit_of_measurement")
	if !hashable(dc) || !hashable(u) {
		return nil
	}
	unit, ok := u.(string)
	if !ok && u != nil {
		return nil
	}
	var up *string
	if ok {
		up = &unit
	}
	var dcp *string
	if d, ok := dc.(string); ok && d != "" {
		dcp = &d
	}
	return optStr(unitClassFor(dcp, up))
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

type issueFunc func(issueType, statisticID string, data *pyval.Dict)

// updateIssues is _update_issues.
//
// shortcut: no platform supplies custom equivalent units.
func updateIssues(report issueFunc, states []*core.State, metadatas map[string]recorder.MetaEntry) {
	for _, s := range states {
		id := s.EntityID
		m, ok := metadatas[id]
		if !ok {
			continue
		}
		numeric := isNumeric(s)
		scv, _ := s.Attributes.GetStr("state_class")
		stateClass, hasClass := parseStateClass(scv)
		rawUnit, _ := s.Attributes.GetStr("unit_of_measurement")
		unitClass := stateUnitClass(s.Attributes)
		if numeric && !hasClass {
			// The sensor no longer has a valid state class.
			report(issueStateClassRemoved, id, pyval.DictOf("statistic_id", id))
		}
		metaUnit := m.Meta.Unit
		unitsChanged := func(supported any) {
			report(issueUnitsChanged, id, pyval.DictOf("statistic_id", id, "state_unit", rawUnit,
				"state_unit_class", unitClass, "metadata_unit", optStr(metaUnit), "metadata_unit_class",
				optStr(m.Meta.UnitClass), "supported_unit", supported))
		}
		stateUnit, isStr := rawUnit.(string)
		var su *string
		if isStr {
			su = &stateUnit
		}
		plainUnit := isStr || rawUnit == nil
		if conv := recorder.StatisticUnitConverter(metaUnit); conv == nil {
			if numeric && (!plainUnit || !equivalent([]*string{su, metaUnit})) {
				// The unit changed and cannot be converted.
				unitsChanged(optStr(metaUnit))
			}
		} else if numeric && (!plainUnit || !conv.IsValid(su)) {
			// The state's unit cannot be converted to the statistics'.
			var valid []string
			for _, u := range conv.ValidUnits {
				if u == nil || *u == "" {
					valid = append(valid, "<None>")
				} else {
					valid = append(valid, *u)
				}
			}
			slices.Sort(valid)
			unitsChanged(strings.Join(valid, ", "))
		}
		if hasClass {
			if stateMean := defaultStatistics[stateClass].meanType; stateMean != m.Meta.MeanType {
				// The mean type changed; the old statistics are not valid.
				report(issueMeanTypeChanged, id, pyval.DictOf("statistic_id", id,
					"metadata_mean_type", int64(m.Meta.MeanType), "state_mean_type", int64(stateMean)))
			}
		}
	}
}

func (p *RecorderPlatform) recorderMetadata(ctx context.Context) (map[string]recorder.MetaEntry, error) {
	source := recorder.Domain
	return p.r.Metadata(ctx, nil, "", &source)
}

// UpdateStatisticsIssues is update_statistics_issues: the issues are
// refreshed in the issue registry.
func (p *RecorderPlatform) UpdateStatisticsIssues(s *recorder.Session) error {
	metadatas, err := s.MetadataBySource(recorder.Domain)
	if err != nil {
		return err
	}
	type issue struct {
		typ  string
		data *pyval.Dict
	}
	var order []string
	issues := map[string]issue{}
	updateIssues(func(typ, id string, data *pyval.Dict) {
		key := typ + "_" + id
		if _, ok := issues[key]; !ok {
			order = append(order, key)
		}
		issues[key] = issue{typ, data}
	}, p.h.States.All(Domain), metadatas)
	p.mu.Lock()
	ir := p.issues
	p.mu.Unlock()
	if ir == nil {
		return nil
	}
	match := func(id string) bool {
		for _, t := range []string{issueStateClassRemoved, issueUnitsChanged, issueMeanTypeChanged} {
			if strings.HasPrefix(id, t+"_") {
				return true
			}
		}
		return false
	}
	ir.Refresh(Domain, match, func(add func(string, registry.IssueCreate)) {
		for _, key := range order {
			is := issues[key]
			data := pyval.NewDict()
			for i := range is.data.Len() {
				k, v := is.data.At(i)
				_ = data.Set(k, v)
			}
			_ = data.Set("issue_type", is.typ)
			add(key, registry.IssueCreate{Data: data, Severity: registry.SeverityWarning, TranslationKey: is.typ,
				TranslationPlaceholders: is.data})
		}
	})
	return nil
}

// ValidateStatistics is validate_statistics.
func (p *RecorderPlatform) ValidateStatistics(ctx context.Context) (*pyval.Dict, error) {
	metadatas, err := p.recorderMetadata(ctx)
	if err != nil {
		return nil, err
	}
	out := pyval.NewDict()
	add := func(typ, id string, data *pyval.Dict) {
		v, _ := out.GetStr(id)
		l, ok := v.(*pyval.List)
		if !ok {
			l = pyval.NewList()
			_ = out.Set(id, l)
		}
		l.Items = append(l.Items, pyval.DictOf("type", typ, "data", data))
	}
	states := p.h.States.All(Domain)
	updateIssues(add, states, metadatas)
	filter := p.r.EntityFilter()
	sensorIDs := map[string]bool{}
	for _, s := range states {
		sensorIDs[s.EntityID] = true
		scv, _ := s.Attributes.GetStr("state_class")
		_, hasClass := parseStateClass(scv)
		excluded := filter != nil && !filter(s.EntityID)
		if _, ok := metadatas[s.EntityID]; ok {
			if excluded {
				// Previously recorded, but no longer.
				add("entity_no_longer_recorded", s.EntityID, pyval.DictOf("statistic_id", s.EntityID))
			}
		} else if hasClass && excluded {
			add("entity_not_recorded", s.EntityID, pyval.DictOf("statistic_id", s.EntityID))
		}
	}
	var gone []string
	for id := range metadatas {
		if !sensorIDs[id] {
			gone = append(gone, id)
		}
	}
	slices.Sort(gone)
	for _, id := range gone {
		if domain, _, _ := strings.Cut(id, "."); domain != Domain {
			continue
		}
		// No sensor matches the statistic.
		add("no_state", id, pyval.DictOf("statistic_id", id))
	}
	return out, nil
}
