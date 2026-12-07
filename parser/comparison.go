package parser

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/hint"
)

// An expression has one reading (design_principles.md P-27): a comparison does not chain, and '!' does not bind
// into one. `a < b < c` reads `a < b && b < c` in mathematics and `(a < b) < c` by evaluation order; `x > 0 & y > 0`
// parses `x > (0 & y) > 0`; `!x > 0` reads `!(x > 0)` in Python and R and `(!x) > 0` in C. Each is a parse error
// whose hint writes the intended forms from the source text of the operands. A parenthesized operand is one
// reading, so `(a < b) == c` and `(!x) > 0` parse.

const (
	// notInOp stands for `not in` in a comparisonChain: the parser desugars it to !(a in b), so the chain records
	// it under its own token — the marker that keeps it a comparison, never a '!' operand
	notInOp token.Token = tokens.NotKw

	chainMsg   = "comparisons do not chain"
	notOperand = "a '!' operand of a comparison takes parentheses"
)

// isComparison reports whether op is a comparison operator: the precedence-3 set `==` `!=` `<` `<=` `>` `>=` `in`
// (`not in` is parsed apart, see continueBinaryExpr).
func isComparison(op token.Token) bool {
	switch op {
	case tokens.Equal, tokens.NotEqual, tokens.Less, tokens.LessEq, tokens.Greater, tokens.GreaterEq, tokens.In:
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
	pos      []core.Pos       // the operators' positions
}

// join records the comparison lhs op rhs, whose node is node.
func (c *comparisonChain) join(lhs, rhs ast.Expression, op token.Token, pos core.Pos, node ast.Expression) {
	if c.last == nil || lhs != c.last {
		c.operands = append(c.operands[:0], lhs)
		c.ops, c.pos = c.ops[:0], c.pos[:0]
	}
	c.operands = append(c.operands, rhs)
	c.ops = append(c.ops, op)
	c.pos = append(c.pos, pos)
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
	if len(c.ops) > 1 {
		p.errorHint(c.pos[1], chainMsg, p.chainHint(c))
		return
	}
	lhs, rhs := c.operands[0], c.operands[1]
	if n, ok := bareNot(lhs); ok {
		p.errorHint(n.TokenPos, notOperand, p.notLeftHint(n, c.ops[0], rhs))
	} else if n, ok := bareNot(rhs); ok {
		p.errorHint(n.TokenPos, notOperand, p.notRightHint(lhs, c.ops[0], n))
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
type span struct{ from, to core.Pos }

func exprSpan(e ast.Expression) span { return span{exprStart(e), e.End()} }

// exprStart answers where e begins in the source. Unlike Pos, it counts a leading unary operator: Unary.Pos is its
// operand's, and so is the Pos of a binary expression or a range whose left operand is unary.
func exprStart(e ast.Expression) core.Pos {
	for {
		switch x := e.(type) {
		case *expression.Unary:
			return x.TokenPos
		case *expression.Binary:
			e = x.LHS
		case *expression.Range:
			e = x.Low
		case *expression.Ternary:
			e = x.Cond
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
		case tokens.In, notInOp:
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
// order comparison (`a in xs < b`), or any other mix.
func (p *Parser) inChainHint(c *comparisonChain, terms []span) string {
	isIn := func(op token.Token) bool { return op == tokens.In || op == notInOp }
	isEq := func(op token.Token) bool { return op == tokens.Equal || op == tokens.NotEqual }
	ops := c.ops
	switch {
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
		opEnd := b.TokenPos + core.Pos(len(b.Token.String()))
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
// written in parentheses; a '!' whose own operand is a '!' gets no hint (`!!x > 0` has three readings).
func (p *Parser) notLeftHint(n *expression.Unary, op token.Token, rhs ast.Expression) string {
	if _, ok := bareNot(n.Expr); ok {
		return ""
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
