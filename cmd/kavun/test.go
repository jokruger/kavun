package main

// This file holds `kavun test`: run each named file and hold its `// =>` and `// Error:` lines, as the doc-example
// runner holds an example's (D-20, D-21, D-22).

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/reference/examples"
	"github.com/jokruger/kavun/vm"
)

// testOptions are the flags of `kavun test`.
type testOptions struct {
	mounts  mountFlags
	json    bool
	noHints bool
	color   string
	verbose bool
}

// testCommand is `kavun test [flags] <file>…`.
func (c *cli) testCommand() *cobra.Command {
	var opts testOptions
	cmd := &cobra.Command{
		Use:   "test [flags] <file>…",
		Short: "Test source files: run each and check its // => and // Error: lines",
		Long: `Test the source files named: each runs as one script, and passes when every check line holds and it
runs to its end without an unexpected raise (require is the assertion).

  expr   // => <render>     the expression's value, as format() spells it, is <render>
  stmt   // Error: <kind>   the statement raises an error of that kind

Exactly the files named run: no directory is searched (a directory is refused) and no name is special;
the shell selects them (kavun test rules/*_test.kvn). Each file runs as kavun run runs it: its
directory the root mount, --mount adds more, every builtin module granted. Its standard input is empty
and its output discarded; os.args() is the file's path.

The report goes to stdout, quiet on success: each failing check (and with -v every check), each
problem — an error of the file's parse, compile or run — then a line per file and a total. With
--json, each failure is one diagnostic record (JSON Lines) instead — a failing check is of phase test,
kind check_failed, with want and got — and a passing file writes nothing.

A file that calls os.exit is reported as a problem (the checks it ran before are reported too), and
the next file runs. A layout problem — a check comment where no statement ends, an empty check, unbalanced
brackets — or a compile error stops the file before it runs: its line counts the checks not run.

Exit codes: 0 every file passes; 1 a file does not; 2 the command line is wrong (an unknown flag, no
file, a directory, stdin, a compiled file, a file that cannot be read).`,
		Example: `  kavun test rules_test.kvn
  kavun test -v rules/*_test.kvn
  kavun test --json --mount vendor/fin=../shared/fin rules_test.kvn`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usageError("Error: kavun test needs one or more files")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.test(&opts, cmd, args)
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false)
	addMountFlag(f, &opts.mounts)
	f.BoolVar(&opts.json, "json", false, "report each failure as a diagnostic record (JSON Lines) on stdout")
	f.BoolVar(&opts.noHints, "no-hints", false, "do not print the hint line after an error")
	f.StringVar(&opts.color, "color", "auto", "colour errors in `mode` auto (stdout a terminal, NO_COLOR unset or empty, TERM not\ndumb), always or never")
	f.BoolVarP(&opts.verbose, "verbose", "v", false, "list every check, the passing ones too")
	return cmd
}

// testFile is a test file as read: the path as named, its directory (the root mount) and its source.
type testFile struct {
	path string
	dir  string
	src  []byte
}

// testItem is one line of a file's report: a check or a problem, its record and its text.
type testItem struct {
	line int
	d    diag.Diagnostic
	text string
	fail bool
}

// test tests the files at paths: every one is read first — a directory, stdin, a compiled file, a file that cannot
// be read is a wrong command line (exit 2) before any runs — then each is tested in turn and reported.
func (c *cli) test(opts *testOptions, cmd *cobra.Command, paths []string) error {
	c.noHints = opts.noHints
	if err := c.setColor(opts.color, c.stdout); err != nil {
		return err
	}
	files := make([]testFile, 0, len(paths))
	for _, path := range paths {
		f, err := readTestFile(path)
		if err != nil {
			if _, serr := os.Stat(path); errors.Is(serr, fs.ErrNotExist) {
				err = withHint(err, c.optionsFirstHint(cmd, paths, "files"))
			}
			return err
		}
		files = append(files, f)
	}

	failed := 0
	for _, f := range files {
		r, err := c.testOne(opts, f)
		if err != nil {
			return err
		}
		if r.failedChecks > 0 || r.problems > 0 {
			failed++
		}
		if err := c.reportFile(opts, f, r); err != nil {
			return failure("Error: " + err.Error())
		}
	}
	if !opts.json {
		if failed > 0 {
			fmt.Fprintf(c.stdout, "FAIL  %d of %s\n", failed, plural(len(files), "file"))
		} else {
			fmt.Fprintf(c.stdout, "ok    %s\n", plural(len(files), "file"))
		}
	}
	if failed > 0 {
		return failure("")
	}
	return nil
}

// readTestFile reads the test file at path. A directory, stdin ("-"), a compiled program and a file that cannot be
// read are wrong input, exit 2.
func readTestFile(path string) (testFile, error) {
	if path == stdinArg {
		return testFile{}, usageError("Error: kavun test takes files, not stdin ('-')")
	}
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		return testFile{}, withHint(usageError("Error: %s is a directory", path), directoryHint(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return testFile{}, usageErrorOf(err)
	}
	if isBytecode(data) {
		return testFile{}, withHint(usageError("Error: %s holds a compiled program", path),
			"test the source it was built from")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return testFile{}, usageErrorOf(err)
	}
	blankShebang(data)
	return testFile{path: path, dir: filepath.Dir(abs), src: data}, nil
}

// fileReport is what testing one file found: the report's items in line order, the number of checks evaluated, of
// failing checks, of problems, and of the check comments that did not run because the file was stopped before it
// ran (a parse, compile or layout problem).
type fileReport struct {
	items                                 []testItem
	checks, failedChecks, problems, unrun int
}

// testOne tests f: parsed and compiled as written first (kavun.Script.Check: a parse or compile error is the file's
// one problem, and it does not run), then run by the doc-example runner as one example. A mount that does not open
// is a wrong command line (exit 2).
func (c *cli) testOne(opts *testOptions, f testFile) (r fileReport, err error) {
	s := kavun.NewScript(slices.Clone(f.src))
	s.SetFileName(f.path)
	s.AllowAllModules() // as run grants them
	closeMounts, err := openMounts(f.dir, opts.mounts, s.MountModules)
	defer closeMounts()
	if err != nil {
		return r, usageErrorOf(err)
	}
	if ds := s.Check(); ds != nil {
		for _, d := range ds {
			r.items = append(r.items, testItem{line: d.Line, d: d, text: DiagnosticText(d, !c.noHints, c.colorErrors), fail: true})
		}
		r.problems = len(ds)
		for _, l := range strings.Split(string(f.src), "\n") {
			if lc := examples.ClassifyLine(l); lc.Render != "" || lc.ErrKind != "" { // a check comment, an empty one not counted
				r.unrun++
			}
		}
		return r, nil
	}

	var closeRunMounts func()
	runner := examples.Runner{
		Script: func(sc *kavun.Script) {
			sc.AllowAllModules()
			// the mounts opened above, again for this script: Check has just opened them
			closeRunMounts, _ = openMounts(f.dir, opts.mounts, sc.MountModules)
		},
		VM: func() *vm.VM {
			machine, err := vm.NewVM(vm.Limits{})
			if err != nil {
				return nil
			}
			machine.AllowAllModules()
			machine.SetArgs([]string{f.path})
			machine.SetStdin(bytes.NewReader(nil))
			machine.SetStdout(io.Discard)
			return machine
		},
		Timeout: -1, // a file runs as long as it takes, as kavun run runs it
	}
	res := runner.Run(examples.FromFile(f.path, f.src))
	if closeRunMounts != nil {
		closeRunMounts()
	}

	for _, ch := range res.Checks {
		r.checks++
		if !ch.OK {
			r.failedChecks++
			d := checkDiagnostic(ch)
			r.items = append(r.items, testItem{line: ch.Pos.Line, d: d, text: ch.String(), fail: true})
		} else if opts.verbose {
			r.items = append(r.items, testItem{line: ch.Pos.Line, text: ch.String()})
		}
	}
	for _, p := range res.Problems {
		r.problems++
		r.items = append(r.items, c.problemItem(f, p))
	}
	r.unrun = res.NotRun
	slices.SortStableFunc(r.items, func(a, b testItem) int { return a.line - b.line })
	return r, nil
}

// checkDiagnostic is the record of a failing check: phase test, kind check_failed, at the check's comment, with the
// expected and the actual value.
func checkDiagnostic(ch examples.Check) diag.Diagnostic {
	d := diag.Diagnostic{
		Severity: diag.SeverityError, Phase: diag.PhaseTest, Kind: errs.KindCheckFailed,
		File: ch.Pos.Filename, Line: ch.Pos.Line, Col: ch.Pos.Column, Want: ch.Want, Got: ch.Got,
	}
	switch {
	case ch.Kind == examples.LineError && ch.Got == "":
		d.Message = fmt.Sprintf("expected a raise of %s, got no raise", ch.Want)
	case ch.Kind == examples.LineError:
		d.Message = fmt.Sprintf("expected a raise of %s, got a raise of %s: %s", ch.Want, ch.Got, ch.Error)
	case ch.Kind == examples.LineResultType:
		d.Message = fmt.Sprintf("expected a value of the declared result %s, got %s", ch.Want, ch.Got)
	default:
		d.Message = fmt.Sprintf("expected %s, got %s", ch.Want, ch.Got)
	}
	return d
}

// problemItem is the report of a problem of file f: an unexpected raise as the run error it is (its record, its text
// as run prints it), an os.exit as a record of phase test, kind invalid_check, of the file (an exit has no position;
// reported after the checks the run reached), any other as such a record at its position.
func (c *cli) problemItem(f testFile, p examples.Problem) testItem {
	if exit, ok := errors.AsType[*vm.ExitError](p.Err); ok {
		d := diag.Diagnostic{
			Severity: diag.SeverityError, Phase: diag.PhaseTest, Kind: errs.KindInvalidCheck,
			Message: fmt.Sprintf("the file called os.exit(%d)", exit.Code), File: f.path,
		}
		return testItem{line: math.MaxInt, d: d, text: DiagnosticText(d, !c.noHints, c.colorErrors), fail: true}
	}
	if p.Err != nil {
		ds := c.diagnostics(p.Err)
		text := ErrorText(p.Err, !c.noHints)
		if c.colorErrors {
			text = ColorErrorText(p.Err, !c.noHints)
		}
		return testItem{line: p.Pos.Line, d: ds[0], text: text, fail: true}
	}
	d := diag.Diagnostic{
		Severity: diag.SeverityError, Phase: diag.PhaseTest, Kind: errs.KindInvalidCheck, Message: p.Message,
		File: p.Pos.Filename, Line: p.Pos.Line, Col: p.Pos.Column,
	}
	return testItem{line: p.Pos.Line, d: d, text: DiagnosticText(d, !c.noHints, c.colorErrors), fail: true}
}

// reportFile writes f's report: under --json its failures as records, else its items' text and its line, ok or
// FAIL with the counts.
func (c *cli) reportFile(opts *testOptions, f testFile, r fileReport) error {
	if opts.json {
		var ds []diag.Diagnostic
		for _, it := range r.items {
			if it.fail {
				d := it.d
				if opts.noHints {
					d.Hint = ""
				}
				ds = append(ds, d)
			}
		}
		return diag.Write(c.stdout, ds...)
	}
	var b strings.Builder
	for _, it := range r.items {
		b.WriteString(it.text)
		b.WriteByte('\n')
	}
	switch {
	case r.failedChecks == 0 && r.problems == 0:
		fmt.Fprintf(&b, "ok    %s  (%s)\n", f.path, plural(r.checks, "check"))
	case r.problems == 0:
		fmt.Fprintf(&b, "FAIL  %s  (%d of %s failed)\n", f.path, r.failedChecks, plural(r.checks, "check"))
	case r.unrun > 0:
		fmt.Fprintf(&b, "FAIL  %s  (%s, %s not run)\n", f.path, plural(r.problems, "problem"), plural(r.unrun, "check"))
	case r.failedChecks == 0:
		fmt.Fprintf(&b, "FAIL  %s  (%s)\n", f.path, plural(r.problems, "problem"))
	default:
		fmt.Fprintf(&b, "FAIL  %s  (%s, %d of %s failed)\n", f.path, plural(r.problems, "problem"), r.failedChecks, plural(r.checks, "check"))
	}
	_, err := io.WriteString(c.stdout, b.String())
	return err
}

// directoryHint is the hint of a directory named to kavun test: its .kvn files, through the shell's glob — "name
// its files: kavun test dir/*.kvn" — when the directory is written as a shell reads it as one word.
func directoryHint(dir string) string {
	glob := filepath.Join(dir, "*.kvn")
	if !shellWord(dir) {
		return ""
	}
	return hint.Fit("name its files: kavun test " + glob)
}

// plural answers "n word", the word in the plural unless n is 1.
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
