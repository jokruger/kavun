package stdlib_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/mock"
	"github.com/jokruger/kavun/internal/require"
	_ "github.com/jokruger/kavun/stdlib"
	"github.com/jokruger/kavun/stdlib/fin"
	"github.com/jokruger/kavun/vm"
)

type ARR = []any
type MAP = map[string]any
type IARR []any
type IMAP map[string]any

type callres struct {
	t *testing.T
	o any
	e error
}

var (
	base64Bytes1 = []byte{0x06, 0xAC, 0x76, 0x1B, 0x1D, 0x6A, 0xFA, 0x9D, 0xB1, 0xA0}
	hexBytes1    = []byte{0x06, 0xAC, 0x76, 0x1B, 0x1D, 0x6A, 0xFA, 0x9D, 0xB1, 0xA0}
)

const (
	base64Std    = "Bqx2Gx1q+p2xoA=="
	base64URL    = "Bqx2Gx1q-p2xoA=="
	base64RawStd = "Bqx2Gx1q+p2xoA"
	base64RawURL = "Bqx2Gx1q-p2xoA"
	hex1         = "06ac761b1d6afa9db1a0"
)

func (c callres) call(funcName string, args ...any) callres {
	if c.e != nil {
		return c
	}

	var oargs []core.Value
	for _, v := range args {
		oargs = append(oargs, object(v))
	}

	v := mock.Vm

	if o, ok := c.o.(core.Value); ok {
		if id := member.Lookup(funcName); id != member.Unknown && core.HasMember(o.Type, funcName) {
			res, err := o.CallMember(v, id, funcName, oargs) // a typed value's member (rand.generator, …)
			return callres{t: c.t, o: res, e: err}
		}
		if core.ModuleByType(o.Type) != nil {
			m, found, err := o.AccessProperty(v, member.Lookup(funcName), funcName)
			if !found || err != nil {
				return callres{t: c.t, e: fmt.Errorf("function not found: %s", funcName)}
			}
			if m.Type != value.BuiltinFunction && m.Type != value.BuiltinClosure {
				return callres{t: c.t, e: fmt.Errorf("non-callable: %s", funcName)}
			}
			res, err := m.Call(v, oargs)
			return callres{t: c.t, o: res, e: err}
		}

		if o.Type == value.BuiltinFunction || o.Type == value.BuiltinClosure {
			res, err := o.Call(v, oargs)
			return callres{t: c.t, o: res, e: err}
		}

		if o.Type == value.Record {
			r := (*core.Record)(o.Ptr)

			m, ok := r.Elements[funcName]
			if !ok {
				return callres{t: c.t, e: fmt.Errorf("function not found: %s", funcName)}
			}

			if m.Type != value.BuiltinFunction && m.Type != value.BuiltinClosure {
				return callres{t: c.t, e: fmt.Errorf("non-callable: %s", funcName)}
			}

			res, err := m.Call(v, oargs)
			return callres{t: c.t, o: res, e: err}
		}
	}

	panic(fmt.Errorf("unexpected object: %+v (%T)", c.o, c.o))
}

func (c callres) expect(expected any, msgAndArgs ...any) {
	require.NoError(c.t, c.e, msgAndArgs...)
	require.Equal(c.t, object(expected), c.o, msgAndArgs...)
}

func (c callres) expectError() {
	require.Error(c.t, c.e)
}

func module(t *testing.T, moduleName string) callres {
	def, ok := core.LookupModule(moduleName)
	if !ok {
		return callres{t: t, e: fmt.Errorf("module_not_found: %s", moduleName)}
	}

	return callres{t: t, o: def.Value()}
}

func object(v any) core.Value {
	switch v := v.(type) {
	case core.Value:
		return v

	case string:
		return core.NewStringValue(v)

	case int64:
		return core.IntValue(v)

	case int: // for convenience
		return core.IntValue(int64(v))

	case bool:
		return core.BoolValue(v)

	case rune:
		return core.RuneValue(v)

	case byte: // for convenience
		return core.RuneValue(rune(v))

	case float64:
		return core.FloatValue(v)

	case []byte:
		return core.NewBytesValue(v, false)

	case MAP:
		objs := make(map[string]core.Value)
		for k, v := range v {
			objs[k] = object(v)
		}
		return core.NewRecordValue(objs, false)

	case ARR:
		var objs []core.Value
		for _, e := range v {
			t := object(e)
			objs = append(objs, t)
		}
		return core.NewArrayValue(objs, false)

	case IMAP:
		objs := make(map[string]core.Value)
		for k, v := range v {
			objs[k] = object(v)
		}
		return core.NewRecordValue(objs, true)

	case IARR:
		var objs []core.Value
		for _, e := range v {
			t := object(e)
			objs = append(objs, t)
		}
		return core.NewArrayValue(objs, true)

	case time.Time:
		return core.NewTimeValue(v)

	case []int:
		var objs []core.Value
		for _, e := range v {
			objs = append(objs, core.IntValue(int64(e)))
		}
		return core.NewArrayValue(objs, false)
	}

	panic(fmt.Errorf("unknown type: %T", v))
}

// The module tests run scripts the way the CLI does, every builtin module granted at both gates; the grant itself
// is tested in the root package (script_test.go).
func compileGranted(src string, bindings ...string) (*kavun.Compiled, error) {
	s := kavun.NewScript([]byte(src), bindings...)
	s.AllowAllModules()
	return s.Compile()
}

// requireCountRefused pins that the compiler refuses the argument count of src's call (a module function called by
// name, a member of a known type), and that the call through a variable, fn(args), is refused by the run.
func requireCountRefused(t *testing.T, fn, args string) {
	t.Helper()
	_, err := compileGranted(fn + "(" + args + ")")
	var ce *compiler.CompilerError
	require.True(t, errors.As(err, &ce), "%s(%s): expected a compile error, got %T: %v", fn, args, err, err)
	require.Equal(t, errs.KindWrongNumArguments, ce.Kind)
	c, err := compileGranted("f := " + fn + "; f(" + args + ")")
	require.NoError(t, err)
	var re *kavun.RuntimeError
	err = c.Run(newGrantedVM())
	require.True(t, errors.As(err, &re), "%s(%s): expected a RuntimeError, got %T: %v", fn, args, err, err)
	require.Equal(t, errs.KindWrongNumArguments, re.Kind)
}

func newGrantedVM() *vm.VM {
	machine := defaultVM()
	machine.AllowAllModules()
	return machine
}

func expect(t *testing.T, input string, expected any) {
	machine := newGrantedVM()
	e, err := kavun.ValueOf(expected)
	require.NoError(t, err)
	c, err := compileGranted(input, "out")
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	require.NotNil(t, c)
	v, err := c.Get("out")
	require.NoError(t, err)
	require.NotNil(t, v)
	require.Equal(t, e, v)
}

func TestModulesRun(t *testing.T) {
	// fs.file. Nothing is checked after a call: a failure raises, and the statement-like members
	// (write, close, remove) answer undefined.
	expect(t, `
fs := import("fs")

write_file := func(filename, data) {
	file := fs.create(filename)
	defer file.close()
	file.write(bytes(data))
}

read_file := func(filename) any res {
	file := fs.open(filename)
	defer file.close()
	data := bytes(b'\x00', 100)
	cnt := file.read(data)
	res = data[:cnt]
}

write_file("./temp", "foobar")
out = string(read_file("./temp"))
fs.remove("./temp")
`, "foobar")

	// exec.command
	expect(t, `
exec := import("exec")
out = exec.exec("echo", "foo", "bar").output()
`, []byte("foo bar\n"))
}

// A module's text parameter (core.TextArg) converts per type only: text (string, runes, bytes), a rune and a byte
// read as their text; a number, a bool and every other type raise invalid_argument_type, whatever the value. The
// hint string(x) is given where a number's text is a reading of the argument (a path, a name, a command argument,
// an environment entry, a pattern), never for encoded text or an indent.
func TestModuleTextParameters(t *testing.T) {
	expect(t, `h := import("hex"); out = [h.decode(u"6f6b"), h.decode(bytes("6f6b"))]`, []any{[]byte("ok"), []byte("ok")})
	expect(t, `b := import("base64"); out = [b.decode(bytes("aGk=")), b.raw_decode(u"aGk"), b.url_decode("aGk="), b.raw_url_decode(b"aGk")]`,
		[]any{[]byte("hi"), []byte("hi"), []byte("hi"), []byte("hi")})
	expect(t, `j := import("json"); out = [j.encode([1], u" "), j.encode([1], ' '), j.encode([1], b"\t")]`,
		[]any{[]byte("[\n 1\n]"), []byte("[\n 1\n]"), []byte("[\n\t1\n]")})
	expect(t, `r := import("regex"); out = [r.escape(u"a.b"), r.escape(b"a+"), r.escape('.'), r.escape(byte(43))]`,
		[]any{`a\.b`, `a\+`, `\.`, `\+`})
	expect(t, `exec := import("exec"); out = exec.exec(u"echo", 'a', byte(98), b"c").output()`, []byte("a b c\n"))
	expect(t, `os := import("os"); os.set_env(u"KAVUN_TEXT_ARG_TEST", 'x'); out = os.get_env(b"KAVUN_TEXT_ARG_TEST"); os.unset_env("KAVUN_TEXT_ARG_TEST")`, "x")
	expect(t, `p := import("path"); out = [p.base(u"/x/y.txt"), p.ext(b"a.kvn"), p.join(u"a", 'b', byte(99)), p.match(u"*.kvn", b"m.kvn"), p.is_abs('x')]`,
		[]any{"y.txt", ".kvn", strings.Join([]string{"a", "b", "c"}, string(os.PathSeparator)), true, false})
	// the hint followed: string(x) writes the number's canonical text
	expect(t, `p := import("path"); out = [p.base(string(2024)), p.join("a", string(1)), p.rel("/a", "/a/" + string(1.5))]`,
		[]any{"2024", strings.Join([]string{"a", "1"}, string(os.PathSeparator)), "1.5"})

	cases := []struct{ name, src, msg, hint string }{
		{"hex.decode int", `h := import("hex"); h.decode(12)`, "(hex.decode) argument s expects type string, got int", ""},
		{"hex.decode bool", `h := import("hex"); h.decode(true)`, "(hex.decode) argument s expects type string", ""},
		{"base64.decode int", `b := import("base64"); b.decode(1234)`, "(base64.decode) argument s expects type string", ""},
		{"base64.raw_decode float", `b := import("base64"); b.raw_decode(1.5)`, "(base64.raw_decode) argument s expects type string", ""},
		{"base64.url_decode decimal", `b := import("base64"); b.url_decode(1d)`, "(base64.url_decode) argument s expects type string", ""},
		{"base64.raw_url_decode bool", `b := import("base64"); b.raw_url_decode(false)`, "(base64.raw_url_decode) argument s expects type string", ""},
		{"json.encode indent float", `j := import("json"); j.encode([1], 2.5)`, "(json.encode) argument indent expects type int | string, got float", ""},
		{"json.encode indent decimal", `j := import("json"); j.encode([1], 2.5d)`, "(json.encode) argument indent expects type int | string, got decimal", ""},
		{"regex.escape int", `r := import("regex"); r.escape(12)`, "(regex.escape) argument s expects type string", "convert explicitly: string(x)"},
		{"regex.escape date", `r := import("regex"); r.escape(d"2026-01-01")`, "(regex.escape) argument s expects type string", ""},
		{"exec.exec name", `e := import("exec"); e.exec(1)`, "(exec.exec) argument name expects type string", "convert explicitly: string(x)"},
		{"exec.exec arg", `e := import("exec"); e.exec("echo", "a", 2)`, "(exec.exec) argument args expects type string", "convert explicitly: string(x)"},
		{"exec.exec_look_path", `e := import("exec"); e.exec_look_path(true)`, "(exec.exec_look_path) argument file expects type string", "convert explicitly: string(x)"},
		{"exec.start_process dir", `e := import("exec"); e.start_process("x", [], 1, [])`, "(exec.start_process) argument dir expects type string", "convert explicitly: string(x)"},
		{"exec.command.set_dir", `e := import("exec"); e.exec("echo").set_dir(1)`, "(exec.command.set_dir) argument dir expects type string", "convert explicitly: string(x)"},
		{"exec.command.set_path", `e := import("exec"); e.exec("echo").set_path(1.5)`, "(exec.command.set_path) argument p expects type string", "convert explicitly: string(x)"},
		{"os.get_env", `os := import("os"); os.get_env(1)`, "(os.get_env) argument key expects type string", "convert explicitly: string(x)"},
		{"os.set_env value", `os := import("os"); os.set_env("KAVUN_TEXT_ARG_TEST", 5)`, "(os.set_env) argument value expects type string", "convert explicitly: string(x)"},
		{"fs.read_file", `fs := import("fs"); fs.read_file(2024)`, "(fs.read_file) argument path expects type string", "convert explicitly: string(x)"},
		{"fs.rename second", `fs := import("fs"); fs.rename("a", [1])`, "(fs.rename) argument new_path expects type string", ""},
		{"path.base int", `p := import("path"); p.base(2024)`, "(path.base) argument p expects type string, got int", "convert explicitly: string(x)"},
		{"path.join bool", `p := import("path"); p.join("a", true)`, "(path.join) argument parts expects type string", "convert explicitly: string(x)"},
		{"path.rel float", `p := import("path"); p.rel("/a", 1.5)`, "(path.rel) argument target expects type string", "convert explicitly: string(x)"},
		{"path.match decimal", `p := import("path"); p.match(1d, "x")`, "(path.match) argument pattern expects type string", "convert explicitly: string(x)"},
		{"path.dir array", `p := import("path"); p.dir(["a"])`, "(path.dir) argument p expects type string", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := compileGranted(tc.src)
			require.NoError(t, err)
			err = c.Run(newGrantedVM())
			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re), "expected a RuntimeError, got %T: %v", err, err)
			require.Equal(t, errs.KindInvalidArgumentType, re.Kind)
			require.True(t, strings.HasPrefix(re.Message, tc.msg), "message %q should start with %q", re.Message, tc.msg)
			require.Equal(t, tc.hint, re.Hint())
		})
	}

	// an array of text (argv, an environment) is the declared array: an element that is no text is a restriction
	// within it, invalid_value naming the element, its hint kept
	elements := []struct{ name, src, msg string }{
		{"exec.start_process argv", `e := import("exec"); e.start_process("x", ["x", 1], "", [])`, "(exec.start_process) argument argv[1] expects type string, got int"},
		{"exec.command.set_env", `e := import("exec"); e.exec("echo").set_env(["A=1", 2])`, "(exec.command.set_env) argument env[1] expects type string, got int"},
	}
	for _, tc := range elements {
		t.Run(tc.name, func(t *testing.T) {
			c, err := compileGranted(tc.src)
			require.NoError(t, err)
			err = c.Run(newGrantedVM())
			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re), "expected a RuntimeError, got %T: %v", err, err)
			require.Equal(t, errs.KindInvalidValue, re.Kind)
			require.Equal(t, tc.msg, re.Message)
			require.Equal(t, "convert explicitly: string(x)", re.Hint())
		})
	}
}

// A module's bytes parameter (core.OctetsArg) reads bytes, and text — a string, runes, a rune or a byte — as the
// octets of its text, as a declared bytes slot stores them. An array is no bytes: it raises invalid_argument_type,
// worded as the typed parameter's, with the hint bytes(xs) where every element is an octet — and following the hint
// answers what the bytes argument does; an array with an element that is no octet gets no hint (bytes(xs) would
// raise).
func TestModuleOctetsParameters(t *testing.T) {
	expect(t, `h := import("hex"); out = [h.encode(b"ok"), h.encode("ok"), h.encode(u"ok"), h.encode('A'), h.encode(byte(255)), h.encode('é')]`,
		[]any{"6f6b", "6f6b", "6f6b", "41", "ff", "c3a9"})
	expect(t, `b := import("base64"); out = [b.encode("hi"), b.raw_encode("hi"), b.url_encode("hi"), b.raw_url_encode("hi")]`,
		[]any{"aGk=", "aGk", "aGk=", "aGk"})
	expect(t, `j := import("json"); out = [j.decode("[1]"), j.decode(u"[1]"), j.decode(b"[1]")]`,
		[]any{[]any{1}, []any{1}, []any{1}})

	cases := []struct{ name, src, msg, hint, follow string }{
		{"hex.encode an array", `h := import("hex"); h.encode([111, 107])`, "(hex.encode) argument data expects type bytes, got array",
			"convert explicitly: bytes(xs)", `h := import("hex"); out = h.encode(bytes([111, 107]))`},
		{"hex.encode an array of octets of every type", `h := import("hex"); h.encode([1, true, byte(255), 'A'])`, "(hex.encode) argument data expects type bytes, got array",
			"convert explicitly: bytes(xs)", `h := import("hex"); out = h.encode(bytes([1, true, byte(255), 'A']))`},
		{"hex.encode an array with a text element", `h := import("hex"); h.encode(["1"])`, "(hex.encode) argument data expects type bytes, got array", "", ""},
		{"hex.encode an array with an int out of range", `h := import("hex"); h.encode([1, 256])`, "(hex.encode) argument data expects type bytes, got array", "", ""},
		{"hex.encode a number", `h := import("hex"); h.encode(12)`, "(hex.encode) argument data expects type bytes, got int", "", ""},
		{"base64.encode an array", `b := import("base64"); b.encode([104, 105])`, "(base64.encode) argument data expects type bytes, got array",
			"convert explicitly: bytes(xs)", `b := import("base64"); out = b.encode(bytes([104, 105]))`},
		{"base64.raw_url_encode an array", `b := import("base64"); b.raw_url_encode([104, 105])`, "(base64.raw_url_encode) argument data expects type bytes, got array",
			"convert explicitly: bytes(xs)", `b := import("base64"); out = b.raw_url_encode(bytes([104, 105]))`},
		{"json.decode an array", `j := import("json"); j.decode([91, 49, 93])`, "(json.decode) argument data expects type bytes, got array",
			"convert explicitly: bytes(xs)", `j := import("json"); out = j.decode(bytes([91, 49, 93]))`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := compileGranted(tc.src)
			require.NoError(t, err)
			err = c.Run(newGrantedVM())
			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re), "expected a RuntimeError, got %T: %v", err, err)
			require.Equal(t, errs.KindInvalidArgumentType, re.Kind)
			require.Equal(t, tc.msg, re.Message)
			require.Equal(t, tc.hint, re.Hint())
			if tc.follow == "" {
				return
			}
			c, err = compileGranted(tc.follow, "out") // the hint, followed: the call answers
			require.NoError(t, err)
			require.NoError(t, c.Run(newGrantedVM()))
		})
	}
}

// Every module translates its library's Go errors into a raise of that module's kind, exactly once, at the
// module boundary. Nothing answers an error value any more.
func TestModuleFailuresRaise(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind string
		msg  string
	}{
		{"fs.remove", `fs := import("fs"); fs.remove("/nonexistent/definitely/not/here")`, "io", "(fs.remove)"},
		{"fs.read_file", `fs := import("fs"); fs.read_file("/nonexistent/definitely/not/here")`, "io", "(fs.read_file)"},
		{"os.chdir", `os := import("os"); os.chdir("/nonexistent/definitely/not/here")`, "io", "(os.chdir)"},
		{"base64.decode", `b := import("base64"); b.decode("!!!!")`, "conversion", "(base64.decode)"},
		{"hex.decode", `h := import("hex"); h.decode("zz")`, "conversion", "(hex.decode)"},
		{"fin.payment", `f := import("fin"); f.payment(0.05d, 0, 1000, 0, f.timing.arrears, 2, rounding.half_even)`, "invalid_value", "(fin.payment)"},
		{"fin.irr", `f := import("fin"); f.irr([-100, -50], 10, rounding.half_even)`, "not_found", "(fin.irr)"},
		{"calendar.per_year", `c := import("calendar"); c.per_year("monthly")`, "invalid_argument_type", "(calendar.per_year)"},
		{"calendar.month_of", `c := import("calendar"); c.month_of(0)`, "invalid_value", "(calendar.month_of)"},
		{"calendar.weekday_of", `c := import("calendar"); c.weekday_of(8)`, "invalid_value", "(calendar.weekday_of)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			machine := newGrantedVM()
			c, err := compileGranted(tc.src)
			require.NoError(t, err)
			err = c.Run(machine)
			require.Error(t, err)

			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re), "expected a RuntimeError, got %T: %v", err, err)
			require.Equal(t, tc.kind, re.Kind)
			require.Equal(t, errs.CategoryRuntime.String(), re.Category.String())
			require.False(t, re.Fatal)
			require.True(t, strings.HasPrefix(re.Message, tc.msg), "message %q should start with %q", re.Message, tc.msg)
		})
	}
}

// json failures raise like every other module's, and a nested encoding failure names its path ONCE rather than
// re-prefixing at each level.
func TestJSONFailuresRaise(t *testing.T) {
	cases := []struct{ name, src, kind, msg string }{
		{"decode/truncated", `j := import("json"); j.decode("{")`, "json_decoding", "(json.decode) unexpected EOF at line 1, column 2"},
		{"decode/empty", `j := import("json"); j.decode("  ")`, "json_decoding", "(json.decode) the input holds no JSON value"},
		{"decode/lone surrogate", `j := import("json"); j.decode("[\"\\ud800\"]")`, "json_decoding", "(json.decode) invalid surrogate pair `\\ud800\"]` in string at line 1, column 3, within /0"},
		{"encode/indent", `j := import("json"); j.encode([1], 256)`, "invalid_value", "(json.encode) indent 256 is past 255"},
		{"encode/unsupported", `j := import("json"); j.encode(func(){})`, "json_encoding", "value type <compiled-function:anonymous@(main):1:31/0> does not support JSON encoding"},
		{"encode/nested-path", `j := import("json"); j.encode({items: [{price: func(){}}]})`, "json_encoding", ".items[0].price: value type <compiled-function:price/0> does not support JSON encoding"},
		{"encode/array-path", `j := import("json"); j.encode([1, [2, func(){}]])`, "json_encoding", "[1][1]: value type <compiled-function:anonymous@(main):1:39/0> does not support JSON encoding"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			machine := newGrantedVM()
			c, err := compileGranted(tc.src)
			require.NoError(t, err)
			err = c.Run(machine)
			require.Error(t, err)

			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re), "expected a RuntimeError, got %T: %v", err, err)
			require.Equal(t, tc.kind, re.Kind)
			require.False(t, re.Fatal)
			require.Equal(t, tc.msg, re.Message)
		})
	}
}

// A statement-like module function answers undefined on success — "no result", not a `true` to branch on.
func TestModuleStatementLikeAnswerUndefined(t *testing.T) {
	expect(t, `
fs := import("fs")
d := fs.temp_dir() + "/kavun_stdlib_test_dir"
fs.remove_all(d)
out = [
	fs.mkdir(d, 0o755) is undefined,
	fs.chmod(d, 0o700) is undefined,
	fs.remove_all(d) is undefined,
]
`, []any{true, true, true})
}

func TestBase64(t *testing.T) {
	module(t, `base64`).call("encode", base64Bytes1).expect(base64Std)
	module(t, `base64`).call("decode", base64Std).expect(base64Bytes1)
	module(t, `base64`).call("url_encode", base64Bytes1).expect(base64URL)
	module(t, `base64`).call("url_decode", base64URL).expect(base64Bytes1)
	module(t, `base64`).call("raw_encode", base64Bytes1).expect(base64RawStd)
	module(t, `base64`).call("raw_decode", base64RawStd).expect(base64Bytes1)
	module(t, `base64`).call("raw_url_encode", base64Bytes1).expect(base64RawURL)
	module(t, `base64`).call("raw_url_decode", base64RawURL).expect(base64Bytes1)
}

func TestHex(t *testing.T) {
	module(t, `hex`).call("encode", hexBytes1).expect(hex1)
	module(t, `hex`).call("decode", hex1).expect(hexBytes1)
}

func TestJSON(t *testing.T) {
	module(t, "json").call("encode", 5).expect([]byte("5"))
	module(t, "json").call("encode", "foobar").expect([]byte(`"foobar"`))
	module(t, "json").call("encode", MAP{"foo": 5}).expect([]byte("{\"foo\":5}"))
	module(t, "json").call("encode", IMAP{"foo": 5}).expect([]byte("{\"foo\":5}"))
	module(t, "json").call("encode", ARR{1, 2, 3}).expect([]byte("[1,2,3]"))
	module(t, "json").call("encode", IARR{1, 2, 3}).expect([]byte("[1,2,3]"))
	module(t, "json").call("encode", MAP{"foo": "bar"}).expect([]byte("{\"foo\":\"bar\"}"))
	module(t, "json").call("encode", MAP{"foo": 1.8}).expect([]byte("{\"foo\":1.8}"))
	module(t, "json").call("encode", MAP{"foo": true}).expect([]byte("{\"foo\":true}"))
	module(t, "json").call("encode", MAP{"foo": '8'}).expect([]byte("{\"foo\":56}"))
	module(t, "json").call("encode", MAP{"foo": []byte("foo")}).expect([]byte("{\"foo\":\"Zm9v\"}")) // json encoding returns []byte as base64 encoded string
	module(t, "json").call("encode", MAP{"foo": ARR{"bar", 1, 1.8, '8', true}}).expect([]byte("{\"foo\":[\"bar\",1,1.8,56,true]}"))
	module(t, "json").call("encode", MAP{"foo": IARR{"bar", 1, 1.8, '8', true}}).expect([]byte("{\"foo\":[\"bar\",1,1.8,56,true]}"))
	module(t, "json").call("encode", MAP{"foo": ARR{ARR{"bar", 1}, ARR{"bar", 1}}}).expect([]byte("{\"foo\":[[\"bar\",1],[\"bar\",1]]}"))
	module(t, "json").call("encode", MAP{"foo": MAP{"string": "bar"}}).expect([]byte("{\"foo\":{\"string\":\"bar\"}}"))
	module(t, "json").call("encode", MAP{"foo": IMAP{"string": "bar"}}).expect([]byte("{\"foo\":{\"string\":\"bar\"}}"))
	module(t, "json").call("encode", MAP{"foo": MAP{"map1": MAP{"string": "bar"}}}).expect([]byte("{\"foo\":{\"map1\":{\"string\":\"bar\"}}}"))
	module(t, "json").call("encode", ARR{ARR{"bar", 1}, ARR{"bar", 1}}).expect([]byte("[[\"bar\",1],[\"bar\",1]]"))

	module(t, "json").call("decode", `5`).expect(5)
	module(t, "json").call("decode", `"foo"`).expect("foo")
	module(t, "json").call("decode", `[1,2,3,"bar"]`).expect(ARR{1, 2, 3, "bar"})
	module(t, "json").call("decode", `{"foo":5}`).expect(MAP{"foo": 5})
	module(t, "json").call("decode", `{"foo":2.5}`).expect(MAP{"foo": 2.5})
	module(t, "json").call("decode", `{"foo":true}`).expect(MAP{"foo": true})
	module(t, "json").call("decode", `{"foo":"bar"}`).expect(MAP{"foo": "bar"})
	module(t, "json").call("decode", `{"foo":[1,2,3,"bar"]}`).expect(MAP{"foo": ARR{1, 2, 3, "bar"}})

	module(t, "json").call("encode", MAP{"foo": ARR{"bar", 1, 1.8, '8', true, 2.0, MAP{}, ARR{}}}, 2).expect([]byte(`{
  "foo": [
    "bar",
    1,
    1.8,
    56,
    true,
    2.0,
    {},
    []
  ]
}`))

	// no HTML escaping; U+2028 and U+2029 as they are
	module(t, "json").call("encode", MAP{"M": "<html>foo &\u2028 \u2029</html>"}).
		expect([]byte("{\"M\":\"<html>foo &\u2028 \u2029</html>\"}"))
}

func TestReadFile(t *testing.T) {
	content := []byte("the quick brown fox jumps over the lazy dog")
	tf, err := os.CreateTemp("", "test")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tf.Name()) }()

	_, err = tf.Write(content)
	require.NoError(t, err)
	_ = tf.Close()

	module(t, "fs").call("read_file", tf.Name()).expect(core.NewBytesValue(content, false))
}

func TestReadFileArgs(t *testing.T) {
	module(t, "fs").call("read_file").expectError()
}
func TestFileStatArgs(t *testing.T) {
	module(t, "fs").call("stat").expectError()
}

func TestFileStatFile(t *testing.T) {
	content := []byte("the quick brown fox jumps over the lazy dog")
	tf, err := os.CreateTemp("", "test")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tf.Name()) }()

	_, err = tf.Write(content)
	require.NoError(t, err)
	_ = tf.Close()

	stat, err := os.Stat(tf.Name())
	if err != nil {
		t.Logf("could not get tmp file stat: %s", err)
		return
	}

	rec := core.NewRecordValue(map[string]core.Value{
		"name":      core.NewStringValue(stat.Name()),
		"mtime":     core.NewTimeValue(stat.ModTime()),
		"size":      core.IntValue(stat.Size()),
		"mode":      core.IntValue(int64(stat.Mode())),
		"directory": core.False,
	}, true)
	module(t, "fs").call("stat", tf.Name()).expect(rec)
}

func TestFileStatDir(t *testing.T) {
	td, err := os.MkdirTemp("", "test")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(td) }()

	stat, err := os.Stat(td)
	require.NoError(t, err)

	rec := core.NewRecordValue(map[string]core.Value{
		"name":      core.NewStringValue(stat.Name()),
		"mtime":     core.NewTimeValue(stat.ModTime()),
		"size":      core.IntValue(stat.Size()),
		"mode":      core.IntValue(int64(stat.Mode())),
		"directory": core.True,
	}, true)
	module(t, "fs").call("stat", td).expect(rec)
}

func TestOSExpandEnv(t *testing.T) {
	_ = os.Setenv("KAVUN", "FOO BAR")
	module(t, "os").call("expand_env", "$KAVUN").expect("FOO BAR")

	_ = os.Setenv("KAVUN", "FOO")
	module(t, "os").call("expand_env", "$KAVUN $KAVUN").expect("FOO FOO")

	_ = os.Setenv("KAVUN", "123456789012")
	module(t, "os").call("expand_env", "$KAVUN").expect("123456789012")

	_ = os.Setenv("KAVUN", "123456")
	module(t, "os").call("expand_env", "$KAVUN$KAVUN").expect("123456123456")

	_ = os.Setenv("KAVUN", "123456")
	module(t, "os").call("expand_env", "${KAVUN}${KAVUN}").expect("123456123456")
}

// get_env reads a variable: a miss raises key_not_found unless a default is given — a string (converted) or
// undefined, read before the lookup —, which is answered; a variable set to "" is set. has_env is the plain predicate.
func TestOSEnv(t *testing.T) {
	run := func(src string) (string, error) { // the render of out: internal/require compares no []any
		c, err := compileGranted(src, "out")
		require.NoError(t, err)
		if err = c.Run(newGrantedVM()); err != nil {
			return "", err
		}
		v, err := c.Get("out")
		require.NoError(t, err)
		return v.String(), nil
	}
	requireKind := func(err error, kind string) {
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "got %T: %v", err, err)
		require.Equal(t, kind, re.Kind)
		require.False(t, re.Fatal)
	}
	t.Setenv("KAVUN_ENV_SET", "value")
	t.Setenv("KAVUN_ENV_EMPTY", "")
	t.Setenv("KAVUN_ENV_UNSET", "")
	require.NoError(t, os.Unsetenv("KAVUN_ENV_UNSET")) // t.Setenv restores it after the test

	out, err := run(`os := import("os"); out = [os.get_env("KAVUN_ENV_SET"), os.get_env("KAVUN_ENV_SET", "d"),
		os.get_env("KAVUN_ENV_EMPTY"), os.get_env("KAVUN_ENV_EMPTY", "d"),
		os.get_env("KAVUN_ENV_UNSET", "d"), os.get_env("KAVUN_ENV_UNSET", undefined), os.get_env("KAVUN_ENV_UNSET", 'r'),
		os.get_env("KAVUN_ENV_UNSET", u"u")]`)
	require.NoError(t, err)
	require.Equal(t, `["value", "value", "", "", "d", undefined, "r", "u"]`, out) // a default is a string (or undefined)
	// a default of another type raises before the lookup, whether the variable is set or not
	for _, src := range []string{`import("os").get_env("KAVUN_ENV_UNSET", 7)`, `import("os").get_env("KAVUN_ENV_SET", [1])`} {
		_, err = run(src)
		requireKind(err, "invalid_argument_type")
		require.True(t, strings.Contains(err.Error(), "(os.get_env) argument default expects type string, got "), err.Error())
	}

	_, err = run(`import("os").get_env("KAVUN_ENV_UNSET")`)
	requireKind(err, "key_not_found")
	require.True(t, strings.Contains(err.Error(), `(os.get_env) variable "KAVUN_ENV_UNSET" not found in the environment`), err.Error())
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re))
	require.Equal(t, `pass a default: os.get_env("KAVUN_ENV_UNSET", default)`, re.Hint())

	out, err = run(`os := import("os"); out = [os.has_env("KAVUN_ENV_SET"), os.has_env("KAVUN_ENV_EMPTY"), os.has_env("KAVUN_ENV_UNSET")]`)
	require.NoError(t, err)
	require.Equal(t, `[true, true, false]`, out)

	for _, src := range []string{`import("os").get_env([1])`, `import("os").get_env([1], "d")`, `import("os").has_env([1])`} {
		_, err = run(src)
		requireKind(err, "invalid_argument_type")
	}
	requireCountRefused(t, `import("os").get_env`, ``)
	requireCountRefused(t, `import("os").get_env`, `"A", "b", "c"`)
	requireCountRefused(t, `import("os").has_env`, ``)
	requireCountRefused(t, `import("os").has_env`, `"A", "b"`)
}

func TestClock(t *testing.T) {
	module(t, "clock").call("sleep", 1).expect(core.Undefined)

	r := module(t, "clock").call("since", time.Now().Add(-time.Hour)).o.(core.Value)
	require.True(t, r.Type == value.Int)
	require.True(t, int64(r.Data) > 3600000000000)

	r = module(t, "clock").call("until", time.Now().Add(time.Hour)).o.(core.Value)
	require.True(t, r.Type == value.Int)
	require.True(t, int64(r.Data) < 3600000000000)

	// now() is UTC: the host's own zone is never visible to a script ("Local" is not a zone name)
	r = module(t, "clock").call("now").o.(core.Value)
	rt, _ := r.AsTime()
	nowD := time.Until(rt).Nanoseconds()
	require.True(t, 0 >= nowD && nowD > -100000000) // within 100ms (wall clock: .UTC() drops the monotonic reading)
	require.Equal(t, "UTC", rt.Location().String())

	module(t, "clock").call("since", "not a time").expectError()
	module(t, "clock").call("sleep").expectError()
	// since/until take a time parameter: a time only — unix seconds, a date and time text are converted explicitly
	expect(t, `c := import("clock"); out = [c.until(time(0)) < 0, c.until(time(0.5)) < 0, c.until(time(1d)) < 0, c.since(time(d"2000-01-01")) > 0]`, ARR{true, true, true, true})
	expect(t, `c := import("clock"); out = [c.since("2000-01-01T00:00:00Z".time()) > 0, c.since(time("2000-01-01T00:00:00Z")) > 0, c.since(time(u"2000-01-01T00:00:00Z")) > 0]`, ARR{true, true, true})
	expect(t, `c := import("clock"); out = c.until(t"2200-01-01T00:00:00Z") > 0`, true)
	for _, tc := range []struct{ src, msg string }{
		{`c.until(0)`, "(clock.until) argument t expects type time, got int"},
		{`c.until(0.5)`, "(clock.until) argument t expects type time, got float"},
		{`c.since(d"2000-01-01")`, "(clock.since) argument t expects type time, got date"},
		{`c.since("2000-01-01T00:00:00Z")`, "(clock.since) argument t expects type time, got string"},
	} {
		requireRaise(t, `c := import("clock"); out = `+tc.src, "invalid_argument_type", tc.msg)
	}
	expect(t, `c := import("clock"); out = [c.sleep(0), c.sleep(-1)]`, ARR{core.Undefined, core.Undefined})
	module(t, "clock").call("since", []byte("2000-01-01T00:00:00Z")).expectError()
	expect(t, `c := import("clock"); s := c.now(); c.sleep(2.milliseconds()); out = c.since(s) >= 2.milliseconds()`, true)

	// sleep's d is an int parameter (an int, a byte, a bool; a float, a decimal and text raise whatever their value);
	// a distance past an int duration raises at both extremes instead of wrapping or saturating
	expect(t, `c := import("clock"); out = [c.sleep(byte(0)), c.sleep(false), c.sleep(true)]`, ARR{core.Undefined, core.Undefined, core.Undefined})
	for _, tc := range []struct{ src, kind, msg string }{
		{`c.sleep(1.5)`, "invalid_argument_type", "(clock.sleep) argument d expects type int, got float"},
		{`c.sleep(0.0)`, "invalid_argument_type", "(clock.sleep) argument d expects type int, got float"},
		{`c.sleep(0d)`, "invalid_argument_type", "(clock.sleep) argument d expects type int, got decimal"},
		{`c.sleep("0")`, "invalid_argument_type", "(clock.sleep) argument d expects type int, got string"},
		{`c.sleep(b"1")`, "invalid_argument_type", "got bytes"},
		{`c.until(time(m.max_int64))`, "conversion", "cannot convert int to time"},
		{`c.until(time(m.min_int64))`, "conversion", "cannot convert int to time"},
		{`c.until(t"9999-12-31T00:00:00Z")`, "invalid_value", "(clock.until) the duration does not fit an int"},
		{`c.since(time(d"0001-01-01"))`, "invalid_value", "(clock.since) the duration does not fit an int"},
		{`c.since(time("9999-12-31"))`, "invalid_value", "(clock.since) the duration does not fit an int"},
		{`c.since(true)`, "invalid_argument_type", "(clock.since) argument t expects type time, got bool"},
		{`c.since("noon")`, "invalid_argument_type", "got string"},
		{`c.since(float("nan"))`, "invalid_argument_type", "(clock.since) argument t expects type time, got float"},
	} {
		requireRaise(t, `c := import("clock"); m := import("math"); out = `+tc.src, tc.kind, tc.msg)
	}
	expect(t, `c := import("clock"); out = [c.until(time("2200-01-01")) > 0, c.since(time("1800-01-01")) > 0]`, ARR{true, true}) // inside ±292 years
}

// requireRaise runs src with every module granted and requires a RuntimeError of the kind whose message holds msg.
func requireRaise(t *testing.T, src, kind, msg string) {
	t.Helper()
	c, err := compileGranted(src, "out")
	require.NoError(t, err, src)
	err = c.Run(newGrantedVM())
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re), "%s: expected a RuntimeError, got %T: %v", src, err, err)
	require.Equal(t, kind, re.Kind, src)
	require.True(t, strings.Contains(re.Message, msg), "%s: %q lacks %q", src, re.Message, msg)
}

// TestRetiredModuleFunctions pins the module-surface deletions: the text module is gone entirely —
// its five regex functions live on as the regex type's members and everything string-shaped became member
// functions — times (now clock) keeps only what has no member or operator spelling, and min/max selection is
// the free variadic builtins' and the members' job. Every name read through a module is checked when the script
// compiles, so reading a retired name is a compile error naming the module and the member.
func TestRetiredModuleFunctions(t *testing.T) {
	retired := map[string][]string{
		// times became clock (now, since, until, sleep). Earlier: the construction, parsing and calendar functions
		// moved onto the time/date types; then durations became int members (30.seconds(), d.in_hours(),
		// "1h".nanoseconds(), d.duration_string()), the unix constructors int members (n.time_ms(), …), and the
		// month and unit constants integer literals or duration members
		"clock": {"add", "sub", "after", "before", "is_zero", "time_year", "to_utc", "month_string", "time_format",
			"date", "parse", "add_date", "in_location", "from_unix", "format_rfc3339", "format_kitchen",
			"parse_duration", "duration_hours", "duration_minutes", "duration_seconds", "duration_nanoseconds",
			"duration_string", "unix", "from_unix_ms", "from_unix_micro", "from_unix_nano", "is_leap_year",
			"days_in_year", "days_in_month", "nanosecond", "microsecond", "millisecond", "second", "minute", "hour",
			"january", "december"},
		// min/max are the free builtins' and the members' job; the rest became float members by parity with decimal
		// (sqrt, pow, exp, log → ln, log2, log10, floor/ceil/trunc → the round_* twins, copy_sign, mod → quo_rem) or
		// were second spellings of one (abs, is_nan, is_inf, signbit)
		// os kept the process and its environment; files moved to fs, processes to exec (each function and constant
		// under its own name); lookup_env became has_env (a bool) beside get_env's trailing default
		"os": {"open", "open_file", "create", "read_file", "stat", "mkdir", "mkdir_all", "remove", "remove_all",
			"rename", "truncate", "chmod", "chown", "lchown", "link", "symlink", "read_link", "temp_dir", "exec",
			"exec_look_path", "start_process", "find_process", "o_rd", "o_create", "seek_set", "mode_dir", "mode_perm",
			"lookup_env"},
		// find_process became get_process: it checks that the process exists
		"exec": {"find_process"},
		// rand is a pure constructor: draws are a generator's members, entropy is os.rand_generator()
		"rand": {"int", "float", "int_n", "exp_float", "norm_float", "perm", "seed", "read", "rand"},
		"math": {"min", "max", "abs", "is_nan", "is_inf", "signbit", "sqrt", "pow", "exp", "log", "log2", "log10",
			"floor", "ceil", "trunc", "copy_sign", "mod"},
		// the type tests became the syntax x is fin.year_fraction, …
		"fin": {"is_year_fraction", "is_tiered_rates", "is_tiered_charges", "is_dated_rates", "is_dated_charges",
			// moved to the module calendar: calendar.per_year(calendar.frequency.monthly)
			"per_year",
			// the enum fin.day_count's namespace forms list the conventions: values(fin.day_count)
			"conventions"},
	}
	for module, names := range retired {
		for _, name := range names {
			// a module's names are known when the script compiles: a name it does not export is a compile error
			_, err := compileGranted(fmt.Sprintf(`m := import(%q); m.%s`, module, name))
			require.Error(t, err, "%s.%s", module, name)
			require.True(t, strings.Contains(err.Error(), fmt.Sprintf("Compile Error: module '%s' has no member '%s'", module, name)), err.Error())
		}
	}
}

// A removed fin function leaves its slot empty for good and its member id retired: no fin function takes either
// again (fin.RetiredSlots; the slots are frozen as the builtins' are).
// TestBuiltinModuleNames pins core/value's table of the builtin modules' names (what refuses an embedder's enum named
// under a builtin module whatever registers first) against the modules registered: both ways, with their ids.
func TestBuiltinModuleNames(t *testing.T) {
	n := 0
	for _, name := range core.ModuleNames() {
		def, _ := core.LookupModule(name)
		if def.Type >= value.FirstUserDefinedType {
			continue
		}
		n++
		id, ok := value.BuiltinModuleID(name)
		require.True(t, ok && id == def.Type, "%s: %d %v", name, id, ok)
	}
	for _, name := range []string{"base64", "clock", "exec", "fin", "fs", "hex", "io", "json", "math", "os", "path", "rand", "uuid", "regex", "calendar"} {
		require.True(t, value.IsBuiltinModuleName(name), name)
	}
	require.Equal(t, 15, n)
}

func TestRetiredFinSlots(t *testing.T) {
	retired := fin.RetiredSlots()
	require.True(t, len(retired) == 7, "the type tests, per_year and conventions: %d", len(retired))
	for slot, name := range retired {
		require.True(t, core.BuiltinFunctions[uint64(value.ModuleFin)*core.ModuleSlotSize+slot] == nil, "slot %d (%s) is taken again", slot, name)
		if name == "per_year" { // moved: calendar answers the name, so its id stays bound
			def, _ := core.LookupModule("calendar")
			require.True(t, def.HasMember(name) && member.Lookup(name) != member.Unknown, name)
			continue
		}
		require.True(t, member.Lookup(name) == member.Unknown, name)
	}
}

// The module constants (//kavun:const) answer the Go values they are declared with.
func TestModuleConstants(t *testing.T) {
	expect(t, `m := import("math"); out = [m.pi, m.e, m.max_int64, m.min_int8, m.smallest_nonzero_float64]`,
		ARR{math.Pi, math.E, int64(math.MaxInt64), int64(math.MinInt8), math.SmallestNonzeroFloat64})
	expect(t, `fs := import("fs"); out = [fs.o_create, fs.o_rdwr | fs.o_trunc, fs.seek_end, fs.mode_dir, fs.mode_perm]`,
		ARR{int64(os.O_CREATE), int64(os.O_RDWR | os.O_TRUNC), int64(io.SeekEnd), int64(os.ModeDir), int64(os.ModePerm)})
	expect(t, `o := import("os"); out = [o.platform, o.arch, o.dev_null, string(o.path_separator), string(o.path_list_separator)]`,
		ARR{runtime.GOOS, runtime.GOARCH, os.DevNull, string(os.PathSeparator), string(os.PathListSeparator)})
	// the separators are runes, not one-character strings
	expect(t, `o := import("os"); out = [type_name(o.path_separator), type_name(o.path_list_separator), int(o.path_separator), int(o.path_list_separator)]`,
		ARR{"rune", "rune", int64(os.PathSeparator), int64(os.PathListSeparator)})
}

// No math function answers NaN or ±Inf: such a result raises invalid_value naming the function, whatever the cause
// (an argument outside the domain, an overflow, a NaN/±Inf argument), through core.FloatResult — the float members'
// check. ilogb refuses the inputs math.Ilogb answers sentinel ints for. An underflow to zero is a valid result, and the raise is recoverable.
func TestMathResultCheck(t *testing.T) {
	const notANumber, infinite = "the result is not a number", "the result is infinite"
	cases := []struct{ name, call, msg string }{
		{"acos", `acos(2.0)`, notANumber},
		{"acosh", `acosh(0.5)`, notANumber},
		{"asin", `asin(2.0)`, notANumber},
		{"asinh", `asinh(float("inf"))`, infinite},
		{"atan", `atan(float("nan"))`, notANumber},
		{"atanh", `atanh(1.0)`, infinite},
		{"atanh", `atanh(2.0)`, notANumber},
		{"atan2", `atan2(float("nan"), 1.0)`, notANumber},
		{"cos", `cos(float("inf"))`, notANumber},
		{"cosh", `cosh(1000.0)`, infinite},
		{"sin", `sin(float("inf"))`, notANumber},
		{"sinh", `sinh(-1000.0)`, infinite},
		{"tan", `tan(float("inf"))`, notANumber},
		{"tanh", `tanh(float("nan"))`, notANumber},
		{"erf", `erf(float("nan"))`, notANumber},
		{"erfc", `erfc(float("nan"))`, notANumber},
		{"expm1", `expm1(1000.0)`, infinite},
		{"gamma", `gamma(-1.0)`, notANumber},
		{"gamma", `gamma(0.0)`, infinite},
		{"gamma", `gamma(200.0)`, infinite},
		{"log1p", `log1p(-2.0)`, notANumber},
		{"log1p", `log1p(-1.0)`, infinite},
		{"j0", `j0(float("nan"))`, notANumber},
		{"j1", `j1(float("nan"))`, notANumber},
		{"jn", `jn(2, float("nan"))`, notANumber},
		{"y0", `y0(0.0)`, infinite},
		{"y0", `y0(-1.0)`, notANumber},
		{"y1", `y1(0.0)`, infinite},
		{"yn", `yn(2, 0.0)`, infinite},
		{"ldexp", `ldexp(1.0, 2000)`, infinite},
		{"hypot", `hypot(1.5e308, 1.5e308)`, infinite},
		{"remainder", `remainder(1.0, 0.0)`, notANumber},
		{"ilogb", `ilogb(0.0)`, infinite},
		{"ilogb", `ilogb(float("inf"))`, infinite},
		{"ilogb", `ilogb(float("-inf"))`, infinite},
		{"ilogb", `ilogb(float("nan"))`, notANumber},
	}
	for _, tc := range cases {
		t.Run(tc.call, func(t *testing.T) {
			c, err := compileGranted(`m := import("math"); out := m.` + tc.call)
			require.NoError(t, err)
			err = c.Run(newGrantedVM())
			require.Error(t, err)
			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re), "expected a RuntimeError, got %T: %v", err, err)
			require.Equal(t, "invalid_value", re.Kind)
			require.False(t, re.Fatal)
			require.Equal(t, fmt.Sprintf("(math.%s) %s", tc.name, tc.msg), re.Message)
		})
	}

	// the raise is recoverable from the script
	expect(t, `m := import("math")
try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
e := try(func() { return m.acos(2.0) })
out = [e is error, e.kind()]`, ARR{true, "invalid_value"})

	// normal results, an underflow to zero, the sentinel constants
	expect(t, `m := import("math"); out = [m.acos(1.0), m.hypot(3, 4), m.gamma(5.0), m.ilogb(8.0), m.ilogb(0.5)]`,
		ARR{0.0, 5.0, 24.0, int64(3), int64(-1)})
	expect(t, `m := import("math"); out = [m.ldexp(1.0, -2000), m.atan(m.inf) == m.pi / 2]`,
		ARR{0.0, true})
	expect(t, `m := import("math"); out = [m.nan.is_nan(), m.inf == float("inf"), m.neg_inf == float("-inf"), m.inf > m.max_float64, m.neg_inf < -m.max_float64]`,
		ARR{true, true, true, true, true})

	// the arguments are parameters (docs/stdlib.md § The parameter decides the role): a float parameter takes a
	// float, an exact int, a byte or a bool, never a decimal or text; an int parameter an int, a byte or a bool
	expect(t, `m := import("math"); out = [m.hypot(3, 4.0), m.hypot(b'\x03', 4), m.atan(1 << 53) > 0, m.ldexp(1.0, 2), m.ldexp(true, byte(3)), m.jn(false, 0)]`,
		ARR{5.0, 5.0, true, 4.0, 8.0, 1.0})
	for _, tc := range []struct{ src, kind, msg string }{
		{`m.sin(1.5d)`, "invalid_argument_type", "(math.sin) argument x expects type float, got decimal"},
		{`m.sin((1 << 53) + 1)`, "invalid_value", "(math.sin) argument x is not exactly representable as a float, got 9007199254740993"},
		{`m.sin("1.5")`, "invalid_argument_type", "(math.sin) argument x expects type float, got string"},
		{`m.sin("inf")`, "invalid_argument_type", "got string"},
		{`m.sin(time(0))`, "invalid_argument_type", "got time"},
		{`m.ldexp(1.0, 2.0)`, "invalid_argument_type", "(math.ldexp) argument exp expects type int, got float"},
		{`m.ldexp(1.0, "3")`, "invalid_argument_type", "(math.ldexp) argument exp expects type int, got string"},
		{`m.ldexp(1.0, 2d)`, "invalid_argument_type", "(math.ldexp) argument exp expects type int, got decimal"},
		{`-m.inf`, "invalid_value", "float overflow or division by zero"},
		{`m.jn(1.0, 1.0)`, "invalid_argument_type", "expects type int, got float"},
		{`m.atan2(1.0, 1d)`, "invalid_argument_type", "argument x expects type float, got decimal"},
	} {
		requireRaise(t, `m := import("math"); out = `+tc.src, tc.kind, tc.msg)
	}

	// jn/yn bound their order (the cost grows with |n|): the ceiling itself works, past it raises, min_int64 included
	expect(t, `m := import("math"); out = [m.jn(65536, 1.0), m.jn(-65536, 1.0), m.yn(65536, 1e300) > -1, m.jn(0, 0.0)]`,
		ARR{0.0, 0.0, true, 1.0})
	for _, call := range []string{`jn(65537, 1.0)`, `jn(-65537, 1.0)`, `jn(m.min_int64, 1.0)`, `jn(m.max_int64, 1.0)`,
		`yn(65537, 1.0)`, `yn(m.min_int64, 1.0)`, `yn(m.max_int64, 1.0)`} {
		c, err := compileGranted(`m := import("math"); out := m.` + call)
		require.NoError(t, err)
		err = c.Run(newGrantedVM())
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "%s: expected a RuntimeError, got %T: %v", call, err, err)
		require.Equal(t, "invalid_value", re.Kind)
		require.True(t, strings.Contains(re.Message, "order n must be between -65536 and 65536"), re.Message)
	}
}

// failingReader is an input stream that fails.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("broken stream") }

// io prints to the VM's stdout and reads from its stdin, never the process streams.
func TestIO(t *testing.T) {
	run := func(src string, stdin string) (string, *kavun.Compiled, error) {
		c, err := compileGranted(src, "out")
		require.NoError(t, err)
		var stdout strings.Builder
		machine := newGrantedVM()
		machine.SetStdout(&stdout)
		machine.SetStdin(strings.NewReader(stdin))
		err = c.Run(machine)
		return stdout.String(), c, err
	}
	get := func(c *kavun.Compiled) string { // the render: internal/require compares no []any
		v, err := c.Get("out")
		require.NoError(t, err)
		return v.String()
	}
	requireKind := func(err error, kind string) {
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "got %T: %v", err, err)
		require.Equal(t, kind, re.Kind)
	}

	// print is the line form, write the raw one
	stdout, _, err := run(`io := import("io"); io.write("a", 1, [2]); io.print("b", 3.5, undefined); out = io.print()`, "")
	require.NoError(t, err)
	require.Equal(t, "a1[2]b 3.5 undefined\n\n", stdout)

	// read_line: terminators stripped, a last line without one is still a line, end of input raises or defaults
	_, c, err := run(`io := import("io"); out = [io.read_line(), io.read_line(), io.read_line(), io.read_line("eof")]`, "one\ntwo\r\nthree")
	require.NoError(t, err)
	require.Equal(t, `["one", "two", "three", "eof"]`, get(c))
	_, _, err = run(`io := import("io"); out = io.read_line()`, "")
	requireKind(err, "not_found") // a miss: the stream did not fail
	require.True(t, strings.Contains(err.Error(), "(io.read_line) end of input"), err.Error())
	var miss *kavun.RuntimeError
	require.True(t, errors.As(err, &miss))
	require.Equal(t, "pass a default: io.read_line(undefined)", miss.Hint())
	_, c, err = run(`io := import("io"); out = []
for s := io.read_line(undefined); s != undefined; s = io.read_line(undefined) { out.push_in_place(s) }`, "a\n\nb\n") // the hint followed: an empty line does not end the loop
	require.NoError(t, err)
	require.Equal(t, `["a", "", "b"]`, get(c))
	broken, err := compileGranted(`io := import("io"); out = io.read_line("x")`, "out")
	require.NoError(t, err)
	machine := newGrantedVM()
	machine.SetStdin(failingReader{})
	err = broken.Run(machine)
	// a stream that fails is io, and no default excuses it
	requireKind(err, "io")
	_, c, err = run(`io := import("io"); out = [io.read_line(undefined), io.read_line('x')]`, "") // a string, or undefined
	require.NoError(t, err)
	require.Equal(t, `[undefined, "x"]`, get(c))
	_, _, err = run(`io := import("io"); out = io.read_line([1])`, "one\n") // refused before anything is read
	requireKind(err, "invalid_argument_type")
	require.True(t, strings.Contains(err.Error(), "(io.read_line) argument default expects type string, got array"), err.Error())

	// read(n) counts symbols and waits for them; read() is the rest; both share the buffer read_line uses
	_, c, err = run(`io := import("io"); out = [io.read_line(), io.read(2), io.read(0), io.read(), io.read(), io.read(3)]`, "head\nżółw\nmore")
	require.NoError(t, err)
	require.Equal(t, `["head", "żó", "", "łw\nmore", "", ""]`, get(c))
	_, _, err = run(`import("io").read(2.0)`, "ab") // a count is an int parameter: a float raises whatever its value
	requireKind(err, "invalid_argument_type")
	_, c, err = run(`io := import("io"); out = io.read(byte(2))`, "ab") // … and a byte is its value
	require.NoError(t, err)
	require.Equal(t, `"ab"`, get(c))
	_, c, err = run(`io := import("io"); out = [io.read(2).bytes(), io.read(1).bytes(), io.read(1000000000000)]`, "a\xffb")
	require.NoError(t, err) // an undecodable octet is one symbol and comes through as itself; a huge n is only a bound
	require.Equal(t, `[bytes([97, 255]), bytes([98]), ""]`, get(c))

	_, _, err = run(`import("io").read(-1)`, "")
	requireKind(err, "invalid_value")
	requireCountRefused(t, `import("io").read_line`, `1, 2`)
	requireCountRefused(t, `import("io").read`, `1, 2`)
}

// path is path TEXT over the host's separator; pure, so granted by default.
func TestPathModule(t *testing.T) {
	sep := string(os.PathSeparator)
	j := func(parts ...string) string { return strings.Join(parts, sep) }
	expect(t, `p := import("path"); out = [p.join("a", "b", "../c"), p.join(), p.base("/x/y.txt"), p.ext("/x/y.tar.gz"), p.ext("y")]`,
		[]any{j("a", "c"), "", "y.txt", ".gz", ""})
	expect(t, `p := import("path"); out = [p.dir("/x/y.txt"), p.clean("/a/./b/../c//d"), p.split("/x/y.txt"), p.is_abs("/x"), p.is_abs("x")]`,
		[]any{"/x", "/a/c/d", []any{"/x/", "y.txt"}, true, false})
	expect(t, `p := import("path"); out = [p.rel("/a", "/a/b/c"), p.match("*.kvn", "main.kvn"), p.match("*.kvn", "main.go")]`,
		[]any{j("b", "c"), true, false})

	for _, c := range []struct{ src, kind, msg string }{
		{`import("path").rel("/a", "b")`, "invalid_value", "(path.rel)"},
		{`import("path").match("[", "x")`, "invalid_value", "(path.match)"},
		{`import("path").base(1)`, "invalid_argument_type", "path.base"},
		{`import("path").join("a", 1)`, "invalid_argument_type", "argument parts expects type string, got int"},
	} {
		c2, err := kavun.NewScript([]byte(c.src)).Compile() // no grant: path is pure
		require.NoError(t, err)
		err = c2.Run(defaultVM())
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "%s: got %T: %v", c.src, err, err)
		require.Equal(t, c.kind, re.Kind, c.src)
		require.True(t, strings.Contains(re.Message, c.msg), "%s: %s", c.src, re.Message)
	}
}

// fs.file is a typed handle: its own type name and render, identity equality, the members of the old file record.
func TestFsFileType(t *testing.T) {
	dir := t.TempDir()
	name := dir + string(os.PathSeparator) + "f.txt"
	expect(t, strings.ReplaceAll(`
fs := import("fs")
f := fs.create(NAME)
w := f.write_string("hello")
f.seek(0, fs.seek_set)
buf := bytes(b"\x00", 5)
r := f.read(buf)
st := f.stat()
g := fs.open(NAME)
out = [type_name(f), format(f) == "<fs.file:" + NAME + ">", f == f, f == g, w, r, string(buf), st.size, st.directory, f.name() == NAME]
f.close(); g.close()
`, "NAME", fmt.Sprintf("%q", name)), []any{"fs.file", true, true, false, 5, 5, "hello", 5, false, true})
	expect(t, strings.ReplaceAll(`fs := import("fs"); d := fs.open(DIR); out = d.read_dir_names(0); d.close()`, "DIR", fmt.Sprintf("%q", dir)), []any{"f.txt"})

	c, err := compileGranted(fmt.Sprintf(`f := import("fs").open(%q); f.string()`, name))
	require.NoError(t, err)
	require.Error(t, c.Run(newGrantedVM())) // no text content: no string() member

	// read fills its buffer in place: a bytes slot takes text as a new value nobody would see (invalid_value), a
	// frozen bytes cannot be filled (not_mutable), an array would be converted to a copy as well (invalid_value, no
	// bytes(xs) hint), a number or an enum element is no bytes (invalid_argument_type, no hint)
	for _, tc := range []struct{ buf, kind, msg string }{
		{`"hello"`, "invalid_value", "(fs.file.read) argument buffer is filled in place, so it must be bytes, got string"},
		{`b"hello"`, "not_mutable", "(fs.file.read) type immutable-bytes is immutable"},
		{`[0, 0]`, "invalid_value", "(fs.file.read) argument buffer is filled in place, so it must be bytes, got array"},
		{`5`, "invalid_argument_type", "(fs.file.read) argument buffer expects type bytes, got int"},
		{`rounding.up`, "invalid_argument_type", "(fs.file.read) argument buffer expects type bytes, got rounding"}, // no e.string() hint: text fills no buffer
	} {
		c, err := compileGranted(fmt.Sprintf(`f := import("fs").open(%q); defer f.close(); f.read(%s)`, name, tc.buf))
		require.NoError(t, err)
		err = c.Run(newGrantedVM())
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "%s: got %T: %v", tc.buf, err, err)
		require.Equal(t, tc.kind, re.Kind, tc.buf)
		require.Equal(t, tc.msg, re.Message, tc.buf)
		require.Equal(t, "", re.Hint(), tc.buf)
	}

	// a file is created mutable; a frozen handle answers reads only (name, stat), every other member refuses — before
	// reading its arguments — and freeze answers the same handle frozen (the receiver reads and writes on)
	q := func(src string) string { return strings.ReplaceAll(src, "NAME", fmt.Sprintf("%q", name)) }
	expect(t, q(`fs := import("fs"); f := fs.open_file(NAME, fs.o_rdwr, 420); z := freeze(f); y := f.freeze()
out = [is_immutable(f), is_immutable(z), is_immutable(y), z == f, y == f, copy(z) == f, is_immutable(copy(z)), z.name() == NAME, y.name() == NAME, z.stat().size, y.stat().directory, f.write_string("ab")]
f.close()`), []any{false, true, true, true, true, true, true, true, true, 5, false, 2})
	for _, tc := range []struct{ call, msg string }{
		{`read(bytes(b"\x00", 2))`, "(fs.file.read) type fs.file is immutable"},
		{`read(5)`, "(fs.file.read) type fs.file is immutable"},
		{`write(b"x")`, "(fs.file.write) type fs.file is immutable"},
		{`write_string("x")`, "(fs.file.write_string) type fs.file is immutable"},
		{`seek(0, 0)`, "(fs.file.seek) type fs.file is immutable"},
		{`close()`, "(fs.file.close) type fs.file is immutable"},
		{`sync()`, "(fs.file.sync) type fs.file is immutable"},
		{`chmod(420)`, "(fs.file.chmod) type fs.file is immutable"},
		{`chmod("x")`, "(fs.file.chmod) type fs.file is immutable"},
		{`chown(-1, -1)`, "(fs.file.chown) type fs.file is immutable"},
		{`chdir()`, "(fs.file.chdir) type fs.file is immutable"},
	} {
		expectNotMutable(t, q(`f := import("fs").open(NAME); defer f.close(); freeze(f).`+tc.call), tc.msg)
	}
	expectNotMutable(t, strings.ReplaceAll(`d := import("fs").open(DIR); defer d.close(); d.freeze().read_dir_names(0)`, "DIR", fmt.Sprintf("%q", dir)),
		"(fs.file.read_dir_names) type fs.file is immutable")
}

// exec.command and exec.process are typed handles; process.wait() answers a frozen record of facts.
func TestExecTypes(t *testing.T) {
	expect(t, `
exec := import("exec")
c := exec.exec("sh", "-c", "exit 3")
before := type_name(c) + " " + format(c)
c.start()
p := c.process()
st := p.wait()
out = [before, type_name(p), p == c.process(), st.exited, st.success, st.status, st.pid == p.pid(), type_name(st)]
`, []any{"exec.command <exec.command:sh>", "exec.process", true, true, false, "exit status 3", true, "immutable-record"})
	expect(t, `exec := import("exec"); c := exec.exec("sh", "-c", "exit 0"); out = [c.run(), format(exec.exec("echo"))]`,
		[]any{core.Undefined, "<exec.command:echo>"})

	c, err := compileGranted(`import("exec").exec("echo").process()`)
	require.NoError(t, err)
	err = c.Run(newGrantedVM())
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "(exec.command.process) the command has not been started"), err.Error())

	// a command and a process are created mutable; a frozen handle answers reads only (a command's process(), frozen
	// itself; a process's pid), every other member refuses (before reading the arguments); freeze answers the same
	// handle frozen
	expect(t, `exec := import("exec"); c := exec.exec("sh", "-c", "exit 0"); z := freeze(c)
c.start(); p := c.process(); zp := p.freeze()
out = [is_immutable(c), is_immutable(z), z == c, copy(z) == c, is_immutable(copy(z)), is_immutable(p), is_immutable(zp), zp.pid() == p.pid(), z.process() == p, p.wait().success]`,
		[]any{false, true, true, true, true, false, true, true, true, true})
	for _, tc := range []struct{ call, msg string }{
		{`set_path("/bin/echo")`, "(exec.command.set_path) type exec.command is immutable"},
		{`set_dir(5)`, "(exec.command.set_dir) type exec.command is immutable"},
		{`set_env(["K=V"])`, "(exec.command.set_env) type exec.command is immutable"},
		{`run()`, "(exec.command.run) type exec.command is immutable"},
		{`start()`, "(exec.command.start) type exec.command is immutable"},
		{`wait()`, "(exec.command.wait) type exec.command is immutable"},
		{`output()`, "(exec.command.output) type exec.command is immutable"},
		{`combined_output()`, "(exec.command.combined_output) type exec.command is immutable"},
	} {
		expectNotMutable(t, `freeze(import("exec").exec("echo")).`+tc.call, tc.msg)
	}
	for _, tc := range []struct{ call, msg string }{
		{`wait()`, "(exec.process.wait) type exec.process is immutable"},
		{`release()`, "(exec.process.release) type exec.process is immutable"},
		{`kill()`, "(exec.process.kill) type exec.process is immutable"},
		{`signal(0)`, "(exec.process.signal) type exec.process is immutable"},
		{`signal("x")`, "(exec.process.signal) type exec.process is immutable"},
	} {
		expectNotMutable(t, `c := import("exec").exec("sh", "-c", "exit 0"); c.start(); defer c.wait(); freeze(c.process()).`+tc.call, tc.msg)
		// a frozen command answers its process frozen: it cannot be waited for through it
		expectNotMutable(t, `c := import("exec").exec("sh", "-c", "exit 0"); c.start(); defer c.wait(); freeze(c).process().`+tc.call, tc.msg)
	}
	expect(t, `c := import("exec").exec("sh", "-c", "exit 0"); c.start(); pz := freeze(c).process()
out = [is_immutable(pz), is_immutable(c.process()), pz.pid() == c.process().pid(), c.process().wait().success]`, []any{true, false, true, true})
}

// expectNotMutable runs src (granted) and requires the not_mutable refusal msg, with no hint.
func expectNotMutable(t *testing.T, src, msg string) {
	t.Helper()
	c, err := compileGranted(src)
	require.NoError(t, err, src)
	err = c.Run(newGrantedVM())
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re), "%s: got %T: %v", src, err, err)
	require.Equal(t, "not_mutable", re.Kind, src)
	require.Equal(t, msg, re.Message, src)
	require.Equal(t, "", re.Hint(), src)
}

// exec_look_path: a PATH search that finds nothing is a miss — not_found, the typed default answering it; the hint
// of a wrong default type names the parameter.
func TestExecLookPath(t *testing.T) {
	expect(t, `e := import("exec"); out = [e.exec_look_path("sh").has_suffix("/sh"), e.exec_look_path("kavun-no-such-tool-zz", undefined), e.exec_look_path("kavun-no-such-tool-zz", "none")]`,
		[]any{true, core.Undefined, "none"})
	requireRaise(t, `e := import("exec"); e.exec_look_path("kavun-no-such-tool-zz")`, "not_found", "(exec.exec_look_path)")
	requireRaise(t, `e := import("exec"); e.exec_look_path("sh", 0)`, "invalid_argument_type", "(exec.exec_look_path) argument default expects type string, got int")
	// a path that does not exist is a miss too; a file found that cannot run is a failure of the search, io either way
	expect(t, `e := import("exec"); out = e.exec_look_path("/kavun-nonexistent/x", undefined)`, core.Undefined)
	requireRaise(t, `e := import("exec"); e.exec_look_path("/kavun-nonexistent/x")`, "not_found", "(exec.exec_look_path)")
	requireRaise(t, `e := import("exec"); e.exec_look_path("/etc/hosts", undefined)`, "io", "(exec.exec_look_path)")
}

// get_process answers a running process: a pid that names none raises io unless a default is given; a pid out of
// range raises invalid_value even with a default (the default covers "not found" only).
func TestExecGetProcess(t *testing.T) {
	run := func(src string) (string, error) { // the render of out: internal/require compares no []any
		c, err := compileGranted(src, "out")
		require.NoError(t, err)
		if err = c.Run(newGrantedVM()); err != nil {
			return "", err
		}
		v, err := c.Get("out")
		require.NoError(t, err)
		return v.String(), nil
	}
	requireKind := func(err error, kind string) {
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "got %T: %v", err, err)
		require.Equal(t, kind, re.Kind)
		require.False(t, re.Fatal)
	}
	pid := os.Getpid()
	out, err := run(fmt.Sprintf(`exec := import("exec"); os := import("os"); p := exec.get_process(%d)
		out = [type_name(p), p.pid() == os.get_pid(), exec.get_process(%d, undefined).pid() == os.get_pid()]`, pid, pid))
	require.NoError(t, err)
	require.Equal(t, `["exec.process", true, true]`, out)
	if runtime.GOOS != "windows" && runtime.GOOS != "js" && runtime.GOOS != "wasip1" && runtime.GOOS != "plan9" {
		// pid 1 always exists and is found whoever we are: signal 0 succeeds for root and answers EPERM otherwise
		out, err = run(`exec := import("exec"); out = exec.get_process(1).pid()`)
		require.NoError(t, err)
		require.Equal(t, `1`, out)
	}

	const missing = 1 << 30 // above every platform's pid ceiling, yet a valid pid value

	// a default is an exec.process or undefined
	_, err = run(fmt.Sprintf(`import("exec").get_process(%d, [1])`, missing))
	requireKind(err, "invalid_argument_type")
	require.True(t, strings.Contains(err.Error(), "(exec.get_process) argument default expects type exec.process, got array"), err.Error())
	out, err = run(fmt.Sprintf(`exec := import("exec"); out = exec.get_process(%d, undefined)`, missing))
	if runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		requireKind(err, "io") // the platform cannot tell a running process from a missing one
		return
	}
	require.NoError(t, err)
	require.Equal(t, `undefined`, out)
	_, err = run(fmt.Sprintf(`import("exec").get_process(%d)`, missing))
	requireKind(err, "key_not_found")
	require.True(t, strings.Contains(err.Error(), fmt.Sprintf("(exec.get_process) pid %d not found in the running processes", missing)), err.Error())
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re))
	require.Equal(t, fmt.Sprintf("pass a default: exec.get_process(%d, default)", missing), re.Hint())

	for _, src := range []string{`import("exec").get_process(0)`, `import("exec").get_process(-1)`,
		`import("exec").get_process(0, undefined)`, `import("exec").get_process(-1, undefined)`,
		`import("exec").get_process(1 << 31, undefined)`} {
		_, err = run(src)
		requireKind(err, "invalid_value")
	}
	_, err = run(`import("exec").get_process([1], undefined)`)
	requireKind(err, "invalid_argument_type")
	requireCountRefused(t, `import("exec").get_process`, ``)
	requireCountRefused(t, `import("exec").get_process`, `1, 2, 3`)
}

// rand.generator: a seeded sequence is pinned (it depends only on PCG-DXSM, a specified algorithm, and Kavun's own
// derivations — the same on every build); copy() clones the state; os.rand_generator() answers the same type over
// crypto/rand; shuffle takes either. rand is pure (no grant), os is not.
func TestRandGenerator(t *testing.T) {
	expect(t, `g := import("rand").generator(1)
out = [g.draw_int(100), g.draw_int(100), g.draw_int(100), g.draw_perm(6), g.draw_float(), g.draw_int(), g.draw_bytes(4)]`,
		[]any{59, 8, 71, []any{1, 4, 2, 5, 3, 0}, 0.306040530804189, 1212783255158419406, []byte{179, 144, 67, 229}})
	expect(t, `r := import("rand"); g := r.generator(42); g.draw_int(); c := g.copy()
out = [c.draw_int() == g.draw_int(), c.draw_int(1000) == g.draw_int(1000), c == g, g == g, type_name(c), format(c), g.freeze() == g]`,
		[]any{true, true, false, true, "rand.generator", "<rand.generator:seeded>", false})
	// a draw changes a generator: it is created mutable, a frozen one refuses every draw — its own and every function
	// drawing from it — and freeze answers an independent frozen generator (a seeded one's copy at the same state, an
	// entropy one over the same source); copy() and copy(g) answer a mutable clone of a seeded generator, so a frozen
	// generator's copy draws on from its state
	expect(t, `r := import("rand"); g := r.generator(1); f := freeze(g); h := g.freeze()
out = [is_immutable(g), is_immutable(f), is_immutable(h), f == g, h == f, g.draw_int(100), is_immutable(copy(f)), copy(f).draw_int(100), f.copy().draw_int(100), copy(g) == g, g.draw_int(100)]`,
		[]any{false, true, true, false, false, 59, false, 59, 59, false, 8})
	expect(t, `e := import("os").rand_generator(); f := freeze(e); out = [is_immutable(e), is_immutable(f), f == e, e.copy() == e, copy(e) == e, e.draw_int(1, 2)]`,
		[]any{false, true, true, true, true, 1})
	// the copy of a frozen entropy generator is mutable (the same source): it draws; freezing it again freezes
	expect(t, `f := freeze(import("os").rand_generator()); c := copy(f); m := f.copy()
out = [is_immutable(c), is_immutable(m), c == f, copy(freeze(import("os").rand_generator())).draw_int(10) < 10, m.draw_int(1, 2), is_immutable(freeze(c)), is_immutable(c.freeze())]`,
		[]any{false, false, true, true, 1, true, true})
	expectNotMutable(t, `freeze(copy(freeze(import("os").rand_generator()))).draw_int(10)`, "(rand.generator.draw_int) type rand.generator is immutable")
	for _, c := range []struct{ src, msg string }{
		{`freeze(import("rand").generator(1)).draw_int(100)`, "(rand.generator.draw_int) type rand.generator is immutable"},
		{`import("rand").generator(1).freeze().draw_int()`, "(rand.generator.draw_int) type rand.generator is immutable"},
		{`freeze(import("rand").generator(1)).draw_int("x")`, "(rand.generator.draw_int) type rand.generator is immutable"}, // before the arguments
		{`freeze(import("rand").generator(1)).draw_float()`, "(rand.generator.draw_float) type rand.generator is immutable"},
		{`freeze(import("rand").generator(1)).draw_bytes(4)`, "(rand.generator.draw_bytes) type rand.generator is immutable"},
		{`freeze(import("rand").generator(1)).draw_perm(3)`, "(rand.generator.draw_perm) type rand.generator is immutable"},
		{`freeze(import("rand").generator(1)).draw_norm()`, "(rand.generator.draw_norm) type rand.generator is immutable"},
		{`freeze(import("rand").generator(1)).draw_exp()`, "(rand.generator.draw_exp) type rand.generator is immutable"},
		{`freeze(import("os").rand_generator()).draw_int()`, "(rand.generator.draw_int) type rand.generator is immutable"},
		{`[1, 2].shuffle(freeze(import("rand").generator(1)))`, "(shuffle) argument g is a frozen rand.generator: the call changes it"},
		{`[].shuffle(freeze(import("rand").generator(1)))`, "(shuffle) argument g is a frozen rand.generator: the call changes it"},
		{`[1, 2].shuffle_in_place(freeze(import("rand").generator(1)))`, "(shuffle_in_place) argument g is a frozen rand.generator: the call changes it"},
		{`import("uuid").v4(freeze(import("rand").generator(1)))`, "(uuid.v4) argument g is a frozen rand.generator: the call changes it"},
		{`import("uuid").v7(freeze(import("rand").generator(1)), t"2026-01-02T03:04:05Z")`, "(uuid.v7) argument g is a frozen rand.generator: the call changes it"},
		{`import("uuid").v1(freeze(import("rand").generator(1)), t"2026-01-02T03:04:05Z")`, "(uuid.v1) argument g is a frozen rand.generator: the call changes it"},
		{`import("uuid").v6(freeze(import("rand").generator(1)), t"2026-01-02T03:04:05Z")`, "(uuid.v6) argument g is a frozen rand.generator: the call changes it"},
	} {
		expectNotMutable(t, c.src, c.msg)
	}
	// a refused shuffle_in_place leaves its receiver alone
	expect(t, `a := [1, 2, 3]; try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
e := try(func() { return a.shuffle_in_place(freeze(import("rand").generator(1))) })
out = [e != undefined, a]`, []any{true, []any{1, 2, 3}})
	expect(t, `e := import("os").rand_generator()
x := e.draw_int(1, 7)
out = [type_name(e), format(e), x >= 1 && x < 7, e.copy() == e, [1, 2, 3].shuffle(e).sort(), e.draw_float(-1, 1) < 1]`,
		[]any{"rand.generator", "<rand.generator:entropy>", true, true, []any{1, 2, 3}, true})
	expect(t, `r := import("rand"); a := [1, 2, 3, 4, 5]; b := a.shuffle(r.generator(7)); a.shuffle_in_place(r.generator(7))
out = [b, a == b, a.sort() == [1, 2, 3, 4, 5]]`, []any{[]any{3, 5, 4, 1, 2}, true, true})
	expect(t, `g := import("rand").generator(5); m := import("math"); out = g.draw_int(m.min_int, m.max_int) is int`, true)
	expect(t, `g := import("rand").generator(5); out = [g.draw_norm() is float, g.draw_exp() >= 0]`, []any{true, true})

	requireCountRefused(t, `import("rand").generator`, ``)
	requireCountRefused(t, `[1, 2].shuffle`, ``)
	for _, c := range []struct{ src, msg string }{
		{`import("rand").generator(1.5)`, "argument seed expects type int, got float"},
		{`import("rand").generator(1).draw_int(5, 5)`, "(rand.generator.draw_int) the range [5, 5) is empty"},
		{`import("rand").generator(1).draw_int(0)`, "(rand.generator.draw_int) the range [0, 0) is empty"},
		{`import("rand").generator(1).draw_float(1, 1)`, "(rand.generator.draw_float) the range"},
		{`import("rand").generator(1).draw_bytes(0)`, "(rand.generator.draw_bytes) count must be between 1"},
		{`import("rand").generator(1).draw_perm(-1)`, "(rand.generator.draw_perm) count must be between 0"},
		{`import("rand").generator(1).perm(3)`, "invalid_method"},
		{`import("rand").generator(1).norm_float()`, "invalid_method"},
		{`import("rand").generator(1).exp_float()`, "invalid_method"},
		{`[1, 2].shuffle(5)`, "(shuffle) argument g expects type rand.generator, got int"},
		{`[1].freeze().shuffle_in_place(import("rand").generator(1))`, "(shuffle_in_place) type immutable-array is immutable"},
	} {
		c2, err := compileGranted(c.src)
		require.NoError(t, err)
		err = c2.Run(newGrantedVM())
		require.Error(t, err, c.src)
		require.True(t, strings.Contains(err.Error(), c.msg), "%s: %s", c.src, err.Error())
	}

	_, err := kavun.NewScript([]byte(`g := import("rand").generator(1)`)).Compile() // rand is pure: no grant
	require.NoError(t, err)
	_, err = kavun.NewScript([]byte(`g := import("os").rand_generator()`)).Compile() // entropy is a world read
	require.Error(t, err)
}

// defaultVM answers a VM with the default limits, which NewVM never refuses.
func defaultVM() *vm.VM {
	m, err := vm.NewVM(vm.Limits{})
	if err != nil {
		panic(err)
	}
	return m
}

// A module function charges what it builds to the run's memory budget (vm.Limits.MaxMemory) before it builds it —
// a result whose size it knows up front in one charge, a decoder or reader as it grows — so under a 1 MB budget a
// small input that would build far more, a big file, a long input or a child printing without end stops the run
// with the fatal memory_limit, quickly, which no recover() sees; a call that fits answers as without a budget.
func TestMemoryLimitModules(t *testing.T) {
	const limit = 1 << 20
	dir := t.TempDir()
	big := filepath.Join(dir, "big.bin")
	require.NoError(t, os.WriteFile(big, make([]byte, 10<<20), 0o600))
	small := filepath.Join(dir, "small.txt")
	require.NoError(t, os.WriteFile(small, []byte("hello"), 0o600))
	const envName = "KAVUN_TEST_MEMORY_LIMIT_MODULES"
	require.NoError(t, os.Setenv(envName, strings.Repeat("a", 100_000)))
	defer os.Unsetenv(envName)
	bigLine := strings.Repeat("x", 10<<20)

	run := func(t *testing.T, src, stdin string, l vm.Limits) (*kavun.Compiled, error) {
		t.Helper()
		c, err := compileGranted(src, "out")
		require.NoError(t, err)
		m, err := vm.NewVM(l)
		require.NoError(t, err)
		m.AllowAllModules()
		m.SetStdin(strings.NewReader(stdin))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		err = c.RunContext(ctx, m)
		require.True(t, time.Since(start) < 5*time.Second, "refused while built: took %v", time.Since(start))
		return c, err
	}

	refused := []struct{ name, src, stdin, op string }{
		// amplification: a small input that would build far more than its size
		{"json.decode elements", `out = import("json").decode("[" + "0," * 200_000 + "0]")`, "", "(json.decode)"},
		{"json.decode strings", `out = import("json").decode("[" + "\"\"," * 150_000 + "0]")`, "", "(json.decode)"},
		{"json.decode records", `out = import("json").decode("[" + "{\"a\":0}," * 60_000 + "0]")`, "", "(json.decode)"},
		{"json.encode indent depth", `a := []; for i := 0; i < 1000; i++ { a = [a] }; out = import("json").encode(a, 10)`, "", "(json.encode)"},
		{"json.encode indent width", `out = import("json").encode([[1]] * 10_000, 255)`, "", "(json.encode)"},
		{"json.encode shared", `s := "a" * 10_000; out = import("json").encode([s] * 1000)`, "", "(json.encode)"},
		// a string alone: the encoder builds its quoted copy (a render would share it)
		{"json.encode string", `s := "a" * 600_000; out = import("json").encode(s)`, "", "(json.encode)"},
		{"json.encode string indent", `s := "a" * 600_000; out = import("json").encode(s, 2)`, "", "(json.encode)"},
		{"base64.encode", `out = import("base64").encode("a" * 900_000)`, "", "(base64.encode)"},
		{"hex.encode", `out = import("hex").encode("a" * 600_000)`, "", "(hex.encode)"},
		{"path.join spread", `parts := ["a" * 10_000] * 200; out = import("path").join(parts...)`, "", "(path.join)"},
		{"regex.escape", `out = import("regex").escape("." * 600_000)`, "", "(regex.escape)"},
		{"os.expand_env", `out = import("os").expand_env("$` + envName + `" * 20)`, "", "(os.expand_env)"},
		// readers: the input decides the size, charged as it grows
		{"io.read", `out = import("io").read()`, bigLine, "(io.read)"},
		{"io.read n", `out = import("io").read(20_000_000)`, bigLine, "(io.read)"},
		{"io.read_line", `out = import("io").read_line()`, bigLine, "(io.read_line)"},
		{"fs.read_file", fmt.Sprintf(`out = import("fs").read_file(%q)`, big), "", "(fs.read_file)"},
	}
	if runtime.GOOS != "windows" {
		refused = append(refused,
			struct{ name, src, stdin, op string }{"exec output", `out = import("exec").exec("sh", "-c", "head -c 10000000 /dev/zero").output()`, "", "(exec.command.output)"},
			// a child that never stops printing is killed when its output passes the budget
			struct{ name, src, stdin, op string }{"exec combined_output endless", `out = import("exec").exec("yes").combined_output()`, "", "(exec.command.combined_output)"},
		)
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			// a deferred recover() sees nothing: the run stops with the fatal error, out never set
			src := "try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }\n" +
				"recovered := try(func() { " + tc.src + " })\nout = \"recovered\"\n_ := recovered"
			c, err := run(t, src, tc.stdin, vm.Limits{MaxMemory: limit})
			var rt *vm.RuntimeError
			require.True(t, errors.As(err, &rt), "%v", err)
			require.Equal(t, errs.KindMemoryLimit, rt.Kind)
			require.True(t, rt.Fatal, "memory_limit is fatal")
			want := tc.op + " the run would hold more than 1048576 bytes (MaxMemory)"
			require.True(t, strings.Contains(rt.Message, want), "%q lacks %q", rt.Message, want)
			require.True(t, c.MustGet("out").Type == value.Undefined, "%v", c.MustGet("out"))
		})
	}

	// a string alone is refused by the estimate, before the JSON is built: the request is the estimate (the string's
	// octets and quotes), not the built JSON's exact size
	for _, enc := range []string{`encode(s)`, `encode(s, 2)`} {
		t.Run("json.encode string estimated "+enc, func(t *testing.T) {
			_, err := run(t, `s := "a" * 600_000; out = import("json").`+enc, "", vm.Limits{MaxMemory: limit})
			var rt *vm.RuntimeError
			require.True(t, errors.As(err, &rt), "%v", err)
			require.Equal(t, errs.KindMemoryLimit, rt.Kind)
			want := fmt.Sprintf("a request of %d bytes", core.StringHeaderSize+600_002)
			require.True(t, strings.Contains(rt.Message, want), "%q lacks %q", rt.Message, want)
		})
	}

	// the same calls with inputs that fit answer as they do without a budget
	fits := []struct{ name, src, stdin, want string }{
		{"json.decode", `out = import("json").decode("{\"a\": [1, \"x\", {\"b\": null}]}")`, "", `{"a": [1, "x", {"b": undefined}]}`},
		{"json.encode indent", `out = string(import("json").encode({a: [1, []]}, 2))`, "", "\"{\\n  \\\"a\\\": [\\n    1,\\n    []\\n  ]\\n}\""},
		{"json.encode", `out = string(import("json").encode([1, "a"]))`, "", `"[1,\"a\"]"`},
		{"base64", `b := import("base64"); out = string(b.decode(b.encode("hello")))`, "", `"hello"`},
		{"hex", `h := import("hex"); out = string(h.decode(h.encode("hello")))`, "", `"hello"`},
		{"path", `p := import("path"); out = [p.join("a", "b"), p.clean("a//b/../c"), p.rel("/a/b", "/a/c/d"), p.dir("/x/y")]`, "", `["a/b", "a/c", "../c/d", "/x"]`},
		{"regex.escape", `out = import("regex").escape("a.b*c")`, "", `"a\\.b\\*c"`},
		{"os.expand_env", `out = import("os").expand_env("<$` + envName + `>").len()`, "", "100002"},
		{"io.read", `out = import("io").read()`, "ab\ncd", `"ab\ncd"`},
		{"io.read n", `out = import("io").read(3)`, "ab\xffcd", `"ab\xff"`},
		{"io.read_line", `io := import("io"); out = [io.read_line(), io.read_line()]`, strings.Repeat("y", 10_000) + "\r\nz", `["` + strings.Repeat("y", 10_000) + `", "z"]`},
		{"fs.read_file", fmt.Sprintf(`out = string(import("fs").read_file(%q))`, small), "", `"hello"`},
	}
	if runtime.GOOS != "windows" {
		fits = append(fits, struct{ name, src, stdin, want string }{"exec output", `out = string(import("exec").exec("sh", "-c", "printf hi; printf err >&2").combined_output())`, "", `"hierr"`})
	}
	for _, tc := range fits {
		t.Run("fits "+tc.name, func(t *testing.T) {
			c, err := run(t, tc.src, tc.stdin, vm.Limits{MaxMemory: limit})
			require.NoError(t, err)
			require.Equal(t, tc.want, c.MustGet("out").String())
		})
	}

	// read_dir_names reads in batches: n > 0 answers up to n names and raises io at the end, n <= 0 answers every
	// name past the batch size
	t.Run("read_dir_names batches", func(t *testing.T) {
		d := t.TempDir()
		for i := range 300 {
			require.NoError(t, os.WriteFile(filepath.Join(d, fmt.Sprintf("f%03d", i)), nil, 0o600))
		}
		src := fmt.Sprintf(`fs := import("fs")
try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); result = f() }
a := fs.open(%[1]q); defer a.close()
b := fs.open(%[1]q); defer b.close()
out = [a.read_dir_names(0).len(), b.read_dir_names(290).len(), b.read_dir_names(290).len(), try(func() { return b.read_dir_names(1) })]`, d)
		c, err := run(t, src, "", vm.Limits{MaxMemory: limit})
		require.NoError(t, err)
		require.Equal(t, `[300, 290, 10, "io"]`, c.MustGet("out").String())
	})
}
