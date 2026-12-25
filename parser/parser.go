package parser

import (
	"fmt"
	"io"
	"regexp"
	"regexp/syntax"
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
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/timetext"
)

type bailout struct{}

var stmtStart = map[token.Token]bool{
	tokens.Break:    true,
	tokens.Continue: true,
	tokens.For:      true,
	tokens.If:       true,
	tokens.Return:   true,
	tokens.Export:   true,
}

// Error represents a parser error. Its kind is errs.KindSyntax (Kind).
type Error struct {
	Pos ast.SourceFilePos

	// End is the position right after the offending token (exclusive): Pos plus the token's length. An error at the
	// end of the file, or at no token (between tokens, at a newline), has End == Pos.
	End ast.SourceFilePos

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

// Kind answers the error's kind: every parse error is errs.KindSyntax.
func (e Error) Kind() string { return errs.KindSyntax }

// ErrorList is a collection of parser errors.
type ErrorList []*Error

// Add adds a new parser error to the collection, its end its position.
func (p *ErrorList) Add(at ast.SourceFilePos, msg string) {
	*p = append(*p, &Error{Pos: at, End: at, Msg: msg})
}

// addHint adds a parser error with its end and a hint.
func (p *ErrorList) addHint(at, end ast.SourceFilePos, msg, hint string) {
	*p = append(*p, &Error{Pos: at, End: end, Msg: msg, Hint: hint})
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
	if len(p) == 2 {
		return fmt.Sprintf("%s (and 1 more error)", p[0])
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
	src       []byte // the source text the scanner reads (tokenEnd scans it again); set before the scanner is built
	errors    ErrorList
	scanner   *Scanner
	pos       pos.Pos
	token     token.Token
	tokenLit  string
	leadHint  string  // the table C hint of the innermost statement being parsed, when it begins with a word (wordHint)
	opWord    string  // the last identifier operand, or the callee identifier of the last call of one (wordHint)
	opNext    pos.Pos // the position of the token right after opWord (after the call's ')' when opCall)
	opCall    bool    // opWord is the callee of a call: opNext follows its )
	inParams  bool    // parsing a parameter list: its names are no words from other languages
	exprLevel int     // < 0: in control clause, >= 0: in expression
	forInLHS  bool    // parsing potential for-in lhs; keep `in` for stmt parsing
	forInNest int     // parentheses nesting while parsing potential for-in lhs
	syncPos   pos.Pos // last sync position
	syncCount int     // number of advance calls without progress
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

	// rangeMode: what a '..' in the expression being climbed is (parseExpr, parseBracketExpr)
	rangeMode rangeMode
}

// NewParser creates a Parser.
func NewParser(file *ast.SourceFile, src []byte, trace io.Writer) *Parser {
	p := &Parser{
		file:     file,
		src:      src, // the scanner reports an error at the first character from its constructor (tokenEnd)
		trace:    trace != nil,
		traceOut: trace,
	}
	p.scanner = NewScanner(p.file, src,
		func(at ast.SourceFilePos, msg string) {
			p.errors.addHint(at, p.tokenEnd(at), msg, "")
		}, 0)
	p.scanner.hintHandler = func(at ast.SourceFilePos, msg, hint string) {
		p.errors.addHint(at, p.tokenEnd(at), msg, hint)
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
	mode := p.rangeMode
	p.rangeMode = rangeExpr // a whole expression: "low..high[:step]" is the range literal (climbBinaryExpr)
	expr := p.parseBinaryExpr(token.LowestPrec + 1)
	p.rangeMode = mode

	// `c ? a : b`: there is no ternary
	if p.token == tokens.Question {
		return p.refuseTernary(expr, reports, then)
	}
	return expr
}

// rangeMode is what a '..' is in the expression being climbed: the range literal "low..high[:step]" of a whole
// expression (parseExpr), the range of keys "lo..hi" of a key, which takes no step — inside brackets ':' is the
// slice's — or nothing, in a slice bound (parseBracketExpr), which leaves the '..' to parseIndexOrSlice to refuse.
type rangeMode int

const (
	rangeExpr rangeMode = iota // the range literal, a step after ':'
	rangeKey                   // the range of keys x[lo..hi], x@(lo..hi): no step
	rangeNone                  // a slice bound: '..' ends the expression
)

// parseBracketExpr parses an expression inside the brackets of an index or a slice, or the parentheses of a subset
// access: a key (mode rangeKey) or a slice bound (rangeNone). A conditional value is taken bare there: a key or a
// bound ends where the conditional value ends (its last branch is a whole expression).
func (p *Parser) parseBracketExpr(mode rangeMode) ast.Expression {
	if p.token == tokens.If {
		return p.parseConditional()
	}
	saved := p.rangeMode
	p.rangeMode = mode
	x := p.parseBinaryExpr(token.LowestPrec + 1)
	p.rangeMode = saved
	return x
}

const (
	// rangePrec is the precedence level of '..' in the climb: above '||', '&&', the comparisons and `in`, so that
	// `3 in 0..5` is `3 in (0..5)` and `x == 0..5` is `x == (0..5)`; below the arithmetic and bitwise operators,
	// which take no part in a bound without parentheses (checkMixes: `1..n+1` has two readings). It shares level 4
	// with '??' — the two never meet without parentheses (checkMixes) — and does not chain: `0..5..7` is refused.
	rangePrec = 4
	// rangeBoundPrec is the precedence a range's high bound and step are climbed at: the arithmetic and bitwise
	// operators, taken so a bound written with one is refused as a whole (checkMixes), never '??' or a comparison,
	// which the range's own climb takes after it
	rangeBoundPrec = 5
)

// parseRange parses the "..high[:step]" of a range given its low bound, producing an *expression.Range — sugar for
// range(low, high[, step]) as a value (rangeExpr), a list of keys inside brackets (rangeKey: no step, and a missing
// or soft high bound is refused as a slice spelled with '..'; answers low then, the '..' skipped).
func (p *Parser) parseRange(low ast.Expression) ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "RangeExpression"))
	}

	at := p.expect(tokens.DotDot)
	if p.rangeMode == rangeKey {
		switch p.token {
		case tokens.RBrack, tokens.RParen, tokens.Comma, tokens.Colon, tokens.EOF:
			p.errorHint(at, rangeSliceMsg, rangeSliceHint) // x[lo..], x[lo..:step], x@(lo..)
			return low
		case tokens.Question:
			p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[?lo..?hi]
			p.next()
		}
	}
	high := p.parseBinaryExpr(rangeBoundPrec)

	var step ast.Expression
	if p.rangeMode == rangeExpr && p.token == tokens.Colon {
		p.next()
		step = p.parseBinaryExpr(rangeBoundPrec)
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

// continueBinaryExpr runs the binary-operator precedence climb starting from an already-parsed operand x.
//
// The comparisons the climb joins are collected (comparisonChain) and checked when the run of them ends: a comparison
// whose operand is an unparenthesized comparison, or an unparenthesized '!', is a parse error (checkComparisons).
// The climb of a whole expression (prec1 is the lowest) is then checked for '??' next to '&&', '||', a comparison or
// '..', and for a range bound that is an operation, without parentheses (checkMixes).
func (p *Parser) continueBinaryExpr(x ast.Expression, prec1 int) ast.Expression {
	nerr := len(p.errors)
	x = p.climbBinaryExpr(x, prec1)
	if prec1 == token.LowestPrec+1 {
		p.checkMixes(x, nerr)
	}
	return x
}

// climbBinaryExpr is the precedence climb of continueBinaryExpr. A '..' is joined at rangePrec (parseRange) when
// the climb's rangeMode takes one; it does not chain: after a range, or after an operator looser than '..' whose
// right operand's climb left the '..' (that operand ends in a range), the climb ends at the '..', which the
// enclosing form then refuses (`0..5..7`, `3 in 0..5..7`: expected ';').
func (p *Parser) climbBinaryExpr(x ast.Expression, prec1 int) ast.Expression {
	var chain comparisonChain
	joined := 0 // the precedence of the last operator this climb joined; 0: none yet
	for {
		op, prec := p.token, p.token.Precedence()
		if p.forInLHS && p.forInNest == 0 && op == tokens.In {
			p.checkComparisons(&chain)
			return x
		}
		if op == tokens.DotDot {
			_, chained := x.(*expression.Range)
			if p.rangeMode == rangeNone || rangePrec < prec1 || chained || (joined != 0 && joined < rangePrec) {
				p.checkComparisons(&chain)
				return x
			}
			p.checkComparisons(&chain)
			x = p.parseRange(x)
			joined = rangePrec
			continue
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
			joined = notInPrec
			continue
		}
		if prec < prec1 {
			p.checkComparisons(&chain)
			return x
		}
		if !isComparison(op) {
			p.checkComparisons(&chain)
		}

		at := p.expect(op)

		var y ast.Expression
		if op == tokens.Is {
			y = p.parseTypeOperand(x) // x is T: T is a type expression, never a value
		} else {
			y = p.parseBinaryExpr(prec + 1)
		}

		lhs := x
		x = &expression.Binary{
			LHS:      x,
			RHS:      y,
			Token:    op,
			TokenPos: at,
		}
		if isComparison(op) {
			chain.join(lhs, y, op, at, x)
		}
		joined = prec
		if op == tokens.Is {
			p.checkAfterTypeTest(x.(*expression.Binary))
		}
	}
}

func (p *Parser) parseUnaryExpr() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "UnaryExpression"))
	}

	switch p.token {
	case tokens.Add, tokens.Sub, tokens.Not, tokens.Xor:
		at, op := p.pos, p.token
		p.next()
		x := p.parseUnaryExpr()
		return &expression.Unary{
			Token:    op,
			TokenPos: at,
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
				at := p.pos
				p.errorHint(at, softNameListMsg, softNameListHint) // x.?(a)
				p.advance(stmtStart)
				return &expression.Invalid{From: at, To: p.pos}
			case p.token == tokens.LBrack && !soft:
				at := p.pos
				p.errorHint(at, dotBrackMsg, dotBrackHint) // x.[a]
				p.advance(stmtStart)
				return &expression.Invalid{From: at, To: p.pos}
			default:
				at := p.pos
				h := ""
				if p.token.IsKeyword() { // r.is, r.in: a keyword is read as a key
					key := strconv.Quote(p.token.String())
					if soft {
						key = "?" + key
					}
					h = p.renderHint([]span{exprSpan(x)}, func(t func(int) string) string {
						return "a keyword is no selector: write " + t(0) + "[" + key + "]"
					})
				}
				p.errorHint(at, p.expectedMsg(at, "selector"), h)
				p.advance(stmtStart)
				return &expression.Invalid{From: at, To: p.pos}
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
	var ellipsis pos.Pos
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
				index[1] = p.parseBracketExpr(rangeNone)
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
			index[2] = p.parseBracketExpr(rangeNone)
		}
	}
	if numSeps > 0 && p.token == tokens.DotDot {
		p.errorHint(p.pos, rangeSliceMsg, rangeSliceHint) // x[lo:hi..]
		p.next()
		if p.token != tokens.RBrack && p.token != tokens.EOF {
			p.parseBracketExpr(rangeNone)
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
// (a list of keys), binding as the range literal does, without a step (parseRange). It answers whether the item is a
// bare range, whose ':' is refused — the slice is spelled x[lo:hi], never x[lo..hi:step].
func (p *Parser) parseKeyItem() (ast.Expression, bool) {
	x := p.parseBracketExpr(rangeKey)
	_, bare := x.(*expression.Range)
	return x, bare
}

// parseKeyList parses the rest of a key list x[k1, ?k2, …] after its first item: each item a key or a list of keys,
// optionally marked '?'. A trailing comma and a newline before ']' are accepted, as in an array literal; after one
// key the comma makes it a key list of one (x[k,] answers an array of one, x[k] the bare part).
func (p *Parser) parseKeyList(x ast.Expression, lbrack pos.Pos, first expression.KeyItem) ast.Expression {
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
			p.parseBracketExpr(rangeNone)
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
	// breakLabelMsg, continueLabelMsg and loopLabelMsg refuse the label of `break x`, `continue x` and `x: for`
	breakLabelMsg    = "break takes no label: it leaves the innermost loop"
	continueLabelMsg = "continue takes no label: it goes on with the innermost loop"
	loopLabelMsg     = "a loop takes no label"
	loopLabelHint    = "to leave or continue an outer loop, put the loops to stop in a function and return from it"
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
	at := p.pos
	p.next()
	switch p.token {
	case tokens.RBrack, tokens.RParen, tokens.Colon, tokens.DotDot, tokens.Comma, tokens.EOF:
		p.error(at, softEmptyMsg)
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
		var v int64
		if h, bad := leadingZeroInt(p.tokenLit); bad {
			p.errorHint(p.pos, "leading zero in a decimal integer literal", h)
		} else {
			var err error
			v, err = strconv.ParseInt(p.tokenLit, 0, 64)
			if err == strconv.ErrRange {
				p.error(p.pos, "number out of range")
			} else if err != nil {
				p.error(p.pos, "invalid integer")
			}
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

	case tokens.RegexString:
		return p.parseRegexLit()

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
		if p.isLambdaHead() {
			return p.parseLambda() // ?x => …
		}
		p.error(p.pos, softValueMsg)

	case tokens.At: // an '@' where an operand starts: `@(0)`, a line that starts with `@(`
		p.error(p.pos, atMsg)

	default:
		p.errorExpected(p.pos, "operand")
	}

	at := p.pos
	p.advance(stmtStart)
	return &expression.Invalid{From: at, To: p.pos}
}

func (p *Parser) parseImportExpr() ast.Expression {
	at := p.pos
	p.next()
	p.expect(tokens.LParen)
	if p.token != tokens.String {
		p.errorExpected(p.pos, "module name")
		p.advance(stmtStart)
		return &expression.Invalid{From: at, To: p.pos}
	}

	// module name
	moduleName, _ := strconv.Unquote(p.tokenLit)
	expr := &expression.Import{
		ModuleName: moduleName,
		Token:      tokens.Import,
		TokenPos:   at,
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

	at := p.pos
	p.error(at, "illegal char literal")
	p.next()
	return &expression.Invalid{
		From: at,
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

	at := p.pos
	p.error(at, msg)
	p.next()
	return &expression.Invalid{
		From: at,
		To:   p.pos,
	}
}

func (p *Parser) parseTimeLit() ast.Expression {
	v, err := strconv.Unquote(p.tokenLit)
	if err == nil {
		parsed, perr := timetext.ParseTime(v)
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

	at := p.pos
	p.error(at, "illegal time literal")
	p.next()
	return &expression.Invalid{From: at, To: p.pos}
}

func (p *Parser) parseDateLit() ast.Expression {
	v, err := strconv.Unquote(p.tokenLit)
	if err == nil {
		parsed, perr := timetext.ParseDate(v)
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

	at := p.pos
	p.error(at, "illegal date literal")
	p.next()
	return &expression.Invalid{From: at, To: p.pos}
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

	at := p.pos
	p.error(at, "illegal uuid literal")
	p.next()
	return &expression.Invalid{From: at, To: p.pos}
}

// parseRegexLit reads re"…": the raw text between the quotes is the pattern, compiled here as regex(s) compiles it
// (RE2, Perl flags) so that a pattern that does not compile is an error at the literal, the same at every
// optimization level. The node keeps the source and its compiled form; the compiler builds the value from them.
func (p *Parser) parseRegexLit() ast.Expression {
	src := p.tokenLit
	if len(src) >= 2 && src[0] == '"' && src[len(src)-1] == '"' {
		pattern := src[1 : len(src)-1]
		compiled, err := regexp.Compile(pattern)
		if err == nil {
			x := &scalar.Regex{
				Pattern:  pattern,
				Compiled: compiled,
				ValuePos: p.pos,
				Literal:  src,
			}
			p.next()
			return x
		}
		at := p.pos
		msg := err.Error()
		if serr, ok := err.(*syntax.Error); ok {
			msg = serr.Code.String() + ": `" + serr.Expr + "`"
		}
		p.error(at, "illegal regex literal: "+msg)
		p.next()
		return &expression.Invalid{From: at, To: p.pos}
	}

	// not terminated: the scanner has reported it
	at := p.pos
	p.next()
	return &expression.Invalid{From: at, To: p.pos}
}

func (p *Parser) parseFuncLit() ast.Expression {
	if p.trace {
		defer untracep(tracep(p, "expression.Function"))
	}

	typ := p.parseFuncType()
	if p.token == tokens.Arrow {
		// `func(a) int => a`: the body after '=>' is parsed as a lambda's, and the error advises the block
		hint := p.errorLater(p.pos, funcArrowMsg)
		apos := p.pos
		p.next()
		body, expr := p.parseArrowBody(apos)
		if expr != nil && (len(typ.Results) > 1 || len(typ.Results) == 1 && isUndefinedType(typ.Results[0].Type)) {
			hint("") // `return expr` answers one value: no advice for several results or none
		} else {
			header := span{typ.FuncPos, typ.End()}
			hint(p.funcFormHint([]span{header}, func(term func(int) string) string { return term(0) }, expr, body))
		}
		return &expression.Function{Type: typ, Body: body}
	}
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

	at := p.expect(tokens.Func)
	params := p.parseIdentList()
	var results []*expression.Result
	if p.isTypeStart() {
		// the result declaration: an identifier right after ')' is a type (`func(a) int`, `func(a) any r`)
		results = p.parseResults()
	}
	return &expression.FunctionType{
		FuncPos: at,
		Params:  params,
		Results: results,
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
		s := p.parseStmt()
		if e, ok := s.(*statement.Export); ok && e.Decl != nil {
			list = append(list, e.Decl) // `export x := 1`: the declaration, then the export of what it declares
		}
		list = append(list, s)
	}
	return
}

func (p *Parser) parseIdent() *expression.Identifier {
	at := p.pos
	name := "_"

	if p.token == tokens.Ident {
		name = p.tokenLit
		p.next()
	} else {
		p.expect(tokens.Ident)
	}
	return &expression.Identifier{
		NamePos: at,
		Name:    name,
	}
}

func (p *Parser) parseIdentList() *expression.Identifiers {
	if p.trace {
		defer untracep(tracep(p, "IdentList"))
	}

	var params []*expression.Identifier
	var decls []expression.Param
	lparen := p.expect(tokens.LParen)
	inParams := p.inParams
	p.inParams = true
	defer func() { p.inParams = inParams }()
	isVarArgs, declared := false, false
	if p.token != tokens.RParen {
		for {
			id, d, written, rest := p.parseParam()
			params = append(params, id)
			decls = append(decls, d)
			declared = declared || written
			isVarArgs = rest
			if isVarArgs || p.token != tokens.Comma {
				break
			}
			p.next()
		}
	}

	rparen := p.expect(tokens.RParen)
	list := &expression.Identifiers{
		LParen:  lparen,
		RParen:  rparen,
		VarArgs: isVarArgs,
		List:    params,
	}
	if declared {
		list.Params = decls
		p.checkParamOrder(list)
	}
	return list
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

	if p.isTypeAliasHead() {
		return p.parseTypeAliasStmt()
	}

	switch p.token {
	case // simple statements
		tokens.Func, tokens.Ident, tokens.Int,
		tokens.Float, tokens.Decimal, tokens.Char, tokens.ByteChar, tokens.String, tokens.RunesString, tokens.BytesString,
		tokens.TimeString, tokens.DateString, tokens.UUIDString, tokens.RegexString, tokens.RawString, tokens.FString,
		tokens.True, tokens.False, tokens.Undefined, tokens.Import, tokens.LParen, tokens.LBrace,
		tokens.LBrack, tokens.Add, tokens.Sub, tokens.Mul, tokens.And, tokens.Xor,
		tokens.Not, tokens.Question, tokens.Ellipsis: // '?' and '...' start a destructuring target
		s := p.parseSimpleStmt(false)
		if !p.refuseLoopLabel(s) {
			p.expectSemi()
		}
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
		at := p.pos
		p.error(at, atMsg)
		p.advance(stmtStart)
		return &statement.Invalid{From: at, To: p.pos}
	default:
		at := p.pos
		p.errorExpected(at, "statement")
		p.advance(stmtStart)
		return &statement.Invalid{From: at, To: p.pos}
	}
}

func (p *Parser) parseForStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "ForStmt"))
	}

	at := p.expect(tokens.For)

	// for {}
	if p.token == tokens.LBrace {
		body := p.parseBlockStmt()
		p.expectSemi()

		return &statement.For{
			ForPos: at,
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
		forInStmt.ForPos = at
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
		ForPos: at,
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

	at := p.expect(tok)

	if p.token == tokens.Ident {
		// a label only when the statement ends after it: `break unless x` is another mistake
		switch p.peekToken() {
		case tokens.Semicolon, tokens.RBrace, tokens.EOF:
			msg := breakLabelMsg
			if tok == tokens.Continue {
				msg = continueLabelMsg
			}
			p.errorHint(p.pos, msg, loopLabelHint)
			p.next()
		}
	}
	p.expectSemi()
	return &statement.Branch{Token: tok, TokenPos: at}
}

// refuseLoopLabel refuses the label of a loop, `outer: for …`, after its name was read as the statement s; the loop
// is then parsed as the next statement. A word of table C (`try: for …`) is another mistake.
func (p *Parser) refuseLoopLabel(s ast.Statement) bool {
	if p.token != tokens.Colon {
		return false
	}
	x, ok := s.(*statement.Expression)
	if !ok {
		return false
	}
	name, ok := x.Expr.(*expression.Identifier)
	if !ok || p.peekToken() != tokens.For {
		return false
	}
	if _, h := hint.Word(name.Name); h != "" {
		return false
	}
	p.errorHint(name.Pos(), loopLabelMsg, loopLabelHint)
	p.next()
	return true
}

// parseIfStmt parses an `if` statement, or — at a statement's start, not after `else` (elseIf) — the conditional
// value used as a statement.
func (p *Parser) parseIfStmt(elseIf bool) ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "IfStmt"))
	}

	at := p.expect(tokens.If)
	init, cond, value := p.parseIfHeader()
	if value && elseIf {
		p.errorHint(p.pos, p.expectedMsg(p.pos, "'{'"), blocksHint()) // `} else if c then x else y`
	}
	if value {
		// `if c then a else b` at a statement's start: the conditional value as an expression statement
		x := p.parseConditionalRest(at, cond, true)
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
		IfPos: at,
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

	retPos := p.pos
	p.expect(tokens.Return)

	var list []ast.Expression
	var ellipsis pos.Pos
	if p.token != tokens.Semicolon && p.token != tokens.RBrace {
		list = p.parseExprList()
		if p.token == tokens.Ellipsis {
			// `return xs...`: the spread
			ellipsis = p.pos
			if len(list) > 1 {
				p.error(ellipsis, spreadReturnMsg)
			}
			p.next()
		}
	}
	p.expectSemi()
	return &statement.Return{
		ReturnPos: retPos,
		Results:   list,
		Ellipsis:  ellipsis,
	}
}

func (p *Parser) parseDeferStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "DeferStmt"))
	}

	at := p.expect(tokens.Defer)
	x := p.parseExpr()
	p.expectSemi()

	switch x.(type) {
	case *expression.Call, *expression.MethodCall:
		return &statement.Defer{DeferPos: at, Call: x}
	}
	p.error(x.Pos(), "expression in defer must be a function or method call")
	return &statement.Invalid{From: at, To: p.safePos(x.End())}
}

// parseExportStmt parses an export statement: `export a, b` (declared names), or `export` before a declaration —
// `export x := 1`, `export int n = 3`, `export a, b := f()`, `export type t = …` — which it answers with the
// declaration in Decl, for parseStmtList to place before it, and the names it declares. Any other form (`export {a:
// 1}`, `export func(x) { … }`, `export a + b`) keeps its expression in Value for the compiler, which refuses it
// with a hint written from the module; an assignment that declares nothing (`export x = 1`, `export x++`) is
// refused here.
func (p *Parser) parseExportStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "ExportStmt"))
	}

	at := p.pos
	p.expect(tokens.Export)
	if p.isTypeAliasHead() {
		decl := p.parseTypeAliasStmt()
		a, ok := decl.(*statement.TypeAlias)
		if !ok {
			return decl // refused: the statement says why
		}
		name := &expression.Identifier{Name: a.Name, NamePos: a.NamePos}
		return &statement.Export{ExportPos: at, Names: []ast.Identifier{name}, Decl: decl}
	}
	if p.isExportNameList() {
		var names []ast.Identifier
		names = append(names, p.parseIdent())
		for p.token == tokens.Comma {
			p.next()
			names = append(names, p.parseIdent())
		}
		p.expectSemi()
		return &statement.Export{ExportPos: at, Names: names}
	}
	start := p.pos
	s := p.parseSimpleStmt(false)
	p.expectSemi()
	switch s := s.(type) {
	case *statement.Assign:
		if s.Token != tokens.Define && !s.IsDeclaration() {
			break
		}
		var names []ast.Identifier
		for _, x := range s.LHS {
			var id *expression.Identifier
			switch t := x.(type) {
			case *expression.Identifier:
				id = t
			case *expression.UnpackTarget:
				id = t.Name
			default:
				return s // `export a.b := 1`: no declaration; the compiler refuses it as it refuses `a.b := 1`
			}
			if id.Name != "_" {
				names = append(names, id)
			}
		}
		if len(names) == 0 {
			p.error(start, exportNoNameMsg)
			return &statement.Invalid{From: at, To: p.pos}
		}
		return &statement.Export{ExportPos: at, Names: names, Decl: s}
	case *statement.Expression:
		return &statement.Export{ExportPos: at, Value: s.Expr}
	case *statement.Invalid:
		return s
	}
	p.error(start, exportFormMsg)
	return &statement.Invalid{From: at, To: p.pos}
}

// isExportNameList reports whether the names form of an export starts at the current token: names separated by
// commas, then the end of the statement (`export a, b`).
func (p *Parser) isExportNameList() bool {
	if p.token != tokens.Ident {
		return false
	}
	return p.scanAhead(func(next func() token.Token) bool {
		for {
			switch next() {
			case tokens.Semicolon, tokens.EOF, tokens.RBrace:
				return true
			case tokens.Comma:
				if next() != tokens.Ident {
					return false
				}
			default:
				return false
			}
		}
	})
}

func (p *Parser) parseSimpleStmt(forIn bool) ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "SimpleStmt"))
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
	if isDeclList(x) {
		return p.parseDeclStmt(x, forIn)
	}
	if forIn && p.token == tokens.In {
		return p.parseForInTargets(x) // for k, v in xs, for i, ?v in xs
	}
	if p.token != tokens.Assign && p.token != tokens.Define {
		p.refuseUnpackTargets(x)
	}

	switch p.token {
	case tokens.Assign, tokens.Define: // assignment statement
		at, tok := p.pos, p.token
		p.next()
		y := p.parseExprList()
		return &statement.Assign{
			LHS:      x,
			RHS:      y,
			Token:    tok,
			TokenPos: at,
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
		at, tok := p.pos, p.token
		p.next()
		y := p.parseExpr()
		return &statement.Assign{
			LHS:      []ast.Expression{x[0]},
			RHS:      []ast.Expression{y},
			Token:    tok,
			TokenPos: at,
		}
	case tokens.FallbackAssign:
		// `x ??= v` is spelled `x ?= v`: refused, the hint written from the source, and parsed on as `?=`
		at := p.pos
		p.next()
		y := p.parseExpr()
		h := p.renderHint([]span{exprSpan(x[0]), exprSpan(y)}, func(t func(int) string) string {
			return "write " + t(0) + " ?= " + t(1)
		})
		p.errorHint(at, fallbackAssignMsg, h)
		return &statement.Assign{
			LHS:      []ast.Expression{x[0]},
			RHS:      []ast.Expression{y},
			Token:    tokens.QuestionAssign,
			TokenPos: at,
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
	if p.isDeclHead() {
		return p.parseDeclTarget() // int x, any ?b, int ...tail
	}
	switch p.token {
	case tokens.Question:
		at := p.pos
		p.next()
		if p.token != tokens.Ident {
			p.error(at, softValueMsg) // `?1`, `?(x)`: a '?' where a value starts
			p.advance(stmtStart)
			return &expression.Invalid{From: at, To: p.pos}
		}
		return &expression.UnpackTarget{From: at, Soft: true, Name: p.parseIdent()}
	case tokens.Ellipsis:
		at := p.pos
		p.next()
		soft := p.parseTargetSoftMark()
		return &expression.UnpackTarget{From: at, Ellipsis: at, Soft: soft, Name: p.parseIdent()}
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

	at := p.pos
	name := "_"
	switch p.token {
	case tokens.Ident:
		name = p.tokenLit
	case tokens.String:
		v, _ := strconv.Unquote(p.tokenLit)
		name = v
	default:
		p.errorExpected(at, "record key")
	}

	p.next()
	colonPos := p.expect(tokens.Colon)
	valueExpr := p.parseExpr()
	return &composite.RecordElement{
		Key:      name,
		KeyPos:   at,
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
	switch {
	case p.isTypedLambdaHead(): // int x =>, int ?x =>, ?x =>
		params = p.parseLambdaParam()
	case p.token == tokens.Ident: // x =>
		fpos := p.pos
		arg := p.parseIdent()
		params = &expression.Identifiers{
			LParen:  fpos,
			VarArgs: false,
			List:    []*expression.Identifier{arg},
			RParen:  p.pos,
		}
	case p.token == tokens.LParen: // () =>
		params = p.parseIdentList()
	default:
		p.errorExpected(p.pos, "lambda parameter list")
		params = &expression.Identifiers{LParen: p.pos, RParen: p.pos}
	}

	// `(int a) int => …` (isParenLambdaHead): a lambda takes no result declaration — the error advises func
	var hint func(string)
	var result *ast.TypeExpr
	if p.token != tokens.Arrow && p.isTypeStart() {
		result = p.parseTypeExpr()
		hint = p.errorLater(result.Pos(), lambdaResultMsg)
	}

	apos := p.expect(tokens.Arrow)
	body, expr := p.parseArrowBody(apos)
	if hint != nil && expr != nil && isUndefinedType(result) {
		hint("") // `return expr` answers a value: no advice for a result declared undefined
	} else if hint != nil {
		terms := []span{{params.LParen, params.End()}, {result.Pos(), result.End()}}
		hint(p.funcFormHint(terms, func(term func(int) string) string {
			return "func" + term(0) + " " + term(1)
		}, expr, body))
	}

	return &expression.Function{
		Type: &expression.FunctionType{
			FuncPos: params.LParen,
			Params:  params,
		},
		Body: body,
	}
}

// parseArrowBody parses the body after a lambda's '=>' (at apos, behind it): a block, or an expression — the
// function's one result, expr, held in a block of the parser's whose LBrace is the '=>'.
func (p *Parser) parseArrowBody(apos pos.Pos) (body *statement.Block, expr ast.Expression) {
	if p.token == tokens.LBrace {
		return p.parseBody(), nil // => { ... }
	}
	expr = p.parseExpr() // => expr
	return &statement.Block{
		LBrace: apos,
		RBrace: expr.End(),
		Stmts: []ast.Statement{
			&statement.Return{
				ReturnPos: apos,
				Results:   []ast.Expression{expr},
			},
		},
	}, expr
}

// isUndefinedType reports whether te is exactly `undefined`, the result declaration of no return value.
func isUndefinedType(te *ast.TypeExpr) bool {
	return te != nil && len(te.Names) == 1 && te.Names[0].Name == "undefined"
}

// funcFormHint is the hint of a body written after '=>' where a func is meant: `write <head> { return <expr> }`, or
// `write <head> <block as written>` for `=> { … }`. head writes the func's header from terms, its source pieces.
// No hint when a piece cannot be read or the advice does not fit one line (renderHint).
func (p *Parser) funcFormHint(terms []span, head func(term func(int) string) string, expr ast.Expression,
	body *statement.Block) string {
	all := append(terms[:len(terms):len(terms)], span{body.LBrace, body.End()})
	if expr != nil {
		all[len(all)-1] = exprSpan(expr)
	}
	b := len(all) - 1
	return p.renderHint(all, func(term func(int) string) string {
		text := term(b)
		if expr != nil {
			text = "{ return " + text + " }"
		}
		return "write " + head(term) + " " + text
	})
}

// leadingZeroInt reports whether lit, an integer literal, is a decimal integer of two or more digits starting with
// 0 (`010`, `00`, `0_9`): refused, since C and Go read `010` as octal and Kavun spells octal `0o10` only. The hint
// writes the octal and decimal spellings of the digits, each only where it compiles (octal digits, in range): `0o10`
// / `10` for `010`, `9` for `09`, `0` for `00`.
func leadingZeroInt(lit string) (string, bool) {
	if len(lit) < 2 || lit[0] != '0' || strings.ContainsRune("xXoObB", rune(lit[1])) {
		return "", false
	}
	digits := strings.ReplaceAll(lit, "_", "")
	if len(digits) < 2 {
		return "", false
	}
	n := strings.TrimLeft(digits, "0")
	if n == "" {
		return "write 0", true
	}
	_, decErr := strconv.ParseUint(n, 10, 63)
	_, octErr := strconv.ParseUint(n, 8, 63)
	switch {
	case decErr == nil && octErr == nil:
		return hint.Fit("write 0o" + n + " for octal, or " + n), true
	case decErr == nil:
		return hint.Fit("write " + n), true
	case octErr == nil:
		return hint.Fit("write 0o" + n + " for octal"), true
	}
	return "", true
}

// errorLater reports a parse error whose hint is known only once more of the source is parsed (a body after the
// error): the answer, called then, gives the error that hint — "" when the source parsed since reported errors of
// its own, since advice built from a broken piece would not compile.
func (p *Parser) errorLater(at pos.Pos, msg string) func(hint string) {
	n := len(p.errors)
	p.errorHint(at, msg, "")
	if len(p.errors) == n {
		return func(string) {} // discarded: another error on the line
	}
	e, reports := p.errors[n], p.reports
	return func(hint string) {
		if p.reports != reports {
			hint = ""
		}
		e.Hint = hint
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

	// int x =>, int ?x =>, ?x =>
	if p.isTypedLambdaHead() {
		return true
	}

	// () =>, (a, b) =>, (int a, b = 1) =>; (int a) int => (refused by parseLambda)
	if p.token == tokens.LParen {
		return p.isParenLambdaHead()
	}

	return false
}

func (p *Parser) expect(token token.Token) pos.Pos {
	at := p.pos

	if p.token != token {
		p.errorExpected(at, "'"+token.String()+"'")
	}
	p.next()
	return at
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

func (p *Parser) error(at pos.Pos, msg string) {
	p.errorHint(at, msg, "")
}

// errorHint reports a parse error with a hint — what to write instead — or "" for none.
func (p *Parser) errorHint(at pos.Pos, msg, hint string) {
	p.reports++
	filePos := p.file.Position(at)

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
		hint = p.wordHint(at, msg)
	}
	p.errors.addHint(filePos, p.tokenEnd(filePos), msg, hint)
}

// tokenEnd answers the end of the token that starts at the error position at (exclusive): the source is scanned
// again from there, one token, by a scanner of its own. An error at no token's start — whitespace, a newline — and
// one at the end of the file end where they start. Run only when an error is reported.
func (p *Parser) tokenEnd(at ast.SourceFilePos) ast.SourceFilePos {
	src := p.src
	if at.Offset < 0 || at.Offset >= len(src) {
		return at
	}
	rest := src[at.Offset:]
	file := ast.NewFileSet().AddFile("", -1, len(rest))
	sc := NewScanner(file, rest, nil, ScanComments|DoNotInsertSemis)
	tok, _, start := sc.Scan()
	if tok == tokens.EOF || file.Offset(start) != 0 || sc.offset == 0 {
		return at
	}
	return p.file.Position(p.file.FileSetPos(at.Offset + sc.offset))
}

// wordHint is the hint of a parse error at `at` that has none of its own, from the table of words from other
// languages (internal/hint Words), by the word's POSITION (hint.Position), most specific first:
//
//   - the parser fails ON the word (the token at `at`): a WordAtError word (`if a and b`), never inside a
//     parameter list; and `not`, a keyword of `not in` only, where an operand is expected → `write !x`;
//   - the parser fails on the token right after a WordAtFunction word at an expression start: an identifier
//     followed by `(`, `:`, `=>` or `{` (`lambda x: x`, `function f(x) {`), or a `{` right after a call of the
//     word (`function(x) { … }`);
//   - the innermost statement being parsed begins with a WordAtStatement or WordAtFunction word, used as no Kavun
//     statement uses an identifier (leadHint: `while (i < 3) {`, `let x = 1`).
//
// A heuristic: a mistake that involves no such word keeps the plain message, and a word used as a name — a
// variable, a parameter, a field, a selector — is never one (a Kavun keyword never reaches the table).
func (p *Parser) wordHint(at pos.Pos, msg string) string {
	if at == p.pos {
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
		if at == p.opNext {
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

func (p *Parser) errorExpected(at pos.Pos, msg string) {
	p.error(at, p.expectedMsg(at, msg))
}

// expectedMsg is the message of an error that expected msg at `at`: "expected " + msg, and what was found when
// `at` is the current token's.
func (p *Parser) expectedMsg(at pos.Pos, msg string) string {
	msg = "expected " + msg
	if at == p.pos {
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

func (p *Parser) safePos(at pos.Pos) pos.Pos {
	fileBase := p.file.Base
	fileSize := p.file.Size

	if int(at) < fileBase || int(at) > fileBase+fileSize {
		return pos.Pos(fileBase + fileSize)
	}
	return at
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
