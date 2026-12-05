package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	core := "core version:  4.1 (this engine: 4.1)\nhost version:  0.0 (this process: 0.0)\n"
	rest := "imports:       math\nbindings:      (none)\n"
	require.Equal(t, core+"signed:        yes (not checked: no key)\n"+rest, info(signedData, nil))
	require.Equal(t, core+"signed:        yes, signature valid\n"+rest, info(signedData, key))
	require.Equal(t, core+"signed:        yes, signature INVALID\n"+rest, info(signedData, other))
	require.Equal(t, core+"signed:        no\n"+rest, info(plainData, nil))
	require.Equal(t, core+"signed:        no (refused with this key)\n"+rest, info(plainData, key))

	err = PrintInfo(&bytes.Buffer{}, bytes.NewReader(src), nil)
	require.True(t, errors.Is(err, vm.ErrNotBytecode), "%v", err)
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
