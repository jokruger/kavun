package main

// This file holds `kavun disasm`: a Python dis-shaped listing of a program's bytecode (D-23).

import (
	"bytes"
	"errors"

	"github.com/spf13/cobra"

	"github.com/jokruger/kavun/vm"
)

// disasmOptions are the flags of `kavun disasm`.
type disasmOptions struct {
	opt     int
	mounts  mountFlags
	keyFile string
	noHints bool
	color   string
}

// disasmCommand is `kavun disasm [flags] <file|->`.
func (c *cli) disasmCommand() *cobra.Command {
	var opts disasmOptions
	cmd := &cobra.Command{
		Use:   "disasm [flags] <file|->",
		Short: "Print a program's bytecode, instruction by instruction",
		Long: `Print the bytecode of a program — a source file compiled at the -O level given, or a compiled file
(built by kavun build) as it is: its content decides, as for kavun run. With a key (--key, default
$` + keyFileEnv + `) a compiled file is listed only when its signature verifies; source is compiled as usual.

The listing is shaped like Python's dis: the main function, then each function in the bytecode's pool,
each a header (name, definition, parameters, locals, free variables, max stack) and one row per
instruction: the source line where it changes, '>>' on a jump target, the offset, the opcode, the operands
it uses and, in parentheses, what they refer to. The text is for reading; it may change between releases.`,
		Example: `  kavun disasm app.kvn
  kavun disasm -O2 app.kvn
  kavun disasm --key app.key app.kvc`,
		Args: c.exactOperands(1, "a source or compiled file, or '-' (stdin)", "file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.disasm(&opts, args[0])
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false)
	addOptimizeFlag(f, &opts.opt, " source is compiled at")
	addMountFlag(f, &opts.mounts)
	f.StringVar(&opts.keyFile, "key", "", "key `file` verifying a compiled file (default $"+keyFileEnv+")")
	addErrorFlags(f, &opts.noHints, &opts.color)
	return cmd
}

// disasm lists the program at path, or stdin for "-": a compiled file decoded (verified under a key), source
// compiled at the -O level. A refusal at load and a compile error are printed as run prints them, exit 1.
func (c *cli) disasm(opts *disasmOptions, path string) error {
	c.noHints = opts.noHints
	if err := c.setColor(opts.color, c.stderr); err != nil {
		return err
	}
	oc, err := optimization(opts.opt)
	if err != nil {
		return err
	}
	signer, keyPath, err := c.loadSigner(opts.keyFile)
	if err != nil {
		return usageErrorOf(err)
	}
	p, err := c.readProgram(path)
	if err != nil {
		return err
	}
	var bytecode *vm.Bytecode
	if isBytecode(p.data) {
		bytecode = &vm.Bytecode{}
		if err := bytecode.Decode(bytes.NewReader(p.data), signer); err != nil {
			return c.fail(loadRefusal(err, p, keyPath))
		}
	} else {
		blankShebang(p.data)
		bytecode, err = compileProgram(p.data, p.name, p.dir, oc, opts.mounts, false)
		if err != nil {
			var me *mountError
			if errors.As(err, &me) {
				return usageErrorOf(err)
			}
			return c.fail(err)
		}
	}
	if err := bytecode.Disassemble(c.stdout); err != nil {
		return failure("Error: " + err.Error())
	}
	return nil
}
