package script

import (
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/pyval"
)

// chain is a collections.ChainMap: lookups go through the maps in order.
type chain []*pyval.Dict

func (c chain) get(key string) (any, bool) {
	for _, m := range c {
		if v, ok := m.GetStr(key); ok {
			return v, true
		}
	}
	return nil, false
}

// newChild is ChainMap.new_child(m).
func (c chain) newChild(m *pyval.Dict) chain { return append(chain{m}, c...) }

// dict flattens the chain in ChainMap iteration order (keys of the last
// map first) with the nearest values.
func (c chain) dict() *pyval.Dict {
	out := pyval.NewDict()
	for _, v := range slices.Backward(c) {
		for j := range v.Len() {
			k, _ := v.At(j)
			if _, ok := out.Get(k); !ok {
				_ = out.Set(k, nil)
			}
		}
	}
	for j := range out.Len() {
		k, _ := out.At(j)
		v, _ := c.get(k.(string))
		_ = out.Set(k, v)
	}
	return out
}

// parallelData is _ParallelData.
type parallelData struct {
	protected        *pyval.Dict
	outerScopeWrites *pyval.Dict
}

// Variables is ScriptRunVariables: the scopes of a run. Each scope may
// define locals; assignment goes to the nearest scope defining the
// variable, else to the top level. Parallel sequences protect "wait".
// The scopes of a run share a lock: parallel branches run on their own
// goroutines.
type Variables struct {
	mu               *sync.Mutex
	previous, parent *Variables
	local            *pyval.Dict
	parallel         *parallelData
	nonParallel      chain
	full             chain
}

// NewVariables is ScriptRunVariables.create_top_level.
func NewVariables(initial *pyval.Dict) *Variables {
	local := pyval.NewDict()
	v := &Variables{mu: &sync.Mutex{}, local: local, nonParallel: chain{local}, full: chain{local}}
	if initial != nil {
		for i := range initial.Len() {
			k, x := initial.At(i)
			v.Set(k.(string), x)
		}
	}
	return v
}

// EnterScope is enter_scope.
func (v *Variables) EnterScope(parallel bool) *Variables {
	v.mu.Lock()
	defer v.mu.Unlock()
	parent := v
	if v.local == nil && v.parallel == nil {
		parent = v.parent
	}
	n := &Variables{mu: v.mu, previous: v, parent: parent, nonParallel: v.nonParallel, full: v.full}
	if parallel {
		pd := &parallelData{protected: pyval.NewDict(), outerScopeWrites: pyval.NewDict()}
		n.parallel = pd
		n.nonParallel = chain{pd.protected, pd.outerScopeWrites}
		n.full = v.full.newChild(pd.protected)
	}
	return n
}

// ExitScope is exit_scope.
func (v *Variables) ExitScope() *Variables {
	if v.previous == nil {
		panic("Cannot exit top-level scope")
	}
	return v.previous
}

// Get looks a variable up in the full scope.
func (v *Variables) Get(key string) (any, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.full.get(key)
}

// Set assigns a variable (__setitem__).
func (v *Variables) Set(key string, value any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.assign(key, value, false)
}

// AssignParallelProtected is assign_parallel_protected.
func (v *Variables) AssignParallelProtected(key string, value any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.assign(key, value, true)
}

// SetIn sets d[key], d being a value held in the variables.
func (v *Variables) SetIn(d *pyval.Dict, key string, value any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	_ = d.Set(key, value)
}

func (v *Variables) assign(key string, value any, protected bool) {
	if v.local != nil {
		if _, ok := v.local.GetStr(key); ok {
			_ = v.local.Set(key, value)
			return
		}
	}
	if v.parent == nil {
		_ = v.local.Set(key, value)
		return
	}
	if v.parallel != nil {
		if protected {
			_ = v.parallel.protected.Set(key, value)
			return
		}
		v.parallel.protected.Delete(key)
		_ = v.parallel.outerScopeWrites.Set(key, value)
	}
	v.parent.assign(key, value, protected)
}

// DefineLocal is define_local.
func (v *Variables) DefineLocal(key string, value any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.local == nil {
		v.local = pyval.NewDict()
		v.nonParallel = v.nonParallel.newChild(v.local)
		v.full = v.full.newChild(v.local)
	}
	_ = v.local.Set(key, value)
}

// Update sets each variable of d.
func (v *Variables) Update(d *pyval.Dict) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range d.Len() {
		k, x := d.At(i)
		v.assign(k.(string), x, false)
	}
}

// Full returns the full scope (the run's variables, data).
func (v *Variables) Full() *pyval.Dict {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.full.dict()
}

// Map returns the full scope as template variables.
func (v *Variables) Map() map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	m := map[string]any{}
	for _, d := range slices.Backward(v.full) {
		for j := range d.Len() {
			k, x := d.At(j)
			m[k.(string)] = x
		}
	}
	return m
}

// NonParallel returns non_parallel_scope.
func (v *Variables) NonParallel() *pyval.Dict {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.nonParallel.dict()
}

// Local returns local_scope.
func (v *Variables) Local() *pyval.Dict {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.local == nil {
		return pyval.NewDict()
	}
	return v.local
}
