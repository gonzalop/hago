package registry

import (
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// IssueStorageKey is the issue registry's storage key.
const IssueStorageKey = "repairs.issue_registry"

const (
	issueVersion = 1
	issueMinor   = 4
)

// Issue severities.
const (
	SeverityCritical = "critical"
	SeverityError    = "error"
	SeverityWarning  = "warning"
)

// IssueEntry is a repairs issue. Non-persistent issues loaded from storage
// are inactive and keep only their stored fields.
type IssueEntry struct {
	Active                  bool
	BreaksInHAVersion       *string
	ConfigEntryID           *string
	ConfigSubentryID        *string
	Created                 time.Time
	Data                    *pyval.Dict
	DismissedVersion        *string
	Domain                  string
	IsFixable               *bool
	IsPersistent            bool
	IssueDomain             *string
	IssueID                 string
	LearnMoreURL            *string
	Severity                *string
	TranslationKey          *string
	TranslationPlaceholders *pyval.Dict
}

type issueKey struct{ domain, id string }

// IssueRegistry is helpers/issue_registry.py (without the refresh helpers).
type IssueRegistry struct {
	r     *Registries
	store *storage.Store

	mu     sync.RWMutex
	order  []issueKey
	issues map[issueKey]*IssueEntry
}

func (ir *IssueRegistry) init() {
	ir.order = nil
	ir.issues = map[issueKey]*IssueEntry{}
}

func (ir *IssueRegistry) put(e *IssueEntry) {
	k := issueKey{e.Domain, e.IssueID}
	if _, ok := ir.issues[k]; !ok {
		ir.order = append(ir.order, k)
	}
	ir.issues[k] = e
}

// Get returns an issue, or nil.
func (ir *IssueRegistry) Get(domain, issueID string) *IssueEntry {
	ir.mu.RLock()
	defer ir.mu.RUnlock()
	if e := ir.issues[issueKey{domain, issueID}]; e != nil {
		c := *e
		return &c
	}
	return nil
}

// List returns all issues.
func (ir *IssueRegistry) List() []*IssueEntry {
	ir.mu.RLock()
	defer ir.mu.RUnlock()
	out := make([]*IssueEntry, 0, len(ir.order))
	for _, k := range ir.order {
		c := *ir.issues[k]
		out = append(out, &c)
	}
	return out
}

// IsHidden is async_is_hidden: the issue's config entry is disabled.
func (ir *IssueRegistry) IsHidden(e *IssueEntry) bool {
	if e.ConfigEntryID == nil {
		return false
	}
	c := ir.r.configEntry(*e.ConfigEntryID)
	return c != nil && c.DisabledBy != nil
}

// IssueCreate holds the arguments of GetOrCreate.
type IssueCreate struct {
	BreaksInHAVersion       *string
	ConfigEntryID           *string
	ConfigSubentryID        *string
	Data                    *pyval.Dict
	IsFixable               bool
	IsPersistent            bool
	IssueDomain             *string
	LearnMoreURL            *string
	Severity                string
	TranslationKey          string
	TranslationPlaceholders *pyval.Dict
}

// GetOrCreate creates an issue, or updates it if it exists
// (async_get_or_create / async_create_issue).
func (ir *IssueRegistry) GetOrCreate(domain, issueID string, o IssueCreate) (*IssueEntry, error) {
	if o.ConfigEntryID != nil {
		entry := ir.r.configEntry(*o.ConfigEntryID)
		if entry == nil {
			return nil, haError("Can't link issue to unknown config entry %s", *o.ConfigEntryID)
		}
		if o.ConfigSubentryID != nil && !slices.Contains(entry.Subentries, *o.ConfigSubentryID) {
			return nil, haError("Can't link issue to unknown config subentry %s of config entry %s", *o.ConfigSubentryID, *o.ConfigEntryID)
		}
	} else if o.ConfigSubentryID != nil {
		return nil, haError("Can't link issue to config subentry %s without a config entry", *o.ConfigSubentryID)
	}
	fixable := o.IsFixable
	sev, tk := o.Severity, o.TranslationKey
	now := ir.r.now()
	ir.mu.Lock()
	k := issueKey{domain, issueID}
	old := ir.issues[k]
	var e IssueEntry
	if old == nil {
		e = IssueEntry{Created: now, Domain: domain, IssueID: issueID}
	} else {
		e = *old
	}
	e.Active = true
	e.BreaksInHAVersion = o.BreaksInHAVersion
	e.ConfigEntryID = o.ConfigEntryID
	e.ConfigSubentryID = o.ConfigSubentryID
	e.Data = dictCopy(o.Data)
	e.IsFixable = &fixable
	e.IsPersistent = o.IsPersistent
	e.IssueDomain = o.IssueDomain
	e.LearnMoreURL = o.LearnMoreURL
	e.Severity = &sev
	e.TranslationKey = &tk
	e.TranslationPlaceholders = dictCopy(o.TranslationPlaceholders)
	action := "create"
	if old != nil {
		if issueEqual(old, &e) {
			ir.mu.Unlock()
			c := *old
			return &c, nil
		}
		action = "update"
	}
	ir.put(&e)
	ir.mu.Unlock()
	ir.scheduleSave()
	ir.r.fire(EventIssueRegistryUpdated, "action", action, "domain", domain, "issue_id", issueID)
	c := e
	return &c, nil
}

func boolPtrEq(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func issueEqual(a, b *IssueEntry) bool {
	return a.Active == b.Active && pyval.PtrEqual(a.BreaksInHAVersion, b.BreaksInHAVersion) &&
		pyval.PtrEqual(a.ConfigEntryID, b.ConfigEntryID) && pyval.PtrEqual(a.ConfigSubentryID, b.ConfigSubentryID) &&
		a.Created.Equal(b.Created) && jsonEqual(a.Data.OrNone(), b.Data.OrNone()) &&
		pyval.PtrEqual(a.DismissedVersion, b.DismissedVersion) && a.Domain == b.Domain &&
		boolPtrEq(a.IsFixable, b.IsFixable) && a.IsPersistent == b.IsPersistent &&
		pyval.PtrEqual(a.IssueDomain, b.IssueDomain) && a.IssueID == b.IssueID &&
		pyval.PtrEqual(a.LearnMoreURL, b.LearnMoreURL) && pyval.PtrEqual(a.Severity, b.Severity) &&
		pyval.PtrEqual(a.TranslationKey, b.TranslationKey) &&
		jsonEqual(a.TranslationPlaceholders.OrNone(), b.TranslationPlaceholders.OrNone())
}

// Refresh is a refresh of async_refresh_issues that create runs inside:
// the domain's issues whose id match accepts and create did not create
// (through its argument) are deleted at the end, in the registry's order.
//
// shortcut: refreshes don't overlap (HA's newest-refresh-decides and
// deferred deletes), and issues created other than through create's
// argument don't count.
func (ir *IssueRegistry) Refresh(domain string, match func(issueID string) bool,
	create func(add func(issueID string, o IssueCreate))) {
	var candidates []string
	for _, e := range ir.List() {
		if e.Domain == domain && match(e.IssueID) {
			candidates = append(candidates, e.IssueID)
		}
	}
	touched := map[string]bool{}
	create(func(issueID string, o IssueCreate) {
		touched[issueID] = true
		_, _ = ir.GetOrCreate(domain, issueID, o)
	})
	for _, id := range candidates {
		if !touched[id] {
			ir.Delete(domain, id)
		}
	}
}

// Delete deletes an issue; deleting an unknown issue is not an error.
func (ir *IssueRegistry) Delete(domain, issueID string) {
	ir.mu.Lock()
	k := issueKey{domain, issueID}
	if _, ok := ir.issues[k]; !ok {
		ir.mu.Unlock()
		return
	}
	delete(ir.issues, k)
	ir.order = slices.DeleteFunc(ir.order, func(x issueKey) bool { return x == k })
	ir.mu.Unlock()
	ir.scheduleSave()
	ir.r.fire(EventIssueRegistryUpdated, "action", "remove", "domain", domain, "issue_id", issueID)
}

// Ignore sets or clears dismissed_version (async_ignore).
func (ir *IssueRegistry) Ignore(domain, issueID string, ignore bool) (*IssueEntry, error) {
	var dismissed *string
	if ignore {
		v := ir.r.opts.HAVersion
		dismissed = &v
	}
	ir.mu.Lock()
	old, ok := ir.issues[issueKey{domain, issueID}]
	if !ok {
		ir.mu.Unlock()
		return nil, keyError(domain + "." + issueID)
	}
	if pyval.PtrEqual(old.DismissedVersion, dismissed) {
		ir.mu.Unlock()
		c := *old
		return &c, nil
	}
	n := *old
	n.DismissedVersion = dismissed
	ir.put(&n)
	ir.mu.Unlock()
	ir.scheduleSave()
	ir.r.fire(EventIssueRegistryUpdated, "action", "update", "domain", domain, "issue_id", issueID)
	return &n, nil
}

// ClearConfigEntry deletes the issues linked to a config entry.
func (ir *IssueRegistry) ClearConfigEntry(configEntryID string) {
	for _, e := range ir.List() {
		if pyval.PtrEqual(e.ConfigEntryID, &configEntryID) {
			ir.Delete(e.Domain, e.IssueID)
		}
	}
}

func (ir *IssueRegistry) scheduleSave() { ir.r.scheduleSave(ir.store, ir.dataToSave) }

func (ir *IssueRegistry) load() error {
	data, err := ir.store.Load()
	if err != nil {
		return err
	}
	ir.mu.Lock()
	defer ir.mu.Unlock()
	ir.init()
	if data == nil {
		return nil
	}
	return ir.decode(data)
}

// CleanupUnknownEntries deletes persisted issues linked to config entries or
// subentries that no longer exist (_async_links_unknown_entry).
func (ir *IssueRegistry) CleanupUnknownEntries(hasEntry func(entryID string) bool, hasSubentry func(entryID, subentryID string) bool) {
	ir.mu.Lock()
	var remove []issueKey
	for _, k := range ir.order {
		e := ir.issues[k]
		if e == nil || e.ConfigEntryID == nil {
			continue
		}
		if !hasEntry(*e.ConfigEntryID) || (e.ConfigSubentryID != nil && !hasSubentry(*e.ConfigEntryID, *e.ConfigSubentryID)) {
			remove = append(remove, k)
		}
	}
	ir.mu.Unlock()
	for _, k := range remove {
		ir.Delete(k.domain, k.id)
	}
}

func (ir *IssueRegistry) decode(data any) error {
	top, err := newFields(data)
	if err != nil {
		return err
	}
	for _, item := range top.list("issues") {
		f, err := newFields(item)
		if err != nil {
			return err
		}
		e := &IssueEntry{
			ConfigEntryID:    f.nstr("config_entry_id"),
			ConfigSubentryID: f.nstr("config_subentry_id"),
			Created:          f.time("created"),
			DismissedVersion: f.nstr("dismissed_version"),
			Domain:           f.str("domain"),
			IsPersistent:     f.boolean("is_persistent"),
			IssueID:          f.str("issue_id"),
		}
		if e.IsPersistent {
			e.Active = true
			e.BreaksInHAVersion = f.nstr("breaks_in_ha_version")
			e.Data = f.ndict("data")
			if v, ok := f.raw("is_fixable"); ok && v != nil {
				b, isBool := v.(bool)
				if !isBool {
					f.fail("is_fixable", "bool or null", v)
				}
				e.IsFixable = &b
			}
			e.IssueDomain = f.nstr("issue_domain")
			e.LearnMoreURL = f.nstr("learn_more_url")
			e.Severity = f.nstr("severity")
			e.TranslationKey = f.nstr("translation_key")
			e.TranslationPlaceholders = f.ndict("translation_placeholders")
		}
		if f.err != nil {
			return f.err
		}
		ir.put(e)
	}
	return top.err
}

// ToJSON is IssueEntry.to_json.
func (e *IssueEntry) ToJSON() *pyval.Dict {
	d := pyval.DictOf(
		"config_entry_id", pyval.Ptr(e.ConfigEntryID),
		"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
		"created", isoTime(e.Created),
		"dismissed_version", pyval.Ptr(e.DismissedVersion),
		"domain", e.Domain,
		"is_persistent", e.IsPersistent,
		"issue_id", e.IssueID,
	)
	if !e.IsPersistent {
		return d
	}
	var fixable any
	if e.IsFixable != nil {
		fixable = *e.IsFixable
	}
	for _, kv := range [][2]any{
		{"breaks_in_ha_version", pyval.Ptr(e.BreaksInHAVersion)},
		{"data", e.Data.OrNone()},
		{"is_fixable", fixable},
		{"issue_domain", pyval.Ptr(e.IssueDomain)},
		{"learn_more_url", pyval.Ptr(e.LearnMoreURL)},
		{"severity", pyval.Ptr(e.Severity)},
		{"translation_key", pyval.Ptr(e.TranslationKey)},
		{"translation_placeholders", e.TranslationPlaceholders.OrNone()},
	} {
		_ = d.Set(kv[0], kv[1])
	}
	return d
}

func (ir *IssueRegistry) dataToSave() any {
	ir.mu.RLock()
	defer ir.mu.RUnlock()
	issues := &pyval.List{}
	for _, k := range ir.order {
		issues.Items = append(issues.Items, ir.issues[k].ToJSON())
	}
	return pyval.DictOf("issues", issues)
}
