package modelcalc

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokNumber
	tokIdent
	tokPlus
	tokMinus
	tokStar
	tokSlash
	tokCaret
	tokLParen
	tokRParen
	tokComma
	tokLT
	tokLE
	tokGT
	tokGE
	tokEQ
	tokNE
)

type token struct {
	kind tokenKind
	text string
	num  float64
}

type exprNode interface {
	eval(env map[string]float64) (float64, error)
}

type numberNode struct{ val float64 }

func (n numberNode) eval(map[string]float64) (float64, error) { return n.val, nil }

type identNode struct{ name string }

func (n identNode) eval(env map[string]float64) (float64, error) {
	v, ok := env[n.name]
	if !ok {
		return 0, fmt.Errorf("unknown variable %q", n.name)
	}
	return requireFiniteScalar(n.name, v)
}

type unaryNode struct {
	op   tokenKind
	expr exprNode
}

func (n unaryNode) eval(env map[string]float64) (float64, error) {
	v, err := n.expr.eval(env)
	if err != nil {
		return 0, err
	}
	if n.op == tokMinus {
		v = -v
	}
	return requireFiniteScalar("unary result", v)
}

type binaryNode struct {
	op    tokenKind
	left  exprNode
	right exprNode
}

func (n binaryNode) eval(env map[string]float64) (float64, error) {
	l, err := n.left.eval(env)
	if err != nil {
		return 0, err
	}
	r, err := n.right.eval(env)
	if err != nil {
		return 0, err
	}
	res, err := applyBinary(n.op, l, r)
	if err != nil {
		return 0, err
	}
	return requireFiniteScalar("expression result", res)
}

type callNode struct {
	name string
	args []exprNode
}

func (n callNode) eval(env map[string]float64) (float64, error) {
	if n.name == "if" {
		return evalIf(n.args, env)
	}
	vals := make([]float64, len(n.args))
	for i, arg := range n.args {
		v, err := arg.eval(env)
		if err != nil {
			return 0, err
		}
		vals[i] = v
	}
	res, err := applyFunc(n.name, vals)
	if err != nil {
		return 0, err
	}
	return requireFiniteScalar(n.name+"()", res)
}

// ParsedFormula is a validated, bounded AST ready for repeated evaluation.
type ParsedFormula struct {
	root exprNode
	refs []string
}

// References returns deduplicated variable names in first-seen order.
func (f *ParsedFormula) References() []string {
	if len(f.refs) == 0 {
		return nil
	}
	out := make([]string, len(f.refs))
	copy(out, f.refs)
	return out
}

// Eval evaluates the formula against env and rejects division by zero, NaN, and Inf.
func (f *ParsedFormula) Eval(env map[string]float64) (float64, error) {
	return f.root.eval(env)
}

// ParseFormula parses an arithmetic/comparison formula with bounded depth and node count.
func ParseFormula(src string) (*ParsedFormula, error) {
	tokens, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{tokens: tokens, seenRefs: make(map[string]struct{})}
	root, err := p.parseComparison(1)
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, newError(ErrFormulaSyntax, "", fmt.Errorf("unexpected token %q", p.peek().text))
	}
	return &ParsedFormula{root: root, refs: p.refs}, nil
}

type parser struct {
	tokens   []token
	pos      int
	nodes    int
	refs     []string
	seenRefs map[string]struct{}
}

func (p *parser) peek() token {
	if p.pos >= len(p.tokens) {
		return token{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *parser) next() token {
	tok := p.peek()
	p.pos++
	return tok
}

func (p *parser) countNode(depth int) error {
	if depth > MaxFormulaDepth {
		return newError(ErrFormulaLimit, "", fmt.Errorf("formula exceeds maximum nesting depth %d", MaxFormulaDepth))
	}
	p.nodes++
	if p.nodes > MaxFormulaNodes {
		return newError(ErrFormulaLimit, "", fmt.Errorf("formula exceeds maximum node count %d", MaxFormulaNodes))
	}
	return nil
}

func (p *parser) parseComparison(depth int) (exprNode, error) {
	left, err := p.parseAdditive(depth)
	if err != nil {
		return nil, err
	}
	for isComparisonOp(p.peek().kind) {
		op := p.next().kind
		right, err := p.parseAdditive(depth + 1)
		if err != nil {
			return nil, err
		}
		if err := p.countNode(depth); err != nil {
			return nil, err
		}
		left = binaryNode{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *parser) parseAdditive(depth int) (exprNode, error) {
	left, err := p.parseTerm(depth)
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokPlus || p.peek().kind == tokMinus {
		op := p.next().kind
		right, err := p.parseTerm(depth + 1)
		if err != nil {
			return nil, err
		}
		if err := p.countNode(depth); err != nil {
			return nil, err
		}
		left = binaryNode{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *parser) parseTerm(depth int) (exprNode, error) {
	left, err := p.parseUnary(depth)
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokStar || p.peek().kind == tokSlash {
		op := p.next().kind
		right, err := p.parseUnary(depth + 1)
		if err != nil {
			return nil, err
		}
		if err := p.countNode(depth); err != nil {
			return nil, err
		}
		left = binaryNode{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *parser) parseUnary(depth int) (exprNode, error) {
	if p.peek().kind == tokPlus || p.peek().kind == tokMinus {
		op := p.next().kind
		if err := p.countNode(depth); err != nil {
			return nil, err
		}
		expr, err := p.parseUnary(depth + 1)
		if err != nil {
			return nil, err
		}
		return unaryNode{op: op, expr: expr}, nil
	}
	return p.parsePower(depth)
}

func (p *parser) parsePower(depth int) (exprNode, error) {
	base, err := p.parsePrimary(depth)
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokCaret {
		return base, nil
	}
	p.next()
	if err := p.countNode(depth); err != nil {
		return nil, err
	}
	exp, err := p.parseUnary(depth + 1)
	if err != nil {
		return nil, err
	}
	return binaryNode{op: tokCaret, left: base, right: exp}, nil
}

func (p *parser) parsePrimary(depth int) (exprNode, error) {
	if err := p.countNode(depth); err != nil {
		return nil, err
	}
	tok := p.next()
	switch tok.kind {
	case tokNumber:
		return numberNode{val: tok.num}, nil
	case tokIdent:
		if p.peek().kind == tokLParen {
			return p.parseCall(tok.text, depth+1)
		}
		p.recordRef(tok.text)
		return identNode{name: tok.text}, nil
	case tokLParen:
		return p.parseGrouped(depth + 1)
	default:
		return nil, newError(ErrFormulaSyntax, "", fmt.Errorf("unexpected token %q", tok.text))
	}
}

func (p *parser) parseGrouped(depth int) (exprNode, error) {
	expr, err := p.parseComparison(depth)
	if err != nil {
		return nil, err
	}
	if p.next().kind != tokRParen {
		return nil, newError(ErrFormulaSyntax, "", errors.New("expected closing parenthesis"))
	}
	return expr, nil
}

func (p *parser) parseCall(name string, depth int) (exprNode, error) {
	p.next() // consume '('
	var args []exprNode
	if p.peek().kind != tokRParen {
		for {
			arg, err := p.parseComparison(depth)
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			if p.peek().kind != tokComma {
				break
			}
			p.next()
		}
	}
	if p.next().kind != tokRParen {
		return nil, newError(ErrFormulaSyntax, "", fmt.Errorf("expected closing parenthesis in call to %s", name))
	}
	if err := validateCallArity(name, len(args)); err != nil {
		return nil, newError(ErrFormulaSyntax, "", err)
	}
	return callNode{name: name, args: args}, nil
}

func (p *parser) recordRef(name string) {
	if _, seen := p.seenRefs[name]; seen {
		return
	}
	p.seenRefs[name] = struct{}{}
	p.refs = append(p.refs, name)
}

func validateCallArity(name string, argc int) error {
	switch name {
	case "abs", "sqrt", "log", "exp", "round", "floor", "ceil":
		return expectArity(name, argc, 1)
	case "if":
		return expectArity(name, argc, 3)
	case "min", "max":
		if argc < 1 {
			return fmt.Errorf("%s expects at least 1 argument", name)
		}
		return nil
	default:
		return fmt.Errorf("unknown function %q", name)
	}
}

func expectArity(name string, got, want int) error {
	if got != want {
		return fmt.Errorf("%s expects %d argument(s), got %d", name, want, got)
	}
	return nil
}

func isComparisonOp(k tokenKind) bool {
	return k == tokLT || k == tokLE || k == tokGT || k == tokGE || k == tokEQ || k == tokNE
}

func applyBinary(op tokenKind, l, r float64) (float64, error) {
	switch op {
	case tokPlus:
		return l + r, nil
	case tokMinus:
		return l - r, nil
	case tokStar:
		return l * r, nil
	case tokSlash:
		if r == 0 {
			return 0, errors.New("division by zero")
		}
		return l / r, nil
	case tokCaret:
		return math.Pow(l, r), nil
	default:
		return applyComparison(op, l, r), nil
	}
}

func applyComparison(op tokenKind, l, r float64) float64 {
	var ok bool
	switch op {
	case tokLT:
		ok = l < r
	case tokLE:
		ok = l <= r
	case tokGT:
		ok = l > r
	case tokGE:
		ok = l >= r
	case tokEQ:
		ok = l == r
	case tokNE:
		ok = l != r
	}
	if ok {
		return 1
	}
	return 0
}

func evalIf(args []exprNode, env map[string]float64) (float64, error) {
	cond, err := args[0].eval(env)
	if err != nil {
		return 0, err
	}
	if cond != 0 {
		return args[1].eval(env)
	}
	return args[2].eval(env)
}

func applyFunc(name string, vals []float64) (float64, error) {
	switch name {
	case "abs":
		return math.Abs(vals[0]), nil
	case "sqrt":
		if vals[0] < 0 {
			return 0, fmt.Errorf("sqrt of negative value %g", vals[0])
		}
		return math.Sqrt(vals[0]), nil
	case "log":
		if vals[0] <= 0 {
			return 0, fmt.Errorf("log of non-positive value %g", vals[0])
		}
		return math.Log(vals[0]), nil
	case "exp":
		return math.Exp(vals[0]), nil
	case "round":
		return math.Round(vals[0]), nil
	case "floor":
		return math.Floor(vals[0]), nil
	case "ceil":
		return math.Ceil(vals[0]), nil
	case "min":
		return sliceMin(vals), nil
	case "max":
		return sliceMax(vals), nil
	default:
		return 0, fmt.Errorf("unknown function %q", name)
	}
}

func sliceMin(vals []float64) float64 {
	best := vals[0]
	for _, v := range vals[1:] {
		best = min(best, v)
	}
	return best
}

func sliceMax(vals []float64) float64 {
	best := vals[0]
	for _, v := range vals[1:] {
		best = max(best, v)
	}
	return best
}

func requireFiniteScalar(label string, v float64) (float64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%s is not a finite number", label)
	}
	return v, nil
}

func tokenize(src string) ([]token, error) {
	if strings.TrimSpace(src) == "" {
		return nil, newError(ErrFormulaSyntax, "", errors.New("formula is empty"))
	}
	var tokens []token
	for i := 0; i < len(src); {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		tok, next, err := scanToken(src, i)
		if err != nil {
			return nil, newError(ErrFormulaSyntax, "", err)
		}
		tokens = append(tokens, tok)
		i = next
	}
	tokens = append(tokens, token{kind: tokEOF})
	return tokens, nil
}

func scanToken(src string, i int) (token, int, error) {
	ch := src[i]
	if isDigit(ch) || (ch == '.' && i+1 < len(src) && isDigit(src[i+1])) {
		return scanNumber(src, i)
	}
	if isIdentStart(ch) {
		return scanIdent(src, i)
	}
	if tok, next, ok := scanComparison(src, i); ok {
		return tok, next, nil
	}
	return scanSingleChar(ch, i)
}

func scanSingleChar(ch byte, i int) (token, int, error) {
	switch ch {
	case '+':
		return token{kind: tokPlus, text: "+"}, i + 1, nil
	case '-':
		return token{kind: tokMinus, text: "-"}, i + 1, nil
	case '*':
		return token{kind: tokStar, text: "*"}, i + 1, nil
	case '/':
		return token{kind: tokSlash, text: "/"}, i + 1, nil
	case '^':
		return token{kind: tokCaret, text: "^"}, i + 1, nil
	case '(':
		return token{kind: tokLParen, text: "("}, i + 1, nil
	case ')':
		return token{kind: tokRParen, text: ")"}, i + 1, nil
	case ',':
		return token{kind: tokComma, text: ","}, i + 1, nil
	default:
		return token{}, 0, fmt.Errorf("unexpected character %q at position %d", ch, i)
	}
}

func scanComparison(src string, i int) (token, int, bool) {
	if i+1 < len(src) {
		switch src[i : i+2] {
		case "<=":
			return token{kind: tokLE, text: "<="}, i + 2, true
		case ">=":
			return token{kind: tokGE, text: ">="}, i + 2, true
		case "==":
			return token{kind: tokEQ, text: "=="}, i + 2, true
		case "!=":
			return token{kind: tokNE, text: "!="}, i + 2, true
		}
	}
	switch src[i] {
	case '<':
		return token{kind: tokLT, text: "<"}, i + 1, true
	case '>':
		return token{kind: tokGT, text: ">"}, i + 1, true
	default:
		return token{}, 0, false
	}
}

func scanNumber(src string, start int) (token, int, error) {
	i := start
	for i < len(src) && isDigit(src[i]) {
		i++
	}
	if i < len(src) && src[i] == '.' {
		i++
		for i < len(src) && isDigit(src[i]) {
			i++
		}
	}
	if i < len(src) && (src[i] == 'e' || src[i] == 'E') {
		i = scanExponent(src, i)
	}
	text := src[start:i]
	val, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return token{}, 0, fmt.Errorf("invalid number %q", text)
	}
	return token{kind: tokNumber, text: text, num: val}, i, nil
}

func scanExponent(src string, i int) int {
	i++
	if i < len(src) && (src[i] == '+' || src[i] == '-') {
		i++
	}
	for i < len(src) && isDigit(src[i]) {
		i++
	}
	return i
}

func scanIdent(src string, start int) (token, int, error) {
	i := start + 1
	for i < len(src) && isIdentPart(src[i]) {
		i++
	}
	text := src[start:i]
	return token{kind: tokIdent, text: text}, i, nil
}

func isDigit(ch byte) bool      { return ch >= '0' && ch <= '9' }
func isIdentStart(ch byte) bool { return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' }
func isIdentPart(ch byte) bool  { return isIdentStart(ch) || isDigit(ch) }
