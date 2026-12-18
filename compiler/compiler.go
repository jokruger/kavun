package compiler

import (
	"fmt"
	"io"
	"path/filepath"
	"reflect"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
	"github.com/jokruger/set"
)

// DefaultSourceFileExt is the default extension used to resolve file imports.
const DefaultSourceFileExt = ".kvn"

// CompilerError represents a compiler error.
type CompilerError struct {
	FileSet *ast.SourceFileSet
	Node    ast.Node
	Err     error

	// Hint is advice for the author — what to write instead — or "" for none, computed when the error is made.
	// Error() never includes it.
	Hint string
}

func (e *CompilerError) Error() string {
	filePos := e.FileSet.Position(e.Node.Pos())
	return fmt.Sprintf("Compile Error: %s\n\tat %s", e.Err.Error(), filePos)
}

// Compiler compiles the AST into a bytecode.
type Compiler struct {
	operandCalls    map[*expression.Call]bool // calls that are an operator's operand (markOperandCalls)
	oc              *OptimizationConfig
	sb              *StaticBuilder
	file            *ast.SourceFile
	parent          *Compiler
	modulePath      string
	importDir       string
	importRoot      string // the absolute directory no file import may leave; "" = importDir itself (the top compiler)
	importFileExt   []string
	symbolTable     *SymbolTable
	scopes          []compilationScope
	scopeIndex      int
	allowedModules  set.Set[string] // nil: only pure builtin modules (core.ModuleDef.Pure)
	allowAll        bool            // AllowAllModules: every builtin module, the allowedModules set ignored
	customModules   map[string][]byte
	compiledModules map[string]*sourceModule   // the source modules this compile compiled, by path; kept by the root compiler
	moduleFiles     map[string]*ast.SourceFile // the source file of each module, by path: shared by every compile of the program (moduleFile)
	allowFileImport bool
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
// cannot run under a narrower one.
func NewCompiler(
	oc *OptimizationConfig,
	sb *StaticBuilder,
	file *ast.SourceFile,
	symbolTable *SymbolTable,
	allowedModules []string,
	customModules map[string][]byte,
	trace io.Writer,
) *Compiler {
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

	if customModules == nil {
		customModules = make(map[string][]byte)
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
		customModules:   customModules,
		compiledModules: make(map[string]*sourceModule),
		moduleFiles:     make(map[string]*ast.SourceFile),
		importFileExt:   []string{DefaultSourceFileExt},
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
	f, _ = desugarPlaceholders(f).(*ast.File)
	if err := c.lowerDeclarations(f); err != nil {
		return err
	}

	if err := c.validatePreOptimization(file, c.modulePath, c.moduleName, f, snapshotGlobals(c.symbolTable), false); err != nil {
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

// EnableFileImport enables or disables module loading from local files.
// Local file modules are disabled by default.
func (c *Compiler) EnableFileImport(enable bool) {
	c.allowFileImport = enable
}

// SetImportDir sets the initial import directory path for file imports ("" = the process's working directory). It
// is also the boundary: no file import, nested ones included, reaches a file outside it.
func (c *Compiler) SetImportDir(dir string) {
	c.importDir = dir
}

// SetImportFileExt sets the extension name of the source file for loading local module files.
// Use this method if you want other source file extension than ".kvn".
// This function requires at least one argument, since it will replace the current list of extension name.
func (c *Compiler) SetImportFileExt(exts ...string) error {
	if len(exts) == 0 {
		return fmt.Errorf("missing arg: at least one argument is required")
	}

	for _, ext := range exts {
		if ext != filepath.Ext(ext) || ext == "" {
			return fmt.Errorf("invalid file extension: %s", ext)
		}
	}

	c.importFileExt = exts // Replace the hole current extension list

	return nil
}

// GetImportFileExt returns the current list of extension name.
// These are the complementary suffix of the source file to search and load local module files.
func (c *Compiler) GetImportFileExt() []string {
	return c.importFileExt
}
