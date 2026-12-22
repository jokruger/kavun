package compiler

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/parser"
)

// Source modules. A module written in Kavun — a file in a mount (MountModules, module_sources.go) — is compiled once
// per program, with its importer: its body is a function whose end builds the
// module value (MAKE_MODULE) from the names it exports. `import` always answers a module; the module's exports are
// its members (`m.foo`, `foo := import("mod").foo`, `foo, bar := import("mod")`, `import("mod").(foo, bar)`).
//
// Its exports are known at compile time (sourceModule), so the compiler checks every read of one — through a module
// name or the import written in place — and resolves the module's exported types: a type alias or an enum, written
// through the module name in type position (`geo.shape x = 3`, `x is geo.status`) and, for an enum, its forms
// (`geo.status.pending`, `geo.status(s)`, …) as a builtin module's enum is (enum.go).
//
// Every compile of a program compiles a module from one parse position: the file of a module is shared by the
// compile of the AST as written and the compile of the optimized one (moduleFile), so a type position resolved by
// one names the enum declaration (its position) the other declares too.

// sourceModule is what a compile knows of a source module it compiled: its body and its exports.
type sourceModule struct {
	path    string // the cache key: the module's name
	name    string // the module's name: its path from the mount root, without the extension (`rules/vat`)
	spec    string // the import's name as first written: what a hint's import writes
	slot    int    // the module's slot in the program: the VM's cache of the modules a run initialised (ImportModule)
	body    core.CompiledFunction
	exports []*moduleExport // in export order
}

// moduleExport is one name a source module exports: a value (a variable), a type alias (its types) or an enum.
type moduleExport struct {
	name    string
	fn      bool           // a value declared with a function literal at the module's top level (`f := func…`)
	isType  bool           // a type alias or an enum: no value, no member of the module value
	alias   []ast.TypeName // an alias's types, expanded (nil for a value or an enum)
	enum    *core.Enum     // an enum (nil otherwise)
	enumPos core.Pos       // the enum declaration's identity (ast.TypeName.Enum)
	// constant: a value that is never a function — its declared type holds no function, or it is declared once with
	// a value of a known type that is none and never stored into again — so a call of it is a compile error
	constant bool
}

// export answers the export named name, nil for none.
func (m *sourceModule) export(name string) *moduleExport {
	for _, e := range m.exports {
		if e.name == name {
			return e
		}
	}
	return nil
}

// names answers the names of the values (types: false) or of the types (types: true) the module exports, sorted.
func (m *sourceModule) names(types bool) []string {
	var out []string
	for _, e := range m.exports {
		if e.isType == types {
			out = append(out, e.name)
		}
	}
	slices.Sort(out)
	return out
}

// sourceKeyPrefix opens the key a source module is recorded under where a builtin module is recorded by its name
// (moduleName.key, moduleForms): no builtin module's name starts with it.
const sourceKeyPrefix = "\x00"

// sourceKey answers the key of the source module at path.
func sourceKey(path string) string { return sourceKeyPrefix + path }

// sourcePath answers the path a module key names, false for a builtin module's key.
func sourcePath(key string) (string, bool) {
	return strings.CutPrefix(key, sourceKeyPrefix)
}

// loadSourceModule answers the source module node imports, compiling it first when this compile has not: the file
// of its name in the one mount that holds it (module_sources.go). A name no source module can have, a name in two
// mounts, a file that cannot be read and a name in no mount are refused at the import.
func (c *Compiler) loadSourceModule(node *expression.Import) (*sourceModule, error) {
	name := node.ModuleName
	if msg, meant := c.sources.checkModuleName(name); msg != "" {
		h := ""
		if meant != "" && c.moduleResolves(meant) {
			h = hint.Fit("write import(" + strconv.Quote(meant) + ")")
		}
		return nil, c.errorHint(errs.KindModuleNotFound, node, h, "%s", msg)
	}
	if err := c.checkCyclicImports(node, name); err != nil {
		return nil, err
	}
	if m, ok := c.loadedModule(name); ok {
		return m, nil
	}
	f := c.sources.lookup(name)
	switch {
	case f.msg != "":
		return nil, c.errorHint(f.kind, node, hint.Fit(f.hint), "%s", f.msg)
	case f.notFound:
		return nil, c.moduleNotFoundError(node, name, fmt.Sprintf("module '%s' not found", name))
	}
	return c.compileModule(node, name, f.file, f.src)
}

// moduleResolves reports whether an import of name compiles as far as its module goes: a builtin module no mount
// also holds, or a source module exactly one mount holds.
func (c *Compiler) moduleResolves(name string) bool {
	if msg, _ := c.sources.checkModuleName(name); msg != "" {
		return false
	}
	f := c.sources.lookup(name)
	if _, ok := core.LookupModule(name); ok {
		return f.notFound
	}
	return f.msg == "" && !f.notFound
}

// builtinCollision refuses an import of a builtin module's name that a covering mount holds too (`math.kvn` at the
// root): which one is meant is ambiguous, and a builtin module added later must not silently replace a source module
// (or be shadowed by one). nil when no mount holds the name.
func (c *Compiler) builtinCollision(node *expression.Import) error {
	f := c.sources.lookup(node.ModuleName)
	if f.notFound {
		return nil
	}
	return c.errorHint(errs.KindModuleAmbiguous, node, hint.Fit("rename "+f.file+" and the imports that name it"),
		"module name '%s' is ambiguous: a builtin module and the source module %s", node.ModuleName, f.file)
}

// compileModule compiles the source module name, read from file (its name in positions and traces: the module name
// with the extension), once per compile, and answers it. The name is its value's name, the root of its exported
// functions' names and its body's name.
func (c *Compiler) compileModule(node ast.Node, name, file string, src []byte) (*sourceModule, error) {
	if err := c.checkCyclicImports(node, name); err != nil {
		return nil, err
	}
	if m, ok := c.loadedModule(name); ok {
		return m, nil
	}

	modFile := c.moduleFile(name, file, len(src))
	p := parser.NewParser(modFile, src, nil)
	f, err := p.ParseFile()
	if err != nil {
		return nil, err
	}
	f, _ = desugarPlaceholders(f).(*ast.File)

	symbolTable := c.moduleSymbolTable()
	moduleCompiler := c.fork(modFile, name, symbolTable)
	moduleCompiler.moduleName = name
	if err := moduleCompiler.lowerDeclarations(f); err != nil {
		return nil, err
	}
	if err := c.validatePreOptimization(modFile, name, name, f, c.moduleSymbolTable()); err != nil {
		return nil, err
	}
	optimized, err := c.Optimize(f)
	if err != nil {
		return nil, err
	}

	if err := moduleCompiler.CompileNode(optimized); err != nil {
		return nil, err
	}
	if err := moduleCompiler.emitModuleValue(optimized); err != nil {
		return nil, err
	}
	if err := moduleCompiler.optimizeFunc(node); err != nil {
		return nil, err
	}

	t := moduleCompiler.Bytecode().MainFunction // a fresh proto, owned here: its Info is the module body's
	t.NumLocals = symbolTable.MaxSymbols()
	spec := name
	if imp, ok := node.(*expression.Import); ok {
		spec = imp.ModuleName
	}
	m := &sourceModule{path: name, name: name, spec: spec, body: *t, exports: moduleCompiler.exports}
	c.storeModule(name, m)
	return m, nil
}

// moduleFile answers the source file of the module name (file: its name in positions): one per program, shared by
// every compile of it (the compile of the AST as written and of the optimized one), so its positions — an enum's
// identity among them — are the same in each.
func (c *Compiler) moduleFile(name, file string, size int) *ast.SourceFile {
	if f, ok := c.moduleFiles[name]; ok && f.Size == size {
		return f
	}
	f := c.file.Set().AddFile(file, -1, size)
	c.moduleFiles[name] = f
	return f
}

func (c *Compiler) loadedModule(modulePath string) (*sourceModule, bool) {
	for c.parent != nil {
		c = c.parent
	}
	m, ok := c.compiledModules[modulePath]
	return m, ok
}

func (c *Compiler) storeModule(modulePath string, m *sourceModule) {
	for c.parent != nil {
		c = c.parent
	}
	m.slot = len(c.compiledModules)
	c.compiledModules[modulePath] = m
}

// moduleByKey answers the source module a module key names (sourceKey), as this compile compiled it; nil for a
// builtin module's key or a module not compiled here.
func (c *Compiler) moduleByKey(key string) *sourceModule {
	path, ok := sourcePath(key)
	if !ok {
		return nil
	}
	m, _ := c.loadedModule(path)
	return m
}

// moduleDisplay answers how a message names the module of a key: a builtin module's name, a source module's.
func (c *Compiler) moduleDisplay(key string) string {
	if m := c.moduleByKey(key); m != nil {
		return m.name
	}
	if _, ok := sourcePath(key); ok {
		return "?"
	}
	return key
}

// The refusals of an export statement.
const (
	exportFuncMsg    = "export not allowed inside function"
	moduleReturnMsg  = "a module's top level has no return: the import answers the module, with the names it exports"
	exportBlockMsg   = "export is written at a module's top level, not inside a block"
	exportValueMsg   = "export takes a name: a module answers the names it exports, never a value"
	exportTwiceMsg   = "'%s' is already exported"
	exportBuiltinMsg = "'%s' is a builtin function: export names what this module declares"
)

// compileExportStmt records the names an export statement exports: names declared at the module's top level
// before it — a value, a type alias, an enum — each once. It compiles to nothing: the module value is built at the
// end of the body (emitModuleValue). In the main script the same rules hold and the export has no effect (no import
// reads it), so a module file runs on its own too.
func (c *Compiler) compileExportStmt(node *statement.Export) error {
	switch {
	case c.scopeIndex != 0:
		return c.errorf(errs.KindMisplaced, node, "%s", exportFuncMsg)
	case c.symbolTable != c.fileTable:
		return c.errorf(errs.KindMisplaced, node, "%s", exportBlockMsg)
	case node.Value != nil:
		return c.errorHint(errs.KindInvalidExport, node.Value, c.exportValueHint(node.Value), "%s", exportValueMsg)
	}
	for _, id := range node.Names {
		name := id.String()
		if slices.ContainsFunc(c.exports, func(e *moduleExport) bool { return e.name == name }) {
			return c.errorf(errs.KindDuplicateName, id, exportTwiceMsg, name)
		}
		sym, _, ok := c.symbolTable.Lookup(name)
		if !ok {
			return c.unresolvedError(id, name)
		}
		if sym.Scope == ScopeBuiltin {
			return c.errorf(errs.KindInvalidExport, id, exportBuiltinMsg, name)
		}
		if sym.Module != nil {
			return c.errorf(errs.KindInvalidExport, id, moduleExportMsg, name)
		}
		e := &moduleExport{name: name}
		if sym.Scope == ScopeAlias {
			e.isType = true
			if sym.Enum != nil {
				e.enum, e.enumPos = sym.Enum, sym.EnumPos
			} else {
				e.alias = sym.AliasTypes
			}
		} else {
			e.fn = c.declaredFunction(name)
			e.constant = !e.fn && c.declaredConstant(name, sym)
		}
		c.exports = append(c.exports, e)
	}
	return nil
}

// declaredFunction reports whether name is declared at the file's top level by `name := func…` (the function
// literal written as its value).
func (c *Compiler) declaredFunction(name string) bool {
	if c.fileNode == nil {
		return false
	}
	for _, s := range c.fileNode.Stmts {
		a, ok := s.(*statement.Assign)
		if !ok || len(a.LHS) != len(a.RHS) {
			continue
		}
		for i, l := range a.LHS {
			id, ok := l.(*expression.Identifier)
			if t, isTarget := l.(*expression.UnpackTarget); isTarget {
				id, ok = t.Name, true
			}
			if ok && id.Name == name {
				_, fn := unparen(a.RHS[i]).(*expression.Function)
				return fn
			}
		}
	}
	return false
}

// declaredConstant reports whether the top-level name (its symbol sym) can never hold a function: its declared type
// holds none (no function kind, no host type, which may be callable), or it is untyped, declared at the file's top
// level with a value whose type the compiler knows and is no function, and never stored into after that.
func (c *Compiler) declaredConstant(name string, sym *Symbol) bool {
	noFunction := func(ts core.TypeSet) bool {
		if ts.Any {
			return false
		}
		for t := range 256 {
			if ts.AcceptsType(uint8(t)) && (core.IsFunctionKind(uint8(t)) || uint8(t) >= value.FirstUserDefinedType) {
				return false
			}
		}
		return true
	}
	if sym.Type != nil {
		return !sym.Rest && noFunction(*sym.Type)
	}
	if u := c.usage[name]; u == nil || u.writes > 1 { // every store counts, `++` and compound ones included
		return false
	}
	if c.fileNode == nil {
		return false
	}
	for _, s := range c.fileNode.Stmts {
		if ex, ok := s.(*statement.Export); ok && ex.Decl != nil {
			s = ex.Decl
		}
		a, ok := s.(*statement.Assign)
		if !ok || len(a.LHS) != len(a.RHS) || (a.Token != tokens.Define && !a.IsDeclaration()) {
			continue
		}
		for i, l := range a.LHS {
			if declaredName(l) == name {
				ts, known := c.staticType(a.RHS[i])
				return known && noFunction(ts)
			}
		}
	}
	return false
}

// exportValueHint is the hint of a value form, `export <value>`, given only where following it compiles. A record
// literal is rewritten field by field: a field whose value is the top-level name it is keyed by is exported by name
// (`export square, cube`), any other is declared under its key (`export area := …`) when that name is free in the
// file. A name in parentheses (`export (a)`) is the names form. Any other value is declared under the module's name
// when it is free. No hint when a field or the value has no such spelling.
func (c *Compiler) exportValueHint(v ast.Expression) string {
	if id, ok := unparen(v).(*expression.Identifier); ok {
		if c.declaredHere(id.Name) {
			return hint.Fit("export it by name: export " + id.Name)
		}
		return ""
	}
	if r, ok := v.(*composite.Record); ok {
		if len(r.Elements) == 0 {
			return ""
		}
		var names, decls []string
		for _, el := range r.Elements {
			k := el.Key
			if id, ok := unparen(el.Value).(*expression.Identifier); ok && id.Name == k && c.declaredHere(k) {
				names = append(names, k)
				continue
			}
			if !c.freeName(k) {
				return ""
			}
			decls = append(decls, "export "+k+" := "+el.Value.String())
		}
		if len(decls) == 0 {
			return hint.Fit("export the names it declares: export " + strings.Join(names, ", "))
		}
		stmts := decls
		if len(names) > 0 {
			stmts = append([]string{"export " + strings.Join(names, ", ")}, decls...)
		}
		if h := hint.Fit("export each field as a name: " + strings.Join(stmts, "; ")); h != "" {
			return h
		}
		if len(names) == 0 {
			return hint.Fit("export each field as a name: export " + r.Elements[0].Key + " := …")
		}
		return ""
	}
	name := c.moduleName
	if !c.freeName(name) {
		return ""
	}
	if _, ok := unparen(v).(*expression.Function); ok {
		if h := hint.Fit("export it under a name: export " + name + " := " + v.String()); h != "" {
			return h
		}
		return hint.Fit("export it under a name: export " + name + " := func(…) { … }")
	}
	if h := hint.Fit("export it under a name: export " + name + " := " + v.String()); h != "" {
		return h
	}
	return hint.Fit("export it under a name: export " + name + " := …")
}

// declaredHere reports whether name is declared at the module's top level, where an export statement is written,
// and no module name: `export name` exports it.
func (c *Compiler) declaredHere(name string) bool {
	sym, depth, ok := c.symbolTable.Lookup(name)
	return ok && depth == 0 && sym.Scope != ScopeBuiltin && sym.Module == nil
}

// freeName reports whether a top-level declaration `export name := …` added to the file compiles: name is a plain
// name, no builtin function's, and written nowhere in the file.
func (c *Compiler) freeName(name string) bool {
	if !isPlainName(name) {
		return false
	}
	if _, ok := c.symbolTable.ResolveBuiltin(name); ok {
		return false
	}
	_, used := c.usage[name]
	return !used
}

// isPlainName reports whether s is a name a declaration may take: an identifier, no keyword.
func isPlainName(s string) bool {
	if s == "" || s == "_" || token.Lookup(s) != tokens.Ident {
		return false
	}
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

// emitModuleValue ends a source module's body: the values it exports, each frozen, as the module value, which the
// body returns — what its import answers.
//
// A raise a top-level defer of the module recovers resumes here too (MakeModule's Op2 says where this code starts):
// the import answers the module with its exports as they stand.
func (c *Compiler) emitModuleValue(file ast.Node) error {
	n, start := 0, -1
	for _, e := range c.exports {
		if e.isType {
			continue
		}
		at, err := c.emit(file, NewLoadStaticString(c.addStaticString(e.name)))
		if err != nil {
			return err
		}
		if start < 0 {
			start = at
		}
		if err := c.CompileNode(&expression.Identifier{Name: e.name, NamePos: file.End()}); err != nil {
			return err
		}
		if _, err := c.emit(file, NewImmutable(true)); err != nil {
			return err
		}
		n++
	}
	at, err := c.emit(file, NewMakeRecord(2*n))
	if err != nil {
		return err
	}
	if start < 0 {
		start = at
	}
	if back := at + 1 - start; back > math.MaxUint16 {
		return c.errorf(errs.KindLimitExceeded, file, "module exports too many names: %d", n)
	} else if _, err := c.emit(file, NewMakeModule(c.addStaticString(c.moduleName), back)); err != nil {
		return err
	}
	_, err = c.emit(file, NewReturn(true))
	return err
}

// exportRoot answers the static name path a top-level declaration of a source module binds its value to: an
// exported name is rooted at the module's name (`geometry.area`), as an importer reads it.
func (c *Compiler) exportRoot(path string, op token.Token) string {
	if op != tokens.Define || c.moduleName == "" || c.symbolTable != c.fileTable || !c.exportNames[path] {
		return path
	}
	return c.moduleName + "." + path
}

// collectExportNames records the names a file's top-level export statements export (exportRoot).
func (c *Compiler) collectExportNames(f *ast.File) {
	c.exportNames = nil
	for _, s := range f.Stmts {
		if e, ok := s.(*statement.Export); ok {
			for _, id := range e.Names {
				if c.exportNames == nil {
					c.exportNames = make(map[string]bool)
				}
				c.exportNames[id.String()] = true
			}
		}
	}
}

// Module names. A module is a namespace, not a value: `m := import("x")` (or `module m = import("x")`) declares the
// module name m, and m — like `import("x")` written in place — is used only as the root of a read of the module's
// exports: `m.x`, `m.x(…)`, `m.(a, b)`, a destructuring `a, b := m`, the subset `m@("a", "b")` (a record). Every other
// use is a compile error, and so is a store into a module name or into a module; every name read is checked, for a
// builtin and a source module alike. The checks are made by a compile of the AST as written (checksLiterals), so the
// refusals are the same at every optimization level.

// moduleName is what the compiler knows of a module name: the module it names.
type moduleName struct {
	key  string // the module's key: a builtin module's name, a source module's sourceKey
	spec string // the import's name as the declaration writes it
}

// moduleOf answers the module e is as the root of a read: `import("x")` written in place (parenthesized or not) or a
// module name — its key and how a message names it (the module name as written, or the import's name); ok is false
// for anything else, and for an import that does not compile (its compile reports it).
func (c *Compiler) moduleOf(e ast.Expression) (key, display string, ok bool) {
	switch e := unparen(e).(type) {
	case *expression.Import:
		if key := c.importKey(e); key != "" {
			return key, e.ModuleName, true
		}
	case *expression.Identifier:
		if sym, _, found := c.symbolTable.Lookup(e.Name); found && sym.Module != nil {
			return sym.Module.key, e.Name, true
		}
	}
	return "", "", false
}

// isModule reports whether e is a module as the root of a read (moduleOf).
func (c *Compiler) isModule(e ast.Expression) bool {
	_, _, ok := c.moduleOf(e)
	return ok
}

// moduleExportNames answers the names of the values the module of key exports, sorted: a builtin module's functions
// and constants, a source module's exported values.
func (c *Compiler) moduleExportNames(key string) []string {
	if m := c.moduleByKey(key); m != nil {
		return m.names(false)
	}
	if def, ok := core.LookupModule(key); ok {
		return def.ExportNames()
	}
	return nil
}

// moduleExportsValue reports whether the module of key exports a value named name.
func (c *Compiler) moduleExportsValue(key, name string) bool {
	if m := c.moduleByKey(key); m != nil {
		e := m.export(name)
		return e != nil && !e.isType
	}
	def, ok := core.LookupModule(key)
	return ok && def.HasMember(name)
}

// The refusals of a module used outside a read, and of a store into one.
const (
	moduleUseMsg         = "module '%s' used outside a read"
	moduleAssignMsg      = "cannot assign to module '%s': a module name is bound once, by its import"
	moduleWriteMsg       = "module '%s' is read-only: nothing is assigned into a module"
	moduleExportMsg      = "module '%s' cannot be exported: a module is a namespace, not a value"
	moduleNoMemberMsg    = "module '%s' has no member '%s'"
	moduleAliasValueMsg  = "'%s' is a type alias of module '%s': it names a type where a declaration writes one (%s) and is no value"
	moduleNotCallableMsg = "module '%s' is not callable: a module answers the names it exports"
	moduleRestMsg        = "cannot destructure module '%s' with a rest target: a module cannot be narrowed"
	moduleSoftMsg        = "module '%s' has no soft reads: what a module exports is known when it compiles"
	moduleIndexMsg       = "module '%s' has no names computed at run time: an export is read by its name"
	moduleSubsetMsg      = "the subset of module '%s' takes the names it reads as string literals"
	moduleEnumPartMsg    = "'%s' is an enum of module '%s': an enum is no value, and %s reads values"
	moduleAliasPartMsg   = "'%s' is a type alias of module '%s': an alias is no value, and %s reads values"
	moduleNotFuncMsg     = "'%s' is a constant of module '%s', not a function"
)

// moduleUseError is the refusal of the module named display (of key) used at node outside a read. The hint, where
// following it compiles: for a value passed or stored (asValue), the record of what the module exports
// (`m@("a", "b")`) when it fits a hint.
func (c *Compiler) moduleUseError(node ast.Node, display, key string, asValue bool) error {
	h := ""
	if asValue {
		if names := c.moduleExportNames(key); len(names) > 0 {
			quoted := make([]string, len(names))
			for i, n := range names {
				quoted[i] = strconv.Quote(n)
			}
			h = hint.Fit("pass what it exports as a record: " + unparen(node.(ast.Expression)).String() + "@(" + strings.Join(quoted, ", ") + ")")
		}
	}
	return c.errorHint(errs.KindNotAValue, node, h, moduleUseMsg, display)
}

// parallelModuleError refuses an import in a parallel assignment (`m, j := import("math"), import("json")`): a
// module name is declared by an import of its own. The hint declares the first one on its own line when its target
// is a plain name.
func (c *Compiler) parallelModuleError(lhs, rhs []ast.Expression, op token.Token) error {
	if !c.checksLiterals() {
		return nil
	}
	for i, r := range rhs {
		imp, ok := unparen(r).(*expression.Import)
		if !ok || c.importKey(imp) == "" {
			continue
		}
		h := ""
		if id, ok := lhs[i].(*expression.Identifier); ok && op == tokens.Define && id.Name != "_" {
			h = hint.Fit("declare each module name on its own line: " + id.Name + " := " + unparen(r).String())
		}
		return c.errorHint(errs.KindNotAValue, r, h, moduleUseMsg, imp.ModuleName)
	}
	return nil
}

// moduleAliasError refuses `x := m`, a module name declared from another (rhs): a module is bound by its import, so
// the hint declares x from the import m was declared from.
func (c *Compiler) moduleAliasError(rhs ast.Expression, target string, op token.Token) error {
	id := unparen(rhs).(*expression.Identifier)
	sym, _, _ := c.symbolTable.Lookup(id.Name)
	h := ""
	if op == tokens.Define && sym.Module.spec != "" && isPlainName(target) {
		h = hint.Fit("import it under the new name: " + target + " := import(" + strconv.Quote(sym.Module.spec) + ")")
	}
	return c.errorHint(errs.KindNotAValue, rhs, h, moduleUseMsg, id.Name)
}

// moduleTargetError refuses a store into a module name or into a module, target the assignment's target (op its
// operator): `m = …`, `m += 1`, `m ?= …`, a destructuring target naming m, `m.x = 1`, `m[k] = 1`, `m.(a, b) = v`. A
// write into an export (`m.r.a = 1`) is the export's to refuse; a `:=` declares a new name (a shadow in an inner
// block; in the same block it is redeclared). Decided by a compile of the AST as written.
func (c *Compiler) moduleTargetError(target ast.Expression, op token.Token) error {
	if !c.checksLiterals() {
		return nil
	}
	if t, ok := target.(*expression.UnpackTarget); ok {
		target = t.Name
	}
	var recv ast.Expression // the container the target writes into: a part of it, or none for a plain name
	switch t := unparen(target).(type) {
	case *expression.Identifier:
		sym, _, ok := c.symbolTable.Lookup(t.Name)
		if ok && sym.Module != nil && op != tokens.Define {
			return c.errorf(errs.KindInvalidAssignmentTarget, target, moduleAssignMsg, t.Name)
		}
		return nil
	case *expression.Selector:
		recv = t.Expr
	case *expression.Index:
		recv = t.Expr
	case *expression.IndexList:
		recv = t.Expr
	case *expression.NameList:
		recv = t.Expr
	default:
		return nil
	}
	if _, display, ok := c.moduleOf(recv); ok {
		return c.errorf(errs.KindNotAssignable, target, moduleWriteMsg, display)
	}
	return nil
}

// moduleWorldCallMsg is the refusal of a world module's function called in a source module's top-level code (not
// inside a function literal): the module's initialisation would reach the world (D-20). A call that reaches one
// indirectly is refused when it runs (core's worldFunction).
const moduleWorldCallMsg = "module '%s' calls %s.%s at its top level: initialising a module has no world effects"

// moduleStateMsg is the refusal of a store into a module-scope variable from a function of a source module: a
// module holds nothing that changes (D-19).
const moduleStateMsg = "cannot assign to module-scope '%s' inside a function: a module holds nothing that changes"

// moduleStateError refuses a store, from inside a function of a source module, into a variable the module declares
// outside every function (its top level, a block of it): `count += 1`, `count = 0`, `count ?= 1`, `count++`, a
// destructuring target naming it. Writing a part of its value (`table[k] = v`) is no store into the variable: it works
// while the module initialises, and raises after, when the module's values are frozen. The main script is no module.
// Decided by a compile of the AST as written.
func (c *Compiler) moduleStateError(target ast.Expression, op token.Token) error {
	if !c.checksLiterals() || c.moduleName == "" || c.fileTable == nil || op == tokens.Define {
		return nil
	}
	if t, ok := target.(*expression.UnpackTarget); ok {
		if t.DeclaredType() {
			return nil // a typed declaration declares the name here
		}
		target = t.Name
	}
	id, ok := unparen(target).(*expression.Identifier)
	if !ok || id.Name == "_" || functionTable(c.symbolTable) == c.fileTable {
		return nil
	}
	for s := c.symbolTable; s != nil; s = s.parent {
		sym, ok := s.store[id.Name]
		if !ok || sym.Scope == ScopeFree {
			continue // a function's record of a captured variable: the variable is declared further out
		}
		if sym.Scope == ScopeLocal && functionTable(s) == c.fileTable {
			return c.errorf(errs.KindInvalidAssignmentTarget, target, moduleStateMsg, id.Name)
		}
		return nil
	}
	return nil
}

// worldCallHint is the hint of a world call in a module's top-level code.
const worldCallHint = "call it from a function the importer calls"

// worldNameCallError refuses a call, in a source module's top-level code, through a name bound directly to a world
// module's function (worldBinding): `print := import("io").print; print("x")`. Decided by a compile of the AST as
// written; a call through anything else the compiler cannot follow is refused when it runs (core's worldFunction).
func (c *Compiler) worldNameCallError(fn ast.Expression) error {
	if !c.checksLiterals() || c.moduleName == "" || c.fileTable == nil || functionTable(c.symbolTable) != c.fileTable {
		return nil
	}
	id, ok := unparen(fn).(*expression.Identifier)
	if !ok {
		return nil
	}
	for s := c.symbolTable; s != c.fileTable; s = s.parent {
		if _, ok := s.store[id.Name]; ok {
			return nil // a block's own name
		}
	}
	if sym, ok := c.fileTable.store[id.Name]; !ok || sym.Scope != ScopeLocal {
		return nil
	}
	module, name, ok := c.worldBinding(id.Name)
	if !ok {
		return nil
	}
	return c.errorHint(errs.KindModuleWorldEffect, id, hint.Fit(worldCallHint), moduleWorldCallMsg, c.moduleName, module, name)
}

// worldBinding answers the world module and function a top-level name of the file is bound to when it is declared
// once, by a declaration whose value is that function read through a module — `p := io.print`, `p :=
// import("io").print`, `print, x := io` (by name), `p, w := io.(print, write)` (a name list) — and never stored into
// again; false otherwise.
func (c *Compiler) worldBinding(name string) (module, fn string, ok bool) {
	if c.fileNode == nil {
		return "", "", false
	}
	if u := c.usage[name]; u == nil || u.writes != 1 {
		return "", "", false
	}
	world := func(recv ast.Expression, f string) (string, string, bool) {
		key, _, isModule := c.moduleOf(recv)
		if !isModule {
			return "", "", false
		}
		def, builtin := core.LookupModule(key)
		if !builtin || def.Pure || !def.IsFunction(f) {
			return "", "", false
		}
		return def.Name, f, true
	}
	for _, s := range c.fileNode.Stmts {
		if ex, isExport := s.(*statement.Export); isExport && ex.Decl != nil {
			s = ex.Decl
		}
		a, isAssign := s.(*statement.Assign)
		if !isAssign || a.Token != tokens.Define {
			continue
		}
		for i, l := range a.LHS {
			if declaredName(l) != name {
				continue
			}
			switch {
			case len(a.LHS) == len(a.RHS):
				if sel, isSel := unparen(a.RHS[i]).(*expression.Selector); isSel && !sel.Soft {
					if str, isStr := sel.Sel.(*scalar.String); isStr {
						return world(sel.Expr, str.Value)
					}
				}
			case len(a.RHS) == 1:
				switch r := unparen(a.RHS[0]).(type) {
				case *expression.NameList:
					if len(r.Names) == len(a.LHS) && !r.Names[i].Soft {
						return world(r.Expr, r.Names[i].Name)
					}
				default:
					return world(r, name)
				}
			}
			return "", "", false
		}
	}
	return "", "", false
}

// functionTable answers the table of the function scope t belongs to: t itself, or the one its blocks are in.
func functionTable(t *SymbolTable) *SymbolTable {
	for t != nil && t.block {
		t = t.parent
	}
	return t
}

// checkModuleRead refuses `recv.name` (soft: `recv.?name`) where recv is a module (moduleOf) and name no value it
// exports: a soft read, a name it does not export (hinted as the runtime's miss of a builtin module is, or with the
// source module's exports close to it), or a type alias it exports (no value). A module's enum is the enum forms'
// (enumNamed), checked before. call says the read is called (`m.name(…)`), index that it is one of several
// (`m.(a, b)`, the subset, a destructuring).
func (c *Compiler) checkModuleRead(at ast.Node, recv ast.Expression, name string, soft, call bool, list string) error {
	if !c.checksLiterals() {
		return nil
	}
	key, display, ok := c.moduleOf(recv)
	if !ok {
		return nil
	}
	index := list != ""
	if soft {
		h := ""
		if c.moduleExportsValue(key, name) && !index {
			h = hint.Fit("drop the '?': " + unparen(recv).String() + "." + name)
		}
		return c.errorHint(errs.KindNotAValue, at, h, moduleSoftMsg, display)
	}
	if index { // `g.(status, area)`, `cal@("month")`: an enum or an alias is no value, and the list reads values
		if _, ok := c.lookupModuleEnum(key, name); ok {
			return c.errorf(errs.KindNotAValue, at, moduleEnumPartMsg, name, c.moduleDisplay(key), list)
		}
	}
	if m := c.moduleByKey(key); m != nil {
		e := m.export(name)
		switch {
		case index && e != nil && e.isType && e.enum == nil:
			return c.errorf(errs.KindNotAValue, at, moduleAliasPartMsg, name, m.name, list)
		case e == nil:
			h := ""
			if hint.Quotable(name) {
				h = hint.DidYouMean(name, m.names(false))
			}
			return c.errorHint(errs.KindUnknownMember, at, h, moduleNoMemberMsg, m.name, name)
		case e.isType && e.enum == nil:
			return c.errorf(errs.KindNotAValue, at, moduleAliasValueMsg, name, m.name, c.moduleTypeSpelling(recv, name))
		case call && e.constant:
			return c.errorf(errs.KindNotCallable, at, moduleNotFuncMsg, name, m.name)
		}
		return nil
	}
	def, ok := core.LookupModule(key)
	if ok && call && def.HasMember(name) && !def.IsFunction(name) {
		return c.errorf(errs.KindNotCallable, at, moduleNotFuncMsg, name, def.Name)
	}
	if ok && call && !def.Pure && def.IsFunction(name) && c.moduleName != "" && functionTable(c.symbolTable) == c.fileTable {
		// io.print("x") in a module's top-level code: initialising a module has no world effects
		return c.errorHint(errs.KindModuleWorldEffect, at, hint.Fit(worldCallHint), moduleWorldCallMsg, c.moduleName, def.Name, name)
	}
	if !ok || def.HasMember(name) {
		return nil
	}
	return c.errorHint(errs.KindUnknownMember, at, def.MissHint(name, call, index), moduleNoMemberMsg, def.Name, name)
}

// moduleTypeSpelling answers how a message writes a declaration of the type own of the source module recv reads:
// through recv when it is a module name (`g.shape x = …`), else through a module name to declare — a type is written
// through one only.
func (c *Compiler) moduleTypeSpelling(recv ast.Expression, own string) string {
	if id, ok := unparen(recv).(*expression.Identifier); ok {
		return id.Name + "." + own + " x = …"
	}
	spec := "…"
	if imp, ok := unparen(recv).(*expression.Import); ok {
		spec = imp.ModuleName
	}
	return "through a module name: m := import(" + strconv.Quote(spec) + "); m." + own + " x = …"
}

// checkModuleCall refuses a call of a module (`m(2)`): a module is no function. When a source module exports
// exactly one function, the hint calls it through the module as written (`m.double(…)`).
func (c *Compiler) checkModuleCall(fn ast.Expression) error {
	if !c.checksLiterals() {
		return nil
	}
	key, display, ok := c.moduleOf(fn)
	if !ok {
		return nil
	}
	h := ""
	if m := c.moduleByKey(key); m != nil {
		var fns []string
		for _, e := range m.exports {
			if e.fn {
				fns = append(fns, e.name)
			}
		}
		if len(fns) == 1 {
			h = hint.Fit("call the function it exports: " + unparen(fn).String() + "." + fns[0] + "(…)")
		}
	}
	return c.errorHint(errs.KindNotCallable, fn, h, moduleNotCallableMsg, display)
}

// checkModuleIndex refuses `m[k]` and the key list `m[k1, k2]` of a module: a module has no names computed at run
// time. When every key is a string literal naming an export, the hint writes the read by name (`m.pi`, `m.(a, b)`).
func (c *Compiler) checkModuleIndex(at ast.Node, recv ast.Expression, keys []ast.Expression) error {
	if !c.checksLiterals() {
		return nil
	}
	key, display, ok := c.moduleOf(recv)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		s, ok := k.(*scalar.String)
		if !ok || !isPlainName(s.Value) || !c.moduleExportsValue(key, s.Value) {
			names = nil
			break
		}
		names = append(names, s.Value)
	}
	h := ""
	switch {
	case len(names) == 1 && len(keys) == 1:
		h = hint.Fit("read it by name: " + unparen(recv).String() + "." + names[0])
	case len(names) > 1:
		h = hint.Fit("read them by name: " + unparen(recv).String() + ".(" + strings.Join(names, ", ") + ")")
	}
	return c.errorHint(errs.KindNotAValue, at, h, moduleIndexMsg, display)
}

// checkModuleSubset checks the subset `m@("a", "b")` of a module: every key a string literal naming a value the
// module exports, none soft.
func (c *Compiler) checkModuleSubset(node *expression.IndexList) error {
	if !c.checksLiterals() {
		return nil
	}
	_, display, ok := c.moduleOf(node.Expr)
	if !ok {
		return nil
	}
	for _, it := range node.Items {
		s, ok := it.Key.(*scalar.String)
		if !ok {
			return c.errorf(errs.KindNotAValue, it.Key, moduleSubsetMsg, display)
		}
		if err := c.checkModuleRead(it.Key, node.Expr, s.Value, it.Soft, false, "a subset"); err != nil {
			return err
		}
	}
	return nil
}

// checkModuleTargets checks a destructuring of a module, rhs, by the targets (lhs as written): each a name the module
// exports as a value — no rest, no soft target, no enum or type alias.
func (c *Compiler) checkModuleTargets(lhs []ast.Expression, targets []core.UnpackTarget, rhs ast.Expression) error {
	if !c.checksLiterals() {
		return nil
	}
	module, written, ok := c.moduleOf(rhs)
	if !ok {
		return nil
	}
	display := written // a use refusal names the module as written; a name's refusal, the module itself
	if m := c.moduleByKey(module); m != nil {
		display = m.name
	} else if def, ok := core.LookupModule(module); ok {
		display = def.Name
	}
	for i, t := range targets {
		switch {
		case t.Name == "":
			continue
		case t.Kind == core.UnpackRest:
			return c.errorf(errs.KindInvalidUnpackType, lhs[i], moduleRestMsg, written)
		case t.Soft:
			h := ""
			if c.moduleExportsValue(module, t.Name) {
				h = hint.Fit("drop the '?': " + t.Name)
			}
			return c.errorHint(errs.KindNotAValue, lhs[i], h, moduleSoftMsg, written)
		}
		if _, ok := c.lookupModuleEnum(module, t.Name); ok { // `month, weekday := import("calendar")`: an enum is no value
			return c.errorHint(errs.KindNotAValue, lhs[i], c.moduleEnumHint(module, t.Name, ""), moduleEnumTargetMsg, t.Name, display)
		}
		if m := c.moduleByKey(module); m != nil {
			e := m.export(t.Name)
			switch {
			case e != nil && e.isType: // `shape, area := import("geometry")`: an alias is no value
				// dropping the target keeps a destructuring only when two values remain
				values := 0
				for _, o := range targets {
					if o.Name != "" && (m.export(o.Name) == nil || !m.export(o.Name).isType) {
						values++
					}
				}
				h := ""
				if ref, _ := c.moduleEnumRef(module); ref != "" && values >= 2 {
					h = hint.Fit("drop " + t.Name + " and write the type through the module: " + ref + "." + t.Name + " x = …")
				}
				return c.errorHint(errs.KindNotAValue, lhs[i], h, moduleAliasTargetMsg, t.Name, m.name)
			case e == nil:
				h := ""
				if hint.Quotable(t.Name) {
					h = hint.DidYouMean(t.Name, m.names(false))
				}
				return c.errorHint(errs.KindUnknownMember, lhs[i], h, moduleNoMemberMsg, m.name, t.Name)
			}
			continue
		}
		if def, ok := core.LookupModule(module); ok && !def.HasMember(t.Name) {
			h := removedModuleTargetHint(def.Name, t.Name)
			if h == "" {
				h = def.MissHint(t.Name, false, false)
			}
			return c.errorHint(errs.KindUnknownMember, lhs[i], h, moduleNoMemberMsg, def.Name, t.Name)
		}
	}
	return nil
}

// The refusal of a type written through a module name (`geo.shape`).
const moduleNoTypeMsg = "module '%s' exports no type '%s'"

// moduleTypeDecl is a declaration of a name as written, seen by the type positions after it: visible from end to
// scopeEnd (aliasScope's rule; a parameter or a header variable over its function or statement). imp is the import
// of a module name (`geo := import("geometry")`, `module geo = import("geometry")`); nil for any other declaration
// of a name a module name has, which shadows it where it is visible.
type moduleTypeDecl struct {
	name     string
	imp      *expression.Import
	end      core.Pos
	scopeEnd core.Pos
	base     int
}

// collectModuleDecls records on sc the names node's statements declare: the module names a type position may name,
// and every other declaration, which may shadow one.
func collectModuleDecls(sc *aliasScope, stmts []ast.Statement, end core.Pos) {
	for _, s := range stmts {
		a, ok := s.(*statement.Assign)
		if !ok || (a.Token != tokens.Define && !a.IsDeclaration()) {
			continue
		}
		if len(a.LHS) == 1 && len(a.RHS) == 1 {
			if imp, ok := unparen(a.RHS[0]).(*expression.Import); ok {
				if name := declaredName(a.LHS[0]); name != "" {
					sc.mods = append(sc.mods, moduleTypeDecl{name, imp, a.End(), end, sc.fileBase(a.Pos())})
				}
				continue
			}
		}
		for _, l := range a.LHS {
			if name := declaredName(l); name != "" {
				sc.shadows = append(sc.shadows, moduleTypeDecl{name, nil, a.End(), end, sc.fileBase(a.Pos())})
			}
		}
	}
}

// declaredName answers the name a declaration target declares, "" for none (`_`, a part).
func declaredName(e ast.Expression) string {
	name := ""
	switch t := e.(type) {
	case *expression.Identifier:
		name = t.Name
	case *expression.UnpackTarget:
		name = t.Name.Name
	}
	if name == "_" {
		return ""
	}
	return name
}

// collectHeaderShadows records the names a statement's header declares — an `if` or a `for` init, a for-in's
// variables — visible over the statement.
func collectHeaderShadows(sc *aliasScope, s ast.Statement) {
	add := func(name string) {
		if name != "" && name != "_" {
			sc.shadows = append(sc.shadows, moduleTypeDecl{name, nil, s.Pos(), s.End(), sc.fileBase(s.Pos())})
		}
	}
	var init ast.Statement
	switch t := s.(type) {
	case *statement.If:
		init = t.Init
	case *statement.For:
		init = t.Init
	case *statement.ForIn:
		for _, id := range []ast.Identifier{t.Key, t.Value} {
			if id, ok := id.(*expression.Identifier); ok {
				add(id.Name)
			}
		}
	}
	if a, ok := init.(*statement.Assign); ok && (a.Token == tokens.Define || a.IsDeclaration()) {
		for _, l := range a.LHS {
			add(declaredName(l))
		}
	}
}

// collectFuncShadows records a function literal's parameters and named results, visible over the function, its
// header included.
func collectFuncShadows(sc *aliasScope, fn *expression.Function) {
	add := func(id *expression.Identifier) {
		if id != nil && id.Name != "" && id.Name != "_" {
			sc.shadows = append(sc.shadows, moduleTypeDecl{id.Name, nil, fn.Pos(), fn.End(), sc.fileBase(fn.Pos())})
		}
	}
	if fn.Type.Params != nil {
		for _, id := range fn.Type.Params.List {
			add(id)
		}
	}
	for _, r := range fn.Type.Results {
		add(r.Name)
	}
}

// moduleType resolves the dotted type name n written through a module name (`geo.shape`) to the types it names
// — an alias's types, or the enum — at n's position; handled is false for a name no module name visible there
// heads (a module-owned type, `fs.file`; a builtin module's enum, `calendar.month`).
func (c *Compiler) moduleType(sc *aliasScope, n ast.TypeName) (names []ast.TypeName, handled bool, err error) {
	head, own, ok := strings.Cut(n.Name, ".")
	if !ok || strings.Contains(own, ".") {
		return nil, false, nil
	}
	if _, known := core.LookupTypeName(n.Name); known {
		return nil, false, nil
	}
	// the innermost declaration of the head visible here: a module name, or another name that shadows it
	var decl *moduleTypeDecl
	for _, list := range [][]moduleTypeDecl{sc.mods, sc.shadows} {
		for i := range list {
			d := &list[i]
			if d.name != head {
				continue
			}
			if q, ok := sc.project(n.NamePos, d.base); ok && d.end <= q && q < d.scopeEnd && (decl == nil || d.end > decl.end) {
				decl = d
			}
		}
	}
	if decl == nil || decl.imp == nil {
		return nil, false, nil
	}
	if _, builtin := core.LookupModule(decl.imp.ModuleName); builtin {
		return nil, false, nil // a builtin module's enum is written by its module's name (calendar.month)
	}
	node := typeNameNode{n}
	m, err := c.loadSourceModule(decl.imp)
	if err != nil {
		return nil, true, err
	}
	e := m.export(own)
	if e == nil || !e.isType {
		h := ""
		if hint.Quotable(own) {
			h = hint.DidYouMean(own, m.names(true))
		}
		return nil, true, c.errorHint(errs.KindUnknownType, node, h, moduleNoTypeMsg, m.name, own)
	}
	if e.enum != nil {
		return []ast.TypeName{{Name: n.Name, NamePos: n.NamePos, NameEnd: n.NameEnd, Enum: e.enumPos}}, true, nil
	}
	for _, t := range e.alias {
		names = append(names, ast.TypeName{Name: t.Name, NamePos: n.NamePos, NameEnd: n.NameEnd, Enum: t.Enum})
	}
	return names, true, nil
}
