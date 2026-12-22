// Command kavun runs, compiles and inspects Kavun programs.
//
// The grammar (POSIX order: a subcommand, its options, then its operands; options end at the first operand):
//
//	kavun <file>.kvn [args…]             shortcut for kavun run <file>.kvn [args…]; takes no kavun flags
//	kavun <command> [flags] <operands>   run, check, test, build, keygen, inspect, disasm, doc, version,
//	                                     help, completion
//
// Exit codes: 0 success; 1 the program, the check or a test failed (a load, parse, compile or runtime error, fatal
// ones included, a failing check), or kavun doc found nothing; 2 the command line is wrong (an unknown command or
// flag, a missing operand, an input file missing or unreadable, bare kavun); n from os.exit(n).
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	// The CLI links Go's embedded IANA timezone database so zone names resolve on hosts that ship none
	// (minimal containers). It is only a fallback: ZONEINFO and the system tzdata are read first. A library
	// does not make this choice for its embedder — Go's time/tzdata documentation says so — hence here only.
	_ "time/tzdata"

	"github.com/muesli/termenv"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/parser"
	_ "github.com/jokruger/kavun/stdlib" // registers the builtin modules
	"github.com/jokruger/kavun/vm"
)

const sourceFileExt = ".kvn"

// keyFileEnv names the default key file: a compiled file is signed and verified with it unless --key says otherwise.
const keyFileEnv = "KAVUN_KEY_FILE"

// The exit codes (D-15): os.exit(n) leaves with its own n.
const (
	exitOK      = 0
	exitFailure = 1 // the program or the check failed: a load, parse, compile or runtime error
	exitUsage   = 2 // the command line is wrong
)

// Set by the release build (-ldflags "-X main.version=…").
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	os.Exit(Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// Main runs the kavun command with args (the command line without the program name), reading stdin and writing
// stdout and stderr, and answers the exit code. A script's own output (io.print) goes to the process's stdout, and
// os.exit(n) ends the run with n as the exit code.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := newCLI(stdin, stdout, stderr)
	code := c.main(args)
	if c.restoreConsole != nil {
		_ = c.restoreConsole()
	}
	return code
}

// cli is one invocation of the kavun command: its streams and what the command line decided.
type cli struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	getenv func(string) string

	// colorErrors and noHints decide how an error is rendered (--color, --no-hints).
	colorErrors bool
	noHints     bool

	// jsonOut, when not nil, receives a failure of the program as diagnostic records (--json, JSON Lines) instead of
	// the error's text on stderr: stderr for run, stdout for check (D-16).
	jsonOut io.Writer

	// restoreConsole undoes what colour output changed in the console (Windows' virtual terminal processing).
	restoreConsole func() error

	// argv is the command line as given, without the program name: a hint that writes the command line again reads
	// the words a command's options were given in.
	argv []string
}

// newCLI answers a cli on the streams, reading the process's environment.
func newCLI(stdin io.Reader, stdout, stderr io.Writer) *cli {
	return &cli{stdin: stdin, stdout: stdout, stderr: stderr, getenv: os.Getenv}
}

// exitError ends a command with an exit code. A non-empty msg is printed to stderr by main, then its hint (unless
// --no-hints) as an error's hint line; usage adds the pointer to the command's help. An error the command printed
// itself (printError) has an empty msg.
type exitError struct {
	code  int
	msg   string
	hint  string
	usage bool
}

func (e *exitError) Error() string {
	if e.msg == "" {
		return fmt.Sprintf("exit status %d", e.code)
	}
	return e.msg
}

// usageError answers the exit-2 error of a wrong command line — an unknown command or flag, a bad flag value, a
// missing or wrong operand, an input file missing or unreadable, an output that cannot be created — printed with the
// pointer to the command's help. Every exit-2 error of the CLI is one, cobra's own included (exit).
func usageError(format string, args ...any) error {
	return &exitError{code: exitUsage, msg: fmt.Sprintf(format, args...), usage: true}
}

// usageErrorOf answers err as the exit-2 error "Error: <err>", with the hint err carries (hintOf).
func usageErrorOf(err error) error {
	return withHint(usageError("Error: %s", err.Error()), hintOf(err))
}

// withHint answers err, an *exitError, with the hint h ("" leaves it without one).
func withHint(err error, h string) error {
	if ee, ok := err.(*exitError); ok {
		ee.hint = h
	}
	return err
}

// hintedError is a refusal of the CLI's own that carries advice, raised below the command (a flag's value, a key
// file): its text says what happened, hint what to do.
type hintedError struct {
	msg  string
	hint string
}

func (e *hintedError) Error() string { return e.msg }

// hintOf answers the hint of the hintedError in err's chain, or "".
func hintOf(err error) string {
	var he *hintedError
	if errors.As(err, &he) {
		return he.hint
	}
	return ""
}

// failure answers the exit-1 error of a command that failed; msg is printed as it is ("" when already printed).
func failure(msg string) error {
	return &exitError{code: exitFailure, msg: msg}
}

// main dispatches args (D-01): a first word ending in .kvn is the shortcut for `kavun run <word> …` — everything
// after it is the script's — and any other command line goes to the subcommands.
func (c *cli) main(args []string) int {
	c.argv = args
	if len(args) > 0 && strings.HasSuffix(args[0], sourceFileExt) && !strings.HasPrefix(args[0], "-") {
		opts := runOptions{color: "auto"}
		return c.exit(nil, c.runFile(&opts, args[0], args[1:]))
	}
	if len(args) > 0 {
		switch {
		case args[0] == "-":
			return c.exit(nil, withHint(usageError("Error: unknown command \"-\" for \"kavun\""), "read the script from stdin: kavun run -"))
		case args[0] == "--":
			return c.exit(nil, withHint(usageError("Error: kavun takes no options before its command, so no '--'"), c.runHint("write it after run: kavun run ", args)))
		case strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help":
			// cobra would skip the flag and call the script an unknown command: name the order instead (D-03)
			h := c.runHint("options follow their command: kavun run ", args)
			if args[0] == "--version" {
				h = "print the version: kavun version"
			}
			return c.exit(nil, withHint(usageError("Error: unknown flag %s: kavun takes no options before its command", args[0]), h))
		}
	}
	root := c.rootCommand()
	root.SetArgs(args)
	cmd, err := root.ExecuteC()
	if err != nil && cmd == root && len(args) > 0 && strings.HasPrefix(err.Error(), "unknown command ") {
		err = withHint(usageErrorOf(err), runFileHint(args))
	}
	return c.exit(cmd, err)
}

// runHint is the hint of a command line args given without its command that kavun run takes as it is, written
// after prefix ("… kavun run "): prefix followed by args, when run parses them — a program among them — and each is a
// word a shell reads as it is written; else "".
func (c *cli) runHint(prefix string, args []string) string {
	if !shellSafe(args...) {
		return ""
	}
	run := c.runCommand()
	if err := run.ParseFlags(args); err != nil || (len(run.Flags().Args()) == 0 && !run.Flags().Changed("expr")) {
		return ""
	}
	return hint.Fit(prefix + strings.Join(args, " "))
}

// runFileHint is the hint of an unknown command, args[0], that names a file: "run it: kavun run app.kvc …", the
// script's arguments kept; "" when it names none, or a word is not one a shell reads as it is written.
func runFileHint(args []string) string {
	if fi, err := os.Stat(args[0]); err != nil || fi.IsDir() || !shellWord(args[0]) || !shellSafe(args[1:]...) {
		return ""
	}
	return hint.Fit("run it: kavun run " + strings.Join(args, " "))
}

// exit prints err as the command line's failure — a message of its own, or a parse error of cobra's, with the
// pointer to cmd's help — and answers the exit code.
func (c *cli) exit(cmd *cobra.Command, err error) int {
	if err == nil {
		return exitOK
	}
	var ee *exitError
	if !errors.As(err, &ee) {
		// cobra's: a flag, an unknown command; a flag's value refused with advice (hintedError) keeps it
		ee = &exitError{code: exitUsage, msg: "Error: " + err.Error(), hint: hintOf(err), usage: true}
	}
	if ee.msg != "" {
		fmt.Fprintln(c.stderr, strings.TrimRight(ee.msg, "\n"))
		if ee.hint != "" && !c.noHints {
			fmt.Fprintln(c.stderr, "\thint: "+ee.hint)
		}
	}
	if ee.usage {
		path := "kavun"
		if cmd != nil {
			path = cmd.CommandPath()
		}
		fmt.Fprintf(c.stderr, "Run '%s --help' for usage.\n", path)
	}
	return ee.code
}

// rootCommand builds the command tree for one invocation.
func (c *cli) rootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "kavun <file>.kvn [args…]",
		Short: "Run, check, test, compile, inspect and document Kavun programs",
		// the shortcut takes no flags: "[flags]" belongs to the commands
		DisableFlagsInUseLine: true,
		Long: `Kavun runs, checks, tests, compiles and inspects Kavun programs, and shows the language reference
built into it.

  kavun <file>.kvn [args…]             run a script: the shortcut for kavun run <file>.kvn;
                                       every argument after the file is the script's
  kavun <command> [flags] <operands>   options come before the operands and end at the first one;
                                       '--' ends them too

Every builtin module is granted to the scripts the CLI runs or checks. A script's directory is its root
mount: import("lib/rates") reads lib/rates.kvn beside it.

Exit codes: 0 success; 1 the program, the check or a test failed (a load, parse, compile or runtime
error, a failing check); 2 the command line is wrong (an unknown command or flag, a missing operand,
an input file missing or unreadable); n from os.exit(n).`,
		Example: `  kavun app.kvn x y                      run app.kvn with the arguments x y
  kavun run -O2 app.kvn x y              the same at optimization level 2
  kavun run -e '"abc".pad_start(5)'      run code, print its last expression's value
  kavun check app.kvn                    parse and compile app.kvn without running it
  kavun test rules_test.kvn              run rules_test.kvn and check its // => and // Error: lines
  kavun build app.kvn                    compile into app.kvc
  kavun run app.kvc                      run a compiled file
  kavun doc string.pad_start             show the reference of a member`,
		SilenceErrors: true,
		SilenceUsage:  true,
		// bare kavun: usage on stderr, exit 2; a word that names no command is refused by cobra with suggestions
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprint(c.stderr, cmd.UsageString())
			return &exitError{code: exitUsage}
		},
	}
	root.Flags().SetInterspersed(false)
	root.SetHelpCommand(c.helpCommand())
	root.SetIn(c.stdin)
	root.SetOut(c.stdout)
	root.SetErr(c.stderr)
	root.AddCommand(c.runCommand(), c.checkCommand(), c.testCommand(), c.buildCommand(), c.keygenCommand(), c.inspectCommand(), c.disasmCommand(), c.docCommand(), c.versionCommand())
	return root
}

// helpCommand is `kavun help [command]`: cobra's, except that an unknown topic is a wrong command line — an error
// on stderr, exit 2 — where cobra's prints the usage and succeeds.
func (c *cli) helpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "help [flags] [command]",
		Short: "Help about any command",
		Long:  "Help provides help for any command: kavun help <command>.",
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			var names []cobra.Completion
			target, _, err := cmd.Root().Find(args)
			if err != nil || target == nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			for _, sub := range target.Commands() {
				if sub.IsAvailableCommand() && strings.HasPrefix(sub.Name(), toComplete) {
					names = append(names, cobra.CompletionWithDesc(sub.Name(), sub.Short))
				}
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			target, _, err := cmd.Root().Find(args)
			if err != nil || target == nil {
				return withHint(usageError("Error: unknown help topic %q", strings.Join(args, " ")), "list the commands: kavun help")
			}
			target.InitDefaultHelpFlag()
			return target.Help()
		},
	}
}

// versionCommand is `kavun version`: the version, then the build date and commit when the build set them.
func (c *cli) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ver := "Kavun " + version
			if date != "unknown" {
				ver += " " + date
			}
			if commit != "none" {
				ver += " " + commit
			}
			fmt.Fprintln(c.stdout, ver)
			return nil
		},
	}
}

// addOptimizeFlag adds -O / --optimize to f; of says what the level applies to ("" for the program).
func addOptimizeFlag(f *pflag.FlagSet, opt *int, of string) {
	f.IntVarP(opt, "optimize", "O", 0, "optimization level `n`"+of+": 0, 1, 2 or 3 (-O2, -O 2)")
}

// addMountFlag adds --mount prefix=dir to f, repeatable.
func addMountFlag(f *pflag.FlagSet, mounts *mountFlags) {
	f.Var(mounts, "mount", "mount a directory of source modules under a prefix (repeatable); dir is resolved\nagainst the working directory")
}

// addErrorFlags adds the flags deciding how an error is printed on stderr: --no-hints and --color.
func addErrorFlags(f *pflag.FlagSet, noHints *bool, color *string) {
	f.BoolVar(noHints, "no-hints", false, "do not print the hint line after an error")
	f.StringVar(color, "color", "auto", "colour errors in `mode` auto (stderr a terminal, NO_COLOR unset or empty, TERM not\ndumb), always or never")
}

// givenOptions answers the words cmd's options were given in — the words of the command line between the command's
// name and operands, its operands — without a '--' ending them; false when the command line is not of that shape.
func (c *cli) givenOptions(cmd *cobra.Command, operands []string) ([]string, bool) {
	raw := c.argv
	n := len(raw) - len(operands)
	if n < 1 || raw[0] != cmd.Name() || !slices.Equal(raw[n:], operands) {
		return nil, false
	}
	given := slices.Clone(raw[1:n])
	if len(given) > 0 && given[len(given)-1] == "--" {
		given = given[:len(given)-1]
	}
	return given, true
}

// optionsFirstHint is the hint of an operand of cmd that is one of its options, written after the operands (args)
// where options have ended: the command line again, the options it was given first, then every option among args
// (with the value it takes), then the operands — "options go before the files: kavun test --json a.kvn", noun naming
// the operands. "" when no operand names an option, an option lacks its value, no operand remains, a word is not one
// a shell reads as it is written, or the command does not parse the line written.
func (c *cli) optionsFirstHint(cmd *cobra.Command, args []string, noun string) string {
	given, ok := c.givenOptions(cmd, args)
	if !ok {
		return ""
	}
	var moved, operands []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		f := optionNamed(cmd.Flags(), a)
		if f == nil {
			operands = append(operands, a)
			continue
		}
		moved = append(moved, a)
		if f.NoOptDefVal == "" && !valueAttached(a) { // takes a value: the next word
			if i+1 == len(args) {
				return ""
			}
			i++
			moved = append(moved, args[i])
		}
	}
	if len(moved) == 0 || len(operands) == 0 {
		return ""
	}
	for _, w := range operands {
		if !shellWord(w) {
			return ""
		}
	}
	words := slices.Concat(given, moved, operands)
	if !shellSafe(words...) {
		return ""
	}
	fresh, _, err := c.rootCommand().Find([]string{cmd.Name()})
	if err != nil || fresh.Name() != cmd.Name() {
		return ""
	}
	fresh.InitDefaultHelpFlag()
	if err := fresh.ParseFlags(words); err != nil || len(fresh.Flags().Args()) != len(operands) {
		return ""
	}
	return hint.Fit("options go before the " + noun + ": kavun " + cmd.Name() + " " + strings.Join(words, " "))
}

// optionNamed answers the flag of flags that word, an operand, spells (--name, --name=value, -x, -xvalue for a
// flag taking a value), or nil.
func optionNamed(flags *pflag.FlagSet, word string) *pflag.Flag {
	switch {
	case strings.HasPrefix(word, "--") && len(word) > 2:
		name, _, _ := strings.Cut(word[2:], "=")
		return flags.Lookup(name)
	case strings.HasPrefix(word, "-") && len(word) == 2:
		return flags.ShorthandLookup(word[1:])
	case strings.HasPrefix(word, "-") && len(word) > 2:
		if f := flags.ShorthandLookup(word[1:2]); f != nil && f.NoOptDefVal == "" {
			return f
		}
	}
	return nil
}

// valueAttached reports whether word, an option, carries its value: --name=value, -xvalue.
func valueAttached(word string) bool {
	if strings.HasPrefix(word, "--") {
		return strings.Contains(word, "=")
	}
	return len(word) > 2
}

// setColor decides from the --color mode whether errors are coloured on w, the stream they are printed to (stderr
// for run and check, stdout for test); an unknown mode is a usage error. With colour on, a Windows console is
// switched to virtual terminal processing (restored when Main returns).
func (c *cli) setColor(mode string, w io.Writer) error {
	colorErrors, err := useColor(mode, isTerminal(w), c.getenv)
	if err != nil {
		return usageErrorOf(err)
	}
	c.colorErrors = colorErrors
	if colorErrors && c.restoreConsole == nil {
		if restore, err := termenv.EnableVirtualTerminalProcessing(termenv.NewOutput(w)); err == nil {
			c.restoreConsole = restore
		}
	}
	return nil
}

// fail reports err, the program's failure, and answers the exit-1 error: as diagnostic records under --json (the
// CLI's own refusals and a load refusal of phase load, the hint left out under --no-hints), else as printError
// prints it.
func (c *cli) fail(err error) error {
	if c.jsonOut == nil {
		c.printError(err)
		return failure("")
	}
	ds := c.diagnostics(err)
	if c.noHints {
		for i := range ds {
			ds[i].Hint = ""
		}
	}
	if werr := diag.Write(c.jsonOut, ds...); werr != nil {
		return failure("Error: " + werr.Error())
	}
	return failure("")
}

// diagnostics answers err as diagnostic records: a refusal of the CLI's own as a load record, a program's error as
// kavun.Diagnose answers it, and any other error — none is expected — as a run record of its kind (internal when it
// has none).
func (c *cli) diagnostics(err error) []diag.Diagnostic {
	var ce *cliError
	if errors.As(err, &ce) {
		return []diag.Diagnostic{{
			Severity: diag.SeverityError, Phase: diag.PhaseLoad, Kind: ce.kind, Message: ce.msg, Hint: ce.hint, File: ce.file,
		}}
	}
	if ds := kavun.Diagnose(err); ds != nil {
		return ds
	}
	d := diag.Diagnostic{
		Severity: diag.SeverityError, Phase: diag.PhaseRun, Kind: errs.KindInternal, Message: err.Error(),
		Category: errs.CategorySystem.String(), Fatal: true,
	}
	if e := errs.AsError(err); e != nil {
		d.Kind, d.Message, d.Category, d.Fatal = e.Kind, e.Message, e.Category.String(), e.IsFatal()
	}
	return []diag.Diagnostic{d}
}

// cliError is a refusal the kavun command reports itself, of a program it does not run: a compiled file refused at
// load (err, one of vm's load sentinels) and the key gate's refusal of source (D-30, err nil). Its text is
// "Error: <msg>"; hint is the CLI's advice; kind and file make its diagnostic (phase load).
type cliError struct {
	msg  string
	hint string
	kind string
	file string
	err  error
}

func (e *cliError) Error() string { return "Error: " + e.msg }
func (e *cliError) Unwrap() error { return e.err }

// printError prints err to stderr as the CLI shows an error: coloured when --color decided so, with its hint unless
// --no-hints.
func (c *cli) printError(err error) {
	if c.colorErrors {
		_, _ = fmt.Fprintln(c.stderr, ColorErrorText(err, !c.noHints))
	} else {
		_, _ = fmt.Fprintln(c.stderr, ErrorText(err, !c.noHints))
	}
}

// ErrorText renders err as the CLI prints it: its text, and — when hints is set and the error has a hint (a runtime
// error's Hint(), a compile or parse error's Hint) — a "\thint: <text>" line directly after its first line, so ahead
// of the trace lines.
func ErrorText(err error, hints bool) string {
	text := err.Error()
	if !hints {
		return text
	}
	h := errorHint(err)
	if h == "" {
		return text
	}
	first, rest, more := strings.Cut(text, "\n")
	text = first + "\n\thint: " + h
	if more {
		text += "\n" + rest
	}
	return text
}

// errorHint answers the hint err carries, or "".
func errorHint(err error) string {
	var le *cliError
	var re *vm.RuntimeError
	var ce *compiler.CompilerError
	var pe *parser.Error
	switch {
	case errors.As(err, &le):
		return le.hint
	case errors.As(err, &re):
		return re.Hint()
	case errors.As(err, &ce):
		return ce.Hint
	case errors.As(err, &pe):
		return pe.Hint
	}
	return ""
}
