package parser

import (
	"sort"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/hint"
)

// The conditional value `if c then a else b` answers a when c is true, else b; only the chosen one is evaluated. An
// `if` where an expression begins starts it (parseExpr, parseExprNoRange); at a statement's start, an `if` whose
// condition is followed by `then` is the form used as an expression statement (parseIfStmt), any other is the `if`
// statement. `then` is a contextual keyword: an identifier spelled "then" right after the condition, so no name
// breaks. `else` is required, and `else if` chains. A line may break before or after `then` and `else`, so a chain is
// written one arm per line. The form extends as far as it can, so it has one reading only where nothing else shares
// its operands: as an operand of another operator, written directly in a `then` branch, or as a condition (of an
// `if` statement, a loop, another conditional value) it takes parentheses (P-27); a slot that ends where the form
// ends — a key, a slice bound, an argument, an element — takes it bare. The ternary `c ? a : b` does not exist; it is
// refused with the new spelling written from the source.

const (
	// thenWord is the contextual keyword between a conditional value's condition and its first branch
	thenWord = "then"

	ternaryMsg            = "there is no '? :' operator"
	conditionalOperandMsg = "a conditional value inside another expression takes parentheses"
	conditionalThenMsg    = "a conditional value written in a 'then' branch takes parentheses"
	conditionalCondMsg    = "a conditional value as a condition takes parentheses"
	conditionalInitMsg    = "a conditional value takes no init statement"
)

// parseConditional parses the conditional value `if c then a else b` from its `if`. A condition that is itself a
// bare conditional value is refused (refuseConditional).
func (p *Parser) parseConditional() *expression.Conditional {
	if p.trace {
		defer untracep(tracep(p, "Conditional"))
	}

	ifPos := p.expect(tokens.If)
	var cond ast.Expression
	if p.token == tokens.If {
		cond = p.refuseConditional(conditionalCondMsg)
	} else {
		cond = p.parseExpr()
		p.conditionTernary(cond)
	}
	return p.parseConditionalRest(ifPos, cond, false)
}

// parseConditionalRest parses a conditional value after its condition: `then a else b`. A `then` branch that starts
// with `if` is refused (refuseConditional). stmt is whether the form is a statement (`if ok then save() else
// log()`): there an assignment written as a branch, or a missing `else`, is the `if` statement written with `then`,
// and the error's hint is table C's for `then` — write the blocks with { … }.
func (p *Parser) parseConditionalRest(ifPos core.Pos, cond ast.Expression, stmt bool) *expression.Conditional {
	p.atThen()
	thenPos := p.pos
	if p.isThen() {
		p.next()
		p.skipNewline()
	} else {
		p.errorExpected(p.pos, "'"+thenWord+"'")
	}

	blockHint := ""
	if stmt && p.token == tokens.LBrace {
		blockHint = p.blockHint(cond) // `if c then { y = 2 } else { y = 3 }`: the statement may be meant
	}

	var then ast.Expression
	if p.token == tokens.If {
		then = p.refuseConditional(conditionalThenMsg)
	} else {
		then = p.parseBranch(blockHint, func() ast.Expression {
			p.thenBranch = true
			return p.parseExpr()
		})
	}

	p.skipNewlineBeforeElse()
	if stmt && p.token != tokens.Else {
		p.errorHint(p.pos, p.expectedMsg(p.pos, "'else'"), blocksHint()) // `if c then x = 1`, `if c then f()`
	}
	elsePos := p.expect(tokens.Else)
	p.skipNewline()
	elseExpr := p.parseBranch(blockHint, p.parseExpr)
	if stmt && isAssignOp(p.token) {
		p.errorHint(p.pos, p.expectedMsg(p.pos, "';'"), blocksHint()) // `if c then f() else x = 2`
	}

	return &expression.Conditional{
		IfPos:   ifPos,
		Cond:    cond,
		ThenPos: thenPos,
		Then:    then,
		ElsePos: elsePos,
		Else:    elseExpr,
	}
}

// recordBranchNote extends the error of a record literal that fails to parse as a branch of a conditional value: the
// parser cannot tell a record written wrong from statements meant for the `if` statement's block.
const recordBranchNote = " (a '{' after then / else starts a record; statements go in if c { … } else { … })"

// parseBranch parses a branch of a conditional value with parse. A branch that starts with '{' is a record literal;
// when it fails to parse, its first error — the one inside its braces — names the second possible cause
// (recordBranchNote), and takes hint, the statement written with blocks, when there is one (blockHint).
func (p *Parser) parseBranch(hint string, parse func() ast.Expression) ast.Expression {
	if p.token != tokens.LBrace {
		return parse()
	}
	from, to := p.pos, p.braceEnd()
	n := len(p.errors)
	x := parse()
	if len(p.errors) > n {
		first, last := p.file.Position(from), p.file.Position(to)
		for _, e := range p.errors[n:] {
			if !posBefore(e.Pos, first) && !posBefore(last, e.Pos) {
				e.Msg += recordBranchNote
				if hint != "" {
					e.Hint = hint
				}
				break
			}
		}
	}
	return x
}

// posBefore reports whether a comes before b in the file.
func posBefore(a, b ast.SourceFilePos) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Column < b.Column
}

// braceEnd answers the position of the '}' that closes the '{' at the current token, or the end of the file. The
// lookahead runs with the scanner's error reporting muted.
func (p *Parser) braceEnd() core.Pos {
	restore := p.lookahead()
	defer restore()
	for depth := 1; ; {
		tok, _, pos := p.scanner.Scan()
		switch tok {
		case tokens.LBrace:
			depth++
		case tokens.RBrace:
			if depth--; depth == 0 {
				return pos
			}
		case tokens.EOF:
			return pos
		}
	}
}

// lookahead prepares a scan ahead of the current token: the scanner's state is backed up and its error reporting
// muted until the answered restore runs.
func (p *Parser) lookahead() (restore func()) {
	bkp := p.scanner.Backup()
	errorHandler, hintHandler := p.scanner.errorHandler, p.scanner.hintHandler
	p.scanner.errorHandler, p.scanner.hintHandler = nil, nil
	return func() {
		p.scanner.Restore(bkp)
		p.scanner.errorHandler, p.scanner.hintHandler = errorHandler, hintHandler
	}
}

// blockHint is the hint of a conditional value at a statement's start whose branches are all written in braces
// (`if c then { y = 2 } else { y = 3 }`): the `if` statement with those blocks, written from the source —
// `write if c { y = 2 } else { y = 3 }` — `else if` arms included. "" when a branch is not in braces, or when the
// statement written so does not parse (the braces hold a record: `{a: 1, b 2}`). The current token is the '{' of the
// `then` branch.
func (p *Parser) blockHint(cond ast.Expression) string {
	condText, ok := p.sourceText(exprSpan(cond))
	if !ok {
		return ""
	}
	restore := p.lookahead()
	defer restore()

	var sb strings.Builder
	sb.WriteString("if " + condText + " ")
	tok, lit, pos := p.token, p.tokenLit, p.pos
	next := func() {
		tok, lit, pos = p.scanner.Scan()
		if tok == tokens.Semicolon && lit == "\n" {
			tok, lit, pos = p.scanner.Scan()
		}
	}
	for {
		if tok != tokens.LBrace {
			return ""
		}
		from := pos
		for depth := 1; depth > 0; {
			tok, _, pos = p.scanner.Scan()
			switch tok {
			case tokens.LBrace:
				depth++
			case tokens.RBrace:
				depth--
			case tokens.EOF:
				return ""
			}
		}
		block, ok := p.rawText(span{from, pos + 1})
		if !ok {
			return ""
		}
		sb.WriteString(block)
		next()
		if tok != tokens.Else {
			break
		}
		sb.WriteString(" else ")
		next()
		if tok != tokens.If {
			continue
		}
		// else if c then { … }: the condition runs up to `then`
		condFrom := core.NoPos
		for depth := 0; ; {
			tok, lit, pos = p.scanner.Scan()
			if !condFrom.IsValid() {
				condFrom = pos
			}
			switch {
			case tok == tokens.EOF:
				return ""
			case tok == tokens.LParen, tok == tokens.LBrack, tok == tokens.LBrace:
				depth++
			case tok == tokens.RParen, tok == tokens.RBrack, tok == tokens.RBrace:
				depth--
			}
			if depth == 0 && (tok == tokens.Ident && lit == thenWord) {
				break
			}
		}
		c, ok := p.rawText(span{condFrom, pos})
		if !ok || strings.TrimSpace(c) == "" {
			return ""
		}
		sb.WriteString("if " + strings.TrimSpace(c) + " ")
		next()
	}

	// the hint is given only when the statement it writes parses
	stmt := sb.String()
	sub := NewParser(p.file.Set().AddFile("<hint>", -1, len(stmt)), []byte(stmt), nil)
	if _, err := sub.ParseFile(); err != nil {
		return ""
	}
	return hint.Fit("write " + stmt)
}

// blocksHint is table C's hint for `then` (C10): the `if` statement writes its blocks with { … }.
func blocksHint() string {
	_, h := hint.Word(thenWord)
	return h
}

// isAssignOp reports whether tok is an assignment, a declaration, a compound assignment or `++` / `--`: what follows
// a statement's target, never an expression.
func isAssignOp(tok token.Token) bool {
	switch tok {
	case tokens.Assign, tokens.Define, tokens.QuestionAssign, tokens.FallbackAssign, tokens.Inc, tokens.Dec,
		tokens.AddAssign, tokens.SubAssign, tokens.MulAssign, tokens.QuoAssign, tokens.RemAssign, tokens.AndAssign,
		tokens.OrAssign, tokens.XorAssign, tokens.ShlAssign, tokens.ShrAssign, tokens.AndNotAssign:
		return true
	}
	return false
}

// isThen reports whether the current token is the contextual keyword `then`.
func (p *Parser) isThen() bool {
	return p.token == tokens.Ident && p.tokenLit == thenWord
}

// atThen reports whether `then` follows: the current token, or the next one after a newline — which it then skips.
func (p *Parser) atThen() bool {
	if p.isThen() {
		return true
	}
	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		bkp := p.scanner.Backup()
		tok, lit, _ := p.scanner.Scan()
		p.scanner.Restore(bkp)
		if tok == tokens.Ident && lit == thenWord {
			p.next()
			return true
		}
	}
	return false
}

// skipNewline skips the newline after `then` or `else`: the form goes on on the next line.
func (p *Parser) skipNewline() {
	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		p.next()
	}
}

// conditionTernary writes the hint of a refused ternary that is a whole condition parenthesized: the conditional
// value written bare there is refused too.
func (p *Parser) conditionTernary(cond ast.Expression) {
	if t := p.ternary; t.node != nil && t.node == cond && t.err.Hint != "" {
		t.err.Hint = p.ternaryHint(t.node, true)
	}
}

// refuseConditional parses a conditional value written where it takes parentheses — an operand of another
// operator, directly in a `then` branch, or a condition — and reports it with msg at its `if`. The hint writes it
// parenthesized when that is its one reading and nothing else was reported while it was parsed: in a `then` branch
// when the enclosing form's `else` follows (`if a then if b then x else y else z` has one reading, the inner `if`
// taking the first `else`); elsewhere when its last `else` branch is no binary operator or range, which the
// enclosing operator could have taken instead (`1 + if c then a else b * 2`, `if if a then b else c + 1 then …`).
func (p *Parser) refuseConditional(msg string) *expression.Conditional {
	pos := p.pos
	e := p.pendingError(pos, msg)
	reports := p.reports
	x := p.parseConditional()
	if e == nil || p.reports != reports {
		return x
	}
	if msg == conditionalThenMsg {
		p.skipNewlineBeforeElse()
		if p.token != tokens.Else {
			return x
		}
	} else if open(lastElse(x)) {
		return x
	}
	e.Hint = p.renderHint([]span{exprSpan(x)}, func(t func(int) string) string {
		return "parenthesize: (" + t(0) + ")"
	})
	return x
}

// skipNewlineBeforeElse skips a newline that `else` follows.
func (p *Parser) skipNewlineBeforeElse() {
	if p.token == tokens.Semicolon && p.tokenLit == "\n" && p.peekToken() == tokens.Else {
		p.next()
	}
}

// lastElse answers the `else` branch that ends x's `else if` chain.
func lastElse(x *expression.Conditional) ast.Expression {
	for {
		next, ok := x.Else.(*expression.Conditional)
		if !ok {
			return x.Else
		}
		x = next
	}
}

// open reports whether e, the end of an unparenthesized conditional value, is an operator another one around the
// conditional could have taken: a binary operator or a range.
func open(e ast.Expression) bool {
	switch e.(type) {
	case *expression.Binary, *expression.Range:
		return true
	}
	return false
}

// refuseTernary reports the ternary `cond ? a : b` at its '?' — the conditional value is `if c then a else b` — and
// parses it on as that form. The hint writes the new form from the source (ternaryHint) when nothing but ternaries
// was reported while the expression was parsed (reports: the non-ternary reports when it began); then is whether the
// expression is the `then` branch of a conditional value, where the new form takes parentheses.
func (p *Parser) refuseTernary(cond ast.Expression, reports int, then bool) ast.Expression {
	questionPos := p.pos
	e := p.pendingError(questionPos, ternaryMsg)
	p.ternaryReports++
	p.next()
	trueExpr := p.parseExpr()
	colonPos := p.expect(tokens.Colon)
	falseExpr := p.parseExpr()
	x := &expression.Conditional{
		IfPos:   exprStart(cond),
		Cond:    cond,
		ThenPos: questionPos,
		Then:    trueExpr,
		ElsePos: colonPos,
		Else:    falseExpr,
	}
	p.ternaries = append(p.ternaries, x)
	if p.reports-p.ternaryReports != reports {
		return x
	}
	if e == nil {
		// an earlier ternary on the line stands: when it is inside this one (`(c ? 1 : 2) ? 3 : 4`), its hint
		// writes this whole one
		t := p.ternary
		if t.node == nil || len(p.errors) == 0 || p.errors[len(p.errors)-1] != t.err || !inside(exprSpan(t.node), exprSpan(x)) {
			return x
		}
		e = t.err
	}
	e.Hint = p.ternaryHint(x, then)
	p.ternary = ternaryError{node: x, err: e}
	return x
}

// inside reports whether the span a lies within b.
func inside(a, b span) bool { return b.from <= a.from && a.to <= b.to }

// ternaryError is the last ternary refused with a hint: its node, and its error, whose hint parseSimpleStmt writes
// parenthesized when the ternary is a whole expression statement, where `if` would begin the statement.
type ternaryError struct {
	node *expression.Conditional
	err  *Error
}

// ternaryHint writes the hint of the refused ternary x — `write if c then a else b`, parenthesized when wrap — with
// every ternary inside it written in the new form too (ternaryText).
func (p *Parser) ternaryHint(x *expression.Conditional, wrap bool) string {
	s, ok := p.ternaryText(x)
	if !ok {
		return ""
	}
	if wrap {
		s = "(" + s + ")"
	}
	return hint.Fit("write " + s)
}

// ternaryText writes the refused ternary x as `if c then a else b`, a `then` branch that is a conditional value
// parenthesized.
func (p *Parser) ternaryText(x *expression.Conditional) (string, bool) {
	cond, ok1 := p.convertedText(exprSpan(x.Cond))
	then, ok2 := p.convertedText(exprSpan(x.Then))
	els, ok3 := p.convertedText(exprSpan(x.Else))
	if !ok1 || !ok2 || !ok3 {
		return "", false
	}
	if _, nested := x.Then.(*expression.Conditional); nested {
		then = "(" + then + ")"
	}
	return "if " + cond + " then " + then + " else " + els, true
}

// convertedText answers the source text of s with each refused ternary inside it written in the new form.
func (p *Parser) convertedText(s span) (string, bool) {
	if t := p.ternaryAt(s); t != nil {
		return p.ternaryText(t)
	}
	// the outermost ternaries strictly inside s, in source order
	var inner []span
	var nodes []*expression.Conditional
	for _, t := range p.ternaries {
		ts := exprSpan(t)
		if !inside(ts, s) || ts == s {
			continue
		}
		outermost := true
		for _, u := range p.ternaries {
			us := exprSpan(u)
			if us != ts && us != s && inside(ts, us) && inside(us, s) {
				outermost = false
				break
			}
		}
		if outermost {
			inner = append(inner, ts)
			nodes = append(nodes, t)
		}
	}
	if len(inner) == 0 {
		return p.sourceText(s)
	}
	sort.Slice(nodes, func(i, j int) bool { return exprSpan(nodes[i]).from < exprSpan(nodes[j]).from })
	var sb strings.Builder
	at := s.from
	for _, t := range nodes {
		ts := exprSpan(t)
		text, ok := p.rawText(span{at, ts.from})
		if !ok {
			return "", false
		}
		sb.WriteString(text)
		if text, ok = p.ternaryText(t); !ok {
			return "", false
		}
		sb.WriteString(text)
		at = ts.to
	}
	text, ok := p.rawText(span{at, s.to})
	if !ok {
		return "", false
	}
	sb.WriteString(text)
	text = strings.TrimSpace(sb.String())
	return text, text != ""
}

// ternaryAt answers the refused ternary whose span is s, or nil.
func (p *Parser) ternaryAt(s span) *expression.Conditional {
	for _, t := range p.ternaries {
		if exprSpan(t) == s {
			return t
		}
	}
	return nil
}

// rawText answers the source text of s untrimmed (the pieces between the ternaries convertedText writes).
func (p *Parser) rawText(s span) (string, bool) {
	f, src := p.file, p.scanner.src
	if !s.from.IsValid() || !s.to.IsValid() || int(s.from) < f.Base || int(s.to) > f.Base+f.Size || s.to < s.from {
		return "", false
	}
	from, to := f.Offset(s.from), f.Offset(s.to)
	if to > len(src) {
		return "", false
	}
	return string(src[from:to]), true
}

// pendingError reports a parse error at pos whose hint is set once the construct it refuses has been parsed, and
// answers it — or nil when it was not recorded (an earlier error on its line stands).
func (p *Parser) pendingError(pos core.Pos, msg string) *Error {
	n := len(p.errors)
	p.error(pos, msg)
	if len(p.errors) == n {
		return nil
	}
	e := p.errors[n]
	e.Hint = ""
	return e
}
