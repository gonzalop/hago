// Package switchasx implements Home Assistant's switch_as_x helper integration,
// wrapping a switch entity as a cover, fan, light, lock, siren, or valve.
package switchasx

import (
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/components/valve"
)

// Domain is the Home Assistant domain for Switch as X.
const Domain = "switch_as_x"

// Config option keys for switch_as_x.
const (
	ConfEntityID     = "entity_id"
	ConfInvert       = "invert"
	ConfTargetDomain = "target_domain"
)

// TargetDomainOptions are the target entity domains supported by switch_as_x.
var TargetDomainOptions = []string{
	cover.Domain,
	fan.Domain,
	light.Domain,
	lock.Domain,
	siren.Domain,
	valve.Domain,
}
