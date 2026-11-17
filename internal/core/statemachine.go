package core

import (
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/pyval"
)

// StateMachine tracks entity states.
type StateMachine struct {
	bus   *Bus
	clock Clock
	log   *slog.Logger

	mu           sync.RWMutex
	states       map[string]*State
	byDomain     map[string]map[string]*State
	reservations map[string]bool
}

// NewStateMachine returns an empty state machine that fires on bus.
func NewStateMachine(bus *Bus, clock Clock, log *slog.Logger) *StateMachine {
	if clock == nil {
		clock = SystemClock
	}
	if log == nil {
		log = slog.Default()
	}
	return &StateMachine{
		bus: bus, clock: clock, log: log,
		states:       map[string]*State{},
		byDomain:     map[string]map[string]*State{},
		reservations: map[string]bool{},
	}
}

// Get returns the state of entityID (case-insensitive), or nil.
func (sm *StateMachine) Get(entityID string) *State {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if s, ok := sm.states[entityID]; ok {
		return s
	}
	return sm.states[strings.ToLower(entityID)]
}

// IsState reports whether entityID exists and has the given state.
func (sm *StateMachine) IsState(entityID, state string) bool {
	s := sm.Get(entityID)
	return s != nil && s.State == state
}

// All returns all states, or those of the given domains, sorted by
// entity id for deterministic output.
func (sm *StateMachine) All(domains ...string) []*State {
	sm.mu.RLock()
	var out []*State
	if len(domains) == 0 {
		out = make([]*State, 0, len(sm.states))
		for _, s := range sm.states {
			out = append(out, s)
		}
	} else {
		for _, d := range domains {
			for _, s := range sm.byDomain[strings.ToLower(d)] {
				out = append(out, s)
			}
		}
	}
	sm.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].EntityID < out[j].EntityID })
	return out
}

// EntityIDs returns the tracked entity ids, optionally filtered by domain.
func (sm *StateMachine) EntityIDs(domains ...string) []string {
	states := sm.All(domains...)
	out := make([]string, len(states))
	for i, s := range states {
		out[i] = s.EntityID
	}
	return out
}

// Count returns the number of states, optionally filtered by domain.
func (sm *StateMachine) Count(domains ...string) int {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if len(domains) == 0 {
		return len(sm.states)
	}
	n := 0
	for _, d := range domains {
		n += len(sm.byDomain[strings.ToLower(d)])
	}
	return n
}

// Available reports whether entityID is neither set nor reserved.
func (sm *StateMachine) Available(entityID string) bool {
	entityID = strings.ToLower(entityID)
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	_, set := sm.states[entityID]
	return !set && !sm.reservations[entityID]
}

// ErrAlreadyReserved is returned by Reserve for ids in use.
var ErrAlreadyReserved = errors.New("async_reserve must not be called once the state is in the state machine.")

// Reserve reserves entityID for an entity being added, without an event.
func (sm *StateMachine) Reserve(entityID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if _, set := sm.states[entityID]; set || sm.reservations[entityID] {
		return ErrAlreadyReserved
	}
	sm.reservations[entityID] = true
	return nil
}

// Remove removes a state and fires state_changed with new_state None.
func (sm *StateMachine) Remove(entityID string, ctx *Context) bool {
	entityID = strings.ToLower(entityID)
	sm.mu.Lock()
	old, ok := sm.states[entityID]
	delete(sm.reservations, entityID)
	if !ok {
		sm.mu.Unlock()
		return false
	}
	delete(sm.states, entityID)
	delete(sm.byDomain[old.Domain], entityID)
	if len(sm.byDomain[old.Domain]) == 0 {
		delete(sm.byDomain, old.Domain)
	}
	data := pyval.DictOf("entity_id", entityID, "old_state", old, "new_state", nil)
	sm.enqueue(EventStateChanged, data, ctx)
	sm.mu.Unlock()
	sm.flush()
	return true
}

// SetOptions are the optional arguments of StateMachine.Set.
type SetOptions struct {
	ForceUpdate bool
	Context     *Context
	// Time overrides the write time (HA's timestamp argument).
	Time time.Time
}

// Set writes a state, firing state_changed, or state_reported when neither
// the state nor the attributes changed.
func (sm *StateMachine) Set(entityID, state string, attrs *pyval.Dict, o SetOptions) error {
	if n := utf8.RuneCountInString(state); n > MaxLengthState {
		return &InvalidStateError{Len: n}
	}
	return sm.setInternal(strings.ToLower(entityID), state, attrs, o)
}

func (sm *StateMachine) setInternal(entityID, newState string, attrs *pyval.Dict, o SetOptions) error {
	if attrs == nil {
		attrs = pyval.NewDict()
	}
	now := o.Time
	if now.IsZero() {
		now = sm.clock.Now()
	}
	ctx := o.Context
	if ctx == nil {
		ctx = contextAt(now)
	}
	sm.mu.Lock()
	old := sm.states[entityID]
	sameState, sameAttr := false, false
	var lastChanged time.Time
	if old != nil {
		sameState = old.State == newState && !o.ForceUpdate
		sameAttr = pyval.Equal(old.Attributes, attrs)
		if sameState {
			lastChanged = old.LastChanged
		}
	}
	if sameState && sameAttr {
		oldReported := old.LastReported()
		old.lastReported.Store(now.UnixMicro())
		data := pyval.DictOf("entity_id", entityID, "last_reported", now, "old_last_reported", oldReported, "new_state", old)
		sm.enqueueAt(EventStateReported, data, ctx)
		sm.mu.Unlock()
		sm.flush()
		return nil
	}
	if sameAttr {
		attrs = old.Attributes
	}
	if !sameState && utf8.RuneCountInString(newState) > MaxLengthState {
		sm.log.Error("State is longer than the maximum, falling back to unknown", "state", newState, "entity_id", entityID, "max", MaxLengthState)
		newState = StateUnknown
	}
	st, err := NewState(entityID, newState, attrs, lastChanged, now, now, ctx, now)
	if err != nil {
		sm.mu.Unlock()
		return err
	}
	sm.states[entityID] = st
	if sm.byDomain[st.Domain] == nil {
		sm.byDomain[st.Domain] = map[string]*State{}
	}
	sm.byDomain[st.Domain][entityID] = st
	var oldV any
	if old != nil {
		oldV = old
	}
	data := pyval.DictOf("entity_id", entityID, "old_state", oldV, "new_state", st)
	sm.enqueueAt(EventStateChanged, data, ctx)
	sm.mu.Unlock()
	sm.flush()
	return nil
}

// enqueue and enqueueAt queue the event while sm.mu is held, so events are
// ordered like the writes that caused them; flush dispatches after the
// lock is released.
func (sm *StateMachine) enqueue(typ string, data *pyval.Dict, ctx *Context) {
	sm.bus.enqueue(typ, data, OriginLocal, ctx)
}

func (sm *StateMachine) enqueueAt(typ string, data *pyval.Dict, ctx *Context) {
	sm.bus.enqueue(typ, data, OriginLocal, ctx)
}

func (sm *StateMachine) flush() { sm.bus.drain() }
