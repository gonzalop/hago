package template

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// Parse compiles template source into a statement list. The grammar follows
// jinja2.parser.Parser with the loopcontrols and do extensions enabled, as
// Home Assistant configures it.
func Parse(src string) ([]Stmt, error) {
	tokens, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{tokens: tokens}
	return p.parseTemplate()
}

const maxParseDepth = 128

type parser struct {
	tokens []token
	i      int
	depth  int
	// endStack tracks the end tags the enclosing statements wait for, for
	// error messages.
	endStack [][]string
	// tagStack is Jinja's _tag_stack: the statements being parsed.
	tagStack []string
}

func (p *parser) pushDepth() {
	p.depth++
	if p.depth > maxParseDepth {
		p.fail(p.cur().line, "template nesting depth exceeds maximum (%d)", maxParseDepth)
	}
}

type parseError struct{ err *SyntaxError }

func (p *parser) fail(line int, format string, args ...any) {
	panic(parseError{&SyntaxError{Msg: fmt.Sprintf(format, args...), Line: line}})
}

func (p *parser) parseTemplate() (body []Stmt, err error) {
	defer func() {
		if r := recover(); r != nil {
			pe, ok := r.(parseError)
			if !ok {
				panic(r)
			}
			err = pe.err
		}
	}()
	body = p.subparse(nil)
	if p.cur().kind != tokEOF {
		p.failUnknownTag(p.cur())
	}
	return body, nil
}

func (p *parser) cur() token  { return p.tokens[p.i] }
func (p *parser) look() token { return p.tokens[min(p.i+1, len(p.tokens)-1)] }

func (p *parser) next() token {
	t := p.tokens[p.i]
	if t.kind != tokEOF {
		p.i++
	}
	return t
}

func (p *parser) at() pos { return pos{p.cur().line} }

func (t token) isOp(op string) bool     { return t.kind == tokOp && t.val == op }
func (t token) isName(name string) bool { return t.kind == tokName && t.val == name }

func (t token) isAnyName(names ...string) bool {
	return t.kind == tokName && slices.Contains(names, t.val)
}

func (p *parser) skipOp(op string) bool {
	if p.cur().isOp(op) {
		p.i++
		return true
	}
	return false
}

func (p *parser) skipName(name string) bool {
	if p.cur().isName(name) {
		p.i++
		return true
	}
	return false
}

func (p *parser) unexpected(want string) {
	t := p.cur()
	if t.kind == tokEOF {
		p.fail(t.line, "unexpected end of template, expected '%s'.", want)
	}
	p.fail(t.line, "expected token '%s', got '%s'", want, t.describe())
}

func (p *parser) expectOp(op string) token {
	if !p.cur().isOp(op) {
		p.unexpected(op)
	}
	return p.next()
}

func (p *parser) expectName(name string) token {
	if !p.cur().isName(name) {
		p.unexpected(name)
	}
	return p.next()
}

func (p *parser) expectKind(kind tokenKind) token {
	if p.cur().kind != kind {
		p.unexpected(kind.String())
	}
	return p.next()
}

func (p *parser) failUnknownTag(t token) {
	if t.kind != tokName {
		p.fail(t.line, "unexpected '%s'", t.describe())
	}
	var expected []string
	for _, ends := range p.endStack {
		expected = append(expected, ends...)
	}
	if len(expected) == 0 {
		p.fail(t.line, "Encountered unknown tag '%s'.%s", t.val, p.innermost())
	}
	inner := p.endStack[len(p.endStack)-1]
	if slices.Contains(expected, t.val) {
		p.fail(t.line, "Encountered unknown tag '%s'. You probably made a nesting mistake. Jinja is expecting this tag, but currently looking for %s.%s",
			t.val, quoteJoin(inner), p.innermost())
	}
	p.fail(t.line, "Encountered unknown tag '%s'. Jinja was looking for the following tags: %s.%s", t.val, quoteJoin(inner), p.innermost())
}

func quoteJoin(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "'" + n + "'"
	}
	return strings.Join(q, " or ")
}

// subparse parses statements until one of the end tags is the current
// block's name; the block begin token is consumed, the end tag name is not.
func (p *parser) subparse(ends []string) []Stmt {
	p.pushDepth()
	defer func() { p.depth-- }()
	var body []Stmt
	if ends != nil {
		p.endStack = append(p.endStack, ends)
		defer func() { p.endStack = p.endStack[:len(p.endStack)-1] }()
	}
	for {
		t := p.cur()
		switch t.kind {
		case tokEOF:
			if ends != nil {
				p.fail(t.line, "Unexpected end of template. Jinja was looking for the following tags: %s.%s", quoteJoin(ends), p.innermost())
			}
			return body
		case tokData:
			p.next()
			body = append(body, &Data{pos{t.line}, t.val})
		case tokVarBegin:
			p.next()
			x := p.parseTuple(tupleOpts{condExpr: true})
			p.expectKind(tokVarEnd)
			body = append(body, &Output{pos{t.line}, x})
		case tokBlockBegin:
			p.next()
			if ends != nil && p.cur().isAnyName(ends...) {
				return body
			}
			body = append(body, p.parseStatement()...)
			p.expectKind(tokBlockEnd)
		default:
			p.fail(t.line, "unexpected '%s'", t.describe())
		}
	}
}

// parseStatements parses "%} body {% <end>" and leaves the parser on the end
// tag name. With drop, the end tag name is consumed too.
func (p *parser) parseStatements(drop bool, ends ...string) []Stmt {
	p.skipOp(":")
	p.expectKind(tokBlockEnd)
	body := p.subparse(ends)
	if drop {
		p.next()
	}
	return body
}

func (p *parser) parseStatement() []Stmt {
	t := p.cur()
	if t.kind != tokName {
		p.fail(t.line, "tag name expected")
	}
	at := pos{t.line}
	p.tagStack = append(p.tagStack, t.val)
	popped := false
	defer func() {
		if !popped {
			p.tagStack = p.tagStack[:len(p.tagStack)-1]
		}
	}()
	switch t.val {
	case "if":
		p.next()
		return []Stmt{p.parseIf(at)}
	case "for":
		p.next()
		return []Stmt{p.parseFor(at)}
	case "set":
		p.next()
		return []Stmt{p.parseSet(at)}
	case "macro":
		p.next()
		return []Stmt{p.parseMacro(at)}
	case "call":
		p.next()
		return []Stmt{p.parseCallBlock(at)}
	case "filter":
		p.next()
		f := p.parseFilter(nil, true)
		return []Stmt{&FilterBlock{at, f, p.parseStatements(true, "endfilter")}}
	case "with":
		p.next()
		return []Stmt{p.parseWith(at)}
	case "do":
		p.next()
		return []Stmt{&Do{at, p.parseTuple(tupleOpts{condExpr: true})}}
	case "break":
		p.next()
		return []Stmt{&Break{at}}
	case "continue":
		p.next()
		return []Stmt{&Continue{at}}
	case "print":
		p.next()
		var out []Stmt
		for p.cur().kind != tokBlockEnd {
			if out != nil {
				p.expectOp(",")
			}
			out = append(out, &Output{at, p.parseExpression(true)})
		}
		return out
	case "import":
		p.next()
		n := &Import{pos: at, Template: p.parseExpression(true)}
		p.expectName("as")
		n.Target = p.parseTargetName()
		n.WithContext = p.parseImportContext(false)
		return []Stmt{n}
	case "from":
		p.next()
		return []Stmt{p.parseFrom(at)}
	case "include":
		p.next()
		n := &Include{pos: at, Template: p.parseExpression(true)}
		if p.cur().isName("ignore") && p.look().isName("missing") {
			n.IgnoreMissing = true
			p.i += 2
		}
		n.WithContext = p.parseImportContext(true)
		return []Stmt{n}
	case "block", "extends", "autoescape":
		p.fail(t.line, "the '%s' tag is not supported", t.val)
	}
	popped = true
	p.tagStack = p.tagStack[:len(p.tagStack)-1]
	p.failUnknownTag(t)
	return nil
}

// innermost is _fail_ut_eof's last sentence: the innermost open block.
func (p *parser) innermost() string {
	if len(p.tagStack) == 0 {
		return ""
	}
	return " The innermost block that needs to be closed is '" + p.tagStack[len(p.tagStack)-1] + "'."
}

func (p *parser) parseIf(at pos) *If {
	root := &If{pos: at}
	node := root
	for {
		node.Test = p.parseTuple(tupleOpts{})
		node.Body = p.parseStatements(false, "elif", "else", "endif")
		t := p.next()
		switch t.val {
		case "elif":
			node = &If{pos: pos{t.line}}
			root.Elif = append(root.Elif, node)
			continue
		case "else":
			root.Else = p.parseStatements(true, "endif")
		}
		return root
	}
}

func (p *parser) parseFor(at pos) *For {
	n := &For{pos: at}
	n.Target = p.parseAssignTarget(targetOpts{tuple: true, endName: "in"})
	p.expectName("in")
	n.Iter = p.parseTuple(tupleOpts{endName: "recursive"})
	if p.skipName("if") {
		n.Test = p.parseExpression(true)
	}
	n.Recursive = p.skipName("recursive")
	n.Body = p.parseStatements(false, "endfor", "else")
	if p.next().val == "else" {
		n.Else = p.parseStatements(true, "endfor")
	}
	return n
}

func (p *parser) parseSet(at pos) Stmt {
	target := p.parseAssignTarget(targetOpts{tuple: true, namespace: true})
	if p.skipOp("=") {
		return &Set{at, target, p.parseTuple(tupleOpts{condExpr: true})}
	}
	filter := p.parseFilter(nil, false)
	return &SetBlock{at, target, filter, p.parseStatements(true, "endset")}
}

func (p *parser) parseWith(at pos) *With {
	n := &With{pos: at}
	for p.cur().kind != tokBlockEnd {
		if len(n.Targets) > 0 {
			p.expectOp(",")
		}
		n.Targets = append(n.Targets, p.parseAssignTarget(targetOpts{tuple: true}))
		p.expectOp("=")
		n.Values = append(n.Values, p.parseExpression(true))
	}
	n.Body = p.parseStatements(true, "endwith")
	return n
}

func (p *parser) parseSignature() (params []string, defaults []Expr) {
	p.expectOp("(")
	for !p.cur().isOp(")") {
		if len(params) > 0 {
			p.expectOp(",")
		}
		line := p.cur().line
		params = append(params, p.parseTargetName())
		if p.skipOp("=") {
			defaults = append(defaults, p.parseExpression(true))
		} else if len(defaults) > 0 {
			p.fail(line, "non-default argument follows default argument")
		}
	}
	p.expectOp(")")
	return params, defaults
}

func (p *parser) parseMacro(at pos) *Macro {
	n := &Macro{pos: at, Name: p.parseTargetName()}
	n.Params, n.Defaults = p.parseSignature()
	n.Body = p.parseStatements(true, "endmacro")
	return n
}

func (p *parser) parseCallBlock(at pos) *CallBlock {
	n := &CallBlock{pos: at}
	if p.cur().isOp("(") {
		n.Params, n.Defaults = p.parseSignature()
	}
	call, ok := p.parseExpression(true).(*Call)
	if !ok {
		p.fail(at.line, "expected call")
	}
	n.Call = call
	n.Body = p.parseStatements(true, "endcall")
	return n
}

func (p *parser) parseImportContext(def bool) bool {
	if p.cur().isAnyName("with", "without") && p.look().isName("context") {
		with := p.cur().val == "with"
		p.i += 2
		return with
	}
	return def
}

func (p *parser) parseFrom(at pos) *FromImport {
	n := &FromImport{pos: at, Template: p.parseExpression(true)}
	p.expectName("import")
	parseContext := func() bool {
		if p.cur().isAnyName("with", "without") && p.look().isName("context") {
			n.WithContext = p.cur().val == "with"
			p.i += 2
			return true
		}
		return false
	}
	for {
		if len(n.Names) > 0 {
			p.expectOp(",")
		}
		if p.cur().kind != tokName {
			p.expectKind(tokName)
		}
		if parseContext() {
			break
		}
		line := p.cur().line
		name := p.parseTargetName()
		if strings.HasPrefix(name, "_") {
			p.fail(line, "names starting with an underline can not be imported")
		}
		alias := name
		if p.skipName("as") {
			alias = p.parseTargetName()
		}
		n.Names = append(n.Names, [2]string{name, alias})
		if parseContext() || !p.cur().isOp(",") {
			break
		}
	}
	return n
}

var reservedNames = []string{"true", "false", "none", "True", "False", "None"}

func (p *parser) parseTargetName() string {
	t := p.expectKind(tokName)
	if slices.Contains(reservedNames, t.val) {
		p.fail(t.line, "can't assign to '%s'", t.val)
	}
	return t.val
}

type targetOpts struct {
	tuple     bool
	namespace bool
	endName   string
}

func (p *parser) parseAssignTarget(o targetOpts) Expr {
	line := p.cur().line
	var target Expr
	if o.tuple {
		target = p.parseTuple(tupleOpts{simplified: true, endName: o.endName, namespace: o.namespace})
	} else {
		target = p.parsePrimary(o.namespace)
	}
	if !canAssign(target) {
		p.fail(line, "can't assign to '%s'", describeExpr(target))
	}
	return target
}

func canAssign(e Expr) bool {
	switch e := e.(type) {
	case *Name:
		return !slices.Contains(reservedNames, e.Ident)
	case *NSRef:
		return true
	case *Tuple:
		for _, item := range e.Items {
			if !canAssign(item) {
				return false
			}
		}
		return true
	}
	return false
}

func describeExpr(e Expr) string {
	return strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", e), "*template."))
}

// Expressions.

func (p *parser) parseExpression(condExpr bool) Expr {
	p.pushDepth()
	defer func() { p.depth-- }()
	if condExpr {
		return p.parseCondExpr()
	}
	return p.parseOr()
}

func (p *parser) parseCondExpr() Expr {
	at := p.at()
	x := p.parseOr()
	for p.skipName("if") {
		test := p.parseOr()
		var els Expr
		if p.skipName("else") {
			p.pushDepth()
			els = p.parseCondExpr()
			p.depth--
		}
		x = &CondExpr{at, test, x, els}
		at = p.at()
	}
	return x
}

func (p *parser) parseOr() Expr {
	at := p.at()
	left := p.parseAnd()
	for p.skipName("or") {
		left = &BoolOp{at, "or", left, p.parseAnd()}
		at = p.at()
	}
	return left
}

func (p *parser) parseAnd() Expr {
	at := p.at()
	left := p.parseNot()
	for p.skipName("and") {
		left = &BoolOp{at, "and", left, p.parseNot()}
		at = p.at()
	}
	return left
}

func (p *parser) parseNot() Expr {
	if p.cur().isName("not") {
		p.pushDepth()
		defer func() { p.depth-- }()
		at := p.at()
		p.next()
		return &Unary{at, "not", p.parseNot()}
	}
	return p.parseCompare()
}

var compareOps = []string{"==", "!=", "<", "<=", ">", ">="}

func (p *parser) parseCompare() Expr {
	at := p.at()
	x := p.parseMath1()
	var ops []string
	var exprs []Expr
	for {
		t := p.cur()
		switch {
		case t.kind == tokOp && slices.Contains(compareOps, t.val):
			p.next()
			ops = append(ops, t.val)
		case p.skipName("in"):
			ops = append(ops, "in")
		case t.isName("not") && p.look().isName("in"):
			p.i += 2
			ops = append(ops, "notin")
		default:
			if ops == nil {
				return x
			}
			return &Compare{at, x, ops, exprs}
		}
		exprs = append(exprs, p.parseMath1())
	}
}

func (p *parser) parseMath1() Expr {
	at := p.at()
	left := p.parseConcat()
	for p.cur().isOp("+") || p.cur().isOp("-") {
		op := p.next().val
		left = &Binary{at, op, left, p.parseConcat()}
		at = p.at()
	}
	return left
}

func (p *parser) parseConcat() Expr {
	at := p.at()
	first := p.parseMath2()
	if !p.cur().isOp("~") {
		return first
	}
	items := []Expr{first}
	for p.skipOp("~") {
		items = append(items, p.parseMath2())
	}
	return &Concat{at, items}
}

func (p *parser) parseMath2() Expr {
	at := p.at()
	left := p.parsePow()
	for t := p.cur(); t.kind == tokOp && slices.Contains([]string{"*", "/", "//", "%"}, t.val); t = p.cur() {
		p.next()
		left = &Binary{at, t.val, left, p.parsePow()}
		at = p.at()
	}
	return left
}

func (p *parser) parsePow() Expr {
	at := p.at()
	left := p.parseUnary(true)
	for p.skipOp("**") {
		left = &Binary{at, "**", left, p.parseUnary(true)}
		at = p.at()
	}
	return left
}

func (p *parser) parseUnary(withFilter bool) Expr {
	at := p.at()
	var x Expr
	switch {
	case p.skipOp("-"):
		p.pushDepth()
		x = &Unary{at, "-", p.parseUnary(false)}
		p.depth--
	case p.skipOp("+"):
		p.pushDepth()
		x = &Unary{at, "+", p.parseUnary(false)}
		p.depth--
	default:
		x = p.parsePrimary(false)
	}
	x = p.parsePostfix(x)
	if withFilter {
		x = p.parseFilterExpr(x)
	}
	return x
}

func (p *parser) parsePrimary(namespace bool) Expr {
	t := p.cur()
	at := pos{t.line}
	switch t.kind {
	case tokName:
		p.next()
		switch t.val {
		case "true", "True":
			return &Const{at, true}
		case "false", "False":
			return &Const{at, false}
		case "none", "None":
			return &Const{at, nil}
		}
		if namespace && p.cur().isOp(".") {
			p.next()
			return &NSRef{at, t.val, p.expectKind(tokName).val}
		}
		return &Name{at, t.val}
	case tokString:
		p.next()
		var val strings.Builder
		val.WriteString(t.val)
		for p.cur().kind == tokString {
			val.WriteString(p.next().val)
		}
		return &Const{at, val.String()}
	case tokInteger:
		p.next()
		if v, err := strconv.ParseInt(t.val, 0, 64); err == nil {
			return &Const{at, v}
		}
		v, ok := new(big.Int).SetString(t.val, 0)
		if !ok {
			p.fail(t.line, "invalid integer literal %q", t.val)
		}
		return &Const{at, v}
	case tokFloat:
		p.next()
		v, err := strconv.ParseFloat(t.val, 64)
		if err != nil && v == 0 {
			p.fail(t.line, "invalid float literal %q", t.val)
		}
		return &Const{at, v}
	case tokOp:
		switch t.val {
		case "(":
			p.pushDepth()
			defer func() { p.depth-- }()
			p.next()
			x := p.parseTuple(tupleOpts{condExpr: true, explicitParens: true})
			p.expectOp(")")
			return x
		case "[":
			p.pushDepth()
			defer func() { p.depth-- }()
			return p.parseList()
		case "{":
			p.pushDepth()
			defer func() { p.depth-- }()
			return p.parseDict()
		}
	}
	p.fail(t.line, "unexpected '%s'", t.describe())
	return nil
}

type tupleOpts struct {
	simplified     bool // parse primaries only (assignment targets)
	condExpr       bool
	explicitParens bool
	namespace      bool
	endName        string // extra name token that ends the tuple
}

func (p *parser) isTupleEnd(endName string) bool {
	t := p.cur()
	switch t.kind {
	case tokVarEnd, tokBlockEnd:
		return true
	case tokOp:
		return t.val == ")"
	case tokName:
		return endName != "" && t.val == endName
	}
	return false
}

func (p *parser) parseTuple(o tupleOpts) Expr {
	at := p.at()
	var items []Expr
	isTuple := false
	for {
		if len(items) > 0 {
			p.expectOp(",")
		}
		if p.isTupleEnd(o.endName) {
			break
		}
		if o.simplified {
			items = append(items, p.parsePrimary(o.namespace))
		} else {
			items = append(items, p.parseExpression(o.condExpr))
		}
		if !p.cur().isOp(",") {
			break
		}
		isTuple = true
	}
	if !isTuple {
		if len(items) > 0 {
			return items[0]
		}
		if !o.explicitParens {
			p.fail(p.cur().line, "Expected an expression, got '%s'", p.cur().describe())
		}
	}
	return &Tuple{at, items}
}

func (p *parser) parseList() Expr {
	n := &List{pos: p.at()}
	p.expectOp("[")
	for !p.cur().isOp("]") {
		if len(n.Items) > 0 {
			p.expectOp(",")
		}
		if p.cur().isOp("]") {
			break
		}
		n.Items = append(n.Items, p.parseExpression(true))
	}
	p.expectOp("]")
	return n
}

func (p *parser) parseDict() Expr {
	n := &Dict{pos: p.at()}
	p.expectOp("{")
	for !p.cur().isOp("}") {
		if len(n.Keys) > 0 {
			p.expectOp(",")
		}
		if p.cur().isOp("}") {
			break
		}
		n.Keys = append(n.Keys, p.parseExpression(true))
		p.expectOp(":")
		n.Values = append(n.Values, p.parseExpression(true))
	}
	p.expectOp("}")
	return n
}

func (p *parser) parsePostfix(x Expr) Expr {
	for {
		t := p.cur()
		switch {
		case t.isOp(".") || t.isOp("["):
			x = p.parseSubscript(x)
		case t.isOp("("):
			x = p.parseCall(x)
		default:
			return x
		}
	}
}

func (p *parser) parseFilterExpr(x Expr) Expr {
	for {
		t := p.cur()
		switch {
		case t.isOp("|"):
			x = p.parseFilter(x, false)
		case t.isName("is"):
			x = p.parseTest(x)
		case t.isOp("("):
			x = p.parseCall(x)
		default:
			return x
		}
	}
}

func (p *parser) parseSubscript(x Expr) Expr {
	t := p.next()
	at := pos{t.line}
	if t.val == "." {
		attr := p.next()
		switch attr.kind {
		case tokName:
			return &Getattr{at, x, attr.val}
		case tokInteger:
			v, _ := strconv.ParseInt(attr.val, 0, 64)
			return &Getitem{at, x, &Const{pos{attr.line}, v}}
		}
		p.fail(attr.line, "expected name or number")
	}
	var args []Expr
	for !p.cur().isOp("]") {
		if len(args) > 0 {
			p.expectOp(",")
		}
		args = append(args, p.parseSubscribed())
	}
	p.expectOp("]")
	if len(args) == 1 {
		return &Getitem{at, x, args[0]}
	}
	return &Getitem{at, x, &Tuple{at, args}}
}

func (p *parser) parseSubscribed() Expr {
	at := p.at()
	s := &Slice{pos: at}
	if !p.skipOp(":") {
		x := p.parseExpression(true)
		if !p.skipOp(":") {
			return x
		}
		s.Start = x
	}
	sliceEnd := func() bool {
		t := p.cur()
		return t.isOp("]") || t.isOp(",")
	}
	if !p.cur().isOp(":") && !sliceEnd() {
		s.Stop = p.parseExpression(true)
	}
	if p.skipOp(":") && !sliceEnd() {
		s.Step = p.parseExpression(true)
	}
	return s
}

type callArgs struct {
	args     []Expr
	kwargs   []Keyword
	dynArgs  Expr
	dynKwarg Expr
}

func (p *parser) parseCallArgs() callArgs {
	var c callArgs
	p.expectOp("(")
	first := true
	for !p.cur().isOp(")") {
		if !first {
			p.expectOp(",")
			if p.cur().isOp(")") {
				break
			}
		}
		first = false
		line := p.cur().line
		switch {
		case p.skipOp("*"):
			if c.dynArgs != nil || c.dynKwarg != nil {
				p.fail(line, "invalid syntax for function call expression")
			}
			c.dynArgs = p.parseExpression(true)
		case p.skipOp("**"):
			if c.dynKwarg != nil {
				p.fail(line, "invalid syntax for function call expression")
			}
			c.dynKwarg = p.parseExpression(true)
		case p.cur().kind == tokName && p.look().isOp("="):
			if c.dynKwarg != nil {
				p.fail(line, "invalid syntax for function call expression")
			}
			name := p.next().val
			p.next()
			c.kwargs = append(c.kwargs, Keyword{name, p.parseExpression(true)})
		default:
			if c.dynArgs != nil || c.dynKwarg != nil || len(c.kwargs) > 0 {
				p.fail(line, "invalid syntax for function call expression")
			}
			c.args = append(c.args, p.parseExpression(true))
		}
	}
	p.expectOp(")")
	return c
}

func (p *parser) parseCall(fn Expr) Expr {
	at := p.at()
	c := p.parseCallArgs()
	return &Call{at, fn, c.args, c.kwargs, c.dynArgs, c.dynKwarg}
}

func (p *parser) parseDottedName() string {
	var name strings.Builder
	name.WriteString(p.expectKind(tokName).val)
	for p.skipOp(".") {
		name.WriteString("." + p.expectKind(tokName).val)
	}
	return name.String()
}

// parseFilter parses a chain of "|name(args)" applied to x. With inline, the
// first filter has no leading pipe ({% filter name %}).
func (p *parser) parseFilter(x Expr, inline bool) Expr {
	for p.cur().isOp("|") || inline {
		if !inline {
			p.next()
		}
		inline = false
		at := p.at()
		name := p.parseDottedName()
		var c callArgs
		if p.cur().isOp("(") {
			c = p.parseCallArgs()
		}
		x = &Filter{at, x, name, c.args, c.kwargs, c.dynArgs, c.dynKwarg}
	}
	return x
}

func (p *parser) parseTest(x Expr) Expr {
	at := p.at()
	p.expectName("is")
	n := &Test{pos: at, X: x}
	n.Negated = p.skipName("not")
	n.Name = p.parseDottedName()
	t := p.cur()
	switch {
	case t.isOp("("):
		c := p.parseCallArgs()
		n.Args, n.Kwargs, n.DynArgs, n.DynKwarg = c.args, c.kwargs, c.dynArgs, c.dynKwarg
	case (t.kind == tokName && !t.isAnyName("else", "or", "and")) ||
		t.kind == tokString || t.kind == tokInteger || t.kind == tokFloat ||
		t.isOp("[") || t.isOp("{"):
		if t.isName("is") {
			p.fail(t.line, "You cannot chain multiple tests with is")
		}
		n.Args = []Expr{p.parsePostfix(p.parsePrimary(false))}
	}
	return n
}
