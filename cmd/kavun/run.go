package main

// This file holds `kavun run`: reading a program (a file, stdin or -e code), telling source from bytecode by
// content, compiling, and running it.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// The file names positions report for a program that is no file: -e code and stdin.
const (
	exprFileName  = "(-e)"
	stdinFileName = "(stdin)"
)

// The script name os.args() answers first for a program that is no file (D-28): the command line's own spelling.
const (
	exprArg  = "-e"
	stdinArg = "-"
)

// resultBinding is the binding `run -e` stores its last expression's value in: an array of one element, written
// through an index so the value takes no name from the store (a function literal stays anonymous). It is no
// identifier, so the code cannot name it.
const resultBinding = "(kavun -e result)"

// runOptions are the flags of `kavun run`.
type runOptions struct {
	opt     int
	mounts  mountFlags
	keyFile string
	noHints bool
	color   string
	json    bool
	expr    string
	hasExpr bool
}

// runCommand is `kavun run [flags] <file|-> [args…]` and `kavun run [flags] -e <code> [args…]` (D-05, D-06).
func (c *cli) runCommand() *cobra.Command {
	var opts runOptions
	cmd := &cobra.Command{
		Use:   "run [flags] <file|-> [args…]\n  kavun run [flags] -e <code> [args…]",
		Short: "Run a program: a source file, a compiled file, stdin or -e code",
		Long: `Run a program. A file (or stdin, '-') is compiled when it is source and run as it is when it is
compiled (built by kavun build): its content decides, never its name. A leading #! line of source is
ignored. With -e, the code runs as a script, and when its last statement is an expression whose value
is not undefined, the value is printed as format() spells it.

Options end at the program: every argument after the file, '-' or -e <code> is the script's.

The script's directory is the root mount (for -e and stdin, the working directory); --mount adds more.
Every builtin module is granted.

With --json, a failure of the program — it is refused at load, does not parse or compile, or fails
while it runs — is written to stderr as one diagnostic record (JSON Lines) instead of text; the
script owns stdout. A wrong command line is still reported as text, exit 2.`,
		Example: `  kavun run app.kvn x y
  kavun run -O2 --mount vendor/fin=../shared/fin app.kvn
  kavun run -e '[3, 1, 2].sort()'
  kavun run --key app.key app.kvc
  echo 'import("io").print(5)' | kavun run -`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.hasExpr = cmd.Flags().Changed("expr")
			if opts.hasExpr {
				return c.runExpr(&opts, args)
			}
			if len(args) == 0 {
				return usageError("Error: kavun run needs a file, '-' (stdin) or -e <code>")
			}
			return c.runFile(&opts, args[0], args[1:])
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false)
	addOptimizeFlag(f, &opts.opt, "")
	addMountFlag(f, &opts.mounts)
	f.StringVar(&opts.keyFile, "key", "", "key `file` verifying a compiled file before it runs (default $"+keyFileEnv+")")
	addErrorFlags(f, &opts.noHints, &opts.color)
	f.BoolVar(&opts.json, "json", false, "report a failure as a diagnostic record (JSON Lines) on stderr")
	f.StringVarP(&opts.expr, "expr", "e", "", "run `code` instead of a file")
	return cmd
}

// optimization answers the compiler configuration of an -O level; another level is a usage error.
func optimization(level int) (*compiler.OptimizationConfig, error) {
	switch level {
	case 0:
		return compiler.O0(), nil
	case 1:
		return compiler.O1(), nil
	case 2:
		return compiler.O2(), nil
	case 3:
		return compiler.O3(), nil
	}
	return nil, withHint(usageError("Error: invalid optimization level %d", level), "use 0, 1, 2 or 3")
}

// program is what run reads: the data, the file name its positions report, the directory of its root mount, the
// script name os.args() answers first (the path as given, "-" for stdin, "-e" for code), and whether it is -e code
// (always source; its last expression's value printed).
type program struct {
	data []byte
	name string
	dir  string
	arg0 string
	expr bool
}

// file answers the program's file as a diagnostic of the whole program names it: the path as given, or the name its
// positions report for stdin and -e code.
func (p program) file() string {
	if p.arg0 == stdinArg || p.arg0 == exprArg {
		return p.name
	}
	return p.arg0
}

// readProgram reads the file at path, or stdin for "-": a missing or unreadable input is an exit-2 error.
func (c *cli) readProgram(path string) (program, error) {
	if path == "-" {
		data, err := io.ReadAll(c.stdin)
		if err != nil {
			return program{}, usageError("Error: reading stdin: %s", err.Error())
		}
		wd, err := os.Getwd()
		if err != nil {
			return program{}, usageError("Error: reading the working directory: %s", err.Error())
		}
		return program{data: data, name: stdinFileName, dir: wd, arg0: stdinArg}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return program{}, usageErrorOf(err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return program{}, usageErrorOf(err)
	}
	return program{data: data, name: filepath.Base(abs), dir: filepath.Dir(abs), arg0: path}, nil
}

// runFile runs the file at path, or stdin for "-", with args as the script's arguments.
func (c *cli) runFile(opts *runOptions, path string, args []string) error {
	p, err := c.readProgram(path)
	if err != nil {
		return err
	}
	return c.run(opts, p, args)
}

// runExpr runs the -e code with args as the script's arguments.
func (c *cli) runExpr(opts *runOptions, args []string) error {
	wd, err := os.Getwd()
	if err != nil {
		return usageError("Error: reading the working directory: %s", err.Error())
	}
	return c.run(opts, program{data: []byte(opts.expr), name: exprFileName, dir: wd, arg0: exprArg, expr: true}, args)
}

// run applies the options and runs p: bytecode decoded and run, source compiled and run; an error of the program
// is reported (fail: text, or a record under --json) and answers exit 1. With a key in effect only a compiled program
// whose signature verifies runs (D-30): source and -e code are refused.
func (c *cli) run(opts *runOptions, p program, args []string) error {
	c.noHints = opts.noHints
	if err := c.setColor(opts.color, c.stderr); err != nil {
		return err
	}
	if opts.json {
		c.jsonOut = c.stderr // the script owns stdout (D-16)
	}
	oc, err := optimization(opts.opt)
	if err != nil {
		return err
	}
	argv := append([]string{p.arg0}, args...) // os.args() (D-28)

	// the key first: with one, the trust gate decides before the content is looked at as anything but bytecode
	signer, keyPath, err := c.loadSigner(opts.keyFile)
	if err != nil {
		return usageErrorOf(err)
	}
	if !p.expr && isBytecode(p.data) {
		if err := RunCompiled(p.data, signer, argv); err != nil {
			if ee, ok := errors.AsType[*vm.ExitError](err); ok {
				return &exitError{code: ee.Code} // os.exit(n): the process exits with n, nothing printed
			}
			return c.fail(loadRefusal(err, p, keyPath))
		}
		return nil
	}
	if signer != nil {
		return c.keyRefusal(opts.keyFile != "", p)
	}

	src := p.data
	if !p.expr {
		blankShebang(src)
	}
	bytecode, err := compileProgram(src, p.name, p.dir, oc, opts.mounts, p.expr)
	if err != nil {
		var me *mountError
		if errors.As(err, &me) {
			return usageErrorOf(err)
		}
		return c.fail(err)
	}
	globals := make([]core.Value, vm.GlobalsSize)
	result := core.NewArrayValue([]core.Value{core.Undefined}, false)
	if p.expr {
		globals[0] = result // resultBinding, the first binding
	}
	if err := runBytecode(bytecode, globals, argv); err != nil {
		if ee, ok := errors.AsType[*vm.ExitError](err); ok {
			return &exitError{code: ee.Code} // os.exit(n): the process exits with n, nothing printed
		}
		return c.fail(err)
	}
	if p.expr {
		if v := (*core.Array)(result.Ptr).Elements[0]; v.Type != value.Undefined {
			text, err := renderResult(v)
			if err != nil {
				return c.fail(err)
			}
			fmt.Fprintln(c.stdout, text)
		}
	}
	return nil
}

// keyRefusal reports the exit-1 refusal of source (a file, stdin or -e code) while a key is in effect (D-30): a key
// says only signed compiled files run, so source never does — a source file swapped in for a signed one must not
// run unchecked. byFlag says the key came from --key rather than $KAVUN_KEY_FILE; the hint names how to run source.
// It is a load diagnostic of kind untrusted.
func (c *cli) keyRefusal(byFlag bool, p program) error {
	what := fmt.Sprintf("%s is source", p.arg0)
	switch p.arg0 {
	case exprArg:
		what = "-e code is source"
	case stdinArg:
		what = "stdin holds source"
	}
	from, h := "$"+keyFileEnv, "run source without a key: unset "+keyFileEnv
	if byFlag {
		from, h = "--key", "run source without a key: leave out --key"
		if c.getenv(keyFileEnv) != "" {
			h += " and unset " + keyFileEnv
		}
	}
	return c.fail(&cliError{
		msg:  fmt.Sprintf("%s, and a key is set (%s): only a compiled file whose signature verifies runs", what, from),
		hint: h,
		kind: errs.KindUntrusted,
		file: p.file(),
	})
}

// loadRefusal answers err, the failure of a compiled program p, as the CLI reports it: a load refusal (vm's load
// sentinels) as a cliError, hinted where the advice is certain — an incompatible file is compiled again from its
// source (kavun.Diagnose's hint), an unsigned file refused under the key at keyPath is signed by building it again
// with that key. A signature that does not verify gets no hint: the file may be signed with another key or changed
// since, and only its owner knows which. Any other error (the run's) as it is.
func loadRefusal(err error, p program, keyPath string) error {
	ds := kavun.Diagnose(err)
	if len(ds) == 0 || ds[0].Phase != diag.PhaseLoad {
		return err
	}
	ce := &cliError{msg: err.Error(), hint: ds[0].Hint, kind: ds[0].Kind, file: p.file(), err: err}
	if ds[0].Kind == errs.KindUntrusted && !isSigned(p.data) {
		ce.hint = unsignedHint(keyPath, p.arg0)
	}
	return ce
}

// unsignedHint is the hint of an unsigned compiled file, file as the command line named it ("-" for stdin), refused
// under the key at keyPath: build it again, signed, into the same file. Each path is written as it is when a shell
// reads it as one word and the hint keeps its length, else as a placeholder; stdin takes no -o (the build's output
// is piped in again).
func unsignedHint(keyPath, file string) string {
	key, out := "<key file>", " -o <compiled file>"
	if shellWord(keyPath) {
		key = keyPath
	}
	switch {
	case file == stdinArg:
		out = ""
	case shellWord(file):
		out = " -o " + file
	}
	if h := hint.Fit("rebuild it signed: kavun build --key " + key + out + " <source>"); h != "" {
		return h
	}
	return "rebuild it signed: kavun build --key <key file> -o <compiled file> <source>"
}

// shellWord reports whether a shell reads s, written as it is, as one word that no command reads as a flag: not
// empty, no leading '-', no space, control character, quote or other character a shell gives a meaning to.
func shellWord(s string) bool {
	return !strings.HasPrefix(s, "-") && shellSafe(s)
}

// shellSafe reports whether a shell reads each of words, written as it is, as one word: not empty, no space, control
// character, quote or other character a shell gives a meaning to (a leading '-' allowed: an option is such a word).
func shellSafe(words ...string) bool {
	for _, w := range words {
		if w == "" || strings.ContainsFunc(w, func(r rune) bool {
			return unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune("'\"\\$`;&|<>()*?[]{}~#!", r)
		}) {
			return false
		}
	}
	return true
}

// isSigned answers whether data, a compiled program (isBytecode), carries a signature: a tag length other than 0.
func isSigned(data []byte) bool {
	m := len(vm.BytecodeMagic)
	return len(data) >= m+2 && binary.LittleEndian.Uint16(data[m:m+2]) > 0
}

// isBytecode answers whether data is a compiled program (D-06): it starts with the envelope's header, "KVN" and a
// little-endian u16 tag length of at most vm.MaxTagLen. Anything else is source: "KVN" alone is not enough
// (`KVN := 1` is a script).
func isBytecode(data []byte) bool {
	m := len(vm.BytecodeMagic)
	return len(data) >= m+2 && string(data[:m]) == vm.BytecodeMagic &&
		binary.LittleEndian.Uint16(data[m:m+2]) <= vm.MaxTagLen
}

// blankShebang turns a leading #! line of src into a comment, in place, so the positions stay.
func blankShebang(src []byte) {
	if len(src) > 1 && string(src[:2]) == "#!" {
		copy(src, "//")
	}
}

// renderResult answers v as a `// =>` line of a doc example spells it: format() of [v] without its brackets, so a
// string is quoted.
func renderResult(v core.Value) (string, error) {
	sp, err := fspec.Parse("")
	if err != nil {
		return "", err
	}
	s, err := core.NewArrayValue([]core.Value{v}, true).Format(sp)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"), nil
}

// RunCompiled decodes a compiled program, checked with signer when it is not nil, and executes it with argv as
// os.args().
func RunCompiled(data []byte, signer vm.Signer, argv []string) error {
	bytecode := &vm.Bytecode{}
	if err := bytecode.Decode(bytes.NewReader(data), signer); err != nil {
		return err
	}
	return runBytecode(bytecode, nil, argv)
}

// runBytecode runs bytecode on a new VM with the default limits and every builtin module granted; globals are the
// run's global slots (nil: fresh ones), argv what os.args() answers.
func runBytecode(bytecode *vm.Bytecode, globals []core.Value, argv []string) error {
	machine, err := vm.NewVM(vm.Limits{})
	if err != nil {
		return err
	}
	machine.AllowAllModules()
	machine.SetArgs(argv)
	machine.Reset(bytecode, globals)
	return machine.Run()
}

// mountFlags is the --mount flag, repeatable: each value is prefix=dir.
type mountFlags []mountFlag

type mountFlag struct {
	prefix, dir string
}

func (m *mountFlags) String() string {
	parts := make([]string, len(*m))
	for i, f := range *m {
		parts[i] = f.prefix + "=" + f.dir
	}
	return strings.Join(parts, ",")
}

func (m *mountFlags) Set(v string) error {
	prefix, dir, ok := strings.Cut(v, "=")
	if !ok || dir == "" {
		return fmt.Errorf("want prefix=dir, got %q", v)
	}
	if prefix == "" {
		h := "mount it under a prefix: --mount <prefix>=<dir>"
		if shellSafe(dir) {
			h = hint.Fit("mount it under a prefix: --mount <prefix>=" + dir)
		}
		return &hintedError{msg: "the root (an empty prefix) is the script's directory", hint: h}
	}
	if err := compiler.ValidateMountPrefix(prefix); err != nil {
		return err
	}
	*m = append(*m, mountFlag{prefix: prefix, dir: dir})
	return nil
}

// Type names the flag's value in the help.
func (m *mountFlags) Type() string {
	return "prefix=dir"
}

// mountError is a mount directory compileProgram cannot open: unreadable input, exit 2 (D-15), not a compile error.
type mountError struct {
	prefix string
	err    error
}

func (e *mountError) Error() string {
	if e.prefix == "" {
		return fmt.Sprintf("mount of the script's directory: %s", e.err.Error())
	}
	return fmt.Sprintf("mount %q: %s", e.prefix, e.err.Error())
}

func (e *mountError) Unwrap() error { return e.err }

// openMounts opens dir as the root mount and each of mounts, as os.Root directories — no import reads a file outside
// one, a symbolic link leading out included — and mounts each with mount. A directory that does not open is a
// mountError. It answers the function closing what it opened, to call once the compile is done, error or not.
func openMounts(dir string, mounts mountFlags, mount func(prefix string, fsys fs.FS) error) (func(), error) {
	var roots []*os.Root
	closeAll := func() {
		for _, r := range roots {
			_ = r.Close()
		}
	}
	for _, m := range append(mountFlags{{prefix: "", dir: dir}}, mounts...) {
		root, err := os.OpenRoot(m.dir)
		if err != nil {
			return closeAll, &mountError{prefix: m.prefix, err: err}
		}
		roots = append(roots, root)
		if err := mount(m.prefix, root.FS()); err != nil {
			return closeAll, err
		}
	}
	return closeAll, nil
}

// compileProgram compiles src, its positions reported against name. Its source modules come from mounts: dir at the
// root, so `import("lib/rates")` reads lib/rates.kvn beside the script from any working directory, and each
// --mount prefix=dir. Every directory is opened as an os.Root: no import reads a file outside it, a symbolic link
// leading out included. With result set (run -e), the bytecode's first binding is resultBinding, and a last
// statement that is an expression stores its value there (storeLastExpression).
func compileProgram(src []byte, name, dir string, oc *compiler.OptimizationConfig, mounts mountFlags, result bool) (*vm.Bytecode, error) {
	fileSet := ast.NewFileSet()
	srcFile := fileSet.AddFile(name, -1, len(src))

	var symbols *compiler.SymbolTable
	if result {
		symbols = compiler.NewSymbolTable()
		if _, err := symbols.DefineBinding(resultBinding, nil); err != nil {
			return nil, err
		}
	}
	c := compiler.NewCompiler(oc, nil, srcFile, symbols, nil, nil)
	c.AllowAllModules() // the CLI runs the user's own scripts: every builtin module is granted
	closeMounts, err := openMounts(dir, mounts, c.MountModules)
	defer closeMounts() // the compile reads the modules; the bytecode holds their code
	if err != nil {
		return nil, err
	}

	if !result {
		if err := c.Compile(srcFile, src, nil); err != nil {
			return nil, err
		}
		return c.Bytecode(), nil
	}
	f, err := parser.NewParser(srcFile, src, nil).ParseFile()
	if err != nil {
		return nil, err
	}
	storeLastExpression(f)
	if err := c.CompileFile(srcFile, f); err != nil {
		return nil, err
	}
	return c.Bytecode(), nil
}

// storeLastExpression rewrites f's last statement, when it is an expression `e`, into `resultBinding[0] = e`. Every
// node it adds takes e's position, and e keeps its own, so every error is reported where the code wrote it. An
// import (parenthesised or not) is left as it is: a module is no value to store, and the statement prints nothing.
func storeLastExpression(f *ast.File) {
	if len(f.Stmts) == 0 {
		return
	}
	last, ok := f.Stmts[len(f.Stmts)-1].(*statement.Expression)
	if !ok {
		return
	}
	e := last.Expr
	for {
		paren, ok := e.(*expression.Parenthesis)
		if !ok {
			break
		}
		e = paren.Expr
	}
	if _, ok := e.(*expression.Import); ok {
		return
	}
	p := last.Expr.Pos()
	target := &expression.Index{
		Expr:   &expression.Identifier{Name: resultBinding, NamePos: p},
		LBrack: p,
		Index:  &scalar.Int{Value: 0, ValuePos: p, Literal: "0"},
		RBrack: p,
	}
	f.Stmts[len(f.Stmts)-1] = &statement.Assign{
		LHS:      []ast.Expression{target},
		RHS:      []ast.Expression{last.Expr},
		Token:    token.Token(tokens.Assign),
		TokenPos: p,
	}
}
