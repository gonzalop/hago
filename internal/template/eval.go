package template

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// FilterFunc implements a filter: value is the piped input.
type FilterFunc func(r *Renderer, value any, args []any, kwargs []pyval.Kwarg) (any, error)

// TestFunc implements a test (x is name(args)).
type TestFunc func(r *Renderer, value any, args []any, kwargs []pyval.Kwarg) (bool, error)

// Loader returns the source of an importable template (custom_templates).
type Loader func(name string) (src string, ok bool)

// Env is a configured template environment. It is safe for concurrent use
// once configured.
type Env struct {
	// hass is the instance behind the state functions, nil without them.
	hass *Hass
	// Logger receives the undefined-value messages of renders without
	// RenderOptions.Log (HA's template logger); nil drops them.
	Logger  *slog.Logger
	Globals map[string]any
	Filters map[string]FilterFunc
	Tests   map[string]TestFunc
	Loader  Loader
	// Strict makes undefined values fail on rendering, as StrictUndefined.
	Strict bool
	// MaxOutput bounds the rendered size (MAX_TEMPLATE_OUTPUT in HA).
	MaxOutput int
	// UndefinedClass is the Python class name of undefined values, as
	// shown in error messages ("Undefined"; HA uses "LoggingUndefined").
	UndefinedClass string
	// Now and Zone are the clock and DEFAULT_TIME_ZONE of the datetime
	// functions; nil means the system clock and UTC.
	Now  func() time.Time
	Zone func() *pyval.TZInfo

	// notLimited are the globals, filters and tests that limited
	// templates may not use.
	notLimited map[string]bool

	mu    sync.Mutex
	cache map[string]*Template
}

// NewEnv returns an environment with Jinja's built-in globals, filters and
// tests.
func NewEnv() *Env {
	e := &Env{
		Globals:        map[string]any{},
		Filters:        map[string]FilterFunc{},
		Tests:          map[string]TestFunc{},
		MaxOutput:      256 * 1024,
		UndefinedClass: "Undefined",
		notLimited:     map[string]bool{},
		cache:          map[string]*Template{},
	}
	registerBuiltinGlobals(e)
	registerBuiltinFilters(e)
	registerBuiltinTests(e)
	return e
}

// Template is a compiled template.
type Template struct {
	Source string
	body   []Stmt
	env    *Env
}

// Compile parses src. Compiled templates are cached by source.
func (e *Env) Compile(src string) (*Template, error) {
	e.mu.Lock()
	t, ok := e.cache[src]
	e.mu.Unlock()
	if ok {
		return t, nil
	}
	body, err := Parse(src)
	if err != nil {
		return nil, err
	}
	t = &Template{Source: src, body: body, env: e}
	e.mu.Lock()
	if len(e.cache) > 4096 {
		clear(e.cache)
	}
	e.cache[src] = t
	e.mu.Unlock()
	return t, nil
}

// Renderer holds the state of one render. Host functions receive it so they
// can report warnings and record what they accessed.
type Renderer struct {
	env *Env
	// Log receives the messages of undefined values: warnings when they
	// are rendered, iterated or tested, errors when their attributes are
	// read or they are called (LoggingUndefined's log_fn). Strict renders
	// do not log.
	Log func(level slog.Level, msg string)
	// Data is free for host functions.
	Data any
	// Info, when set, collects what the render depended on.
	Info *RenderInfo
	// imports guards against recursive imports.
	imports   map[string]bool
	steps     int
	callDepth int
	strict    bool
	limited   bool
	// deadline, when set, stops the render with TimeoutError.
	deadline time.Time
	source   string
}

// maxSteps bounds the work of a single render; HA instead times renders
// out in a thread.
const (
	maxSteps     = 50_000_000
	maxCallDepth = 128
)

func (r *Renderer) step() error {
	r.steps++
	if r.steps > maxSteps || r.steps%4096 == 0 && !r.deadline.IsZero() && time.Now().After(r.deadline) {
		return pyval.Errorf("TimeoutError", "template rendering took too long")
	}
	return nil
}

type scope struct {
	vars   map[string]any
	parent *scope
	// globals is consulted after the chain is exhausted (root scope only);
	// host functions are bound to r on first use.
	globals map[string]any
	r       *Renderer
}

func newScope(parent *scope) *scope { return &scope{vars: map[string]any{}, parent: parent} }

func (s *scope) lookup(name string) (any, bool) {
	for ; s != nil; s = s.parent {
		if v, ok := s.vars[name]; ok {
			return v, true
		}
		if s.parent == nil && s.globals != nil {
			v, ok := s.globals[name]
			if !ok {
				return nil, false
			}
			switch g := v.(type) {
			case *HostFunc:
				v = &boundFunc{f: g, r: s.r}
			case hostBinder:
				v = g.bind(s.r)
			}
			if s.r.limited && s.r.env.notLimited[name] {
				v = &pyval.Func{Name: name, Fn: func([]any, []pyval.Kwarg) (any, error) { return nil, limitedError(name) }}
			}
			s.vars[name] = v
			return v, true
		}
	}
	return nil, false
}

// control-flow signals.
var (
	errBreak    = errors.New("break")
	errContinue = errors.New("continue")
)

// RenderError wraps a runtime error with the template line.
type RenderError struct {
	Err  error
	Line int
}

func (e *RenderError) Error() string { return e.Err.Error() }

func (e *RenderError) Unwrap() error { return e.Err }

// bindVars binds the host values among vars to r, copying vars only
// when there are any.
func bindVars(vars map[string]any, r *Renderer) map[string]any {
	out, copied := vars, false
	for k, v := range vars {
		if b, ok := v.(hostBinder); ok {
			if !copied {
				out, copied = maps.Clone(vars), true
			}
			out[k] = b.bind(r)
		}
	}
	return out
}

// Render executes the template with vars as the top-level context and
// returns the raw output (not stripped or parsed).
func (t *Template) Render(vars map[string]any, setup func(*Renderer)) (string, error) {
	r := &Renderer{env: t.env, imports: map[string]bool{}, source: t.Source}
	if setup != nil {
		setup(r)
	}
	root := &scope{vars: map[string]any{}, globals: t.env.Globals, r: r}
	ctx := &scope{vars: bindVars(vars, r), parent: root}
	if ctx.vars == nil {
		ctx.vars = map[string]any{}
	}
	var out strings.Builder
	if err := r.execBody(t.body, newScope(ctx), &out); err != nil {
		if errors.Is(err, errBreak) || errors.Is(err, errContinue) {
			return "", pyval.Errorf("TemplateSyntaxError", "break or continue outside of a loop")
		}
		return "", err
	}
	return out.String(), nil
}

func (r *Renderer) undefined(name string) *Undefined {
	return &Undefined{Name: name, logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}
}

func (r *Renderer) isStrict() bool { return r.strict || r.env.Strict }

func (r *Renderer) undefinedAttr(obj any, name string) *Undefined {
	return &Undefined{Name: name, Obj: obj, hasObj: true, logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}
}

// Str converts v for output, reporting undefined values.
func (r *Renderer) Str(v any) (string, error) {
	if u, ok := v.(*Undefined); ok {
		return "", u.warn()
	}
	return pyval.Str(v), nil
}

// Truthy tests v, reporting undefined values.
func (r *Renderer) Truthy(v any) (bool, error) {
	if u, ok := v.(*Undefined); ok {
		return false, u.warn()
	}
	return pyval.Truthy(v), nil
}

// Iterate iterates v, treating undefined as empty.
func (r *Renderer) Iterate(v any, yield func(any) bool) error {
	if u, ok := v.(*Undefined); ok {
		return u.warn()
	}
	return pyval.Iterate(v, yield)
}

// ToSlice collects the items of v like list(v), treating undefined as
// empty. Like list(), it asks a host object for its length first, which
// states record (len(states) is a dependency on added and removed
// entities).
func (r *Renderer) ToSlice(v any) ([]any, error) {
	if l, ok := v.(pyval.Lener); ok {
		l.PyLen()
	}
	return r.iterSlice(v)
}

// iterSlice collects the items of v by iterating it, as a for loop does.
func (r *Renderer) iterSlice(v any) ([]any, error) {
	if u, ok := v.(*Undefined); ok {
		return nil, u.warn()
	}
	return pyval.ToSlice(v)
}

// checkUndefined fails if v is undefined: used by operations that are not
// allowed on undefined values.
func checkUndefined(vs ...any) error {
	for _, v := range vs {
		if u, ok := v.(*Undefined); ok {
			return u.fail()
		}
	}
	return nil
}

func (r *Renderer) wrap(n Node, err error) error {
	if err == nil {
		return nil
	}
	var re *RenderError
	if errors.As(err, &re) || errors.Is(err, errBreak) || errors.Is(err, errContinue) {
		return err
	}
	return &RenderError{Err: err, Line: n.Line()}
}

func (r *Renderer) execBody(body []Stmt, sc *scope, out *strings.Builder) error {
	for _, s := range body {
		if err := r.exec(s, sc, out); err != nil {
			return err
		}
		if limit := r.env.MaxOutput; limit > 0 && out.Len() > limit*4 {
			return pyval.Errorf("TemplateError", "Template output exceeded maximum size of %d characters", limit)
		}
	}
	return nil
}

func (r *Renderer) exec(s Stmt, sc *scope, out *strings.Builder) error {
	if err := r.step(); err != nil {
		return err
	}
	switch s := s.(type) {
	case *Data:
		out.WriteString(s.Text)
	case *Output:
		v, err := r.eval(s.X, sc)
		if err != nil {
			return r.wrap(s, err)
		}
		str, err := r.Str(v)
		if err != nil {
			return r.wrap(s, err)
		}
		out.WriteString(str)
	case *If:
		return r.execIf(s, sc, out)
	case *For:
		return r.wrap(s, r.execFor(s, sc, out, nil, 0))
	case *Set:
		v, err := r.eval(s.Value, sc)
		if err != nil {
			return r.wrap(s, err)
		}
		return r.wrap(s, r.assign(s.Target, v, sc))
	case *SetBlock:
		var buf strings.Builder
		if err := r.execBody(s.Body, sc, &buf); err != nil {
			return err
		}
		var v any = buf.String()
		if s.Filter != nil {
			var err error
			if v, err = r.applyFilterChain(s.Filter, v, sc); err != nil {
				return r.wrap(s, err)
			}
		}
		return r.wrap(s, r.assign(s.Target, v, sc))
	case *Macro:
		sc.vars[s.Name] = r.makeMacro(s.Name, s.Params, s.Defaults, s.Body, sc)
	case *CallBlock:
		caller := r.makeMacro("caller", s.Params, s.Defaults, s.Body, sc)
		fn, err := r.eval(s.Call.Fn, sc)
		if err != nil {
			return r.wrap(s, err)
		}
		args, kwargs, err := r.evalArgs(s.Call.Args, s.Call.Kwargs, s.Call.DynArgs, s.Call.DynKwarg, sc)
		if err != nil {
			return r.wrap(s, err)
		}
		v, err := r.Call(fn, args, append(kwargs, pyval.Kwarg{Name: "caller", Value: caller}))
		if err != nil {
			return r.wrap(s, err)
		}
		str, err := r.Str(v)
		if err != nil {
			return r.wrap(s, err)
		}
		out.WriteString(str)
	case *FilterBlock:
		var buf strings.Builder
		if err := r.execBody(s.Body, newScope(sc), &buf); err != nil {
			return err
		}
		v, err := r.applyFilterChain(s.Filter, buf.String(), sc)
		if err != nil {
			return r.wrap(s, err)
		}
		str, err := r.Str(v)
		if err != nil {
			return r.wrap(s, err)
		}
		out.WriteString(str)
	case *With:
		inner := newScope(sc)
		for i, target := range s.Targets {
			v, err := r.eval(s.Values[i], sc)
			if err != nil {
				return r.wrap(s, err)
			}
			if err := r.assign(target, v, inner); err != nil {
				return r.wrap(s, err)
			}
		}
		return r.execBody(s.Body, inner, out)
	case *Do:
		_, err := r.eval(s.X, sc)
		return r.wrap(s, err)
	case *Break:
		return errBreak
	case *Continue:
		return errContinue
	case *Import:
		mod, err := r.importModule(s.Template, s.WithContext, sc)
		if err != nil {
			return r.wrap(s, err)
		}
		sc.vars[s.Target] = mod
	case *FromImport:
		mod, err := r.importModule(s.Template, s.WithContext, sc)
		if err != nil {
			return r.wrap(s, err)
		}
		for _, n := range s.Names {
			v, ok := mod.vars[n[0]]
			if !ok {
				v = &Undefined{Hint: fmt.Sprintf("the template %s does not export the requested name %s", pyval.Repr(mod.name), pyval.Repr(n[0])), Name: n[0]}
			}
			sc.vars[n[1]] = v
		}
	case *Include:
		return r.wrap(s, r.include(s, sc, out))
	default:
		return r.wrap(s, fmt.Errorf("unsupported statement %T", s))
	}
	return nil
}

func (r *Renderer) execIf(s *If, sc *scope, out *strings.Builder) error {
	for i := -1; i < len(s.Elif); i++ {
		b := s
		if i >= 0 {
			b = s.Elif[i]
		}
		v, err := r.eval(b.Test, sc)
		if err != nil {
			return r.wrap(b, err)
		}
		ok, err := r.Truthy(v)
		if err != nil {
			return r.wrap(b, err)
		}
		if ok {
			return r.execBody(b.Body, sc, out)
		}
	}
	return r.execBody(s.Else, sc, out)
}

func (r *Renderer) execFor(s *For, sc *scope, out *strings.Builder, iter any, depth int) error {
	if iter == nil && depth == 0 {
		var err error
		if iter, err = r.eval(s.Iter, sc); err != nil {
			return err
		}
	}
	items, err := r.iterSlice(iter)
	if err != nil {
		return err
	}
	inner := newScope(sc)
	if s.Test != nil {
		var kept []any
		for _, item := range items {
			if err := r.step(); err != nil {
				return err
			}
			if err := r.assign(s.Target, item, inner); err != nil {
				return err
			}
			v, err := r.eval(s.Test, inner)
			if err != nil {
				return err
			}
			ok, err := r.Truthy(v)
			if err != nil {
				return err
			}
			if ok {
				kept = append(kept, item)
			}
		}
		items = kept
		inner = newScope(sc)
	}
	loop := &loopContext{length: len(items), items: items, depth0: depth}
	if s.Recursive {
		loop.recurse = func(sub any) (string, error) {
			r.callDepth++
			if r.callDepth > maxCallDepth {
				r.callDepth--
				return "", pyval.Errorf("RecursionError", "maximum recursion depth exceeded")
			}
			defer func() { r.callDepth-- }()
			var buf strings.Builder
			err := r.execFor(s, sc, &buf, sub, depth+1)
			return buf.String(), err
		}
	}
	for i, item := range items {
		if err := r.step(); err != nil {
			return err
		}
		loop.index0 = i
		inner.vars["loop"] = loop
		if err := r.assign(s.Target, item, inner); err != nil {
			return err
		}
		err := r.execBody(s.Body, inner, out)
		if errors.Is(err, errBreak) {
			break
		}
		if err != nil && !errors.Is(err, errContinue) {
			return err
		}
	}
	if len(items) == 0 {
		return r.execBody(s.Else, newScope(sc), out)
	}
	return nil
}

func (r *Renderer) assign(target Expr, v any, sc *scope) error {
	switch t := target.(type) {
	case *Name:
		sc.vars[t.Ident] = v
		return nil
	case *NSRef:
		ns, ok := sc.lookup(t.Name)
		n, isNS := ns.(*Namespace)
		if !ok || !isNS {
			return pyval.Errorf("TemplateRuntimeError", "cannot assign attribute on non-namespace object")
		}
		return n.attrs.Set(t.Attr, v)
	case *Tuple:
		items, err := r.ToSlice(v)
		if err != nil {
			return err
		}
		if len(items) != len(t.Items) {
			if len(items) < len(t.Items) {
				return pyval.ValueError("not enough values to unpack (expected %d, got %d)", len(t.Items), len(items))
			}
			return pyval.ValueError("too many values to unpack (expected %d, got %d)", len(t.Items), len(items))
		}
		for i, sub := range t.Items {
			if err := r.assign(sub, items[i], sc); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("cannot assign to %T", target)
}

// logWarn logs msg as a warning of HA's template logger.
func (e *Env) logWarn(msg string) {
	if e.Logger != nil {
		e.Logger.Warn(msg)
	}
}

// macro is a callable template macro.
type macro struct {
	name     string
	params   []string
	defaults []Expr
	body     []Stmt
	closure  *scope
	r        *Renderer
}

func (m *macro) PyType() string { return "Macro" }

func (m *macro) PyRepr() string { return "<Macro '" + m.name + "'>" }

func (m *macro) PyGetAttr(name string) (any, bool) {
	switch name {
	case "name":
		return m.name, true
	case "arguments":
		args := make(pyval.Tuple, len(m.params))
		for i, p := range m.params {
			args[i] = p
		}
		return args, true
	}
	return nil, false
}

func (m *macro) PyCall(args []any, kwargs []pyval.Kwarg) (any, error) {
	r := m.r
	if err := r.step(); err != nil {
		return nil, err
	}
	r.callDepth++
	if r.callDepth > maxCallDepth {
		r.callDepth--
		return nil, pyval.Errorf("RecursionError", "maximum recursion depth exceeded")
	}
	defer func() { r.callDepth-- }()
	sc := newScope(m.closure)
	firstDefault := len(m.params) - len(m.defaults)
	var varargs []any
	for i, a := range args {
		if i < len(m.params) {
			sc.vars[m.params[i]] = a
		} else {
			varargs = append(varargs, a)
		}
	}
	kw := pyval.NewDict()
	for _, k := range kwargs {
		known := false
		for i, p := range m.params {
			if p == k.Name {
				if i < len(args) {
					return nil, pyval.TypeError("macro %s got multiple values for argument %s", pyval.Repr(m.name), pyval.Repr(p))
				}
				sc.vars[p] = k.Value
				known = true
			}
		}
		if !known {
			if k.Name == "caller" {
				sc.vars["caller"] = k.Value
				continue
			}
			_ = kw.Set(k.Name, k.Value)
		}
	}
	for i, p := range m.params {
		if _, ok := sc.vars[p]; ok {
			continue
		}
		if i >= firstDefault {
			v, err := r.eval(m.defaults[i-firstDefault], sc)
			if err != nil {
				return nil, err
			}
			sc.vars[p] = v
			continue
		}
		sc.vars[p] = &Undefined{Hint: fmt.Sprintf("parameter %s was not provided", pyval.Repr(p)), Name: p, logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}
	}
	if len(varargs) > 0 && !usesName(m.body, "varargs") {
		return nil, pyval.TypeError("macro %s takes not more than %d argument(s)", pyval.Repr(m.name), len(m.params))
	}
	if kw.Len() > 0 && !usesName(m.body, "kwargs") {
		return nil, pyval.TypeError("macro %s takes no keyword argument %s", pyval.Repr(m.name), pyval.Repr(kw.Keys()[0]))
	}
	sc.vars["varargs"] = pyval.Tuple(varargs)
	sc.vars["kwargs"] = kw
	var buf strings.Builder
	if err := r.execBody(m.body, sc, &buf); err != nil {
		return nil, err
	}
	return buf.String(), nil
}

func (r *Renderer) makeMacro(name string, params []string, defaults []Expr, body []Stmt, sc *scope) *macro {
	return &macro{name: name, params: params, defaults: defaults, body: body, closure: sc, r: r}
}

// usesName reports whether a statement list references a variable name; used
// to decide whether a macro accepts *varargs / **kwargs, as Jinja does.
func usesName(body []Stmt, name string) bool {
	found := false
	var visit func(n any)
	visit = func(n any) {
		if found || n == nil {
			return
		}
		switch n := n.(type) {
		case *Name:
			found = n.Ident == name
		case []Stmt:
			for _, s := range n {
				visit(s)
			}
		case []Expr:
			for _, e := range n {
				visit(e)
			}
		case *Output:
			visit(n.X)
		case *If:
			visit(n.Test)
			visit(n.Body)
			for _, e := range n.Elif {
				visit(e)
			}
			visit(n.Else)
		case *For:
			visit(n.Iter)
			visit(n.Test)
			visit(n.Body)
			visit(n.Else)
		case *Set:
			visit(n.Value)
		case *SetBlock:
			visit(n.Body)
			visit(n.Filter)
		case *CallBlock:
			visit(n.Call)
			visit(n.Body)
		case *FilterBlock:
			visit(n.Filter)
			visit(n.Body)
		case *With:
			visit(n.Values)
			visit(n.Body)
		case *Do:
			visit(n.X)
		case *Tuple:
			visit(n.Items)
		case *List:
			visit(n.Items)
		case *Dict:
			visit(n.Keys)
			visit(n.Values)
		case *Getattr:
			visit(n.X)
		case *Getitem:
			visit(n.X)
			visit(n.Index)
		case *Slice:
			visit(n.Start)
			visit(n.Stop)
			visit(n.Step)
		case *Call:
			visit(n.Fn)
			visit(n.Args)
			for _, k := range n.Kwargs {
				visit(k.Value)
			}
			visit(n.DynArgs)
			visit(n.DynKwarg)
		case *Filter:
			visit(n.X)
			visit(n.Args)
			for _, k := range n.Kwargs {
				visit(k.Value)
			}
		case *Test:
			visit(n.X)
			visit(n.Args)
		case *Unary:
			visit(n.X)
		case *Binary:
			visit(n.L)
			visit(n.R)
		case *BoolOp:
			visit(n.L)
			visit(n.R)
		case *Compare:
			visit(n.X)
			visit(n.Exprs)
		case *Concat:
			visit(n.Items)
		case *CondExpr:
			visit(n.Test)
			visit(n.Then)
			visit(n.Else)
		}
	}
	visit(body)
	return found
}

// module is an imported template.
type module struct {
	name string
	vars map[string]any
}

func (m *module) PyType() string { return "TemplateModule" }

func (m *module) PyGetAttr(name string) (any, bool) {
	v, ok := m.vars[name]
	return v, ok
}

func (r *Renderer) loadTemplate(nameExpr Expr, sc *scope) (string, *Template, error) {
	nv, err := r.eval(nameExpr, sc)
	if err != nil {
		return "", nil, err
	}
	name, ok := nv.(string)
	if !ok {
		return "", nil, pyval.TypeError("template name must be a string, not %s", pyval.QualName(nv))
	}
	if r.env.Loader == nil {
		return name, nil, pyval.Errorf("TemplateNotFound", "%s", name)
	}
	src, ok := r.env.Loader(name)
	if !ok {
		return name, nil, pyval.Errorf("TemplateNotFound", "%s", name)
	}
	t, err := r.env.Compile(src)
	return name, t, err
}

func (r *Renderer) importModule(nameExpr Expr, withContext bool, sc *scope) (*module, error) {
	name, t, err := r.loadTemplate(nameExpr, sc)
	if err != nil {
		return nil, err
	}
	if r.imports[name] {
		return nil, pyval.Errorf("RecursionError", "recursive import of %s", name)
	}
	r.imports[name] = true
	defer delete(r.imports, name)
	root := sc
	for !withContext && root.parent != nil {
		root = root.parent
	}
	modScope := newScope(root)
	var discard strings.Builder
	if err := r.execBody(t.body, modScope, &discard); err != nil {
		return nil, err
	}
	m := &module{name: name, vars: map[string]any{}}
	for k, v := range modScope.vars {
		if !strings.HasPrefix(k, "_") {
			m.vars[k] = v
		}
	}
	return m, nil
}

func (r *Renderer) include(s *Include, sc *scope, out *strings.Builder) error {
	name, t, err := r.loadTemplate(s.Template, sc)
	if err != nil {
		var pe *pyval.Error
		if s.IgnoreMissing && errors.As(err, &pe) && pe.Kind == "TemplateNotFound" {
			return nil
		}
		return err
	}
	if r.imports[name] {
		return pyval.Errorf("RecursionError", "recursive include of %s", name)
	}
	r.imports[name] = true
	defer delete(r.imports, name)
	parent := sc
	if !s.WithContext {
		for parent.parent != nil {
			parent = parent.parent
		}
	}
	return r.execBody(t.body, newScope(parent), out)
}

// Expressions.

func (r *Renderer) eval(e Expr, sc *scope) (any, error) {
	switch e := e.(type) {
	case *Const:
		return e.Value, nil
	case *Name:
		if v, ok := sc.lookup(e.Ident); ok {
			return v, nil
		}
		return r.undefined(e.Ident), nil
	case *Tuple:
		items, err := r.evalList(e.Items, sc)
		return pyval.Tuple(items), err
	case *List:
		items, err := r.evalList(e.Items, sc)
		return &pyval.List{Items: items}, err
	case *Dict:
		d := pyval.NewDict()
		for i, ke := range e.Keys {
			k, err := r.eval(ke, sc)
			if err != nil {
				return nil, err
			}
			v, err := r.eval(e.Values[i], sc)
			if err != nil {
				return nil, err
			}
			if err := d.Set(k, v); err != nil {
				return nil, err
			}
		}
		return d, nil
	case *Getattr:
		x, err := r.eval(e.X, sc)
		if err != nil {
			return nil, err
		}
		return r.GetAttr(x, e.Attr)
	case *Getitem:
		x, err := r.eval(e.X, sc)
		if err != nil {
			return nil, err
		}
		var idx any
		if s, ok := e.Index.(*Slice); ok {
			spec := pyval.SliceSpec{}
			for i, part := range []Expr{s.Start, s.Stop, s.Step} {
				if part == nil {
					continue
				}
				v, err := r.eval(part, sc)
				if err != nil {
					return nil, err
				}
				switch i {
				case 0:
					spec.Start = v
				case 1:
					spec.Stop = v
				default:
					spec.Step = v
				}
			}
			idx = spec
		} else if idx, err = r.eval(e.Index, sc); err != nil {
			return nil, err
		}
		return r.GetItem(x, idx)
	case *Call:
		return r.evalCall(e, sc)
	case *Filter:
		x, err := r.eval(e.X, sc)
		if err != nil {
			return nil, err
		}
		return r.callFilter(e, x, sc)
	case *Test:
		return r.evalTest(e, sc)
	case *Unary:
		x, err := r.eval(e.X, sc)
		if err != nil {
			return nil, err
		}
		if e.Op == "not" {
			ok, err := r.Truthy(x)
			return !ok, err
		}
		if err := checkUndefined(x); err != nil {
			return nil, err
		}
		if e.Op == "-" {
			return pyval.Neg(x)
		}
		return pyval.Pos(x)
	case *Binary:
		a, err := r.eval(e.L, sc)
		if err != nil {
			return nil, err
		}
		b, err := r.eval(e.R, sc)
		if err != nil {
			return nil, err
		}
		if err := checkUndefined(a, b); err != nil {
			return nil, err
		}
		return r.binary(e.Op, a, b)
	case *BoolOp:
		a, err := r.eval(e.L, sc)
		if err != nil {
			return nil, err
		}
		ok, err := r.Truthy(a)
		if err != nil {
			return nil, err
		}
		if ok == (e.Op == "or") {
			return a, nil
		}
		return r.eval(e.R, sc)
	case *Compare:
		return r.evalCompare(e, sc)
	case *Concat:
		var b strings.Builder
		for _, item := range e.Items {
			v, err := r.eval(item, sc)
			if err != nil {
				return nil, err
			}
			s, err := r.Str(v)
			if err != nil {
				return nil, err
			}
			b.WriteString(s)
		}
		return b.String(), nil
	case *CondExpr:
		t, err := r.eval(e.Test, sc)
		if err != nil {
			return nil, err
		}
		ok, err := r.Truthy(t)
		if err != nil {
			return nil, err
		}
		if ok {
			return r.eval(e.Then, sc)
		}
		if e.Else == nil {
			return &Undefined{Hint: "the inline if-expression on " + fmt.Sprintf("line %d", e.Line()) + " evaluated to false and no else section was defined.", logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}, nil
		}
		return r.eval(e.Else, sc)
	}
	return nil, fmt.Errorf("unsupported expression %T", e)
}

func (r *Renderer) evalList(exprs []Expr, sc *scope) ([]any, error) {
	out := make([]any, len(exprs))
	for i, x := range exprs {
		v, err := r.eval(x, sc)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// binary applies an arithmetic operator with the sandbox's size limits.
func (r *Renderer) binary(op string, a, b any) (any, error) {
	if op == "**" {
		if x, ok := a.(*big.Int); ok && x.BitLen() > 4096 {
			return nil, pyval.Errorf("OverflowError", "integer power result too large")
		}
	}
	return pyval.Binary(op, a, b)
}

func (r *Renderer) evalCompare(e *Compare, sc *scope) (any, error) {
	left, err := r.eval(e.X, sc)
	if err != nil {
		return nil, err
	}
	for i, op := range e.Ops {
		right, err := r.eval(e.Exprs[i], sc)
		if err != nil {
			return nil, err
		}
		ok, err := r.Compare(op, left, right)
		if err != nil || !ok {
			return false, err
		}
		left = right
	}
	return true, nil
}

// Compare evaluates a comparison operator (== != < <= > >= in notin).
func (r *Renderer) Compare(op string, a, b any) (bool, error) {
	switch op {
	case "==":
		return pyval.Equal(a, b), nil
	case "!=":
		return !pyval.Equal(a, b), nil
	case "in", "notin":
		var in bool
		var err error
		if u, ok := b.(*Undefined); ok {
			err = u.warn()
		} else {
			in, err = pyval.Contains(b, a)
		}
		if op == "notin" {
			in = !in
		}
		return in, err
	}
	if err := checkUndefined(a, b); err != nil {
		return false, err
	}
	c, unordered, err := pyval.Compare(op, a, b)
	if err != nil || unordered {
		return false, err
	}
	switch op {
	case "<":
		return c < 0, nil
	case "<=":
		return c <= 0, nil
	case ">":
		return c > 0, nil
	}
	return c >= 0, nil
}

// GetAttr implements Jinja's sandboxed getattr: attribute first, then item.
func (r *Renderer) GetAttr(x any, name string) (any, error) {
	if u, ok := x.(*Undefined); ok {
		return nil, u.failLogged()
	}
	if strings.HasPrefix(name, "_") && hasPrivateAttr(x, name) || isMutatingMethod(x, name) {
		return r.unsafeUndefined(x, name), nil
	}
	if l, ok := x.(lookuper); ok {
		return l.lookup(name)
	}
	if v, ok := pyval.GetAttr(x, name); ok {
		return v, nil
	}
	if v, err := pyval.GetItem(x, name); err == nil {
		return v, nil
	}
	return r.undefinedAttr(x, name), nil
}

// GetItem implements Jinja's sandboxed getitem: item first, then attribute.
func (r *Renderer) GetItem(x, key any) (any, error) {
	if u, ok := x.(*Undefined); ok {
		return nil, u.fail()
	}
	if l, ok := x.(lookuper); ok {
		return l.lookup(key)
	}
	v, err := pyval.GetItem(x, key)
	if err == nil {
		return v, nil
	}
	var pe *pyval.Error
	if errors.As(err, &pe) && pe.Kind != "TypeError" && pe.Kind != "KeyError" && pe.Kind != "IndexError" {
		return nil, err
	}
	if s, ok := key.(string); ok {
		if strings.HasPrefix(s, "_") && hasPrivateAttr(x, s) || isMutatingMethod(x, s) {
			return r.unsafeUndefined(x, s), nil
		}
		if v, ok := pyval.GetAttr(x, s); ok {
			return v, nil
		}
	}
	if _, isSlice := key.(pyval.SliceSpec); isSlice {
		return nil, err
	}
	if s, ok := key.(string); ok {
		return r.undefinedAttr(x, s), nil
	}
	return &Undefined{Hint: fmt.Sprintf("%s has no element %s", objectTypeRepr(x), pyval.Repr(key)), Obj: x, hasObj: true, logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}, nil
}

func (r *Renderer) evalArgs(args []Expr, kwargs []Keyword, dynArgs, dynKwarg Expr, sc *scope) ([]any, []pyval.Kwarg, error) {
	av, err := r.evalList(args, sc)
	if err != nil {
		return nil, nil, err
	}
	var kv []pyval.Kwarg
	for _, k := range kwargs {
		v, err := r.eval(k.Value, sc)
		if err != nil {
			return nil, nil, err
		}
		kv = append(kv, pyval.Kwarg{Name: k.Name, Value: v})
	}
	if dynArgs != nil {
		v, err := r.eval(dynArgs, sc)
		if err != nil {
			return nil, nil, err
		}
		extra, err := r.ToSlice(v)
		if err != nil {
			return nil, nil, err
		}
		av = append(av, extra...)
	}
	if dynKwarg != nil {
		v, err := r.eval(dynKwarg, sc)
		if err != nil {
			return nil, nil, err
		}
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, nil, pyval.TypeError("argument after ** must be a mapping, not %s", pyval.QualName(v))
		}
		for i := range d.Len() {
			k, val := d.At(i)
			ks, ok := k.(string)
			if !ok {
				return nil, nil, pyval.TypeError("keywords must be strings")
			}
			kv = append(kv, pyval.Kwarg{Name: ks, Value: val})
		}
	}
	return av, kv, nil
}

func (r *Renderer) evalCall(e *Call, sc *scope) (any, error) {
	fn, err := r.eval(e.Fn, sc)
	if err != nil {
		return nil, err
	}
	args, kwargs, err := r.evalArgs(e.Args, e.Kwargs, e.DynArgs, e.DynKwarg, sc)
	if err != nil {
		return nil, err
	}
	return r.Call(fn, args, kwargs)
}

// Call invokes a callable value.
func (r *Renderer) Call(fn any, args []any, kwargs []pyval.Kwarg) (any, error) {
	switch f := fn.(type) {
	case *Undefined:
		return nil, f.failLogged()
	case pyval.Callable:
		return f.PyCall(args, kwargs)
	}
	return nil, pyval.TypeError("'%s' object is not callable", pyval.QualName(fn))
}

func (r *Renderer) callFilter(e *Filter, x any, sc *scope) (any, error) {
	f, ok := r.env.Filters[e.Name]
	if !ok {
		return nil, pyval.Errorf("TemplateAssertionError", "No filter named '%s'.", e.Name)
	}
	if r.limited && r.env.notLimited[e.Name] {
		return nil, limitedError(e.Name)
	}
	args, kwargs, err := r.evalArgs(e.Args, e.Kwargs, e.DynArgs, e.DynKwarg, sc)
	if err != nil {
		return nil, err
	}
	return f(r, x, args, kwargs)
}

// applyFilterChain applies a filter chain whose innermost input is nil (as
// parsed for filter blocks and set blocks) to v.
func (r *Renderer) applyFilterChain(chain Expr, v any, sc *scope) (any, error) {
	f, ok := chain.(*Filter)
	if !ok {
		return v, nil
	}
	if f.X != nil {
		var err error
		if v, err = r.applyFilterChain(f.X, v, sc); err != nil {
			return nil, err
		}
	}
	return r.callFilter(f, v, sc)
}

func (r *Renderer) evalTest(e *Test, sc *scope) (any, error) {
	t, ok := r.env.Tests[e.Name]
	if !ok {
		return nil, pyval.Errorf("TemplateAssertionError", "No test named '%s'.", e.Name)
	}
	if r.limited && r.env.notLimited[e.Name] {
		return nil, limitedError(e.Name)
	}
	x, err := r.eval(e.X, sc)
	if err != nil {
		return nil, err
	}
	args, kwargs, err := r.evalArgs(e.Args, e.Kwargs, e.DynArgs, e.DynKwarg, sc)
	if err != nil {
		return nil, err
	}
	res, err := t(r, x, args, kwargs)
	if err != nil {
		return nil, err
	}
	return res != e.Negated, nil
}

// Filter applies the named filter; used by map/select-style filters.
func (r *Renderer) Filter(name string, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	f, ok := r.env.Filters[name]
	if !ok {
		return nil, pyval.Errorf("TemplateRuntimeError", "No filter named '%s'.", name)
	}
	if r.limited && r.env.notLimited[name] {
		return nil, limitedError(name)
	}
	return f(r, v, args, kwargs)
}

// Test applies the named test; used by select-style filters.
func (r *Renderer) Test(name string, v any, args []any, kwargs []pyval.Kwarg) (bool, error) {
	t, ok := r.env.Tests[name]
	if !ok {
		return false, pyval.Errorf("TemplateRuntimeError", "No test named '%s'.", name)
	}
	if r.limited && r.env.notLimited[name] {
		return false, limitedError(name)
	}
	return t(r, v, args, kwargs)
}

// mutatingMethods mirrors jinja2.sandbox._mutable_spec.
var mutatingMethods = map[string][]string{
	"set":  {"add", "clear", "difference_update", "discard", "pop", "remove", "symmetric_difference_update", "update"},
	"dict": {"clear", "pop", "popitem", "setdefault", "update"},
	"list": {"append", "clear", "pop", "reverse", "insert", "sort", "extend", "remove"},
}

func isMutatingMethod(x any, name string) bool {
	var kind string
	switch x.(type) {
	case *pyval.Set:
		kind = "set"
	case *pyval.Dict:
		kind = "dict"
	case *pyval.List:
		kind = "list"
	default:
		return false
	}
	return slices.Contains(mutatingMethods[kind], name)
}

// unsafeUndefined is the sandbox's result for a blocked attribute: it
// raises SecurityError when used.
func (r *Renderer) unsafeUndefined(x any, name string) *Undefined {
	return &Undefined{
		Hint:    fmt.Sprintf("access to attribute %s of %s object is unsafe.", pyval.Repr(name), pyval.Repr(pyval.TypeName(x))),
		Name:    name,
		Obj:     x,
		hasObj:  true,
		errKind: "SecurityError",
		logHook: r.Log,
		strict:  r.env.Strict,
	}
}
