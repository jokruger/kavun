package exec

import (
	"fmt"
	"math"
	"os"
	"os/exec"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
)

// The exec module runs external programs: exec.command (prepare, configure, run) and exec.process (a running
// process). Both types live in core.

// Run external programs.
//
// ```go
// exec := import("exec")
// string(exec.exec("echo", "hi").output())   // => "hi\n" — output() answers bytes
// p := exec.start_process("/bin/sleep", ["sleep", "0"], "", [])
// p.wait().success                        // => true
// ```
//
// The two types are documented on their own pages: [`exec.command`](kavun:type/exec.command) (`run`, `start`, `wait`,
// `output`, `combined_output`, `set_path`, `set_dir`, `set_env`, `process`) and
// [`exec.process`](kavun:type/exec.process) (`pid`, `kill`, `signal`, `wait`, `release`). `process.wait()` answers a
// frozen record of facts: `{pid, exited, success, status}`.
//
// **Failures.** A program that cannot be found or run, or ends badly for `run`/`output`, raises `io` naming the call
// (`(exec.command.run) exit status 1`).
//
//kavun:module exec id=value.ModuleExec impure

// moduleExtras declares what the directives do not: the module's owned types.
func moduleExtras(m *core.ModuleBuilder) {
	m.Type(value.ExecCommand, TypeCommand)
	m.Type(value.ExecProcess, TypeProcess)
}

// Prepare a command; configure it, then run it once.
//
// `name` is a `string`.
//
//kavun:fn exec slot=0 impure (name, ...args) -> exec.command
func execExec(vm core.VM, args []core.Value) (core.Value, error) {
	name, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("exec.exec", "first", "string(compatible)", args[0].TypeName())
	}
	var execArgs []string
	for idx, arg := range args[1:] {
		execArg, ok := arg.AsString()
		if !ok {
			return core.Undefined, errs.NewInvalidArgumentTypeError("exec.exec", fmt.Sprintf("args[%d]", idx), "string(compatible)", arg.TypeName())
		}
		execArgs = append(execArgs, execArg)
	}
	return NewCommandValue(exec.Command(name, execArgs...)), nil
}

// Search `PATH` for an executable named `file`.
//
// `file` is a `string`.
//
//kavun:fn exec_look_path slot=1 impure (file) -> string
func execLookPath(vm core.VM, args []core.Value) (core.Value, error) {
	s1, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("exec.exec_look_path", "first", "string(compatible)", args[0].TypeName())
	}
	res, err := exec.LookPath(s1)
	if err != nil {
		return modkit.RaiseIO("exec.exec_look_path", err)
	}
	return core.NewStringValue(res), nil
}

// Start a process.
//
// `name` is a `string`, `argv` is an array of strings, `dir` is a `string` and `env` is an array of strings.
//
//kavun:fn start_process slot=2 impure (name, argv, dir, env) -> exec.process
func execStartProcess(vm core.VM, args []core.Value) (core.Value, error) {
	name, ok := args[0].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("exec.start_process", "first", "string(compatible)", args[0].TypeName())
	}
	argv, err := StringsArg("exec.start_process", "second", args[1])
	if err != nil {
		return core.Undefined, err
	}

	dir, ok := args[2].AsString()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("exec.start_process", "third", "string(compatible)", args[2].TypeName())
	}

	env, err := StringsArg("exec.start_process", "fourth", args[3])
	if err != nil {
		return core.Undefined, err
	}

	proc, err := os.StartProcess(name, argv, &os.ProcAttr{
		Dir: dir,
		Env: env,
	})
	if err != nil {
		return modkit.RaiseIO("exec.start_process", err)
	}
	return NewProcessValue(proc), nil
}

// Answer the running process with that pid.
//
// `pid` is an `int`; a `pid` outside `1 … 2147483647` raises `invalid_value`, with or without a default. A pid that names no
// process raises `io` (`(exec.get_process) no process with pid 12345`), unless a default is given — then the default
// is answered as-is. On Unix a process that exists but belongs to another user is found; what it lets you do with
// it (`signal`, `kill`) is the operating system's decision. On Windows finding a process opens it, so one you may not
// open raises `io` even with a default; so does every call on a platform that cannot tell a running process from a
// missing one (`js`, `wasip1`, `plan9`).
//
// The answer is a fact about one moment: a found process can exit right after, and its pid can later be reused by an
// unrelated process. That is why there is no `has_process` — its answer would be stale before it could be used; the
// default form is the race-free probe.
//
// ```go
// exec := import("exec")
// exec.get_process(1 << 30, undefined)   // => undefined
// exec.get_process(1 << 30)              // Error: io
// exec.get_process(0, undefined)         // Error: invalid_value
// ```
//
//kavun:fn get_process slot=4 impure (pid[, default]) -> exec.process
func execGetProcess(vm core.VM, args []core.Value) (core.Value, error) {
	if len(args) > 2 {
		return core.Undefined, core.ErrArgCount
	}
	i1, ok := args[0].AsInt()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("exec.get_process", "first", "int(compatible)", args[0].TypeName())
	}
	if i1 <= 0 || i1 > math.MaxInt32 {
		return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(exec.get_process) pid must be between 1 and %d, got %d", math.MaxInt32, i1))
	}
	proc, err := lookupProcess(int(i1))
	if err != nil {
		return modkit.RaiseIO("exec.get_process", err)
	}
	if proc == nil {
		if len(args) == 2 {
			return args[1], nil
		}
		return modkit.RaiseIO("exec.get_process", fmt.Errorf("no process with pid %d", i1))
	}
	return NewProcessValue(proc), nil
}
