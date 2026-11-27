package core

import (
	"cmp"
	"errors"
	"log/slog"
	"maps"
	"slices"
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
	// added is the insertion order of states (the order of HA's states
	// dict); seq numbers it.
	added map[string]uint64
	seq   uint64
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
		added:        map[string]uint64{},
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

// All returns all states, or those of the given domains domain by domain,
// in the order they were added (async_all).
func (sm *StateMachine) All(domains ...string) []*State {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	byAdded := func(m map[string]*State) []*State {
		out := slices.Collect(maps.Values(m))
		slices.SortFunc(out, func(a, b *State) int { return cmp.Compare(sm.added[a.EntityID], sm.added[b.EntityID]) })
		return out
	}
	if len(domains) == 0 {
		return byAdded(sm.states)
	}
	var out []*State
	for _, d := range domains {
		out = append(out, byAdded(sm.byDomain[strings.ToLower(d)])...)
	}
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
	delete(sm.added, entityID)
	delete(sm.byDomain[old.Domain], entityID)
	if len(sm.byDomain[old.Domain]) == 0 {
		delete(sm.byDomain, old.Domain)
	}
	data := pyval.DictOf("entity_id", entityID, "old_state", old.expire(), "new_state", nil)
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
	// Unrecorded is state_info's unrecorded_attributes (State.Unrecorded).
	Unrecorded []string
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
		sm.enqueueAt(EventStateReported, data, ctx, now)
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
	st.Unrecorded = o.Unrecorded
	if _, ok := sm.added[entityID]; !ok {
		sm.seq++
		sm.added[entityID] = sm.seq
	}
	sm.states[entityID] = st
	if sm.byDomain[st.Domain] == nil {
		sm.byDomain[st.Domain] = map[string]*State{}
	}
	sm.byDomain[st.Domain][entityID] = st
	var oldV any
	if old != nil {
		oldV = old.expire()
	}
	data := pyval.DictOf("entity_id", entityID, "old_state", oldV, "new_state", st)
	sm.enqueueAt(EventStateChanged, data, ctx, now)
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

// enqueueAt fires at the write's time, as async_set_internal passes its
// timestamp as time_fired.
func (sm *StateMachine) enqueueAt(typ string, data *pyval.Dict, ctx *Context, at time.Time) {
	sm.bus.enqueueAt(typ, data, OriginLocal, ctx, at)
}

func (sm *StateMachine) flush() { sm.bus.drain() }
