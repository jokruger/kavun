package main

// This file holds the compiled-file commands: `kavun build`, `kavun keygen` and `kavun inspect` (D-18, D-19).

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/vm"
)

// compiledFileExt is the extension `kavun build` gives its output by default. It tells a person what the file is;
// run decides by content (D-06), and a .kvc file does not take the run shortcut.
const compiledFileExt = ".kvc"

// buildOptions are the flags of `kavun build`.
type buildOptions struct {
	output  string
	opt     int
	keyFile string
	mounts  mountFlags
	noHints bool
	color   string
}

// buildCommand is `kavun build [flags] <file.kvn>`: compile, sign when a key is set, write <stem>.kvc beside the
// source unless -o names the output.
func (c *cli) buildCommand() *cobra.Command {
	var opts buildOptions
	cmd := &cobra.Command{
		Use:   "build [flags] <file.kvn>",
		Short: "Compile a source file into a compiled file",
		Long: `Compile a source file. The output is <stem>.kvc beside the source unless -o names another file; an
existing output is replaced, the source itself never. With a key (--key, default $` + keyFileEnv + `) the
output is signed, and kavun run --key refuses it unless the signature verifies. Prints the output path.`,
		Example: `  kavun build app.kvn
  kavun build -O2 -o myapp app.kvn
  kavun build --key app.key app.kvn`,
		Args: c.exactOperands(1, "a source file", "file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c.noHints = opts.noHints
			if err := c.setColor(opts.color, c.stderr); err != nil {
				return err
			}
			oc, err := optimization(opts.opt)
			if err != nil {
				return err
			}
			signer, _, err := c.loadSigner(opts.keyFile)
			if err != nil {
				return usageErrorOf(err)
			}
			input := args[0]
			data, err := os.ReadFile(input)
			if err != nil {
				return usageErrorOf(err)
			}
			if isBytecode(data) { // content decides, as for run and check
				return withHint(usageError("Error: %s holds a compiled program", input), "build the source it was built from")
			}
			output := opts.output
			if output == "" {
				output = filepath.Join(filepath.Dir(input), basename(input)+compiledFileExt)
			}
			if sameFile(input, output) {
				return withHint(usageError("Error: the output %s is the source file", output), c.otherOutputHint(cmd, input))
			}
			abs, err := filepath.Abs(input)
			if err != nil {
				return usageErrorOf(err)
			}
			blankShebang(data)
			bytecode, err := compileProgram(data, filepath.Base(abs), filepath.Dir(abs), oc, opts.mounts, false)
			if err != nil {
				var me *mountError
				if errors.As(err, &me) {
					return usageErrorOf(err)
				}
				c.printError(err)
				return failure("")
			}
			if err := writeBytecode(bytecode, output, signer); err != nil {
				var pe *fs.PathError
				if errors.As(err, &pe) && pe.Op == "open" { // the output cannot be created: a wrong operand (D-15)
					return usageErrorOf(err)
				}
				return failure("Error: " + err.Error())
			}
			fmt.Fprintln(c.stdout, output)
			return nil
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false)
	f.StringVarP(&opts.output, "output", "o", "", "the output `file` (default: <stem>.kvc beside the source)")
	addOptimizeFlag(f, &opts.opt, "")
	f.StringVar(&opts.keyFile, "key", "", "key `file` signing the output (default $"+keyFileEnv+")")
	addMountFlag(f, &opts.mounts)
	addErrorFlags(f, &opts.noHints, &opts.color)
	return cmd
}

// otherOutputHint is the hint of a build whose output would be its source, input: the command line again with
// another output — <stem>.kvc beside the source, or <name>.kvc when that is the source — and the options it was given
// but -o. "" when a word is not one a shell reads as it is written.
func (c *cli) otherOutputHint(cmd *cobra.Command, input string) string {
	output := filepath.Join(filepath.Dir(input), basename(input)+compiledFileExt)
	if sameFile(input, output) {
		output = input + compiledFileExt
	}
	given, ok := c.givenOptions(cmd, []string{input})
	if !ok {
		return ""
	}
	var words []string
	for i := 0; i < len(given); i++ {
		f := optionNamed(cmd.Flags(), given[i])
		if f != nil && f.Name == "output" {
			if !valueAttached(given[i]) {
				i++ // the value, the next word
			}
			continue
		}
		words = append(words, given[i])
	}
	words = append(words, "-o", output, input)
	if !shellWord(input) || !shellSafe(words...) {
		return ""
	}
	return hint.Fit("name another output: kavun build " + strings.Join(words, " "))
}

// keygenCommand is `kavun keygen <path>`: a new signing key, owner-only, never overwriting a file.
func (c *cli) keygenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keygen <path>",
		Short: "Write a new signing key",
		Long: `Write a new random signing key to path, readable by its owner only. An existing file is never
overwritten: a replaced key would orphan everything signed with it.`,
		Example: `  kavun keygen app.key`,
		Args:    c.exactOperands(1, "the key file's path", "path"),
		// keygen takes no flags but -h: none in the usage line
		DisableFlagsInUseLine: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := GenerateKey(args[0]); err != nil {
				var pe *fs.PathError
				switch {
				case errors.Is(err, fs.ErrExist):
					return withHint(usageError("Error: %s exists", args[0]), "name a path that does not exist yet")
				case errors.As(err, &pe): // the key file cannot be created: a wrong operand (D-15)
					return usageErrorOf(pe)
				}
				return failure("Error: " + err.Error())
			}
			fmt.Fprintln(c.stdout, args[0])
			return nil
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// inspectCommand is `kavun inspect [--key k] <file>`: a compiled file's metadata; it changes nothing.
func (c *cli) inspectCommand() *cobra.Command {
	var keyFile string
	cmd := &cobra.Command{
		Use:   "inspect [flags] <file>",
		Short: "Print a compiled file's versions, signature, imports and bindings",
		Long: `Print a compiled file's versions (its and this engine's), whether it is signed — and, with a key
(--key, default $` + keyFileEnv + `), whether the signature verifies — the builtin modules it imports and its
bindings. It reports what kavun run would refuse instead of refusing.`,
		Example: `  kavun inspect app.kvc
  kavun inspect --key app.key app.kvc`,
		Args: c.exactOperands(1, "a compiled file", "file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			signer, _, err := c.loadSigner(keyFile)
			if err != nil {
				return usageErrorOf(err)
			}
			data, err := os.ReadFile(args[0])
			if err != nil {
				return usageErrorOf(err)
			}
			if !isBytecode(data) { // content decides, as for run
				return withHint(usageError("Error: %s is source, not a compiled file", args[0]), "inspect a file built by kavun build")
			}
			if err := PrintInfo(c.stdout, bytes.NewReader(data), signer); err != nil {
				return failure("Error: " + err.Error())
			}
			return nil
		},
	}
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringVar(&keyFile, "key", "", "key `file` verifying the signature (default $"+keyFileEnv+")")
	return cmd
}

// exactOperands answers the cobra argument check of a command taking n operands, what naming them in the error. An
// operand too many that names one of the command's options gets the hint writing the options first, noun naming the
// operands in it (optionsFirstHint).
func (c *cli) exactOperands(n int, what, noun string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		switch {
		case len(args) < n:
			return usageError("Error: kavun %s needs %s", cmd.Name(), what)
		case len(args) > n:
			return withHint(usageError("Error: kavun %s takes %s, got also %q", cmd.Name(), what, args[n]),
				c.optionsFirstHint(cmd, args, noun))
		}
		return nil
	}
}

// sameFile answers whether the paths a and b name the same file: the same absolute path, or one file reached by
// two paths.
func sameFile(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA == nil && errB == nil && absA == absB {
		return true
	}
	stA, errA := os.Stat(a)
	stB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(stA, stB)
}

// writeBytecode writes bytecode into outputFile, replacing what it holds, signed when signer is not nil. A new file
// is created as os.Create does (0666 before the umask): a compiled file is data, run by kavun run.
func writeBytecode(bytecode *vm.Bytecode, outputFile string, signer vm.Signer) (err error) {
	out, err := os.OpenFile(outputFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
		} else {
			err = out.Close()
		}
	}()
	return bytecode.Encode(out, signer)
}

// GenerateKey writes a new random signing key — vm.MinHMACKeyLen bytes from crypto/rand, one line of hex — to path,
// readable by its owner only. It never overwrites a file: a replaced key would orphan everything signed with it.
func GenerateKey(path string) error {
	key := make([]byte, vm.MinHMACKeyLen)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	if _, err := fmt.Fprintln(f, hex.EncodeToString(key)); err != nil {
		_ = f.Close()
		return fmt.Errorf("generate key: %w", err)
	}
	return f.Close()
}

// loadSigner answers the HMAC signer of the key file at path, or of $KAVUN_KEY_FILE when path is empty, and the key
// file's path; nil and "" when neither names one (compiled files are then written unsigned and run unchecked).
func (c *cli) loadSigner(path string) (vm.Signer, string, error) {
	if path == "" {
		path = c.getenv(keyFileEnv)
	}
	if path == "" {
		return nil, "", nil
	}
	signer, err := readKeyFile(path)
	return signer, path, err
}

// readKeyFile answers the HMAC signer of the key file at path: one line of hex, at least vm.MinHMACKeyLen bytes.
func readKeyFile(path string) (vm.Signer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("key file %s: not one line of hex: %w", path, err)
	}
	if len(key) < vm.MinHMACKeyLen {
		return nil, &hintedError{
			msg:  fmt.Sprintf("key file %s: key too short: %d bytes (min: %d)", path, len(key), vm.MinHMACKeyLen),
			hint: "generate a key: kavun keygen <new path>",
		}
	}
	return vm.HMACSigner(key), nil
}

// PrintInfo prints a compiled file's metadata beside this engine's: the versions, whether it is signed (and, with a
// signer, whether the signature verifies), the builtin modules it imports and its binding names. It reports what
// Decode would refuse instead of refusing.
func PrintInfo(w io.Writer, r io.Reader, signer vm.Signer) error {
	info, err := vm.Inspect(r, signer)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "core version:  %s (this engine: %s)\n", info.Core, vm.CoreVersion())
	fmt.Fprintf(w, "host version:  %s (this process: %s)\n", info.Host, core.HostVersion())
	switch {
	case !info.Signed && signer == nil:
		fmt.Fprintln(w, "signed:        no")
	case !info.Signed:
		fmt.Fprintln(w, "signed:        no (refused with this key)")
	case signer == nil:
		fmt.Fprintln(w, "signed:        yes (not checked: no key)")
	case info.Verify == nil:
		fmt.Fprintln(w, "signed:        yes, signature valid")
	default:
		fmt.Fprintln(w, "signed:        yes, signature INVALID")
	}
	if info.Bytecode == nil {
		fmt.Fprintf(w, "payload:       unreadable (%v)\n", info.PayloadErr)
		return nil
	}
	imports := make([]string, 0, len(info.Bytecode.Imports))
	for _, t := range info.Bytecode.Imports {
		if def := core.ModuleByType(t); def != nil {
			imports = append(imports, def.Name)
		} else {
			imports = append(imports, fmt.Sprintf("<unknown module %d>", t))
		}
	}
	fmt.Fprintf(w, "imports:       %s\n", listOrNone(imports))
	bindings := make([]string, len(info.Bytecode.Bindings))
	for i := range bindings {
		bindings[i] = info.Bytecode.BindingDecl(i)
	}
	fmt.Fprintf(w, "bindings:      %s\n", listOrNone(bindings))
	return nil
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

// basename answers the file name of s without its extension.
func basename(s string) string {
	s = filepath.Base(s)
	n := strings.LastIndexByte(s, '.')
	if n > 0 {
		return s[:n]
	}
	return s
}
