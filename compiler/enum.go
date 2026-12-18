package compiler

import (
	"fmt"
	"math"
	"strconv"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/internal/hint"
)

// Enums. `type status = enum { pending, shipped }` is a type statement whose right side declares a new type: the
// alias machinery (type_alias.go) scopes it — block scoped, visible from the end of its statement, a redeclaration in
// its block refused, shadowed by an inner one — and resolves its name in type position to the enum's identity
// (ast.TypeName.Enum, the position of its `type` word), which typeSetOf turns into the enum's type member. The
// enum's runtime type, a *core.Enum, is made once per declaration (StaticBuilder.DeclareEnum) when resolveAliases
// checks the statement (checkEnum).
//
// The enum's name is no value (enumValueError). The compiler resolves the forms that use it:
//
//	status.pending              LOAD_STATIC_ENUM (the element; an unknown name is a compile error)
//	status(x)                   x, ENUM_CONVERT
//	for name, e in status       LOAD_STATIC_ENUM type, then the for-in over the namespace value
//	x in status                 x, LOAD_STATIC_ENUM type, CONTAINS
//	len / keys / values(status) the builtin over the namespace value
//
// An alias of an enum (`type st = status`) is an alias: its name stands in type position only.

// The refusals of an enum declaration and of its name used as a value.
const (
	enumTypeNameMsg  = "'%s' is a type name: an enum takes a name of its own"
	enumVarMsg       = "'var' is reserved: an enum takes a name of its own"
	enumBlankMsg     = "'_' names nothing: an enum takes a name of its own"
	enumEmptyMsg     = "enum '%s' declares no element: an enum has at least one"
	enumElemBlankMsg = "'_' names nothing: an enum element takes a name of its own"
	enumElemTwiceMsg = "element '%s' is declared twice in enum '%s'"
	enumTooManyMsg   = "enum '%s' declares %d elements: an enum has at most %d"
	enumValueMsg     = "'%s' is an enum type: it names a type and its elements (%s.%s) and is no value"
	enumNoElemMsg    = "enum '%s' has no element '%s'"
	enumConvArgsMsg  = "%s(x) takes one argument, the name of an element: an enum has no zero value"
	enumConvSpread   = "%s(x) takes one argument, the name of an element, not a spread"
	enumInElemMsg    = "'in' tests a name against enum '%s': an element is no name"
)

// checkEnum checks the enum statement decls[i] and makes its type: a name a type or a reserved word holds, no
// element, `_` as an element, an element written twice and more than core.MaxEnumElements elements are refused.
func (c *Compiler) checkEnum(sc *aliasScope, i int) error {
	s := sc.decls[i].s
	if err := c.typeNameTaken(s); err != nil {
		return err
	}
	elems := s.Enum.Elements
	if len(elems) == 0 {
		return c.errorf(s, enumEmptyMsg, s.Name)
	}
	if len(elems) > core.MaxEnumElements {
		return c.errorf(s, enumTooManyMsg, s.Name, len(elems), core.MaxEnumElements)
	}
	names := make([]string, len(elems))
	seen := make(map[string]bool, len(elems))
	for j, n := range elems {
		switch {
		case n.Name == "_":
			return c.errorf(typeNameNode{n}, "%s", enumElemBlankMsg)
		case seen[n.Name]:
			return c.errorf(typeNameNode{n}, enumElemTwiceMsg, n.Name, s.Name)
		}
		seen[n.Name] = true
		names[j] = n.Name
	}
	name := s.Name
	if sc.exported[s.Name] && sc.decls[i].scopeEnd == core.Pos(math.MaxInt) {
		name = c.moduleName + "." + s.Name // a source module's exported enum is named by its module, as calendar.month
	}
	c.sb.DeclareEnum(s.TypePos, name, c.loc(s.NamePos), names)
	return nil
}

// enumNamed answers the enum symbol e names — an identifier resolving to an enum declaration, or to a registered
// enum (rounding) no scope hides; or a module's enum named through a module the compiler can see (`m.month`, m a
// module variable: staticModule) — and nil for any other expression.
func (c *Compiler) enumNamed(e ast.Expression) *Symbol {
	switch e := e.(type) {
	case *expression.Identifier:
		return c.enumSymbol(e.Name)
	case *expression.Selector:
		if e.Soft {
			return nil
		}
		own := e.Sel.(*scalar.String).Value
		if en := c.moduleEnum(e, e.Expr, own); en != nil {
			return moduleEnumSymbol(en, c.moduleEnumName(c.staticModule(e, e.Expr), own))
		}
	}
	return nil
}

// moduleEnumSymbol is the symbol of no scope's that stands for a module's enum named through its module; name is
// how a message names it (moduleEnumName).
func moduleEnumSymbol(en *core.Enum, name string) *Symbol {
	return &Symbol{Name: name, Scope: ScopeAlias, Index: -1, Alias: []string{name}, Enum: en}
}

// moduleEnumName answers how a message names the enum own of the module of key: the module's name and its own
// (`calendar.month`, `geometry.status`).
func (c *Compiler) moduleEnumName(key, own string) string {
	return c.moduleDisplay(key) + "." + own
}

// lookupModuleEnum answers the enum own of the module of key: a builtin module's registered one, or one a source
// module exports.
func (c *Compiler) lookupModuleEnum(key, own string) (*core.Enum, bool) {
	if _, src := sourcePath(key); src {
		if m := c.moduleByKey(key); m != nil {
			if e := m.export(own); e != nil && e.enum != nil {
				return e.enum, true
			}
		}
		return nil, false
	}
	return core.LookupEnum(key + "." + own)
}

// Module enums. A builtin module's enum (calendar.month, registered by core) or an embedder module's is named by the
// module and its own name. In type position the name is written as it is (`calendar.month m`: no import). Its
// elements and namespace forms are reached through the module, which the compiler must see — until a module name is
// a namespace of its own, it sees two forms (staticModule):
//
//	import("calendar").month.january     the import written in place
//	cal.month.january                    cal declared `cal := import("calendar")` (any name, typed or not) and that
//	                                     variable never assigned again — a shadowing declaration is another variable
//
// The decision is made on the AST as written — by the O0 compile, or by the pre-optimization compile of an optimizing
// one, which records it per node (moduleForms) for the compile of the optimized AST to read — so a rewrite (a copy
// propagated, a conditional folded into an import) never changes it: every level answers the same.
//
// Read through a module variable assigned again, an enum is refused at compile time (the read, or the write after
// it); read through any other module value — a parameter, a copy — the module has no member of the name, and the read
// raises. A destructuring target naming an enum (`month, weekday := import("calendar")`) is refused: an enum is no
// value. Every compile-time hint writes the form that works here (moduleEnumRef).

// moduleVar is what the compiler knows of a variable declared from an import of a builtin module (`cal :=
// import("calendar")`): shared by the variable's symbol and every closure's free copy of it, so a write anywhere is
// seen by every read.
type moduleVar struct {
	module  string     // the module's key: a builtin module's name, a source module's sourceKey
	read    *core.Enum // the first enum read through the variable; nil before
	readOwn string     // that enum's own name (`month`)
	rest    string     // what followed that read: its element (`.may`), its conversion (`(s)`), or nothing
	written bool       // the variable was stored into after its declaration
	refusal error      // the first refusal of a read of a source module's exports through it, held (moduleRefusal)
}

// The refusals of a module's enum read through a module variable assigned again.
const (
	moduleEnumReassignedMsg = "'%s' is assigned again: the enum %s is reached only through a module variable never assigned after its import"
	moduleEnumWrittenMsg    = "'%s' is assigned again, but the enum %s is read through it: an enum is reached only through a module variable never assigned after its import"
	moduleEnumTargetMsg     = "'%s' is an enum of module '%s': an enum is no value, and destructuring takes values"
	moduleAliasTargetMsg    = "'%s' is a type alias of module '%s': an alias is no value, and destructuring takes values"
	enumElementWriteMsg     = "cannot assign to %s: an element of enum '%s' is a constant"
)

// moduleEnum answers the enum `recv.name` names when recv is a module the compiler sees (staticModule, the decision
// recorded for key) and name one of its enums; nil otherwise. A read through a module variable is noted on it, so a
// later store into the variable is refused (moduleVarStored).
func (c *Compiler) moduleEnum(key ast.Node, recv ast.Expression, name string) *core.Enum {
	module := c.staticModule(key, recv)
	if module == "" {
		return nil
	}
	en, ok := c.lookupModuleEnum(module, name)
	if !ok {
		return nil
	}
	if mv := c.moduleVarOf(recv); mv != nil && mv.read == nil && c.checksLiterals() {
		mv.read, mv.readOwn = en, name
	}
	return en
}

// staticModule answers the builtin module recv is at compile time — `import("m")` written in place, or a module
// variable never assigned again — for the form at key. The compile of the optimized AST reads the decision the
// compile of the AST as written recorded for key (moduleForms): what a rewrite made of recv does not count.
func (c *Compiler) staticModule(key ast.Node, recv ast.Expression) string {
	if c.moduleForms != nil && !c.recordNames {
		m := c.moduleForms[key]
		if imp, ok := unparen(recv).(*expression.Import); ok && m != "" {
			c.importKey(imp) // a source module this compile has not compiled yet: compiled now, its exports known
		}
		return m
	}
	m := ""
	if imp, ok := unparen(recv).(*expression.Import); ok {
		m = c.importKey(imp)
	} else if mv := c.moduleVarOf(recv); mv != nil && !mv.written {
		m = mv.module
	}
	if m != "" && c.moduleForms != nil {
		c.moduleForms[key] = m
	}
	return m
}

// moduleVarOf answers the module variable e names (an identifier, parenthesized or not), nil for anything else.
func (c *Compiler) moduleVarOf(e ast.Expression) *moduleVar {
	id, ok := unparen(e).(*expression.Identifier)
	if !ok {
		return nil
	}
	if sym, _, ok := c.symbolTable.Lookup(id.Name); ok {
		return sym.ModVar
	}
	return nil
}

// unparen answers e without the parentheses written around it.
func unparen(e ast.Expression) ast.Expression {
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			return e
		}
		e = p.Expr
	}
}

// importedModule answers the builtin module e holds as written: the import in place, or a module variable whether
// or not it is assigned again — what a refusal of an enum read through it names. "" for anything else.
func (c *Compiler) importedModule(e ast.Expression) string {
	if imp, ok := unparen(e).(*expression.Import); ok {
		return c.importKey(imp)
	}
	if mv := c.moduleVarOf(e); mv != nil {
		return mv.module
	}
	return ""
}

// enumMethodCall answers `m.month(s)` — parsed as a member call of m — as the call of the enum it names, when m is a
// module the compiler sees (staticModule, decided for the member call) and month one of its enums: the conversion,
// compiled as `status(s)` is. nil for any other member call, and for a soft one (`m.?month(s)`: a soft read is no
// enum's).
func (c *Compiler) enumMethodCall(node *expression.MethodCall) (*expression.Call, *Symbol) {
	if node.Soft {
		return nil, nil
	}
	en := c.moduleEnum(node, node.Object, node.MethodName)
	if en == nil {
		return nil, nil
	}
	sel := enumMethodSelector(node)
	name := c.moduleEnumName(c.staticModule(node, node.Object), node.MethodName)
	return &expression.Call{Func: sel, LParen: node.LParen, Args: node.Args, Ellipsis: node.Ellipsis, RParen: node.RParen}, moduleEnumSymbol(en, name)
}

// enumMethodSelector answers the selector a member call names, `m.month` of `m.month(s)`.
func enumMethodSelector(node *expression.MethodCall) *expression.Selector {
	return &expression.Selector{Expr: node.Object, Sel: &scalar.String{Value: node.MethodName, ValuePos: node.MethodPos, Literal: node.MethodName}}
}

// markModuleVariable records on sym, just declared `name := e` or `T name = e`, the builtin module e imports when e
// is `import("m")` (parenthesized or not): the variable is a module variable until a store into it.
func (c *Compiler) markModuleVariable(sym *Symbol, e ast.Expression) {
	if sym == nil {
		return
	}
	imp, ok := unparen(e).(*expression.Import)
	if !ok {
		return
	}
	if key := c.importKey(imp); key != "" {
		sym.ModVar = &moduleVar{module: key}
	}
}

// importKey answers the key of the module imp imports: a builtin module's name, or the sourceKey of a source module
// this compile has compiled (or compiles now); "" for none.
func (c *Compiler) importKey(imp *expression.Import) string {
	if def, ok := core.LookupModule(imp.ModuleName); ok {
		return def.Name
	}
	if imp.ModuleName == "" {
		return ""
	}
	m, err := c.loadSourceModule(imp)
	if err != nil {
		return "" // the compile of the import reports it
	}
	return sourceKey(m.path)
}

// moduleVarStored notes a store into sym after its declaration (assignment, compound assignment, ?=, a destructuring
// target): a module variable is one no more. When an enum was read through it already, the store is refused — every
// read sees the same module, before and after. Decided by a compile of the AST as written only (checksLiterals).
func (c *Compiler) moduleVarStored(node ast.Node, sym *Symbol) error {
	mv := sym.ModVar
	if mv == nil || !c.checksLiterals() {
		return nil
	}
	mv.written = true
	if mv.read == nil {
		return nil
	}
	return c.errorHint(node, c.moduleEnumHint(mv.module, mv.readOwn, mv.rest), moduleEnumWrittenMsg, sym.Name, c.moduleEnumName(mv.module, mv.readOwn))
}

// noteModuleRead records what followed the first enum read through the module variable recv (`.may`, `(s)`), for
// the hint of a later store into it.
func (c *Compiler) noteModuleRead(recv ast.Expression, rest string) {
	if mv := c.moduleVarOf(recv); mv != nil && mv.read != nil && mv.rest == "" {
		mv.rest = rest
	}
}

// moduleEnumThroughValue refuses `x.name` (rest: what follows it, `.may` or `(s)`) where x is a module variable
// stored into after its import and `m.name` is an enum: the compiler cannot see the module there. Decided by a
// compile of the AST as written only (checksLiterals): the compile of the optimized AST never refuses anew.
func (c *Compiler) moduleEnumThroughValue(node *expression.Selector, rest string) error {
	if !c.checksLiterals() {
		return nil
	}
	mv := c.moduleVarOf(node.Expr)
	if mv == nil || !mv.written {
		return nil
	}
	own := node.Sel.(*scalar.String).Value
	if _, ok := c.lookupModuleEnum(mv.module, own); !ok {
		return nil
	}
	return c.errorHint(node, c.moduleEnumHint(mv.module, own, rest), moduleEnumReassignedMsg, unparen(node.Expr).String(), c.moduleEnumName(mv.module, own))
}

// softModuleEnum refuses `m.?month` where m is a module the compiler sees and month one of its enums: a soft read
// is a read of a value, and an enum is no value — as `m.month` alone is refused.
func (c *Compiler) softModuleEnum(node *expression.Selector) error {
	if !node.Soft {
		return nil
	}
	own := node.Sel.(*scalar.String).Value
	if en := c.moduleEnum(node, node.Expr, own); en != nil {
		return c.enumValueError(node, moduleEnumSymbol(en, c.moduleEnumName(c.staticModule(node, node.Expr), own)))
	}
	return nil
}

// enumElementWrite refuses an assignment into an enum's element, `status.a = 1`, `cal.month.may = 1`: an element is a
// constant. Any part of the target chain may be the element (`status.a.b = 1` writes into it too).
func (c *Compiler) enumElementWrite(target ast.Expression) error {
	for e := target; ; {
		switch n := e.(type) {
		case *expression.Selector:
			if sym := c.enumNamed(n.Expr); sym != nil {
				return c.errorf(n, enumElementWriteMsg, sym.Name+"."+n.Sel.(*scalar.String).Value, sym.Name)
			}
			e = n.Expr
		case *expression.Index:
			e = n.Expr
		case *expression.Parenthesis:
			e = n.Expr
		default:
			return nil
		}
	}
}

// moduleEnumRef answers how a hint written here spells the module of key m so that following it compiles: the name of
// a module variable of m visible here and assigned nowhere in the file (`cal`); else, for a builtin module, its own
// name with a binding to add when that name is free in the whole file (`calendar`, with the binding `calendar :=
// import("calendar")` to add), else the import in place (`import("calendar")`), which needs no name; "" for a source
// module no visible variable holds.
func (c *Compiler) moduleEnumRef(m string) (ref, binding string) {
	for _, name := range c.symbolTable.VisibleNames() {
		sym, _, ok := c.symbolTable.Lookup(name)
		if !ok || sym.ModVar == nil || sym.ModVar.module != m || sym.ModVar.written {
			continue
		}
		if u := c.usage[name]; u != nil && u.writes == 1 {
			return name, ""
		}
	}
	if _, src := sourcePath(m); src {
		return "", "" // a source module is named through a module variable of it only: its import is its importer's
	}
	name, spec := m, m
	if _, _, visible := c.symbolTable.Lookup(name); isPlainName(name) && !visible && c.usage[name] == nil {
		return name, ", with " + name + " := import(" + strconv.Quote(spec) + ")"
	}
	return "import(" + strconv.Quote(spec) + ")", ""
}

// sourceEnumKey answers the key of the source module that exports en, compiled already, and the name it exports it
// under; "" for an enum no compiled source module exports.
func (c *Compiler) sourceEnumKey(en *core.Enum) (key, own string) {
	root := c
	for root.parent != nil {
		root = root.parent
	}
	for path, m := range root.compiledModules {
		for _, e := range m.exports {
			if e.enum == en {
				return sourceKey(path), e.name
			}
		}
	}
	return "", ""
}

// moduleEnumHint is the hint that writes the enum own of the module of key (followed by rest: an element `.may`, a
// conversion `(s)`, or nothing) in a form that compiles here (moduleEnumRef).
func (c *Compiler) moduleEnumHint(key, own, rest string) string {
	ref, binding := c.moduleEnumRef(key)
	if ref == "" {
		return ""
	}
	return hint.Fit("write " + ref + "." + own + rest + binding)
}

// enumSymbol answers the enum symbol name resolves to in value position: an enum declaration's, or — where no scope
// defines the name — a registered enum's (core.LookupEnum: a symbol of no scope's, made here), nil for anything else.
// A variable or an alias of the name hides a registered enum, as it hides a builtin function.
func (c *Compiler) enumSymbol(name string) *Symbol {
	if sym, _, ok := c.symbolTable.Lookup(name); ok {
		if sym.Scope == ScopeAlias && sym.Enum != nil {
			return sym
		}
		return nil
	}
	if e, ok := core.LookupEnum(name); ok {
		return &Symbol{Name: name, Scope: ScopeAlias, Index: -1, Alias: []string{name}, Enum: e}
	}
	return nil
}

// enumValueError is the compile error of an enum's name used as a value at node: read, passed, assigned, indexed.
func (c *Compiler) enumValueError(node ast.Node, sym *Symbol) error {
	spelled := sym.Name // a module's enum is written through the module as the source reads it: `g.status.pending`
	if sel, ok := node.(*expression.Selector); ok && c.importedModule(sel.Expr) != "" {
		spelled = unparen(sel.Expr).String() + "." + sel.Sel.(*scalar.String).Value
	}
	return c.errorf(node, enumValueMsg, sym.Name, spelled, sym.Enum.Names()[0])
}

// compileEnumElement compiles status.name: the element, a constant; a name the enum does not declare is refused,
// hinted with the declared names close to it.
func (c *Compiler) compileEnumElement(node *expression.Selector, sym *Symbol) error {
	sel := node.Sel.(*scalar.String)
	e := sym.Enum
	v, ok := e.Lookup(sel.Value)
	if !ok {
		h := ""
		if hint.Quotable(sel.Value) {
			h = hint.DidYouMean(sel.Value, e.Names()) // the names are declared, never data
		}
		return c.errorHint(sel, h, enumNoElemMsg, sym.Name, sel.Value)
	}
	_, err := c.emitAt(node, sel.Pos(), NewLoadStaticEnum(c.sb.AddEnum(e), int(v.Data))) // Data: its position
	return err
}

// compileEnumConvert compiles status(x): x, then the conversion. It takes exactly one argument, no spread.
func (c *Compiler) compileEnumConvert(node *expression.Call, sym *Symbol) error {
	if node.Ellipsis.IsValid() {
		return c.errorf(node, enumConvSpread, sym.Name)
	}
	if len(node.Args) != 1 {
		return c.errorf(node, enumConvArgsMsg, sym.Name)
	}
	if err := c.CompileNode(node.Args[0]); err != nil {
		return err
	}
	_, err := c.emitAt(node, node.LParen, NewEnumConvert(c.sb.AddEnum(sym.Enum)))
	return err
}

// compileEnumOperand compiles e as an enum's namespace value when e names an enum — the iterable of a for-in, the
// right operand of `in`, the argument of len / keys / values — and answers false (compiling nothing) otherwise.
func (c *Compiler) compileEnumOperand(e ast.Expression) (bool, error) {
	sym := c.enumNamed(e)
	if sym == nil {
		return false, nil
	}
	_, err := c.emit(e, NewLoadStaticEnumType(c.sb.AddEnum(sym.Enum)))
	return true, err
}

// enumBuiltinCall reports whether node is a call of the builtin len, keys or values — the name not shadowed — with
// one argument naming an enum: the argument compiles as the enum's namespace value, which those builtins read.
func (c *Compiler) enumBuiltinCall(node *expression.Call) bool {
	id, ok := node.Func.(*expression.Identifier)
	if !ok || len(node.Args) != 1 || node.Ellipsis.IsValid() {
		return false
	}
	switch id.Name {
	case "len", "keys", "values":
	default:
		return false
	}
	if sym, _, ok := c.symbolTable.Lookup(id.Name); !ok || sym.Scope != ScopeBuiltin {
		return false
	}
	return c.enumNamed(node.Args[0]) != nil
}

// enumInElement refuses `e in status` where e is certainly an element: an enum's element written as such
// (`status.pending in status`), or a variable declared with enum types only. Membership of a value is a type test,
// not a name test; the hint tests the element's name.
func (c *Compiler) enumInElement(node *expression.Binary, sym *Symbol) error {
	element := false
	switch l := node.LHS.(type) {
	case *expression.Selector:
		element = c.enumNamed(l.Expr) != nil
	case *expression.Identifier:
		if s, _, ok := c.symbolTable.Lookup(l.Name); ok && s.Type != nil && !s.Type.Any && len(s.Type.Members) > 0 {
			element = true
			for _, m := range s.Type.Members {
				element = element && m.Enum() != nil
			}
		}
	}
	if !element {
		return nil
	}
	h := hint.Fit(fmt.Sprintf("test its name: string(%s) in %s", node.LHS.String(), sym.Name))
	return c.errorHint(node.LHS, h, enumInElemMsg, sym.Name)
}
