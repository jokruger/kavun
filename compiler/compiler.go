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

// AssignmentMode controls how plain '=' handles unresolved identifiers.
type AssignmentMode int

const (
	// DefaultSourceFileExt is the default extension used to resolve file imports.
	DefaultSourceFileExt = ".kvn"

	// AssignmentModeSmart declares a variable in current scope for unresolved '=' assignments.
	AssignmentModeSmart = AssignmentMode(0)

	// AssignmentModeStrict requires variables to already exist for '=' assignments.
	AssignmentModeStrict = AssignmentMode(1)
)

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
	oc              *OptimizationConfig
	sb              *StaticBuilder
	file            *ast.SourceFile
	parent          *Compiler
	modulePath      string
	importDir       string
	importFileExt   []string
	symbolTable     *SymbolTable
	scopes          []compilationScope
	scopeIndex      int
	allowedModules  set.Set[string] // nil: only pure builtin modules (core.ModuleDef.Pure)
	allowAll        bool            // AllowAllModules: every builtin module, the allowedModules set ignored
	customModules   map[string][]byte
	compiledModules map[string]core.CompiledFunction
	allowFileImport bool
	loops           []*loop
	loopIndex       int
	assignmentMode  AssignmentMode
	compilingInit   bool
	pendingName     string                          // the static name path the next compiled node is bound to (see CompileNode); "" = none
	moduleName      string                          // the name a source module's compiler roots its export at and names its body by
	funcNames       map[*expression.Function]string // the names the pre-optimization compile gave the literals (see compileFunctionExpr)
	recordNames     bool                            // this compiler is that compile: it records into funcNames
	trace           io.Writer
	indent          int
	imports         [256]bool // the builtin modules (type ids) the unit imports; kept by the root compiler only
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
		assignmentMode:  AssignmentModeSmart,
		trace:           trace,
		allowedModules:  ms,
		customModules:   customModules,
		compiledModules: make(map[string]core.CompiledFunction),
		importFileExt:   []string{DefaultSourceFileExt},
	}
}

// AllowAllModules lets an import name every builtin module, world-touching ones included.
func (c *Compiler) AllowAllModules() {
	c.allowAll = true
}

// SetAssignmentMode sets how plain '=' handles unresolved identifiers.
func (c *Compiler) SetAssignmentMode(mode AssignmentMode) {
	switch mode {
	case AssignmentModeSmart, AssignmentModeStrict:
		c.assignmentMode = mode
	default:
		panic(fmt.Errorf("invalid assignment mode: %d", mode))
	}
}

// GetAssignmentMode returns the active assignment mode.
func (c *Compiler) GetAssignmentMode() AssignmentMode {
	return c.assignmentMode
}

// Compile compiles the source file into an optimized bytecode.
func (c *Compiler) Compile(file *ast.SourceFile, src []byte, trace io.Writer) error {
	p := parser.NewParser(file, src, trace)
	f, err := p.ParseFile()
	if err != nil {
		return err
	}
	f, _ = desugarPlaceholders(f).(*ast.File)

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

	switch node := node.(type) {
	case *ast.File:
		for _, stmt := range node.Stmts {
			if err = c.CompileNode(stmt); err != nil {
				return err
			}
		}

	case ast.Expression:
		if err = c.compileExpression(node, name); err != nil {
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
	}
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

// SetImportDir sets the initial import directory path for file imports.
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
