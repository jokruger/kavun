package parser

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/hint"
)

// An expression has one reading (design_principles.md P-27): a comparison does not chain, and '!' does not bind
// into one. `a < b < c` reads `a < b && b < c` in mathematics and `(a < b) < c` by evaluation order; `x > 0 & y > 0`
// parses `x > (0 & y) > 0`; `!x > 0` reads `!(x > 0)` in Python and R and `(!x) > 0` in C. Each is a parse error
// whose hint writes the intended forms from the source text of the operands. A parenthesized operand is one
// reading, so `(a < b) == c` and `(!x) > 0` parse. The absence fallback `??` next to `&&`, `||`, a comparison or
// `..` takes parentheses too: `a ?? b || c` reads `(a ?? b) || c` or `a ?? (b || c)`; and so does an arithmetic or
// bitwise operation as a range bound: `1..n+1` reads `1..(n+1)` or `(1..n)+1` (checkMixes).
//
// The type test `x is T` is a comparison here: it does not chain (`x is int is bool`, `x is int == true`), takes no
// unparenthesized '!' operand (`!x is int`) and no unparenthesized '??' (`a ?? b is int`). Its right operand is a type
// expression, which ends at its last name, so an operator after it would take the whole test as its operand —
// `x is int & y > 0` reads `(x is int) & (y > 0)` to one reader and something else to the next: an operator after a
// type test takes parentheses (checkAfterTypeTest).

const (
	// notInOp stands for `not in` in a comparisonChain: the parser desugars it to !(a in b), so the chain records
	// it under its own token — the marker that keeps it a comparison, never a '!' operand
	notInOp token.Token = tokens.NotKw

	chainMsg    = "comparisons do not chain"
	notOperand  = "a '!' operand of a comparison takes parentheses"
	fallbackMix = "'??' next to '&&', '||', a comparison or '..' takes parentheses"
	// rangeBoundMsg refuses an arithmetic or bitwise operation as a bound or step of a range: `1..n+1` reads
	// `1..(n+1)` or `(1..n)+1`, `1 + 1..4` reads `(1 + 1)..4` or `1 + (1..4)`
	rangeBoundMsg = "an operation as a range bound takes parentheses"

	// fallbackAssignMsg refuses `x ??= v`: the conditional assignment is `x ?= v` (x = x ?? v)
	fallbackAssignMsg = "there is no '??=' operator"

	// typeTestOperandMsg refuses an operator right after a type test (`x is int + 1`, `x is int & y`): the test's type
	// ends at its last name, so the operator would take the whole test as its operand
	typeTestOperandMsg = "a type test is an operand of '%s' only in parentheses"
	// isNotMsg refuses `x is not T`: a type test is negated with '!', `!(x is T)`
	isNotMsg = "there is no 'is not': a type test is negated with '!'"
	// isValueHint is the hint of a value written as the type of a test (`x is 1`)
	isValueHint = "'is' tests a type (x is int): compare a value with =="
)

// isComparison reports whether op is a comparison operator: the precedence-3 set `==` `!=` `<` `<=` `>` `>=` `in`
// and the type test `is` (`not in` is parsed apart, see continueBinaryExpr).
func isComparison(op token.Token) bool {
	switch op {
	case tokens.Equal, tokens.NotEqual, tokens.Less, tokens.LessEq, tokens.Greater, tokens.GreaterEq, tokens.In, tokens.Is:
		return true
	}
	return false
}

// comparisonChain collects the comparisons one precedence climb joins, left to right: operands[i-1] ops[i-1]
// operands[i]. A comparison continues the chain when its left operand is the node of the previous one (last) —
// that node is unparenthesized by construction, since a parenthesized one is an *expression.Parenthesis.
type comparisonChain struct {
	last     ast.Expression   // the node of the last comparison joined
	operands []ast.Expression // o0 … on
	ops      []token.Token    // op1 … opn; notInOp stands for `not in`
	pos      []pos.Pos        // the operators' positions
}

// join records the comparison lhs op rhs, whose node is node.
func (c *comparisonChain) join(lhs, rhs ast.Expression, op token.Token, at pos.Pos, node ast.Expression) {
	if c.last == nil || lhs != c.last {
		c.operands = append(c.operands[:0], lhs)
		c.ops, c.pos = c.ops[:0], c.pos[:0]
	}
	c.operands = append(c.operands, rhs)
	c.ops = append(c.ops, op)
	c.pos = append(c.pos, at)
	c.last = node
}

// checkComparisons reports the run of comparisons collected in c, if it breaks P-27, and empties c: two or more
// joined comparisons are a chain (reported at the second operator); one comparison with an unparenthesized '!'
// operand is reported at the '!'.
func (p *Parser) checkComparisons(c *comparisonChain) {
	if len(c.ops) == 0 {
		return
	}
	defer func() {
		c.last, c.operands, c.ops, c.pos = nil, c.operands[:0], c.ops[:0], c.pos[:0]
	}()
	// an operand that is an unparenthesized '??', or holds a range refused on its own (checkMixes): a hint written
	// from it would mix '??' with a comparison again, or keep the range's mistake, so there is none
	fallback := false
	for _, o := range c.operands {
		if _, ok := bareFallback(o); ok || len(p.mixes(o)) > 0 {
			fallback = true
		}
	}
	if len(c.ops) > 1 {
		h := ""
		if !fallback {
			h = p.chainHint(c)
		}
		p.errorHint(c.pos[1], chainMsg, h)
		return
	}
	lhs, rhs := c.operands[0], c.operands[1]
	if n, ok := bareNot(lhs); ok {
		h := ""
		if !fallback {
			h = p.notLeftHint(n, c.ops[0], rhs)
		}
		p.errorHint(n.TokenPos, notOperand, h)
	} else if n, ok := bareNot(rhs); ok {
		h := ""
		if !fallback {
			h = p.notRightHint(lhs, c.ops[0], n)
		}
		p.errorHint(n.TokenPos, notOperand, h)
	}
}

// bareNot answers e as a '!' expression written without parentheses around it.
func bareNot(e ast.Expression) (*expression.Unary, bool) {
	n, ok := e.(*expression.Unary)
	return n, ok && n.Token == tokens.Not
}

// opText is the spelling of a comparison operator in a hint.
func opText(op token.Token) string {
	if op == notInOp {
		return "not in"
	}
	return op.String()
}

// span is a piece of source text: an operand, or one side of the bitwise operator inside one.
type span struct{ from, to pos.Pos }

func exprSpan(e ast.Expression) span { return span{exprStart(e), exprEnd(e)} }

// exprEnd answers where e ends in the source. Unlike End, it is exact for an arrow lambda with an expression body
// (`x => x + 1`), whose block's End is one past its expression, and for an operator or form that ends in one.
func exprEnd(e ast.Expression) pos.Pos {
	switch x := e.(type) {
	case *expression.Binary:
		return exprEnd(x.RHS)
	case *expression.Unary:
		return exprEnd(x.Expr)
	case *expression.Conditional:
		return exprEnd(x.Else)
	case *expression.Range:
		if x.Step != nil {
			return exprEnd(x.Step)
		}
		return exprEnd(x.High)
	case *expression.Function:
		if b := x.Body; b != nil && len(b.Stmts) == 1 {
			if r, ok := b.Stmts[0].(*statement.Return); ok && r.Result() != nil && r.ReturnPos == b.LBrace {
				return exprEnd(r.Result()) // => expr: the block is the parser's, its LBrace the '=>'
			}
		}
	}
	return e.End()
}

// exprStart answers where e begins in the source. Unlike Pos, it counts a leading unary operator: Unary.Pos is its
// operand's, and so is the Pos of a binary expression or a range whose left operand is unary. A `not in` (a '!'
// directly on an `in`, its TokenPos the `not`) begins where its left operand does.
func exprStart(e ast.Expression) pos.Pos {
	for {
		switch x := e.(type) {
		case *expression.Unary:
			if b, ok := x.Expr.(*expression.Binary); ok && x.Token == tokens.Not && b.Token == tokens.In {
				e = b
				continue
			}
			return x.TokenPos
		case *expression.Binary:
			e = x.LHS
		case *expression.Range:
			e = x.Low
		default:
			return e.Pos()
		}
	}
}

// renderHint writes a hint from its terms: build gets the text of term i, the term's source text. When a term's
// text cannot be read, or the result is no hint (hint.Fit: too long, more than one line, …), there is no hint —
// never a stand-in spelling, whose names could be the script's own variables.
func (p *Parser) renderHint(terms []span, build func(term func(i int) string) string) string {
	texts := make([]string, len(terms))
	for i, s := range terms {
		var ok bool
		if texts[i], ok = p.sourceText(s); !ok {
			return ""
		}
	}
	return hint.Fit(build(func(i int) string { return texts[i] }))
}

// sourceText answers the source text of s, trimmed, or false when s is not a readable piece of this file.
func (p *Parser) sourceText(s span) (string, bool) {
	f, src := p.file, p.scanner.src
	if !s.from.IsValid() || !s.to.IsValid() || int(s.from) < f.Base || int(s.to) > f.Base+f.Size || s.to <= s.from {
		return "", false
	}
	from, to := f.Offset(s.from), f.Offset(s.to)
	if to > len(src) {
		return "", false
	}
	text := strings.TrimSpace(string(src[from:to]))
	return text, text != ""
}

// chainHint is the hint of a chained comparison (design.md § Hints, D-31): `& | ^` inside the chain → each
// comparison parenthesized; a chain through `in` / `not in` → each `in` comparison parenthesized (inChainHint);
// order operators only, or `==` only → the pairs joined by `&&`; `!=` only → the `&&` form or evaluation order; two
// operators mixing `==`, `!=` and order → both readings; order, `==` or `!=`, order (`x > 0 == y > 0`) → the two
// comparisons parenthesized (D-36). No hint for any other mix of three or more operators (neither reading is what
// was meant), when an operand or a piece of a split operand is an unparenthesized '!', or when the bitwise operators
// do not split the chain into single comparisons.
func (p *Parser) chainHint(c *comparisonChain) string {
	n := len(c.ops)
	for _, o := range c.operands {
		if _, ok := bareNot(o); ok {
			return ""
		}
	}

	// `& | ^` inside an interior operand: x > 0 & y > 0 parses x > (0 & y) > 0
	bits := make([]*expression.Binary, n-1)
	withBits := 0
	for i := 1; i < n; i++ {
		var found []*expression.Binary
		bitwiseOps(c.operands[i], &found)
		if len(found) > 0 {
			withBits++
		}
		if len(found) == 1 {
			bits[i-1] = found[0]
		}
	}
	if withBits > 0 {
		for _, b := range bits {
			if b == nil {
				return "" // an interior operand without one, or with several: the comparisons are not clear
			}
		}
		return p.bitwiseChainHint(c, bits)
	}

	terms := make([]span, n+1)
	for i, o := range c.operands {
		terms[i] = exprSpan(o)
	}
	pairs := func(term func(int) string) string {
		var sb strings.Builder
		for i, op := range c.ops {
			if i > 0 {
				sb.WriteString(" && ")
			}
			sb.WriteString(term(i) + " " + opText(op) + " " + term(i+1))
		}
		return sb.String()
	}
	nested := func(term func(int) string) string {
		var sb strings.Builder
		sb.WriteString(strings.Repeat("(", n-1))
		sb.WriteString(term(0))
		for i, op := range c.ops {
			if i > 0 {
				sb.WriteString(")")
			}
			sb.WriteString(" " + opText(op) + " " + term(i+1))
		}
		return sb.String()
	}

	order, eq, ne, in := 0, 0, 0, 0
	for _, op := range c.ops {
		switch op {
		case tokens.Equal:
			eq++
		case tokens.NotEqual:
			ne++
		case tokens.In, notInOp, tokens.Is:
			in++
		default:
			order++
		}
	}
	switch {
	case in > 0:
		return p.inChainHint(c, terms)
	case order == n || eq == n:
		return p.renderHint(terms, func(t func(int) string) string { return "compare each pair: " + pairs(t) })
	case ne == n:
		return p.renderHint(terms, func(t func(int) string) string { return "write " + pairs(t) + ", or " + nested(t) })
	case n == 2:
		return p.renderHint(terms, func(t func(int) string) string {
			return "write " + pairs(t) + ", or " + nested(t) + " to compare the results"
		})
	case n == 3 && isOrder(c.ops[0]) && (c.ops[1] == tokens.Equal || c.ops[1] == tokens.NotEqual) && isOrder(c.ops[2]):
		// x > 0 == y > 0: two comparisons whose results are compared — the one reading anybody means there
		return p.renderHint(terms, func(t func(int) string) string {
			return "write (" + t(0) + " " + opText(c.ops[0]) + " " + t(1) + ") " + opText(c.ops[1]) +
				" (" + t(2) + " " + opText(c.ops[2]) + " " + t(3) + ")"
		})
	default:
		return "" // any other mix of three or more: neither the && form nor evaluation order is what was meant
	}
}

// inChainHint is the hint of a chain through `in` / `not in` (D-37): each `in` comparison is written in parentheses
// and compared with `==` / `!=` — `a in xs == true` → `(a in xs) == true`, `true == a in xs` → `true == (a in xs)`,
// `a in xs == b in ys` → `(a in xs) == (b in ys)` (D-36's three-operator shape, `in` counted as a comparison). No
// hint where that is not one reading: two `in` comparisons sharing an operand (`a in b in c`), an `in` next to an
// order comparison (`a in xs < b`), or any other mix. A type test `x is T` counts as an `in`, and two comparisons
// starting with one have one reading, since a type is no operand: `x is int is bool` → `(x is int) is bool`,
// `x is int < 1` → `(x is int) < 1`.
func (p *Parser) inChainHint(c *comparisonChain, terms []span) string {
	isIn := func(op token.Token) bool { return op == tokens.In || op == notInOp || op == tokens.Is }
	isEq := func(op token.Token) bool { return op == tokens.Equal || op == tokens.NotEqual }
	ops := c.ops
	switch {
	case len(ops) == 2 && ops[0] == tokens.Is:
		if op, ok := c.operands[1].(*expression.TypeOperand); ok && len(op.Type.Names) > 1 {
			return "" // `x is int | y > 0`: the '|' may have meant the bitwise or — `(x is int) | (y > 0)`
		}
		return p.renderHint(terms, func(t func(int) string) string {
			return "parenthesize: (" + t(0) + " is " + t(1) + ") " + opText(ops[1]) + " " + t(2)
		})
	case len(ops) == 2 && isIn(ops[0]) && isEq(ops[1]):
		return p.renderHint(terms, func(t func(int) string) string {
			return "parenthesize: (" + t(0) + " " + opText(ops[0]) + " " + t(1) + ") " + opText(ops[1]) + " " + t(2)
		})
	case len(ops) == 2 && isEq(ops[0]) && isIn(ops[1]):
		return p.renderHint(terms, func(t func(int) string) string {
			return "parenthesize: " + t(0) + " " + opText(ops[0]) + " (" + t(1) + " " + opText(ops[1]) + " " + t(2) + ")"
		})
	case len(ops) == 3 && (isIn(ops[0]) || isOrder(ops[0])) && isEq(ops[1]) && (isIn(ops[2]) || isOrder(ops[2])):
		return p.renderHint(terms, func(t func(int) string) string {
			return "parenthesize: (" + t(0) + " " + opText(ops[0]) + " " + t(1) + ") " + opText(ops[1]) +
				" (" + t(2) + " " + opText(ops[2]) + " " + t(3) + ")"
		})
	}
	return ""
}

// isOrder reports whether op is an order comparison: `<` `<=` `>` `>=`.
func isOrder(op token.Token) bool {
	switch op {
	case tokens.Less, tokens.LessEq, tokens.Greater, tokens.GreaterEq:
		return true
	}
	return false
}

// bitwiseChainHint is the hint of a chain whose every interior operand holds one `& | ^` (bits[i-1] in operand i):
// split there, the chain is n comparisons joined by the bitwise operators, each written in parentheses —
// `x > 0 & y > 0` → `(x > 0) & (y > 0)`. No hint when a side is an unparenthesized '!' (`x > 0 & !y > 0`): written
// as `(!y > 0)` it would be the '!' operand error again.
func (p *Parser) bitwiseChainHint(c *comparisonChain, bits []*expression.Binary) string {
	// terms: o0, then per interior operand its left and right side, then on
	terms := []span{exprSpan(c.operands[0])}
	for i, b := range bits {
		o := exprSpan(c.operands[i+1])
		// a side is a bare '!' exactly when the '!' node spans it: b's left operand starting where the operand
		// starts, or b's right operand ending where it ends
		if n, ok := bareNot(b.LHS); ok && n.TokenPos == o.from {
			return ""
		}
		if n, ok := bareNot(b.RHS); ok && n.End() == o.to {
			return ""
		}
		opEnd := b.TokenPos + pos.Pos(len(b.Token.String()))
		terms = append(terms, span{o.from, b.TokenPos}, span{opEnd, o.to})
	}
	terms = append(terms, exprSpan(c.operands[len(c.operands)-1]))

	return p.renderHint(terms, func(t func(int) string) string {
		var sb strings.Builder
		sb.WriteString("parenthesize each comparison: ")
		for k, op := range c.ops {
			if k > 0 {
				sb.WriteString(" " + bits[k-1].Token.String() + " ")
			}
			sb.WriteString("(" + t(2*k) + " " + opText(op) + " " + t(2*k+1) + ")")
		}
		return sb.String()
	})
}

// bitwiseOps collects the `& | ^` operators of e's binary-operator tree, not looking inside parentheses, calls or
// any other operand.
func bitwiseOps(e ast.Expression, out *[]*expression.Binary) {
	b, ok := e.(*expression.Binary)
	if !ok {
		return
	}
	switch b.Token {
	case tokens.And, tokens.Or, tokens.Xor:
		*out = append(*out, b)
	}
	bitwiseOps(b.LHS, out)
	bitwiseOps(b.RHS, out)
}

// notLeftHint is the hint of `!x op y` (D-28): both readings, `!(x op y)` and `(!x) op y`. A '!' on the right too is
// written in parentheses; a '!' whose own operand is a '!' gets no hint (`!!x > 0` has three readings). A type test
// `!x is T` has one reading worth writing, `!(x is T)`: `(!x) is T` tests a bool, which is known.
func (p *Parser) notLeftHint(n *expression.Unary, op token.Token, rhs ast.Expression) string {
	if _, ok := bareNot(n.Expr); ok {
		return ""
	}
	if op == tokens.Is {
		if t, ok := rhs.(*expression.TypeOperand); ok && t.SoftPos.IsValid() {
			return "" // `!(x is ?int)` is refused again: the '?' is the compiler's to hint
		}
		return p.renderHint([]span{exprSpan(n.Expr), exprSpan(rhs)}, func(t func(int) string) string {
			return "write !(" + t(0) + " is " + t(1) + ")"
		})
	}
	y := exprSpan(rhs)
	rn, rhsNot := bareNot(rhs)
	if rhsNot {
		y = exprSpan(rn.Expr)
	}
	return p.renderHint([]span{exprSpan(n.Expr), y}, func(t func(int) string) string {
		x, y := t(0), t(1)
		if rhsNot {
			y = "(!" + y + ")"
		}
		return "write !(" + x + " " + opText(op) + " " + y + "), or (!" + x + ") " + opText(op) + " " + y +
			" to compare the negation"
	})
}

// notRightHint is the hint of `y op !x`: the negation written in parentheses.
func (p *Parser) notRightHint(lhs ast.Expression, op token.Token, n *expression.Unary) string {
	return p.renderHint([]span{exprSpan(lhs), exprSpan(n.Expr)}, func(t func(int) string) string {
		return "write " + t(0) + " " + opText(op) + " (!" + t(1) + ")"
	})
}

// bareFallback answers e as a '??' expression written without parentheses around it.
func bareFallback(e ast.Expression) (*expression.Binary, bool) {
	b, ok := e.(*expression.Binary)
	return b, ok && b.Token == tokens.Fallback
}

// fallbackMixer answers e as an operator that takes no unparenthesized '??' operand — `&&`, `||` or a comparison,
// `not in` included — with its operands and its spelling.
func fallbackMixer(e ast.Expression) (lhs, rhs ast.Expression, op token.Token, ok bool) {
	switch x := e.(type) {
	case *expression.Binary:
		if x.Token == tokens.LAnd || x.Token == tokens.LOr || isComparison(x.Token) {
			return x.LHS, x.RHS, x.Token, true
		}
	case *expression.Unary:
		// `not in` desugars to !(a in b) with the '!' directly on the `in`; a written `!(a in b)` has parentheses
		if b, isIn := x.Expr.(*expression.Binary); isIn && x.Token == tokens.Not && b.Token == tokens.In {
			return b.LHS, b.RHS, notInOp, true
		}
	}
	return nil, nil, 0, false
}

// fallbackMixNode is one operator of an expression that has an unparenthesized '??' operand.
type fallbackMixNode struct {
	lhs, rhs ast.Expression
	op       token.Token
}

// mixError is one mistake checkMixes found: where it is reported, its message, and the hint it gets when it is the
// expression's one mistake.
type mixError struct {
	at   pos.Pos
	msg  string
	hint func() string
}

// checkMixes reports the operators of the expression x that take parentheses next to each other (P-27):
//
//   - a '??' that is an unparenthesized operand of `&&`, `||` or a comparison: `a ?? b || c` reads `(a ?? b) || c`
//     or `a ?? (b || c)`, `d.?n ?? 0 > 5` reads `(d.?n ?? 0) > 5` or `d.?n ?? (0 > 5)`;
//   - a '??' next to '..': `d.?lo ?? 0..5` reads `(d.?lo ?? 0)..5` or `d.?lo ?? (0..5)`, `0..d.?n ?? 10` reads
//     `0..(d.?n ?? 10)` or `(0..d.?n) ?? 10` (rangeMixes);
//   - a range bound or step that is an arithmetic or bitwise operation: `1..n+1` reads `1..(n+1)` or `(1..n)+1`,
//     `1 + 1..4` reads `(1 + 1)..4` or `1 + (1..4)` (rangeMixes).
//
// x is a whole expression, the result of the climb at the lowest precedence; nerr is the count of errors when its
// climb began. The walk follows the binary operators and the ranges only: a parenthesized expression, a call or an
// index is an expression of its own, checked by its own climb. The error stands at the '??', or at the operator of
// the bound; the hint writes the parentheses (fallbackHint, rangeHint) when the expression has that one mistake and
// nothing else was reported while it was parsed.
func (p *Parser) checkMixes(x ast.Expression, nerr int) {
	found := p.mixes(x)
	if len(found) == 0 {
		return
	}
	clean := len(found) == 1 && len(p.errors) == nerr
	for _, m := range found {
		h := ""
		if clean {
			h = m.hint()
		}
		p.errorHint(m.at, m.msg, h)
	}
}

// mixes answers the mistakes checkMixes reports in x, in the order it reports them.
func (p *Parser) mixes(x ast.Expression) []mixError {
	var found []mixError
	var walk func(e ast.Expression)
	walk = func(e ast.Expression) {
		if lhs, rhs, op, ok := fallbackMixer(e); ok {
			lb, l := bareFallback(lhs)
			rb, r := bareFallback(rhs)
			if l || r {
				m := fallbackMixNode{lhs: lhs, rhs: rhs, op: op}
				at := lb
				if !l {
					at = rb
				}
				found = append(found, mixError{at: at.TokenPos, msg: fallbackMix, hint: func() string { return p.fallbackHint(m) }})
			}
			walk(lhs)
			walk(rhs)
			return
		}
		if r, tail, ok := rangeOf(e); ok {
			found = append(found, p.rangeMixes(r, tail)...)
			walk(r.Low)
			for b := tail; b != nil; {
				walk(b.RHS) // the '??' operands after the range
				next, ok := b.LHS.(*expression.Binary)
				if !ok {
					break
				}
				b = next
			}
			return
		}
		if b, ok := e.(*expression.Binary); ok {
			walk(b.LHS)
			walk(b.RHS)
		}
	}
	walk(x)
	return found
}

// rangeOf answers e as an unparenthesized range, with tail nil, or as a '??' chain whose leftmost operand is an
// unparenthesized range (`0..n ?? 10`, `0..n ?? a ?? b`), tail its top '??'.
func rangeOf(e ast.Expression) (r *expression.Range, tail *expression.Binary, ok bool) {
	if r, ok := e.(*expression.Range); ok {
		return r, nil, true
	}
	top, ok := bareFallback(e)
	if !ok {
		return nil, nil, false
	}
	for b := top; ; {
		switch l := b.LHS.(type) {
		case *expression.Range:
			return l, top, true
		case *expression.Binary:
			if l.Token != tokens.Fallback {
				return nil, nil, false
			}
			b = l
		default:
			return nil, nil, false
		}
	}
}

// rangeMixes answers the mistakes of the range r — tail, when not nil, the '??' chain r is the left operand of — in
// source order: a low bound that is an unparenthesized '??' (fallbackMix, at its '??') or operation (rangeBoundMsg,
// at its operator), a high bound or step that is an unparenthesized operation, and the '??' after the range. Each
// one's hint is the range written with every part in parentheses that takes them (rangeHint).
func (p *Parser) rangeMixes(r *expression.Range, tail *expression.Binary) []mixError {
	h := func() string { return p.rangeHint(r, tail) }
	var found []mixError
	lowFallback := false
	if b, ok := r.Low.(*expression.Binary); ok {
		msg := rangeBoundMsg
		if b.Token == tokens.Fallback {
			msg, lowFallback = fallbackMix, true
		}
		found = append(found, mixError{at: b.TokenPos, msg: msg, hint: h})
	}
	for _, bound := range []ast.Expression{r.High, r.Step} {
		if b, ok := bound.(*expression.Binary); ok {
			found = append(found, mixError{at: b.TokenPos, msg: rangeBoundMsg, hint: h})
		}
	}
	if tail != nil && !lowFallback {
		// a '??' on both sides is one mistake, as `a ?? b && c ?? d` is: (a ?? b)..(c ?? d)
		found = append(found, mixError{at: tail.TokenPos, msg: fallbackMix, hint: h})
	}
	return found
}

// rangeHint is the hint of a range with a part that takes parentheses: the range written from the source with that
// part in parentheses — an operation as a bound or step (`parenthesize: 1..(n+1)`, `parenthesize: (1 + 1)..4`,
// `parenthesize: 0..n:(k*2)`), a '??' low bound (`parenthesize: (d.?lo ?? 0)..5`), and a '??' after the range
// (tail) taken into its last bound or step (`parenthesize: 0..(d.?n ?? 10)`). That is the one reading offered: the
// other one makes the range an operand of the arithmetic, which raises, or of '??', which a range never needs. The
// range alone is written, so the hint holds inside a larger expression and inside brackets (x[0..(n+1)]).
func (p *Parser) rangeHint(r *expression.Range, tail *expression.Binary) string {
	parts := []ast.Expression{r.Low, r.High}
	if r.Step != nil {
		parts = append(parts, r.Step)
	}
	terms := make([]span, len(parts))
	wrap := make([]bool, len(parts))
	for i, e := range parts {
		terms[i] = exprSpan(e)
		_, wrap[i] = e.(*expression.Binary)
	}
	if last := len(parts) - 1; tail != nil {
		terms[last] = span{exprStart(parts[last]), exprEnd(tail)}
		wrap[last] = true
	}
	return p.renderHint(terms, func(t func(int) string) string {
		text := func(i int) string {
			if wrap[i] {
				return "(" + t(i) + ")"
			}
			return t(i)
		}
		s := "parenthesize: " + text(0) + ".." + text(1)
		if len(parts) == 3 {
			s += ":" + text(2)
		}
		return s
	})
}

// fallbackHint is the hint of `a ?? b op c`, `c op a ?? b` or `a ?? b op c ?? d` (op `&&`, `||` or a comparison):
// each '??' operand parenthesized, the other operator's reading kept — `parenthesize: (a ?? b) || c`,
// `parenthesize: c == (a ?? b)`. That is the one reading offered, never the one that makes the comparison or the
// logical operator an operand of '??' (`a ?? (b || c)`, `(c == a) ?? b`). A '??' chain is parenthesized whole:
// `a ?? b ?? c || d` → `(a ?? b ?? c) || d`. The reading keeps the operator at the top, so the hint holds inside a
// larger expression too.
func (p *Parser) fallbackHint(m fallbackMixNode) string {
	_, lok := bareFallback(m.lhs)
	_, rok := bareFallback(m.rhs)
	terms := []span{exprSpan(m.lhs), exprSpan(m.rhs)}
	return p.renderHint(terms, func(t func(int) string) string {
		l, r := t(0), t(1)
		if lok {
			l = "(" + l + ")"
		}
		if rok {
			r = "(" + r + ")"
		}
		return "parenthesize: " + l + " " + opText(m.op) + " " + r
	})
}

// parseTypeOperand parses the right operand of the type test `lhs is T`, after `is`: a type expression, names joined
// by '|'. A '?' before a name is kept for the compiler, which refuses it with its hint (`x is ?int` → `x is int |
// undefined`). `lhs is not T` is refused here: a type test is negated with '!', and the hint writes `!(lhs is T)`
// where lhs needs no parentheses of its own inside it.
func (p *Parser) parseTypeOperand(lhs ast.Expression) *expression.TypeOperand {
	notAt := pos.NoPos
	if p.token == tokens.NotKw {
		notAt = p.pos
		p.next()
	}
	op := &expression.TypeOperand{Type: &ast.TypeExpr{}}
	if !p.isTypeStart() && p.token != tokens.Question {
		// `x is 1`, `x is "a"`: a value where the type is written
		p.errorHint(p.pos, p.expectedMsg(p.pos, "type name"), p.typeOperandHint(lhs))
	}
	for {
		if p.token == tokens.Question {
			if !op.SoftPos.IsValid() {
				op.SoftPos = p.pos
			}
			p.next()
		}
		op.Type.Names = append(op.Type.Names, p.parseTypeName())
		if p.token != tokens.Or {
			break
		}
		p.next()
	}
	if notAt.IsValid() {
		h := ""
		if !op.SoftPos.IsValid() && !needsParens(lhs) {
			h = p.renderHint([]span{exprSpan(lhs), exprSpan(op)}, func(t func(int) string) string {
				return "write !(" + t(0) + " is " + t(1) + ")"
			})
		}
		p.errorHint(notAt, isNotMsg, h)
	}
	return op
}

// needsParens reports whether e, written as the left operand of a type test inside `!( … )`, would be read another
// way: a comparison, '&&', '||', '??', a '!' operand or a conditional value.
func needsParens(e ast.Expression) bool {
	switch x := e.(type) {
	case *expression.Binary:
		return x.Token.Precedence() <= 4
	case *expression.Unary:
		return x.Token == tokens.Not
	case *expression.Conditional:
		return true
	}
	return false
}

// checkAfterTypeTest refuses an operator right after the type test t (`x is int + 1`, `x is int & y > 0`, `x is int
// ?? false`): the test's type ends at its last name, so the operator would take the whole test as its left operand,
// which a reader of `x is int & y > 0` does not expect. Parenthesized, the test is one operand: `(x is int) & (y >
// 0)`. A comparison after it is a chain (checkComparisons), `&&` / `||` join tests as they join comparisons. The hint
// parenthesizes the test, except before `&` `|` `^`: what follows is not parsed yet, and `(x is int) & y > 0` would
// be the one comparison `((x is int) & y) > 0` — the writer's `(y > 0)` cannot be seen from here.
func (p *Parser) checkAfterTypeTest(t *expression.Binary) {
	op := p.token
	if op.Precedence() <= 3 && op != tokens.DotDot {
		return
	}
	h := ""
	bitwise := op == tokens.And || op == tokens.Or || op == tokens.Xor
	if !bitwise && !needsParens(t.LHS) && len(p.mixes(t)) == 0 { // `a == x is int + 1`, `a ?? b..c is int + 1`: fix that first
		h = p.renderHint([]span{exprSpan(t)}, func(t func(int) string) string {
			return "parenthesize the type test: (" + t(0) + ")"
		})
	}
	p.errorHint(p.pos, fmt.Sprintf(typeTestOperandMsg, op.String()), h)
}

// typeNamesText matches the text of type names joined by '|' (`int | float`, `fs.file`).
var typeNamesText = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?(\s*\|\s*[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?)*\s*$`)

// typeOperandHint is the hint of a type test whose type operand does not start with a type name (the current token):
// `x is (int | float)` → the names without the parentheses; `x is "int"` naming a builtin type → the name; a value
// (`x is 1`, `x is "a"`, `x is true`) → compare it with `==`; anything else (`x is func`, `x is []`) none. The test is
// written from the source, and only when its left operand stands as it is (needsParens).
func (p *Parser) typeOperandHint(lhs ast.Expression) string {
	write := func(types string) string {
		if needsParens(lhs) {
			return ""
		}
		return p.renderHint([]span{exprSpan(lhs)}, func(t func(int) string) string { return "write " + t(0) + " is " + types })
	}
	switch p.token {
	case tokens.LParen:
		src := p.scanner.src
		from := p.file.Offset(p.pos) + 1
		if from > len(src) {
			return ""
		}
		end := strings.IndexByte(string(src[from:]), ')')
		if end < 0 || !typeNamesText.Match(src[from:from+end]) {
			return ""
		}
		names := strings.Split(string(src[from:from+end]), "|")
		for i, n := range names {
			names[i] = strings.TrimSpace(n)
			if names[i] == "enum" || names[i] == "any" && len(names) > 1 || slices.Contains(names[:i], names[i]) {
				return "" // the names written would be refused as a type
			}
		}
		if h := write(strings.Join(names, " | ")); h != "" {
			return hint.Fit(h + ": a type expression takes no parentheses")
		}
		return ""
	case tokens.String:
		if name, err := strconv.Unquote(p.tokenLit); err == nil && name != "enum" && value.IsBuiltinTypeName(name) {
			return write(name)
		}
		return isValueHint
	case tokens.Int, tokens.Float, tokens.Char, tokens.True, tokens.False:
		return isValueHint
	}
	return ""
}
