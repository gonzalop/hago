package migratecheck

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/components/automation"
	"github.com/gonzalop/hago/internal/components/blueprint"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/platforms"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
)

// ValidationReport holds check-config results, blueprint validation errors,
// and every unsupported trigger, condition, or action found in the config.
type ValidationReport struct {
	CheckConfigErrors     []ValidationIssue      `json:"check_config_errors,omitempty"`
	CheckConfigWarnings   []ValidationIssue      `json:"check_config_warnings,omitempty"`
	BlueprintsChecked     int                    `json:"blueprints_checked"`
	BlueprintErrors       []BlueprintIssue       `json:"blueprint_errors,omitempty"`
	UnsupportedTriggers   []UnsupportedAutomItem `json:"unsupported_triggers,omitempty"`
	UnsupportedConditions []UnsupportedAutomItem `json:"unsupported_conditions,omitempty"`
	UnsupportedActions    []UnsupportedAutomItem `json:"unsupported_actions,omitempty"`
}

// ValidationIssue is an error or warning from check-config.
type ValidationIssue struct {
	Domain  string `json:"domain,omitempty"`
	Message string `json:"message"`
}

// BlueprintIssue describes a blueprint file error under blueprints/.
type BlueprintIssue struct {
	Domain  string `json:"domain"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// UnsupportedAutomItem identifies a trigger, condition, or action that hago does not support.
type UnsupportedAutomItem struct {
	Location  string `json:"location"`
	Kind      string `json:"kind"`
	Specifier string `json:"specifier,omitempty"`
	Reason    string `json:"reason"`
}

func checkValidation(dir string, yamlCfg *config.Config, log *slog.Logger) ValidationReport {
	var rep ValidationReport
	discard := slog.New(slog.DiscardHandler)
	res := checkconfig.Check(dir, discard)
	for _, it := range res.Errors {
		rep.CheckConfigErrors = append(rep.CheckConfigErrors, ValidationIssue{
			Domain:  it.Domain,
			Message: it.Message,
		})
	}
	for _, it := range res.Warnings {
		if isSupportedCheckConfigFallback(it.Message) {
			continue
		}
		rep.CheckConfigWarnings = append(rep.CheckConfigWarnings, ValidationIssue{
			Domain:  it.Domain,
			Message: it.Message,
		})
	}

	if yamlCfg != nil {
		// Validate MQTT YAML platform keys directly (since checkconfig lacks an mqtt checker).
		for idx, item := range yamlCfg.PerPlatform(mqtt.Domain) {
			m, ok := item.Config.(*pyval.Dict)
			if !ok {
				continue
			}
			for i := range m.Len() {
				k, _ := m.At(i)
				p := pyval.Str(k)
				if platforms.Domains[p] == nil {
					rep.CheckConfigWarnings = append(rep.CheckConfigWarnings, ValidationIssue{
						Domain:  mqtt.Domain,
						Message: fmt.Sprintf("mqtt[%d]: hago does not support MQTT %s items yet; they are not set up", idx, p),
					})
				}
			}
		}
	}

	// Build shared automation/script engine for deep inspection.
	env := template.NewHAEnv()
	h := core.New(core.Options{ConfigDir: dir, Log: discard})
	entries := configentries.New(h, configentries.Options{ReadOnly: true, Log: discard})
	_ = entries.Load()
	reg := registry.New(h, registry.Options{ReadOnly: true, ConfigEntries: entries})
	_ = reg.Load()
	eng := script.NewEngine(h, acv.New(env), reg.Entities)
	eng.SetConfig(coreconfig.New(h, coreconfig.Options{}))
	daEnv := &deviceautomation.Env{
		Hass:          h,
		Registries:    func() *registry.Registries { return reg },
		ConfigEntries: entries,
		Cond:          eng.Cond,
		Trig:          eng.Trig,
		CV:            func() *acv.V { return eng.CV },
	}
	deviceautomation.Setup(daEnv, nil)
	eng.Validators.Device = daEnv.ValidateAction
	// Register MQTT trigger validation so MQTT triggers validate accurately.
	eng.Trig.Register(mqtt.Domain, (&mqtt.MQTT{}).TriggerPlatform())

	aud := &automAuditor{
		eng:      eng,
		daEnv:    daEnv,
		entities: reg.Entities,
		rep:      &rep,
	}

	// Validate all blueprint definitions in blueprints/{automation,script,template}.
	bpDomains := map[string]*blueprint.DomainBlueprints{}
	for _, dom := range []string{automation.Domain, scriptcomp.Domain, "template"} {
		db := blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
			ConfigDir: dir,
			Domain:    dom,
			Logger:    discard,
		})
		bpDomains[dom] = db
		allBP := db.GetBlueprints()
		paths := make([]string, 0, len(allBP))
		for p := range allBP {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		for _, p := range paths {
			rep.BlueprintsChecked++
			entry := allBP[p]
			if entry.Err != nil {
				rep.BlueprintErrors = append(rep.BlueprintErrors, BlueprintIssue{
					Domain:  dom,
					Path:    p,
					Message: entry.Err.Error(),
				})
				continue
			}
			if entry.Blueprint != nil && entry.Blueprint.Data != nil {
				loc := fmt.Sprintf("blueprint/%s:%s", dom, p)
				aud.inspectBlock(loc, entry.Blueprint.Data)
			}
		}
	}

	if yamlCfg != nil {
		aud.auditAutomations(yamlCfg, bpDomains[automation.Domain])
		aud.auditScripts(yamlCfg, bpDomains[scriptcomp.Domain])
		aud.auditTemplates(yamlCfg, bpDomains["template"])
	}
	_ = log
	return rep
}

func isSupportedCheckConfigFallback(msg string) bool {
	const prefix = "Integration error: "
	const suffix = " - hago does not support this integration yet; its configuration is ignored"
	if !strings.HasPrefix(msg, prefix) || !strings.HasSuffix(msg, suffix) {
		return false
	}
	dom := strings.TrimSuffix(strings.TrimPrefix(msg, prefix), suffix)
	return supportedYAMLIntegrations[dom]
}

type automAuditor struct {
	eng      *script.Engine
	daEnv    *deviceautomation.Env
	entities *registry.EntityRegistry
	rep      *ValidationReport
}

func (a *automAuditor) auditAutomations(cfg *config.Config, bp *blueprint.DomainBlueprints) {
	for idx, it := range cfg.PerPlatform(automation.Domain) {
		d, ok := it.Config.(*pyval.Dict)
		if !ok {
			continue
		}
		loc := fmt.Sprintf("automation[%d]", idx)
		if alias, ok := d.GetStr("alias"); ok && pyval.Str(alias) != "" {
			loc = fmt.Sprintf("automation %q", pyval.Str(alias))
		} else if id, ok := d.GetStr("id"); ok && pyval.Str(id) != "" {
			loc = fmt.Sprintf("automation[%s]", pyval.Str(id))
		}
		if blueprint.IsBlueprintInstanceConfig(d) && bp != nil {
			if sub := substituteBlueprint(d, bp, true); sub != nil {
				d = sub
			}
		}
		a.inspectBlock(loc, d)
	}
}

func (a *automAuditor) auditScripts(cfg *config.Config, bp *blueprint.DomainBlueprints) {
	for _, it := range cfg.PerPlatform(scriptcomp.Domain) {
		m, ok := it.Config.(*pyval.Dict)
		if !ok {
			continue
		}
		for i := range m.Len() {
			k, v := m.At(i)
			d, ok := v.(*pyval.Dict)
			if !ok {
				continue
			}
			loc := fmt.Sprintf("script.%s", pyval.Str(k))
			if blueprint.IsBlueprintInstanceConfig(d) && bp != nil {
				if sub := substituteBlueprint(d, bp, false); sub != nil {
					d = sub
				}
			}
			a.inspectBlock(loc, d)
		}
	}
}

func (a *automAuditor) auditTemplates(cfg *config.Config, bp *blueprint.DomainBlueprints) {
	for idx, it := range cfg.PerPlatform("template") {
		d, ok := it.Config.(*pyval.Dict)
		if !ok {
			continue
		}
		loc := fmt.Sprintf("template[%d]", idx)
		if blueprint.IsBlueprintInstanceConfig(d) && bp != nil {
			if sub := substituteBlueprint(d, bp, true); sub != nil {
				d = sub
			}
		}
		a.inspectBlock(loc, d)
	}
}

func substituteBlueprint(conf *pyval.Dict, bp *blueprint.DomainBlueprints, legacy bool) *pyval.Dict {
	inConf := conf.Copy()
	if legacy {
		normalizeLegacyBlueprintKeys(inConf)
	}
	bpi, err := bp.InputsFromConfig(inConf)
	if err != nil {
		return nil
	}
	sub, err := bpi.Substitute()
	if err != nil {
		return nil
	}
	return sub
}

func normalizeLegacyBlueprintKeys(d *pyval.Dict) {
	for _, pair := range [][2]string{{"trigger", "triggers"}, {"condition", "conditions"}, {"action", "actions"}} {
		if v, ok := d.GetStr(pair[0]); ok {
			if _, exists := d.GetStr(pair[1]); !exists {
				_ = d.Set(pair[1], v)
			}
		}
	}
}

func (a *automAuditor) inspectBlock(loc string, d *pyval.Dict) {
	// Triggers
	for _, k := range []string{"triggers", "trigger"} {
		if raw, ok := d.GetStr(k); ok {
			a.walkTriggers(loc+"."+k, raw)
		}
	}
	// Conditions
	for _, k := range []string{"conditions", "condition"} {
		if raw, ok := d.GetStr(k); ok {
			a.walkConditions(loc+"."+k, raw)
		}
	}
	// Actions / sequence
	for _, k := range []string{"actions", "action", "sequence"} {
		if raw, ok := d.GetStr(k); ok {
			a.walkActions(loc+"."+k, raw)
		}
	}
}

func (a *automAuditor) walkTriggers(loc string, raw any) {
	for idx, item := range asDictList(raw) {
		tLoc := fmt.Sprintf("%s[%d]", loc, idx)
		norm := item.Copy()
		if tv, ok := norm.GetStr("trigger"); ok {
			if _, has := norm.GetStr("platform"); !has {
				_ = norm.Set("platform", tv)
			}
		}
		if isInputRef(firstStrVal(norm, "platform")) {
			continue
		}
		plat := pyval.Str(firstStrVal(norm, "platform"))
		if plat == "device" {
			dom := pyval.Str(firstStrVal(norm, "domain"))
			if dom != "" && !isRuntimeHookedDeviceDomain(dom) {
				if reason := deviceAutomationUnsupportedReason(a.daEnv, dom, "trigger"); reason != "" {
					a.addTriggerIssue(tLoc, "device:"+dom, reason)
				}
			}
			continue
		}
		if _, err := a.eng.Trig.Validate(norm); err != nil {
			if msg := unsupportedMessage(err); msg != "" {
				a.addTriggerIssue(tLoc, plat, msg)
			}
		}
	}
}

func (a *automAuditor) walkConditions(loc string, raw any) {
	for idx, item := range asDictList(raw) {
		cLoc := fmt.Sprintf("%s[%d]", loc, idx)
		// Recurse composite conditions first.
		if sub, ok := item.GetStr("conditions"); ok {
			condName := pyval.Str(firstStrVal(item, "condition"))
			if condName == "and" || condName == "or" || condName == "not" || condName == "" {
				a.walkConditions(cLoc+".conditions", sub)
				if condName != "" {
					continue
				}
			}
		}
		if isInputRef(firstStrVal(item, "condition")) {
			continue
		}
		condName := pyval.Str(firstStrVal(item, "condition"))
		if condName == "device" {
			dom := pyval.Str(firstStrVal(item, "domain"))
			if dom != "" && !isRuntimeHookedDeviceDomain(dom) {
				if reason := deviceAutomationUnsupportedReason(a.daEnv, dom, "condition"); reason != "" {
					a.addConditionIssue(cLoc, "device:"+dom, reason)
				}
			}
			continue
		}
		if _, err := a.eng.Cond.Validate(item); err != nil {
			if msg := unsupportedMessage(err); msg != "" {
				a.addConditionIssue(cLoc, condName, msg)
			}
		}
	}
}

func (a *automAuditor) walkActions(loc string, raw any) {
	for idx, item := range asDictList(raw) {
		aLoc := fmt.Sprintf("%s[%d]", loc, idx)
		switch acv.DetermineAction(item) {
		case acv.ActionDevice:
			dom := pyval.Str(firstStrVal(item, "domain"))
			if dom != "" && !isRuntimeHookedDeviceDomain(dom) {
				if reason := deviceAutomationUnsupportedReason(a.daEnv, dom, "action"); reason != "" {
					a.addActionIssue(aLoc, "device:"+dom, reason)
				} else if _, err := a.daEnv.ValidateAction(item); err != nil {
					if msg := unsupportedMessage(err); msg != "" {
						a.addActionIssue(aLoc, "device:"+dom, msg)
					}
				}
			}
		case acv.ActionCallService:
			svcRaw, ok := item.GetStr("action")
			if !ok {
				svcRaw, ok = item.GetStr("service")
			}
			if !ok {
				continue
			}
			if isInputRef(svcRaw) {
				continue
			}
			svc := pyval.Str(svcRaw)
			if svc == "" || template.IsTemplateString(svc) {
				continue
			}
			if reason := a.unsupportedServiceReason(svc); reason != "" {
				a.addActionIssue(aLoc, svc, reason)
			}
		case acv.ActionCondition:
			a.walkConditions(aLoc, item)
		case acv.ActionSequence:
			if sub, ok := item.GetStr("sequence"); ok {
				a.walkActions(aLoc+".sequence", sub)
			}
		case acv.ActionParallel:
			if sub, ok := item.GetStr("parallel"); ok {
				a.walkActions(aLoc+".parallel", sub)
			}
		case acv.ActionIf:
			if sub, ok := item.GetStr("if"); ok {
				a.walkConditions(aLoc+".if", sub)
			}
			if sub, ok := item.GetStr("then"); ok {
				a.walkActions(aLoc+".then", sub)
			}
			if sub, ok := item.GetStr("else"); ok {
				a.walkActions(aLoc+".else", sub)
			}
		case acv.ActionChoose:
			if branches, ok := item.GetStr("choose"); ok {
				for bi, b := range asDictList(branches) {
					bLoc := fmt.Sprintf("%s.choose[%d]", aLoc, bi)
					if conds, ok := b.GetStr("conditions"); ok {
						a.walkConditions(bLoc+".conditions", conds)
					}
					if seq, ok := b.GetStr("sequence"); ok {
						a.walkActions(bLoc+".sequence", seq)
					}
				}
			}
			if defSeq, ok := item.GetStr("default"); ok {
				a.walkActions(aLoc+".default", defSeq)
			}
		case acv.ActionRepeat:
			if repRaw, ok := item.GetStr("repeat"); ok {
				if repDict, ok := repRaw.(*pyval.Dict); ok {
					for _, ck := range []string{"while", "until"} {
						if conds, ok := repDict.GetStr(ck); ok {
							a.walkConditions(aLoc+".repeat."+ck, conds)
						}
					}
					if seq, ok := repDict.GetStr("sequence"); ok {
						a.walkActions(aLoc+".repeat.sequence", seq)
					}
				}
			}
		case acv.ActionWaitForTrigger:
			if sub, ok := item.GetStr("wait_for_trigger"); ok {
				a.walkTriggers(aLoc+".wait_for_trigger", sub)
			}
		}
	}
}

func (a *automAuditor) unsupportedServiceReason(svc string) string {
	dom, name, ok := strings.Cut(svc, ".")
	if !ok || dom == "" {
		return ""
	}
	if dom == "notify" {
		if name == "" || name == "persistent_notification" || name == "send_message" || name == "notify" ||
			strings.HasPrefix(name, "mobile_app_") {
			return ""
		}
		if a.entities != nil && a.entities.Get("notify."+name) != nil {
			return ""
		}
		return fmt.Sprintf("notify service %q is not from mobile_app, mqtt, or an entity notify platform", svc)
	}
	if supportedYAMLIntegrations[dom] || supportedConfigEntryDomains[dom] || platforms.Domains[dom] != nil {
		return ""
	}
	return fmt.Sprintf("service domain %q is not supported by hago", dom)
}

func (a *automAuditor) addTriggerIssue(loc, spec, reason string) {
	a.rep.UnsupportedTriggers = append(a.rep.UnsupportedTriggers, UnsupportedAutomItem{
		Location: loc, Kind: "trigger", Specifier: spec, Reason: reason,
	})
}

func (a *automAuditor) addConditionIssue(loc, spec, reason string) {
	a.rep.UnsupportedConditions = append(a.rep.UnsupportedConditions, UnsupportedAutomItem{
		Location: loc, Kind: "condition", Specifier: spec, Reason: reason,
	})
}

func (a *automAuditor) addActionIssue(loc, spec, reason string) {
	a.rep.UnsupportedActions = append(a.rep.UnsupportedActions, UnsupportedAutomItem{
		Location: loc, Kind: "action", Specifier: spec, Reason: reason,
	})
}

func isRuntimeHookedDeviceDomain(dom string) bool {
	return dom == "zwave_js" || dom == "mobile_app" || dom == "mqtt"
}

func deviceAutomationUnsupportedReason(da *deviceautomation.Env, dom, kind string) string {
	// Validate minimal config only to check whether the domain itself is
	// supported by hago ("hago does not support ..." or "Integration ... not found").
	probe := pyval.DictOf("domain", dom, "device_id", "__probe__", "type", "__probe__")
	var err error
	switch kind {
	case "trigger":
		_, err = da.ValidateTrigger(probe)
	case "condition":
		_, err = da.ValidateCondition(probe)
	case "action":
		_, err = da.ValidateAction(probe)
	}
	if err == nil {
		return ""
	}
	if msg := unsupportedMessage(err); msg != "" {
		return msg
	}
	if strings.Contains(err.Error(), "not found") ||
		(!supportedYAMLIntegrations[dom] && !supportedConfigEntryDomains[dom] && platforms.Domains[dom] == nil) {
		return err.Error()
	}
	return ""
}

func unsupportedMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if strings.Contains(msg, "hago does not support") {
		return msg
	}
	return ""
}

func asDictList(v any) []*pyval.Dict {
	switch x := v.(type) {
	case *pyval.Dict:
		return []*pyval.Dict{x}
	case *pyval.List:
		out := make([]*pyval.Dict, 0, len(x.Items))
		for _, it := range x.Items {
			if d, ok := it.(*pyval.Dict); ok {
				out = append(out, d)
			}
		}
		return out
	}
	return nil
}

func firstStrVal(d *pyval.Dict, key string) any {
	v, _ := d.GetStr(key)
	return v
}

func isInputRef(v any) bool {
	switch v.(type) {
	case hayaml.InputRef, *hayaml.InputRef:
		return true
	}
	return false
}
