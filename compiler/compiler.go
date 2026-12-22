package compiler

import (
	"fmt"
	"io"
	"reflect"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
	"github.com/jokruger/set"
)

// DefaultSourceFileExt is the default module-file extension (SetModuleFileExt): `import("rules/vat")` reads
// `rules/vat.kvn` from a mount.
const DefaultSourceFileExt = ".kvn"

// CompilerError represents a compiler error.
type CompilerError struct {
	FileSet *ast.SourceFileSet
	Node    ast.Node
	Err     error

	// Kind names the error's situation: an entry of the errs kind registry reported in the compile phase
	// (errs.LookupKind(kind).Has(errs.PhaseCompile)) — a runtime kind where the situation is that kind's
	// (undefined_variable, unpack_count, module_not_allowed, …), else a compile kind (duplicate_name, invalid_name, …).
	// A stable name; Error() does not include it.
	Kind string

	// Hint is advice for the author — what to write instead — or "" for none, computed when the error is made.
	// Error() never includes it.
	Hint string
}

func (e *CompilerError) Error() string {
	filePos := e.FileSet.Position(e.Node.Pos())
	return fmt.Sprintf("Compile Error: %s\n\tat %s", e.Err.Error(), filePos)
}

// Pos answers where the error is: the start of its node.
func (e *CompilerError) Pos() ast.SourceFilePos {
	return e.FileSet.Position(e.Node.Pos())
}

// End answers where the error's node ends: the position right after it (exclusive, as ast.Node.End). A node that
// has no end, or none after its start, answers its start.
func (e *CompilerError) End() ast.SourceFilePos {
	start := e.FileSet.Position(e.Node.Pos())
	end := e.FileSet.Position(e.Node.End())
	if !end.IsValid() || end.Filename != start.Filename || end.Offset < start.Offset {
		return start
	}
	return end
}

// Compiler compiles the AST into a bytecode.
type Compiler struct {
	operandCalls    map[*expression.Call]bool // calls that are an operator's operand (markOperandCalls)
	oc              *OptimizationConfig
	sb              *StaticBuilder
	file            *ast.SourceFile
	parent          *Compiler
	modulePath      string         // the module this compiler compiles, by name ("" for the main script)
	sources         *moduleSources // the mounts and the module-file extension: one per compile, shared by its compilers
	symbolTable     *SymbolTable
	scopes          []compilationScope
	scopeIndex      int
	allowedModules  set.Set[string]            // nil: only pure builtin modules (core.ModuleDef.Pure)
	allowAll        bool                       // AllowAllModules: every builtin module, the allowedModules set ignored
	compiledModules map[string]*sourceModule   // the source modules this compile compiled, by name; kept by the root compiler
	moduleFiles     map[string]*ast.SourceFile // the source file of each module, by name: shared by every compile of the program (moduleFile)
	loops           []*loop
	loopIndex       int
	compilingInit   bool
	laterParams     []*Symbol                       // while a default or a result's value compiles: the slots it may not read (compileDefaults, compileResultValues)
	laterResults    []*Symbol                       // the named results among laterParams
	resultValue     bool                            // laterParams is a named result's value's, not a default's
	results         *funcResults                    // the result declaration of the function being compiled; nil: none (or the main function)
	lowered         map[*expression.Function]bool   // the literals lowerDeclarations has seen: their bodies as written were checked (checkEmptyBody)
	aliases         *aliasScope                     // the type aliases of the tree being lowered (resolveAliases), for the hints of its checks; nil: none
	pendingName     string                          // the static name path the next compiled node is bound to (see CompileNode); "" = none
	moduleName      string                          // the name a source module's compiler roots its export at and names its body by
	funcNames       map[*expression.Function]string // the names the pre-optimization compile gave the literals (see compileFunctionExpr)
	recordNames     bool                            // this compiler is that compile: it records into funcNames
	trace           io.Writer
	indent          int
	imports         [256]bool             // the builtin modules (type ids) the unit imports; kept by the root compiler only
	usage           map[string]*nameUsage // how each name of the file being compiled is used (collectNameUsage): which names a hint may bind
	moduleForms     map[ast.Node]string   // the module each module-enum form of the AST as written reads through (staticModule); nil: decide here
	fileTable       *SymbolTable          // the symbol table of the file's top level (an export is written there)
	fileNode        *ast.File             // the file being compiled
	exportNames     map[string]bool       // the names the file's export statements export (exportRoot)
	exports         []*moduleExport       // what a source module's export statements export, in order
	moduleRead      bool                  // the next compiled node is the root of a read of a module's exports (see CompileNode)
	moduleAsValue   bool                  // the next compiled node is a value passed or stored (a module there: moduleUseError's hint)
}

// NewCompiler creates a Compiler. allowedModules is the builtin modules an import may name; nil allows only the
// pure ones (core.PureModuleNames), and AllowAllModules lifts the gate. The VM checks the same grant again against
// the bytecode's imports before running it (vm.VM.SetAllowedModules), so bytecode compiled under a wider grant
// cannot run under a narrower one. Source modules come from the mounts (MountModules); with none, an import names a
// builtin module only. Every compile goes through it, so it seals the registries (internal/registry): no type,
// module, enum, member name or host version can be registered after the first compile.
func NewCompiler(
	oc *OptimizationConfig,
	sb *StaticBuilder,
	file *ast.SourceFile,
	symbolTable *SymbolTable,
	allowedModules []string,
	trace io.Writer,
) *Compiler {
	registry.Seal()
	if oc == nil {
		oc = O0()
	}

	if sb == nil {
		sb = NewStaticBuilder()
	}

	mainScope := compilationScope{
		SymbolInit: make(map[string]bool),
		SourceMap:  make(map[int]core.Pos),
	}

	// symbol table
	if symbolTable == nil {
		symbolTable = NewSymbolTable()
	}

	// add builtin functions to the symbol table
	for idx, name := range vm.BuiltinFunctionNames {
		symbolTable.DefineBuiltin(idx, name)
	}

	var ms set.Set[string]
	if allowedModules != nil {
		ms = set.NewFromSlice(allowedModules)
	}

	return &Compiler{
		oc:              oc,
		sb:              sb,
		file:            file,
		symbolTable:     symbolTable,
		scopes:          []compilationScope{mainScope},
		scopeIndex:      0,
		loopIndex:       -1,
		trace:           trace,
		allowedModules:  ms,
		compiledModules: make(map[string]*sourceModule),
		moduleFiles:     make(map[string]*ast.SourceFile),
		sources:         newModuleSources(),
	}
}

// AllowAllModules lets an import name every builtin module, world-touching ones included.
func (c *Compiler) AllowAllModules() {
	c.allowAll = true
}

// Compile compiles the source file into an optimized bytecode.
func (c *Compiler) Compile(file *ast.SourceFile, src []byte, trace io.Writer) error {
	p := parser.NewParser(file, src, trace)
	f, err := p.ParseFile()
	if err != nil {
		return err
	}
	return c.CompileFile(file, f)
}

// CompileFile compiles f, the syntax tree the parser read from file: it is Compile after the parse, for a host that
// changes the tree before it compiles (the kavun CLI's `run -e` stores its last expression's value in a binding).
// Every position in the tree is reported against file, so a node the host adds takes the position of the source it
// stands for.
func (c *Compiler) CompileFile(file *ast.SourceFile, f *ast.File) error {
	f, _ = desugarPlaceholders(f).(*ast.File)
	if err := c.lowerDeclarations(f); err != nil {
		return err
	}

	if err := c.validatePreOptimization(file, c.modulePath, c.moduleName, f, snapshotGlobals(c.symbolTable)); err != nil {
		return err
	}

	n, err := c.Optimize(f)
	if err != nil {
		return err
	}

	return c.CompileNode(n)
}

// Compile compiles the AST node.
func (c *Compiler) CompileNode(node ast.Node) (err error) {
	if c.trace != nil {
		if node != nil {
			defer untracec(tracec(c, fmt.Sprintf("%s (%s)", node.String(), reflect.TypeOf(node).Elem().Name())))
		} else {
			defer untracec(tracec(c, "<nil>"))
		}
	}

	// The static name path a parent bound this node to is taken here and cleared, so it reaches only the node it was
	// set for: a function literal takes it as its name, a record literal extends it by each key, a parenthesis passes
	// it through; every other node drops it — a call argument, an array element, a nested function's body never see it.
	name := c.pendingName
	c.pendingName = ""
	// The same for the module-use context: whether a module here is the root of a read (moduleRead), or a value
	// passed or stored (moduleAsValue, for the hint of its refusal).
	read, asValue := c.moduleRead, c.moduleAsValue
	c.moduleRead, c.moduleAsValue = false, false

	switch node := node.(type) {
	case *ast.File:
		if err = c.lowerDeclarations(node); err != nil {
			return err
		}
		c.usage = collectNameUsage(node)
		c.fileTable, c.fileNode = c.symbolTable, node
		c.collectExportNames(node)
		for _, stmt := range node.Stmts {
			if err = c.CompileNode(stmt); err != nil {
				return err
			}
		}

	case ast.Expression:
		if err = c.compileExpression(node, name, read, asValue); err != nil {
			return err
		}

	case ast.Statement:
		if err = c.compileStatement(node); err != nil {
			return err
		}
	}

	return nil
}

// Bytecode returns a compiled bytecode.
func (c *Compiler) Bytecode() *vm.Bytecode {
	mainInsts := append(c.currentInstructions(), NewSuspend())
	bindings, bindingChecks := c.bindingList()
	return &vm.Bytecode{
		FileSet: c.file.Set(),
		MainFunction: &core.CompiledFunction{FunctionProto: &core.FunctionProto{
			Instructions: mainInsts,
			MaxStack:     ComputeMaxStack(mainInsts),
			SourceMap:    c.currentSourceMap(),
			Info:         core.FuncInfo{Name: c.bodyName(), Loc: c.loc(core.Pos(c.file.Base)), Sig: bodySignature},
		}},
		Static:     c.sb.Build(),
		Imports:    c.importList(),
		NumGlobals: c.symbolTable.MaxSymbols() + 1,

		Bindings:      bindings,
		BindingChecks: bindingChecks,
	}
}

// bindingList answers the host's bindings (SymbolTable.DefineBinding) by slot: their names, and the static TypeChecks
// entry of each — -1 for an untyped one; nil when none is typed.
func (c *Compiler) bindingList() (names []string, checks []int) {
	syms := c.symbolTable.Bindings()
	for i, sym := range syms {
		names = append(names, sym.Name)
		if sym.Type == nil {
			continue
		}
		if checks == nil {
			checks = make([]int, len(syms))
			for j := range checks {
				checks[j] = -1
			}
		}
		checks[i] = c.sb.AddTypeCheck(core.TypeCheck{Set: *sym.Type, Site: symbolSite(sym)})
	}
	return names, checks
}

// importList answers the builtin modules the unit imports, by type id, ascending.
func (c *Compiler) importList() []uint8 {
	var ids []uint8
	for t, imported := range c.imports {
		if imported {
			ids = append(ids, uint8(t))
		}
	}
	return ids
}
