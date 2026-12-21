package parser

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/hint"
)

// Declarations. A type name creates a new variable, as ':=' does: `int x = 1`, `any x`, `int ?x`, `int q, any r =
// v`, `for int i = 0; …`, `for i, string name in names`. A parameter is `T name`, `?name`, `name = default`,
// `T ...rest`; a result declaration follows a function's parameter list (`func(a) int`, `func(a) any r`,
// `func(a) int q = 0, int r = 0`).
//
// A declaration is recognized by its shape, never by what a name is: a type expression — names, plain or dotted,
// joined by '|' — directly followed by a name (optionally '?' or '...' before it), which no expression is. Which
// names are types is the compiler's business: type position has its own lookup.

const (
	// declMixMsg refuses a target list mixing declared and undeclared names (`int q, r = v`)
	declMixMsg = "where one target of a list declares a type, every named target declares one"
	// declDefineMsg refuses a declared type before ':=' (`int x := 1`, `int q, r := v`)
	declDefineMsg = "':=' declares untyped names; a declared type takes '='"
	// blankTypeMsg refuses a type on '_' (`int _ = v`, `int q, int _ = v`)
	blankTypeMsg = "'_' ignores a value: it takes no type"
	// restSoftParamMsg refuses `...?xs` / `T ...?xs` in a parameter list
	restSoftParamMsg = "a rest parameter takes no '?'"
	// restDefaultMsg refuses a default value on the rest parameter
	restDefaultMsg = "a rest parameter takes no default value"
	// optionalOrderMsg refuses a required parameter after an optional one
	optionalOrderMsg = "optional parameters ('?name', 'name = value') come after the required ones and before the rest"
	// resultNamesMsg refuses a result list mixing named and unnamed results
	resultNamesMsg = "the results are all named or all unnamed"
	// lambdaUnionMsg refuses several types on an unparenthesized lambda parameter (`int | string x => …`)
	lambdaUnionMsg = "an unparenthesized lambda parameter takes one type name"
	// lambdaResultMsg refuses a result declaration on a lambda (`(int a) int => a * 2`): a result is declared by func
	lambdaResultMsg = "a lambda takes no result declaration"
	// funcArrowMsg refuses '=>' after a func header (`func(a) int => a`): a func body is a block
	funcArrowMsg = "a 'func' body is a block in '{ }': '=>' begins a lambda's body"
	// varMsg refuses `var`: a type name or ':=' declares
	varMsg = "there is no 'var': ':=' or a type name declares a variable ('any' for any value)"
	// spreadReturnMsg refuses a spread return of several expressions (`return a, xs...`)
	spreadReturnMsg = "a spread return takes one expression: return xs..."
	// aliasSoftMsg refuses '?' with no type after it in a type alias (`type opt = ?`); before a type name
	// (`type opt = ?int`) the compiler refuses it with the same message
	aliasSoftMsg = "'?' marks a declared name that may have no value: it is no part of a type"
	// aliasDottedMsg refuses a dotted alias name (`type fs.file = int`)
	aliasDottedMsg = "a type alias is named by one plain name: a dotted name is a type a module owns"
	// aliasListMsg refuses several names in one alias statement (`type n, m = int`)
	aliasListMsg = "a type alias statement names one alias: write a statement for each"
	// exportFormMsg refuses an export of an assignment that declares nothing (`export x = 1`, `export x++`)
	exportFormMsg = "export takes a declaration (export x := …) or the names a module declares (export x, y)"
	// exportNoNameMsg refuses an exported declaration that declares no name (`export _ := f()`)
	exportNoNameMsg = "the declaration exports no name: '_' declares nothing"
	// enumPlaceMsg refuses `enum { … }` anywhere but as the whole right side of a type statement
	enumPlaceMsg = "an enum is declared by a type statement of its own: type name = enum { … }"
	// enumSoftTypeMsg refuses a '?' before an enum's value type (`enum ?int { … }`): every element of a typed enum has
	// a value
	enumSoftTypeMsg = "an enum's value type takes no '?': every element of a typed enum has a value"
	// enumNameLitMsg refuses an element's declared name that is no string literal (`a as b`)
	enumNameLitMsg = "an element's name is a string literal: a as \"name\""
)

// enumWord begins the right side of an enum declaration, `type status = enum { pending, shipped }`; anywhere else it
// is an ordinary identifier.
const enumWord = "enum"

// asWord declares an enum element's name, `low as "Low"`; it is a word only in an enum's braces, an ordinary
// identifier everywhere else.
const asWord = "as"

// typeWord begins a type alias statement, `type number = int | float`; anywhere else it is an ordinary identifier.
const typeWord = "type"

// varWord is the declarer of other languages, refused where a type is written.
const varWord = "var"

// isTypeStart reports whether the current token may begin a type name: an identifier, or `undefined` (a type name
// of a whole result declaration only — the compiler refuses it elsewhere).
func (p *Parser) isTypeStart() bool {
	return p.token == tokens.Ident || p.token == tokens.Undefined
}

// scanAhead runs scan over the tokens after the current one, with the scanner's error reporting muted, and
// restores the scanner afterwards.
func (p *Parser) scanAhead(scan func(next func() token.Token) bool) bool {
	restore := p.lookahead()
	defer restore()
	return scan(func() token.Token {
		t, _, _ := p.scanner.Scan()
		return t
	})
}

// skipTypeExpr reads the rest of a type expression whose first token (a type-name start) is behind it, answering
// the token after the expression, or ILLEGAL when what follows a '.' or a '|' is no name.
func skipTypeExpr(next func() token.Token) token.Token {
	t := next()
	for {
		for t == tokens.Period {
			if t = next(); t != tokens.Ident {
				return tokens.Illegal
			}
			t = next()
		}
		if t != tokens.Or {
			return t
		}
		if t = next(); t != tokens.Ident && t != tokens.Undefined {
			return tokens.Illegal
		}
		t = next()
	}
}

// declFollows reports whether t may follow a declared target of a statement: the end of the target list ('=',
// ':=', an assignment operator, ',', `in`) or of the statement (a bare declaration).
func declFollows(t token.Token) bool {
	switch t {
	case tokens.Assign, tokens.Define, tokens.Comma, tokens.In, tokens.Semicolon, tokens.RBrace, tokens.EOF,
		tokens.AddAssign, tokens.SubAssign, tokens.MulAssign, tokens.QuoAssign, tokens.RemAssign, tokens.AndAssign,
		tokens.OrAssign, tokens.XorAssign, tokens.ShlAssign, tokens.ShrAssign, tokens.AndNotAssign,
		tokens.QuestionAssign, tokens.Inc, tokens.Dec:
		return true
	}
	return false
}

// isDeclHead reports whether a declared target starts at the current token: a type expression, then a name —
// `?` or `...` (and the refused `...?`) may come before it — then a token that ends a target (declFollows).
func (p *Parser) isDeclHead() bool {
	if !p.isTypeStart() {
		return false
	}
	switch p.peekToken() {
	case tokens.Ident, tokens.Period, tokens.Or, tokens.Question, tokens.Ellipsis:
	default:
		return false
	}
	return p.scanAhead(func(next func() token.Token) bool {
		t := skipTypeExpr(next)
		switch t {
		case tokens.Question:
			t = next()
		case tokens.Ellipsis:
			if t = next(); t == tokens.Question {
				t = next()
			}
		}
		return t == tokens.Ident && declFollows(next())
	})
}

// parseTypeExpr parses a type expression: type names joined by '|'.
func (p *Parser) parseTypeExpr() *ast.TypeExpr {
	if p.trace {
		defer untracep(tracep(p, "TypeExpr"))
	}

	te := &ast.TypeExpr{}
	for {
		te.Names = append(te.Names, p.parseTypeName())
		if p.token != tokens.Or {
			return te
		}
		p.next()
	}
}

// parseTypeName parses one name of a type expression: `undefined`, or identifiers joined by '.'.
func (p *Parser) parseTypeName() ast.TypeName {
	start := p.pos
	if p.token == tokens.Undefined {
		p.next()
		return ast.TypeName{Name: "undefined", NamePos: start, NameEnd: start + pos.Pos(len("undefined"))}
	}
	if p.token != tokens.Ident {
		p.errorExpected(start, "type name")
		return ast.TypeName{Name: "_", NamePos: start, NameEnd: start}
	}
	if p.atEnumSpec() {
		// `int | enum { a }`, `func(enum { a } x)`: an enum is declared by a type statement of its own
		p.error(start, enumPlaceMsg)
		p.skipEnumSpec()
		return ast.TypeName{Name: "_", NamePos: start, NameEnd: p.pos}
	}
	var sb strings.Builder
	sb.WriteString(p.tokenLit)
	end := start + pos.Pos(len(p.tokenLit))
	p.next()
	for p.token == tokens.Period {
		p.next()
		if p.token != tokens.Ident {
			p.errorExpected(p.pos, "type name")
			break
		}
		sb.WriteString(".")
		sb.WriteString(p.tokenLit)
		end = p.pos + pos.Pos(len(p.tokenLit))
		p.next()
	}
	return ast.TypeName{Name: sb.String(), NamePos: start, NameEnd: end}
}

// ParseFuncHeader parses src as one function header and nothing else: `func`, the parameter list and the result
// declaration after it (`func(int n, string | rune fill = ' ') string`), with no body. The header is parsed by the
// rules a function literal's header is: cmd/kavun-gen reads every native declaration through it. A malformed header
// answers the parser's errors (an ErrorList; positions are 1-based columns of src).
func ParseFuncHeader(src string) (ft *expression.FunctionType, err error) {
	err = parseWhole(src, func(p *Parser) bool {
		if p.token != tokens.Func {
			p.errorExpected(p.pos, "'func'")
			return false
		}
		ft = p.parseFuncType()
		return true
	})
	if err != nil {
		return nil, err
	}
	return ft, nil
}

// ParseTypedName parses src as one typed name and nothing else: a type expression and the name after it
// (`float pi`, `string | rune sep`), as a declaration writes a typed variable — without `?`, `...` or a value.
// cmd/kavun-gen reads every module constant's declaration through it. A malformed one answers the parser's errors
// (an ErrorList; positions are 1-based columns of src).
func ParseTypedName(src string) (te *ast.TypeExpr, name *expression.Identifier, err error) {
	err = parseWhole(src, func(p *Parser) bool {
		te = p.parseTypeExpr()
		name = p.parseIdent()
		return true
	})
	if err != nil {
		return nil, nil, err
	}
	return te, name, nil
}

// ParseExpr parses src as one expression and nothing else (`-1.5`, `"ab"`). The compiler reads a literal it is about
// to advise back through it, so a hint never writes text that does not parse. A malformed expression answers the
// parser's errors (an ErrorList; positions are 1-based columns of src).
func ParseExpr(src string) (x ast.Expression, err error) {
	err = parseWhole(src, func(p *Parser) bool {
		x = p.parseExpr()
		return true
	})
	if err != nil {
		return nil, err
	}
	return x, nil
}

// The refusals of ParseBinding: each is the one error of its ErrorList.
const (
	bindingNotDeclMsg = "neither a name nor a typed declaration (int limit)"
	bindingSoftMsg    = "'?' marks a typed binding that may be unset: it needs a type"
	bindingRestMsg    = "a binding holds one value: it takes no '...'"
	bindingValueMsg   = "a binding declares no value: the host sets it"
)

// ParseBinding parses src as the declaration of a host binding (kavun.NewScript): a bare name (`limit`), answered
// with te nil, or a typed name as a declaration writes one — a type expression, '?' when the binding may be unset,
// and the name (`int limit`, `string | rune sep`, `int ?limit`). Which names are types is the caller's business
// (`any limit` parses as any typed name). Anything else answers an ErrorList of one error saying what the binding
// may not be — `?limit` with no type, a rest (`int ...xs`), a value (`int limit = 1`) — with a hint where one helps,
// or that src is neither a name nor a typed declaration (`my-var`).
func ParseBinding(src string) (te *ast.TypeExpr, name *expression.Identifier, soft bool, err error) {
	reported := false // a refusal of our own: kept as it is
	err = parseWhole(src, func(p *Parser) bool {
		if p.token == tokens.Question {
			at := p.pos
			p.next()
			h := ""
			if p.token == tokens.Ident {
				h = hint.Fit("write " + p.tokenLit + " for a binding of any value")
			}
			p.errorHint(at, bindingSoftMsg, h)
			reported = true
			return false
		}
		te = p.parseTypeExpr()
		if (p.token == tokens.EOF || p.token == tokens.Semicolon && p.tokenLit == "\n") && len(te.Names) == 1 {
			// a bare name — one identifier, which a type expression of one plain name is
			if n := te.Names[0]; n.Name != "undefined" && !strings.Contains(n.Name, ".") {
				name = &expression.Identifier{Name: n.Name, NamePos: n.NamePos}
				te = nil
				return true
			}
		}
		switch p.token {
		case tokens.Question:
			soft = true
			p.next()
		case tokens.Ellipsis:
			h := ""
			at := p.pos
			p.next()
			if p.token == tokens.Ident {
				h = hint.Fit("write array " + p.tokenLit)
			}
			p.errorHint(at, bindingRestMsg, h)
			reported = true
			return false
		}
		name = p.parseIdent()
		if p.token == tokens.Assign && p.errors.Len() == 0 {
			decl := te.String() + " " + name.Name
			if soft {
				decl = te.String() + " ?" + name.Name
			}
			p.errorHint(p.pos, bindingValueMsg, hint.Fit("write "+decl))
			reported = true
			return false
		}
		return true
	})
	if err != nil {
		if !reported {
			err = ErrorList{&Error{Msg: bindingNotDeclMsg}}
		}
		return nil, nil, false, err
	}
	return te, name, soft, nil
}

// parseWhole parses src with parse, which must consume all of it unless it answers false (it reported why), and
// answers the parser's errors.
func parseWhole(src string, parse func(p *Parser) bool) (err error) {
	file := ast.NewFileSet().AddFile("", -1, len(src))
	p := NewParser(file, []byte(src), nil)
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
		}
		p.errors.Sort()
		err = p.errors.Err()
	}()
	if p.errors.Len() > 0 {
		return nil // reported by the deferred function
	}
	if !parse(p) {
		return nil
	}
	if p.token == tokens.Semicolon && p.tokenLit == "\n" {
		p.next() // the semicolon the scanner inserts at the end of the input
	}
	p.expect(tokens.EOF)
	return nil
}

// isVarType reports whether te is the word `var`, written where a type goes.
func isVarType(te *ast.TypeExpr) bool {
	return te != nil && len(te.Names) == 1 && te.Names[0].Name == varWord
}

// aliasHead is the shape of a statement starting with the word `type` followed by a name (typeAliasHead).
type aliasHead int

const (
	noAlias       aliasHead = iota // no alias statement: `type` is an identifier
	aliasStmt                      // type n = …
	aliasNoAssign                  // type n int — the '=' missing, the statement ending after the type expression
	aliasDotted                    // type a.b = …
	aliasList                      // type a, b = …
)

// typeAliasHead answers the shape of the type alias statement starting at the current token: the word `type`, a
// name and '=' (aliasStmt), or a near miss of it, which no other statement is (`type n int`, `type fs.file = int`,
// `type n, m = int`). Only those shapes make `type` a keyword: `type := 1`, `type(x)`, `x.type`, `type, t := 1, 2`
// keep it an identifier, and `type Foo { }` / `type Person struct { … }` stay what they are.
func (p *Parser) typeAliasHead() aliasHead {
	if p.token != tokens.Ident || p.tokenLit != typeWord || p.peekToken() != tokens.Ident {
		return noAlias
	}
	kind := noAlias
	p.scanAhead(func(next func() token.Token) bool {
		next() // the name
		switch t := next(); t {
		case tokens.Assign:
			kind = aliasStmt
		case tokens.Ident, tokens.Undefined:
			switch skipTypeExpr(next) {
			case tokens.Semicolon, tokens.EOF, tokens.RBrace:
				kind = aliasNoAssign
			}
		case tokens.Period, tokens.Comma:
			sep := t
			for ; t == sep; t = next() {
				if next() != tokens.Ident {
					return false
				}
			}
			if t == tokens.Assign && sep == tokens.Period {
				kind = aliasDotted
			} else if t == tokens.Assign {
				kind = aliasList
			}
		}
		return false
	})
	return kind
}

// isTypeAliasHead reports whether a type alias statement, or a near miss of one, starts at the current token
// (typeAliasHead).
func (p *Parser) isTypeAliasHead() bool {
	return p.typeAliasHead() != noAlias
}

// parseTypeAliasStmt parses a type alias statement (isTypeAliasHead): `type name = <type expression>`. A '?' before
// a name of the expression and a missing '=' (`type n int`) are kept for the compiler, which refuses them with a
// hint only where the statement written right compiles; a dotted name and several names are refused here.
func (p *Parser) parseTypeAliasStmt() ast.Statement {
	if p.trace {
		defer untracep(tracep(p, "TypeAliasStmt"))
	}

	kind := p.typeAliasHead()
	p.leadHint = "" // `type` leads a statement of this language here: no other language's word hint (parseStmt restores it)
	at := p.pos
	p.next() // type
	switch kind {
	case aliasDotted, aliasList:
		msg := aliasDottedMsg
		if kind == aliasList {
			msg = aliasListMsg
		}
		p.error(p.pos, msg)
		p.advance(stmtStart)
		return &statement.Invalid{From: at, To: p.pos}
	}
	name := p.parseIdent()
	s := &statement.TypeAlias{TypePos: at, Name: name.Name, NamePos: name.NamePos}
	if p.token == tokens.Assign {
		s.Assign = p.pos
		p.next()
		if p.atEnumDecl() {
			s.Enum = p.parseEnumSpec()
			s.Type = &ast.TypeExpr{Names: []ast.TypeName{{Name: s.Name, NamePos: s.NamePos, NameEnd: s.NamePos + pos.Pos(len(s.Name))}}}
			if p.token == tokens.Or {
				p.error(p.pos, enumPlaceMsg) // `type t = enum { a } | int`
				p.advance(stmtStart)
				return &statement.Invalid{From: at, To: p.pos}
			}
			p.expectSemi()
			return s
		}
	}
	s.Type = &ast.TypeExpr{}
	for {
		if p.token == tokens.Question {
			if !s.SoftPos.IsValid() {
				s.SoftPos = p.pos
			}
			if p.next(); !p.isTypeStart() {
				p.error(s.SoftPos, aliasSoftMsg)
			}
		}
		s.Type.Names = append(s.Type.Names, p.parseTypeName())
		if p.token != tokens.Or {
			break
		}
		p.next()
	}
	p.expectSemi()
	return s
}

// atEnumSpec reports whether an enum's right side, `enum {`, starts at the current token.
func (p *Parser) atEnumSpec() bool {
	return p.token == tokens.Ident && p.tokenLit == enumWord && p.peekToken() == tokens.LBrace
}

// atEnumDecl reports whether the right side of a type statement declares an enum: `enum {`, or `enum` followed by
// the value type (`enum int {`; a '?' there is refused by parseEnumSpec).
func (p *Parser) atEnumDecl() bool {
	if p.token != tokens.Ident || p.tokenLit != enumWord {
		return false
	}
	switch p.peekToken() {
	case tokens.LBrace, tokens.Ident, tokens.Undefined, tokens.Question:
		return true
	}
	return false
}

// parseEnumSpec parses the right side of an enum declaration (atEnumDecl): `enum`, the value type if one is written,
// `{`, the elements, separated by commas — a trailing comma and line breaks allowed — `}`. An element is
// `identifier [as "name"] [= value]`: `as` is a word only here, the name a string literal, the value an expression
// the compiler holds to a constant. The compiler checks the elements (checkEnum).
func (p *Parser) parseEnumSpec() *statement.EnumSpec {
	if p.trace {
		defer untracep(tracep(p, "EnumSpec"))
	}
	spec := &statement.EnumSpec{EnumPos: p.pos}
	p.next() // enum
	if p.token == tokens.Question {
		p.error(p.pos, enumSoftTypeMsg)
		p.next()
	}
	if p.token != tokens.LBrace {
		spec.ValueType = p.parseTypeExpr()
	}
	spec.LBrace = p.expect(tokens.LBrace)
	p.exprLevel++
	for p.token != tokens.RBrace && p.token != tokens.EOF {
		if p.token != tokens.Ident {
			p.errorExpected(p.pos, "an element name")
			break
		}
		el := &statement.EnumElement{Ident: ast.TypeName{Name: p.tokenLit, NamePos: p.pos, NameEnd: p.pos + pos.Pos(len(p.tokenLit))}}
		p.next()
		if p.token == tokens.Ident && p.tokenLit == asWord {
			el.As = p.pos
			p.next()
			if p.token != tokens.String && p.token != tokens.RawString {
				p.error(p.pos, enumNameLitMsg)
				break
			}
			el.Name, _ = p.parseOperand().(*scalar.String)
		}
		if p.token == tokens.Assign {
			el.Assign = p.pos
			p.next()
			el.Value = p.parseExpr()
		}
		spec.Elements = append(spec.Elements, el)
		if p.token == tokens.Comma {
			p.next()
			continue
		}
		if p.token == tokens.Semicolon && p.tokenLit == "\n" {
			p.next()
		}
		break
	}
	p.exprLevel--
	spec.RBrace = p.expect(tokens.RBrace)
	return spec
}

// skipEnumSpec skips an enum's right side written where it is refused (atEnumSpec): `enum`, then the braces and
// what they hold.
func (p *Parser) skipEnumSpec() {
	p.next() // enum
	depth := 0
	for p.token != tokens.EOF {
		switch p.token {
		case tokens.LBrace:
			depth++
		case tokens.RBrace:
			depth--
		}
		p.next()
		if depth == 0 {
			return
		}
	}
}

// parseDeclTarget parses a declared target of a target list (isDeclHead): `T name`, `T ?name`, `T ...name`.
func (p *Parser) parseDeclTarget() ast.Expression {
	from := p.pos
	t := &expression.UnpackTarget{From: from, Type: p.parseTypeExpr()}
	switch p.token {
	case tokens.Question:
		t.Soft = true
		p.next()
	case tokens.Ellipsis:
		t.Ellipsis = p.pos
		p.next()
		t.Soft = p.parseTargetSoftMark()
	}
	t.Name = p.parseIdent()
	return t
}

// declaredTarget answers x as a declared target of a target list.
func declaredTarget(x ast.Expression) (*expression.UnpackTarget, bool) {
	t, ok := x.(*expression.UnpackTarget)
	return t, ok && t.Type != nil
}

// isDeclList reports whether a target list declares: one of its targets carries a type.
func isDeclList(list []ast.Expression) bool {
	for _, x := range list {
		if _, ok := declaredTarget(x); ok {
			return true
		}
	}
	return false
}

// isBlankTarget reports whether x is `_` or `..._`: a target that names nothing, so it takes no type.
func isBlankTarget(x ast.Expression) bool {
	switch t := x.(type) {
	case *expression.Identifier:
		return t.Name == "_"
	case *expression.UnpackTarget:
		return t.Type == nil && !t.Soft && t.Name.Name == "_"
	}
	return false
}

// declTargetsText renders a declaring target list for a hint: every named target declared, an undeclared one as
// `any` (`int q, any r`).
func declTargetsText(list []ast.Expression) string {
	parts := make([]string, len(list))
	for i, x := range list {
		switch {
		case isBlankTarget(x):
			parts[i] = x.String()
		default:
			if _, ok := declaredTarget(x); ok {
				parts[i] = x.String()
			} else {
				parts[i] = "any " + x.String()
			}
		}
	}
	return strings.Join(parts, ", ")
}

// parseDeclStmt finishes a simple statement whose target list declares (isDeclList), the list x read: `T name =
// e`, a list `int q, any r = v`, a bare declaration `any x` / `int ?x` (one target), or — forIn — the names of a
// for-in.
func (p *Parser) parseDeclStmt(x []ast.Expression, forIn bool) ast.Statement {
	if forIn && p.token == tokens.In {
		return p.parseForInTargets(x)
	}

	// `var x`: refused, the hint written from the statement
	varPos := pos.NoPos
	for _, e := range x {
		if t, ok := declaredTarget(e); ok && isVarType(t.Type) {
			varPos = t.From
			break
		}
	}

	// `int _`: '_' ignores a value
	for _, e := range x {
		if t, ok := declaredTarget(e); ok && t.Name.Name == "_" && !varPos.IsValid() {
			p.error(t.From, blankTypeMsg)
		}
	}

	// a hint writes the declaration with the types written — unless one is a word of another language's statement
	// (`begin x := 1`): what was meant is no declaration, and the statement's word hint is given instead (leadHint)
	// — and a ':=' after a declared rest (`n...a := v`) gets none: `n ...a` may well be no declaration at all
	foreign, rest := false, false
	for _, e := range x {
		if t, ok := declaredTarget(e); ok {
			if class, _ := hint.Word(t.Type.Names[0].Name); class == hint.WordAtStatement || class == hint.WordAtFunction {
				foreign = true
			}
			if t.IsRest() {
				rest = true
			}
		}
	}
	declHint := func(h string) string {
		if foreign {
			return ""
		}
		return hint.Fit(h)
	}
	if p.token == tokens.Define && !varPos.IsValid() {
		// `int x := 1`: a type declares with '='
		h := declHint("write " + declTargetsText(x) + " = …")
		if rest {
			h = ""
		}
		p.errorHint(p.pos, declDefineMsg, h)
	} else if !varPos.IsValid() {
		for _, e := range x {
			if _, ok := declaredTarget(e); ok || isBlankTarget(e) {
				continue
			}
			p.errorHint(e.Pos(), declMixMsg, declHint("declare every name: "+declTargetsText(x)+" = …"))
			break
		}
	}

	switch p.token {
	case tokens.Assign, tokens.Define:
		at, tok := p.pos, p.token
		p.next()
		y := p.parseExprList()
		if varPos.IsValid() {
			p.refuseVar(varPos, x, y)
		}
		return &statement.Assign{LHS: x, RHS: y, Token: tok, TokenPos: at}
	}
	if varPos.IsValid() {
		p.refuseVar(varPos, x, nil)
	}
	if !declFollows(p.token) || p.token == tokens.Comma || p.token == tokens.In {
		p.errorExpected(p.pos, "'='")
		return &statement.Assign{LHS: x, Token: tokens.Assign}
	}
	// a bare declaration, of one name or a list (`any a, any ?b`): each name declared; a rest takes a value
	for _, e := range x {
		if t, ok := e.(*expression.UnpackTarget); ok && t.IsRest() {
			p.errorExpected(p.pos, "'='") // `any ...r`
			return &statement.Assign{LHS: x, Token: tokens.Assign}
		}
	}
	switch p.token {
	case tokens.Semicolon, tokens.RBrace, tokens.EOF:
	default:
		p.errorExpected(p.pos, "'='") // `int x += 1`: a declaration takes '='
	}
	return &statement.Assign{LHS: x, Token: tokens.Assign} // a bare declaration
}

// refuseVar reports `var` written as a declarer, at `at`. The hint writes the statement with ':=' (`var x = 1` →
// `x := 1`) when one name takes a value, otherwise with `any` (`var x` → `any x`).
func (p *Parser) refuseVar(at pos.Pos, lhs, rhs []ast.Expression) {
	h := ""
	if len(lhs) == 1 && len(rhs) == 1 {
		if t, ok := declaredTarget(lhs[0]); ok && !t.Soft && !t.IsRest() {
			h = p.renderHint([]span{exprSpan(rhs[0])}, func(term func(int) string) string {
				return "write " + t.Name.Name + " := " + term(0)
			})
		}
	}
	if h == "" {
		// the targets without `var`: a ':=' list when nothing else declares (`var x, y = v` → `x, y := …`), else
		// every named target declared, `var` and an undeclared name as `any` (`var x, int y = v` → `any x, int y = …`)
		untyped, typed := make([]string, len(lhs)), make([]string, len(lhs))
		declares := false
		for i, e := range lhs {
			t, ok := declaredTarget(e)
			switch {
			case ok && isVarType(t.Type):
				c := *t
				c.Type = nil
				untyped[i] = c.String()
				c.Type = &ast.TypeExpr{Names: []ast.TypeName{{Name: "any"}}}
				typed[i] = c.String()
			case ok:
				declares = true
				typed[i] = e.String()
			case isBlankTarget(e):
				untyped[i], typed[i] = e.String(), e.String()
			default:
				untyped[i], typed[i] = e.String(), "any "+e.String()
			}
		}
		single := len(lhs) == 1
		switch {
		case len(rhs) == 0:
			h = hint.Fit("write " + strings.Join(typed, ", ")) // `var x` → `any x`, `var x, var y` → `any x, any y`
		case !declares && !(single && strings.HasPrefix(untyped[0], "?")):
			h = hint.Fit("write " + strings.Join(untyped, ", ") + " := …")
		default:
			h = hint.Fit("write " + strings.Join(typed, ", ") + " = …")
		}
	}
	p.errorHint(at, varMsg, h)
}

// refuseVarType reports `var` written as the type of a parameter, a result or a lambda parameter: the declarer of
// any value is `any`. name is the declared name, "" for an unnamed result.
func (p *Parser) refuseVarType(te *ast.TypeExpr, name string) {
	h := "write any"
	if name != "" {
		h += " " + name
	}
	p.errorHint(te.Pos(), varMsg, hint.Fit(h))
}

// parseForInTargets builds a for-in statement from its names x (each a name, `?name`, or a declared name, `?`
// allowed on it), the current token its `in`.
func (p *Parser) parseForInTargets(x []ast.Expression) ast.Statement {
	p.next() // in
	y := p.parseExpr()

	// `for var k, v in d`: refused once, the hint writing the names without `var`
	parts := make([]string, len(x))
	varPos := pos.NoPos
	for i, e := range x {
		if t, ok := declaredTarget(e); ok && isVarType(t.Type) {
			parts[i] = t.Name.Name
			if !varPos.IsValid() {
				varPos = t.From
			}
		} else {
			parts[i] = e.String()
		}
	}
	if varPos.IsValid() {
		p.errorHint(varPos, varMsg, hint.Fit("write for "+strings.Join(parts, ", ")+" in …"))
	}

	name := func(e ast.Expression) (*expression.Identifier, *statement.ForInDecl) {
		switch t := e.(type) {
		case *expression.Identifier:
			return t, nil
		case *expression.UnpackTarget:
			if t.Type != nil && !t.IsRest() {
				if isVarType(t.Type) {
					// reported above
				} else if t.Name.Name == "_" {
					p.error(t.From, blankTypeMsg)
				}
				return t.Name, &statement.ForInDecl{Type: t.Type, Soft: t.Soft}
			}
			if t.Type == nil && t.Soft && !t.IsRest() {
				return t.Name, &statement.ForInDecl{Soft: true} // `?v`: an undeclared name, '?' changes nothing
			}
		}
		p.errorExpected(e.Pos(), "identifier")
		return &expression.Identifier{Name: "_", NamePos: e.Pos()}, nil
	}

	s := &statement.ForIn{Iterable: y}
	switch len(x) {
	case 1:
		s.Solo = true
		s.Key = &expression.Identifier{Name: "_", NamePos: x[0].Pos()}
		s.Value, s.ValueDecl = name(x[0])
	case 2:
		s.Key, s.KeyDecl = name(x[0])
		s.Value, s.ValueDecl = name(x[1])
	default:
		p.errorExpected(x[0].Pos(), "1 or 2 names")
		s.Key = &expression.Identifier{Name: "_", NamePos: x[0].Pos()}
	}
	return s
}

// isParamTypeStart reports whether the current token begins the type of a parameter: a type-name start followed
// by a name, '?', '...', or the '.' or '|' of a type expression. A name alone is the parameter's name.
func (p *Parser) isParamTypeStart() bool {
	if p.token == tokens.Undefined {
		return true
	}
	if p.token != tokens.Ident {
		return false
	}
	switch p.peekToken() {
	case tokens.Ident, tokens.Question, tokens.Ellipsis, tokens.Period, tokens.Or:
		return true
	}
	return p.atEnumSpec() // `func(enum { a } x)`: parseTypeName refuses it
}

// parseParam parses one parameter of a parameter list — `[T] [...][?]name [= default]` — answering its name, its
// declaration (whether one was written), and whether it is the rest.
func (p *Parser) parseParam() (*expression.Identifier, expression.Param, bool, bool) {
	var d expression.Param
	declared, rest := false, false
	if p.isParamTypeStart() {
		d.Type = p.parseTypeExpr()
		declared = true
	}
	if p.token == tokens.Ellipsis {
		rest = true
		p.next()
	}
	if p.token == tokens.Question {
		if rest {
			p.error(p.pos, restSoftParamMsg)
		}
		d.Soft, d.SoftPos = true, p.pos
		declared = true
		p.next()
	}
	id := p.parseIdent()
	if isVarType(d.Type) {
		p.refuseVarType(d.Type, id.Name)
	}
	if p.token == tokens.Assign {
		at := p.pos
		p.next()
		if rest {
			p.error(at, restDefaultMsg)
		}
		d.Default = p.parseExpr()
		d.DefaultText = p.defaultText(d.Default)
		declared = true
	}
	return id, d, declared, rest
}

// defaultText answers a parameter's default as a callable's template quotes it: its tokens as written, read from
// the source before anything rewrites the tree — a comment dropped, and whatever stands between two tokens (spaces,
// a line break, a comment) one space, so the text is one line however the default was written. A default whose
// source cannot be read is its rendering.
func (p *Parser) defaultText(e ast.Expression) string {
	text, ok := p.sourceText(exprSpan(e))
	if !ok {
		return e.String()
	}
	src := []byte(text)
	file := ast.NewFileSet().AddFile("", -1, len(src))
	sc := NewScanner(file, src, nil, ScanComments|DoNotInsertSemis)
	var b strings.Builder
	end, gap := 0, false
	for {
		tok, _, at := sc.Scan()
		if tok == tokens.EOF || tok == tokens.Illegal {
			break
		}
		if tok == tokens.Comment {
			gap = true
			continue
		}
		start := int(at) - file.Base
		if b.Len() > 0 && (gap || start > end) {
			b.WriteByte(' ')
		}
		b.Write(src[start:sc.offset])
		end, gap = sc.offset, false
	}
	return b.String()
}

// checkParamOrder reports a required parameter written after an optional one ('?name' or a default value).
func (p *Parser) checkParamOrder(params *expression.Identifiers) {
	optional := false
	for i, id := range params.List {
		if params.VarArgs && i == len(params.List)-1 {
			return
		}
		d := params.Param(i)
		if d.Soft || d.Default != nil {
			optional = true
		} else if optional {
			p.error(id.Pos(), optionalOrderMsg)
			return
		}
	}
}

// parseResults parses the result declaration after a function's parameter list: one result or a list of them,
// each `T`, `T name`, `T ?name`, `T name = value` (the value ends at the body's '{').
func (p *Parser) parseResults() []*expression.Result {
	if p.trace {
		defer untracep(tracep(p, "Results"))
	}

	var results []*expression.Result
	for {
		r := &expression.Result{Type: p.parseTypeExpr()}
		switch p.token {
		case tokens.Question:
			r.Soft, r.SoftPos = true, p.pos
			p.next()
			r.Name = p.parseIdent()
		case tokens.Ident:
			r.Name = p.parseIdent()
		}
		if isVarType(r.Type) {
			name := ""
			if r.Name != nil {
				name = r.Name.Name
			}
			p.refuseVarType(r.Type, name)
		}
		if r.Name != nil && p.token == tokens.Assign {
			p.next()
			r.Value = p.parseExpr()
			r.ValueText = p.defaultText(r.Value)
		}
		results = append(results, r)
		if p.token != tokens.Comma {
			break
		}
		p.next()
	}
	named := results[0].Name != nil
	for _, r := range results[1:] {
		if (r.Name != nil) != named {
			p.error(r.Pos(), resultNamesMsg)
			break
		}
	}
	return results
}

// isTypedLambdaHead reports whether an unparenthesized lambda with a declared parameter starts at the current
// token: `T x =>`, `T ?x =>` (a type expression of several names included, refused by parseLambda), or `?x =>`.
func (p *Parser) isTypedLambdaHead() bool {
	switch p.token {
	case tokens.Question:
		return p.scanAhead(func(next func() token.Token) bool {
			return next() == tokens.Ident && next() == tokens.Arrow
		})
	case tokens.Ident:
		switch p.peekToken() {
		case tokens.Ident, tokens.Question, tokens.Period, tokens.Or:
		default:
			return false
		}
		return p.scanAhead(func(next func() token.Token) bool {
			t := skipTypeExpr(next)
			if t == tokens.Question {
				t = next()
			}
			return t == tokens.Ident && next() == tokens.Arrow
		})
	}
	return false
}

// isParenLambdaHead reports whether the parenthesized group at the current '(' is a lambda's parameter list:
// names, type expressions, '?', '...', defaults (skipped up to the next ',' or ')' outside brackets), then ')'
// and '=>' — or ')', a type expression and '=>' (`(int a) int => …`), a result declaration parseLambda refuses.
func (p *Parser) isParenLambdaHead() bool {
	return p.scanAhead(func(next func() token.Token) bool {
		if !skipParenParams(next) {
			return false
		}
		switch next() {
		case tokens.Arrow:
			return true
		case tokens.Ident, tokens.Undefined:
			return skipTypeExpr(next) == tokens.Arrow
		}
		return false
	})
}

// skipParenParams reads the rest of a parenthesized group whose '(' is behind it, up to and including its ')',
// answering whether every token of it may be part of a lambda's parameter list: names, type expressions, '?',
// '...', defaults (skipped up to the next ',' or ')' outside brackets).
func skipParenParams(next func() token.Token) bool {
	const maxLookahead = 4096 // tokens of the group
	for n := 0; n < maxLookahead; n++ {
		switch next() {
		case tokens.RParen:
			return true
		case tokens.Ident, tokens.Undefined, tokens.Comma, tokens.Period, tokens.Or, tokens.Question,
			tokens.Ellipsis:
		case tokens.Assign:
			// a default value: skip it
			depth := 0
			for ; n < maxLookahead; n++ {
				t := next()
				switch t {
				case tokens.LParen, tokens.LBrack, tokens.LBrace:
					depth++
					continue
				case tokens.RParen, tokens.RBrack, tokens.RBrace:
					if depth > 0 {
						depth--
						continue
					}
				case tokens.EOF:
					return false
				}
				if depth == 0 && t == tokens.Comma {
					break
				}
				if depth == 0 && t == tokens.RParen {
					return true
				}
			}
		default:
			return false
		}
	}
	return false
}

// parseLambdaParam parses the unparenthesized declared parameter of a lambda (isTypedLambdaHead): `T x`, `T ?x`,
// `?x`. Several types are refused: they take the parentheses.
func (p *Parser) parseLambdaParam() *expression.Identifiers {
	from := p.pos
	var d expression.Param
	if p.token != tokens.Question {
		d.Type = p.parseTypeExpr()
	}
	if p.token == tokens.Question {
		d.Soft, d.SoftPos = true, p.pos
		p.next()
	}
	id := p.parseIdent()
	switch {
	case d.Type != nil && len(d.Type.Names) > 1:
		h := p.renderHint([]span{{from, id.End()}}, func(term func(int) string) string {
			return "write (" + term(0) + ") => …"
		})
		p.errorHint(d.Type.Names[1].NamePos, lambdaUnionMsg, h)
	case isVarType(d.Type):
		p.refuseVarType(d.Type, id.Name)
	}
	return &expression.Identifiers{
		LParen: from,
		List:   []*expression.Identifier{id},
		Params: []expression.Param{d},
		RParen: p.pos,
	}
}
