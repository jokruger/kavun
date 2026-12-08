package parser

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/hint"
)

type bailout struct{}

var stmtStart = map[token.Token]bool{
	tokens.Break:    true,
	tokens.Continue: true,
	tokens.For:      true,
	tokens.If:       true,
	tokens.Return:   true,
	tokens.Export:   true,
	tokens.Var:      true,
}

// Error represents a parser error.
type Error struct {
	Pos ast.SourceFilePos
	Msg string

	// Hint is advice for the author — what to write instead — or "" for none, computed when the error is made.
	// Error() never includes it.
	Hint string
}

func (e Error) Error() string {
	if e.Pos.Filename != "" || e.Pos.IsValid() {
		return fmt.Sprintf("Parse Error: %s\n\tat %s", e.Msg, e.Pos)
	}
	return fmt.Sprintf("Parse Error: %s", e.Msg)
}

// ErrorList is a collection of parser errors.
type ErrorList []*Error

// Add adds a new parser error to the collection.
func (p *ErrorList) Add(pos ast.SourceFilePos, msg string) {
	*p = append(*p, &Error{Pos: pos, Msg: msg})
}

// addHint adds a parser error with a hint.
func (p *ErrorList) addHint(pos ast.SourceFilePos, msg, hint string) {
	*p = append(*p, &Error{Pos: pos, Msg: msg, Hint: hint})
}

// Len returns the number of elements in the collection.
func (p ErrorList) Len() int {
	return len(p)
}

func (p ErrorList) Swap(i, j int) {
	p[i], p[j] = p[j], p[i]
}

func (p ErrorList) Less(i, j int) bool {
	e := &p[i].Pos
	f := &p[j].Pos

	if e.Filename != f.Filename {
		return e.Filename < f.Filename
	}
	if e.Line != f.Line {
		return e.Line < f.Line
	}
	if e.Column != f.Column {
		return e.Column < f.Column
	}
	return p[i].Msg < p[j].Msg
}

// Sort sorts the collection.
func (p ErrorList) Sort() {
	sort.Sort(p)
}

func (p ErrorList) Error() string {
	switch len(p) {
	case 0:
		return "no errors"
	case 1:
		return p[0].Error()
	}
	return fmt.Sprintf("%s (and %d more errors)", p[0], len(p)-1)
}

// Unwrap answers the errors of the list, so errors.As(err, &perr) with a *Error target reaches the first one.
func (p ErrorList) Unwrap() []error {
	errs := make([]error, len(p))
	for i, e := range p {
		errs[i] = e
	}
	return errs
}

// Err returns an error.
func (p ErrorList) Err() error {
	if len(p) == 0 {
		return nil
	}
	return p
}

// Parser parses the Kavun source files.
type Parser struct {
	file      *ast.SourceFile
	errors    ErrorList
	scanner   *Scanner
	pos       core.Pos
	token     token.Token
	tokenLit  string
	leadHint  string   // the table C hint of the innermost statement being parsed, when it begins with a word (wordHint)
	opWord    string   // the last identifier operand, or the callee identifier of the last call of one (wordHint)
	opNext    core.Pos // the position of the token right after opWord (after the call's ')' when opCall)
	opCall    bool     // opWord is the callee of a call: opNext follows its )
	inParams  bool     // parsing a parameter list: its names are no words from other languages
	exprLevel int      // < 0: in control clause, >= 0: in expression
	forInLHS  bool     // parsing potential for-in lhs; keep `in` for stmt parsing
	forInNest int      // parentheses nesting while parsing potential for-in lhs
	syncPos   core.Pos // last sync position
	syncCount int      // number of advance calls without progress
	trace     bool
	indent    int
	traceOut  io.Writer

	// thenBranch: the next parseExpr is the `then` branch of a conditional value (refuseTernary's hint); parseExpr
	// clears it
	thenBranch bool
	ternary    ternaryError // the last ternary refused with a hint (parseSimpleStmt)
	reports    int          // errors reported, the ones dropped (one per line) included
	// ternaryReports: the reports of refused ternaries (refuseTernary); ternaries: their nodes, in the order their
	// parse ended
	ternaryReports int
	ternaries      []*expression.Conditional
}

// NewParser creates a Parser.
func NewParser(file *ast.SourceFile, src []byte, trace io.Writer) *Parser {
	p := &Parser{
		file:     file,
		trace:    trace != nil,
		traceOut: trace,
	}
	p.scanner = NewScanner(p.file, src,
		func(pos ast.SourceFilePos, msg string) {
			p.errors.Add(pos, msg)
		}, 0)
	p.scanner.hintHandler = func(pos ast.SourceFilePos, msg, hint string) {
		p.errors.addHint(pos, msg, hint)
	}
	p.next()
	return p
}

// ParseFile parses the source and returns an AST file unit.
func (p *Parser) ParseFile() (file *ast.File, err error) {
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
		}

		p.errors.Sort()
		err = p.errors.Err()
	}()

	if p.trace {
		defer untracep(tracep(p, "File"))
	}

	if p.errors.Len() > 0 {
		return nil, p.errors.Err()
	}

	stmts := p.parseStmtList()
	p.expect(tokens.EOF)
	if p.errors.Len() > 0 {
		return nil, p.errors.Err()
	}

	file = &ast.File{
		InputFile: p.file,
		Stmts:     stmts,
	}
	return
}

func (p *Parser) parseExpr() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "Expression"))
	}

	then := p.thenBranch
	p.thenBranch = false
	if p.token == tokens.If {
		return p.parseConditional() // the conditional value, `if c then a else b`
	}

	reports := p.reports - p.ternaryReports
	expr := p.parseBinaryExpr(token.LowestPrec + 1)

	// range literal: "low..high" or "low..high:step", sugar for range(low, high[, step]). Kept out of the
	// binary-operator precedence table (see token.Precedence) so plain parseBinaryExpr/parseExprNoRange never
	// consume it — that's what lets parseIndexOrSlice take "x[low..high]" as a key list without a step, and refuse
	// '..' where a slice bound is expected. Building the range here rather than in parseBinaryExpr's own loop, then
	// feeding the result back into continueBinaryExpr, lets looser operators that follow attach normally, e.g.
	// "1..5 == range(1,5)" parses as "(1..5) == range(1,5)", not a dangling '==' after the range.
	if p.token == tokens.DotDot {
		expr = p.parseRangeExpr(expr)
		expr = p.continueBinaryExpr(expr, token.LowestPrec+1)
	}

	// `c ? a : b`: there is no ternary
	if p.token == tokens.Question {
		return p.refuseTernary(expr, reports, then)
	}
	return expr
}

// parseExprNoRange parses a full expression except for the trailing "..high[:step]" range suffix (a conditional
// value's last branch is a full expression). It is used by
// parseExpr (which adds the range suffix back on) and by parseIndexOrSlice, which must see an unconsumed DotDot
// token itself: a key's range takes no step there, and a slice bound takes no range (see parseKeyItem).
func (p *Parser) parseExprNoRange() ast.Expression {
	if p.token == tokens.If {
		return p.parseConditional() // a key or slice bound ends where the conditional value ends: it takes it bare
	}
	return p.parseBinaryExpr(token.LowestPrec + 1)
}

// rangeHighPrec is the minimum precedence used when parsing the "high" (and "step") operand of a bare range
// literal. It is the additive operators' precedence (see token.Precedence) — above the comparisons and '??' — so that
// e.g. "for x in 1..n < len(arr)" parses as "(1..n) < len(arr)" rather than swallowing "n < len(arr)" into the
// range's high bound, and "1..n ?? m" as "(1..n) ?? m".
const rangeHighPrec = 5

// parseRangeExpr parses the "..high[:step]" suffix of a bare range literal, given the already-parsed low operand,
// producing an *expression.Range — a distinct node type from *expression.Slice, since a bare range is a
// value-producing expression (sugar for range(low, high[, step])), not an operation on a receiver. Only used outside
// of index/slice brackets (see parseExpr); inside them parseKeyItem builds the range of x[low..high], a list of
// keys, without a step.
func (p *Parser) parseRangeExpr(low ast.Expression) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "RangeExpression"))
	}

	p.expect(tokens.DotDot)
	high := p.parseBinaryExpr(rangeHighPrec)

	var step ast.Expression
	if p.token == tokens.Colon {
		p.next()
		step = p.parseBinaryExpr(rangeHighPrec)
	}

	return &expression.Range{
		Low:  low,
		High: high,
		Step: step,
	}
}

func (p *Parser) parseBinaryExpr(prec1 int) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "BinaryExpression"))
	}

	return p.continueBinaryExpr(p.parseUnaryExpr(), prec1)
}

// continueBinaryExpr runs the binary-operator precedence climb starting from an already-parsed operand x, rather
// than parsing x itself via parseUnaryExpr. Factored out of parseBinaryExpr so parseExpr can build a range literal
// out-of-band (see parseRangeExpr) and then resume the climb with the range as the new left operand, letting looser
// trailing operators (comparison, logical) attach to it normally.
//
// The comparisons the climb joins are collected (comparisonChain) and checked when the run of them ends: a comparison
// whose operand is an unparenthesized comparison, or an unparenthesized '!', is a parse error (checkComparisons).
// The climb of a whole expression (prec1 is the lowest) is then checked for '??' next to '&&', '||' or a comparison
// without parentheses (checkFallbacks).
func (p *Parser) continueBinaryExpr(x ast.Expression, prec1 int) ast.Expression {
	nerr := len(p.errors)
	x = p.climbBinaryExpr(x, prec1)
	if prec1 == token.LowestPrec+1 {
		p.checkFallbacks(x, nerr)
	}
	return x
}

// climbBinaryExpr is the precedence climb of continueBinaryExpr.
func (p *Parser) climbBinaryExpr(x ast.Expression, prec1 int) ast.Expression {
	var chain comparisonChain
	for {
		op, prec := p.token, p.token.Precedence()
		if p.forInLHS && p.forInNest == 0 && op == tokens.In {
			p.checkComparisons(&chain)
			return x
		}
		if op == tokens.NotKw && p.peekToken() == tokens.In {
			if p.forInLHS && p.forInNest == 0 {
				p.checkComparisons(&chain)
				return x
			}

			const notInPrec = 3 // same precedence level as `in`
			if notInPrec < prec1 {
				p.checkComparisons(&chain)
				return x
			}

			notPos := p.expect(tokens.NotKw)
			inPos := p.expect(tokens.In)
			y := p.parseBinaryExpr(notInPrec + 1)
			lhs := x
			x = &expression.Unary{
				Token:    tokens.Not,
				TokenPos: notPos,
				Expr: &expression.Binary{
					LHS:      x,
					RHS:      y,
					Token:    tokens.In,
					TokenPos: inPos,
				},
			}
			chain.join(lhs, y, notInOp, notPos, x) // the marker: `not in` desugars to !(in)
			continue
		}
		if prec < prec1 {
			p.checkComparisons(&chain)
			return x
		}
		if !isComparison(op) {
			p.checkComparisons(&chain)
		}

		pos := p.expect(op)

		y := p.parseBinaryExpr(prec + 1)

		lhs := x
		x = &expression.Binary{
			LHS:      x,
			RHS:      y,
			Token:    op,
			TokenPos: pos,
		}
		if isComparison(op) {
			chain.join(lhs, y, op, pos, x)
		}
	}
}

func (p *Parser) parseUnaryExpr() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "UnaryExpression"))
	}

	switch p.token {
	case tokens.Add, tokens.Sub, tokens.Not, tokens.Xor:
		pos, op := p.pos, p.token
		p.next()
		x := p.parseUnaryExpr()
		return &expression.Unary{
			Token:    op,
			TokenPos: pos,
			Expr:     x,
		}
	}
	return p.parsePrimaryExpr()
}

func (p *Parser) parsePrimaryExpr() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "PrimaryExpression"))
	}

	x := p.parseOperand()
	if id, ok := x.(*expression.Identifier); ok {
		p.opWord, p.opNext, p.opCall = id.Name, p.pos, false
	}

L:
	for {
		switch p.token {
		case tokens.Period:
			p.next()

			// x.?name: the selector's soft slot
			soft := false
			if p.token == tokens.Question {
				soft = true
				p.next()
			}
			switch {
			case p.token == tokens.Ident:
				x = p.parseSelector(x, soft)
			case p.token == tokens.LParen && !soft:
				x = p.parseNameList(x) // x.(a, ?b): the selector, pointwise
			case p.token == tokens.LParen:
				pos := p.pos
				p.errorHint(pos, softNameListMsg, softNameListHint) // x.?(a)
				p.advance(stmtStart)
				return &expression.Invalid{From: pos, To: p.pos}
			case p.token == tokens.LBrack && !soft:
				pos := p.pos
				p.errorHint(pos, dotBrackMsg, dotBrackHint) // x.[a]
				p.advance(stmtStart)
				return &expression.Invalid{From: pos, To: p.pos}
			default:
				pos := p.pos
				p.errorExpected(pos, "selector")
				p.advance(stmtStart)
				return &expression.Invalid{From: pos, To: p.pos}
			}
		case tokens.LBrack:
			x = p.parseIndexOrSlice(x)
		case tokens.At:
			x = p.parseSubset(x)
		case tokens.LParen:
			callee := x
			x = p.parseCall(x)
			if id, ok := callee.(*expression.Identifier); ok {
				p.opWord, p.opNext, p.opCall = id.Name, p.pos, true
			}
		default:
			break L
		}
	}
	return x
}

func (p *Parser) parseCall(x ast.Expression) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "Call"))
	}

	lparen := p.expect(tokens.LParen)
	p.exprLevel++

	var list []ast.Expression
	var ellipsis core.Pos
	for p.token != tokens.RParen && p.token != tokens.EOF && !ellipsis.IsValid() {
		list = append(list, p.parseExpr())
		if p.token == tokens.Ellipsis {
			ellipsis = p.pos
			p.next()
		}
		if !p.expectComma(tokens.RParen, "call argument") {
			break
		}
	}

	p.exprLevel--
	rparen := p.expect(tokens.RParen)

	// Distinguish method call from regular function call.
	if sel, ok := x.(*expression.Selector); ok {
		// parseSelector currently stores selector as scalar.String from an identifier.
		if method, ok := sel.Sel.(*scalar.String); ok {
			return &expression.MethodCall{
				Object:     sel.Expr,
				MethodName: method.Value,
				MethodPos:  method.ValuePos,
				LParen:     lparen,
				RParen:     rparen,
				Ellipsis:   ellipsis,
				Args:       list,
				Soft:       sel.Soft,
			}
		}
		// Defensive fallback: if selector is ever not identifier-based.
		return &expression.Invalid{From: sel.Pos(), To: rparen}
	}

	return &expression.Call{
		Func:     x,
		LParen:   lparen,
		RParen:   rparen,
		Ellipsis: ellipsis,
		Args:     list,
	}
}

func (p *Parser) expectComma(closing token.Token, want string) bool {
	if p.token == tokens.Comma {
		p.next()

		if p.token == closing {
			p.errorExpected(p.pos, want)
			return false
		}
		return true
	}

	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		p.next()
	}
	return false
}

func (p *Parser) parseIndexOrSlice(x ast.Expression) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "IndexOrSlice"))
	}

	lbrack := p.expect(tokens.LBrack)
	p.exprLevel++

	// A '?' before the first slot marks it soft: the key x[?k], or the low bound x[?lo:hi] — which of the two is
	// known once a ':' is seen. A '?' before the high bound marks it soft (x[lo:?hi]); the step takes none.
	//
	// Inside the brackets "lo..hi" is the range expression — a list of keys (x[0..2] is x[0, 1]); the slice is
	// spelled with ':' only. A conditional value is a key or a bound as it is (x[if c then 1 else 2]).
	softLow := p.parseSoftMark()
	var first ast.Expression
	firstRange := false
	switch {
	case p.token == tokens.DotDot:
		p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[..hi]
		p.token = tokens.Colon                            // recover as the slice it was meant to be
	case p.token == tokens.Colon, softLow && p.token == tokens.RBrack:
	default:
		first, firstRange = p.parseKeyItem()
	}

	if p.token == tokens.Comma {
		return p.parseKeyList(x, lbrack, expression.KeyItem{Key: first, Soft: softLow})
	}

	var index [3]ast.Expression
	index[0] = first
	numSeps := 0
	softHigh := false
	if p.token == tokens.Colon {
		if firstRange {
			p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[lo..hi:step]
		}
		numSeps++
		p.next()

		if p.token != tokens.RBrack && p.token != tokens.EOF {
			softHigh = p.parseSoftMark()
			if p.token != tokens.Colon && !(softHigh && p.token == tokens.RBrack) {
				index[1] = p.parseExprNoRange()
			}
		}
	}
	if numSeps > 0 && p.token == tokens.Colon {
		numSeps++
		p.next()

		if p.token != tokens.RBrack && p.token != tokens.EOF {
			if p.token == tokens.Question {
				p.error(p.pos, softStepMsg)
				p.next()
			}
			index[2] = p.parseExprNoRange()
		}
	}
	if numSeps > 0 && p.token == tokens.DotDot {
		p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[lo:hi..]
		p.next()
		if p.token != tokens.RBrack && p.token != tokens.EOF {
			p.parseExprNoRange()
		}
	}
	if numSeps > 0 && p.token == tokens.Comma {
		p.errorHint(p.pos, keyListSliceMsg, keyListSliceHint) // x[0:2, 4], x[0:2,]
		p.parseKeyItems(nil, tokens.RBrack)
	}

	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		p.next() // a newline before ']'
	}
	p.exprLevel--
	rbrack := p.expect(tokens.RBrack)

	if numSeps > 0 {
		// slice expression
		return &expression.Slice{
			Expr:     x,
			LBrack:   lbrack,
			RBrack:   rbrack,
			Low:      index[0],
			High:     index[1],
			Step:     index[2],
			SoftLow:  softLow,
			SoftHigh: softHigh,
		}
	}
	return &expression.Index{
		Expr:   x,
		LBrack: lbrack,
		RBrack: rbrack,
		Index:  index[0],
		Soft:   softLow,
	}
}

// parseKeyItem parses one key of an index slot or a key list: an expression, where "lo..hi" is the range expression
// (a list of keys). It answers whether the item is a bare range, whose ':' is refused — the slice is spelled
// x[lo:hi], never x[lo..hi:step].
func (p *Parser) parseKeyItem() (ast.Expression, bool) {
	x := p.parseExprNoRange()
	if p.token != tokens.DotDot {
		return x, false
	}
	pos := p.pos
	p.next()
	switch p.token {
	case tokens.RBrack, tokens.RParen, tokens.Comma, tokens.Colon, tokens.EOF:
		p.errorHint(pos, rangeSliceMsg, rangeSliceHint) // x[lo..], x[lo..:step], x@(lo..)
		return x, false
	case tokens.Question:
		p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[?lo..?hi]
		p.next()
	}
	high := p.parseBinaryExpr(rangeHighPrec)
	r := p.continueBinaryExpr(&expression.Range{Low: x, High: high}, token.LowestPrec+1)
	_, bare := r.(*expression.Range)
	return r, bare
}

// parseKeyList parses the rest of a key list x[k1, ?k2, …] after its first item: each item a key or a list of keys,
// optionally marked '?'. A trailing comma and a newline before ']' are accepted, as in an array literal; after one
// key the comma makes it a key list of one (x[k,] answers an array of one, x[k] the bare part).
func (p *Parser) parseKeyList(x ast.Expression, lbrack core.Pos, first expression.KeyItem) ast.Expression {
	if first.Key == nil {
		p.errorExpected(p.pos, "key") // x[, k], x[,]
	}
	items := p.parseKeyItems([]expression.KeyItem{first}, tokens.RBrack)
	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		p.next() // a newline before ']'
	}
	p.exprLevel--
	rbrack := p.expect(tokens.RBrack)
	return &expression.IndexList{Expr: x, LBrack: lbrack, Items: items, RBrack: rbrack}
}

// parseKeyItems parses the items of a key list that follow a comma — ", ?k", ", list" — appending them to items,
// up to the closing token (']', or the ')' of a subset access; not consumed). A trailing comma, and a newline before
// the closing token, end the list. A slice among the items, or a range without its low bound, is refused.
func (p *Parser) parseKeyItems(items []expression.KeyItem, closing token.Token) []expression.KeyItem {
	for p.token == tokens.Comma {
		p.next()
		if p.token == closing {
			break
		}
		if p.token == tokens.Semicolon && p.tokenLit == "\n" && p.peekToken() == closing {
			p.next()
			break
		}
		soft := p.parseSoftMark()
		if p.token == tokens.Comma || p.token == closing {
			if !soft {
				p.errorExpected(p.pos, "key")
			}
			continue
		}
		if p.token == tokens.DotDot {
			p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[0, ..2]
			p.next()
			if p.token == tokens.Comma || p.token == closing || p.token == tokens.EOF {
				continue
			}
		}
		key, _ := p.parseKeyItem()
		items = append(items, expression.KeyItem{Key: key, Soft: soft})
		p.refuseSliceItem()
	}
	return items
}

// refuseSliceItem reports the ':' of a slice written as an item of a key list (x[0, 2:4], x[0, 1:2:3]) and skips
// its bounds.
func (p *Parser) refuseSliceItem() {
	for p.token == tokens.Colon {
		p.errorHint(p.pos, keyListSliceMsg, keyListSliceHint)
		p.next()
		switch p.token {
		case tokens.RBrack, tokens.RParen, tokens.Comma, tokens.Colon, tokens.EOF:
		default:
			p.parseExprNoRange()
		}
	}
}

// parseSubset parses the subset access after its receiver: x@(k1, ?k2, list) — '@' and a parenthesised list of
// exactly the items of the key list of x[…], one item or more, never a slice. Nothing else follows '@': no bare
// operand (x@l is x@(l)), no name form.
func (p *Parser) parseSubset(x ast.Expression) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "Subset"))
	}

	at := p.expect(tokens.At)
	if p.token != tokens.LParen {
		p.errorHint(at, subsetParenMsg, subsetParenHint) // x@l, x@10, x@[1, 2], x@.(a, b)
		p.advance(stmtStart)
		return &expression.Invalid{From: at, To: p.pos}
	}

	lparen := p.expect(tokens.LParen)
	p.exprLevel++
	var items []expression.KeyItem
	if p.token == tokens.RParen {
		p.error(lparen, emptySubsetMsg) // x@()
	} else {
		soft := p.parseSoftMark()
		switch {
		case p.token == tokens.DotDot:
			p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x@(..2)
			p.next()
		case p.token == tokens.Colon:
			p.errorHint(p.pos, subsetSliceMsg, subsetSliceHint) // x@(:2)
		case p.token == tokens.Comma:
			p.errorExpected(p.pos, "key") // x@(, k), x@(,)
		}
		if p.token != tokens.Comma && p.token != tokens.RParen && p.token != tokens.Colon && p.token != tokens.EOF {
			key, _ := p.parseKeyItem()
			items = append(items, expression.KeyItem{Key: key, Soft: soft})
		}
		if p.token == tokens.Colon {
			p.errorHint(p.pos, subsetSliceMsg, subsetSliceHint) // x@(0:2)
			p.refuseSliceItem()
		}
		items = p.parseKeyItems(items, tokens.RParen)
	}
	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		p.next() // a newline before ')'
	}
	p.exprLevel--
	rparen := p.expect(tokens.RParen)
	return &expression.IndexList{Expr: x, At: at, Subset: true, LBrack: lparen, Items: items, RBrack: rparen}
}

// parseNameList parses the name form x.(a, ?b, …) after its '.': one selector name or more, each optionally marked
// '?' — names only, as a parameter list holds them. A trailing comma and a newline before ')' are accepted, as in
// an array literal.
func (p *Parser) parseNameList(x ast.Expression) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "NameList"))
	}

	lparen := p.expect(tokens.LParen)
	p.exprLevel++

	var names []expression.NameItem
	for p.token != tokens.RParen && p.token != tokens.EOF {
		soft := false
		if p.token == tokens.Question {
			soft = true
			p.next()
		}
		if p.token != tokens.Ident {
			p.errorHint(p.pos, nameItemMsg, nameItemHint) // x.(1), x.("a"), x.(a + b)
			p.advance(stmtStart)
			p.exprLevel--
			return &expression.Invalid{From: lparen, To: p.pos}
		}
		id := p.parseIdent()
		names = append(names, expression.NameItem{Name: id.Name, NamePos: id.NamePos, Soft: soft})

		if p.token == tokens.Comma {
			p.next()
			if p.token == tokens.Semicolon && p.tokenLit == "\n" && p.peekToken() == tokens.RParen {
				p.next() // a trailing comma, then a newline before ')'
			}
			continue
		}
		if p.token == tokens.Semicolon && p.tokenLit == "\n" {
			p.next() // a newline before ')'
			if p.token != tokens.RParen && p.token != tokens.EOF {
				p.errorExpected(p.pos, "')'") // x.(a⏎, b): a newline ends the list, as in an array literal
				p.advance(stmtStart)
				p.exprLevel--
				return &expression.Invalid{From: lparen, To: p.pos}
			}
		}
		if p.token != tokens.RParen && p.token != tokens.EOF {
			p.errorHint(p.pos, nameItemMsg, nameItemHint) // x.(a.b), x.(a[0]), x.(a b)
			p.advance(stmtStart)
			p.exprLevel--
			return &expression.Invalid{From: lparen, To: p.pos}
		}
		break
	}

	p.exprLevel--
	rparen := p.expect(tokens.RParen)
	if len(names) == 0 {
		p.error(lparen, emptyNameListMsg) // x.()
	}
	return &expression.NameList{Expr: x, LParen: lparen, Names: names, RParen: rparen}
}

// The refusals of a '?' outside the slots that take it: a soft slot is a single index x[?k], a selector x.?name or
// a slice bound x[?lo:?hi].
const (
	softEmptyMsg = "'?' marks the key or slice bound that follows it (x[?k], x[?lo:?hi]); none follows"
	// rangeSliceMsg refuses '..' as a slice separator: inside brackets lo..hi is a range, a list of keys
	rangeSliceMsg  = "inside brackets 'lo..hi' is a range — a list of keys (x[0..2] is x[0, 1])"
	rangeSliceHint = "spell a slice with ':': x[lo:hi], x[lo:hi:step], x[?lo:?hi]"
	// keyListSliceMsg refuses a slice as an item of a key list
	keyListSliceMsg  = "a key list takes keys and lists of keys, not a slice"
	keyListSliceHint = "write the range: x[0, 2..4]"
	// emptyNameListMsg refuses x.()
	emptyNameListMsg = "the name form x.(a, b) names one name or more"
	// nameItemMsg refuses an item of the name form that is not a name
	nameItemMsg  = "the name form x.(a, ?b) takes selector names only, as a parameter list does"
	nameItemHint = "to read keys, write the key list x[k1, k2]"
	// dotBrackMsg refuses '[' after '.': the name form takes parentheses, a key list takes no '.'
	dotBrackMsg  = "'.' takes a selector name or the name form in parentheses x.(a, b)"
	dotBrackHint = "write a key list without '.': x[k1, k2]"
	// softNameListMsg refuses a '?' before the parentheses of the name form
	softNameListMsg  = "'?' marks one name of the name form"
	softNameListHint = "write x.(?a), not x.?(a)"
	// emptySubsetMsg refuses x@()
	emptySubsetMsg = "the subset access x@(k1, k2) takes one key or more"
	// subsetSliceMsg refuses a slice in a subset access
	subsetSliceMsg  = "a subset access takes keys and lists of keys, not a slice"
	subsetSliceHint = "write the range x@(lo..hi), or the slice x[lo:hi]"
	// subsetParenMsg refuses an '@' that no parenthesised key list follows
	subsetParenMsg  = "the subset access takes its keys in parentheses"
	subsetParenHint = "write x@(k), x@(k1, ?k2) or x@(list); a record's fields by name are x@(\"a\", \"b\")"
	// atMsg refuses an '@' that no subset access follows
	atMsg        = "'@' is the subset access, written after a value: x@(k1, k2)"
	softStepMsg  = "'?' marks a slice bound (x[?lo:?hi]); a slice step takes no '?'"
	softValueMsg = "'?' marks a soft index, selector or slice bound slot (x[?k], x.?name, x[?lo:?hi]) or a soft destructuring target (a, ?b := v), never a value"

	notKwHint = "write !x" // `not` is a keyword of `not in` only
	// unpackFormMsg refuses a rest target outside the target list of an assignment
	unpackFormMsg = "'...' marks a rest destructuring target (...rest) before '=' or ':=', never a value"
	// targetFormMsg refuses a '...' after an expression in a target list (4...y)
	targetFormMsg = "a destructuring target is name, _, ?name or ...name ('...' comes before the rest target's name); an expression takes no '...' here"
)

// parseSoftMark reads the '?' of a soft index or slice-bound slot: it answers whether one is there (and skips it),
// reporting a '?' that no index or bound follows (x[?], x[?:], x[:?]).
func (p *Parser) parseSoftMark() bool {
	if p.token != tokens.Question {
		return false
	}
	pos := p.pos
	p.next()
	switch p.token {
	case tokens.RBrack, tokens.RParen, tokens.Colon, tokens.DotDot, tokens.Comma, tokens.EOF:
		p.error(pos, softEmptyMsg)
	}
	return true
}

func (p *Parser) parseSelector(x ast.Expression, soft bool) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "Selector"))
	}

	sel := p.parseIdent()
	return &expression.Selector{Expr: x, Soft: soft, Sel: &scalar.String{
		Value:    sel.Name,
		ValuePos: sel.NamePos,
		Literal:  sel.Name,
	}}
}

func (p *Parser) parseOperand() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "Operand"))
	}

	switch p.token {
	case tokens.Ident:
		// try parse as lambda
		if p.isLambdaHead() {
			return p.parseLambda()
		}

		// default to parsing as identifier
		return p.parseIdent()

	case tokens.Int:
		v, err := strconv.ParseInt(p.tokenLit, 0, 64)
		if err == strconv.ErrRange {
			p.error(p.pos, "number out of range")
		} else if err != nil {
			p.error(p.pos, "invalid integer")
		}
		x := &scalar.Int{
			Value:    v,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.Float:
		v, err := strconv.ParseFloat(strings.TrimSuffix(p.tokenLit, "f"), 64)
		if err == strconv.ErrRange {
			p.error(p.pos, "number out of range")
		} else if err != nil {
			p.error(p.pos, "invalid float")
		}
		x := &scalar.Float{
			Value:    v,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.Decimal:
		v := dec128.FromString(strings.TrimSuffix(p.tokenLit, "d"))
		if v.IsNaN() {
			p.error(p.pos, "invalid decimal literal")
		}
		x := &scalar.Decimal{
			Value:    v,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.Char:
		return p.parseCharLit()

	case tokens.ByteChar:
		return p.parseByteLit()

	case tokens.String:
		v, _ := strconv.Unquote(p.tokenLit)
		x := &scalar.String{
			Value:    v,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.RunesString:
		v, _ := unquoteRunesLit(p.tokenLit)
		x := &scalar.Runes{
			// the same total decode the runtime uses: an octet the literal wrote that is not a
			// symbol (u"\xff") becomes its escape, never U+FFFD, so u"..." and "..." hold the
			// same text and round-trip to the same octets; a \udcNN escape is that escape rune,
			// standing apart from the octets around it
			Value:    v,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.BytesString:
		v, _ := strconv.Unquote(p.tokenLit)
		x := &scalar.Bytes{
			Value:    []byte(v),
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.TimeString:
		return p.parseTimeLit()

	case tokens.DateString:
		return p.parseDateLit()

	case tokens.UUIDString:
		return p.parseUUIDLit()

	case tokens.RawString:
		// Strip surrounding quotes and only unescape \"
		raw := p.tokenLit[1 : len(p.tokenLit)-1]
		raw = strings.ReplaceAll(raw, `\"`, `"`)
		x := &scalar.String{
			Value:    raw,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.FString:
		x := p.parseFStringLit()
		p.next()
		return x

	case tokens.True:
		x := &scalar.Bool{
			Value:    true,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.False:
		x := &scalar.Bool{
			Value:    false,
			ValuePos: p.pos,
			Literal:  p.tokenLit,
		}
		p.next()
		return x

	case tokens.Undefined:
		x := &scalar.Undefined{TokenPos: p.pos}
		p.next()
		return x

	case tokens.Import:
		return p.parseImportExpr()

	case tokens.LParen:
		// try parse as lambda
		if p.isLambdaHead() {
			return p.parseLambda()
		}

		// default to parenthesized expression
		lparen := p.pos
		p.next()
		if p.forInLHS {
			p.forInNest++
		}
		p.exprLevel++
		x := p.parseExpr()
		p.exprLevel--
		if p.forInLHS {
			p.forInNest--
		}
		rparen := p.expect(tokens.RParen)
		return &expression.Parenthesis{
			LParen: lparen,
			Expr:   x,
			RParen: rparen,
		}

	case tokens.LBrack: // array literal
		return p.parseArrayLit()

	case tokens.LBrace: // record literal
		return p.parseRecordLit()

	case tokens.Func: // function literal
		return p.parseFuncLit()

	case tokens.If: // a conditional value where an operand is expected: `1 + if c then a else b`, `-if c then a else b`
		return p.refuseConditional(conditionalOperandMsg)

	case tokens.Question: // a '?' where an operand starts: `?1`, `f(?x)`, `[?1]`
		p.error(p.pos, softValueMsg)

	case tokens.At: // an '@' where an operand starts: `@(0)`, a line that starts with `@(`
		p.error(p.pos, atMsg)

	default:
		p.errorExpected(p.pos, "operand")
	}

	pos := p.pos
	p.advance(stmtStart)
	return &expression.Invalid{From: pos, To: p.pos}
}

func (p *Parser) parseImportExpr() ast.Expression {
	pos := p.pos
	p.next()
	p.expect(tokens.LParen)
	if p.token != tokens.String {
		p.errorExpected(p.pos, "module name")
		p.advance(stmtStart)
		return &expression.Invalid{From: pos, To: p.pos}
	}

	// module name
	moduleName, _ := strconv.Unquote(p.tokenLit)
	expr := &expression.Import{
		ModuleName: moduleName,
		Token:      tokens.Import,
		TokenPos:   pos,
	}

	p.next()
	p.expect(tokens.RParen)
	return expr
}

func (p *Parser) parseCharLit() ast.Expression {
	if n := len(p.tokenLit); n >= 3 {
		code, err := unquoteRuneLit(p.tokenLit[1 : n-1])
		if err == nil {
			x := &scalar.Rune{
				Value:    code,
				ValuePos: p.pos,
				Literal:  p.tokenLit,
			}
			p.next()
			return x
		}
	}

	pos := p.pos
	p.error(pos, "illegal char literal")
	p.next()
	return &expression.Invalid{
		From: pos,
		To:   p.pos,
	}
}

func (p *Parser) parseByteLit() ast.Expression {
	msg := "illegal byte literal"
	if n := len(p.tokenLit); n >= 3 {
		code, err := unquoteByteLit(p.tokenLit[1 : n-1])
		if err == nil {
			x := &scalar.Byte{
				Value:    code,
				ValuePos: p.pos,
				Literal:  p.tokenLit,
			}
			p.next()
			return x
		}
		if oe, ok := err.(errByteLitOctets); ok && len(oe.octets) > 1 {
			msg = "illegal byte literal: " + oe.Error()
		}
	}

	pos := p.pos
	p.error(pos, msg)
	p.next()
	return &expression.Invalid{
		From: pos,
		To:   p.pos,
	}
}

func (p *Parser) parseTimeLit() ast.Expression {
	v, err := strconv.Unquote(p.tokenLit)
	if err == nil {
		parsed, perr := core.ParseTimeText(v)
		if perr == nil {
			x := &scalar.Time{
				Value:    parsed,
				ValuePos: p.pos,
				Literal:  p.tokenLit,
			}
			p.next()
			return x
		}
	}

	pos := p.pos
	p.error(pos, "illegal time literal")
	p.next()
	return &expression.Invalid{From: pos, To: p.pos}
}

func (p *Parser) parseDateLit() ast.Expression {
	v, err := strconv.Unquote(p.tokenLit)
	if err == nil {
		parsed, perr := core.ParseDateText(v)
		if perr == nil {
			x := &scalar.Date{
				Value:    parsed,
				ValuePos: p.pos,
				Literal:  p.tokenLit,
			}
			p.next()
			return x
		}
	}

	pos := p.pos
	p.error(pos, "illegal date literal")
	p.next()
	return &expression.Invalid{From: pos, To: p.pos}
}

// parseUUIDLit reads uuid"…" in the spellings uuid(string) reads: canonical, {…}, urn:uuid:…, 32 hex digits.
func (p *Parser) parseUUIDLit() ast.Expression {
	v, err := strconv.Unquote(p.tokenLit)
	if err == nil {
		parsed, perr := uuid.Parse(v)
		if perr == nil {
			x := &scalar.UUID{
				Value:    parsed,
				ValuePos: p.pos,
				Literal:  p.tokenLit,
			}
			p.next()
			return x
		}
	}

	pos := p.pos
	p.error(pos, "illegal uuid literal")
	p.next()
	return &expression.Invalid{From: pos, To: p.pos}
}

func (p *Parser) parseFuncLit() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "expression.Function"))
	}

	typ := p.parseFuncType()
	p.exprLevel++
	body := p.parseBody()
	p.exprLevel--
	return &expression.Function{
		Type: typ,
		Body: body,
	}
}

func (p *Parser) parseArrayLit() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "ArrayLit"))
	}

	lbrack := p.expect(tokens.LBrack)
	p.exprLevel++

	var elements []ast.Expression
	for p.token != tokens.RBrack && p.token != tokens.EOF {
		elements = append(elements, p.parseExpr())

		if p.token == tokens.Comma {
			p.next()
			if p.token == tokens.RBrack {
				break
			}
			continue
		}

		if p.token == tokens.Semicolon && p.tokenLit == "\n" {
			p.next()
		}
		break
	}

	p.exprLevel--
	rbrack := p.expect(tokens.RBrack)
	return &composite.Array{
		Elements: elements,
		LBrack:   lbrack,
		RBrack:   rbrack,
	}
}

func (p *Parser) parseFuncType() *expression.FunctionType {
	if p.trace {
		defer untracep(tracep(p, "FuncType"))
	}

	pos := p.expect(tokens.Func)
	params := p.parseIdentList()
	var result *expression.Identifier
	if p.token == tokens.Ident {
		// Optional named result: `func(args) name { ... }`.
		// Disallow on a new line — the identifier must be on the same line as the closing paren of the parameter list.
		result = p.parseIdent()
	}
	return &expression.FunctionType{
		FuncPos: pos,
		Params:  params,
		Result:  result,
	}
}

func (p *Parser) parseBody() *statement.Block {
	if p.trace {
		defer untracep(tracep(p, "Body"))
	}

	lbrace := p.expect(tokens.LBrace)
	list := p.parseStmtList()
	rbrace := p.expect(tokens.RBrace)
	return &statement.Block{
		LBrace: lbrace,
		RBrace: rbrace,
		Stmts:  list,
	}
}

func (p *Parser) parseStmtList() (list []ast.Statement) {
	if p.trace {
		defer untracep(tracep(p, "StatementList"))
	}

	for p.token != tokens.RBrace && p.token != tokens.EOF {
		list = append(list, p.parseStmt())
	}
	return
}

func (p *Parser) parseIdent() *expression.Identifier {
	pos := p.pos
	name := "_"

	if p.token == tokens.Ident {
		name = p.tokenLit
		p.next()
	} else {
		p.expect(tokens.Ident)
	}
	return &expression.Identifier{
		NamePos: pos,
		Name:    name,
	}
}

func (p *Parser) parseIdentList() *expression.Identifiers {
	if p.trace {
		defer untracep(tracep(p, "IdentList"))
	}

	var params []*expression.Identifier
	lparen := p.expect(tokens.LParen)
	inParams := p.inParams
	p.inParams = true
	defer func() { p.inParams = inParams }()
	isVarArgs := false
	if p.token != tokens.RParen {
		if p.token == tokens.Ellipsis {
			isVarArgs = true
			p.next()
		}

		params = append(params, p.parseIdent())
		for !isVarArgs && p.token == tokens.Comma {
			p.next()
			if p.token == tokens.Ellipsis {
				isVarArgs = true
				p.next()
			}
			params = append(params, p.parseIdent())
		}
	}

	rparen := p.expect(tokens.RParen)
	return &expression.Identifiers{
		LParen:  lparen,
		RParen:  rparen,
		VarArgs: isVarArgs,
		List:    params,
	}
}

// parseStmt parses one statement, recording whether it begins with a word from another language (leadHint) for
// the parse errors inside it; a nested statement records its own, and the enclosing one's is restored after it.
func (p *Parser) parseStmt() ast.Statement {
	lead := p.leadHint
	p.leadHint = ""
	if p.token == tokens.Ident {
		p.leadHint = p.statementWordHint()
	}
	stmt := p.parseStmtBody()
	p.leadHint = lead
	return stmt
}

func (p *Parser) parseStmtBody() (stmt ast.Statement) {
	if p.trace {
		defer untracep(tracep(p, "Statement"))
	}

	switch p.token {
	case // simple statements
		tokens.Func, tokens.Ident, tokens.Int,
		tokens.Float, tokens.Decimal, tokens.Char, tokens.ByteChar, tokens.String, tokens.RunesString, tokens.BytesString,
		tokens.TimeString, tokens.DateString, tokens.UUIDString, tokens.RawString, tokens.FString, tokens.True, tokens.False,
		tokens.Undefined, tokens.Import, tokens.Var, tokens.LParen, tokens.LBrace,
		tokens.LBrack, tokens.Add, tokens.Sub, tokens.Mul, tokens.And, tokens.Xor,
		tokens.Not, tokens.Question, tokens.Ellipsis: // '?' and '...' start a destructuring target
		s := p.parseSimpleStmt(false)
		p.expectSemi()
		return s
	case tokens.Return:
		return p.parseReturnStmt()
	case tokens.Defer:
		return p.parseDeferStmt()
	case tokens.Export:
		return p.parseExportStmt()
	case tokens.If:
		return p.parseIfStmt(false)
	case tokens.For:
		return p.parseForStmt()
	case tokens.Break, tokens.Continue:
		return p.parseBranchStmt(p.token)
	case tokens.Semicolon:
		s := &statement.Empty{Semicolon: p.pos, Implicit: p.tokenLit == "\n"}
		p.next()
		return s
	case tokens.RBrace:
		// semicolon may be omitted before a closing "}"
		return &statement.Empty{Semicolon: p.pos, Implicit: true}
	case tokens.At:
		// a line that starts with '@(': the subset access never continues the line before it
		pos := p.pos
		p.error(pos, atMsg)
		p.advance(stmtStart)
		return &statement.Invalid{From: pos, To: p.pos}
	default:
		pos := p.pos
		p.errorExpected(pos, "statement")
		p.advance(stmtStart)
		return &statement.Invalid{From: pos, To: p.pos}
	}
}

func (p *Parser) parseForStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "ForStmt"))
	}

	pos := p.expect(tokens.For)

	// for {}
	if p.token == tokens.LBrace {
		body := p.parseBlockStmt()
		p.expectSemi()

		return &statement.For{
			ForPos: pos,
			Body:   body,
		}
	}

	prevLevel := p.exprLevel
	p.exprLevel = -1

	var s1 ast.Statement
	if p.token == tokens.If {
		s1 = p.parseCondStmt() // for if c then a else b { }: a condition
	} else if p.token != tokens.Semicolon { // skipping init
		s1 = p.parseSimpleStmt(true)
	}

	// for _ in seq {}            or
	// for value in seq {}        or
	// for key, value in seq {}
	if forInStmt, isForIn := s1.(*statement.ForIn); isForIn {
		forInStmt.ForPos = pos
		p.exprLevel = prevLevel
		forInStmt.Body = p.parseBlockStmt()
		p.expectSemi()
		return forInStmt
	}

	// for init; cond; post {}
	var s2, s3 ast.Statement
	if p.token == tokens.Semicolon {
		p.next()
		if p.token != tokens.Semicolon {
			s2 = p.parseCondStmt() // cond
		}
		p.expect(tokens.Semicolon)
		if p.token != tokens.LBrace {
			s3 = p.parseSimpleStmt(false) // post
		}
	} else {
		// for cond {}
		s2 = s1
		s1 = nil
	}

	// body
	p.exprLevel = prevLevel
	body := p.parseBlockStmt()
	p.expectSemi()
	cond := p.makeExpr(s2, "condition expression")
	p.conditionTernary(cond)
	return &statement.For{
		ForPos: pos,
		Init:   s1,
		Cond:   cond,
		Post:   s3,
		Body:   body,
	}
}

func (p *Parser) parseBranchStmt(tok token.Token) ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "BranchStmt"))
	}

	pos := p.expect(tok)

	var label *expression.Identifier
	if p.token == tokens.Ident {
		label = p.parseIdent()
	}
	p.expectSemi()
	return &statement.Branch{
		Token:    tok,
		TokenPos: pos,
		Label:    label,
	}
}

// parseIfStmt parses an `if` statement, or — at a statement's start, not after `else` (elseIf) — the conditional
// value used as a statement.
func (p *Parser) parseIfStmt(elseIf bool) ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "IfStmt"))
	}

	pos := p.expect(tokens.If)
	init, cond, value := p.parseIfHeader()
	if value && elseIf {
		p.errorHint(p.pos, p.expectedMsg(p.pos, "'{'"), blocksHint()) // `} else if c then x else y`
	}
	if value {
		// `if c then a else b` at a statement's start: the conditional value as an expression statement
		x := p.parseConditionalRest(pos, cond, true)
		p.expectSemi()
		return &statement.Expression{Expr: x}
	}
	body := p.parseBlockStmt()

	var elseStmt ast.Statement
	if p.token == tokens.Else {
		p.next()

		switch p.token {
		case tokens.If:
			elseStmt = p.parseIfStmt(true)
		case tokens.LBrace:
			elseStmt = p.parseBlockStmt()
			p.expectSemi()
		default:
			p.errorExpected(p.pos, "if or {")
			elseStmt = &statement.Invalid{From: p.pos, To: p.pos}
		}
	} else {
		p.expectSemi()
	}
	return &statement.If{
		IfPos: pos,
		Init:  init,
		Cond:  cond,
		Body:  body,
		Else:  elseStmt,
	}
}

func (p *Parser) parseBlockStmt() *statement.Block {
	if p.trace {
		defer untracep(tracep(p, "BlockStmt"))
	}

	lbrace := p.expect(tokens.LBrace)
	list := p.parseStmtList()
	rbrace := p.expect(tokens.RBrace)
	return &statement.Block{
		LBrace: lbrace,
		RBrace: rbrace,
		Stmts:  list,
	}
}

// parseIfHeader parses the header of an `if` statement — `[init;] cond` — up to its block, or the condition of a
// conditional value used as a statement (value): a condition followed by `then`, which takes no init.
func (p *Parser) parseIfHeader() (init ast.Statement, cond ast.Expression, value bool) {
	if p.token == tokens.LBrace {
		p.error(p.pos, "missing condition in if statement")
		cond = &expression.Invalid{From: p.pos, To: p.pos}
		return
	}

	outer := p.exprLevel
	p.exprLevel = -1
	if p.token == tokens.Semicolon {
		p.error(p.pos, "missing init in if statement")
		return
	}
	init = p.parseCondStmt()

	var condStmt ast.Statement
	switch {
	case p.atThen():
		condStmt, init, value = init, nil, true
	case p.token == tokens.LBrace:
		condStmt = init
		init = nil
	case p.token == tokens.Semicolon:
		p.next()
		condStmt = p.parseCondStmt()
		if p.atThen() {
			value = true
			p.error(init.Pos(), conditionalInitMsg) // `if x := f(); x > 0 then a else b`
		}
	default:
		p.error(p.pos, "missing condition in if statement")
	}

	if condStmt != nil {
		cond = p.makeExpr(condStmt, "boolean expression")
		p.conditionTernary(cond)
	}
	if cond == nil {
		cond = &expression.Invalid{From: p.pos, To: p.pos}
	}
	p.exprLevel = outer
	return
}

// parseCondStmt parses the simple statement of an `if` or `for` header that may be its condition. A condition that is
// a bare conditional value is refused (`if if a then b else c { }`): its hint parenthesizes it.
func (p *Parser) parseCondStmt() ast.Statement {
	if p.token == tokens.If {
		return &statement.Expression{Expr: p.refuseConditional(conditionalCondMsg)}
	}
	return p.parseSimpleStmt(false)
}

func (p *Parser) makeExpr(s ast.Statement, want string) ast.Expression {
	if s == nil {
		return nil
	}

	if es, isExpr := s.(*statement.Expression); isExpr {
		return es.Expr
	}

	found := "simple statement"
	if _, isAss := s.(*statement.Assign); isAss {
		found = "assignment"
	}
	p.error(s.Pos(), fmt.Sprintf("expected %s, found %s", want, found))
	return &expression.Invalid{From: s.Pos(), To: p.safePos(s.End())}
}

func (p *Parser) parseReturnStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "ReturnStmt"))
	}

	pos := p.pos
	p.expect(tokens.Return)

	var x ast.Expression
	if p.token != tokens.Semicolon && p.token != tokens.RBrace {
		x = p.parseExpr()
	}
	p.expectSemi()
	return &statement.Return{
		ReturnPos: pos,
		Result:    x,
	}
}

func (p *Parser) parseDeferStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "DeferStmt"))
	}

	pos := p.expect(tokens.Defer)
	x := p.parseExpr()
	p.expectSemi()

	switch x.(type) {
	case *expression.Call, *expression.MethodCall:
		return &statement.Defer{DeferPos: pos, Call: x}
	}
	p.error(x.Pos(), "expression in defer must be a function or method call")
	return &statement.Invalid{From: pos, To: p.safePos(x.End())}
}

func (p *Parser) parseExportStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "ExportStmt"))
	}

	pos := p.pos
	p.expect(tokens.Export)
	x := p.parseExpr()
	p.expectSemi()
	return &statement.Export{
		ExportPos: pos,
		Result:    x,
	}
}

func (p *Parser) parseVarStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "VarStmt"))
	}

	pos := p.expect(tokens.Var)
	ident := p.parseIdent()

	rhs := ast.Expression(&scalar.Undefined{TokenPos: pos})
	if p.token == tokens.Assign {
		p.next()
		rhs = p.parseExpr()
	}

	return &statement.Assign{
		LHS:      []ast.Expression{ident},
		RHS:      []ast.Expression{rhs},
		Token:    tokens.Define,
		TokenPos: pos,
	}
}

func (p *Parser) parseSimpleStmt(forIn bool) ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "SimpleStmt"))
	}

	if p.token == tokens.Var {
		return p.parseVarStmt()
	}

	prevForInLHS := p.forInLHS
	if forIn {
		p.forInLHS = true
		p.forInNest = 0
	}
	x := p.parseTargetList()
	p.forInLHS = prevForInLHS
	if !p.forInLHS {
		p.forInNest = 0
	}
	if p.token != tokens.Assign && p.token != tokens.Define {
		p.refuseUnpackTargets(x)
	}

	switch p.token {
	case tokens.Assign, tokens.Define: // assignment statement
		pos, tok := p.pos, p.token
		p.next()
		y := p.parseExprList()
		return &statement.Assign{
			LHS:      x,
			RHS:      y,
			Token:    tok,
			TokenPos: pos,
		}
	case tokens.In:
		if forIn {
			p.next()
			y := p.parseExpr()

			var key, value *expression.Identifier
			var ok bool
			solo := false
			switch len(x) {
			case 1:
				solo = true
				key = &expression.Identifier{Name: "_", NamePos: x[0].Pos()}

				value, ok = x[0].(*expression.Identifier)
				if !ok {
					p.errorExpected(x[0].Pos(), "identifier")
					value = &expression.Identifier{Name: "_", NamePos: x[0].Pos()}
				}
			case 2:
				key, ok = x[0].(*expression.Identifier)
				if !ok {
					p.errorExpected(x[0].Pos(), "identifier")
					key = &expression.Identifier{Name: "_", NamePos: x[0].Pos()}
				}
				value, ok = x[1].(*expression.Identifier)
				if !ok {
					p.errorExpected(x[1].Pos(), "identifier")
					value = &expression.Identifier{Name: "_", NamePos: x[1].Pos()}
				}
			}
			return &statement.ForIn{
				Key:      key,
				Value:    value,
				Iterable: y,
				Solo:     solo,
			}
		}
	}

	if len(x) > 1 {
		p.errorExpected(x[0].Pos(), "1 expression")
		// continue with first expression
	}

	switch p.token {
	case tokens.Define,
		tokens.AddAssign, tokens.SubAssign, tokens.MulAssign, tokens.QuoAssign,
		tokens.RemAssign, tokens.AndAssign, tokens.OrAssign, tokens.XorAssign,
		tokens.ShlAssign, tokens.ShrAssign, tokens.AndNotAssign, tokens.QuestionAssign:
		pos, tok := p.pos, p.token
		p.next()
		y := p.parseExpr()
		return &statement.Assign{
			LHS:      []ast.Expression{x[0]},
			RHS:      []ast.Expression{y},
			Token:    tok,
			TokenPos: pos,
		}
	case tokens.FallbackAssign:
		// `x ??= v` is spelled `x ?= v`: refused, the hint written from the source, and parsed on as `?=`
		pos := p.pos
		p.next()
		y := p.parseExpr()
		h := p.renderHint([]span{exprSpan(x[0]), exprSpan(y)}, func(t func(int) string) string {
			return "write " + t(0) + " ?= " + t(1)
		})
		p.errorHint(pos, fallbackAssignMsg, h)
		return &statement.Assign{
			LHS:      []ast.Expression{x[0]},
			RHS:      []ast.Expression{y},
			Token:    tokens.QuestionAssign,
			TokenPos: pos,
		}
	case tokens.Inc, tokens.Dec:
		// increment or decrement statement
		s := &statement.IncDec{Expr: x[0], Token: p.token, TokenPos: p.pos}
		p.next()
		return s
	}
	return &statement.Expression{Expr: x[0]}
}

// parseTargetList reads the left side of a simple statement: a list of expressions, where each item may also be a
// destructuring target form — `?name`, `...name`. An item that starts with '?' or '...' is a target (no expression
// starts with either); any other item is an expression, and a '...' after it is refused. Whether the list is a
// target list is known only at the token after it: the caller refuses the target forms unless that is '=' or ':='
// (refuseUnpackTargets).
func (p *Parser) parseTargetList() (list []ast.Expression) {
	if p.trace {
		defer untracep(tracep(p, "TargetList"))
	}

	list = append(list, p.parseTargetItem())
	for p.token == tokens.Comma {
		p.next()
		list = append(list, p.parseTargetItem())
	}
	return
}

// parseTargetItem reads one item of parseTargetList.
func (p *Parser) parseTargetItem() ast.Expression {
	switch p.token {
	case tokens.Question:
		pos := p.pos
		p.next()
		if p.token != tokens.Ident {
			p.error(pos, softValueMsg) // `?1`, `?(x)`: a '?' where a value starts
			p.advance(stmtStart)
			return &expression.Invalid{From: pos, To: p.pos}
		}
		return &expression.UnpackTarget{From: pos, Soft: true, Name: p.parseIdent()}
	case tokens.Ellipsis:
		pos := p.pos
		p.next()
		soft := p.parseTargetSoftMark()
		return &expression.UnpackTarget{From: pos, Ellipsis: pos, Soft: soft, Name: p.parseIdent()}
	}
	x := p.parseExpr()
	if p.token != tokens.Ellipsis {
		return x
	}
	p.error(p.pos, targetFormMsg) // 4...y, a...b
	p.advance(stmtStart)
	return &expression.Invalid{From: x.Pos(), To: p.pos}
}

// parseTargetSoftMark reads a '?' after the '...' of a rest target (...?name, refused by the compiler), answering
// whether one is there.
func (p *Parser) parseTargetSoftMark() bool {
	if p.token != tokens.Question {
		return false
	}
	p.next()
	return true
}

// refuseUnpackTargets reports every destructuring target form in a list that turned out not to be the target list
// of an assignment ('=' or ':=' does not follow it).
func (p *Parser) refuseUnpackTargets(list []ast.Expression) {
	for _, x := range list {
		t, ok := x.(*expression.UnpackTarget)
		if !ok {
			continue
		}
		if t.Ellipsis.IsValid() {
			p.error(t.Ellipsis, unpackFormMsg)
		} else {
			p.error(t.From, softValueMsg)
		}
	}
}

func (p *Parser) parseExprList() (list []ast.Expression) {
	if p.trace {
		defer untracep(tracep(p, "ExpressionList"))
	}

	list = append(list, p.parseExpr())
	for p.token == tokens.Comma {
		p.next()
		list = append(list, p.parseExpr())
	}
	return
}

func (p *Parser) parseRecordElementLit() *composite.RecordElement {
	if p.trace {
		defer untracep(tracep(p, "RecordElementLit"))
	}

	pos := p.pos
	name := "_"
	switch p.token {
	case tokens.Ident:
		name = p.tokenLit
	case tokens.String:
		v, _ := strconv.Unquote(p.tokenLit)
		name = v
	default:
		p.errorExpected(pos, "record key")
	}

	p.next()
	colonPos := p.expect(tokens.Colon)
	valueExpr := p.parseExpr()
	return &composite.RecordElement{
		Key:      name,
		KeyPos:   pos,
		ColonPos: colonPos,
		Value:    valueExpr,
	}
}

func (p *Parser) parseRecordLit() *composite.Record {
	if p.trace {
		defer untracep(tracep(p, "RecordLit"))
	}

	lbrace := p.expect(tokens.LBrace)
	p.exprLevel++

	var elements []*composite.RecordElement
	for p.token != tokens.RBrace && p.token != tokens.EOF {
		elements = append(elements, p.parseRecordElementLit())

		if p.token == tokens.Comma {
			p.next()
			if p.token == tokens.RBrace {
				break
			}
			continue
		}

		if p.token == tokens.Semicolon && p.tokenLit == "\n" {
			p.next()
		}
		break
	}

	p.exprLevel--
	rbrace := p.expect(tokens.RBrace)
	return &composite.Record{
		LBrace:   lbrace,
		RBrace:   rbrace,
		Elements: elements,
	}
}

func (p *Parser) parseLambda() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "Lambda"))
	}

	var params *expression.Identifiers
	switch p.token {
	case tokens.Ident: // x =>
		fpos := p.pos
		arg := p.parseIdent()
		params = &expression.Identifiers{
			LParen:  fpos,
			VarArgs: false,
			List:    []*expression.Identifier{arg},
			RParen:  p.pos,
		}
	case tokens.LParen: // () =>
		params = p.parseIdentList()
	default:
		p.errorExpected(p.pos, "lambda parameter list")
	}

	apos := p.expect(tokens.Arrow)

	var body *statement.Block
	bkp := p.scanner.Backup()
	if p.token == tokens.LBrace {
		// => { ... }
		p.scanner.Restore(bkp)
		body = p.parseBody()
	} else {
		// => expr
		p.scanner.Restore(bkp)
		expr := p.parseExpr()
		body = &statement.Block{
			LBrace: apos,
			RBrace: expr.End(),
			Stmts: []ast.Statement{
				&statement.Return{
					ReturnPos: apos,
					Result:    expr,
				},
			},
		}
	}

	return &expression.Function{
		Type: &expression.FunctionType{
			FuncPos: params.LParen,
			Params:  params,
		},
		Body: body,
	}
}

func (p *Parser) isLambdaHead() bool {
	// x =>
	if p.token == tokens.Ident {
		bkp := p.scanner.Backup()
		t, _, _ := p.scanner.Scan()
		if t == tokens.Arrow {
			p.scanner.Restore(bkp)
			return true
		}
		p.scanner.Restore(bkp)
	}

	// () =>
	if p.token == tokens.LParen {
		bkp := p.scanner.Backup()
		t, _, _ := p.scanner.Scan()
		arg := false
		for {
			switch {
			case t == tokens.RParen:
				t, _, _ = p.scanner.Scan()
				if t == tokens.Arrow {
					p.scanner.Restore(bkp)
					return true
				}
				p.scanner.Restore(bkp)
				return false

			case t == tokens.Ident && !arg:
				t, _, _ = p.scanner.Scan()
				arg = true
				continue

			case t == tokens.Comma && arg:
				t, _, _ = p.scanner.Scan()
				arg = false
				continue

			default:
				p.scanner.Restore(bkp)
				return false
			}
		}
	}

	return false
}

func (p *Parser) expect(token token.Token) core.Pos {
	pos := p.pos

	if p.token != token {
		p.errorExpected(pos, "'"+token.String()+"'")
	}
	p.next()
	return pos
}

func (p *Parser) expectSemi() {
	switch p.token {
	case tokens.RParen, tokens.RBrace:
		// semicolon is optional before a closing ')' or '}'
	case tokens.Comma:
		// permit a ',' instead of a ';' but complain
		p.errorExpected(p.pos, "';'")
		fallthrough
	case tokens.Semicolon:
		p.next()
	default:
		// a word from another language where a new statement would begin (`} catch (e) {`)
		h := ""
		if p.token == tokens.Ident {
			h = p.statementWordHint()
		}
		p.errorHint(p.pos, p.expectedMsg(p.pos, "';'"), h)
		p.advance(stmtStart)
	}
}

func (p *Parser) advance(to map[token.Token]bool) {
	for ; p.token != tokens.EOF; p.next() {
		if to[p.token] {
			if p.pos == p.syncPos && p.syncCount < 10 {
				p.syncCount++
				return
			}
			if p.pos > p.syncPos {
				p.syncPos = p.pos
				p.syncCount = 0
				return
			}
		}
	}
}

func (p *Parser) error(pos core.Pos, msg string) {
	p.errorHint(pos, msg, "")
}

// errorHint reports a parse error with a hint — what to write instead — or "" for none.
func (p *Parser) errorHint(pos core.Pos, msg, hint string) {
	p.reports++
	filePos := p.file.Position(pos)

	n := len(p.errors)
	if n > 0 && p.errors[n-1].Pos.Line == filePos.Line {
		// discard errors reported on the same line
		return
	}
	if n > 10 {
		// too many errors; terminate early
		panic(bailout{})
	}
	if hint == "" {
		hint = p.wordHint(pos, msg)
	}
	p.errors.addHint(filePos, msg, hint)
}

// wordHint is the hint of a parse error at pos that has none of its own, from the table of words from other
// languages (internal/hint Words), by the word's POSITION (hint.Position), most specific first:
//
//   - the parser fails ON the word (the token at pos): a WordAtError word (`if a and b`), never inside a
//     parameter list; and `not`, a keyword of `not in` only, where an operand is expected → `write !x`;
//   - the parser fails on the token right after a WordAtFunction word at an expression start: an identifier
//     followed by `(`, `:`, `=>` or `{` (`lambda x: x`, `function f(x) {`), or a `{` right after a call of the
//     word (`function(x) { … }`);
//   - the innermost statement being parsed begins with a WordAtStatement or WordAtFunction word, used as no Kavun
//     statement uses an identifier (leadHint: `while (i < 3) {`, `let x = 1`).
//
// A heuristic: a mistake that involves no such word keeps the plain message, and a word used as a name — a
// variable, a parameter, a field, a selector — is never one (a Kavun keyword never reaches the table).
func (p *Parser) wordHint(pos core.Pos, msg string) string {
	if pos == p.pos {
		switch p.token {
		case tokens.NotKw:
			if strings.HasPrefix(msg, "expected operand") {
				return notKwHint
			}
		case tokens.Ident:
			// `then` is a keyword of the conditional value: where it fails, writing blocks does not help (the `if`
			// statement written with `then` gets the hint from parseConditionalRest)
			if class, h := hint.Word(p.tokenLit); class == hint.WordAtError && !p.inParams && p.tokenLit != thenWord {
				return h
			}
		}
		if pos == p.opNext {
			if class, h := hint.Word(p.opWord); class == hint.WordAtFunction &&
				((p.opCall && p.token == tokens.LBrace) || (!p.opCall && p.token == tokens.Ident && p.startsFunction())) {
				return h
			}
		}
	}
	return p.leadHint
}

// startsFunction reports whether the token after the current one, an identifier, continues it as the head of a
// function in another language: `(`, `:`, `=>` or `{` (`f(x)`, `x: x`, `x => x`, `f {`).
func (p *Parser) startsFunction() bool {
	switch p.peekToken() {
	case tokens.LParen, tokens.Colon, tokens.Arrow, tokens.LBrace:
		return true
	}
	return false
}

// statementWordHint answers the hint of the current token, an identifier, when it is a WordAtStatement or
// WordAtFunction word of table C used where a statement begins as no Kavun statement uses an identifier: the
// token after it is an identifier, a literal, a keyword (but `in`, `not`, `else`, `=>`), `{` or `!`, or a
// parenthesized group followed by `{` (`while (i < 3) {`, `catch (e) {`). After it, `:=`, `=`, `.`, `[`, `,`, a
// call not followed by `{`, or any operator is ordinary use of a name (`end := 5`, `match.x = 1`, `type(x)`): "".
// The lookahead runs only for a word of the table, with the scanner's error reporting muted.
func (p *Parser) statementWordHint() string {
	class, h := hint.Word(p.tokenLit)
	if class != hint.WordAtStatement && class != hint.WordAtFunction {
		return ""
	}
	bkp := p.scanner.Backup()
	errorHandler, hintHandler := p.scanner.errorHandler, p.scanner.hintHandler
	p.scanner.errorHandler, p.scanner.hintHandler = nil, nil
	defer func() {
		p.scanner.Restore(bkp)
		p.scanner.errorHandler, p.scanner.hintHandler = errorHandler, hintHandler
	}()

	const maxLookahead = 1024 // tokens inside the parenthesized group
	next, _, _ := p.scanner.Scan()
	switch {
	case next == tokens.LParen:
		for depth, n := 1, 0; depth > 0; n++ {
			next, _, _ = p.scanner.Scan()
			switch {
			case next == tokens.LParen:
				depth++
			case next == tokens.RParen:
				depth--
			case next == tokens.EOF || n > maxLookahead:
				return ""
			}
		}
		if next, _, _ = p.scanner.Scan(); next == tokens.LBrace {
			return h
		}
		return ""
	case next.IsLiteral(), next == tokens.LBrace, next == tokens.Not:
		return h
	case next.IsKeyword():
		if next == tokens.In || next == tokens.NotKw || next == tokens.Else || next == tokens.Arrow {
			return ""
		}
		return h
	}
	return ""
}

func (p *Parser) errorExpected(pos core.Pos, msg string) {
	p.error(pos, p.expectedMsg(pos, msg))
}

// expectedMsg is the message of an error that expected msg at pos: "expected " + msg, and what was found when pos
// is the current token's.
func (p *Parser) expectedMsg(pos core.Pos, msg string) string {
	msg = "expected " + msg
	if pos == p.pos {
		// error happened at the current position: provide more specific
		switch {
		case p.token == tokens.Semicolon && p.tokenLit == "\n":
			msg += ", found newline"
		case p.token.IsLiteral():
			msg += ", found " + p.tokenLit
		default:
			msg += ", found '" + p.token.String() + "'"
		}
	}
	return msg
}

func (p *Parser) next() {
	if p.trace && p.pos.IsValid() {
		s := p.token.String()
		switch {
		case p.token.IsLiteral():
			p.printTrace(s, p.tokenLit)
		case p.token.IsOperator(), p.token.IsKeyword():
			p.printTrace(`"` + s + `"`)
		default:
			p.printTrace(s)
		}
	}
	p.token, p.tokenLit, p.pos = p.scanner.Scan()
}

func (p *Parser) peekToken() token.Token {
	bkp := p.scanner.Backup()
	tok, _, _ := p.scanner.Scan()
	p.scanner.Restore(bkp)
	return tok
}

func (p *Parser) printTrace(a ...any) {
	const (
		dots = ". . . . . . . . . . . . . . . . . . . . . . . . . . . . . . . "
		n    = len(dots)
	)

	filePos := p.file.Position(p.pos)
	_, _ = fmt.Fprintf(p.traceOut, "%5d: %5d:%3d: ", p.pos, filePos.Line,
		filePos.Column)
	i := 2 * p.indent
	for i > n {
		_, _ = fmt.Fprint(p.traceOut, dots)
		i -= n
	}
	_, _ = fmt.Fprint(p.traceOut, dots[0:i])
	_, _ = fmt.Fprintln(p.traceOut, a...)
}

func (p *Parser) safePos(pos core.Pos) core.Pos {
	fileBase := p.file.Base
	fileSize := p.file.Size

	if int(pos) < fileBase || int(pos) > fileBase+fileSize {
		return core.Pos(fileBase + fileSize)
	}
	return pos
}

func tracep(p *Parser, msg string) *Parser {
	p.printTrace(msg, "(")
	p.indent++
	return p
}

func untracep(p *Parser) {
	p.indent--
	p.printTrace(")")
}
