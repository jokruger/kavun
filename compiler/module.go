package compiler

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/parser"
)

// Source modules. A module written in Kavun — a file (EnableFileImport) or a source the embedder adds
// (AddCustomModule) — is compiled once per program, with its importer: its body is a function whose end builds the
// module value (MAKE_MODULE) from the names it exports. `import` always answers a module; the module's exports are
// its members (`m.foo`, `foo := import("mod").foo`, `foo, bar := import("mod")`, `import("mod").(foo, bar)`).
//
// Its exports are known at compile time (sourceModule), so the compiler checks a read of one through a module it
// sees — the import written in place, or a module variable never stored into (staticModule) — and resolves the
// module's exported types: a type alias or an enum, written through the module variable in type position
// (`geo.shape x = 3`, `x is geo.status`) and, for an enum, its forms (`geo.status.pending`, `geo.status(s)`, …) as
// a builtin module's enum is (enum.go).
//
// Every compile of a program compiles a module from one parse position: the file of a module is shared by the
// compile of the AST as written and the compile of the optimized one (moduleFile), so a type position resolved by
// one names the enum declaration (its position) the other declares too.

// sourceModule is what a compile knows of a source module it compiled: its body and its exports.
type sourceModule struct {
	path    string // the cache key: the file path, or the custom module's name
	name    string // the module's name: the custom module's key, or the file's stem
	spec    string // the import's name as first written: what a hint's import writes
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
// (moduleVar.module, moduleForms): no builtin module's name starts with it.
const sourceKeyPrefix = "\x00"

// sourceKey answers the key of the source module at path.
func sourceKey(path string) string { return sourceKeyPrefix + path }

// sourcePath answers the path a module key names, false for a builtin module's key.
func sourcePath(key string) (string, bool) {
	return strings.CutPrefix(key, sourceKeyPrefix)
}

// loadSourceModule answers the source module node imports, compiling it first when this compile has not: a custom
// module (the embedder's), else a file when file import is enabled; a name neither is refused.
func (c *Compiler) loadSourceModule(node *expression.Import) (*sourceModule, error) {
	if src, ok := c.customModules[node.ModuleName]; ok {
		return c.compileModule(node, node.ModuleName, node.ModuleName, src, true) // named by the embedder's key
	}
	if !c.allowFileImport {
		return nil, c.moduleNotFoundError(node, node.ModuleName, fmt.Sprintf("module '%s' not found", node.ModuleName))
	}
	moduleName := node.ModuleName
	modulePath, moduleSrc, err := c.readModuleFile(moduleName)
	switch {
	case errors.Is(err, errOutsideImportDir):
		return nil, c.errorf(node, "module '%s' is outside the import directory", moduleName)
	case errors.Is(err, errModuleFileRead):
		return nil, c.errorf(node, "%s", err.Error()) // "module file read error: …"
	case err != nil:
		return nil, c.moduleNotFoundError(node, moduleName, "module file path error: "+err.Error())
	}
	return c.compileModule(node, modulePath, fileStem(modulePath), moduleSrc, true)
}

// compileModule compiles the source module at modulePath (named moduleName: its value's name, the root of its
// exported functions' names and its body's name) once per compile, and answers it.
func (c *Compiler) compileModule(node ast.Node, modulePath, moduleName string, src []byte, isFile bool) (*sourceModule, error) {
	if err := c.checkCyclicImports(node, modulePath); err != nil {
		return nil, err
	}
	if m, ok := c.loadedModule(modulePath); ok {
		return m, nil
	}

	modFile := c.moduleFile(modulePath, len(src))
	p := parser.NewParser(modFile, src, nil)
	f, err := p.ParseFile()
	if err != nil {
		return nil, err
	}
	f, _ = desugarPlaceholders(f).(*ast.File)

	symbolTable := c.moduleSymbolTable()
	moduleCompiler := c.fork(modFile, modulePath, symbolTable, isFile)
	moduleCompiler.moduleName = moduleName
	if err := moduleCompiler.lowerDeclarations(f); err != nil {
		return nil, err
	}
	if err := c.validatePreOptimization(modFile, modulePath, moduleName, f, c.moduleSymbolTable(), isFile); err != nil {
		return nil, err
	}
	file, err := c.Optimize(f)
	if err != nil {
		return nil, err
	}

	if err := moduleCompiler.CompileNode(file); err != nil {
		return nil, err
	}
	if err := moduleCompiler.emitModuleValue(file); err != nil {
		return nil, err
	}
	if err := moduleCompiler.optimizeFunc(node); err != nil {
		return nil, err
	}

	t := moduleCompiler.Bytecode().MainFunction // a fresh proto, owned here: its Info is the module body's
	t.NumLocals = symbolTable.MaxSymbols()
	spec := moduleName
	if imp, ok := node.(*expression.Import); ok {
		spec = imp.ModuleName
	}
	m := &sourceModule{path: modulePath, name: moduleName, spec: spec, body: *t, exports: moduleCompiler.exports}
	c.storeModule(modulePath, m)
	return m, nil
}

// moduleFile answers the source file of the module at modulePath: one per program, shared by every compile of it
// (the compile of the AST as written and of the optimized one), so its positions — an enum's identity among them —
// are the same in each.
func (c *Compiler) moduleFile(modulePath string, size int) *ast.SourceFile {
	if f, ok := c.moduleFiles[modulePath]; ok && f.Size == size {
		return f
	}
	f := c.file.Set().AddFile(modulePath, -1, size)
	c.moduleFiles[modulePath] = f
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
	exportFuncMsg      = "export not allowed inside function"
	moduleReturnMsg    = "a module's top level has no return: the import answers the module, with the names it exports"
	exportBlockMsg     = "export is written at a module's top level, not inside a block"
	exportValueMsg     = "export takes a name: a module answers the names it exports, never a value"
	exportTwiceMsg     = "'%s' is already exported"
	exportUniversalMsg = "'%s' is a member of every module: an exported name takes a name of its own"
	exportBuiltinMsg   = "'%s' is a builtin function: export names what this module declares"
)

// compileExportStmt records the names an export statement exports: names declared at the module's top level
// before it — a value, a type alias, an enum — each once. It compiles to nothing: the module value is built at the
// end of the body (emitModuleValue). In the main script the same rules hold and the export has no effect (no import
// reads it), so a module file runs on its own too.
func (c *Compiler) compileExportStmt(node *statement.Export) error {
	switch {
	case c.scopeIndex != 0:
		return c.errorf(node, "%s", exportFuncMsg)
	case c.symbolTable != c.fileTable:
		return c.errorf(node, "%s", exportBlockMsg)
	case node.Value != nil:
		return c.errorHint(node.Value, c.exportValueHint(node.Value), "%s", exportValueMsg)
	}
	for _, id := range node.Names {
		name := id.String()
		if slices.ContainsFunc(c.exports, func(e *moduleExport) bool { return e.name == name }) {
			return c.errorf(id, exportTwiceMsg, name)
		}
		if core.IsModuleUniversalMember(name) {
			return c.errorf(id, exportUniversalMsg, name)
		}
		sym, _, ok := c.symbolTable.Lookup(name)
		if !ok {
			return c.unresolvedError(id, name)
		}
		if sym.Scope == ScopeBuiltin {
			return c.errorf(id, exportBuiltinMsg, name)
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

// declaredHere reports whether name is declared at the module's top level, where an export statement is written:
// `export name` exports it.
func (c *Compiler) declaredHere(name string) bool {
	sym, depth, ok := c.symbolTable.Lookup(name)
	return ok && depth == 0 && sym.Scope != ScopeBuiltin && !core.IsModuleUniversalMember(name)
}

// freeName reports whether a top-level declaration `export name := …` added to the file compiles: name is a plain
// name, no member every module answers, no builtin function's, and written nowhere in the file.
func (c *Compiler) freeName(name string) bool {
	if !isPlainName(name) || core.IsModuleUniversalMember(name) {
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
		return c.errorf(file, "module exports too many names: %d", n)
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

// seenSourceModule answers the source module recv is in the source as written — the import written in place, or a
// module variable of one not stored into before — for the checks of a read of its exports (a refusal through a
// variable stands only if the variable is stored into nowhere: moduleRefusal); nil for anything else, and in the
// compile of an optimized AST (the compile of the AST as written decides every refusal).
func (c *Compiler) seenSourceModule(recv ast.Expression) *sourceModule {
	if !c.checksLiterals() {
		return nil
	}
	if imp, ok := unparen(recv).(*expression.Import); ok {
		if _, builtin := core.LookupModule(imp.ModuleName); builtin || imp.ModuleName == "" {
			return nil
		}
		m, err := c.loadSourceModule(imp)
		if err != nil {
			return nil // the compile of the import reports it
		}
		return m
	}
	if mv := c.moduleVarOf(recv); mv != nil && !mv.written {
		return c.moduleByKey(mv.module)
	}
	return nil
}

// The refusals of a read of a source module's exports.
const (
	moduleNoMemberMsg    = "module '%s' has no member '%s'"
	moduleAliasValueMsg  = "'%s' is a type alias of module '%s': it names a type where a declaration writes one (%s) and is no value"
	moduleNotCallableMsg = "module '%s' is not callable: a module answers the names it exports"
	moduleRestMsg        = "cannot destructure module '%s' with a rest target: a module cannot be narrowed"
)

// checkModuleRead refuses `recv.name` (soft: `recv.?name`, never refused) where recv is a source module the
// compiler sees and name no value it exports: a name it does not export (hinted with its exports close to it), or
// a type alias it exports (no value). An enum is the enum forms' (enumNamed), checked before.
func (c *Compiler) checkModuleRead(at ast.Node, recv ast.Expression, name string, soft bool) error {
	if soft {
		return nil
	}
	m := c.seenSourceModule(recv)
	if m == nil || core.IsModuleUniversalMember(name) {
		return nil
	}
	e := m.export(name)
	switch {
	case e == nil:
		h := ""
		if hint.Quotable(name) {
			h = hint.DidYouMean(name, m.names(false))
		}
		return c.moduleRefusal(recv, c.errorHint(at, h, moduleNoMemberMsg, m.name, name))
	case e.isType && e.enum == nil:
		return c.moduleRefusal(recv, c.errorf(at, moduleAliasValueMsg, name, m.name, c.moduleTypeSpelling(recv, name)))
	}
	return nil
}

// moduleTypeSpelling answers how a message writes a declaration of the type own of the source module recv reads: through
// recv when it is a module variable (`g.shape x = …`), else through a module variable to declare — a type is written
// through one only.
func (c *Compiler) moduleTypeSpelling(recv ast.Expression, own string) string {
	if c.moduleVarOf(recv) != nil {
		return unparen(recv).String() + "." + own + " x = …"
	}
	spec := "…"
	if imp, ok := unparen(recv).(*expression.Import); ok {
		spec = imp.ModuleName
	}
	return "through a module variable: m := import(" + strconv.Quote(spec) + "); m." + own + " x = …"
}

// moduleRefusal answers err, a refusal of a read of recv's exports: at once for the import written in place; for a
// read through a module variable it is held until the end of the file (flushModuleRefusals) and dropped when the
// variable is stored into anywhere — before the read or after it, a loop or a closure may run the read on the
// value stored.
func (c *Compiler) moduleRefusal(recv ast.Expression, err error) error {
	mv := c.moduleVarOf(recv)
	if mv == nil {
		return err
	}
	if mv.refusal == nil {
		mv.refusal = err
		c.moduleRefusals = append(c.moduleRefusals, mv)
	}
	return nil
}

// flushModuleRefusals answers the first refusal held for a module variable never stored into (moduleRefusal).
func (c *Compiler) flushModuleRefusals() error {
	refusals := c.moduleRefusals
	c.moduleRefusals = nil
	for _, mv := range refusals {
		if !mv.written {
			return mv.refusal
		}
	}
	return nil
}

// checkModuleCall refuses a call of a source module the compiler sees (`m(2)`): a module is no function. When it
// exports exactly one function, the hint calls it through the module as written (`m.double(…)`).
func (c *Compiler) checkModuleCall(fn ast.Expression) error {
	m := c.seenSourceModule(fn)
	if m == nil {
		return nil
	}
	var fns []string
	for _, e := range m.exports {
		if e.fn {
			fns = append(fns, e.name)
		}
	}
	h := ""
	if len(fns) == 1 {
		h = hint.Fit("call the function it exports: " + unparen(fn).String() + "." + fns[0] + "(…)")
	}
	return c.moduleRefusal(fn, c.errorHint(fn, h, moduleNotCallableMsg, m.name))
}

// The refusals of a type written through a module variable (`geo.shape x`).
const (
	moduleNoTypeMsg       = "module '%s' exports no type '%s'"
	moduleTypeReassignMsg = "'%s' is assigned again: a module's type is written only through a module variable declared once and never assigned"
)

// moduleTypeDecl is a declaration of a module variable as written, `geo := import("geometry")` (or `module geo =
// import("geometry")`), seen by the type positions after it: visible from the end of its statement to the end of
// the block holding it (aliasScope's rule).
type moduleTypeDecl struct {
	name     string
	imp      *expression.Import
	end      core.Pos
	scopeEnd core.Pos
	base     int
}

// collectModuleDecls records on sc the module variables of node's statements a type position may name.
func collectModuleDecls(sc *aliasScope, stmts []ast.Statement, end core.Pos) {
	for _, s := range stmts {
		a, ok := s.(*statement.Assign)
		if !ok || len(a.LHS) != 1 || len(a.RHS) != 1 || (a.Token != tokens.Define && !a.IsDeclaration()) {
			continue
		}
		imp, ok := unparen(a.RHS[0]).(*expression.Import)
		if !ok {
			continue
		}
		name := ""
		switch t := a.LHS[0].(type) {
		case *expression.Identifier:
			name = t.Name
		case *expression.UnpackTarget:
			if !t.IsRest() && !t.Soft {
				name = t.Name.Name
			}
		}
		if name != "" && name != "_" {
			sc.mods = append(sc.mods, moduleTypeDecl{name, imp, a.End(), end, sc.fileBase(a.Pos())})
		}
	}
}

// moduleType resolves the dotted type name n written through a module variable (`geo.shape`) to the types it names
// — an alias's types, or the enum — at n's position; handled is false for a name no module variable visible there
// heads (a module-owned type, `fs.file`; a builtin module's enum, `calendar.month`).
func (c *Compiler) moduleType(sc *aliasScope, n ast.TypeName) (names []ast.TypeName, handled bool, err error) {
	head, own, ok := strings.Cut(n.Name, ".")
	if !ok || strings.Contains(own, ".") {
		return nil, false, nil
	}
	if _, known := core.LookupTypeName(n.Name); known {
		return nil, false, nil
	}
	var decl *moduleTypeDecl
	for i := len(sc.mods) - 1; i >= 0; i-- {
		d := &sc.mods[i]
		if d.name != head {
			continue
		}
		if q, ok := sc.project(n.NamePos, d.base); ok && d.end <= q && q < d.scopeEnd && (decl == nil || d.end > decl.end) {
			decl = d
		}
	}
	if decl == nil {
		return nil, false, nil
	}
	if _, builtin := core.LookupModule(decl.imp.ModuleName); builtin {
		return nil, false, nil // a builtin module's enum is written by its module's name (calendar.month)
	}
	node := typeNameNode{n}
	if sc.usage == nil {
		sc.usage = collectNameUsage(sc.root)
	}
	if u := sc.usage[head]; u != nil && u.writes > 1 {
		return nil, true, c.errorf(node, moduleTypeReassignMsg, head)
	}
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
		return nil, true, c.errorHint(node, h, moduleNoTypeMsg, m.name, own)
	}
	if e.enum != nil {
		return []ast.TypeName{{Name: n.Name, NamePos: n.NamePos, NameEnd: n.NameEnd, Enum: e.enumPos}}, true, nil
	}
	for _, t := range e.alias {
		names = append(names, ast.TypeName{Name: t.Name, NamePos: n.NamePos, NameEnd: n.NameEnd, Enum: t.Enum})
	}
	return names, true, nil
}
