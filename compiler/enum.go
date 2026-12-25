package compiler

import (
	"math"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/parser"
)

// Enums. `type status = enum { pending, shipped }` is a type statement whose right side declares a new type: the
// alias machinery (type_alias.go) scopes it — block scoped, visible from the end of its statement, a redeclaration in
// its block refused, shadowed by an inner one — and resolves its name in type position to the enum's identity
// (ast.TypeName.Enum, the position of its `type` word), which typeSetOf turns into the enum's type member. The
// enum's runtime type, a *core.Enum, is made once per declaration (StaticBuilder.DeclareEnum) when resolveAliases
// checks the statement (checkEnum).
//
// The enum's name is no value (enumValueError). The compiler resolves the four forms that use it:
//
//	status.pending              LOAD_STATIC_ENUM (the element; an unknown name is a compile error)
//	status(x)                   x, ENUM_CONVERT
//	for e in status             LOAD_STATIC_ENUM type, then the for-in over the namespace value (the elements)
//	array(status)               the builtin array over the namespace value: the elements, a new array
//
// The forms of a dictionary — `x in status`, len / keys / values(status), `for name, e in status`, an index — are
// compile errors whose hint writes the replacement from the source (enumFormError).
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
	enumInMsg        = "enum '%s' is a type, not a container: 'in' takes a value on its right"
	enumArgMsg       = "enum '%s' is a type, not a value: %s(…) takes a value"
	enumForInMsg     = "a for-in over enum '%s' binds one name, the element"
	enumIndexMsg     = "enum '%s' is a type, not a container: it has no index"
	enumNameEmptyMsg = "the name of element '%s' is empty: an element's name has at least one character"
	enumNameTwiceMsg = "the name %s is declared twice in enum '%s': elements '%s' and '%s'"
	enumNoValueMsg   = "enum '%s' declares the value type %s: element '%s' needs a value"
	enumConstMsg     = "the value of element '%s' is no constant: a value is a literal, an array or record of " +
		"constants, or a negated number literal"
	enumTypedUndef = "enum '%s' declares the value type %s: element '%s' takes a value of it, not undefined"
)

// checkEnum checks the enum statement decls[i] and makes its type: a name a type or a reserved word holds, no
// element, `_` as an element, an identifier written twice, an empty name, a name (declared or the identifier) given
// twice, a value that is no constant (enumConstant), a value the declared value type refuses, `undefined` as the value of
// an element of a typed enum (in an untyped one it means no value), an element of a typed enum without a value and
// more than core.MaxEnumElements elements are refused. Each value is evaluated here, once
// per declaration, and stored in the type deeply frozen (a typed enum's converted as a typed slot converts it:
// TypeSet.Store). It runs on the tree as written, so a refusal is the same at every optimization level.
func (c *Compiler) checkEnum(sc *aliasScope, i int) error {
	s := sc.decls[i].s
	if err := c.typeNameTaken(s); err != nil {
		return err
	}
	elems := s.Enum.Elements
	if len(elems) == 0 {
		return c.errorf(errs.KindInvalidEnum, s, enumEmptyMsg, s.Name)
	}
	if len(elems) > core.MaxEnumElements {
		return c.errorf(errs.KindLimitExceeded, s, enumTooManyMsg, s.Name, len(elems), core.MaxEnumElements)
	}
	var vt *core.TypeSet
	if te := s.Enum.ValueType; te != nil {
		sc.expand(te, i)
		if sc.err != nil {
			return sc.err
		}
		if err := c.checkTypeExpr(te, slotEnumValue, s.Name); err != nil {
			return err
		}
		ts, err := c.typeSetOf(te, false)
		if err != nil {
			return c.typeSetError(errs.KindInvalidTypeExpression, te, err, "%s", err.Error())
		}
		vt = ts
	}
	decls := make([]core.EnumElementDecl, len(elems))
	seen := make(map[string]bool, len(elems))
	named := make(map[string]string, len(elems)) // the element of each name
	for j, el := range elems {
		id := el.Ident.Name
		switch {
		case id == "_":
			return c.errorf(errs.KindInvalidName, typeNameNode{el.Ident}, "%s", enumElemBlankMsg)
		case seen[id]:
			return c.errorf(errs.KindDuplicateName, typeNameNode{el.Ident}, enumElemTwiceMsg, id, s.Name)
		}
		seen[id] = true
		name, at := id, ast.Node(typeNameNode{el.Ident})
		if el.Name != nil {
			if el.Name.Value == "" {
				return c.errorf(errs.KindInvalidName, el.Name, enumNameEmptyMsg, id)
			}
			name, at = el.Name.Value, el.Name
		}
		if other, ok := named[name]; ok {
			return c.errorf(errs.KindDuplicateName, at, enumNameTwiceMsg, strconv.Quote(name), s.Name, other, id)
		}
		named[name] = id
		d := core.EnumElementDecl{Identifier: id, Name: name, Value: core.Undefined}
		switch {
		case el.Value != nil:
			v, err := c.enumConstant(el.Value, id, vt, s.Name)
			if err != nil {
				return err
			}
			if vt != nil {
				if v.Type == value.Undefined {
					return c.errorf(errs.KindMissingValue, el.Value, enumTypedUndef, s.Name, vt.String(), id)
				}
				stored, err := vt.Store(v, core.StoreSite{Form: core.StoreVariable, Name: s.Name + "." + id})
				if err != nil {
					return c.provedError(el.Value, err)
				}
				v = stored
			}
			d.Value = v
		case vt != nil:
			return c.errorf(errs.KindMissingValue, typeNameNode{el.Ident}, enumNoValueMsg, s.Name, vt.String(), id)
		}
		decls[j] = d
	}
	name := s.Name
	if sc.exported[s.Name] && sc.decls[i].scopeEnd == core.Pos(math.MaxInt) {
		name = c.moduleName + "." + s.Name // a source module's exported enum is named by its module, as calendar.month
	}
	c.sb.DeclareEnum(s.TypePos, name, c.loc(s.NamePos), vt, decls)
	return nil
}

// enumConstant answers the value of x, the value written for the element id: a constant — a scalar or text literal
// (`re"…"` and a range excluded), `undefined`, `-` on a number literal, an array or record literal of constants
// (nested), an f-string with no `{…}` — built here, a new value nothing else holds. Anything else is refused: a
// name, a call, an operator, an element, a function literal. An expression the compiler folds to a constant (`1 + 2`)
// is hinted with that constant written out (constantHint). vt is the enum's value type (nil: untyped) and enum its
// name, both for the hint only.
func (c *Compiler) enumConstant(x ast.Expression, id string, vt *core.TypeSet, enum string) (core.Value, error) {
	return c.enumConstantOf(x, id, vt, enum, true)
}

// enumConstantOf is enumConstant for x, the whole value or a part of an array or record literal in it, its refusal
// hinted when hinted. A part is hinted only in an untyped enum: the value type holds the whole value, which the hint
// does not see.
func (c *Compiler) enumConstantOf(x ast.Expression, id string, vt *core.TypeSet, enum string, hinted bool) (core.Value, error) {
	switch n := x.(type) {
	case *expression.Parenthesis:
		return c.enumConstantOf(n.Expr, id, vt, enum, hinted)
	case *scalar.Regex, *scalar.Range:
	case *expression.Unary:
		if n.Token == tokens.Sub {
			switch unparen(n.Expr).(type) {
			case *scalar.Int, *scalar.Float, *scalar.Decimal:
				if v, ok := c.constantValue(n); ok {
					return v, nil
				}
			}
		}
	case *expression.FString:
		var b strings.Builder
		for _, part := range n.Parts {
			if part.Expr != nil {
				return core.Undefined, c.errorf(errs.KindInvalidEnum, x, enumConstMsg, id)
			}
			b.WriteString(part.Literal)
		}
		return core.NewStringValue(b.String()), nil
	case *composite.Array:
		out := make([]core.Value, len(n.Elements))
		for k, e := range n.Elements {
			v, err := c.enumConstantOf(e, id, vt, enum, hinted && vt == nil)
			if err != nil {
				return core.Undefined, err
			}
			out[k] = v
		}
		return core.NewArrayValue(out, false), nil
	case *composite.Record:
		out := make(map[string]core.Value, len(n.Elements))
		for _, e := range n.Elements {
			v, err := c.enumConstantOf(e.Value, id, vt, enum, hinted && vt == nil)
			if err != nil {
				return core.Undefined, err
			}
			out[e.Key] = v // a key written twice: the last one, as the record literal builds it
		}
		return core.NewRecordValue(out, false), nil
	default:
		if x.IsScalarLiteral() {
			if v, ok := literalValue(x); ok {
				return v, nil
			}
		}
	}
	h := ""
	if hinted {
		h = c.constantHint(x, vt, enum)
	}
	return core.Undefined, c.errorHint(errs.KindInvalidEnum, x, h, enumConstMsg, id)
}

// constantHint is the hint of a refused enum value that the compiler folds to a constant (`1 + 2`): the constant
// written as a literal (`write the constant: 3`), given only when following it works — the text parses back
// (parser.ParseExpr) as a value enumConstant accepts and that equals the constant, of the same type, and in a typed
// enum (vt not nil, enum its name) the value type's Store takes it; "" otherwise (`-9223372036854775808` does not
// parse, `enum string { a = 1 + 2 }` would refuse 3).
func (c *Compiler) constantHint(x ast.Expression, vt *core.TypeSet, enum string) string {
	if _, isBinary := unparen(x).(*expression.Binary); !isBinary {
		if _, isUnary := unparen(x).(*expression.Unary); !isUnary {
			return ""
		}
	}
	v, ok := c.constantValue(x)
	if !ok {
		return ""
	}
	switch v.Type {
	case value.Int, value.Float, value.Decimal, value.String, value.Bool, value.Rune, value.Byte:
	default:
		return ""
	}
	lit, ok := safeValueToLiteral(v, x.Pos())
	if !ok {
		return ""
	}
	text := lit.String()
	if f, isFloat := lit.(*scalar.Float); isFloat && !strings.ContainsAny(f.Literal, ".eE") {
		text += ".0" // `3` would read back as an int
	}
	back, err := parser.ParseExpr(text)
	if err != nil {
		return ""
	}
	w, err := c.enumConstantOf(back, "", nil, "", false)
	if err != nil || w.Type != v.Type || !w.Equal(v) {
		return ""
	}
	if vt != nil {
		if _, err := vt.Store(w, core.StoreSite{Form: core.StoreVariable, Name: enum}); err != nil {
			return ""
		}
	}
	return hint.Fit("write the constant: " + text)
}

// enumNamed answers the enum symbol e names — an identifier resolving to an enum declaration, or to a registered
// enum (rounding) no scope hides; or a module's enum named through a module (`m.month`, m a module name:
// staticModule) — and nil for any other expression.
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
// elements and namespace forms are reached through the module — a module name or the import written in place
// (moduleOf), both known at compile time:
//
//	cal.month.january                    cal declared `cal := import("calendar")` (any name)
//	import("calendar").month.january     the import written in place
//
// The decision is made on the AST as written — by the O0 compile, or by the pre-optimization compile of an optimizing
// one, which records it per node (moduleForms) for the compile of the optimized AST to read — so a rewrite never
// changes it: every level answers the same. A destructuring target naming an enum (`month, weekday :=
// import("calendar")`) is refused: an enum is no value. Every compile-time hint writes the form that works here
// (moduleEnumRef).

// The refusals of a module's enum or alias used as a value.
const (
	moduleEnumTargetMsg  = "'%s' is an enum of module '%s': an enum is no value, and destructuring takes values"
	moduleAliasTargetMsg = "'%s' is a type alias of module '%s': an alias is no value, and destructuring takes values"
	enumElementWriteMsg  = "cannot assign to %s: an element of enum '%s' is a constant"
)

// moduleEnum answers the enum `recv.name` names when recv is a module (staticModule, the decision recorded for key)
// and name one of its enums; nil otherwise.
func (c *Compiler) moduleEnum(key ast.Node, recv ast.Expression, name string) *core.Enum {
	module := c.staticModule(key, recv)
	if module == "" {
		return nil
	}
	en, ok := c.lookupModuleEnum(module, name)
	if !ok {
		return nil
	}
	return en
}

// staticModule answers the module recv is (moduleOf) for the form at key. The compile of the optimized AST reads the
// decision the compile of the AST as written recorded for key (moduleForms): what a rewrite made of recv does not
// count.
func (c *Compiler) staticModule(key ast.Node, recv ast.Expression) string {
	if c.moduleForms != nil && !c.recordNames {
		m := c.moduleForms[key]
		if imp, ok := unparen(recv).(*expression.Import); ok && m != "" {
			c.importKey(imp) // a source module this compile has not compiled yet: compiled now, its exports known
		}
		return m
	}
	m, _, _ := c.moduleOf(recv)
	if m != "" && c.moduleForms != nil {
		c.moduleForms[key] = m
	}
	return m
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

// enumMethodCall answers `m.month(s)` — parsed as a member call of m — as the call of the enum it names, when m is a
// module (staticModule, decided for the member call) and month one of its enums: the conversion, compiled as
// `status(s)` is. nil for any other member call, and for a soft one (`m.?month(s)`: refused as every soft read of a
// module is).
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

// importKey answers the key of the module imp imports: a builtin module's name, or the sourceKey of a source module
// this compile has compiled (or compiles now); "" for none.
func (c *Compiler) importKey(imp *expression.Import) string {
	if def, ok := core.LookupModule(imp.ModuleName); ok {
		if c.builtinCollision(imp) != nil {
			return "" // ambiguous: the compile of the import reports it
		}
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

// enumElementWrite refuses an assignment into an enum's element, `status.a = 1`, `cal.month.may = 1`: an element is a
// constant. Any part of the target chain may be the element (`status.a.b = 1` writes into it too).
func (c *Compiler) enumElementWrite(target ast.Expression) error {
	for e := target; ; {
		switch n := e.(type) {
		case *expression.Selector:
			if sym := c.enumNamed(n.Expr); sym != nil {
				return c.errorf(errs.KindNotAssignable, n, enumElementWriteMsg, sym.Name+"."+n.Sel.(*scalar.String).Value, sym.Name)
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
// a module name of m visible here (`cal`); else, for a builtin module, its own name with a binding to add when that
// name is free in the whole file (`calendar`, with the binding `calendar := import("calendar")` to add), else the
// import in place (`import("calendar")`), which needs no name. A source module is spelled the same way by its name
// (`import("rules/vat")` names one module from anywhere), except from a module it is importing: that import would be
// a cycle, so "".
func (c *Compiler) moduleEnumRef(m string) (ref, binding string) {
	for _, name := range c.symbolTable.VisibleNames() {
		sym, _, ok := c.symbolTable.Lookup(name)
		if ok && sym.Module != nil && sym.Module.key == m {
			return name, ""
		}
	}
	name := m
	if path, src := sourcePath(m); src {
		for p := c; p != nil; p = p.parent {
			if p.modulePath == path {
				return "", "" // an importer of this module: importing it here is a cycle
			}
		}
		name = path
	}
	spec := name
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

// enumValueError is the compile error of an enum's name used as a value at node: read, passed, assigned. elems says
// the name stands where its elements, array(status), do what the writer meant — a value stored, returned, passed to
// a function that is no builtin, an element of a literal, a branch of a conditional value, the receiver of len() or
// format() — and gives that hint; anywhere else (an operand, a selector or subset read, `is`, a builtin's argument,
// a spread, an assignment target, a callee) there is no hint, as following it would not do what was meant.
func (c *Compiler) enumValueError(node ast.Node, sym *Symbol, elems bool) error {
	spelled := c.enumSpelled(node, sym)
	h := ""
	if elems {
		h = hint.Fit("for its elements, write array(" + spelled + ")")
	}
	return c.errorHint(errs.KindNotAValue, node, h, enumValueMsg, sym.Name, spelled, sym.Enum.Identifier(0))
}

// enumSpelled answers how the source spells the enum sym at node: its name, or — a module's enum, written through
// the module — the module as the source reads it and the enum's own name (`g.status`, `import("geometry").status`).
func (c *Compiler) enumSpelled(node ast.Node, sym *Symbol) string {
	if sel, ok := node.(*expression.Selector); ok && c.isModule(sel.Expr) {
		return unparen(sel.Expr).String() + "." + sel.Sel.(*scalar.String).Value
	}
	return sym.Name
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
			h = hint.DidYouMean(sel.Value, e.Identifiers()) // the identifiers are declared, never data
		}
		return c.errorHint(errs.KindUnknownMember, sel, h, enumNoElemMsg, sym.Name, sel.Value)
	}
	_, err := c.emitAt(node, sel.Pos(), NewLoadStaticEnum(c.sb.AddEnum(e), int(v.Data))) // Data: its position
	return err
}

// compileEnumConvert compiles status(x): x, then the conversion. It takes exactly one argument, no spread.
func (c *Compiler) compileEnumConvert(node *expression.Call, sym *Symbol) error {
	if node.Ellipsis.IsValid() {
		return c.errorf(errs.KindWrongNumArguments, node, enumConvSpread, sym.Name)
	}
	if len(node.Args) != 1 {
		return c.errorf(errs.KindWrongNumArguments, node, enumConvArgsMsg, sym.Name)
	}
	if err := c.CompileNode(node.Args[0]); err != nil {
		return err
	}
	_, err := c.emitAt(node, node.LParen, NewEnumConvert(c.sb.AddEnum(sym.Enum)))
	return err
}

// compileEnumOperand compiles e as an enum's namespace value when e names an enum — the iterable of a for-in, the
// argument of array — and answers false (compiling nothing) otherwise.
func (c *Compiler) compileEnumOperand(e ast.Expression) (bool, error) {
	sym := c.enumNamed(e)
	if sym == nil {
		return false, nil
	}
	_, err := c.emit(e, NewLoadStaticEnumType(c.sb.AddEnum(sym.Enum)))
	return true, err
}

// enumBuiltinCall answers the builtin node calls — array, len, keys or values, the name not shadowed — when it has
// one argument naming an enum (and that enum's symbol); "" otherwise. array(status) compiles the argument as the
// enum's namespace value, whose elements array answers; the others are refused (enumBuiltinError).
func (c *Compiler) enumBuiltinCall(node *expression.Call) (string, *Symbol) {
	id, ok := node.Func.(*expression.Identifier)
	if !ok || len(node.Args) != 1 || node.Ellipsis.IsValid() {
		return "", nil
	}
	switch id.Name {
	case "array", "len", "keys", "values":
	default:
		return "", nil
	}
	if sym, _, ok := c.symbolTable.Lookup(id.Name); !ok || sym.Scope != ScopeBuiltin {
		return "", nil
	}
	sym := c.enumNamed(node.Args[0])
	if sym == nil {
		return "", nil
	}
	return id.Name, sym
}

// enumBuiltinError refuses len / keys / values (fn) given the enum sym: an enum is no dictionary. The hint writes the
// same answer through the enum's elements: array(status).len(), array(status).map(e => e.string()), array(status).
func (c *Compiler) enumBuiltinError(node *expression.Call, fn string, sym *Symbol) error {
	elems := "array(" + c.enumSpelled(node.Args[0], sym) + ")"
	var h string
	switch fn {
	case "len":
		h = elems + ".len()"
	case "keys":
		h = elems + ".map(e => e.string())"
	default:
		h = elems
	}
	return c.errorHint(errs.KindNotAValue, node.Args[0], hint.Fit("write "+h), enumArgMsg, sym.Name, fn)
}

// enumInError refuses `x in status`: an enum is no container. The hint tests the same through the enum's elements —
// for x certainly an element (an enum's element written as such, a variable declared with enum types only) whether
// it is one of them, array(status).contains(x); for text x (a string literal, a variable declared string) and a
// builtin enum, whether its parse function reads it, `calendar.parse_month(x, undefined) != undefined`
// (enumParseHint); for anything else whether it is the name of one, array(status).map(e => e.string()).contains(x).
func (c *Compiler) enumInError(node *expression.Binary, sym *Symbol) error {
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
		if fn := c.enumParseFunc(node.RHS, sym); fn != "" && c.isText(node.LHS) {
			h := hint.Fit("write " + fn + "(" + node.LHS.String() + ", undefined) != undefined")
			return c.errorHint(errs.KindNotAValue, node.RHS, h, enumInMsg, sym.Name)
		}
	}
	elems := "array(" + c.enumSpelled(node.RHS, sym) + ")"
	if !element {
		elems += ".map(e => e.string())"
	}
	h := hint.Fit("write " + elems + ".contains(" + node.LHS.String() + ")")
	return c.errorHint(errs.KindNotAValue, node.RHS, h, enumInMsg, sym.Name)
}

// enumParseFunc answers how the source reaches the parse function of the builtin enum sym written at node — a
// builtin module's enum written through its module, `cal.month` → `cal.parse_month`; rounding → the builtin
// `parse_rounding`, where no scope hides it — "" for any other enum, or where the function cannot be written.
func (c *Compiler) enumParseFunc(node ast.Node, sym *Symbol) string {
	e := sym.Enum
	if e == nil || !e.IsBuiltin() {
		return ""
	}
	module, own, dotted := strings.Cut(e.Name(), ".")
	if !dotted {
		fn := "parse_" + module
		if s, _, ok := c.symbolTable.Lookup(fn); !ok || s.Scope != ScopeBuiltin {
			return ""
		}
		return fn
	}
	sel, ok := node.(*expression.Selector)
	if !ok || !c.isModule(sel.Expr) {
		return ""
	}
	if def, ok := core.LookupModule(module); !ok || !def.HasMember("parse_"+own) {
		return ""
	}
	return unparen(sel.Expr).String() + ".parse_" + own
}

// isText reports whether x is certainly text a parse function reads: a string literal, or a variable declared with
// the type string only.
func (c *Compiler) isText(x ast.Expression) bool {
	switch l := x.(type) {
	case *scalar.String:
		return true
	case *expression.Identifier:
		s, _, ok := c.symbolTable.Lookup(l.Name)
		return ok && s.Type != nil && !s.Type.Any && !s.Type.Soft && len(s.Type.Members) == 1 && s.Type.Members[0].String() == "string"
	}
	return false
}

// enumForInError refuses `for name, e in status`: a for-in over an enum binds one name, the element. The hint writes
// the one-name form with the element's name read from it (the value's name, else e).
func (c *Compiler) enumForInError(stmt *statement.ForIn, sym *Symbol) error {
	e := stmt.Value.String()
	if e == "_" {
		e = "e"
	}
	h := hint.Fit("write for " + e + " in " + c.enumSpelled(stmt.Iterable, sym) + "; its name is " + e + ".string()")
	return c.errorHint(errs.KindNotAValue, stmt.Key, h, enumForInMsg, sym.Name)
}

// enumIndexError refuses `status[k]`: an enum has no index. The hint writes, for a string literal k, the conversion
// status(k), the element so named; for an int literal, the element at that position, array(status)[k]; nothing
// for any other key, whose type the compiler does not know.
func (c *Compiler) enumIndexError(node *expression.Index, sym *Symbol) error {
	spelled := c.enumSpelled(node.Expr, sym)
	h := ""
	if !node.Soft {
		switch k := node.Index.(type) {
		case *scalar.String:
			h = hint.Fit("write " + spelled + "(" + k.String() + ")")
		case *scalar.Int:
			h = hint.Fit("write array(" + spelled + ")[" + k.String() + "]")
		}
	}
	return c.errorHint(errs.KindNotAValue, node.Expr, h, enumIndexMsg, sym.Name)
}
