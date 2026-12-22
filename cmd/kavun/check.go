package main

// This file holds `kavun check`: parse and compile a source file as written, never run it (D-13, D-14, D-27).

import (
	"github.com/spf13/cobra"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/diag"
)

// checkOptions are the flags of `kavun check`.
type checkOptions struct {
	mounts  mountFlags
	json    bool
	noHints bool
	color   string
}

// checkCommand is `kavun check [flags] <file|->`.
func (c *cli) checkCommand() *cobra.Command {
	var opts checkOptions
	cmd := &cobra.Command{
		Use:   "check [flags] <file|->",
		Short: "Check a source file without running it: parse and compile",
		Long: `Check a source file (or stdin, '-'): parse it and compile it as it is written, with every check a
compile makes, and report the first error. It never runs the program. Compile-time errors are the same at
every optimization level, so check takes no -O. A clean file prints nothing.

The script's directory is the root mount (for stdin, the working directory); --mount adds more, and the
modules it imports are compiled and checked too. Every builtin module is granted. A compiled file is no
source: it is refused.

With --json, the error is written to stdout as one diagnostic record (JSON Lines) instead of text on
stderr. The exit code is 0 when the file is clean, 1 when it is not.`,
		Example: `  kavun check app.kvn
  kavun check --json app.kvn
  kavun check --mount vendor/fin=../shared/fin app.kvn`,
		Args: c.exactOperands(1, "a source file or '-' (stdin)", "file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.check(&opts, args[0])
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false)
	addMountFlag(f, &opts.mounts)
	f.BoolVar(&opts.json, "json", false, "report the error as a diagnostic record (JSON Lines) on stdout")
	addErrorFlags(f, &opts.noHints, &opts.color)
	return cmd
}

// check checks the source file at path, or stdin for "-", through kavun.Script.Check: its directory the root mount,
// every builtin module granted. Clean: nothing printed, nil. Else the diagnostics — text on stderr, or records on
// stdout under --json — and exit 1.
func (c *cli) check(opts *checkOptions, path string) error {
	c.noHints = opts.noHints
	if err := c.setColor(opts.color, c.stderr); err != nil {
		return err
	}
	p, err := c.readProgram(path)
	if err != nil {
		return err
	}
	if isBytecode(p.data) {
		what := p.arg0
		if p.arg0 == stdinArg {
			what = "stdin"
		}
		return withHint(usageError("Error: %s holds a compiled program", what), "check the source it was built from")
	}
	blankShebang(p.data)

	s := kavun.NewScript(p.data)
	s.SetFileName(p.name)
	s.AllowAllModules() // as run grants them
	closeMounts, err := openMounts(p.dir, opts.mounts, s.MountModules)
	defer closeMounts() // Check reads the modules
	if err != nil {
		return usageErrorOf(err)
	}
	ds := s.Check()
	if ds == nil {
		return nil
	}
	if opts.noHints {
		for i := range ds {
			ds[i].Hint = ""
		}
	}
	if opts.json {
		if err := diag.Write(c.stdout, ds...); err != nil {
			return failure("Error: " + err.Error())
		}
		return failure("")
	}
	for _, d := range ds {
		_, _ = c.stderr.Write([]byte(DiagnosticText(d, true, c.colorErrors) + "\n"))
	}
	return failure("")
}
