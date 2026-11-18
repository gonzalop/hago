// Package repairs is the repairs component's websocket API over the
// issue registry.
package repairs

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "repairs"

func nullable[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func dictOrNone(d *pyval.Dict) any {
	if d == nil {
		return nil
	}
	return d
}

// Setup registers repairs/list_issues, ignore_issue and get_issue_data.
//
// shortcut: repair flows (fixable issues) come with data entry flows in
// stage 4; issues of disabled config entries are hidden there too.
func Setup(issues *registry.IssueRegistry, ws *wsapi.API) {
	str := schema.Str
	ws.Register(&wsapi.Command{Type: "repairs/list_issues", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		out := pyval.NewList()
		for _, is := range issues.List() {
			if !is.Active {
				continue
			}
			out.Items = append(out.Items, pyval.DictOf(
				"breaks_in_ha_version", nullable(is.BreaksInHAVersion), "created", core.IsoFormat(is.Created),
				"dismissed_version", nullable(is.DismissedVersion), "ignored", is.DismissedVersion != nil,
				"domain", is.Domain, "is_fixable", nullable(is.IsFixable), "issue_domain", nullable(is.IssueDomain),
				"issue_id", is.IssueID, "learn_more_url", nullable(is.LearnMoreURL), "severity", nullable(is.Severity),
				"translation_key", nullable(is.TranslationKey), "translation_placeholders", dictOrNone(is.TranslationPlaceholders),
			))
		}
		c.SendResult(m.ID, pyval.DictOf("issues", out))
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "repairs/ignore_issue", Fields: []schema.Field{
		schema.F(schema.Required("domain"), str), schema.F(schema.Required("issue_id"), str),
		schema.F(schema.Required("ignore"), schema.Bool),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		if issues.Get(m.Str("domain"), m.Str("issue_id")) == nil {
			c.SendError(m.ID, "unknown_issue", "Issue '"+m.Str("issue_id")+"' not found")
			return nil
		}
		if _, err := issues.Ignore(m.Str("domain"), m.Str("issue_id"), m.Get("ignore").(bool)); err != nil {
			return err
		}
		c.SendResult(m.ID, nil)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "repairs/get_issue_data", Fields: []schema.Field{
		schema.F(schema.Required("domain"), str), schema.F(schema.Required("issue_id"), str),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		is := issues.Get(m.Str("domain"), m.Str("issue_id"))
		if is == nil {
			c.SendError(m.ID, "unknown_issue", "Issue '"+m.Str("issue_id")+"' not found")
			return nil
		}
		c.SendResult(m.ID, pyval.DictOf("issue_data", dictOrNone(is.Data)))
		return nil
	}})
}
