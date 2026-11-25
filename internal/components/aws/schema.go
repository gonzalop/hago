package aws

import (
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Configuration keys matching homeassistant/components/aws/const.py.
const (
	ConfAccessKeyID     = "aws_access_key_id"
	ConfContext         = "context"
	ConfCredentialName  = "credential_name"
	ConfCredentials     = "credentials"
	ConfName            = "name"
	ConfNotify          = "notify"
	ConfProfileName     = "profile_name"
	ConfRegion          = "region_name"
	ConfSecretAccessKey = "aws_secret_access_key"
	ConfService         = "service"
	ConfValidate        = "validate"

	attrCredentials = "credentials"
)

// Supported AWS notify services.
const (
	ServiceLambda = "lambda"
	ServiceSNS    = "sns"
	ServiceSQS    = "sqs"
	ServiceEvents = "events"
)

// CredentialSchema mirrors AWS_CREDENTIAL_SCHEMA.
var CredentialSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required(ConfName), schema.String),
	schema.F(schema.Inclusive(ConfAccessKeyID, attrCredentials), schema.String),
	schema.F(schema.Inclusive(ConfSecretAccessKey, attrCredentials), schema.String),
	schema.F(schema.Exclusive(ConfProfileName, attrCredentials), schema.String),
	schema.F(schema.Default(ConfValidate, true), schema.Boolean),
)

// NotifyPlatformSchema mirrors NOTIFY_PLATFORM_SCHEMA.
var NotifyPlatformSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional(ConfName), schema.String),
	schema.F(schema.Required(ConfService), schema.All(
		schema.String,
		schema.Lower,
		schema.In(ServiceLambda, ServiceSNS, ServiceSQS, ServiceEvents),
	)),
	schema.F(schema.Required(ConfRegion), schema.All(schema.String, schema.Lower)),
	schema.F(schema.Inclusive(ConfAccessKeyID, attrCredentials), schema.String),
	schema.F(schema.Inclusive(ConfSecretAccessKey, attrCredentials), schema.String),
	schema.F(schema.Exclusive(ConfProfileName, attrCredentials), schema.String),
	schema.F(schema.Exclusive(ConfCredentialName, attrCredentials), schema.String),
	schema.F(schema.Optional(ConfContext), schema.Mapping),
)

// SectionSchema mirrors the aws: mapping inside CONFIG_SCHEMA.
var SectionSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional(ConfCredentials), schema.All(schema.EnsureList, schema.ListOf(CredentialSchema.Validate))),
	schema.F(schema.Optional(ConfNotify), schema.All(schema.EnsureList, schema.ListOf(NotifyPlatformSchema.Validate))),
)

// ConfigSchema mirrors CONFIG_SCHEMA.
var ConfigSchema = schema.NewDict(schema.AllowExtra,
	schema.F(schema.Optional(Domain), SectionSchema.Validate),
)

// Check validates the aws: section for internal/checkconfig.
func Check(c *config.Config) (any, error) {
	v, err := ConfigSchema.Validate(c.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	sec, _ := d.GetStr(Domain)
	return sec, nil
}
