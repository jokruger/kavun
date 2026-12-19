package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// -genkey writes one line of hex, owner-only, and never overwrites; -key (or $KAVUN_KEY_FILE) loads it.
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

	signer, err := loadSigner(path)
	require.NoError(t, err)
	require.True(t, signer != nil)

	t.Setenv(keyFileEnv, "")
	signer, err = loadSigner("")
	require.NoError(t, err)
	require.True(t, signer == nil)
	t.Setenv(keyFileEnv, path)
	signer, err = loadSigner("")
	require.NoError(t, err)
	require.True(t, signer != nil)

	for content, want := range map[string]string{
		"zz\n":   "not one line of hex",
		"abcd\n": "key too short: 2 bytes (min: 32)",
	} {
		bad := filepath.Join(dir, "bad.key")
		require.NoError(t, os.WriteFile(bad, []byte(content), 0o600))
		_, err := loadSigner(bad)
		require.True(t, err != nil && strings.Contains(err.Error(), want), "%v", err)
	}
	_, err = loadSigner(filepath.Join(dir, "missing.key"))
	require.Error(t, err)
}

// A file compiled with a key runs with that key and without one; an unsigned file, or one signed with another key,
// is refused when a key is given. -info reports instead of refusing.
func TestSignedCompile(t *testing.T) {
	dir := t.TempDir()
	keyPath, otherPath := filepath.Join(dir, "app.key"), filepath.Join(dir, "other.key")
	require.NoError(t, GenerateKey(keyPath))
	require.NoError(t, GenerateKey(otherPath))
	key, err := loadSigner(keyPath)
	require.NoError(t, err)
	other, err := loadSigner(otherPath)
	require.NoError(t, err)

	src := []byte(`x := import("math").hypot(3, 4)`)
	in := filepath.Join(dir, "app.kvn")
	signed, plain := filepath.Join(dir, "app.kvb"), filepath.Join(dir, "plain.kvb")
	require.NoError(t, os.WriteFile(signed, bytes.Repeat([]byte{'x'}, 4096), 0o600)) // longer than the output: truncated
	require.NoError(t, CompileOnly(src, in, signed, compiler.O0(), key))
	require.NoError(t, CompileOnly(src, in, plain, compiler.O0(), nil))
	signedData, err := os.ReadFile(signed)
	require.NoError(t, err)
	plainData, err := os.ReadFile(plain)
	require.NoError(t, err)

	require.NoError(t, RunCompiled(signedData, key))
	require.NoError(t, RunCompiled(signedData, nil))
	require.NoError(t, RunCompiled(plainData, nil))
	require.True(t, errors.Is(RunCompiled(plainData, key), vm.ErrUntrusted))
	require.True(t, errors.Is(RunCompiled(signedData, other), vm.ErrUntrusted))

	info := func(data []byte, signer vm.Signer) string {
		var out bytes.Buffer
		require.NoError(t, PrintInfo(&out, bytes.NewReader(data), signer))
		return out.String()
	}
	core := "core version:  17.0 (this engine: 17.0)\nhost version:  0.0 (this process: 0.0)\n"
	rest := "imports:       math\nbindings:      (none)\n"
	require.Equal(t, core+"signed:        yes (not checked: no key)\n"+rest, info(signedData, nil))
	require.Equal(t, core+"signed:        yes, signature valid\n"+rest, info(signedData, key))
	require.Equal(t, core+"signed:        yes, signature INVALID\n"+rest, info(signedData, other))
	require.Equal(t, core+"signed:        no\n"+rest, info(plainData, nil))
	require.Equal(t, core+"signed:        no (refused with this key)\n"+rest, info(plainData, key))

	err = PrintInfo(&bytes.Buffer{}, bytes.NewReader(src), nil)
	require.True(t, errors.Is(err, vm.ErrNotBytecode), "%v", err)
}

// -info prints each binding as its declaration: a typed one with its type ('?' kept), an untyped one by its name.
func TestInfoBindings(t *testing.T) {
	c, err := kavun.NewScript([]byte(`out := limit`), "int limit", "string | rune ?region", "any x", "rows").Compile()
	require.NoError(t, err)
	var enc bytes.Buffer
	require.NoError(t, c.Encode(&enc, nil))
	var out bytes.Buffer
	require.NoError(t, PrintInfo(&out, bytes.NewReader(enc.Bytes()), nil))
	require.True(t, strings.HasSuffix(out.String(), "bindings:      int limit, string | rune ?region, x, rows\n"), out.String())
}

// An error with a hint prints it on its own line right after the error's first line, ahead of the trace; -no-hints
// (hints false) leaves the error text as it is.
func TestErrorTextHint(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "q.kvn")
	err := CompileAndRun([]byte("f := func(s) {\n\treturn s.uper()\n}\nf(\"a\")\n"), in, compiler.O0())
	require.Error(t, err)
	plain := "Runtime Error: invalid_method: type string has no method uper\n\tat q.kvn:2:11 in f\n\tat q.kvn:4:2 in q"
	require.Equal(t, plain, err.Error())
	require.Equal(t, plain, ErrorText(err, false))
	require.Equal(t, "Runtime Error: invalid_method: type string has no method uper\n\thint: did you mean upper?\n\tat q.kvn:2:11 in f\n\tat q.kvn:4:2 in q", ErrorText(err, true))

	// no hint: the text as it is
	err = CompileAndRun([]byte("x := \"abc\".zzzzzz()\n"), in, compiler.O0())
	require.Error(t, err)
	require.Equal(t, err.Error(), ErrorText(err, true))

	// a parse error (and a list of them) and a compile error carry their hint the same way
	list := parser.ErrorList{
		{Pos: ast.SourceFilePos{Filename: "q.kvn", Line: 1, Column: 6}, Msg: "expected operand", Hint: "write x := 1"},
		{Msg: "second"},
	}
	require.Equal(t, "Parse Error: expected operand\n\thint: write x := 1\n\tat q.kvn:1:6 (and 1 more errors)", ErrorText(list, true))
	require.Equal(t, list.Error(), ErrorText(list, false))

	_, err = compileSrc([]byte("x := nope_var\n"), in, compiler.O0())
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
		err := CompileAndRun([]byte(src), in, compiler.O0())
		require.Error(t, err)
		return err
	}
	compileErr := func(hint string) error {
		_, err := compileSrc([]byte("x := nope_var\n"), in, compiler.O0())
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%T %v", err, err)
		ce.Hint = hint
		return err
	}
	_, parseErr := compileSrc([]byte("x := \n"), in, compiler.O0())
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
			"\t\x1b[2mat\x1b[0m \x1b[36mq.kvn:1:6\x1b[0m\x1b[2m (and 1 more errors)\x1b[0m",
		ColorErrorText(cases[5].err, true))
	require.Equal(t, "\x1b[1;31mParse Error:\x1b[0m \x1b[31mm\x1b[0m", ColorErrorText(cases[7].err, true))

	_, err := compileSrc([]byte("x := nope_var\n"), filepath.Join(t.TempDir(), "q.kvn"), compiler.O0())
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
	err := CompileAndRun([]byte("raise(\"a\\u001b[31mb\\u0007c\")\n"), in, compiler.O0())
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

// -color decides colour from the mode; auto colours only a terminal, with NO_COLOR unset or empty, TERM not dumb,
// and not on Windows.
func TestUseColor(t *testing.T) {
	cases := []struct {
		mode    string
		isTTY   bool
		noColor string
		term    string
		goos    string
		want    bool
	}{
		{"auto", true, "", "xterm", "darwin", true},
		{"auto", false, "", "xterm", "darwin", false},
		{"auto", true, "1", "xterm", "darwin", false},
		{"auto", true, "", "dumb", "linux", false},
		{"auto", true, "", "xterm", "windows", false},
		{"always", false, "1", "dumb", "windows", true},
		{"never", true, "", "xterm", "darwin", false},
	}
	for _, c := range cases {
		env := map[string]string{"NO_COLOR": c.noColor, "TERM": c.term}
		got, err := useColor(c.mode, c.isTTY, func(k string) string { return env[k] }, c.goos)
		require.NoError(t, err, "%+v", c)
		require.Equal(t, c.want, got, "%+v", c)
	}

	env := map[string]string{"TERM": "xterm"}
	_, err := useColor("sometimes", true, func(k string) string { return env[k] }, "darwin")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "-color"), "%v", err)
	require.True(t, strings.Contains(err.Error(), "auto, always, never"), "%v", err)
}

// The CLI mounts the script's own directory at the root, so its imports resolve beside it from any working
// directory, and each -mount prefix=dir; every directory is an os.Root, so no import leaves it.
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

	saved := mounts
	defer func() { mounts = saved }()
	mounts = nil
	_, err = compileSrc(src, in, compiler.O0())
	require.True(t, err != nil && strings.Contains(err.Error(), "module 'vendor/fin/vat' not found"), "%v", err)

	require.NoError(t, mounts.Set("vendor/fin="+filepath.Join(base, "shared", "fin")))
	require.Equal(t, "vendor/fin="+filepath.Join(base, "shared", "fin"), mounts.String())
	_, err = compileSrc(src, in, compiler.O0())
	require.NoError(t, err)
	require.NoError(t, CompileAndRun(src, in, compiler.O0()))

	// the flag's value
	var m mountFlags
	for _, bad := range []string{"vendor", "vendor=", "../x=dir", "/x=dir", "a//b=dir"} {
		require.True(t, m.Set(bad) != nil, bad)
	}
	err = m.Set("=" + base) // the root is the script's directory
	require.True(t, err != nil && err.Error() == "the root is the script's directory: mount "+base+" under a prefix (-mount <prefix>="+base+")", "%v", err)
	require.Equal(t, 0, len(m))
	mounts = mountFlags{{prefix: "x", dir: filepath.Join(base, "missing")}}
	_, err = compileSrc(src, in, compiler.O0())
	require.True(t, err != nil && strings.HasPrefix(err.Error(), `mount "x": `), "%v", err)

	// a symbolic link out of the script's directory is refused
	if err := os.Symlink("../secret.kvn", filepath.Join(base, "app", "out.kvn")); err != nil {
		t.Skip("no symbolic links on this platform:", err)
	}
	mounts = nil
	_, err = compileSrc([]byte(`x := import("out").v`), in, compiler.O0())
	require.True(t, err != nil && strings.Contains(err.Error(), "module 'out' cannot be read"), "%v", err)
}
