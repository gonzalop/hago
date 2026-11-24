// Package sidecar mirrors integrations, devices, entities, and state from an
// upstream Home Assistant Core instance into hago over WS and REST.
package sidecar

import (
	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the integration's domain.
const Domain = "sidecar"

// Title is the default config entry title.
const Title = "Home Assistant Sidecar"

// ConfigFlowVersion and ConfigFlowMinorVersion match the stored entry schema.
const (
	ConfigFlowVersion      = 1
	ConfigFlowMinorVersion = 1
)

// Config entry and YAML configuration keys.
const (
	ConfURL            = "url"
	ConfToken          = "token"
	ConfVerifySSL      = "verify_ssl"
	ConfIncludeDomains = "include_domains"
	ConfExcludeDomains = "exclude_domains"
	ConfForwardEvents  = "forward_events"
)

var strListSchema = schema.All(schema.EnsureList, schema.ListOf(schema.Str))

func validateURLValue(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("expected string")
	}
	if _, _, err := client.NormalizeURLs(s); err != nil {
		return nil, schema.Errorf(err.Error())
	}
	return s, nil
}

var sectionSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required(ConfURL), schema.All(schema.Str, validateURLValue)),
	schema.F(schema.Required(ConfToken), schema.All(schema.Str, schema.Length(1, -1))),
	schema.F(schema.Default(ConfVerifySSL, true), schema.Boolean),
	schema.F(schema.Optional(ConfIncludeDomains), strListSchema),
	schema.F(schema.Optional(ConfExcludeDomains), strListSchema),
	schema.F(schema.Optional(ConfForwardEvents), strListSchema),
)

// HasConfig reports whether configuration.yaml has a sidecar: section.
func HasConfig(c *config.Config) bool {
	if c == nil || c.Data == nil {
		return false
	}
	_, ok := c.Data.GetStr(Domain)
	return ok
}

// ConfigSchema validates the sidecar: section of configuration.yaml,
// returning {} when the section is absent.
func ConfigSchema(c any) (any, error) {
	d, ok := c.(*pyval.Dict)
	if !ok || d == nil {
		return pyval.NewDict(), nil
	}
	sec, ok := d.GetStr(Domain)
	if !ok {
		return pyval.NewDict(), nil
	}
	out, err := sectionSchema.Validate(sec)
	if err != nil {
		return nil, schema.Prepend(err, Domain)
	}
	return out, nil
}
