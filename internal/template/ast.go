package template

// Node is any element of a parsed template.
type Node interface {
	Line() int
}

type pos struct{ line int }

// Line returns the 1-based source line the node starts on.
func (p pos) Line() int { return p.line }

// Stmt is a statement-level node.
type Stmt interface {
	Node
	stmt()
}

// Expr is an expression node.
type Expr interface {
	Node
	expr()
}

// Statements.
type (
	// Data is literal template text.
	Data struct {
		pos
		Text string
	}
	// Output is a {{ ... }} print statement.
	Output struct {
		pos
		X Expr
	}
	// If is {% if %} with optional elif/else branches.
	If struct {
		pos
		Test Expr
		Body []Stmt
		Elif []*If
		Else []Stmt
	}
	// For is a {% for %} loop.
	For struct {
		pos
		Target    Expr // Name or Tuple of targets
		Iter      Expr
		Test      Expr // optional inline filter
		Recursive bool
		Body      []Stmt
		Else      []Stmt
	}
	// Set is {% set target = value %}.
	Set struct {
		pos
		Target Expr // Name, NSRef or Tuple
		Value  Expr
	}
	// SetBlock is {% set target %}...{% endset %}.
	SetBlock struct {
		pos
		Target Expr
		Filter Expr // optional filter chain applied to the body; innermost input is nil
		Body   []Stmt
	}
	// Macro is a {% macro %} definition.
	Macro struct {
		pos
		Name     string
		Params   []string
		Defaults []Expr // aligned to the tail of Params
		Body     []Stmt
	}
	// CallBlock is {% call(args) macro(...) %}body{% endcall %}.
	CallBlock struct {
		pos
		Call     *Call
		Params   []string
		Defaults []Expr
		Body     []Stmt
	}
	// FilterBlock is {% filter name %}body{% endfilter %}.
	FilterBlock struct {
		pos
		Filter Expr // filter chain whose innermost input is nil
		Body   []Stmt
	}
	// With is {% with a = 1 %}body{% endwith %}.
	With struct {
		pos
		Targets []Expr
		Values  []Expr
		Body    []Stmt
	}
	// Do is {% do expr %}.
	Do struct {
		pos
		X Expr
	}
	// Break is {% break %}.
	Break struct{ pos }
	// Continue is {% continue %}.
	Continue struct{ pos }
	// Import is {% import "x" as name %}.
	Import struct {
		pos
		Template    Expr
		Target      string
		WithContext bool
	}
	// FromImport is {% from "x" import a as b %}.
	FromImport struct {
		pos
		Template    Expr
		Names       [][2]string // name, alias
		WithContext bool
	}
	// Include is {% include "x" %}.
	Include struct {
		pos
		Template      Expr
		IgnoreMissing bool
		WithContext   bool
	}
)

func (*Data) stmt()        {}
func (*Output) stmt()      {}
func (*If) stmt()          {}
func (*For) stmt()         {}
func (*Set) stmt()         {}
func (*SetBlock) stmt()    {}
func (*Macro) stmt()       {}
func (*CallBlock) stmt()   {}
func (*FilterBlock) stmt() {}
func (*With) stmt()        {}
func (*Do) stmt()          {}
func (*Break) stmt()       {}
func (*Continue) stmt()    {}
func (*Import) stmt()      {}
func (*FromImport) stmt()  {}
func (*Include) stmt()     {}

// Expressions.
type (
	// Const is a literal: nil, bool, int64, *big.Int, float64 or string.
	Const struct {
		pos
		Value any
	}
	// Name is a variable reference.
	Name struct {
		pos
		Ident string
	}
	// NSRef is a namespace attribute assignment target (ns.attr).
	NSRef struct {
		pos
		Name string
		Attr string
	}
	// Tuple is a tuple display.
	Tuple struct {
		pos
		Items []Expr
	}
	// List is a list display.
	List struct {
		pos
		Items []Expr
	}
	// Dict is a dict display.
	Dict struct {
		pos
		Keys   []Expr
		Values []Expr
	}
	// Getattr is x.name: attribute first, then item.
	Getattr struct {
		pos
		X    Expr
		Attr string
	}
	// Getitem is x[index]: item first, then attribute.
	Getitem struct {
		pos
		X     Expr
		Index Expr
	}
	// Slice is the start:stop:step part of a subscript.
	Slice struct {
		pos
		Start, Stop, Step Expr
	}
	// Call is a call expression.
	Call struct {
		pos
		Fn       Expr
		Args     []Expr
		Kwargs   []Keyword
		DynArgs  Expr // *args
		DynKwarg Expr // **kwargs
	}
	// Filter is x|name(args). X is nil inside filter blocks.
	Filter struct {
		pos
		X        Expr
		Name     string
		Args     []Expr
		Kwargs   []Keyword
		DynArgs  Expr
		DynKwarg Expr
	}
	// Test is x is [not] name(args).
	Test struct {
		pos
		X        Expr
		Name     string
		Args     []Expr
		Kwargs   []Keyword
		DynArgs  Expr
		DynKwarg Expr
		Negated  bool
	}
	// Unary is not/-/+ applied to X.
	Unary struct {
		pos
		Op string
		X  Expr
	}
	// Binary is an arithmetic operator: + - * / // % **.
	Binary struct {
		pos
		Op   string
		L, R Expr
	}
	// BoolOp is a short-circuit "and" / "or".
	BoolOp struct {
		pos
		Op   string
		L, R Expr
	}
	// Compare is a chained comparison: X op1 a op2 b ...
	Compare struct {
		pos
		X     Expr
		Ops   []string // == != < <= > >= in notin
		Exprs []Expr
	}
	// Concat is the ~ operator over two or more operands.
	Concat struct {
		pos
		Items []Expr
	}
	// CondExpr is "a if test else b"; Else may be nil.
	CondExpr struct {
		pos
		Test, Then, Else Expr
	}
)

// Keyword is a name=value call argument.
type Keyword struct {
	Name  string
	Value Expr
}

func (*Const) expr()    {}
func (*Name) expr()     {}
func (*NSRef) expr()    {}
func (*Tuple) expr()    {}
func (*List) expr()     {}
func (*Dict) expr()     {}
func (*Getattr) expr()  {}
func (*Getitem) expr()  {}
func (*Slice) expr()    {}
func (*Call) expr()     {}
func (*Filter) expr()   {}
func (*Test) expr()     {}
func (*Unary) expr()    {}
func (*Binary) expr()   {}
func (*BoolOp) expr()   {}
func (*Compare) expr()  {}
func (*Concat) expr()   {}
func (*CondExpr) expr() {}
