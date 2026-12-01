package backup

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const (
	defaultBackupHour            = 4
	defaultBackupMinute          = 45
	defaultBackupStartTimeJitter = time.Hour
	retentionDaysCheckInterval   = 24 * time.Hour
	unavailableAgentsIssuePrefix = "automatic_backup_agents_unavailable"
	automaticBackupFailedIssueID = "automatic_backup_failed"
)

var dayToWeekday = map[Day]time.Weekday{
	DaySunday:    time.Sunday,
	DayMonday:    time.Monday,
	DayTuesday:   time.Tuesday,
	DayWednesday: time.Wednesday,
	DayThursday:  time.Thursday,
	DayFriday:    time.Friday,
	DaySaturday:  time.Saturday,
}

func (m *Manager) location() *time.Location {
	if m.hass != nil {
		return m.hass.TimeZone()
	}
	return time.UTC
}

func (m *Manager) trackPointInTime(at time.Time, fn func(time.Time)) func() {
	if m.hass != nil {
		return m.hass.TrackPointInUTCTime(at.UTC(), fn)
	}
	d := max(at.Sub(m.now()), 0)
	t := time.AfterFunc(d, func() { fn(at) })
	return func() { t.Stop() }
}

func (m *Manager) callLater(d time.Duration, fn func(time.Time)) func() {
	if m.hass != nil {
		return m.hass.CallLater(d, fn)
	}
	t := time.AfterFunc(d, func() { fn(m.now()) })
	return func() { t.Stop() }
}

// NextAutomaticBackup returns the next scheduled automatic backup timestamp (RFC3339)
// and whether it represents a catch-up run ahead of the configured schedule.
func (m *Manager) NextAutomaticBackup() (*string, bool) {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	if m.nextAutoBackup == nil {
		return nil, false
	}
	s := m.nextAutoBackup.Format(time.RFC3339)
	return &s, m.nextAutoBackupAdditional
}

// StopTimers cancels scheduled automatic backup and retention timers.
func (m *Manager) StopTimers() {
	m.schedMu.Lock()
	m.stopped = true
	if m.cancelSchedule != nil {
		m.cancelSchedule()
		m.cancelSchedule = nil
	}
	if m.cancelDelete != nil {
		m.cancelDelete()
		m.cancelDelete = nil
	}
	m.nextAutoBackup = nil
	m.nextAutoBackupAdditional = false
	m.schedMu.Unlock()
}

func parseBackupTime(raw *string) (hour, minute int, hasExplicit bool, err error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return defaultBackupHour, defaultBackupMinute, false, nil
	}
	parts := strings.Split(strings.TrimSpace(*raw), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, false, fmt.Errorf("invalid backup schedule time %q", *raw)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, 0, false, fmt.Errorf("invalid backup schedule hour in %q", *raw)
	}
	minVal, err := strconv.Atoi(parts[1])
	if err != nil || minVal < 0 || minVal > 59 {
		return 0, 0, false, fmt.Errorf("invalid backup schedule minute in %q", *raw)
	}
	if len(parts) == 3 {
		sec, err := strconv.Atoi(parts[2])
		if err != nil || sec < 0 || sec > 59 {
			return 0, 0, false, fmt.Errorf("invalid backup schedule second in %q", *raw)
		}
	}
	return h, minVal, true, nil
}

// nextCronOccurrence computes the first occurrence strictly after seed matching
// hour/minute on the given weekdays (empty means every day).
func nextCronOccurrence(seed time.Time, loc *time.Location, hour, minute int, days []Day) time.Time {
	sLoc := seed.In(loc)
	var allowed map[time.Weekday]bool
	if len(days) > 0 {
		allowed = make(map[time.Weekday]bool, len(days))
		for _, d := range days {
			if wd, ok := dayToWeekday[d]; ok {
				allowed[wd] = true
			}
		}
	}
	baseDate := time.Date(sLoc.Year(), sLoc.Month(), sLoc.Day(), hour, minute, 0, 0, loc)
	for offset := range 32 {
		cand := baseDate.AddDate(0, 0, offset)
		// Reconstruct wall clock hour/minute in loc in case DST offset changed.
		cand = time.Date(cand.Year(), cand.Month(), cand.Day(), hour, minute, 0, 0, loc)
		if !cand.After(sLoc) {
			continue
		}
		if allowed != nil && !allowed[cand.Weekday()] {
			continue
		}
		return cand
	}
	return baseDate.AddDate(0, 0, 1)
}

func (m *Manager) applySchedule() {
	cfg := m.Config.Data()
	sched := cfg.Schedule
	if sched.Recurrence == "" || sched.Recurrence == RecurrenceNever ||
		(sched.Recurrence == RecurrenceCustomDays && len(sched.Days) == 0) {
		m.unscheduleNext()
		m.notifyPlatformSubscribers()
		return
	}
	hour, minute, hasExplicitTime, err := parseBackupTime(sched.Time)
	if err != nil {
		m.log.Warn("Invalid backup schedule time, falling back to default", "time", sched.Time, "error", err)
		hour, minute, hasExplicitTime = defaultBackupHour, defaultBackupMinute, false
	}
	var days []Day
	if sched.Recurrence == RecurrenceCustomDays {
		days = append([]Day(nil), sched.Days...)
	}

	loc := m.location()
	now := m.now().In(loc)
	seed := now
	if cfg.LastCompletedAutomaticBackup != nil && *cfg.LastCompletedAutomaticBackup != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, *cfg.LastCompletedAutomaticBackup); err == nil {
			seed = parsed.In(loc)
		} else if parsed, err := time.Parse(time.RFC3339, *cfg.LastCompletedAutomaticBackup); err == nil {
			seed = parsed.In(loc)
		}
	}

	m.schedMu.Lock()
	m.cronSeed = &seed
	m.schedMu.Unlock()

	m.scheduleNextLocked(hour, minute, hasExplicitTime, days)
}

func (m *Manager) unscheduleNext() {
	m.schedMu.Lock()
	if m.stopped {
		m.schedMu.Unlock()
		return
	}
	if m.cancelSchedule != nil {
		m.cancelSchedule()
		m.cancelSchedule = nil
	}
	m.cronSeed = nil
	m.nextAutoBackup = nil
	m.nextAutoBackupAdditional = false
	m.schedMu.Unlock()
}

func (m *Manager) scheduleNextLocked(hour, minute int, hasExplicitTime bool, days []Day) {
	loc := m.location()
	now := m.now().In(loc)

	m.schedMu.Lock()
	if m.stopped {
		m.schedMu.Unlock()
		return
	}
	if m.cancelSchedule != nil {
		m.cancelSchedule()
		m.cancelSchedule = nil
	}
	seed := now
	if m.cronSeed != nil {
		seed = *m.cronSeed
	}
	nextTime := nextCronOccurrence(seed, loc, hour, minute, days)
	additional := false
	if nextTime.Before(now) {
		// Catch up at the next daily time once, and reseed regular pattern for now+24h.
		nextTime = nextCronOccurrence(now, loc, hour, minute, nil)
		nextConfigured := nextCronOccurrence(now, loc, hour, minute, days)
		additional = nextTime.Before(nextConfigured)
		reseed := now.AddDate(0, 0, 1)
		m.cronSeed = &reseed
	} else {
		nextSeed := nextTime
		m.cronSeed = &nextSeed
	}
	if !hasExplicitTime && m.scheduleJitterMax > 0 {
		jitter := time.Duration(rand.Int64N(int64(m.scheduleJitterMax.Seconds())+1)) * time.Second
		nextTime = nextTime.Add(jitter)
	}

	m.nextAutoBackup = &nextTime
	m.nextAutoBackupAdditional = additional
	m.log.Debug("Scheduling next automatic backup", "at", nextTime, "additional", additional)

	cancel := m.trackPointInTime(nextTime, func(time.Time) {
		m.schedMu.Lock()
		if m.stopped {
			m.schedMu.Unlock()
			return
		}
		m.cancelSchedule = nil
		m.bgWG.Add(1)
		m.schedMu.Unlock()

		// Reschedule the following run immediately if still configured.
		cfg := m.Config.Data()
		if cfg.Schedule.Recurrence == RecurrenceDaily ||
			(cfg.Schedule.Recurrence == RecurrenceCustomDays && len(cfg.Schedule.Days) > 0) {
			h, minVal, explicit, err := parseBackupTime(cfg.Schedule.Time)
			if err != nil {
				h, minVal, explicit = defaultBackupHour, defaultBackupMinute, false
			}
			var d []Day
			if cfg.Schedule.Recurrence == RecurrenceCustomDays {
				d = cfg.Schedule.Days
			}
			m.scheduleNextLocked(h, minVal, explicit, d)
		}

		go func() {
			defer m.bgWG.Done()
			if _, err := m.CreateAutomaticBackup(context.Background()); err != nil {
				m.log.Error("Error creating automatic backup", "error", err)
			}
		}()
	})
	m.cancelSchedule = cancel
	m.schedMu.Unlock()

	m.notifyPlatformSubscribers()
}

func (m *Manager) applyRetention() {
	cfg := m.Config.Data()
	hasDays := cfg.Retention.Days != nil
	if !hasDays {
		for _, ac := range cfg.Agents {
			if ac.Retention != nil && ac.Retention.Days != nil {
				hasDays = true
				break
			}
		}
	}

	m.schedMu.Lock()
	if m.stopped {
		m.schedMu.Unlock()
		return
	}
	if m.cancelDelete != nil {
		m.cancelDelete()
		m.cancelDelete = nil
	}
	if hasDays {
		m.scheduleNextDeleteLocked()
	}
	m.schedMu.Unlock()
}

func (m *Manager) scheduleNextDeleteLocked() {
	if m.cancelDelete != nil {
		m.cancelDelete()
		m.cancelDelete = nil
	}
	if m.stopped {
		return
	}
	m.cancelDelete = m.callLater(retentionDaysCheckInterval, func(time.Time) {
		m.schedMu.Lock()
		if m.stopped {
			m.schedMu.Unlock()
			return
		}
		m.scheduleNextDeleteLocked()
		m.bgWG.Add(1)
		m.schedMu.Unlock()
		go func() {
			defer m.bgWG.Done()
			_ = m.DeleteBackupsExceedingConfiguredDays(context.Background())
		}()
	})
}

func filterAutomaticBackups(all map[string]*ManagerBackup) map[string]*ManagerBackup {
	out := make(map[string]*ManagerBackup)
	for id, b := range all {
		if b.WithAutomaticSettings != nil && *b.WithAutomaticSettings {
			out[id] = b
		}
	}
	return out
}

func parseBackupDate(raw string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// DeleteBackupsExceedingConfiguredCount enforces automatic backup count retention.
func (m *Manager) DeleteBackupsExceedingConfiguredCount(ctx context.Context) error {
	return m.deleteFilteredAutomaticBackups(ctx, func(auto map[string]*ManagerBackup) map[string][]string {
		cfg := m.Config.Data()
		agentsRet := make(map[string]*RetentionConfig, len(cfg.Agents))
		hasAgentsRet := false
		hasAgentsCopies := false
		for id, ac := range cfg.Agents {
			agentsRet[id] = ac.Retention
			if ac.Retention != nil {
				hasAgentsRet = true
				if ac.Retention.Copies != nil {
					hasAgentsCopies = true
				}
			}
		}
		if cfg.Retention.Copies == nil && !hasAgentsCopies {
			return nil
		}

		byAgent := map[string][]*ManagerBackup{}
		for _, b := range auto {
			for agentID := range b.Agents {
				byAgent[agentID] = append(byAgent[agentID], b)
			}
		}

		toDelete := map[string][]string{}
		for agentID, list := range byAgent {
			copiesPtr := cfg.Retention.Copies
			if hasAgentsRet {
				if ret, exists := agentsRet[agentID]; exists && ret != nil {
					copiesPtr = ret.Copies
				}
			}
			if copiesPtr == nil {
				continue
			}
			copies := *copiesPtr
			if len(list) <= copies {
				continue
			}
			sort.Slice(list, func(i, j int) bool { return list[i].Date < list[j].Date })
			excess := len(list) - copies
			for i := range excess {
				toDelete[list[i].BackupID] = append(toDelete[list[i].BackupID], agentID)
			}
		}
		return toDelete
	})
}

// DeleteBackupsExceedingConfiguredDays enforces automatic backup age retention,
// always preserving at least the newest automatic backup on each agent.
func (m *Manager) DeleteBackupsExceedingConfiguredDays(ctx context.Context) error {
	return m.deleteFilteredAutomaticBackups(ctx, func(auto map[string]*ManagerBackup) map[string][]string {
		cfg := m.Config.Data()
		agentsRet := make(map[string]*RetentionConfig, len(cfg.Agents))
		hasAgentsRet := false
		hasAgentsDays := false
		for id, ac := range cfg.Agents {
			agentsRet[id] = ac.Retention
			if ac.Retention != nil {
				hasAgentsRet = true
				if ac.Retention.Days != nil {
					hasAgentsDays = true
				}
			}
		}
		if cfg.Retention.Days == nil && !hasAgentsDays {
			return nil
		}

		now := m.now().UTC()
		toDelete := map[string][]string{}
		for backupID, b := range auto {
			bTime, ok := parseBackupDate(b.Date)
			if !ok {
				continue
			}
			for agentID := range b.Agents {
				daysPtr := cfg.Retention.Days
				if hasAgentsRet {
					if ret, exists := agentsRet[agentID]; exists && ret != nil {
						daysPtr = ret.Days
					}
				}
				if daysPtr == nil {
					continue
				}
				if bTime.Add(time.Duration(*daysPtr) * 24 * time.Hour).Before(now) {
					toDelete[backupID] = append(toDelete[backupID], agentID)
				}
			}
		}
		return toDelete
	})
}

func (m *Manager) deleteFilteredAutomaticBackups(ctx context.Context, selectFn func(auto map[string]*ManagerBackup) map[string][]string) error {
	all, _ := m.ListBackups(ctx)
	auto := filterAutomaticBackups(all)
	if len(auto) == 0 {
		return nil
	}

	byAgentTotal := map[string]int{}
	for _, b := range auto {
		for agentID := range b.Agents {
			byAgentTotal[agentID]++
		}
	}

	raw := selectFn(auto)
	if len(raw) == 0 {
		return nil
	}

	// Collect deletions sorted oldest -> newest per agent and never delete the last backup.
	perAgent := map[string][]*ManagerBackup{}
	for backupID, agentIDs := range raw {
		b, ok := auto[backupID]
		if !ok {
			continue
		}
		for _, agentID := range agentIDs {
			perAgent[agentID] = append(perAgent[agentID], b)
		}
	}

	finalDeletes := map[string][]string{}
	for agentID, list := range perAgent {
		sort.Slice(list, func(i, j int) bool { return list[i].Date < list[j].Date })
		if len(list) >= byAgentTotal[agentID] && len(list) > 0 {
			// Keep the newest automatic backup on this agent.
			list = list[:len(list)-1]
		}
		for _, b := range list {
			finalDeletes[b.BackupID] = append(finalDeletes[b.BackupID], agentID)
		}
	}

	var firstErr error
	for backupID, agentIDs := range finalDeletes {
		if err := m.deleteBackupFromAgents(ctx, backupID, agentIDs); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if len(finalDeletes) > 0 {
		remaining, _ := m.ListBackups(ctx)
		for backupID := range finalDeletes {
			if _, stillExists := remaining[backupID]; !stillExists {
				m.Known.Remove(backupID)
			}
		}
	}
	return firstErr
}

// CheckUnavailableAgents updates repair issues for configured automatic backup agents
// that are currently unavailable.
func (m *Manager) CheckUnavailableAgents() {
	if m.issues == nil {
		return
	}
	cfg := m.Config.Data()
	agents := m.Agents()
	missing := make([]string, 0)
	for _, id := range cfg.CreateBackup.AgentIDs {
		if _, ok := agents[id]; !ok {
			missing = append(missing, id)
		}
	}
	slices.Sort(missing)
	prefix := unavailableAgentsIssuePrefix + "_"
	learnMore := "homeassistant://config/backup"
	m.issues.Refresh(Domain, func(id string) bool {
		return strings.HasPrefix(id, prefix)
	}, func(add func(string, registry.IssueCreate)) {
		for _, agentID := range missing {
			add(prefix+agentID, registry.IssueCreate{
				IsFixable:      false,
				LearnMoreURL:   &learnMore,
				Severity:       registry.SeverityWarning,
				TranslationKey: unavailableAgentsIssuePrefix,
				TranslationPlaceholders: pyval.DictOf(
					"agent_id", agentID,
					"backup_settings", "/config/backup/settings",
				),
			})
		}
	})
}

func (m *Manager) createAutomaticBackupFailedIssue(key string, placeholders *pyval.Dict) {
	if m.issues == nil {
		return
	}
	learnMore := "homeassistant://config/backup"
	_, _ = m.issues.GetOrCreate(Domain, automaticBackupFailedIssueID, registry.IssueCreate{
		IsFixable:               false,
		IsPersistent:            true,
		LearnMoreURL:            &learnMore,
		Severity:                registry.SeverityWarning,
		TranslationKey:          key,
		TranslationPlaceholders: placeholders,
	})
}
