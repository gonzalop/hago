package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

func jsonToPy(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	out, err := pyval.FromJSON(b)
	if err != nil {
		return nil
	}
	return out
}

func eventToPy(ev *ManagerEvent) any {
	if ev == nil {
		return nil
	}
	if ev.AgentID != nil {
		var uploaded, total int64
		if ev.UploadedBytes != nil {
			uploaded = *ev.UploadedBytes
		}
		if ev.TotalBytes != nil {
			total = *ev.TotalBytes
		}
		return pyval.DictOf(
			"manager_state", string(ev.ManagerState),
			"agent_id", *ev.AgentID,
			"uploaded_bytes", uploaded,
			"total_bytes", total,
		)
	}
	if ev.ManagerState == StateIdle || ev.ManagerState == StateBlocked {
		return pyval.DictOf("manager_state", string(ev.ManagerState))
	}
	return pyval.DictOf(
		"manager_state", string(ev.ManagerState),
		"reason", pyval.Ptr(ev.Reason),
		"stage", pyval.Ptr(ev.Stage),
		"state", pyval.Ptr(ev.State),
	)
}

func agentErrorsToPy(errs map[string]error) (*pyval.Dict, *pyval.Dict) {
	strMap := pyval.NewDict()
	trMap := pyval.NewDict()
	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if errs[k] != nil {
			_ = strMap.Set(k, errs[k].Error())
		}
	}
	return strMap, trMap
}

func backupListToPy(all map[string]*ManagerBackup) *pyval.List {
	ids := make([]string, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		return all[ids[i]].Date > all[ids[j]].Date
	})
	list := pyval.NewList()
	for _, id := range ids {
		list.Items = append(list.Items, jsonToPy(all[id]))
	}
	return list
}

func optStrOrNil(v any) string {
	s, _ := v.(string)
	return s
}

func folderSliceFromPy(v any) []Folder {
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]Folder, 0, len(l.Items))
	for _, it := range l.Items {
		if s, ok := it.(string); ok {
			out = append(out, Folder(s))
		}
	}
	return out
}

var folderEnumSchema = schema.All(schema.Str, schema.CoerceEnum("Folder",
	string(FolderShare), string(FolderAddons), string(FolderSSL), string(FolderMedia),
))

var dayEnumSchema = schema.All(schema.Str, schema.CoerceEnum("Day",
	string(DayMonday), string(DayTuesday), string(DayWednesday), string(DayThursday),
	string(DayFriday), string(DaySaturday), string(DaySunday),
))

var recurrenceEnumSchema = schema.All(schema.Str, schema.CoerceEnum("ScheduleRecurrence",
	string(RecurrenceNever), string(RecurrenceDaily), string(RecurrenceCustomDays),
))

func strictInt(v any) (any, error) {
	if n, ok := v.(int64); ok {
		return n, nil
	}
	return nil, schema.Errorf("expected int")
}

var positiveIntOrNone = schema.Any(schema.Literal(nil), schema.All(strictInt, schema.Range(schema.RangeOpts{Min: int64(1)})))

var retentionDictSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("copies"), positiveIntOrNone),
	schema.F(schema.Optional("days"), positiveIntOrNone),
).Validate

var agentConfigSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("protected"), schema.Bool),
	schema.F(schema.Optional("retention"), schema.Any(schema.Literal(nil), retentionDictSchema)),
).Validate

func agentsConfigMapSchema(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("expected mapping")
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, val := d.At(i)
		ks, ok := k.(string)
		if !ok {
			return nil, schema.Errorf("expected string agent_id")
		}
		nv, err := agentConfigSchema(val)
		if err != nil {
			return nil, err
		}
		_ = out.Set(ks, nv)
	}
	return out, nil
}

var createBackupConfigSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("agent_ids"), schema.All(schema.ListOf(schema.Str), schema.Unique)),
	schema.F(schema.Optional("include_addons"), schema.Any(schema.Literal(nil), schema.All(schema.ListOf(schema.Str), schema.Unique))),
	schema.F(schema.Optional("include_all_addons"), schema.Bool),
	schema.F(schema.Optional("include_database"), schema.Bool),
	schema.F(schema.Optional("include_folders"), schema.Any(schema.Literal(nil), schema.All(schema.ListOf(folderEnumSchema), schema.Unique))),
	schema.F(schema.Optional("name"), schema.Any(schema.Str, schema.Literal(nil))),
	schema.F(schema.Optional("password"), schema.Any(schema.Str, schema.Literal(nil))),
).Validate

var scheduleTimeValidator = func(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	parsed, err := schema.Time(v)
	if err != nil {
		return nil, err
	}
	t := parsed.(pyval.Time)
	return fmt.Sprintf("%02d:%02d:%02d", t.Hour, t.Minute, t.Second), nil
}

var scheduleConfigSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("days"), schema.All(schema.ListOf(dayEnumSchema), schema.Unique)),
	schema.F(schema.Optional("recurrence"), recurrenceEnumSchema),
	schema.F(schema.Optional("time"), scheduleTimeValidator),
).Validate

// RegisterWebSocketCommands registers all 13 backup/* WebSocket commands on ws.
func RegisterWebSocketCommands(m *Manager, ws *wsapi.API) {
	if m == nil || ws == nil {
		return
	}

	ws.Register(&wsapi.Command{
		Type:  "backup/info",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			backups, agentErrs := m.ListBackups(context.Background())
			errMap, trMap := agentErrorsToPy(agentErrs)
			cfg := m.Config.Data()
			nextAuto, nextAdditional := m.NextAutomaticBackup()
			c.SendResult(msg.ID, pyval.DictOf(
				"agent_errors", errMap,
				"agent_error_translations", trMap,
				"backups", backupListToPy(backups),
				"last_attempted_automatic_backup", pyval.Ptr(cfg.LastAttemptedAutomaticBackup),
				"last_completed_automatic_backup", pyval.Ptr(cfg.LastCompletedAutomaticBackup),
				"last_action_event", eventToPy(m.LastActionEvent()),
				"next_automatic_backup", pyval.Ptr(nextAuto),
				"next_automatic_backup_additional", nextAdditional,
				"state", string(m.State()),
			))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/details",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("backup_id"), schema.Str),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			b, agentErrs := m.GetBackupWithErrors(context.Background(), msg.Str("backup_id"))
			errMap, trMap := agentErrorsToPy(agentErrs)
			c.SendResult(msg.ID, pyval.DictOf(
				"agent_errors", errMap,
				"agent_error_translations", trMap,
				"backup", jsonToPy(b),
			))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/delete",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("backup_id"), schema.Str),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			agentErrs := m.DeleteBackupWithErrors(context.Background(), msg.Str("backup_id"), nil)
			errMap, trMap := agentErrorsToPy(agentErrs)
			c.SendResult(msg.ID, pyval.DictOf(
				"agent_errors", errMap,
				"agent_error_translations", trMap,
			))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/restore",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("backup_id"), schema.Str),
			schema.F(schema.Required("agent_id"), schema.Str),
			schema.F(schema.Optional("password"), schema.Str),
			schema.F(schema.Optional("restore_addons"), schema.ListOf(schema.Str)),
			schema.F(schema.Default("restore_database", true), schema.Bool),
			schema.F(schema.Optional("restore_folders"), schema.ListOf(folderEnumSchema)),
			schema.F(schema.Default("restore_homeassistant", true), schema.Bool),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			restoreDB, _ := msg.Get("restore_database").(bool)
			restoreHA, _ := msg.Get("restore_homeassistant").(bool)
			err := m.RestoreBackup(
				context.Background(),
				msg.Str("backup_id"),
				msg.Str("agent_id"),
				msg.Str("password"),
				restoreHA,
				restoreDB,
				false,
			)
			if err != nil {
				switch {
				case errors.Is(err, ErrBackupNotFound):
					c.SendError(msg.ID, "backup_not_found", "Backup not found")
				case errors.Is(err, ErrIncorrectPassword):
					c.SendError(msg.ID, "password_incorrect", "Incorrect password")
				default:
					return err
				}
				return nil
			}
			c.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/can_decrypt_on_download",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("backup_id"), schema.Str),
			schema.F(schema.Required("agent_id"), schema.Str),
			schema.F(schema.Required("password"), schema.Str),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			err := m.CanDecryptOnDownload(context.Background(), msg.Str("backup_id"), msg.Str("agent_id"), msg.Str("password"))
			if err != nil {
				switch {
				case errors.Is(err, ErrBackupNotFound):
					c.SendError(msg.ID, "backup_not_found", "Backup not found")
				case errors.Is(err, ErrIncorrectPassword):
					c.SendError(msg.ID, "password_incorrect", "Incorrect password")
				case errors.Is(err, ErrDecryptOnDownloadNotSupported):
					c.SendError(msg.ID, "decrypt_not_supported", "Decrypt on download not supported")
				default:
					return err
				}
				return nil
			}
			c.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/generate",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("agent_ids"), schema.ListOf(schema.Str)),
			schema.F(schema.Optional("include_addons"), schema.ListOf(schema.Str)),
			schema.F(schema.Default("include_all_addons", false), schema.Bool),
			schema.F(schema.Default("include_database", true), schema.Bool),
			schema.F(schema.Optional("include_folders"), schema.ListOf(folderEnumSchema)),
			schema.F(schema.Default("include_homeassistant", true), schema.Bool),
			schema.F(schema.Optional("name"), schema.Any(schema.Str, schema.Literal(nil))),
			schema.F(schema.Optional("password"), schema.Any(schema.Str, schema.Literal(nil))),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			includeAllAddons, _ := msg.Get("include_all_addons").(bool)
			includeDB, _ := msg.Get("include_database").(bool)
			includeHA, _ := msg.Get("include_homeassistant").(bool)
			nb, err := m.InitiateBackup(CreateBackupParams{
				AgentIDs:             pyval.Strings(msg.Get("agent_ids")),
				IncludeAddons:        pyval.Strings(msg.Get("include_addons")),
				IncludeAllAddons:     includeAllAddons,
				IncludeDatabase:      includeDB,
				IncludeFolders:       folderSliceFromPy(msg.Get("include_folders")),
				IncludeHomeAssistant: includeHA,
				Name:                 optStrOrNil(msg.Get("name")),
				Password:             optStrOrNil(msg.Get("password")),
			})
			if err != nil {
				return err
			}
			c.SendResult(msg.ID, jsonToPy(nb))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/generate_with_automatic_settings",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			nb, err := m.InitiateAutomaticBackup()
			if err != nil {
				return err
			}
			c.SendResult(msg.ID, jsonToPy(nb))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/start",
		User:  &wsapi.UserCheck{OnlySystemUser: true},
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			if err := m.PreBackupActions(context.Background()); err != nil {
				c.SendError(msg.ID, "pre_backup_actions_failed", err.Error())
				return nil
			}
			c.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/end",
		User:  &wsapi.UserCheck{OnlySystemUser: true},
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			if err := m.PostBackupActions(context.Background()); err != nil {
				c.SendError(msg.ID, "post_backup_actions_failed", err.Error())
				return nil
			}
			c.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/agents/info",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			agentsMap := m.Agents()
			ids := make([]string, 0, len(agentsMap))
			for id := range agentsMap {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			list := pyval.NewList()
			for _, id := range ids {
				ag := agentsMap[id]
				list.Items = append(list.Items, pyval.DictOf("agent_id", ag.AgentID(), "name", ag.Name()))
			}
			c.SendResult(msg.ID, pyval.DictOf("agents", list))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/config/info",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			cfg := m.Config.Data()
			d := jsonToPy(cfg).(*pyval.Dict)
			nextAuto, nextAdditional := m.NextAutomaticBackup()
			_ = d.Set("next_automatic_backup", pyval.Ptr(nextAuto))
			_ = d.Set("next_automatic_backup_additional", nextAdditional)
			c.SendResult(msg.ID, pyval.DictOf("config", d))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/config/update",
		Admin: true,
		Fields: []schema.Field{
			schema.F(schema.Optional("agents"), agentsConfigMapSchema),
			schema.F(schema.Optional("automatic_backups_configured"), schema.Bool),
			schema.F(schema.Optional("create_backup"), createBackupConfigSchema),
			schema.F(schema.Optional("retention"), retentionDictSchema),
			schema.F(schema.Optional("schedule"), scheduleConfigSchema),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			m.UpdateConfig(func(d *ConfigData) {
				applyConfigUpdateMsg(d, msg)
			})
			c.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "backup/subscribe_events",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			send := func(ev ManagerEvent) {
				c.SendEvent(msg.ID, eventToPy(&ev))
			}
			var (
				mu      sync.Mutex
				ready   bool
				pending []ManagerEvent
			)
			unsub := m.SubscribeEvents(func(ev ManagerEvent) {
				mu.Lock()
				if !ready {
					pending = append(pending, ev)
					mu.Unlock()
					return
				}
				mu.Unlock()
				send(ev)
			})
			c.Subscribe(msg.ID, unsub)
			last := m.LastEvent()
			uploads := m.LastUploadEvents()
			c.SendResult(msg.ID, nil)
			send(last)
			for _, uev := range uploads {
				send(uev)
			}
			for {
				mu.Lock()
				if len(pending) == 0 {
					ready = true
					mu.Unlock()
					break
				}
				queued := pending
				pending = nil
				mu.Unlock()
				for _, ev := range queued {
					send(ev)
				}
			}
			return nil
		},
	})
}

func applyConfigUpdateMsg(d *ConfigData, msg *wsapi.Msg) {
	if msg.Has("agents") {
		if agentsDict, ok := msg.Get("agents").(*pyval.Dict); ok {
			for i := range agentsDict.Len() {
				k, v := agentsDict.At(i)
				agentID := pyval.Str(k)
				acDict, ok := v.(*pyval.Dict)
				if !ok {
					continue
				}
				cur, exists := d.Agents[agentID]
				if !exists {
					cur = AgentConfig{Protected: true}
				}
				if pVal, hasP := acDict.GetStr("protected"); hasP {
					if pb, ok := pVal.(bool); ok {
						cur.Protected = pb
					}
				}
				if rVal, hasR := acDict.GetStr("retention"); hasR {
					if rVal == nil {
						cur.Retention = nil
					} else if rd, ok := rVal.(*pyval.Dict); ok {
						cur.Retention = parseRetentionPatch(rd)
					}
				}
				d.Agents[agentID] = cur
			}
		}
	}
	if msg.Has("automatic_backups_configured") {
		if b, ok := msg.Get("automatic_backups_configured").(bool); ok {
			d.AutomaticBackupsConfigured = b
		}
	}
	if msg.Has("create_backup") {
		if cbDict, ok := msg.Get("create_backup").(*pyval.Dict); ok {
			if v, ok := cbDict.GetStr("agent_ids"); ok {
				d.CreateBackup.AgentIDs = pyval.Strings(v)
			}
			if v, ok := cbDict.GetStr("include_addons"); ok {
				if v == nil {
					d.CreateBackup.IncludeAddons = nil
				} else {
					d.CreateBackup.IncludeAddons = pyval.Strings(v)
				}
			}
			if v, ok := cbDict.GetStr("include_all_addons"); ok {
				if b, ok := v.(bool); ok {
					d.CreateBackup.IncludeAllAddons = b
				}
			}
			if v, ok := cbDict.GetStr("include_database"); ok {
				if b, ok := v.(bool); ok {
					d.CreateBackup.IncludeDatabase = b
				}
			}
			if v, ok := cbDict.GetStr("include_folders"); ok {
				if v == nil {
					d.CreateBackup.IncludeFolders = nil
				} else {
					d.CreateBackup.IncludeFolders = folderSliceFromPy(v)
				}
			}
			if v, ok := cbDict.GetStr("name"); ok {
				d.CreateBackup.Name = optStringPtrPatch(v)
			}
			if v, ok := cbDict.GetStr("password"); ok {
				d.CreateBackup.Password = optStringPtrPatch(v)
			}
		}
	}
	if msg.Has("retention") {
		if rd, ok := msg.Get("retention").(*pyval.Dict); ok {
			d.Retention = *parseRetentionPatch(rd)
		}
	}
	if msg.Has("schedule") {
		if sd, ok := msg.Get("schedule").(*pyval.Dict); ok {
			if v, ok := sd.GetStr("days"); ok {
				rawDays := pyval.Strings(v)
				days := make([]Day, len(rawDays))
				for i, s := range rawDays {
					days[i] = Day(s)
				}
				d.Schedule.Days = days
			} else if _, has := sd.GetStr("recurrence"); has {
				d.Schedule.Days = []Day{}
			}
			if v, ok := sd.GetStr("recurrence"); ok {
				d.Schedule.Recurrence = ScheduleRecurrence(pyval.Str(v))
			}
			if v, ok := sd.GetStr("time"); ok {
				if v == nil {
					d.Schedule.Time = nil
				} else if ts, ok := v.(string); ok {
					d.Schedule.Time = &ts
				} else if tm, ok := dtutil.ParseTime(pyval.Str(v)); ok {
					formatted := fmt.Sprintf("%02d:%02d:%02d", tm.Hour, tm.Minute, tm.Second)
					d.Schedule.Time = &formatted
				}
			} else if sd.Len() > 0 {
				// Leave Time unset if replaced as part of BackupSchedule(**schedule)
				if _, hasRec := sd.GetStr("recurrence"); hasRec {
					d.Schedule.Time = nil
				}
			}
		}
	}
}

func parseRetentionPatch(d *pyval.Dict) *RetentionConfig {
	rc := &RetentionConfig{}
	if v, ok := d.GetStr("copies"); ok && v != nil {
		if n, ok := v.(int64); ok {
			iv := int(n)
			rc.Copies = &iv
		}
	}
	if v, ok := d.GetStr("days"); ok && v != nil {
		if n, ok := v.(int64); ok {
			iv := int(n)
			rc.Days = &iv
		}
	}
	return rc
}

func optStringPtrPatch(v any) *string {
	if v == nil {
		return nil
	}
	s := strings.Clone(pyval.Str(v))
	return &s
}
