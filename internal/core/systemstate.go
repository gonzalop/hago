package core

import (
	"slices"

	"github.com/gonzalop/hago/internal/pyval"
)

// SystemState snapshots the pending restart and host reboot state of the
// running instance (helpers/system_state.py).
type SystemState struct {
	RestartSources          []string
	RestartDismissedSources []string
	HostRebootRequired      bool
	HostRebootDismissed     bool
}

// RestartRequired reports whether Home Assistant needs a restart.
func (s SystemState) RestartRequired() bool {
	return len(s.RestartSources) > 0
}

// RestartDismissed reports whether all pending restart sources have been dismissed.
func (s SystemState) RestartDismissed() bool {
	if !s.RestartRequired() {
		return false
	}
	for _, src := range s.RestartSources {
		if !slices.Contains(s.RestartDismissedSources, src) {
			return false
		}
	}
	return true
}

// AsDict returns the JSON-serializable representation of the system state.
func (s SystemState) AsDict() *pyval.Dict {
	sources := make([]any, len(s.RestartSources))
	for i, src := range s.RestartSources {
		sources[i] = src
	}
	return pyval.DictOf(
		"home_assistant_restart_dismissed", s.RestartDismissed(),
		"home_assistant_restart_required", s.RestartRequired(),
		"home_assistant_restart_sources", pyval.NewList(sources...),
		"host_reboot_dismissed", s.HostRebootDismissed,
		"host_reboot_required", s.HostRebootRequired,
	)
}

func (s SystemState) clone() SystemState {
	return SystemState{
		RestartSources:          slices.Clone(s.RestartSources),
		RestartDismissedSources: slices.Clone(s.RestartDismissedSources),
		HostRebootRequired:      s.HostRebootRequired,
		HostRebootDismissed:     s.HostRebootDismissed,
	}
}

// SystemState returns a snapshot of the pending restart and reboot state.
func (h *Hass) SystemState() SystemState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sysState.clone()
}

// SubscribeSystemState invokes fn whenever SystemState changes and returns an
// unsubscribe function.
func (h *Hass) SubscribeSystemState(fn func(SystemState)) func() {
	h.mu.Lock()
	p := &fn
	h.sysSubs = append(h.sysSubs, p)
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		h.sysSubs = slices.DeleteFunc(h.sysSubs, func(x *func(SystemState)) bool { return x == p })
		h.mu.Unlock()
	}
}

func (h *Hass) notifySystemStateLocked() {
	st := h.sysState.clone()
	subs := slices.Clone(h.sysSubs)
	h.mu.Unlock()
	for _, p := range subs {
		(*p)(st)
	}
}

// SetRestartRequired records that domain requires a Home Assistant restart.
func (h *Hass) SetRestartRequired(domain string) {
	h.mu.Lock()
	if slices.Contains(h.sysState.RestartSources, domain) {
		h.mu.Unlock()
		return
	}
	h.sysState.RestartSources = append(slices.Clone(h.sysState.RestartSources), domain)
	slices.Sort(h.sysState.RestartSources)
	h.notifySystemStateLocked()
}

// SetHostRebootRequired sets whether the host needs a reboot.
func (h *Hass) SetHostRebootRequired(required bool) {
	h.mu.Lock()
	if h.sysState.HostRebootRequired == required {
		h.mu.Unlock()
		return
	}
	h.sysState.HostRebootRequired = required
	h.sysState.HostRebootDismissed = h.sysState.HostRebootDismissed && required
	h.notifySystemStateLocked()
}

// DismissSystemState hides currently pending restart and reboot prompts until
// something new asks.
func (h *Hass) DismissSystemState() {
	h.mu.Lock()
	if slices.Equal(h.sysState.RestartDismissedSources, h.sysState.RestartSources) &&
		h.sysState.HostRebootDismissed == h.sysState.HostRebootRequired {
		h.mu.Unlock()
		return
	}
	h.sysState.RestartDismissedSources = slices.Clone(h.sysState.RestartSources)
	h.sysState.HostRebootDismissed = h.sysState.HostRebootRequired
	h.notifySystemStateLocked()
}
