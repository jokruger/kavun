package compiler

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/vm"
)

// Type aliases. `type number = int | float | decimal` names a type expression: in every type position after the
// statement, to the end of the block holding it, the alias stands for its types — a typed variable, parameter, result,
// for-in name, typed rest, another alias. It is compile-time only: resolveAliases expands each alias in the type
// expressions where it is written (ast.TypeExpr keeps the written names for the templates and hints), so everything
// after it — the checks of lowerDeclarations, the type sets, the bytecode — sees only the types. An alias is
// visible from the end of its statement (no hoisting: a use before it, or in its own expression, is no use of it) to
// the end of its block, in the functions written there too, and an inner alias of its name shadows it there.
//
// The statement stays in the tree for the compiler's scope rules (compileTypeAlias): an alias is a symbol of no slot
// (ScopeAlias), so an alias and a variable — or two aliases — of one name in one block are a redeclaration, an inner
// block may shadow either, and a use of the alias as a value is refused (aliasValueError). A variable never hides an
// alias from type position: type position looks up aliases and types only, as a variable named `int` leaves `int x`
// alone.

// The refusals of a type alias.
const (
	aliasTypeNameMsg  = "'%s' is a type name: a type alias takes a name of its own"
	aliasVarMsg       = "'var' is reserved: a type alias takes a name of its own"
	aliasBlankMsg     = "'_' names nothing: a type alias takes a name of its own"
	typeModuleNameMsg = "'%s' is a module's name: %s takes a name of its own"
	aliasSelfMsg      = "type alias '%s' names itself: an alias stands for types declared before it"
	aliasValueMsg     = "'%s' is a type alias: it names a type where a declaration writes one (%s x = …) and is no value"
	aliasAssignMsg    = "a type alias is written type name = types: the '=' is missing"
	aliasSoftMsg      = "'?' marks a declared name that may have no value: it is no part of a type" // the parser's too
	repeatedTypeMsg   = "type '%s' is written twice: a type expression lists each type once"
)

// aliasDecl is a type alias statement, the end of the block holding it — the alias is visible from the end of the
// statement up to there — and the base of the source file it is written in.
type aliasDecl struct {
	s        *statement.TypeAlias
	scopeEnd core.Pos
	base     int
}

// aliasScope is the type aliases of a tree being lowered (resolveAliases), sorted by position, and what places a
// position: the expression of an f-string's `{…}` is parsed as a source file of its own (`<fstring>`), so lift maps
// such a file's base to the position of the f-string holding it, in the enclosing file. An alias is visible in an
// f-string where it is visible at the f-string.
type aliasScope struct {
	decls []aliasDecl
	fset  *ast.SourceFileSet
	lift  map[int]core.Pos

	// the module names a dotted type name may be written through (`geo.shape`, module.go): their declarations, the
	// other declarations of the same names that may shadow them (a parameter, an inner `:=`, a loop variable, a
	// named result), the resolver and its first refusal
	mods       []moduleTypeDecl
	shadows    []moduleTypeDecl
	moduleType func(sc *aliasScope, n ast.TypeName) ([]ast.TypeName, bool, error)
	err        error

	// the names a source module's top level exports: an exported enum is named by the module (`geometry.status`)
	exported map[string]bool
}

// fileBase answers the base of the source file holding p, -1 when the file set holds none.
func (sc *aliasScope) fileBase(p core.Pos) int {
	if f := sc.fset.File(p); f != nil {
		return f.Base
	}
	return -1
}

// project answers p placed in the source file of base: p itself when it is in that file, else the position of the
// f-string holding p's file, and so on outwards; false when p is in no f-string of that file.
func (sc *aliasScope) project(p core.Pos, base int) (core.Pos, bool) {
	for range 64 { // f-strings nest no deeper
		b := sc.fileBase(p)
		if b == base {
			return p, true
		}
		at, ok := sc.lift[b]
		if !ok {
			return 0, false
		}
		p = at
	}
	return 0, false
}

// visible answers whether decls[i] is visible at `at`.
func (sc *aliasScope) visible(i int, at core.Pos) bool {
	d := &sc.decls[i]
	q, ok := sc.project(at, d.base)
	return ok && d.s.End() <= q && q < d.scopeEnd
}

// alias answers the alias named name visible at `at` among the first limit decls: the innermost, which is the last
// one declared before `at` whose block holds `at`; nil for none.
func (sc *aliasScope) alias(name string, at core.Pos, limit int) *aliasDecl {
	for i := limit - 1; i >= 0; i-- {
		if sc.decls[i].s.Name == name && sc.visible(i, at) {
			return &sc.decls[i]
		}
	}
	return nil
}

// names answers the names of the aliases visible at `at`: the candidates of an unknown type name's did-you-mean.
func (sc *aliasScope) names(at core.Pos) []string {
	if sc == nil {
		return nil
	}
	var names []string
	for i := range sc.decls {
		if sc.visible(i, at) && !slices.Contains(names, sc.decls[i].s.Name) {
			names = append(names, sc.decls[i].s.Name)
		}
	}
	return names
}

// expand replaces each name of te that is an alias visible where it is written (among the first limit decls) by
// the alias's types, each at the position of the alias's name, and keeps the names as written
// (ast.TypeExpr.Written). A type expression expanded before is left alone. A dotted name is never an alias: written
// through a module variable (`geo.shape`), it stands for the type the source module exports (moduleType); a
// refusal of one is kept in sc.err.
func (sc *aliasScope) expand(te *ast.TypeExpr, limit int) {
	if te == nil || te.Written != nil {
		return
	}
	var out []ast.TypeName
	expanded := false
	for _, n := range te.Names {
		if sc.moduleType != nil && strings.Contains(n.Name, ".") {
			names, handled, err := sc.moduleType(sc, n)
			if err != nil && sc.err == nil {
				sc.err = err
			}
			if handled && err == nil {
				out = append(out, names...)
				expanded = true
				continue
			}
		}
		d := sc.alias(n.Name, n.NamePos, limit)
		if d == nil {
			out = append(out, n)
			continue
		}
		if d.s.Enum != nil {
			// an enum's name is its type: the declaration's position is its identity
			out = append(out, ast.TypeName{Name: d.s.Name, NamePos: n.NamePos, NameEnd: n.NameEnd, Enum: d.s.TypePos})
		} else {
			for _, m := range d.s.Type.Names {
				out = append(out, ast.TypeName{Name: m.Name, NamePos: n.NamePos, NameEnd: n.NameEnd, Enum: m.Enum})
			}
		}
		expanded = true
	}
	if expanded {
		te.Written, te.Names = te.Names, out
	}
}

// resolveAliases checks every type alias statement of node and expands the aliases in every type expression of node
// (see the comment above); c.aliases keeps them for the hints of the checks after it. It runs first in
// lowerDeclarations; a second run finds every expression expanded already. It answers the first refusal of an alias,
// in source order (checkAlias).
func (c *Compiler) resolveAliases(node ast.Node) error {
	sc := &aliasScope{fset: c.file.Set(), lift: make(map[int]core.Pos), moduleType: c.moduleType}
	c.aliases = nil
	collect := func(stmts []ast.Statement, end core.Pos) {
		for _, s := range stmts {
			if a, ok := s.(*statement.TypeAlias); ok {
				sc.decls = append(sc.decls, aliasDecl{a, end, sc.fileBase(a.TypePos)})
			}
		}
		collectModuleDecls(sc, stmts, end)
	}
	if f, ok := node.(*ast.File); ok {
		collect(f.Stmts, core.Pos(math.MaxInt))
		if c.moduleName != "" {
			for _, s := range f.Stmts {
				if e, ok := s.(*statement.Export); ok {
					for _, id := range e.Names {
						if sc.exported == nil {
							sc.exported = make(map[string]bool)
						}
						sc.exported[id.String()] = true
					}
				}
			}
		}
	}
	walkFile(node, func(s ast.Statement) (ast.Statement, bool) {
		if b, ok := s.(*statement.Block); ok {
			collect(b.Stmts, b.RBrace)
		}
		collectHeaderShadows(sc, s)
		return s, false
	}, func(e ast.Expression) (ast.Expression, bool) {
		if fn, ok := e.(*expression.Function); ok {
			collectFuncShadows(sc, fn)
		}
		if fs, ok := e.(*expression.FString); ok {
			own := sc.fileBase(fs.ValuePos)
			for _, part := range fs.Parts {
				for _, x := range append([]ast.Expression{part.Expr}, part.SpecExprs...) {
					if x != nil {
						if b := sc.fileBase(x.Pos()); b != own && b != -1 {
							sc.lift[b] = fs.ValuePos
						}
					}
				}
			}
		}
		return e, false
	})
	if len(sc.decls) == 0 && len(sc.mods) == 0 {
		return nil
	}
	slices.SortFunc(sc.decls, func(a, b aliasDecl) int { return int(a.s.TypePos - b.s.TypePos) })
	c.aliases = sc

	// each alias in source order, against the ones before it: an alias's types are expanded before any later use
	for i := range sc.decls {
		check := c.checkAlias
		if sc.decls[i].s.Enum != nil {
			check = c.checkEnum
		}
		if err := check(sc, i); err != nil {
			return err
		}
		if sc.err != nil {
			return sc.err
		}
	}

	expandFunc := func(ft *expression.FunctionType) {
		if ft.Params != nil {
			for i := range ft.Params.Params {
				sc.expand(ft.Params.Params[i].Type, len(sc.decls))
			}
		}
		for _, r := range ft.Results {
			sc.expand(r.Type, len(sc.decls))
		}
	}
	walkFile(node, func(s ast.Statement) (ast.Statement, bool) {
		if n, ok := s.(*statement.ForIn); ok {
			for _, d := range []*statement.ForInDecl{n.KeyDecl, n.ValueDecl} {
				if d != nil {
					sc.expand(d.Type, len(sc.decls))
				}
			}
		}
		return s, false
	}, func(e ast.Expression) (ast.Expression, bool) {
		switch n := e.(type) {
		case *expression.UnpackTarget:
			sc.expand(n.Type, len(sc.decls))
		case *expression.TypeOperand:
			sc.expand(n.Type, len(sc.decls)) // x is number
		case *expression.Function:
			expandFunc(n.Type)
		}
		return e, false
	})
	return sc.err
}

// checkAlias checks the alias statement decls[i] and expands the aliases before it in its expression. It refuses a
// type's name or a reserved word taken (`type int = float`, `type _ = int`), the alias named in its own expression
// (`type t = array | t`), what a type expression may never say there (typeExprRefusal: an unknown name — an alias
// declared later included —, a type written twice, `any` with another type, `undefined`), a '?' before a name
// (`type opt = ?int`) and a missing '=' (`type n int`). The last two are hinted with the statement written right
// only when it would be accepted: `type n = int` — and for '?', with each type once, `type opt = int` and the '?'
// on a declared name.
func (c *Compiler) checkAlias(sc *aliasScope, i int) error {
	s := sc.decls[i].s
	refusal := func(te *ast.TypeExpr) error {
		if err := c.typeNameTaken(s); err != nil {
			return err
		}
		for _, n := range te.WrittenNames() {
			if n.Name == s.Name {
				return c.errorf(errs.KindInvalidTypeExpression, typeNameNode{n}, aliasSelfMsg, s.Name)
			}
		}
		sc.expand(te, i)
		return c.checkTypeExpr(te, slotAlias, s.Name)
	}

	if s.SoftPos.IsValid() {
		// the hint: the names written, each once, if the alias they make is accepted
		var once []ast.TypeName
		for _, n := range s.Type.WrittenNames() {
			if !slices.ContainsFunc(once, func(m ast.TypeName) bool { return m.Name == n.Name }) {
				once = append(once, n)
			}
		}
		te := &ast.TypeExpr{Names: once}
		h := ""
		if refusal(te) == nil {
			h = hint.Fit("write type " + s.Name + " = " + te.String() + " and declare " + s.Name + " ?x")
		}
		return c.errorHint(errs.KindInvalidTypeExpression, typeNameNode{ast.TypeName{Name: "?", NamePos: s.SoftPos, NameEnd: s.SoftPos + 1}}, h, "%s", aliasSoftMsg)
	}
	err := refusal(s.Type)
	if !s.Assign.IsValid() {
		h := ""
		if err == nil {
			h = hint.Fit("write type " + s.Name + " = " + s.Type.String())
		}
		return c.errorHint(errs.KindInvalidTypeExpression, s.Type, h, "%s", aliasAssignMsg)
	}
	return err
}

// typeNameTaken refuses the name of a type statement s — an alias or an enum — that a type, a reserved word, `_` or
// a module (builtin or an embedder's) holds: `type int = float`, `type any = enum { a }`, `type _ = int`,
// `type calendar = enum { month }`.
func (c *Compiler) typeNameTaken(s *statement.TypeAlias) error {
	name := typeNameNode{ast.TypeName{Name: s.Name, NamePos: s.NamePos, NameEnd: s.NamePos + core.Pos(len(s.Name))}}
	msgs := [...]string{aliasTypeNameMsg, aliasVarMsg, aliasBlankMsg}
	if s.Enum != nil {
		msgs = [...]string{enumTypeNameMsg, enumVarMsg, enumBlankMsg}
	}
	switch _, isType := core.LookupTypeName(s.Name); {
	case isType || s.Name == "any":
		return c.errorf(errs.KindInvalidName, name, msgs[0], s.Name)
	case s.Name == "var":
		return c.errorf(errs.KindInvalidName, name, "%s", msgs[1]) // the word the parser refuses where a type is written
	case s.Name == "_":
		return c.errorf(errs.KindInvalidName, name, "%s", msgs[2])
	}
	if _, ok := core.LookupModule(s.Name); ok {
		// a module's name: `type calendar = …` would make calendar.month read as the statement's in one position and
		// as the module's enum in another — the name is refused, as a registered enum refuses a module's name
		kind := "a type alias"
		if s.Enum != nil {
			kind = "an enum"
		}
		return c.errorf(errs.KindInvalidName, name, typeModuleNameMsg, s.Name, kind)
	}
	return nil
}

// compileTypeAlias defines the alias of a type alias statement in the current scope (its types were expanded by
// resolveAliases): a symbol of no slot, so it compiles to nothing. A name a variable or another alias holds in the
// same block — or in the header the block belongs to, as for ':=' (resolveAssignSymbol) — is a redeclaration; one of
// an outer scope, or a builtin function's, is shadowed.
func (c *Compiler) compileTypeAlias(node *statement.TypeAlias) error {
	if sym, depth, ok := c.symbolTable.Lookup(node.Name); ok && sym.Scope != ScopeBuiltin && depth <= 1 {
		name := typeNameNode{ast.TypeName{Name: node.Name, NamePos: node.NamePos, NameEnd: node.NamePos + core.Pos(len(node.Name))}}
		return c.errorf(errs.KindDuplicateName, name, "'%s' redeclared in this block", node.Name)
	}
	if node.Enum != nil {
		e := c.sb.EnumAt(node.TypePos)
		if e == nil {
			return c.errorf(errs.KindInternal, node, "internal error: enum '%s' was not declared", node.Name)
		}
		sym := c.symbolTable.DefineAlias(node.Name, []string{node.Name})
		sym.Enum, sym.EnumPos = e, node.TypePos
		return nil
	}
	names := make([]string, len(node.Type.Names))
	for i, n := range node.Type.Names {
		names[i] = n.Name
	}
	c.symbolTable.DefineAlias(node.Name, names).AliasTypes = slices.Clone(node.Type.Names)
	return nil
}

// aliasValueError is the compile error of a type alias used as a value at node: read, called, assigned. A call of an
// alias of one type that has a conversion — the builtin function of its name, not shadowed here — is hinted with
// that conversion (`money(x)` for `type money = decimal`: write decimal(…)); any other use gets no hint.
func (c *Compiler) aliasValueError(node ast.Node, sym *Symbol, call bool) error {
	if sym.Enum != nil {
		return c.enumValueError(node, sym, !call)
	}
	h := ""
	if call && len(sym.Alias) == 1 {
		target := sym.Alias[0]
		if _, ok := vm.BuiltinFunctions[target]; ok && c.symbolTable.IsBuiltin(target) {
			h = hint.Fit(fmt.Sprintf("write %s(…)", target))
		}
	}
	return c.errorHint(errs.KindNotAValue, node, h, aliasValueMsg, sym.Name, sym.Name)
}

// aliasCallee answers the type alias the callee of a call names, nil when it names none: a call of an alias is
// refused before the callee compiles, so its error can carry the conversion hint.
func (c *Compiler) aliasCallee(fn ast.Expression) (*expression.Identifier, *Symbol) {
	id, ok := fn.(*expression.Identifier)
	if !ok {
		return nil, nil
	}
	if sym, _, ok := c.symbolTable.Lookup(id.Name); ok && sym.Scope == ScopeAlias {
		return id, sym
	}
	return nil, nil
}
