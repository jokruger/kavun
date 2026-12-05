package os

import (
	"fmt"
	"os"
	"runtime"
	"uuid"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
	"github.com/jokruger/kavun/stdlib/rand"
)

// The os module is the process and its environment: arguments, exit, environment variables, identity, the
// working directory. Files are the fs module's, processes the exec module's, path text the path module's.

// The process and its environment: arguments, exit, environment variables, identity, the working directory.
//
// Files are [`fs`](kavun:module/fs)'s, other processes [`exec`](kavun:module/exec)'s, path text [`path`](kavun:module/path)'s.
//
// ```go
// os := import("os")
// os.get_env("HOME", "")   // "" when HOME is not set
// os.platform              // "linux", "darwin", …
// ```
//
// **Failures.** Everything the world can refuse raises kind `io`, with the operation named in the message:
// `(os.chdir) chdir /nope: no such file or directory`. A variable that is not set is a miss, not a refusal:
// [`get_env`](#get_env) raises `key_not_found` unless its default is given ([`has_env`](#has_env) asks first). A function whose success has no result answers `undefined`.
//
//kavun:module os id=value.ModuleOs impure

// The operating system the host runs on, as Go names it: `"linux"`, `"darwin"`, `"windows"`, ….
//
//kavun:const platform -> string
var constPlatform = core.NewStringValue(runtime.GOOS)

// The processor architecture the host runs on, as Go names it: `"amd64"`, `"arm64"`, ….
//
//kavun:const arch -> string
var constArch = core.NewStringValue(runtime.GOARCH)

// The platform's separator of path elements: `'/'`, or `'\\'` on Windows.
//
//kavun:const path_separator -> rune
var constPathSeparator = core.RuneValue(os.PathSeparator)

// The platform's separator of the paths in a list such as `PATH`: `':'`, or `';'` on Windows.
//
//kavun:const path_list_separator -> rune
var constPathListSeparator = core.RuneValue(os.PathListSeparator)

// The name of the platform's null device: `"/dev/null"`, or `"NUL"` on Windows.
//
//kavun:const dev_null -> string
var constDevNull = core.NewStringValue(os.DevNull)

// Answer the command-line arguments.
//
//kavun:fn args slot=0 impure () -> [string]
func osArgs(vm core.VM, args []core.Value) (core.Value, error) {
	arr := make([]core.Value, 0, len(os.Args))
	for _, osArg := range os.Args {
		arr = append(arr, core.NewStringValue(osArg))
	}
	return core.NewArrayValue(arr, false), nil
}

// Exit the process with `code`.
//
// `code` is an `int`.
//
//kavun:fn exit slot=1 impure (code) -> undefined
func osExit(vm core.VM, args []core.Value) (ret core.Value, err error) {
	i1, err := core.IntArg("os.exit", "first", args[0])
	if err != nil {
		return core.Undefined, err
	}
	os.Exit(int(i1))
	return core.Undefined, nil
}

// Answer the environment as `KEY=VALUE` strings.
//
//kavun:fn environ slot=2 impure () -> [string]
func osEnviron(vm core.VM, args []core.Value) (ret core.Value, err error) {
	env := os.Environ()
	arr := make([]core.Value, 0, len(env))
	for _, elem := range env {
		arr = append(arr, core.NewStringValue(elem))
	}
	return core.NewArrayValue(arr, false), nil
}

// Answer an environment variable's value.
//
// `key` is a `string`. A variable set to the empty string answers `""`. A missing variable raises `key_not_found`
// (`(os.get_env) variable "KEY" not found in the environment`), unless a default is given — then the default is answered
// as-is. To ask only whether a variable is set, use [`has_env`](#has_env).
//
// ```go
// os := import("os")
// os.get_env("KAVUN_SURELY_UNSET_VARIABLE", "fallback")   // => "fallback"
// os.get_env("KAVUN_SURELY_UNSET_VARIABLE", undefined)    // => undefined
// os.get_env("KAVUN_SURELY_UNSET_VARIABLE")               // Error: key_not_found
// ```
//
//kavun:fn get_env slot=3 impure (key[, default]) -> string
func osGetenv(vm core.VM, args []core.Value) (core.Value, error) {
	if len(args) > 2 {
		return core.Undefined, core.ErrArgCount
	}
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.get_env", "first", "string(compatible)", args[0].TypeName())
	}
	s, ok := os.LookupEnv(s1)
	if !ok {
		if len(args) == 2 {
			return args[1], nil
		}
		return modkit.RaiseKeyNotFound("os.get_env", fmt.Sprintf("variable %q", s1), "the environment", func() string {
			if hint.Quotable(s1) {
				if h := hint.Fit("pass a default: os.get_env(" + core.NewStringValue(s1).String() + ", default)"); h != "" {
					return h
				}
			}
			return "pass a default: os.get_env(key, default)"
		})
	}
	return core.NewStringValue(s), nil
}

// Set an environment variable.
//
// `key` and `value` are `string`s.
//
//kavun:fn set_env slot=4 impure (key, value) -> undefined
func osSetenv(vm core.VM, args []core.Value) (core.Value, error) {
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.set_env", "first", "string(compatible)", args[0].TypeName())
	}
	s2, ok := args[1].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.set_env", "second", "string(compatible)", args[1].TypeName())
	}
	return modkit.Done("os.set_env", os.Setenv(s1, s2))
}

// Unset an environment variable.
//
// `key` is a `string`.
//
//kavun:fn unset_env slot=5 impure (key) -> undefined
func osUnsetenv(vm core.VM, args []core.Value) (core.Value, error) {
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.unset_env", "first", "string(compatible)", args[0].TypeName())
	}
	return modkit.Done("os.unset_env", os.Unsetenv(s1))
}

// Answer whether an environment variable is set.
//
// `key` is a `string`. A variable set to the empty string is set. To read the value with a fallback, use
// [`get_env`](#get_env) with a default.
//
// ```go
// os := import("os")
// os.has_env("KAVUN_SURELY_UNSET_VARIABLE")   // => false
// ```
//
//kavun:fn has_env slot=21 impure (key) -> bool
func osHasEnv(vm core.VM, args []core.Value) (core.Value, error) {
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.has_env", "first", "string(compatible)", args[0].TypeName())
	}
	_, ok = os.LookupEnv(s1)
	return core.BoolValue(ok), nil
}

// Expand the `$VAR` references in `s`.
//
// `s` is a `string`.
//
//kavun:fn expand_env slot=7 impure (s) -> string
func osExpandEnv(vm core.VM, args []core.Value) (core.Value, error) {
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.expand_env", "first", "string(compatible)", args[0].TypeName())
	}
	s := os.Expand(s1, func(k string) string {
		return os.Getenv(k)
	})
	return core.NewStringValue(s), nil
}

// Clear every environment variable.
//
//kavun:fn clear_env slot=8 impure () -> undefined
func osClearenv(vm core.VM, args []core.Value) (ret core.Value, err error) {
	os.Clearenv()
	return core.Undefined, nil
}

// Answer the host name.
//
//kavun:fn hostname slot=9 impure () -> string
func osHostname(vm core.VM, args []core.Value) (ret core.Value, err error) {
	res, err := os.Hostname()
	if err != nil {
		return modkit.RaiseIO("os.hostname", err)
	}
	return core.NewStringValue(res), nil
}

// Answer the current working directory.
//
//kavun:fn get_wd slot=10 impure () -> string
func osGetwd(vm core.VM, args []core.Value) (ret core.Value, err error) {
	res, err := os.Getwd()
	if err != nil {
		return modkit.RaiseIO("os.get_wd", err)
	}
	return core.NewStringValue(res), nil
}

// Change the current working directory.
//
// `dir` is a `string`.
//
//kavun:fn chdir slot=11 impure (dir) -> undefined
func osChdir(vm core.VM, args []core.Value) (core.Value, error) {
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("os.chdir", "first", "string(compatible)", args[0].TypeName())
	}
	return modkit.Done("os.chdir", os.Chdir(s1))
}

// Answer the current process id.
//
//kavun:fn get_pid slot=12 impure () -> int
func osGetpid(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Getpid())), nil
}

// Answer the parent process id; see [`get_pid`](#get_pid).
//
//kavun:fn get_ppid slot=13 impure () -> int
func osGetppid(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Getppid())), nil
}

// Answer the real user id.
//
//kavun:fn get_uid slot=14 impure () -> int
func osGetuid(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Getuid())), nil
}

// Answer the effective user id; see [`get_uid`](#get_uid).
//
//kavun:fn get_euid slot=15 impure () -> int
func osGeteuid(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Geteuid())), nil
}

// Answer the real group id; see [`get_uid`](#get_uid).
//
//kavun:fn get_gid slot=16 impure () -> int
func osGetgid(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Getgid())), nil
}

// Answer the effective group id; see [`get_uid`](#get_uid).
//
//kavun:fn get_egid slot=17 impure () -> int
func osGetegid(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Getegid())), nil
}

// Answer the supplementary group ids.
//
//kavun:fn get_groups slot=18 impure () -> [int]
func osGetgroups(vm core.VM, args []core.Value) (ret core.Value, err error) {
	res, err := os.Getgroups()
	if err != nil {
		return modkit.RaiseIO("os.get_groups", err)
	}
	arr := make([]core.Value, 0, len(res))
	for _, v := range res {
		arr = append(arr, core.IntValue(int64(v)))
	}
	return core.NewArrayValue(arr, false), nil
}

// Answer the memory page size.
//
//kavun:fn get_page_size slot=19 impure () -> int
func osGetpagesize(vm core.VM, args []core.Value) (ret core.Value, err error) {
	return core.IntValue(int64(os.Getpagesize())), nil
}

// Answer a [`rand.generator`](kavun:type/rand.generator) over `crypto/rand` — the one entropy source.
//
// `os.rand_generator().draw_int(1, 7)` rolls an unpredictable die.
//
// It is a world read, so it lives here and not in the pure `rand` module; a reproducible run seeds `rand.generator(…)`
// instead.
//
//kavun:fn rand_generator slot=20 impure () -> rand.generator
func osRandGenerator(_ core.VM, args []core.Value) (core.Value, error) {
	return rand.NewEntropyValue(), nil
}

// Answer a version 4 [`uuid`](kavun:type/uuid): 122 random bits from `crypto/rand` (RFC 9562 §5.4).
//
// This is the RFC 9562-compliant default for a random identifier: the bits come from a cryptographically secure
// source, as §6.9 asks. For reproducible UUIDs (tests, simulations) use [`uuid.v4`](kavun:module/uuid/v4) with a
// seeded [`rand.generator`](kavun:type/rand.generator).
//
// ```go
// os := import("os")
// u := os.uuid_v4()
// u.version()             // => 4
// u == os.uuid_v4()       // => false
// ```
//
//kavun:fn uuid_v4 slot=22 impure () -> uuid
func osUUIDV4(_ core.VM, args []core.Value) (core.Value, error) {
	return core.UUIDValue(uuid.NewV4()), nil
}

// Answer a version 7 [`uuid`](kavun:type/uuid) for the current time: unix milliseconds, a sub-millisecond
// fraction, then random bits from `crypto/rand` (RFC 9562 §5.7).
//
// This is the RFC 9562-compliant default for a time-ordered identifier: the random bits come from a cryptographically
// secure source, as §6.9 asks, and the UUIDs are strictly increasing across the whole process (unless the system
// clock moves backwards), so they sort in creation order. For reproducible UUIDs, or a chosen time, use
// [`uuid.v7`](kavun:module/uuid/v7) with a [`rand.generator`](kavun:type/rand.generator).
//
// A v7 UUID carries its creation time to the millisecond, readable by anyone with `time(u)`. Where an identifier
// leaves the system and its creation time is sensitive, use v4 ([`os.uuid_v4()`](#uuid_v4)).
//
// ```go
// os := import("os")
// a := os.uuid_v7()
// b := os.uuid_v7()
// a.version()             // => 7
// a < b                   // => true
// ```
//
//kavun:fn uuid_v7 slot=23 impure () -> uuid
func osUUIDV7(_ core.VM, args []core.Value) (core.Value, error) {
	return core.UUIDValue(uuid.NewV7()), nil
}
