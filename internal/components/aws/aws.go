// Package aws implements Home Assistant's AWS notify integration
// (homeassistant/components/aws), supporting SNS, SQS, Lambda, and EventBridge
// notifications signed with pure-Go AWS Signature Version 4.
//
// shortcut: AWS CLI ~/.aws/credentials profile_name loading and startup IAM
// GetUser credential validation (validate: true) are not implemented; inline
// or named aws_access_key_id / aws_secret_access_key credentials are used.
package aws

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the aws integration domain.
const Domain = "aws"

// Options configures Setup.
type Options struct {
	Hass        *core.Hass
	Config      *config.Config
	HTTPClient  *http.Client
	EndpointURL func(service, region string) string // optional override for tests
	Now         func() time.Time                    // optional clock override for tests
	Offline     bool
	Log         *slog.Logger
}

// Integration holds the registered AWS notify services.
type Integration struct {
	hass     *core.Hass
	services []string
}

// HasConfig reports whether configuration.yaml contains an aws: section.
func HasConfig(cfg *config.Config) bool {
	if cfg == nil || cfg.Data == nil {
		return false
	}
	_, ok := cfg.Data.GetStr(Domain)
	return ok
}

// Setup validates the aws: YAML section and registers notify.<name> services.
func Setup(o Options) (*Integration, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: defaultTimeout}
	}
	if !HasConfig(o.Config) {
		return &Integration{hass: o.Hass}, nil
	}

	raw, err := ConfigSchema.Validate(o.Config.Data)
	if err != nil {
		return nil, fmt.Errorf("aws: invalid config: %w", err)
	}
	top, _ := raw.(*pyval.Dict)
	secRaw, ok := top.GetStr(Domain)
	if !ok || secRaw == nil {
		return &Integration{hass: o.Hass}, nil
	}
	sec, ok := secRaw.(*pyval.Dict)
	if !ok {
		return nil, fmt.Errorf("aws: expected mapping for %s", Domain)
	}

	namedCreds := map[string]credentials{}
	var firstCred *credentials
	if credsRaw, ok := sec.GetStr(ConfCredentials); ok && credsRaw != nil {
		for _, item := range toSlice(credsRaw) {
			cd, ok := item.(*pyval.Dict)
			if !ok {
				continue
			}
			name := dictStr(cd, ConfName)
			if prof := dictStr(cd, ConfProfileName); prof != "" {
				o.Log.Warn("aws: profile_name credentials are not supported; use aws_access_key_id/aws_secret_access_key",
					"credential", name, "profile", prof)
				continue
			}
			ak := dictStr(cd, ConfAccessKeyID)
			sk := dictStr(cd, ConfSecretAccessKey)
			if ak == "" || sk == "" {
				continue
			}
			c := credentials{accessKeyID: ak, secretAccessKey: sk}
			namedCreds[name] = c
			if firstCred == nil {
				cp := c
				firstCred = &cp
			}
		}
	}

	in := &Integration{hass: o.Hass}
	notifyRaw, ok := sec.GetStr(ConfNotify)
	if !ok || notifyRaw == nil {
		return in, nil
	}

	for _, item := range toSlice(notifyRaw) {
		nd, ok := item.(*pyval.Dict)
		if !ok {
			continue
		}
		service := dictStr(nd, ConfService)
		region := dictStr(nd, ConfRegion)
		rawName := dictStr(nd, ConfName)
		if rawName == "" {
			rawName = Domain
		}
		svcName := slug.Slugify(rawName, "_")
		if svcName == "" {
			svcName = Domain
		}

		creds, ok := resolveCredentials(nd, namedCreds, firstCred, o.Log, svcName)
		if !ok {
			continue
		}

		var ctxB64 string
		if service == ServiceLambda {
			var custom map[string]any
			if cv, ok := nd.GetStr(ConfContext); ok && cv != nil {
				if m, ok := pyvalToGo(cv).(map[string]any); ok {
					custom = m
				}
			}
			ctxB64, err = encodeLambdaContext(custom)
			if err != nil {
				return nil, fmt.Errorf("aws: encode lambda context for %s: %w", svcName, err)
			}
		}

		sender := &serviceSender{
			service:     service,
			region:      region,
			creds:       creds,
			contextB64:  ctxB64,
			httpClient:  o.HTTPClient,
			endpointURL: o.EndpointURL,
			now:         o.Now,
			log:         o.Log,
			offline:     o.Offline,
		}

		name := svcName
		o.Hass.Services.Register(notify.Domain, name, &core.Service{
			Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
				v, err := notify.ServiceSchema.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				return nil, sender.send(ctx, parseNotifyCall(call.Data))
			},
		})
		o.Hass.Services.SetDescription(notify.Domain, name, legacyNotifyDescription(name))
		in.services = append(in.services, name)
	}

	return in, nil
}

// Stop unregisters the AWS notify services.
func (in *Integration) Stop() {
	if in == nil || in.hass == nil {
		return
	}
	for _, svc := range in.services {
		in.hass.Services.Remove(notify.Domain, svc)
	}
	in.services = nil
}

func resolveCredentials(nd *pyval.Dict, named map[string]credentials, first *credentials, log *slog.Logger, svcName string) (credentials, bool) {
	if ak, sk := dictStr(nd, ConfAccessKeyID), dictStr(nd, ConfSecretAccessKey); ak != "" && sk != "" {
		return credentials{accessKeyID: ak, secretAccessKey: sk}, true
	}
	if prof := dictStr(nd, ConfProfileName); prof != "" {
		log.Error("aws: profile_name is not supported; configure aws_access_key_id and aws_secret_access_key",
			"notify", svcName, "profile", prof)
		return credentials{}, false
	}
	if credName := dictStr(nd, ConfCredentialName); credName != "" {
		if c, ok := named[credName]; ok {
			return c, true
		}
		log.Error("aws: credential_name not found", "notify", svcName, "credential_name", credName)
		return credentials{}, false
	}
	if first != nil {
		return *first, true
	}
	log.Error("aws: missing credentials for notify service", "notify", svcName)
	return credentials{}, false
}

func parseNotifyCall(data *pyval.Dict) notifyCall {
	var c notifyCall
	if v, ok := data.GetStr(notify.AttrMessage); ok && v != nil {
		c.message = pyval.Str(v)
	}
	if v, ok := data.GetStr(notify.AttrTitle); ok && v != nil {
		s := pyval.Str(v)
		c.title = &s
	}
	if v, ok := data.GetStr(notify.AttrTarget); ok && v != nil {
		for _, item := range toSlice(v) {
			if item != nil {
				c.targets = append(c.targets, pyval.Str(item))
			}
		}
	}
	if v, ok := data.GetStr(notify.AttrData); ok && v != nil {
		if m, ok := pyvalToGo(v).(map[string]any); ok {
			c.data = m
		}
	}
	return c
}

func legacyNotifyDescription(targetName string) *pyval.Dict {
	var fields any = pyval.NewDict()
	if y := wsapi.ServicesYAML(notify.Domain); y != nil {
		if nRaw, ok := y.GetStr(notify.ServiceNotify); ok {
			if nd, ok := nRaw.(*pyval.Dict); ok {
				if f, ok := nd.GetStr("fields"); ok {
					fields = f
				}
			}
		}
	}
	return pyval.DictOf(
		"name", "Send a notification via "+targetName,
		"description", "This notification action is provided by a notification integration or notification group. To change where notifications are sent or which options are available, update that integration or group.",
		"fields", fields,
	)
}

func dictStr(d *pyval.Dict, key string) string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	return pyval.Str(v)
}

func toSlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case *pyval.List:
		return x.Items
	default:
		return nil
	}
}

func pyvalToGo(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case *pyval.Dict:
		out := make(map[string]any, x.Len())
		for i := range x.Len() {
			k, val := x.At(i)
			out[pyval.Str(k)] = pyvalToGo(val)
		}
		return out
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, item := range x.Items {
			out[i] = pyvalToGo(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = pyvalToGo(item)
		}
		return out
	default:
		return x
	}
}
