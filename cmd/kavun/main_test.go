package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/cmd/kavun/internal/mdterm"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// mainEnv makes the test binary the kavun command (TestMain): a test that needs a process of its own — the script's
// own output, os.exit — runs it with this variable set.
const mainEnv = "KAVUN_CLI_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(mainEnv) == "1" {
		os.Exit(Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// kavunProcess runs the kavun command in a process of its own, in dir, with stdin, and answers its exit code, stdout
// and stderr.
func kavunProcess(t *testing.T, dir, stdin string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), mainEnv+"=1", keyFileEnv+"=")
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatalf("kavun %v: %v", args, err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

// kavunRun runs the kavun command in this process with stdin and answers its exit code and what it wrote to stdout
// and stderr (a script's own output goes to the process's stdout, not here).
func kavunRun(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	c := newCLI(strings.NewReader(stdin), &out, &errOut)
	c.getenv = func(k string) string {
		if k == "NO_COLOR" {
			return "1"
		}
		return os.Getenv(k)
	}
	code := c.main(args)
	return code, out.String(), errOut.String()
}

// writeFile writes content to name in dir and answers its path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// compiledFile builds src (kavun build) into a file named name in dir, signed with the key file at keyPath when it is
// not "", and answers its path.
func compiledFile(t *testing.T, dir, name, src, keyPath string) string {
	t.Helper()
	in := writeFile(t, dir, "src.kvn", src)
	out := filepath.Join(dir, name)
	args := []string{"build", "-o", out}
	if keyPath != "" {
		args = append(args, "--key", keyPath)
	}
	code, _, errOut := kavunRun(t, "", append(args, in)...)
	require.Equal(t, 0, code, errOut)
	return out
}

// followHint answers the command line the hint line of errOut writes — its words after "kavun " — once the hint
// keeps the style and starts with prefix.
func followHint(t *testing.T, errOut, prefix string) []string {
	t.Helper()
	_, h, ok := strings.Cut(errOut, "\thint: ")
	require.True(t, ok, errOut)
	h, _, _ = strings.Cut(h, "\n")
	require.NoError(t, hint.CheckStyle(h))
	require.True(t, strings.HasPrefix(h, prefix), "%q: %s", prefix, h)
	_, line, ok := strings.Cut(h, "kavun ")
	require.True(t, ok, h)
	return strings.Fields(line)
}

// compileFile compiles src as kavun run and build compile the source file at path (compileProgram, O0): its
// directory the root mount, mounts beside it.
func compileFile(src []byte, path string, mounts mountFlags) (*vm.Bytecode, error) {
	return compileProgram(src, filepath.Base(path), filepath.Dir(path), compiler.O0(), mounts, false)
}

// runFile compiles and runs src as kavun run runs the source file at path, and answers the program's error.
func runFile(src []byte, path string, mounts mountFlags) error {
	bytecode, err := compileFile(src, path, mounts)
	if err != nil {
		return err
	}
	return runBytecode(bytecode, nil, []string{path})
}

// D-01: a first word ending in .kvn runs the script and every later word is the script's; any other first word names
// a command — an unknown one is refused with suggestions; bare kavun prints the usage. All three refusals exit 2.
func TestDispatch(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	app := writeFile(t, dir, "app.kvn", "x := 1\n")
	writeFile(t, dir, "args.kvn", "import(\"io\").print(import(\"os\").args())\n")

	code, out, errOut := kavunRun(t, "", app)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "", out+errOut)
	code, out, errOut = kavunProcess(t, dir, "", "args.kvn")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"args.kvn\"]\n", out)

	// the shortcut takes no kavun flags: they are the script's
	code, out, errOut = kavunProcess(t, dir, "", "args.kvn", "-O9", "--nope", "--", "x")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"args.kvn\", \"-O9\", \"--nope\", \"--\", \"x\"]\n", out)

	code, out, errOut = kavunRun(t, "")
	require.Equal(t, 2, code)
	require.Equal(t, "", out)
	require.True(t, strings.HasPrefix(errOut, "Usage:\n  kavun <file>.kvn [args…]\n  kavun [command]\n"), errOut)

	code, _, errOut = kavunRun(t, "", "bild", "app.kvn")
	require.Equal(t, 2, code)
	require.Equal(t, "Error: unknown command \"bild\" for \"kavun\"\n\nDid you mean this?\n\tbuild\nRun 'kavun --help' for usage.\n", errOut)

	code, _, errOut = kavunRun(t, "", "chek", "app.kvn")
	require.Equal(t, 2, code)
	require.True(t, strings.HasPrefix(errOut, "Error: unknown command \"chek\" for \"kavun\"\n"), errOut)

	// only .kvn takes the shortcut: a compiled file runs through kavun run — the hint followed, the script's
	// arguments kept; a word that names no file gets none
	kvc := compiledFile(t, dir, "app.kvc", "x := 1\n", "")
	code, _, errOut = kavunRun(t, "", kvc, "a", "-b")
	require.Equal(t, 2, code)
	require.Equal(t, "Error: unknown command \""+kvc+"\" for \"kavun\"\n\thint: run it: kavun run "+kvc+" a -b\nRun 'kavun --help' for usage.\n", errOut)
	code, _, errOut = kavunRun(t, "", followHint(t, errOut, "run it: kavun ")...)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "nosuch")
	require.Equal(t, 2, code)
	require.False(t, strings.Contains(errOut, "hint:"), errOut)

	// a flag before the command names the order; the hint, when run takes the line, followed
	code, _, errOut = kavunRun(t, "", "-O2", app)
	require.Equal(t, 2, code)
	require.Equal(t, "Error: unknown flag -O2: kavun takes no options before its command\n\thint: options follow their command: kavun run -O2 "+app+"\nRun 'kavun --help' for usage.\n", errOut)
	for _, args := range [][]string{{"-O2", app}, {"--json", app}, {"-O", "2", app, "x"}, {"--version"}} {
		code, _, errOut = kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%q", args)
		h := followHint(t, errOut, "")
		code, _, errOut = kavunRun(t, "", h...)
		require.Equal(t, 0, code, "%q → %q: %s", args, h, errOut)
	}
	for _, args := range [][]string{{"-zz", app}, {"-O2"}, {"--json", "my app.kvn"}} {
		_, _, errOut = kavunRun(t, "", args...)
		require.False(t, strings.Contains(errOut, "hint:"), "%q: %s", args, errOut)
	}
	// '-' and '--' are no flags: each is named for what it is
	code, _, errOut = kavunRun(t, "", "-")
	require.Equal(t, 2, code)
	require.Equal(t, "Error: unknown command \"-\" for \"kavun\"\n\thint: read the script from stdin: kavun run -\nRun 'kavun --help' for usage.\n", errOut)
	code, out, errOut = kavunRun(t, "1 + 1", followHint(t, errOut, "read the script from stdin: kavun ")...)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "", out)
	for _, args := range [][]string{{"--"}, {"--", app}} {
		code, _, errOut = kavunRun(t, "", args...)
		require.Equal(t, 2, code)
		require.True(t, strings.HasPrefix(errOut, "Error: kavun takes no options before its command, so no '--'\n"), errOut)
	}
	require.True(t, strings.Contains(errOut, "\thint: write it after run: kavun run -- "+app+"\n"), errOut)
	code, _, errOut = kavunRun(t, "", followHint(t, errOut, "write it after run: kavun ")...)
	require.Equal(t, 0, code, errOut)

	code, _, errOut = kavunRun(t, "", "run", "--nope", app)
	require.Equal(t, 2, code)
	require.Equal(t, "Error: unknown flag: --nope\nRun 'kavun run --help' for usage.\n", errOut)

	// a missing input file is a wrong command line, reported as every other one
	code, _, errOut = kavunRun(t, "", filepath.Join(dir, "missing.kvn"))
	require.Equal(t, 2, code)
	require.True(t, strings.HasPrefix(errOut, "Error: open "+filepath.Join(dir, "missing.kvn")+": "), errOut)
	require.True(t, strings.HasSuffix(errOut, "\nRun 'kavun --help' for usage.\n"), errOut)
	code, _, errOut = kavunRun(t, "", "run", filepath.Join(dir, "missing.kvn"))
	require.Equal(t, 2, code)
	require.True(t, strings.HasSuffix(errOut, "\nRun 'kavun run --help' for usage.\n"), errOut)

	code, out, _ = kavunRun(t, "", "help")
	require.Equal(t, 0, code)
	require.True(t, strings.Contains(out, "Available Commands:"), out)
	code, out, _ = kavunRun(t, "", "help", "run")
	require.Equal(t, 0, code)
	require.True(t, strings.Contains(out, "kavun run [flags] -e <code> [args…]"), out)
	// an unknown help topic is a wrong command line
	code, out, errOut = kavunRun(t, "", "help", "bogus")
	require.Equal(t, 2, code)
	require.Equal(t, "", out)
	require.Equal(t, "Error: unknown help topic \"bogus\"\n\thint: list the commands: kavun help\nRun 'kavun help --help' for usage.\n", errOut)
	code, out, _ = kavunRun(t, "", followHint(t, errOut, "list the commands: kavun ")...)
	require.True(t, code == 0 && strings.Contains(out, "Available Commands:"), out)
	code, _, _ = kavunRun(t, "", "help", "run", "bogus") // a command's help, whatever follows it
	require.Equal(t, 0, code)
	code, out, _ = kavunRun(t, "", "run", "--help")
	require.Equal(t, 0, code)
	require.True(t, strings.Contains(out, "kavun run [flags] -e <code> [args…]"), out)
	code, out, _ = kavunRun(t, "", "version")
	require.Equal(t, 0, code)
	require.Equal(t, "Kavun dev\n", out)
	code, out, _ = kavunRun(t, "", "completion", "bash")
	require.Equal(t, 0, code)
	require.True(t, strings.Contains(out, "kavun"), out)
}

// D-03: options end at the first operand; for run, every argument after the program is the script's.
func TestRunArgumentOrder(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	app := writeFile(t, dir, "app.kvn", "import(\"io\").print(import(\"os\").args())\n")

	code, out, errOut := kavunProcess(t, dir, "", "run", "-O2", "app.kvn", "-O9", "x", "--", "--color", "y")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"app.kvn\", \"-O9\", \"x\", \"--\", \"--color\", \"y\"]\n", out)

	code, out, errOut = kavunProcess(t, dir, "", "run", "-O", "3", "--", "app.kvn", "a")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"app.kvn\", \"a\"]\n", out)

	code, out, errOut = kavunRun(t, "", "run", "-e", "1 + 2", "a", "-b")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "3\n", out)
	code, out, errOut = kavunRun(t, "", "run", "-e", "import(\"os\").args()", "a", "-b")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"-e\", \"a\", \"-b\"]\n", out)

	// a flag after the operand is an operand: build takes one
	code, _, errOut = kavunRun(t, "", "build", app, "-o", "x.kvc")
	require.Equal(t, 2, code)
	require.Equal(t, "Error: kavun build takes a source file, got also \"-o\"\nRun 'kavun build --help' for usage.\n", errOut)

	for _, args := range [][]string{{"run"}, {"run", "-O4", app}, {"run", "--color", "sometimes", app}, {"build"}, {"keygen"}, {"inspect"}, {"version", "x"}} {
		code, _, errOut := kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%q: %s", args, errOut)
	}
}

// D-06: run tells a compiled program from source by its content — the envelope's header, "KVN" and a tag length of
// at most vm.MaxTagLen — never by the file's name; stdin too.
func TestRunContentSniffing(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	for data, want := range map[string]bool{
		"KVN\x00\x00": true, "KVN\x00\x04rest": true, "KVN\x01\x04": false, "KVN := 1": false, "KVN\x00": false, "": false,
	} {
		require.Equal(t, want, isBytecode([]byte(data)), "%q", data)
	}

	dir := t.TempDir()
	prog := compiledFile(t, dir, "prog.kvn", "x := 1\n", "") // bytecode under a source name: it runs
	code, _, errOut := kavunRun(t, "", prog)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "run", prog)
	require.Equal(t, 0, code, errOut)

	for name, src := range map[string]string{
		"app.txt":  "#!/usr/bin/env -S kavun run\nx := 1\n", // source under another name: it compiles
		"app":      "x := 2\n",
		"kvn.kvn":  "KVN := 1\nrequire(KVN == 1, \"source\")\n",
		"empty.kv": "",
	} {
		code, _, errOut := kavunRun(t, "", "run", writeFile(t, dir, name, src))
		require.Equal(t, 0, code, "%s: %s", name, errOut)
	}

	data, err := os.ReadFile(prog)
	require.NoError(t, err)
	code, _, errOut = kavunRun(t, string(data), "run", "-")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "#!/usr/bin/env kavun\nx := 1\nraise(\"boom\")\n", "run", "-")
	require.Equal(t, 1, code)
	require.Equal(t, "Runtime Error: boom\n\tat (stdin):3:6 in (stdin)\n", errOut)

	// --key verifies a compiled file; a signed one runs with or without it
	keyPath := filepath.Join(dir, "app.key")
	require.NoError(t, GenerateKey(keyPath))
	signed := compiledFile(t, dir, "signed.kvc", "x := 1\n", keyPath)
	code, _, errOut = kavunRun(t, "", "run", "--key", keyPath, signed)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "run", signed)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "run", "--key", keyPath, prog)
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(errOut, "untrusted"), errOut)
	code, _, errOut = kavunRun(t, "", "run", "--key", filepath.Join(dir, "missing.key"), prog)
	require.Equal(t, 2, code, errOut)
}

// D-28: os.args() answers the script as the command line gave it — its path as given, "-" for stdin, "-e" for code —
// then the script's arguments; never the kavun binary or kavun's own flags. The shortcut and run alike, compiled
// files too.
func TestScriptArgs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.kvn", "import(\"io\").print(import(\"os\").args())\n")
	writeFile(t, dir, "sub/b.kvn", "import(\"io\").print(import(\"os\").args())\n")
	for _, c := range []struct {
		args  []string
		stdin string
		out   string
	}{
		{[]string{"a.kvn"}, "", `["a.kvn"]`},
		{[]string{"a.kvn", "x", "-y", "--", "-O2"}, "", `["a.kvn", "x", "-y", "--", "-O2"]`},
		{[]string{"./sub/b.kvn", "x"}, "", `["./sub/b.kvn", "x"]`},
		{[]string{"run", "-O2", "--no-hints", "a.kvn", "x"}, "", `["a.kvn", "x"]`},
		{[]string{"run", "--", "a.kvn", "--", "x"}, "", `["a.kvn", "--", "x"]`},
		{[]string{"run", "-", "z", "-e"}, "import(\"io\").print(import(\"os\").args())", `["-", "z", "-e"]`},
		{[]string{"run", "-e", "import(\"io\").print(import(\"os\").args())", "p", "q"}, "", `["-e", "p", "q"]`},
	} {
		code, out, errOut := kavunProcess(t, dir, c.stdin, c.args...)
		require.Equal(t, 0, code, "%q: %s", c.args, errOut)
		require.Equal(t, c.out+"\n", out, "%q", c.args)
	}

	// -e prints its last expression: in process
	t.Setenv(keyFileEnv, "")
	code, out, errOut := kavunRun(t, "", "run", "-e", "import(\"os\").args()", "p", "-q")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"-e\", \"p\", \"-q\"]\n", out)

	// a compiled file: its path as given to run
	t.Chdir(dir)
	code, _, errOut = kavunRun(t, "", "build", "-o", "a.kvc", "a.kvn")
	require.Equal(t, 0, code, errOut)
	code, out, errOut = kavunProcess(t, dir, "", "run", "a.kvc", "w")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "[\"a.kvc\", \"w\"]\n", out)
}

// D-30: with a key in effect (--key or $KAVUN_KEY_FILE), run executes only a compiled file whose signature verifies:
// source — a file, stdin, -e code — is refused, exit 1, with the hint naming how to run it without the key.
func TestKeyGate(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "app.key")
	require.NoError(t, GenerateKey(keyPath))
	app := writeFile(t, dir, "app.kvn", "x := 1\n")
	signed := compiledFile(t, dir, "signed.kvc", "x := 1\n", keyPath)
	plain := compiledFile(t, dir, "plain.kvc", "x := 1\n", "")
	const refusal = ", and a key is set (%s): only a compiled file whose signature verifies runs\n"

	// --key
	for _, c := range []struct {
		args  []string
		stdin string
		what  string
	}{
		{[]string{"run", "--key", keyPath, app}, "", app + " is source"},
		{[]string{"run", "--key", keyPath, "-"}, "x := 1", "stdin holds source"},
		{[]string{"run", "--key", keyPath, "-e", "1"}, "", "-e code is source"},
	} {
		code, out, errOut := kavunRun(t, c.stdin, c.args...)
		require.Equal(t, 1, code, "%q", c.args)
		require.Equal(t, "", out)
		require.Equal(t, "Error: "+c.what+fmt.Sprintf(refusal, "--key")+"\thint: run source without a key: leave out --key\n", errOut, "%q", c.args)
	}
	code, _, errOut := kavunRun(t, "", "run", "--key", keyPath, "--no-hints", app)
	require.Equal(t, 1, code)
	require.False(t, strings.Contains(errOut, "hint:"), errOut)
	code, _, errOut = kavunRun(t, "", "run", "--key", keyPath, signed)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "run", "--key", keyPath, plain)
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(errOut, "untrusted"), errOut)

	// $KAVUN_KEY_FILE: the shortcut too
	t.Setenv(keyFileEnv, keyPath)
	for _, args := range [][]string{{app}, {"run", app}, {"run", "-e", "1"}} {
		code, out, errOut := kavunRun(t, "", args...)
		require.Equal(t, 1, code, "%q", args)
		require.Equal(t, "", out)
		require.True(t, strings.Contains(errOut, fmt.Sprintf(refusal, "$"+keyFileEnv)), errOut)
		require.True(t, strings.HasSuffix(errOut, "\thint: run source without a key: unset "+keyFileEnv+"\n"), errOut)
	}
	// following the hint, the source runs
	require.NoError(t, os.Unsetenv(keyFileEnv))
	code, _, errOut = kavunRun(t, "", app)
	require.Equal(t, 0, code, errOut)
	t.Setenv(keyFileEnv, keyPath)
	code, _, errOut = kavunRun(t, "", "run", signed)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "run", plain)
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(errOut, "untrusted"), errOut)
	// both: the hint names both
	code, _, errOut = kavunRun(t, "", "run", "--key", keyPath, app)
	require.Equal(t, 1, code)
	require.True(t, strings.HasSuffix(errOut, "\thint: run source without a key: leave out --key and unset "+keyFileEnv+"\n"), errOut)
	require.NoError(t, hint.CheckStyle("run source without a key: leave out --key and unset "+keyFileEnv))
	require.NoError(t, os.Unsetenv(keyFileEnv)) // following it
	code, _, errOut = kavunRun(t, "", "run", app)
	require.Equal(t, 0, code, errOut)
	t.Setenv(keyFileEnv, keyPath)

	// the key is read before the content: a missing key refuses source as compiled files, exit 2
	code, _, errOut = kavunRun(t, "", "run", "--key", filepath.Join(dir, "missing.key"), app)
	require.Equal(t, 2, code, errOut)
	require.True(t, strings.HasPrefix(errOut, "Error: key file: "), errOut)
}

// D-15: a --mount directory that is missing or unreadable is unreadable input, exit 2, in run and build.
func TestMountUnreadable(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	app := writeFile(t, dir, "app.kvn", "x := 1\n")
	missing := filepath.Join(dir, "missing")
	notDir := writeFile(t, dir, "file.txt", "")
	for _, m := range []string{missing, notDir} {
		for _, args := range [][]string{
			{"run", "--mount", "x=" + m, app},
			{"run", "--mount", "x=" + m, "-e", "1"},
			{"build", "--mount", "x=" + m, "-o", filepath.Join(dir, "out.kvc"), app},
		} {
			code, out, errOut := kavunRun(t, "", args...)
			require.Equal(t, 2, code, "%q: %s", args, errOut)
			require.Equal(t, "", out)
			require.True(t, strings.HasPrefix(errOut, "Error: mount \"x\": "), errOut)
		}
	}
	_, err := os.Stat(filepath.Join(dir, "out.kvc"))
	require.True(t, errors.Is(err, os.ErrNotExist), "%v", err)
}

// D-05: with -e, a last statement that is an expression prints its value as a `// =>` line spells it, unless it is
// undefined; a statement prints nothing. Errors keep the positions the code wrote.
func TestRunExpr(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	for code, want := range map[string]string{
		"1 + 2":                        "3\n",
		`"abc".pad_start(5)`:           "\"  abc\"\n",
		"x := 1; x + 1":                "2\n",
		"[3, 1, 2].sort()":             "[1, 2, 3]\n",
		"{a: 1}":                       "{\"a\": 1}\n",
		"1.5":                          "1.5\n",
		"x := 1":                       "",
		"undefined":                    "",
		"f := func() {}; f()":          "",
		"if true { 5 }":                "",
		"x := 1; x++":                  "",
		"":                             "",
		"// nothing":                   "",
		"func(x) { return x }(7)":      "7\n",
		"type s = enum { a, b }; s.b":  "s.b\n",
		"import(\"math\").hypot(3, 4)": "5.0\n",
		"import(\"io\")":               "", // a module is no value: the import runs, nothing prints
		"(import(\"io\"))":             "",
	} {
		for _, level := range []string{"-O0", "-O3"} {
			exit, out, errOut := kavunRun(t, "", "run", level, "-e", code)
			require.Equal(t, 0, exit, "%s %q: %s", level, code, errOut)
			require.Equal(t, want, out, "%s %q", level, code)
		}
	}

	// a function literal takes no name from the store
	_, out, _ := kavunRun(t, "", "run", "-e", "func(x) { return x }")
	require.Equal(t, "<compiled-function:anonymous@(-e):1:1/1>\n", out)

	// the positions are the code's own
	exit, out, errOut := kavunRun(t, "", "run", "-e", "x := [1]; x[5]")
	require.Equal(t, 1, exit)
	require.Equal(t, "", out)
	require.True(t, strings.Contains(errOut, "\tat (-e):1:12 in (-e)\n"), errOut)
	exit, _, errOut = kavunRun(t, "", "run", "--no-hints", "-e", "x := ")
	require.Equal(t, 1, exit)
	require.True(t, strings.HasPrefix(errOut, "Parse Error: "), errOut)
	require.False(t, strings.Contains(errOut, "hint:"), errOut)
	exit, _, errOut = kavunRun(t, "", "run", "-e", "nope_var + 1")
	require.Equal(t, 1, exit)
	require.True(t, strings.HasPrefix(errOut, "Compile Error: unresolved reference 'nope_var'\n"), errOut)
	require.True(t, strings.Contains(errOut, "at (-e):1:1"), errOut)
	require.False(t, strings.Contains(errOut, resultBinding), errOut)
}

// build writes <stem>.kvc beside the source unless -o names the output; the source itself is refused as the output,
// an existing output is replaced.
func TestBuild(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	app := writeFile(t, dir, "app.kvn", "#!/usr/bin/env kavun\nx := import(\"lib\").v\n")
	writeFile(t, dir, "lib.kvn", "export v := 1\n")

	code, out, errOut := kavunRun(t, "", "build", app)
	require.Equal(t, 0, code, errOut)
	want := filepath.Join(dir, "app.kvc")
	require.Equal(t, want+"\n", out)
	data, err := os.ReadFile(want)
	require.NoError(t, err)
	require.True(t, isBytecode(data))
	st, err := os.Stat(want) // created as os.Create creates: data, no execute bits
	require.NoError(t, err)
	require.True(t, st.Mode().Perm()&0o111 == 0, "%v", st.Mode())
	code, _, errOut = kavunRun(t, "", "run", want)
	require.Equal(t, 0, code, errOut)

	other := writeFile(t, dir, "out/x.bin", strings.Repeat("x", 1<<16)) // replaced, not appended to
	code, out, errOut = kavunRun(t, "", "build", "-O2", "-o", other, app)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, other+"\n", out)
	data, err = os.ReadFile(other)
	require.NoError(t, err)
	require.True(t, isBytecode(data) && len(data) < 1<<16, "%d", len(data))

	// an output that is the source is refused; the hint followed — another output, the other options kept (paths
	// relative: a hint longer than a line is none)
	t.Chdir(dir)
	for _, args := range [][]string{
		{"-o", app, "app.kvn"},
		{"-O2", "--output=" + filepath.Join(".", "out", "..", "app.kvn"), "--no-hints=false", "app.kvn"},
		{"-oapp.kvn", "app.kvn"},
	} {
		code, _, errOut = kavunRun(t, "", append([]string{"build"}, args...)...)
		require.Equal(t, 2, code)
		require.True(t, strings.HasPrefix(errOut, "Error: the output "), errOut)
		require.True(t, strings.Contains(errOut, " is the source file\n\thint: name another output: kavun build "), errOut)
		h := followHint(t, errOut, "name another output: kavun build ")
		code, out, errOut = kavunRun(t, "", h...)
		require.Equal(t, 0, code, "%q: %s", h, errOut)
		require.Equal(t, "app.kvc\n", out)
	}
	kvc := writeFile(t, dir, "y.kvc", "x := 1\n") // the default output would be the source
	code, _, errOut = kavunRun(t, "", "build", "y.kvc")
	require.Equal(t, 2, code)
	require.True(t, strings.Contains(errOut, " is the source file\n\thint: name another output: kavun build -o y.kvc.kvc y.kvc\n"), errOut)
	code, _, errOut = kavunRun(t, "", followHint(t, errOut, "")...)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "build", kvc)
	require.Equal(t, 2, code)
	require.True(t, strings.Contains(errOut, " is the source file\n"), errOut)
	_, _, errOut = kavunRun(t, "", "build", "-o", filepath.Join(dir, "my app.kvn"), writeFile(t, dir, "my app.kvn", "x := 1\n"))
	require.False(t, strings.Contains(errOut, "hint:"), errOut) // no shell word: no command line to advise

	code, _, errOut = kavunRun(t, "", "build", writeFile(t, dir, "bad.kvn", "x := nope_var\n"))
	require.Equal(t, 1, code)
	require.True(t, strings.HasPrefix(errOut, "Compile Error: "), errOut)
	code, _, errOut = kavunRun(t, "", "build", filepath.Join(dir, "missing.kvn"))
	require.Equal(t, 2, code, errOut)

	// a compiled input is refused whatever the output (content decides); the hint followed: build the source
	for _, args := range [][]string{{"build", want}, {"build", "-o", filepath.Join(dir, "z.kvc"), want}} {
		code, out, errOut = kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%q: %s", args, errOut)
		require.Equal(t, "", out)
		require.True(t, strings.HasPrefix(errOut, "Error: "+want+" holds a compiled program\n\thint: build the source it was built from\n"), errOut)
	}
	code, _, errOut = kavunRun(t, "", "build", app)
	require.Equal(t, 0, code, errOut)
	// an output that cannot be created is a wrong operand, exit 2; nothing is created
	code, out, errOut = kavunRun(t, "", "build", "-o", filepath.Join(dir, "dist", "app"), app)
	require.Equal(t, 2, code, errOut)
	require.Equal(t, "", out)
	require.True(t, strings.HasPrefix(errOut, "Error: open "+filepath.Join(dir, "dist", "app")+": "), errOut)
	require.True(t, strings.HasSuffix(errOut, "\nRun 'kavun build --help' for usage.\n"), errOut)
	_, err = os.Stat(filepath.Join(dir, "dist"))
	require.True(t, errors.Is(err, os.ErrNotExist), "%v", err)

	// keygen and inspect
	keyPath := filepath.Join(dir, "app.key")
	code, out, errOut = kavunRun(t, "", "keygen", keyPath)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, keyPath+"\n", out)
	code, _, errOut = kavunRun(t, "", "keygen", keyPath)
	require.Equal(t, 2, code)
	require.True(t, strings.HasPrefix(errOut, "Error: "+keyPath+" exists\n\thint: name a path that does not exist yet\n"), errOut)
	code, _, errOut = kavunRun(t, "", "keygen", filepath.Join(dir, "second.key")) // the hint followed
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "keygen", filepath.Join(dir, "nodir", "app.key"))
	require.Equal(t, 2, code)
	require.True(t, strings.HasPrefix(errOut, "Error: open "), errOut)
	signed := filepath.Join(dir, "signed.kvc")
	code, _, errOut = kavunRun(t, "", "build", "--key", keyPath, "-o", signed, app)
	require.Equal(t, 0, code, errOut)
	code, out, errOut = kavunRun(t, "", "inspect", "--key", keyPath, signed)
	require.Equal(t, 0, code, errOut)
	require.True(t, strings.Contains(out, "signed:        yes, signature valid\n"), out)
	code, _, errOut = kavunRun(t, "", "inspect", app)
	require.Equal(t, 2, code)
	require.True(t, strings.HasPrefix(errOut, "Error: "+app+" is source, not a compiled file\n\thint: inspect a file built by kavun build\n"), errOut)
	code, _, errOut = kavunRun(t, "", "inspect", want) // the hint followed
	require.Equal(t, 0, code, errOut)
	for _, h := range []string{"build the source it was built from", "name a path that does not exist yet", "inspect a file built by kavun build"} {
		require.NoError(t, hint.CheckStyle(h))
	}
	code, _, _ = kavunRun(t, "", "inspect", filepath.Join(dir, "missing.kvc"))
	require.Equal(t, 2, code)
}

// D-15 in a process of its own: 0 success, 1 the program failed (fatal errors included), 2 the command line is
// wrong, n from os.exit(n); the script's own output reaches stdout.
func TestExitCodes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ok.kvn", "import(\"io\").print(\"ok\", import(\"os\").args().len() > 0)\n")
	writeFile(t, dir, "utf16.kvn", "\xff\xfex\x00 \x00:\x00=\x00 \x001\x00\n\x00") // UTF-16 LE: a parse error, never a panic
	// os.exit ends the run: the output before it is printed, nothing after it runs (no statement, no deferred call)
	exit := "io := import(\"io\")\ndefer func() { io.print(\"deferred\") }()\nio.print(\"before\")\n" +
		"func() { defer func() { recover(); io.print(\"recovered\") }(); import(\"os\").exit(%d) }()\nio.print(\"after\")\n"
	writeFile(t, dir, "exit3.kvn", fmt.Sprintf(exit, 3))
	writeFile(t, dir, "exit0.kvn", fmt.Sprintf(exit, 0))
	for _, c := range []struct {
		args       []string
		stdin      string
		code       int
		out, inErr string
	}{
		{[]string{"ok.kvn"}, "", 0, "ok true\n", ""},
		{[]string{"run", "-"}, "import(\"io\").print(5)", 0, "5\n", ""},
		{[]string{"run", "-e", "import(\"io\").print(5); 6"}, "", 0, "5\n6\n", ""},
		{[]string{"run", "-e", "import(\"os\").exit(7)"}, "", 7, "", ""},
		{[]string{"exit3.kvn"}, "", 3, "before\n", ""},
		{[]string{"run", "exit0.kvn"}, "", 0, "before\n", ""},
		{[]string{"run", "--json", "exit3.kvn"}, "", 3, "before\n", ""},
		{[]string{"run", "-e", "x := "}, "", 1, "", "Parse Error"},
		{[]string{"utf16.kvn"}, "", 1, "", "Parse Error: illegal UTF-8 encoding\n\tat utf16.kvn:1:1"},
		{[]string{"run", "-e", "x = 1"}, "", 1, "", "Compile Error"},
		{[]string{"run", "-e", "raise(\"x\")"}, "", 1, "", "Runtime Error: x"},
		{[]string{"run", "-e", "f := undefined; f = func() { return f() + 1 }; f()"}, "", 1, "", "stack_overflow"},
		{[]string{}, "", 2, "", "Usage:"},
		{[]string{"nope"}, "", 2, "", "unknown command"},
		{[]string{"missing.kvn"}, "", 2, "", "Error: open missing.kvn: "},
	} {
		code, out, errOut := kavunProcess(t, dir, c.stdin, c.args...)
		require.Equal(t, c.code, code, "%q: %s", c.args, errOut)
		require.Equal(t, c.out, out, "%q", c.args)
		require.True(t, strings.Contains(errOut, c.inErr), "%q: %s", c.args, errOut)
		require.False(t, strings.Contains(errOut, "panic"), "%q: %s", c.args, errOut)
	}
}

// keygen writes one line of hex, owner-only, and never overwrites; --key (or $KAVUN_KEY_FILE) loads it.
func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.key")
	require.NoError(t, GenerateKey(path))
	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, "-rw-------", st.Mode().Perm().String())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, 2*vm.MinHMACKeyLen+1, len(data))
	require.True(t, strings.HasSuffix(string(data), "\n"))

	err = GenerateKey(path)
	require.True(t, errors.Is(err, os.ErrExist), "%v", err)
	again, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(data), string(again))

	signer, err := readKeyFile(path)
	require.NoError(t, err)
	require.True(t, signer != nil)

	// --key names the key file, else $KAVUN_KEY_FILE does, read through the CLI's environment
	env := map[string]string{}
	c := newCLI(nil, nil, nil)
	c.getenv = func(k string) string { return env[k] }
	signer, keyPath, err := c.loadSigner("")
	require.NoError(t, err)
	require.True(t, signer == nil && keyPath == "")
	env[keyFileEnv] = path
	signer, keyPath, err = c.loadSigner("")
	require.NoError(t, err)
	require.True(t, signer != nil && keyPath == path)
	signer, keyPath, err = c.loadSigner(filepath.Join(dir, "missing.key")) // --key wins
	require.True(t, err != nil && signer == nil && keyPath == filepath.Join(dir, "missing.key"), "%v", err)

	for content, want := range map[string]string{
		"zz\n":   "not one line of hex",
		"abcd\n": "key too short: 2 bytes (min: 32)",
	} {
		bad := filepath.Join(dir, "bad.key")
		require.NoError(t, os.WriteFile(bad, []byte(content), 0o600))
		_, err := readKeyFile(bad)
		require.True(t, err != nil && strings.Contains(err.Error(), want), "%v", err)
	}
	_, err = readKeyFile(filepath.Join(dir, "missing.key"))
	require.Error(t, err)
}

// A file compiled with a key runs with that key and without one; an unsigned file, or one signed with another key,
// is refused when a key is given. inspect reports instead of refusing.
func TestSignedCompile(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	keyPath, otherPath := filepath.Join(dir, "app.key"), filepath.Join(dir, "other.key")
	require.NoError(t, GenerateKey(keyPath))
	require.NoError(t, GenerateKey(otherPath))
	key, err := readKeyFile(keyPath)
	require.NoError(t, err)
	other, err := readKeyFile(otherPath)
	require.NoError(t, err)

	src := []byte(`x := import("math").hypot(3, 4)`)
	in := writeFile(t, dir, "app.kvn", string(src))
	signed, plain := filepath.Join(dir, "app.kvb"), filepath.Join(dir, "plain.kvb")
	require.NoError(t, os.WriteFile(signed, bytes.Repeat([]byte{'x'}, 4096), 0o600)) // longer than the output: truncated
	for _, args := range [][]string{{"build", "--key", keyPath, "-o", signed, in}, {"build", "-o", plain, in}} {
		code, _, errOut := kavunRun(t, "", args...)
		require.Equal(t, 0, code, errOut)
	}
	signedData, err := os.ReadFile(signed)
	require.NoError(t, err)
	plainData, err := os.ReadFile(plain)
	require.NoError(t, err)

	require.NoError(t, RunCompiled(signedData, key, nil))
	require.NoError(t, RunCompiled(signedData, nil, nil))
	require.NoError(t, RunCompiled(plainData, nil, nil))
	require.True(t, errors.Is(RunCompiled(plainData, key, nil), vm.ErrUntrusted))
	require.True(t, errors.Is(RunCompiled(signedData, other, nil), vm.ErrUntrusted))

	info := func(data []byte, signer vm.Signer) string {
		var out bytes.Buffer
		require.NoError(t, PrintInfo(&out, bytes.NewReader(data), signer))
		return out.String()
	}
	core := "core version:  22.0 (this engine: 22.0)\nhost version:  0.0 (this process: 0.0)\n"
	rest := "imports:       math\nbindings:      (none)\n"
	require.Equal(t, core+"signed:        yes (not checked: no key)\n"+rest, info(signedData, nil))
	require.Equal(t, core+"signed:        yes, signature valid\n"+rest, info(signedData, key))
	require.Equal(t, core+"signed:        yes, signature INVALID\n"+rest, info(signedData, other))
	require.Equal(t, core+"signed:        no\n"+rest, info(plainData, nil))
	require.Equal(t, core+"signed:        no (refused with this key)\n"+rest, info(plainData, key))

	err = PrintInfo(&bytes.Buffer{}, bytes.NewReader(src), nil)
	require.True(t, errors.Is(err, vm.ErrNotBytecode), "%v", err)
}

// inspect prints each binding as its declaration: a typed one with its type ('?' kept), an untyped one by its name.
func TestInfoBindings(t *testing.T) {
	c, err := kavun.NewScript([]byte(`out := limit`), "int limit", "string | rune ?region", "any x", "rows").Compile()
	require.NoError(t, err)
	var enc bytes.Buffer
	require.NoError(t, c.Encode(&enc, nil))
	var out bytes.Buffer
	require.NoError(t, PrintInfo(&out, bytes.NewReader(enc.Bytes()), nil))
	require.True(t, strings.HasSuffix(out.String(), "bindings:      int limit, string | rune ?region, x, rows\n"), out.String())
}

// An error with a hint prints it on its own line right after the error's first line, ahead of the trace; --no-hints
// (hints false) leaves the error text as it is.
func TestErrorTextHint(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "q.kvn")
	err := runFile([]byte("f := func(s) {\n\treturn s.uper()\n}\nf(\"a\")\n"), in, nil)
	require.Error(t, err)
	plain := "Runtime Error: invalid_method: type string has no method uper\n\tat q.kvn:2:11 in f\n\tat q.kvn:4:2 in q"
	require.Equal(t, plain, err.Error())
	require.Equal(t, plain, ErrorText(err, false))
	require.Equal(t, "Runtime Error: invalid_method: type string has no method uper\n\thint: did you mean upper?\n\tat q.kvn:2:11 in f\n\tat q.kvn:4:2 in q", ErrorText(err, true))

	// no hint: the text as it is
	err = runFile([]byte("x := \"abc\".zzzzzz()\n"), in, nil)
	require.Error(t, err)
	require.Equal(t, err.Error(), ErrorText(err, true))

	// a parse error (and a list of them) and a compile error carry their hint the same way
	list := parser.ErrorList{
		{Pos: ast.SourceFilePos{Filename: "q.kvn", Line: 1, Column: 6}, Msg: "expected operand", Hint: "write x := 1"},
		{Msg: "second"},
	}
	require.Equal(t, "Parse Error: expected operand\n\thint: write x := 1\n\tat q.kvn:1:6 (and 1 more error)", ErrorText(list, true))
	require.Equal(t, list.Error(), ErrorText(list, false))

	_, err = compileFile([]byte("x := nope_var\n"), in, nil)
	var ce *compiler.CompilerError
	require.True(t, errors.As(err, &ce), "%T %v", err, err)
	require.Equal(t, err.Error(), ErrorText(err, true))
	ce.Hint = "use y"
	first, rest, _ := strings.Cut(err.Error(), "\n")
	require.Equal(t, first+"\n\thint: use y\n"+rest, ErrorText(err, true))
	require.Equal(t, err.Error(), ErrorText(err, false))

	// a single-line error
	require.Equal(t, "boom", ErrorText(errors.New("boom"), true))
}

// ansiSGR matches the SGR sequences the coloured renderer writes.
var ansiSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

// stripANSI removes the SGR sequences from s.
func stripANSI(s string) string { return ansiSGR.ReplaceAllString(s, "") }

// colorErrorCases answers one error of each structured kind ColorErrorText colours, each with its name.
func colorErrorCases(t *testing.T) []struct {
	name string
	err  error
} {
	t.Helper()
	in := filepath.Join(t.TempDir(), "q.kvn")
	run := func(src string) error {
		err := runFile([]byte(src), in, nil)
		require.Error(t, err)
		return err
	}
	compileErr := func(hint string) error {
		_, err := compileFile([]byte("x := nope_var\n"), in, nil)
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%T %v", err, err)
		ce.Hint = hint
		return err
	}
	_, parseErr := compileFile([]byte("x := \n"), in, nil)
	require.Error(t, parseErr)

	deferred := run("f := func() { defer func() { raise(\"x\") }() }\nf()\n")
	require.True(t, strings.Contains(deferred.Error(), "(deferred)"), "%v", deferred)

	return []struct {
		name string
		err  error
	}{
		{"runtime with hint", run("f := func(s) {\n\treturn s.uper()\n}\nf(\"a\")\n")},
		{"runtime without hint", run("x := \"abc\".zzzzzz()\n")},
		{"runtime deferred", deferred},
		{"runtime raise string", run("raise(\"x\")\n")},
		{"runtime raise record", run("raise({a: 1})\n")},
		{"parse list", parser.ErrorList{
			{Pos: ast.SourceFilePos{Filename: "q.kvn", Line: 1, Column: 6}, Msg: "expected operand", Hint: "write x := 1"},
			{Msg: "second"},
		}},
		{"parse list of one", parser.ErrorList{{Pos: ast.SourceFilePos{Filename: "q.kvn", Line: 2}, Msg: "one"}}},
		{"parse error without position", &parser.Error{Msg: "m"}},
		{"parse error from the parser", parseErr},
		{"compile error", compileErr("")},
		{"compile error with hint", compileErr("use y")},
		{"message with a newline", &parser.Error{Pos: ast.SourceFilePos{Filename: "q.kvn", Line: 3}, Msg: "a\nb", Hint: "h"}},
	}
}

// The coloured text is the plain text with escape codes around its parts: stripped of them, it is ErrorText's.
func TestColorErrorTextParity(t *testing.T) {
	for _, c := range colorErrorCases(t) {
		for _, hints := range []bool{true, false} {
			colored := ColorErrorText(c.err, hints)
			require.Equal(t, ErrorText(c.err, hints), stripANSI(colored), "%s, hints %v", c.name, hints)
			require.True(t, strings.Contains(colored, "\x1b["), "%s: %q", c.name, colored)
		}
	}
}

// The palette: labels and the runtime kind bold red, the message uncoloured, the hint label bold green and its text
// green, the trace's words dim and its positions cyan; the tab and newline outside every code. A raise() error has no
// kind prefix in its text, so its whole cause is the uncoloured message.
func TestColorErrorTextPalette(t *testing.T) {
	cases := colorErrorCases(t)
	require.Equal(t,
		"\x1b[1;31mRuntime Error:\x1b[0m \x1b[1;31minvalid_method:\x1b[0m \x1b[31mtype string has no method uper\x1b[0m\n"+
			"\t\x1b[1;34mhint:\x1b[0m \x1b[34mdid you mean upper?\x1b[0m\n"+
			"\t\x1b[2mat\x1b[0m \x1b[36mq.kvn:2:11\x1b[0m\x1b[2m in f\x1b[0m\n"+
			"\t\x1b[2mat\x1b[0m \x1b[36mq.kvn:4:2\x1b[0m\x1b[2m in q\x1b[0m",
		ColorErrorText(cases[0].err, true))

	var re *vm.RuntimeError
	require.True(t, errors.As(cases[3].err, &re))
	require.Equal(t, "user", re.Kind)
	require.False(t, strings.HasPrefix(re.Unwrap().Error(), re.Kind+": "))
	require.Equal(t, "\x1b[1;31mRuntime Error:\x1b[0m \x1b[31mx\x1b[0m\n\t\x1b[2mat\x1b[0m \x1b[36mq.kvn:1:6\x1b[0m\x1b[2m in q\x1b[0m",
		ColorErrorText(cases[3].err, true))

	require.True(t, strings.Contains(ColorErrorText(cases[2].err, false), "\x1b[2m (deferred)\x1b[0m"))
	require.Equal(t,
		"\x1b[1;31mParse Error:\x1b[0m \x1b[31mexpected operand\x1b[0m\n"+
			"\t\x1b[1;34mhint:\x1b[0m \x1b[34mwrite x := 1\x1b[0m\n"+
			"\t\x1b[2mat\x1b[0m \x1b[36mq.kvn:1:6\x1b[0m\x1b[2m (and 1 more error)\x1b[0m",
		ColorErrorText(cases[5].err, true))
	require.Equal(t, "\x1b[1;31mParse Error:\x1b[0m \x1b[31mm\x1b[0m", ColorErrorText(cases[7].err, true))

	_, err := compileFile([]byte("x := nope_var\n"), filepath.Join(t.TempDir(), "q.kvn"), nil)
	var ce *compiler.CompilerError
	require.True(t, errors.As(err, &ce), "%T %v", err, err)
	ce.Hint = "use y"
	require.Equal(t,
		"\x1b[1;31mCompile Error:\x1b[0m \x1b[31munresolved reference 'nope_var'\x1b[0m\n"+
			"\t\x1b[1;34mhint:\x1b[0m \x1b[34muse y\x1b[0m\n"+
			"\t\x1b[2mat\x1b[0m \x1b[36mq.kvn:1:6\x1b[0m",
		ColorErrorText(err, true))
}

// An error of another kind, or a structured one wrapped in a text of its own, prints exactly as ErrorText, uncoloured.
func TestColorErrorTextFallback(t *testing.T) {
	require.Equal(t, "boom", ColorErrorText(errors.New("boom"), true))
	for _, c := range colorErrorCases(t) {
		wrapped := fmt.Errorf("run: %w", c.err)
		for _, hints := range []bool{true, false} {
			require.Equal(t, ErrorText(wrapped, hints), ColorErrorText(wrapped, hints), "%s, hints %v", c.name, hints)
			require.False(t, strings.Contains(ColorErrorText(wrapped, hints), "\x1b"), c.name)
		}
	}
}

// Coloured output drops terminal control characters from the message, the hint and function names; plain output
// keeps the text as it is.
func TestColorErrorTextControl(t *testing.T) {
	in := filepath.Join(t.TempDir(), "q.kvn")
	err := runFile([]byte("raise(\"a\\u001b[31mb\\u0007c\")\n"), in, nil)
	require.Error(t, err)
	require.True(t, strings.Contains(ErrorText(err, true), "a\x1b[31mb\x07c"))
	out := stripANSI(ColorErrorText(err, true))
	require.False(t, strings.Contains(out, "\x1b"), "%q", out)
	require.False(t, strings.Contains(out, "\x07"), "%q", out)
	require.True(t, strings.Contains(out, "a[31mbc"), "%q", out)

	// a position's file name too
	pe := &parser.Error{Pos: ast.SourceFilePos{Filename: "q\x1b[2J.kvn", Line: 1, Column: 2}, Msg: "m"}
	require.Equal(t, "\x1b[1;31mParse Error:\x1b[0m \x1b[31mm\x1b[0m\n\t\x1b[2mat\x1b[0m \x1b[36mq[2J.kvn:1:2\x1b[0m", ColorErrorText(pe, true))

	require.Equal(t, "a\tb\nc", stripControl("a\x1b\x9b\tb\nc\x7f"))
	require.Equal(t, "é\xff ok", stripControl("é\u009b\xff\r ok\u0000"))
}

// --color decides colour from the mode; auto colours exactly when the stream is a terminal, NO_COLOR is unset or
// empty and TERM is not dumb (D-29) — nothing else: a TERM name termenv would not colour (screen, tmux, vt100) still
// colours, CLICOLOR_FORCE does not colour a pipe, CI does not take colour from a terminal.
func TestUseColor(t *testing.T) {
	cases := []struct {
		mode  string
		isTTY bool
		env   map[string]string
		want  bool
	}{
		{"auto", true, map[string]string{"TERM": "xterm"}, true},
		{"auto", false, map[string]string{"TERM": "xterm"}, false},
		{"auto", true, map[string]string{"TERM": "xterm", "NO_COLOR": "1"}, false},
		{"auto", true, map[string]string{"TERM": "xterm", "NO_COLOR": ""}, true},
		{"auto", true, map[string]string{"TERM": "dumb"}, false},
		{"auto", true, map[string]string{}, true}, // no TERM (a Windows console)
		{"always", false, map[string]string{"TERM": "dumb", "NO_COLOR": "1"}, true},
		{"never", true, map[string]string{"TERM": "xterm"}, false},
		// nothing else is read
		{"auto", true, map[string]string{"TERM": "screen"}, true},
		{"auto", true, map[string]string{"TERM": "tmux"}, true},
		{"auto", true, map[string]string{"TERM": "vt100"}, true},
		{"auto", true, map[string]string{"TERM": "rxvt-unicode"}, true},
		{"auto", false, map[string]string{"TERM": "xterm", "CLICOLOR_FORCE": "1"}, false},
		{"auto", true, map[string]string{"TERM": "xterm", "CLICOLOR": "0"}, true},
		{"auto", true, map[string]string{"TERM": "xterm", "CI": "1"}, true},
	}
	for _, c := range cases {
		got, err := useColor(c.mode, c.isTTY, func(k string) string { return c.env[k] })
		require.NoError(t, err, "%+v", c)
		require.Equal(t, c.want, got, "%+v", c)
	}

	_, err := useColor("sometimes", true, func(k string) string { return "" })
	require.Error(t, err)
	require.Equal(t, `invalid value "sometimes" for --color`, err.Error())
	require.Equal(t, "use auto, always or never", hintOf(err))
	require.NoError(t, hint.CheckStyle(hintOf(err)))
	require.False(t, isTerminal(&bytes.Buffer{}))

	// the CLI: a buffer is no terminal, so auto prints plain text; always colours
	dir := t.TempDir()
	bad := writeFile(t, dir, "bad.kvn", "x := nope_var\n")
	for _, c := range []struct {
		mode string
		want bool
	}{{"auto", false}, {"always", true}, {"never", false}} {
		var errOut bytes.Buffer
		cl := newCLI(strings.NewReader(""), &bytes.Buffer{}, &errOut)
		cl.getenv = func(k string) string {
			if k == "TERM" {
				return "xterm-256color"
			}
			return ""
		}
		require.Equal(t, 1, cl.main([]string{"run", "--color", c.mode, bad}))
		require.Equal(t, c.want, strings.Contains(errOut.String(), "\x1b["), "%s: %q", c.mode, errOut.String())
	}
}

// The CLI mounts the script's own directory at the root, so its imports resolve beside it from any working
// directory, and each --mount prefix=dir; every directory is an os.Root, so no import leaves it.
func TestCompileMounts(t *testing.T) {
	base := t.TempDir()
	write := func(name, src string) {
		path := filepath.Join(base, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	}
	write("app/main.kvn", `x := import("lib/rates").v + import("vendor/fin/vat").v`)
	write("app/lib/rates.kvn", `export v := import("vendor/fin/vat").v + 1`)
	write("shared/fin/vat.kvn", `export v := 20`)
	write("secret.kvn", `export v := 99`)
	t.Chdir(t.TempDir()) // another working directory: nothing resolves against it
	in := filepath.Join(base, "app", "main.kvn")
	src, err := os.ReadFile(in)
	require.NoError(t, err)

	var mounts mountFlags
	_, err = compileFile(src, in, mounts)
	require.True(t, err != nil && strings.Contains(err.Error(), "module 'vendor/fin/vat' not found"), "%v", err)

	require.NoError(t, mounts.Set("vendor/fin="+filepath.Join(base, "shared", "fin")))
	require.Equal(t, "vendor/fin="+filepath.Join(base, "shared", "fin"), mounts.String())
	_, err = compileFile(src, in, mounts)
	require.NoError(t, err)
	require.NoError(t, runFile(src, in, mounts))

	// the flag's value
	var m mountFlags
	for _, bad := range []string{"vendor", "vendor=", "../x=dir", "/x=dir", "a//b=dir"} {
		require.True(t, m.Set(bad) != nil, bad)
	}
	err = m.Set("=" + base) // the root is the script's directory; the hint followed
	require.True(t, err != nil && err.Error() == "the root (an empty prefix) is the script's directory", "%v", err)
	require.Equal(t, "mount it under a prefix: --mount <prefix>="+base, hintOf(err))
	require.NoError(t, hint.CheckStyle(hintOf(err)))
	require.Equal(t, 0, len(m))
	require.NoError(t, m.Set(strings.Replace(strings.TrimPrefix(hintOf(err), "mount it under a prefix: --mount "), "<prefix>", "lib", 1)))
	require.Equal(t, "lib="+base, m.String())
	m = nil
	_, _, errOut := kavunRun(t, "", "run", "--mount", "=a b", "-e", "1")
	require.True(t, strings.Contains(errOut, "\thint: mount it under a prefix: --mount <prefix>=<dir>\n"), errOut)
	mounts = mountFlags{{prefix: "x", dir: filepath.Join(base, "missing")}}
	_, err = compileFile(src, in, mounts)
	var me *mountError
	require.True(t, errors.As(err, &me) && strings.HasPrefix(err.Error(), `mount "x": `), "%v", err)

	// a symbolic link out of the script's directory is refused
	if err := os.Symlink("../secret.kvn", filepath.Join(base, "app", "out.kvn")); err != nil {
		t.Skip("no symbolic links on this platform:", err)
	}
	_, err = compileFile([]byte(`x := import("out").v`), in, nil)
	require.True(t, err != nil && strings.Contains(err.Error(), "module 'out' cannot be read"), "%v", err)
}

// decodeRecords reads the JSON Lines out as diagnostic records, each also as a map of the fields present.
func decodeRecords(t *testing.T, out string) ([]diag.Diagnostic, []map[string]any) {
	t.Helper()
	require.True(t, strings.HasSuffix(out, "\n"), "%q", out)
	var ds []diag.Diagnostic
	var ms []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var d diag.Diagnostic
		require.NoError(t, json.Unmarshal([]byte(line), &d))
		m := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		ds, ms = append(ds, d), append(ms, m)
	}
	return ds, ms
}

// D-13, D-14, D-16, D-27: check parses and compiles as written, never runs; clean prints nothing; the first error is
// printed as run prints it (stderr), or as one record on stdout under --json; exit 1. A compiled file is no source.
func TestCheck(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	clean := writeFile(t, dir, "clean.kvn", "#!/usr/bin/env kavun\nx := import(\"lib\").v\nimport(\"os\").exit(3)\nraise(\"never\")\n")
	writeFile(t, dir, "lib.kvn", "export v := 1\n")
	parseBad := writeFile(t, dir, "parse.kvn", "x := 1\ny := )\n")
	compileBad := writeFile(t, dir, "compile.kvn", "x := 1\nio.print(x)\n")

	code, out, errOut := kavunRun(t, "", "check", clean)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "", out+errOut)

	// the text: exactly what run prints for the same error
	for _, f := range []string{parseBad, compileBad} {
		code, out, errOut := kavunRun(t, "", "check", f)
		require.Equal(t, 1, code)
		require.Equal(t, "", out)
		rcode, _, runErr := kavunRun(t, "", "run", f)
		require.Equal(t, 1, rcode)
		require.Equal(t, runErr, errOut)
	}
	_, _, errOut = kavunRun(t, "", "check", compileBad)
	require.Equal(t, "Compile Error: unresolved reference 'io'\n\thint: import it first: io := import(\"io\")\n\tat compile.kvn:2:1\n", errOut)
	_, _, errOut = kavunRun(t, "", "check", "--no-hints", compileBad)
	require.Equal(t, "Compile Error: unresolved reference 'io'\n\tat compile.kvn:2:1\n", errOut)
	_, _, errOut = kavunRun(t, "", "check", "--color", "always", compileBad)
	require.True(t, strings.HasPrefix(errOut, "\x1b[1;31mCompile Error:\x1b[0m "), "%q", errOut)
	require.Equal(t, "Compile Error: unresolved reference 'io'\n\thint: import it first: io := import(\"io\")\n\tat compile.kvn:2:1\n", stripANSI(errOut))

	// --json: one record on stdout, nothing on stderr
	code, out, errOut = kavunRun(t, "", "check", "--json", compileBad)
	require.Equal(t, 1, code)
	require.Equal(t, "", errOut)
	ds, ms := decodeRecords(t, out)
	require.Equal(t, 1, len(ds))
	require.True(t, reflect.DeepEqual(diag.Diagnostic{
		Severity: "error", Phase: "compile", Kind: "undefined_variable", Message: "unresolved reference 'io'",
		Hint: "import it first: io := import(\"io\")", File: "compile.kvn", Line: 2, Col: 1, EndLine: 2, EndCol: 3,
	}, ds[0]), "%+v", ds[0])
	require.Equal(t, 10, len(ms[0]), "%v", ms[0]) // no category, fatal, trace, payload
	code, out, _ = kavunRun(t, "", "check", "--json", "--no-hints", compileBad)
	require.Equal(t, 1, code)
	_, ms = decodeRecords(t, out)
	_, has := ms[0]["hint"]
	require.False(t, has)
	code, out, errOut = kavunRun(t, "", "check", "--json", parseBad)
	require.Equal(t, 1, code, errOut)
	ds, _ = decodeRecords(t, out)
	require.True(t, ds[0].Phase == "parse" && ds[0].Kind == "syntax" && ds[0].File == "parse.kvn" && ds[0].Line == 2 && ds[0].Col == 6, "%+v", ds[0])
	code, out, _ = kavunRun(t, "", "check", "--json", clean)
	require.Equal(t, 0, code)
	require.Equal(t, "", out)

	// stdin, from the working directory
	t.Chdir(dir)
	code, out, errOut = kavunRun(t, "x := import(\"lib\").v + nope\n", "check", "--json", "-")
	require.Equal(t, 1, code, errOut)
	ds, _ = decodeRecords(t, out)
	require.True(t, ds[0].File == stdinFileName && ds[0].Kind == "undefined_variable", "%+v", ds[0])
	code, _, errOut = kavunRun(t, "x := import(\"lib\").v\n", "check", "-")
	require.Equal(t, 0, code, errOut)

	// --mount, and an error inside a module: reported in the module's file
	sub := t.TempDir()
	writeFile(t, sub, "fin/vat.kvn", "x := 1\nexport v := nope\n")
	app := writeFile(t, dir, "app.kvn", "v := import(\"vendor/fin/vat\").v\n")
	code, out, _ = kavunRun(t, "", "check", "--json", "--mount", "vendor="+sub, app)
	require.Equal(t, 1, code)
	ds, _ = decodeRecords(t, out)
	require.True(t, ds[0].Kind == "undefined_variable" && ds[0].Line == 2 && strings.Contains(ds[0].File, "vat"), "%+v", ds[0])
	code, out, _ = kavunRun(t, "", "check", "--json", app)
	require.Equal(t, 1, code)
	ds, _ = decodeRecords(t, out)
	require.Equal(t, "module_not_found", ds[0].Kind)

	// refused: a compiled file, a missing file, a missing mount, a wrong command line — all exit 2, text
	kvc := compiledFile(t, dir, "app.kvc", "x := 1\n", "")
	for _, args := range [][]string{
		{"check", kvc}, {"check", "--json", kvc}, {"check", filepath.Join(dir, "missing.kvn")},
		{"check", "--mount", "x=" + filepath.Join(dir, "missing"), clean}, {"check"}, {"check", clean, clean},
		{"check", "-O2", clean}, {"check", "--color", "sometimes", clean},
	} {
		code, out, errOut := kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%q: %s", args, errOut)
		require.Equal(t, "", out, "%q", args)
		require.True(t, strings.HasPrefix(errOut, "Error"), "%q: %s", args, errOut)
	}
	_, _, errOut = kavunRun(t, "", "check", kvc)
	require.True(t, strings.HasPrefix(errOut, "Error: "+kvc+" holds a compiled program\n\thint: check the source it was built from\n"), errOut)
}

// D-16, D-17, D-31: run --json writes a failure as one record on stderr — every phase: load (the key gate included),
// parse, compile, run — and nothing else; the script's own stdout is untouched; exit codes as without it.
func TestRunJSON(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	writeFile(t, dir, "req.kvn", "import(\"io\").print(\"before\")\nf := func() {\n\trequire(false, {code: 42})\n}\nf()\n")

	code, out, errOut := kavunProcess(t, dir, "", "run", "--json", "req.kvn")
	require.Equal(t, 1, code, errOut)
	require.Equal(t, "before\n", out)
	ds, ms := decodeRecords(t, errOut)
	require.Equal(t, 1, len(ds))
	d := ds[0]
	require.True(t, d.Phase == "run" && d.Kind == "requirement" && d.Category == "requirement" && !d.Fatal, "%+v", d)
	require.Equal(t, `{"code":42}`, string(d.Payload))
	require.True(t, d.File == "req.kvn" && d.Line == 3 && d.Col == 9, "%+v", d)
	require.True(t, len(d.Trace) == 2 && d.Trace[0].Function == "f" && d.Trace[1].Function == "req" && d.Trace[1].Line == 5, "%+v", d.Trace)
	require.Equal(t, false, ms[0]["fatal"])

	// os.exit(n) is no failure: its own code, no record
	code, _, errOut = kavunProcess(t, dir, "", "run", "--json", "-e", "import(\"os\").exit(7)")
	require.Equal(t, 7, code)
	require.Equal(t, "", errOut)

	// in process: parse and compile errors, -e's result, the hint and --no-hints
	for _, c := range []struct {
		args  []string
		phase string
		kind  string
	}{
		{[]string{"run", "--json", "-e", "x := )"}, "parse", "syntax"},
		{[]string{"run", "--json", "-e", "x = 1"}, "compile", "undefined_variable"},
		{[]string{"run", "--json", "-O3", "-e", "x := [1]; x[5]"}, "run", "index_out_of_bounds"},
	} {
		code, out, errOut := kavunRun(t, "", c.args...)
		require.Equal(t, 1, code, "%q", c.args)
		require.Equal(t, "", out, "%q", c.args)
		ds, _ := decodeRecords(t, errOut)
		require.True(t, len(ds) == 1 && ds[0].Phase == c.phase && ds[0].Kind == c.kind && ds[0].File == exprFileName, "%q: %+v", c.args, ds)
	}
	_, _, errOut = kavunRun(t, "", "run", "--json", "-e", `"a".uper()`)
	ds, _ = decodeRecords(t, errOut)
	require.Equal(t, "did you mean upper?", ds[0].Hint)
	_, _, errOut = kavunRun(t, "", "run", "--json", "--no-hints", "-e", `"a".uper()`)
	ds, _ = decodeRecords(t, errOut)
	require.Equal(t, "", ds[0].Hint)
	code, out, errOut = kavunRun(t, "", "run", "--json", "-e", "1 + 2")
	require.True(t, code == 0 && out == "3\n" && errOut == "", "%d %q %q", code, out, errOut)

	// a compiled program: its run positions have no column
	kvc := compiledFile(t, dir, "bad.kvc", "x := [1]\ny := x[5]\n", "")
	code, _, errOut = kavunRun(t, "", "run", "--json", kvc)
	require.Equal(t, 1, code)
	ds, ms = decodeRecords(t, errOut)
	require.True(t, ds[0].Phase == "run" && ds[0].Line == 2 && ds[0].Col == 0 && ds[0].File == "src.kvn", "%+v", ds[0])
	_, has := ms[0]["col"]
	require.False(t, has)
	_, has = ms[0]["trace"].([]any)[0].(map[string]any)["col"]
	require.False(t, has)
	_, _, errOut = kavunRun(t, "", "run", kvc) // text: file:line
	require.True(t, strings.Contains(errOut, "\tat src.kvn:2 in src\n"), errOut)

	// load refusals: an unsigned file under a key, and the key gate's refusal of source
	keyPath := filepath.Join(dir, "app.key")
	require.NoError(t, GenerateKey(keyPath))
	plain := compiledFile(t, dir, "plain.kvc", "x := 1\n", "")
	code, out, errOut = kavunRun(t, "", "run", "--json", "--key", keyPath, plain)
	require.Equal(t, 1, code)
	require.Equal(t, "", out)
	ds, ms = decodeRecords(t, errOut)
	require.True(t, reflect.DeepEqual(diag.Diagnostic{
		Severity: "error", Phase: "load", Kind: "untrusted", File: plain,
		Message: "untrusted bytecode: unsigned, and this application requires a signature",
		Hint:    unsignedHint(keyPath, plain), // its spelling is TestLoadRefusalHint's
	}, ds[0]), "%+v", ds[0])
	requireMapKeys(t, ms[0], "severity", "phase", "kind", "message", "hint", "file")
	app := writeFile(t, dir, "app.kvn", "x := 1\n")
	code, out, errOut = kavunRun(t, "", "run", "--json", "--key", keyPath, app)
	require.Equal(t, 1, code)
	require.Equal(t, "", out)
	ds, _ = decodeRecords(t, errOut)
	require.True(t, reflect.DeepEqual(diag.Diagnostic{
		Severity: "error", Phase: "load", Kind: "untrusted", File: app,
		Message: app + " is source, and a key is set (--key): only a compiled file whose signature verifies runs",
		Hint:    "run source without a key: leave out --key",
	}, ds[0]), "%+v", ds[0])
	_, _, errOut = kavunRun(t, "", "run", "--json", "--key", keyPath, "-e", "1")
	ds, _ = decodeRecords(t, errOut)
	require.True(t, ds[0].Kind == "untrusted" && ds[0].File == exprFileName, "%+v", ds[0])

	// a wrong command line stays text, exit 2
	for _, args := range [][]string{{"run", "--json", "-O9", app}, {"run", "--json", filepath.Join(dir, "missing.kvn")}, {"run", "--json", "--key", filepath.Join(dir, "missing.key"), app}} {
		code, _, errOut := kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%q", args)
		require.True(t, strings.HasPrefix(errOut, "Error"), "%q: %s", args, errOut)
	}
}

// requireMapKeys holds the record m to exactly the fields keys.
func requireMapKeys(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	got := slices.Sorted(maps.Keys(m))
	slices.Sort(keys)
	require.True(t, slices.Equal(keys, got), "fields %q, want %q", got, keys)
}

// A compiled file refused at load prints "Error: <refusal>" with the CLI's hint where its advice is certain: an
// unsigned file under a key is built again, signed — following the hint makes it run. A signature that does not
// verify gets none (another key, or a changed file: only the owner knows).
func TestLoadRefusalHint(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	t.Chdir(dir) // the key file named as a command line names it: relative
	keyPath, otherPath := "app.key", "other.key"
	require.NoError(t, GenerateKey(keyPath))
	require.NoError(t, GenerateKey(otherPath))
	src := writeFile(t, dir, "app.kvn", "x := 1\n")

	// --key, then $KAVUN_KEY_FILE: the hint names the key file in effect and the refused file; following it rebuilds
	// that file (built under a name of its own, not the default), signed, and it runs
	for _, byEnv := range []bool{false, true} {
		out := "built.kvc"
		code, _, errOut := kavunRun(t, "", "build", "-o", out, src)
		require.Equal(t, 0, code, errOut)
		args := []string{"run", "--key", keyPath, out}
		if byEnv {
			t.Setenv(keyFileEnv, keyPath)
			args = []string{"run", out}
		}
		code, _, errOut = kavunRun(t, "", args...)
		require.Equal(t, 1, code)
		h := "rebuild it signed: kavun build --key " + keyPath + " -o " + out + " <source>"
		require.Equal(t, "Error: untrusted bytecode: unsigned, and this application requires a signature\n\thint: "+h+"\n", errOut)
		require.NoError(t, hint.CheckStyle(h))
		build := strings.Fields(strings.TrimPrefix(h, "rebuild it signed: kavun "))
		build[len(build)-1] = src // <source>
		code, _, errOut = kavunRun(t, "", build...)
		require.Equal(t, 0, code, errOut)
		code, _, errOut = kavunRun(t, "", args...)
		require.Equal(t, 0, code, errOut)
		t.Setenv(keyFileEnv, "")
	}
	// stdin: no -o, the build's output piped in again
	data, err := os.ReadFile(compiledFile(t, dir, "piped.kvc", "x := 1\n", ""))
	require.NoError(t, err)
	_, _, errOut := kavunRun(t, string(data), "run", "--key", keyPath, "-")
	require.True(t, strings.HasSuffix(errOut, "\thint: rebuild it signed: kavun build --key "+keyPath+" <source>\n"), errOut)
	// compiled for another engine: recompiled from its source (following the hint), it runs; text and --json alike
	old := compiledFile(t, dir, "old.kvc", "x := 1\n", "")
	data, err = os.ReadFile(old)
	require.NoError(t, err)
	data[5]++ // the core version's major
	require.NoError(t, os.WriteFile(old, data, 0o600))
	refused := fmt.Sprintf("incompatible bytecode: core version %d.%d (this engine: %s)", data[5], data[7], vm.CoreVersion())
	code, _, errOut := kavunRun(t, "", "run", old)
	require.Equal(t, 1, code)
	require.Equal(t, "Error: "+refused+"\n\thint: recompile it from its source\n", errOut)
	_, _, errOut = kavunRun(t, "", "run", "--json", old)
	ds, _ := decodeRecords(t, errOut)
	require.True(t, ds[0].Phase == "load" && ds[0].Kind == "incompatible" && ds[0].Message == refused &&
		ds[0].Hint == "recompile it from its source", "%+v", ds[0])
	code, _, errOut = kavunRun(t, "", "build", "-o", old, src)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "run", old)
	require.Equal(t, 0, code, errOut)

	// a path the hint cannot quote: a placeholder in its place; the generic spelling past the length, which also keeps
	// the hint style
	const generic = "rebuild it signed: kavun build --key <key file> -o <compiled file> <source>"
	long := strings.Repeat("k", 120)
	require.Equal(t, generic, unsignedHint(long, "app.kvc"))
	require.Equal(t, generic, unsignedHint("app.key", long))
	require.Equal(t, "rebuild it signed: kavun build --key <key file> -o app.kvc <source>", unsignedHint("my key", "app.kvc"))
	require.Equal(t, "rebuild it signed: kavun build --key app.key -o <compiled file> <source>", unsignedHint("app.key", "-x.kvc"))
	require.NoError(t, hint.CheckStyle(generic))

	// signed with another key: no hint; colour and --no-hints apply to the refusal
	signed := compiledFile(t, dir, "other.kvc", "x := 1\n", otherPath)
	code, _, errOut = kavunRun(t, "", "run", "--key", keyPath, signed)
	require.Equal(t, 1, code)
	require.True(t, strings.HasPrefix(errOut, "Error: untrusted bytecode: signature does not verify: "), errOut)
	require.False(t, strings.Contains(errOut, "hint:"), errOut)
	plain := compiledFile(t, dir, "plain.kvc", "x := 1\n", "")
	_, _, errOut = kavunRun(t, "", "run", "--no-hints", "--key", keyPath, plain)
	require.Equal(t, "Error: untrusted bytecode: unsigned, and this application requires a signature\n", errOut)
	_, _, errOut = kavunRun(t, "", "run", "--color", "always", "--key", keyPath, plain)
	require.True(t, strings.HasPrefix(errOut, "\x1b[1;31mError:\x1b[0m \x1b[31muntrusted bytecode"), "%q", errOut)
	require.True(t, strings.Contains(errOut, "\x1b[1;34mhint:\x1b[0m"), "%q", errOut)
	// the key gate's refusal too
	_, _, errOut = kavunRun(t, "", "run", "--color", "always", "--key", keyPath, src)
	require.True(t, strings.HasPrefix(errOut, "\x1b[1;31mError:\x1b[0m "), "%q", errOut)
	require.Equal(t, "Error: "+src+" is source, and a key is set (--key): only a compiled file whose signature verifies runs\n\thint: run source without a key: leave out --key\n", stripANSI(errOut))
}

// D-20, D-21, D-22: kavun test runs exactly the files named, each as one example of the doc-example runner — its
// `// =>` and `// Error:` lines checked, its run to its end — and reports in text (quiet on success: failing checks,
// problems, a line per file, a total) or, under --json, each failure as a record on stdout; exit 1 when one fails.
func TestTestCommand(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	t.Chdir(dir) // the files named as a command line names them: relative
	writeFile(t, dir, "lib/rates.kvn", "export v := 20\n")
	writeFile(t, dir, "pass_test.kvn", "#!/usr/bin/env -S kavun test\n"+
		"rates := import(\"lib/rates\")\n"+
		"import(\"io\").print(\"discarded\")\n"+
		"x := 1 + 2          // => 3\n"+
		"[3, 1, 2].sort()    // => [1, 2, 3]\n"+
		"[1][5]              // Error: index_out_of_bounds\n"+
		"import(\"os\").args()  // => [\"pass_test.kvn\"]\n"+
		"require(rates.v == 20, \"vat\")\n")
	writeFile(t, dir, "fail_test.kvn", "x := 1 + 2          // => 4\n"+
		"[1, 2] + [3]        // => [1, 2, 3]\n"+
		"1 / 0               // Error: conversion\n"+
		"1                   // Error: invalid_value\n"+
		"f := func(v) { return v[3] }\n"+
		"f([1])\n"+
		"z := 3              // => 3\n")
	writeFile(t, dir, "parse_test.kvn", "x := 1\ny := )\n")
	writeFile(t, dir, "compile_test.kvn", "x := 1\nio.print(x)\n")
	writeFile(t, dir, "layout_test.kvn", "x := [\n1, // => 1\n]\n")

	// a passing file: its line and the total, nothing else; the script's own output discarded
	code, out, errOut := kavunRun(t, "", "test", "pass_test.kvn")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "", errOut)
	require.Equal(t, "ok    pass_test.kvn  (4 checks)\nok    1 file\n", out)
	// -v lists every check
	_, out, _ = kavunRun(t, "", "test", "-v", "pass_test.kvn")
	require.Equal(t, "pass_test.kvn:4: `x := 1 + 2` => 3\npass_test.kvn:5: `[3, 1, 2].sort()` => [1, 2, 3]\n"+
		"pass_test.kvn:6: `[1][5]` raises index_out_of_bounds\npass_test.kvn:7: `import(\"os\").args()` => [\"pass_test.kvn\"]\n"+
		"ok    pass_test.kvn  (4 checks)\nok    1 file\n", out)

	// a failing file: each failing check (a wrong value, a wrong kind, no raise), the unexpected raise as run prints it
	// (the file's own positions), its line with the counts, the total
	code, out, errOut = kavunRun(t, "", "test", "fail_test.kvn")
	require.Equal(t, 1, code)
	require.Equal(t, "", errOut)
	require.Equal(t, "fail_test.kvn:1: `x := 1 + 2`\n\texpected: 4\n\tactual:   3\n"+
		"fail_test.kvn:3: `1 / 0`\n\texpected: raises conversion\n\tactual:   raises division_by_zero: error(\"division by zero\")\n"+
		"fail_test.kvn:4: `1`\n\texpected: raises invalid_value\n\tactual:   does not raise\n"+
		"Runtime Error: index_out_of_bounds: (index access) 3 out of range [0, 1]\n"+
		"\thint: write a[?3] or a.get(3, default) if the position may be absent\n"+
		"\tat fail_test.kvn:5:24 in f\n\tat fail_test.kvn:6:2 in fail_test\n"+
		"FAIL  fail_test.kvn  (1 problem, 3 of 4 checks failed)\nFAIL  1 of 1 file\n", out)
	// the same raise as kavun run reports it
	writeFile(t, dir, "raise.kvn", "f := func(v) { return v[3] }\nf([1])\n")
	_, _, runErr := kavunRun(t, "", "run", "--no-hints", "raise.kvn")
	require.Equal(t, "Runtime Error: index_out_of_bounds: (index access) 3 out of range [0, 1]\n\tat raise.kvn:1:24 in f\n\tat raise.kvn:2:2 in raise\n", runErr)
	_, out, _ = kavunRun(t, "", "test", "--no-hints", "fail_test.kvn")
	require.False(t, strings.Contains(out, "hint:"), out)

	// a file that does not parse or compile, or has a layout problem: its one problem, as check prints it; it does
	// not run, and its line counts the checks not run
	for _, c := range []struct{ file, text, counts string }{
		{"parse_test.kvn", "Parse Error: expected operand, found ')'\n\tat parse_test.kvn:2:6\n", "1 problem"},
		{"compile_test.kvn", "Compile Error: unresolved reference 'io'\n\thint: import it first: io := import(\"io\")\n\tat compile_test.kvn:2:1\n", "1 problem"},
		{"layout_test.kvn", "Error: a check comment inside a multi-line statement: put it on the line that ends the statement\n\tat layout_test.kvn:2:4\n", "1 problem, 1 check not run"},
	} {
		code, out, _ := kavunRun(t, "", "test", c.file)
		require.Equal(t, 1, code, c.file)
		require.Equal(t, c.text+"FAIL  "+c.file+"  ("+c.counts+")\nFAIL  1 of 1 file\n", out)
	}
	writeFile(t, dir, "uncompiled_test.kvn", "x := 1   // => 1\ny := nope\nx   // => 1\n")
	_, out, _ = kavunRun(t, "", "test", "uncompiled_test.kvn")
	require.True(t, strings.HasSuffix(out, "FAIL  uncompiled_test.kvn  (1 problem, 2 checks not run)\nFAIL  1 of 1 file\n"), out)

	// several files, in order: the total counts the failing ones
	code, out, _ = kavunRun(t, "", "test", "pass_test.kvn", "parse_test.kvn", "fail_test.kvn")
	require.Equal(t, 1, code)
	require.True(t, strings.HasPrefix(out, "ok    pass_test.kvn  (4 checks)\nParse Error: "), out)
	require.True(t, strings.HasSuffix(out, "FAIL  fail_test.kvn  (1 problem, 3 of 4 checks failed)\nFAIL  2 of 3 files\n"), out)
	code, out, _ = kavunRun(t, "", "test", "pass_test.kvn", "pass_test.kvn")
	require.Equal(t, 0, code)
	require.True(t, strings.HasSuffix(out, "ok    2 files\n"), out)

	// --json: the failures only, as records on stdout — a failing check of phase test, kind check_failed, at its
	// comment, with want and got; the raise, the parse error and the layout problem as their own records
	code, out, errOut = kavunRun(t, "", "test", "--json", "pass_test.kvn", "fail_test.kvn", "parse_test.kvn", "layout_test.kvn")
	require.Equal(t, 1, code)
	require.Equal(t, "", errOut)
	ds, ms := decodeRecords(t, out)
	require.Equal(t, 6, len(ds), out)
	check := func(line int, message, want, got string) diag.Diagnostic {
		return diag.Diagnostic{Severity: "error", Phase: "test", Kind: "check_failed", Message: message,
			File: "fail_test.kvn", Line: line, Col: 21, Want: want, Got: got}
	}
	for i, want := range []diag.Diagnostic{
		check(1, "expected 4, got 3", "4", "3"),
		check(3, "expected a raise of conversion, got a raise of division_by_zero: error(\"division by zero\")", "conversion", "division_by_zero"),
		check(4, "expected a raise of invalid_value, got no raise", "invalid_value", ""),
	} {
		require.True(t, reflect.DeepEqual(want, ds[i]), "record %d: %+v", i, ds[i])
	}
	requireMapKeys(t, ms[0], "severity", "phase", "kind", "message", "file", "line", "col", "want", "got")
	requireMapKeys(t, ms[2], "severity", "phase", "kind", "message", "file", "line", "col", "want")
	d := ds[3]
	require.True(t, d.Phase == "run" && d.Kind == "index_out_of_bounds" && d.Category == "runtime" && !d.Fatal &&
		d.File == "fail_test.kvn" && d.Line == 5 && d.Col == 24 && d.Hint != "", "%+v", d)
	require.True(t, reflect.DeepEqual([]diag.Frame{{Function: "f", File: "fail_test.kvn", Line: 5, Col: 24},
		{Function: "fail_test", File: "fail_test.kvn", Line: 6, Col: 2}}, d.Trace), "%+v", d.Trace)
	require.True(t, reflect.DeepEqual(diag.Diagnostic{Severity: "error", Phase: "parse", Kind: "syntax",
		Message: "expected operand, found ')'", File: "parse_test.kvn", Line: 2, Col: 6, EndLine: 2, EndCol: 7}, ds[4]), "%+v", ds[4])
	require.True(t, reflect.DeepEqual(diag.Diagnostic{Severity: "error", Phase: "test", Kind: "invalid_check",
		Message: "a check comment inside a multi-line statement: put it on the line that ends the statement",
		File:    "layout_test.kvn", Line: 2, Col: 4}, ds[5]), "%+v", ds[5])
	code, out, _ = kavunRun(t, "", "test", "--json", "-v", "pass_test.kvn")
	require.True(t, code == 0 && out == "", "%d %q", code, out)
	_, out, _ = kavunRun(t, "", "test", "--json", "--no-hints", "fail_test.kvn")
	ds, _ = decodeRecords(t, out)
	require.Equal(t, "", ds[3].Hint)
	for _, k := range []string{"check_failed", "invalid_check"} {
		info, ok := errs.LookupKind(k)
		require.True(t, ok && info.Phases == errs.PhaseTest, k)
	}

	// each file runs as kavun run runs it: from another directory, its own directory mounted; --mount adds more
	sub := t.TempDir()
	writeFile(t, sub, "fin/vat.kvn", "export v := 7\n")
	writeFile(t, dir, "mount_test.kvn", "import(\"vendor/fin/vat\").v  // => 7\n")
	writeFile(t, dir, "root_test.kvn", "import(\"lib/rates\").v  // => 20\n")
	t.Chdir(sub)
	code, out, _ = kavunRun(t, "", "test", "--mount", "vendor="+sub, filepath.Join(dir, "mount_test.kvn"), filepath.Join(dir, "root_test.kvn"))
	require.Equal(t, 0, code, out)
	code, out, _ = kavunRun(t, "", "test", "--json", filepath.Join(dir, "mount_test.kvn"))
	require.Equal(t, 1, code)
	ds, _ = decodeRecords(t, out)
	require.Equal(t, "module_not_found", ds[0].Kind)

	// a wrong command line, before any file runs: exit 2, text on stderr
	t.Chdir(dir)
	kvc := compiledFile(t, dir, "app.kvc", "x := 1\n", "")
	for _, c := range []struct {
		args []string
		text string
	}{
		{[]string{"test"}, "Error: kavun test needs one or more files\n"},
		{[]string{"test", "lib"}, "Error: lib is a directory\n\thint: name its files: kavun test lib/*.kvn\n"},
		{[]string{"test", "-"}, "Error: kavun test takes files, not stdin ('-')\n"},
		{[]string{"test", "pass_test.kvn", kvc}, "Error: " + kvc + " holds a compiled program\n\thint: test the source it was built from\n"},
		{[]string{"test", "pass_test.kvn", "--json"}, "Error: open --json: no such file or directory\n\thint: options go before the files: kavun test --json pass_test.kvn\nRun 'kavun test --help' for usage.\n"},
		{[]string{"test", "pass_test.kvn", "missing.kvn"}, "Error: open missing.kvn: "},
		{[]string{"test", "--color", "sometimes", "pass_test.kvn"}, "Error: invalid value"},
		{[]string{"test", "--mount", "x=" + filepath.Join(dir, "missing"), "pass_test.kvn"}, "Error: mount"},
	} {
		code, out, errOut := kavunRun(t, "", c.args...)
		require.Equal(t, 2, code, "%q: %s", c.args, errOut)
		require.Equal(t, "", out, "%q", c.args)
		require.True(t, strings.HasPrefix(errOut, c.text), "%q: %s", c.args, errOut)
	}

	for _, h := range []string{directoryHint("lib"), "test the source it was built from", "check the source it was built from"} {
		require.NoError(t, hint.CheckStyle(h))
	}
	require.Equal(t, "", directoryHint("my dir")) // not one shell word: no command to advise
	_, _, errOut = kavunRun(t, "", "test", "--no-hints", "lib")
	require.Equal(t, "Error: lib is a directory\nRun 'kavun test --help' for usage.\n", errOut)

	// the hints followed: the shell's glob of the directory, the options moved before the files
	glob, err := filepath.Glob(filepath.Join("lib", "*.kvn"))
	require.NoError(t, err)
	code, out, errOut = kavunRun(t, "", append([]string{"test"}, glob...)...)
	require.True(t, code == 0 && strings.HasSuffix(out, "ok    1 file\n"), "%d %s %s", code, out, errOut)
	for _, args := range [][]string{
		{"pass_test.kvn", "--json"},
		{"pass_test.kvn", "-v", "--mount", "vendor=lib", "pass_test.kvn"},
		{"pass_test.kvn", "--mount=vendor=lib", "--color", "never"},
	} {
		code, _, errOut = kavunRun(t, "", append([]string{"test"}, args...)...)
		require.Equal(t, 2, code, "%q", args)
		_, h, ok := strings.Cut(errOut, "\thint: options go before the files: kavun ")
		require.True(t, ok, "%q: %s", args, errOut)
		h, _, _ = strings.Cut(h, "\n")
		require.NoError(t, hint.CheckStyle("options go before the files: kavun "+h))
		code, out, errOut = kavunRun(t, "", strings.Fields(h)...)
		require.Equal(t, 0, code, "%q → %q: %s %s", args, h, out, errOut)
	}
	// an operand that names no option, or no file left: no hint
	for _, args := range [][]string{{"pass_test.kvn", "--nope"}, {"--", "--json"}} {
		_, _, errOut = kavunRun(t, "", append([]string{"test"}, args...)...)
		require.False(t, strings.Contains(errOut, "hint:"), "%q: %s", args, errOut)
	}

	// os.exit in a file ends that file, not the command: a problem of the file (after the checks it ran), and the next
	// file runs
	writeFile(t, dir, "exit_test.kvn", "1 + 1   // => 3\n2   // => 2\nimport(\"os\").exit(0)\n3   // => 3\n")
	code, out, errOut = kavunRun(t, "", "test", "-v", "exit_test.kvn", "pass_test.kvn")
	require.Equal(t, 1, code, errOut)
	require.Equal(t, "exit_test.kvn:1: `1 + 1`\n\texpected: 3\n\tactual:   2\nexit_test.kvn:2: `2` => 2\n"+
		"Error: the file called os.exit(0)\n\tat exit_test.kvn\n"+
		"FAIL  exit_test.kvn  (1 problem, 1 of 2 checks failed)\n", out[:strings.Index(out, "pass_test.kvn:4")])
	require.True(t, strings.HasSuffix(out, "ok    pass_test.kvn  (4 checks)\nFAIL  1 of 2 files\n"), out)
	_, out, _ = kavunRun(t, "", "test", "--json", "exit_test.kvn")
	ds, _ = decodeRecords(t, out)
	require.True(t, len(ds) == 2 && reflect.DeepEqual(diag.Diagnostic{Severity: "error", Phase: "test", Kind: "invalid_check",
		Message: "the file called os.exit(0)", File: "exit_test.kvn"}, ds[1]), "%s", out)

	// a file starting with a byte order mark tests as it runs
	writeFile(t, dir, "bom_test.kvn", "\uFEFFx := 1 + 1   // => 2\n")
	code, out, _ = kavunRun(t, "", "test", "bom_test.kvn")
	require.Equal(t, 0, code, out)

	// a name declared on an // Error: line is not visible after it (the statement runs inside a function): said so,
	// at the file's position
	writeFile(t, dir, "scope_test.kvn", "x := 1\nn := int(\"a\")   // Error: conversion\nint m = int(\"b\")   // Error: conversion\ny := n\n")
	code, out, _ = kavunRun(t, "", "test", "scope_test.kvn")
	require.Equal(t, 1, code)
	require.Equal(t, "Error: `n` is declared on the `// Error:` line scope_test.kvn:2, and a name declared on an `// Error:` line is not visible after it\n"+
		"\tat scope_test.kvn:4:6\nFAIL  scope_test.kvn  (1 problem, 2 checks not run)\nFAIL  1 of 1 file\n", out)
	writeFile(t, dir, "scope2_test.kvn", "int m = int(\"b\")   // Error: conversion\nm\n")
	_, out, _ = kavunRun(t, "", "test", "scope2_test.kvn")
	require.True(t, strings.HasPrefix(out, "Error: `m` is declared on the `// Error:` line scope2_test.kvn:1,"), out)

	// an empty check is a layout problem, never a comparison against nothing
	writeFile(t, dir, "empty_test.kvn", "x := 1   // =>\n1 / 0   // Error:\n2   // => 2\n")
	_, out, _ = kavunRun(t, "", "test", "empty_test.kvn")
	require.Equal(t, "Error: a `// =>` check needs an expected value\n\tat empty_test.kvn:1:10\n"+
		"Error: a `// Error:` check needs an error kind\n\tat empty_test.kvn:2:9\n"+
		"FAIL  empty_test.kvn  (2 problems, 1 check not run)\nFAIL  1 of 1 file\n", out)

	// the help names the exit codes and os.exit
	_, out, _ = kavunRun(t, "", "test", "--help")
	require.True(t, strings.Contains(out, "calls os.exit is reported as a problem") && strings.Contains(out, "Exit codes: 0 every file passes; 1"), out)

	// colour: auto follows stdout (a buffer: none); always colours the problems' text
	_, out, _ = kavunRun(t, "", "test", "--color", "always", "parse_test.kvn")
	require.True(t, strings.HasPrefix(out, "\x1b[1;31mParse Error:\x1b[0m "), "%q", out)
	_, out, _ = kavunRun(t, "", "test", "parse_test.kvn")
	require.False(t, strings.Contains(out, "\x1b["), "%q", out)
}

// D-03: an option written after a command's operands is an operand; check, build, disasm, inspect, keygen, test and
// doc refuse it with the hint writing the options first — built from the command line as given, only when the word
// names an option of that command — and the hint followed works. run takes such words as the script's arguments.
func TestOptionsAfterOperands(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, dir, "app.kvn", "x := 1\n")
	writeFile(t, dir, "lib/m.kvn", "export k := 1\n")
	require.NoError(t, GenerateKey("app.key"))
	kvc := compiledFile(t, dir, "app.kvc", "x := 1\n", "app.key")
	kvc = filepath.Base(kvc)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"check", "app.kvn", "--json"}, "options go before the file: kavun check --json app.kvn"},
		{[]string{"check", "--no-hints", "app.kvn", "--mount", "lib=lib"}, "options go before the file: kavun check --no-hints --mount lib=lib app.kvn"},
		{[]string{"build", "app.kvn", "-O2", "-o", "out.kvc"}, "options go before the file: kavun build -O2 -o out.kvc app.kvn"},
		{[]string{"build", "--", "app.kvn", "-oout.kvc"}, "options go before the file: kavun build -oout.kvc app.kvn"},
		{[]string{"disasm", "app.kvn", "-O", "2"}, "options go before the file: kavun disasm -O 2 app.kvn"},
		{[]string{"inspect", kvc, "--key", "app.key"}, "options go before the file: kavun inspect --key app.key " + kvc},
		{[]string{"keygen", "new.key", "--help"}, "options go before the path: kavun keygen --help new.key"},
		{[]string{"test", "app.kvn", "-v"}, "options go before the files: kavun test -v app.kvn"},
		{[]string{"doc", "string", "--markdown"}, "options go before the name: kavun doc --markdown string"},
	} {
		code, out, errOut := kavunRun(t, "", c.args...)
		require.Equal(t, 2, code, "%q: %s", c.args, errOut)
		require.Equal(t, "", out, "%q", c.args)
		require.True(t, strings.Contains(errOut, "\thint: "+c.want+"\n"), "%q: %s", c.args, errOut)
		h := followHint(t, errOut, "options go before the ")
		code, _, errOut = kavunRun(t, "", h...)
		require.Equal(t, 0, code, "%q → %q: %s", c.args, h, errOut)
	}
	// a word that names no option of the command, an option without its value, a word a shell reads otherwise: no hint
	for _, args := range [][]string{
		{"check", "app.kvn", "-v"},
		{"inspect", kvc, "-O2"},
		{"keygen", "new2.key", "--json"},
		{"build", "app.kvn", "-o"},
		{"check", "app.kvn", "--mount", "a b=lib"},
	} {
		code, _, errOut := kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%q: %s", args, errOut)
		require.False(t, strings.Contains(errOut, "hint:"), "%q: %s", args, errOut)
	}
	// keygen ends its options at the operand, as every command does: --help after the path is an operand
	code, out, errOut := kavunRun(t, "", "keygen", "x.key", "--help")
	require.Equal(t, 2, code)
	require.Equal(t, "", out)
	require.True(t, strings.HasPrefix(errOut, "Error: kavun keygen takes the key file's path, got also \"--help\"\n"), errOut)
	_, err := os.Stat("x.key")
	require.True(t, errors.Is(err, os.ErrNotExist), "%v", err)
	// run: the words after the script are the script's
	code, _, errOut = kavunRun(t, "", "run", "app.kvn", "--json")
	require.Equal(t, 0, code, errOut)
}

// build and disasm print a compile error as run and check do: --no-hints leaves the hint out, --color decides the
// colour; a key file too short says how to make one, and the hint followed works.
func TestBuildDisasmErrorFlags(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	bad := writeFile(t, dir, "bad.kvn", "count = 1\n")
	for _, cmd := range []string{"build", "disasm"} {
		code, _, errOut := kavunRun(t, "", cmd, bad)
		require.Equal(t, 1, code)
		require.True(t, strings.HasPrefix(errOut, "Compile Error: 'count' is not declared\n\thint: "), errOut)
		code, _, errOut = kavunRun(t, "", cmd, "--no-hints", bad)
		require.Equal(t, 1, code)
		require.True(t, strings.HasPrefix(errOut, "Compile Error: 'count' is not declared\n\tat "), errOut)
		_, _, errOut = kavunRun(t, "", cmd, "--color", "always", bad)
		require.True(t, strings.HasPrefix(errOut, "\x1b[1;31mCompile Error:\x1b[0m "), "%q", errOut)
		_, _, errOut = kavunRun(t, "", cmd, "--color", "never", bad)
		require.False(t, strings.Contains(errOut, "\x1b["), "%q", errOut)
		code, _, errOut = kavunRun(t, "", cmd, "--color", "sometimes", bad)
		require.Equal(t, 2, code)
		require.Equal(t, "Error: invalid value \"sometimes\" for --color\n\thint: use auto, always or never\nRun 'kavun "+cmd+" --help' for usage.\n", errOut)
		code, _, errOut = kavunRun(t, "", cmd, "-O9", bad)
		require.Equal(t, 2, code)
		require.Equal(t, "Error: invalid optimization level 9\n\thint: use 0, 1, 2 or 3\nRun 'kavun "+cmd+" --help' for usage.\n", errOut)
	}
	require.NoError(t, hint.CheckStyle("use 0, 1, 2 or 3"))

	short := writeFile(t, dir, "short.key", "abcd\n")
	app := writeFile(t, dir, "app.kvn", "x := 1\n")
	code, _, errOut := kavunRun(t, "", "build", "--key", short, app)
	require.Equal(t, 2, code)
	require.True(t, strings.HasPrefix(errOut, "Error: key file "+short+": key too short: 2 bytes (min: 32)\n\thint: generate a key: kavun keygen <new path>\n"), errOut)
	h := followHint(t, errOut, "generate a key: kavun ")
	newKey := filepath.Join(dir, "new.key")
	code, _, errOut = kavunRun(t, "", h[0], newKey)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "build", "--key", newKey, app)
	require.Equal(t, 0, code, errOut)
}

// D-23: kavun disasm lists source (compiled at -O) and compiled files (content decides; a key verifies); a compile
// error or a refused file exits 1, a wrong command line or a missing file 2.
func TestDisasm(t *testing.T) {
	t.Setenv(keyFileEnv, "")
	dir := t.TempDir()
	src := "f := func(x) { return x * 2 }\ny := f(21)\n"
	app := writeFile(t, dir, "app.kvn", src)

	code, out, errOut := kavunRun(t, "", "disasm", app)
	require.Equal(t, 0, code, errOut)
	for _, want := range []string{"main app.kvn\n", "function #0 f app.kvn:1:6 (x)\n", "LOAD_STATIC_COMPILED_FUNCTION 0        (#0 f)", "LOAD_LOCAL                    0        (x)"} {
		require.True(t, strings.Contains(out, want), "want %q in\n%s", want, out)
	}
	code, opt, errOut := kavunRun(t, "", "disasm", "-O3", app)
	require.Equal(t, 0, code, errOut)
	require.True(t, strings.HasPrefix(opt, "main app.kvn\n"), opt)

	compiled := compiledFile(t, dir, "app.kvc", src, "")
	code, fromFile, errOut := kavunRun(t, "", "disasm", compiled)
	require.Equal(t, 0, code, errOut)
	// the same listing (compiledFile builds from src.kvn): the file set and the definitions travel in the bytecode
	require.Equal(t, strings.ReplaceAll(out, "app.kvn", "src.kvn"), fromFile)

	keyPath := filepath.Join(dir, "app.key")
	require.NoError(t, GenerateKey(keyPath))
	signed := compiledFile(t, dir, "signed.kvc", src, keyPath)
	code, _, errOut = kavunRun(t, "", "disasm", "--key", keyPath, signed)
	require.Equal(t, 0, code, errOut)
	code, _, errOut = kavunRun(t, "", "disasm", "--key", keyPath, compiled) // unsigned under a key: refused
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(errOut, "untrusted"), errOut)
	code, _, errOut = kavunRun(t, "", "disasm", "--key", keyPath, app) // source is compiled, key or not
	require.Equal(t, 0, code, errOut)
	otherKey := filepath.Join(dir, "other.key")
	require.NoError(t, GenerateKey(otherKey))
	code, _, errOut = kavunRun(t, "", "disasm", "--key", otherKey, signed) // signed under another key: refused
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(errOut, "untrusted"), errOut)

	// a compiled file cut short is refused, not listed
	data, err := os.ReadFile(compiled)
	require.NoError(t, err)
	code, _, errOut = kavunRun(t, "", "disasm", writeFile(t, dir, "cut.kvc", string(data[:len(data)/2])))
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(errOut, "not Kavun bytecode"), errOut)

	// source from stdin
	code, out, errOut = kavunRun(t, "y := 1\n", "disasm", "-")
	require.Equal(t, 0, code, errOut)
	require.True(t, strings.HasPrefix(out, "main (stdin)\n") && strings.Contains(out, "PUSH_INT"), out)

	// a mounted module: its body is listed, and the import's skip is a jump target
	modDir := t.TempDir()
	writeFile(t, modDir, "m.kvn", "export k := 1\n")
	usesMod := writeFile(t, dir, "uses_mod.kvn", "m := import(\"lib/m\")\n")
	code, out, errOut = kavunRun(t, "", "disasm", usesMod)
	require.Equal(t, 1, code, out) // without the mount the module is not found
	code, out, errOut = kavunRun(t, "", "disasm", "--mount", "lib="+modDir, usesMod)
	require.Equal(t, 0, code, errOut)
	for _, want := range []string{"(#0 lib/m, initialised: to 3)", ">>     3 STORE_GLOBAL", "\nmodule #0 lib/m "} {
		require.True(t, strings.Contains(out, want), "want %q in\n%s", want, out)
	}

	code, _, errOut = kavunRun(t, "", "disasm", writeFile(t, dir, "bad.kvn", "x := nope_var\n"))
	require.Equal(t, 1, code)
	require.True(t, strings.HasPrefix(errOut, "Compile Error: "), errOut)

	for _, args := range [][]string{
		{"disasm"},
		{"disasm", app, app},
		{"disasm", "-O7", app},
		{"disasm", filepath.Join(dir, "missing.kvn")},
		{"disasm", "--key", filepath.Join(dir, "missing.key"), compiled},
	} {
		code, _, errOut = kavunRun(t, "", args...)
		require.Equal(t, 2, code, "%v: %s", args, errOut)
	}
}

// docRun runs kavun doc in this process with the environment of a colour terminal (NO_COLOR empty, TERM xterm), so
// only the stream and the flags decide whether the entry is rendered: stdout here is a buffer, no terminal.
func docRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	c := newCLI(strings.NewReader(""), &out, &errOut)
	c.getenv = func(k string) string {
		if k == "TERM" {
			return "xterm"
		}
		return ""
	}
	code := c.main(append([]string{"doc"}, args...))
	return code, out.String(), errOut.String()
}

// docHeadings answers the qualified headings of kavun doc's Markdown, in order: one per entry shown.
func docHeadings(md string) []string {
	var out []string
	for _, line := range strings.Split(md, "\n") {
		for _, p := range []string{"# type/", "# builtin/", "# builtins", "# module/"} {
			if strings.HasPrefix(line, p) {
				out = append(out, strings.TrimPrefix(line, "# "))
			}
		}
	}
	return out
}

// D-24: a name finds every entry of it, each under its qualified heading, types first, then the builtins, then the
// modules; a dotted or qualified name finds one; a type or module name its page.
func TestDocLookup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args     []string
		headings []string
	}{
		{[]string{"pad_start"}, []string{"type/array/pad_start", "type/bytes/pad_start", "type/runes/pad_start", "type/string/pad_start"}},
		{[]string{"uuid"}, []string{"type/uuid", "builtin/uuid", "module/uuid"}},
		{[]string{"string.pad_start"}, []string{"type/string/pad_start"}},
		{[]string{"type/string/pad_start"}, []string{"type/string/pad_start"}},
		{[]string{"kavun:type/string/pad_start"}, []string{"type/string/pad_start"}},
		{[]string{"fin.irr"}, []string{"module/fin/irr"}},
		{[]string{"module/fin/irr"}, []string{"module/fin/irr"}},
		{[]string{"math.pi"}, []string{"module/math/pi"}},
		{[]string{"builtin/range"}, []string{"builtin/range"}},
		{[]string{"range"}, []string{"type/range", "builtin/range"}},
		{[]string{"fin.year_fraction"}, []string{"type/fin.year_fraction", "module/fin/year_fraction"}},
		{[]string{"builtins"}, []string{"builtins"}},
		{[]string{"fin.dated_rates.at"}, []string{"type/fin.dated_rates/at"}},
		{[]string{"calendar.month.march"}, []string{"type/calendar.month"}}, // an enum's element: its enum
		{[]string{"len"}, []string{"builtin/len"}},
	} {
		code, out, errOut := docRun(t, tc.args...)
		require.Equal(t, 0, code, "%v: %s", tc.args, errOut)
		got := docHeadings(out)
		require.True(t, slices.Equal(tc.headings, got), "%v: headings %q, want %q", tc.args, got, tc.headings)
		require.True(t, !strings.Contains(out, "kavun:type/") && !strings.Contains(out, "kavun:module/"), "%v: a kavun: link left", tc.args)
	}

	// the spellings of one entry show the same text
	_, qualified, _ := docRun(t, "type/string/pad_start")
	_, dotted, _ := docRun(t, "string.pad_start")
	require.Equal(t, qualified, dotted)

	// a type's page: its members with it; a module's page: its grant line, functions and constants
	_, out, _ := docRun(t, "string")
	require.True(t, slices.Equal([]string{"type/string", "builtin/string"}, docHeadings(out)), out[:200])
	require.True(t, strings.Contains(out, "\n## Members\n") && strings.Contains(out, "\n### `pad_start(int n, string fill = ' ') string`\n"), "string's page")
	_, out, _ = docRun(t, "math")
	require.True(t, strings.HasPrefix(out, "# module/math\n"), out[:100])
	require.True(t, strings.Contains(out, "**Pure** — importable by default.") && strings.Contains(out, "\n## Functions\n") &&
		strings.Contains(out, "\n## Constants\n") && strings.Contains(out, "\n### `float pi`\n"), "math's page")
	require.True(t, strings.Contains(out, "\n## Constants\n\n- `float e`\n- `float inf`\n- `float ln10`\n"), "math's constants index")

	// a plain name that names a builtin, a type or a module: those in full, then the other entries of that name in
	// one line; a name naming none of them: every entry in full, no such line
	_, out, _ = docRun(t, "len")
	require.True(t, strings.HasSuffix(out, "\n\nAlso: `type/array/len`, `type/bytes/len`, `type/dict/len`, `type/range/len`, `type/runes/len`, `type/string/len`\n"), out)
	require.Equal(t, 1, strings.Count(out, "Also: "))
	_, out, _ = docRun(t, "pad_start")
	require.True(t, !strings.Contains(out, "Also: "), out)
	_, out, _ = docRun(t, "string.len")
	require.True(t, !strings.Contains(out, "Also: "), out)
}

// D-24, D-15: a name not found is exit 1, nothing on stdout, with the names it may stand for — the hint tables'
// (another language's name), else did-you-mean.
func TestDocNotFound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, hint string }{
		{"string.pad_strat", "did you mean string.pad_start?"},
		{"type/strng", "did you mean type/string?"},
		{"filter", "use keep_if; see kavun doc keep_if"},
		{"array.filter", "use keep_if; see kavun doc array.keep_if"},
		{"type/array/filter", "use keep_if; see kavun doc array.keep_if"}, // a qualified name: the same advice
		{"json.parse", "use json.decode; see kavun doc json.decode"},
		{"null", "use undefined"},
		{"nosuch", ""},
		// a row pairing several names with several targets: its own advice, as the language gives it, no target named
		{"math.sqrt", "use the float member x.sqrt() (an int: x.float().sqrt())"},
		{"math.floor", "use the float members x.round_floor(0) / x.round_ceiling(0) (an int is already whole)"},
		{"float.ceil", "use round_floor(0) / round_ceiling(0) / round_down(0)"},
		{"int.floor", "an int is already whole: no rounding is needed"},
		// a name meaning another thing on another type or module: where each is read
		{"find", "it depends where: kavun doc type/array/find or type/regex/find"},
		{"regex.match", "it depends where: kavun doc type/regex/match or module/regex/match"},
		// misspellings: did-you-mean, a row's name through one swapped pair
		{"lenght", "use len(); see kavun doc len"},
		{"builtin", "did you mean builtins?"},
		// a guide page beside the reference
		{"kavun:doc/embedding", "a guide page, not an entry: https://github.com/jokruger/kavun/blob/main/docs/embedding.md"},
		{"doc/no_such_page", ""},
	} {
		code, out, errOut := docRun(t, tc.name)
		require.Equal(t, 1, code, tc.name)
		require.Equal(t, "", out, tc.name)
		want := fmt.Sprintf("Error: no entry %q in the reference\n", tc.name)
		if tc.hint != "" {
			want += "\thint: " + tc.hint + "\n"
		}
		require.Equal(t, want, errOut, tc.name)
	}
	// the hint is advice that works: the name it gives is found
	code, _, errOut := docRun(t, "keep_if")
	require.Equal(t, 0, code, errOut)
}

// D-26: -k lists every entry whose qualified name, summary or foreign names (the hint tables') hold every word, one
// line each, a foreign name that matched in parentheses; none found is exit 1; no word is a usage error.
func TestDocSearch(t *testing.T) {
	t.Parallel()
	code, out, errOut := docRun(t, "-k", "filter")
	require.Equal(t, 0, code, errOut)
	require.True(t, strings.Contains(out, "type/array/keep_if (filter) — Keep only the elements that pass the test; see `remove_if`.\n"), out)
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		require.True(t, strings.Contains(line, " — "), line)
	}

	// a foreign name is marked only where its row pairs it with that entry alone: ceil is round_floor's, round_ceiling's or
	// round_down's by the row, which does not say which
	code, out, _ = docRun(t, "-k", "ceil")
	require.Equal(t, 0, code)
	require.True(t, !strings.Contains(out, "(ceil"), out)

	// an option after the words is no word: exit 2, with the command line that works
	code, out, errOut = docRun(t, "-k", "filter", "--markdown")
	require.Equal(t, 2, code)
	require.Equal(t, "", out)
	require.True(t, strings.Contains(errOut, "\thint: options go before the words: kavun doc -k --markdown filter\n"), errOut)
	code, _, errOut = docRun(t, "-k", "--markdown", "filter")
	require.Equal(t, 0, code, errOut)

	// words are ANDed and case is ignored; a word the entry's own name holds marks nothing
	code, out, _ = docRun(t, "-k", "ARRAY", "sort")
	require.Equal(t, 0, code)
	require.True(t, strings.Contains(out, "type/array/sort — ") && strings.Contains(out, "type/array/rsort — "), out)
	require.True(t, !strings.Contains(out, "type/string/"), out)

	code, out, errOut = docRun(t, "-k", "zzqqxx")
	require.Equal(t, 1, code)
	require.Equal(t, "", out)
	require.Equal(t, "Error: no entry of the reference matches \"zzqqxx\"\n", errOut)

	code, _, _ = docRun(t, "-k")
	require.Equal(t, 2, code)
	code, _, _ = docRun(t, "a", "b")
	require.Equal(t, 2, code)
}

// D-25: Markdown unless stdout is a terminal with colour on — a buffer (a pipe) gets Markdown, --markdown always, and
// --color always renders; an entry's Markdown is its declaration in the reference, summary and body as declared.
func TestDocOutput(t *testing.T) {
	t.Parallel()
	ref, err := kavun.Reference()
	require.NoError(t, err)
	var md string
	for _, typ := range ref.Types {
		if typ.Name == "array" {
			for _, m := range typ.Members {
				if m.Name == "pad_start" {
					require.True(t, len(m.Doc.Links()) == 0, "the entry chosen has no link to show")
					md = "# type/array/pad_start\n\n`pad_start(int n, any ?fill) array`\n\n" + m.Summary + "\n\n" + m.Doc.Markdown() + "\n"
				}
			}
		}
	}
	require.True(t, md != "", "array.pad_start is in the reference")

	for _, args := range [][]string{
		{"array.pad_start"},                                    // piped: Markdown
		{"--markdown", "array.pad_start"},                      // Markdown
		{"--markdown", "--color", "always", "array.pad_start"}, // --markdown wins over colour
		{"--color", "never", "array.pad_start"},
	} {
		code, out, errOut := docRun(t, args...)
		require.Equal(t, 0, code, "%v: %s", args, errOut)
		require.Equal(t, md, out, "%v", args)
	}

	code, out, errOut := docRun(t, "--color", "always", "array.pad_start")
	require.Equal(t, 0, code, errOut)
	require.True(t, strings.Contains(out, "\x1b["), "rendered: escape codes")
	require.True(t, strings.Contains(stripANSI(out), "type/array/pad_start"), "rendered: the heading")

	code, _, _ = docRun(t, "--color", "sometimes", "array.pad_start")
	require.Equal(t, 2, code)

	// an option after the name: exit 2, with the command line that works — which does
	code, out, errOut = docRun(t, "string", "--markdown")
	require.Equal(t, 2, code)
	require.Equal(t, "", out)
	require.True(t, strings.Contains(errOut, "\thint: options go before the name: kavun doc --markdown string\n"), errOut)
	code, _, errOut = docRun(t, "--color", "never", "array.pad_start", "--markdown")
	require.Equal(t, 2, code)
	require.True(t, strings.Contains(errOut, "\thint: options go before the name: kavun doc --color never --markdown array.pad_start\n"), errOut)
	code, out, errOut = docRun(t, "--color", "never", "--markdown", "array.pad_start")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, md, out)
}

// D-29: the rendered entry is in the 16 basic ANSI colours (the terminal's theme, dark or light), and nothing asks the
// terminal anything: the style is fixed (docStyle), so rendering every page answers at once.
func TestDocRenderPalette(t *testing.T) {
	t.Parallel()
	ix, err := loadDocIndex()
	require.NoError(t, err)
	extended := regexp.MustCompile("\x1b\\[[0-9;]*[34]8;[25];")
	start := time.Now()
	for _, q := range []string{"string", "fin", "builtins", "len", "array.keep_if"} {
		entries, _ := ix.lookup(q)
		var pages []string
		for _, e := range entries {
			pages = append(pages, ix.markdown(e))
		}
		out := renderDoc(strings.Join(pages, "\n\n"), docWidth)
		require.True(t, strings.Contains(out, "\x1b["), "%s: rendered", q)
		require.True(t, !extended.MatchString(out), "%s: a 256-colour or true-colour sequence: %q", q, extended.FindString(out))
		require.True(t, !strings.Contains(out, "\x1b]"), "%s: an OSC sequence", q)
	}
	require.True(t, time.Since(start) < 5*time.Second, "rendering took %v", time.Since(start))

	// a run in a terminal's environment, stdout no terminal, colour forced: no wait on the terminal
	start = time.Now()
	code, _, errOut := docRun(t, "--color", "always", "string")
	require.Equal(t, 0, code, errOut)
	require.True(t, time.Since(start) < 3*time.Second, "kavun doc --color always took %v", time.Since(start))
}

// Every entry of the reference renders, with colour and without, at a wide and a narrow width: no panic, every line
// within the width (display cells, escape codes aside) unless it is one word too wide for any line (after its
// indentation, list marker or quote bar), colour off writes no escape code, colour on only SGR sequences of the 16
// basic colours and attributes.
func TestDocRenderEveryEntry(t *testing.T) {
	t.Parallel()
	ix, err := loadDocIndex()
	require.NoError(t, err)
	sgr := regexp.MustCompile("\x1b\\[([0-9;]*)m")
	basic := regexp.MustCompile(`^(0|1|2|3|4|3[0-7]|9[0-7])$`)
	prefix := regexp.MustCompile(`^[\s│•↪]*(\d+\.\s)?`)
	for _, e := range ix.entries {
		md := ix.markdown(e)
		for _, width := range []int{docWidth, 40} {
			for _, color := range []bool{true, false} {
				out := mdterm.Render(md, mdterm.Options{Width: width, Color: color})
				if !color {
					require.True(t, !strings.Contains(out, "\x1b"), "%s: an escape code without colour", e.qname)
				}
				for _, m := range sgr.FindAllStringSubmatch(out, -1) {
					for _, p := range strings.Split(m[1], ";") {
						require.True(t, basic.MatchString(p), "%s: %q", e.qname, m[0])
					}
				}
				plain := sgr.ReplaceAllString(out, "")
				require.True(t, !strings.Contains(plain, "\x1b"), "%s: an escape code other than SGR", e.qname)
				for _, l := range strings.Split(plain, "\n") {
					if mdtermWidth(l) <= width {
						continue
					}
					rest := strings.TrimRight(l[len(prefix.FindString(l)):], " │")
					require.True(t, len(strings.Fields(rest)) == 1, "%s, width %d: %q", e.qname, width, l)
				}
			}
		}
	}
}

// mdtermWidth answers the display width of a line of text, in terminal cells.
func mdtermWidth(s string) int { return ansi.StringWidth(s) }

// D-25: a link into the reference is shown as its text and the qualified name to pass to kavun doc; a guide page's
// link points at the published page; any other link stays.
func TestDocLinks(t *testing.T) {
	t.Parallel()
	ix, err := loadDocIndex()
	require.NoError(t, err)
	for _, tc := range []struct{ in, want string }{
		{"see [`splice`](kavun:type/array/splice).", "see `splice` (`type/array/splice`)."},
		{"[the default](kavun:type/string#contextual-defaults)", "the default (`type/string`)"},
		{"[range](kavun:builtin/range) and [fin](kavun:module/fin/irr)", "range (`builtin/range`) and fin (`module/fin/irr`)"},
		{"[two\nlines](kavun:builtins)", "two\nlines (`builtins`)"},
		{"[guide](kavun:doc/embedding#handling-errors)", "[guide](" + ix.ref.Docs + "/embedding.md#handling-errors)"},
		{"[web](https://example.com) [here](#x)", "[web](https://example.com) [here](#x)"},
		{"`[code](kavun:type/int)`", "`[code](kavun:type/int)`"},
	} {
		require.Equal(t, tc.want, ix.text(tc.in), tc.in)
	}
}

// docQueries answers the names a kavun doc hint tells the reader to pass to kavun doc — after "kavun doc ", one name
// or a list "a, b or c" — or none.
func docQueries(h string) []string {
	_, rest, ok := strings.Cut(h, "kavun doc ")
	if !ok {
		return nil
	}
	var qs []string
	for _, part := range strings.Split(rest, ", ") {
		qs = append(qs, strings.Split(part, " or ")...)
	}
	return qs
}

// Following every row of the hint tables (internal/hint A and B): at every place a row is the language's answer for
// a written name (a type, a module, a bare name), each spelling of that name there (array.filter, type/array/filter,
// filter; json.parse, module/json/parse; null, builtin/null) is found, or answers a hint that begins with the row's
// own advice — a hint naming where the name means what (it depends where: …) is followed to each place — and every
// name the hint gives to pass to kavun doc finds an entry that a row answering THAT name names: never a target a row
// does not pair the name with.
func TestDocHintRows(t *testing.T) {
	t.Parallel()
	ix, err := loadDocIndex()
	require.NoError(t, err)
	has := func(typ string) func(string) bool {
		return func(target string) bool { return len(ix.target(typ, target)) > 0 }
	}
	// firstRow is the row the language answers for name at where (hint.Table.Lookup's), or nil
	firstRow := func(table hint.Table, where, typ, name string) *hint.Row {
		for i := range table {
			if r := &table[i]; r.Applies(where, has(typ)) && slices.Contains(r.Written, name) {
				return r
			}
		}
		return nil
	}
	targets := func(r *hint.Row, typ string) []*docEntry {
		var out []*docEntry
		for _, target := range r.Targets {
			out = append(out, ix.target(typ, target)...)
		}
		return out
	}
	isType := func(name string) bool { return ix.byQName["type/"+name] != nil }
	isModule := func(name string) bool { return ix.byQName["module/"+name] != nil }

	// every name any row answers, anywhere, with the targets of each such row: what a plain spelling may lead to
	anyTargets := map[string][]*docEntry{}
	for i := range hint.Members {
		r := &hint.Members[i]
		for _, typ := range ix.ref.Types {
			for _, w := range r.Written {
				if firstRow(hint.Members, typ.Name, typ.Name, w) == r {
					anyTargets[w] = append(anyTargets[w], targets(r, typ.Name)...)
				}
			}
		}
	}
	for i := range hint.Names {
		r := &hint.Names[i]
		for _, w := range r.Written {
			anyTargets[w] = append(anyTargets[w], targets(r, "")...)
		}
	}

	followed := 0
	var follow func(q, rowHint string, want []*docEntry, depth int)
	follow = func(q, rowHint string, want []*docEntry, depth int) {
		if shown, _ := ix.lookup(q); len(shown) > 0 {
			return // the name is an entry
		}
		h := ix.suggest(q)
		if rowHint != "" && !strings.HasPrefix(h, "it depends where: ") {
			require.True(t, strings.HasPrefix(h, rowHint), "%s: hint %q, want the row's advice %q", q, h, rowHint)
		}
		require.True(t, h != "" || rowHint == "", "%s: no hint", q)
		for _, sub := range docQueries(h) {
			followed++
			shown, also := ix.lookup(sub)
			if len(shown) > 0 {
				found := slices.ContainsFunc(slices.Concat(shown, also), func(e *docEntry) bool { return slices.Contains(want, e) })
				require.True(t, found, "%s: hint %q: kavun doc %s finds no entry the row names for the name", q, h, sub)
				continue
			}
			// a place: type/T/name or module/M/name, answered by its own row
			require.True(t, depth == 0 && strings.HasPrefix(h, "it depends where: "), "%s: hint %q: kavun doc %s finds nothing", q, h, sub)
			kind, rest, _ := strings.Cut(sub, "/")
			owner, name, _ := cutLast(rest, "/")
			var r *hint.Row
			typ := ""
			if kind == "type" {
				r, typ = firstRow(hint.Members, owner, owner, name), owner
			} else {
				r = firstRow(hint.Names, owner, "", name)
			}
			require.True(t, r != nil, "%s: hint %q: no row answers %s", q, h, sub)
			follow(sub, r.Hint, targets(r, typ), depth+1)
		}
	}

	for i := range hint.Members {
		r := &hint.Members[i]
		for _, typ := range ix.ref.Types {
			for _, w := range r.Written {
				if firstRow(hint.Members, typ.Name, typ.Name, w) != r {
					continue
				}
				want, rowHint := targets(r, typ.Name), r.Hint
				if isModule(typ.Name) {
					if m := firstRow(hint.Names, typ.Name, "", w); m != nil {
						want, rowHint = append(want, targets(m, "")...), "" // regex: the type's row and the module's
					}
				}
				follow(typ.Name+"."+w, rowHint, want, 0)
				follow("type/"+typ.Name+"/"+w, r.Hint, targets(r, typ.Name), 0)
				follow(w, "", anyTargets[w], 0)
			}
		}
	}
	for i := range hint.Names {
		r := &hint.Names[i]
		for _, where := range r.Where {
			for _, w := range r.Written {
				switch {
				case where == hint.Identifier || where == hint.Import:
					follow(w, "", anyTargets[w], 0)
					if firstRow(hint.Names, hint.Identifier, "", w) == r {
						follow("builtin/"+w, r.Hint, targets(r, ""), 0)
					}
				case isModule(where) && firstRow(hint.Names, where, "", w) == r:
					want, rowHint := targets(r, ""), r.Hint
					if isType(where) {
						if m := firstRow(hint.Members, where, where, w); m != nil {
							want, rowHint = append(want, targets(m, where)...), ""
						}
					}
					follow(where+"."+w, rowHint, want, 0)
					follow("module/"+where+"/"+w, r.Hint, targets(r, ""), 0)
					follow(w, "", anyTargets[w], 0)
				}
			}
		}
	}
	require.True(t, followed > 100, "only %d names followed", followed)
}
