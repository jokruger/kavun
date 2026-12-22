package kavun

import (
	"fmt"
	"io/fs"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/vm"
)

// Script represents a script with its source code, variables, and compilation settings. It simplifies the process of
// compiling and executing embedded scripts by managing the necessary components and configurations.
type Script struct {
	oc              *compiler.OptimizationConfig
	allowedModules  []string
	allowAllModules bool
	mounts          []moduleMount
	moduleFileExt   string // "" = compiler.DefaultSourceFileExt
	bindings        []string
	source          []byte
	fileName        string // "" = "(main)"
}

// moduleMount is one MountModules call: a prefix and its file system.
type moduleMount struct {
	prefix string
	fsys   fs.FS
}

// NewScript creates a Script instance with the given source code and bindings (optional). The script is initialized
// with default settings: no mounts (an import names a builtin module only) and only the pure builtin modules allowed
// (core.PureModuleNames).
//
// A binding is a variable the host declares: the script assigns it with '=' and reads it without declaring it; every
// other variable the script declares itself, with ':=' or a type name. Each binding is written as a script declares
// a variable, without a value: a bare name (`rows`) or `any rows` is untyped; a typed one (`int limit`,
// `string | rune sep`) is checked as a typed variable is — every store the script makes into it, Compiled.Set, and
// the value it holds when a run starts or the host calls a script function (vm.VM.Call); an unset one is refused:
// `(limit) expects type int, got undefined`. With '?' on the name (`int ?limit`) it may be unset. Compile refuses a binding that is neither a name nor such a
// declaration (`my-var`, `?limit`, `int ...xs`, `int limit = 1`, an unknown type), one named twice and one named
// like a builtin function.
func NewScript(source []byte, bindings ...string) *Script {
	return &Script{
		oc:       compiler.O3(),
		source:   source,
		bindings: bindings,
	}
}

// SetOptimizationConfig sets the optimization configuration for the script.
func (s *Script) SetOptimizationConfig(oc *compiler.OptimizationConfig) {
	s.oc = oc
}

// SetSource sets the source code for the script.
func (s *Script) SetSource(source []byte) {
	s.source = source
}

// SetFileName sets the file name the script's positions report — in errors, traces and diagnostics — and its main
// body's display name is derived from; "(main)" by default. It names the source only: nothing is read from it.
func (s *Script) SetFileName(name string) {
	s.fileName = name
}

// SetBindings sets the script's bindings: names or typed declarations (`int limit`, `int ?limit`), as NewScript
// takes them.
func (s *Script) SetBindings(bindings ...string) {
	s.bindings = bindings
}

// AddBindings adds bindings to the script: names or typed declarations (`int limit`, `int ?limit`), as NewScript
// takes them.
func (s *Script) AddBindings(bindings ...string) {
	s.bindings = append(s.bindings, bindings...)
}

// SetAllowedModules sets the builtin module names an import may name. If not set, only the pure modules are allowed
// (core.PureModuleNames). This is the compile-time half of the grant: the VM that runs the script checks it again,
// so grant the same modules there (vm.VM.SetAllowedModules).
func (s *Script) SetAllowedModules(modules ...string) {
	s.allowedModules = modules
}

// AllowAllModules lets an import name every builtin module, world-touching ones included (vm.VM.AllowAllModules
// is the run-time half).
func (s *Script) AllowAllModules() {
	s.allowAllModules = true
}

// MountModules mounts fsys at prefix: the source modules a script imports come from mounts only. A source module is
// named by its path from the mount root without the module-file extension: with fsys mounted at "" (the root),
// `import("rules/vat")` reads `rules/vat.kvn` from it; mounted at "rules", `vat.kvn`. A name is read from the mount
// with the longest prefix covering it (`rules` covers `rules/vat`, not `rulesets/x`), which owns its subtree: a name
// it does not hold is not found, whatever a shorter mount holds. A name that mount and another covering mount both
// hold, and one that also names a builtin module, are compile errors at the import.
//
// fsys is read when the script compiles, never later: the module code is compiled into the bytecode. For a directory
// on disk mount os.OpenRoot(dir).FS(), which keeps every read inside dir (os.DirFS follows a symbolic link out of
// it); for sources in memory, fstest.MapFS; embed.FS and archives work as any fs.FS. The same prefix mounted twice,
// an invalid prefix (compiler.ValidateMountPrefix) and a nil fsys are errors, and nothing is mounted.
func (s *Script) MountModules(prefix string, fsys fs.FS) error {
	if fsys == nil {
		return fmt.Errorf("mount %q: no file system", prefix)
	}
	if err := compiler.ValidateMountPrefix(prefix); err != nil {
		return err
	}
	for _, m := range s.mounts {
		if m.prefix == prefix {
			return fmt.Errorf("mount %q: the prefix is already mounted", prefix)
		}
	}
	s.mounts = append(s.mounts, moduleMount{prefix: prefix, fsys: fsys})
	return nil
}

// SetModuleFileExt replaces the module-file extension, ".kvn" by default, with ext: one extension, so a module name
// names exactly one file. An invalid extension (compiler.ValidateModuleFileExt) is an error, and the extension stays.
func (s *Script) SetModuleFileExt(ext string) error {
	if err := compiler.ValidateModuleFileExt(ext); err != nil {
		return err
	}
	s.moduleFileExt = ext
	return nil
}

// Compile compiles the script and returns a Compiled instance containing bytecode and global variable indexes. It
// seals the registries before it reads the bindings' types (as every compile does: compiler.NewCompiler).
func (s *Script) Compile() (*Compiled, error) {
	return s.compile(s.oc)
}

// Check parses and compiles the script as it is written — at optimization level 0, with every check a compile makes
// before it optimizes — against its mounts, its module grant and its bindings, and answers what is wrong as
// diagnostics (package diag), or nil when nothing is. It never runs the script and keeps no bytecode. The answer is
// the first error Compile reports at level 0; every compile-time refusal is the same at every level, so it is what
// Compile reports at any level. A refusal of the script's configuration rather than its source — a binding
// declaration Compile refuses — is a record too, of the compile phase, with the error's kind and no position.
func (s *Script) Check() []diag.Diagnostic {
	_, err := s.compile(compiler.O0())
	if err == nil {
		return nil
	}
	ds := Diagnose(err)
	if ds == nil {
		return []diag.Diagnostic{{Severity: diag.SeverityError, Phase: diag.PhaseCompile, Kind: errs.KindHost, Message: err.Error()}}
	}
	if ds[0].Phase == diag.PhaseRun {
		// a bare engine error of the compile — a refused binding declaration (host) — is the compile's
		ds[0].Phase, ds[0].Category, ds[0].Fatal = diag.PhaseCompile, "", false
	}
	return ds
}

// compile compiles the script at the optimization oc.
func (s *Script) compile(oc *compiler.OptimizationConfig) (*Compiled, error) {
	registry.Seal()
	symbolTable := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symbolTable.DefineBuiltin(idx, name)
	}

	globals := make([]core.Value, vm.GlobalsSize)
	names := make([]string, len(s.bindings))
	for idx, decl := range s.bindings {
		name, ts, err := compiler.ParseBinding(decl)
		if err != nil {
			return nil, err
		}
		symbol, err := symbolTable.DefineBinding(name, ts)
		if err != nil {
			return nil, err
		}
		names[idx] = name
		if symbol.Index != idx {
			panic(fmt.Errorf("wrong symbol index: %d != %d", idx, symbol.Index))
		}
		globals[symbol.Index] = core.Undefined
	}

	fileSet := ast.NewFileSet()
	fileName := s.fileName
	if fileName == "" {
		fileName = "(main)"
	}
	srcFile := fileSet.AddFile(fileName, -1, len(s.source))

	c := compiler.NewCompiler(oc, nil, srcFile, symbolTable, s.allowedModules, nil)
	if s.allowAllModules {
		c.AllowAllModules()
	}
	for _, m := range s.mounts {
		if err := c.MountModules(m.prefix, m.fsys); err != nil {
			return nil, err // checked by MountModules already
		}
	}
	if s.moduleFileExt != "" {
		if err := c.SetModuleFileExt(s.moduleFileExt); err != nil {
			return nil, err
		}
	}
	if err := c.Compile(srcFile, s.source, nil); err != nil {
		return nil, err
	}

	// reduce globals size
	globals = globals[:symbolTable.MaxSymbols()+1]

	// bindings
	bindings := make(map[string]int, len(names))
	for _, name := range names {
		symbol, _, _ := symbolTable.Resolve(name, false)
		if symbol.Scope == compiler.ScopeGlobal {
			bindings[name] = symbol.Index
		}
	}

	bytecode := c.Bytecode() // its Bindings and BindingChecks: slot i is names[i] (checked above)
	return &Compiled{
		bytecode: bytecode,
		bindings: bindings,
		globals:  globals,
	}, nil
}
