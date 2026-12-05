package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
// (`(exec.command.run) exit status 1`). A pid that names no process is a miss, not a refusal:
// [`get_process`](#get_process) raises `key_not_found` unless its default is given.
//
// **Cancellation.** A call that blocks waiting for a child — `command.run`, `command.wait`, `command.output`,
// `command.combined_output`, `process.wait` — kills that child when the run is aborted (the host's `VM.Abort`, a
// `RunContext` deadline or cancel), and the run ends; nothing in the script observes it. Once the run is aborted,
// `run`, `output` and `combined_output` start nothing. Only that child is killed: a child started with `start` or
// `start_process` that the script is not waiting on when the abort lands is left running, and so is a grandchild the
// child started — `output` and `combined_output` stop reading the pipe it may still hold, and return. See
// [cancellation](kavun:doc/embedding#cancelling-a-run).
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
// process raises `key_not_found` (`(exec.get_process) pid 12345 not found in the running processes`), unless a default is given — then the default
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
// exec.get_process(1 << 30)              // Error: key_not_found
// exec.get_process(0, undefined)         // Error: invalid_value
// ```
//
//kavun:fn get_process slot=4 impure (pid[, default]) -> exec.process
func execGetProcess(vm core.VM, args []core.Value) (core.Value, error) {
	if len(args) > 2 {
		return core.Undefined, core.ErrArgCount
	}
	i1, err := core.IntArg("exec.get_process", "first", args[0])
	if err != nil {
		return core.Undefined, err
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
		return modkit.RaiseKeyNotFound("exec.get_process", fmt.Sprintf("pid %d", i1), "the running processes", func() string {
			return fmt.Sprintf("pass a default: exec.get_process(%d, default)", i1)
		})
	}
	return NewProcessValue(proc), nil
}

// Cancellation. Only the call the script is blocked in is cancellable: an abort of the run (VM.Abort, a RunContext
// deadline or cancel) cancels vm.Context(), and the waiting call kills its child and answers core.ErrAborted. A child
// started by start/start_process that nothing waits on when the run is aborted is left running, and so is a
// grandchild: output/combined_output stop reading the pipe it may still hold and return.

// waitOrKill runs wait for the started process p, killing p if the run is aborted meanwhile; it answers
// core.ErrAborted when the run was aborted, wait's own error otherwise. The kill is registered only here, after the
// start, so p is set and nothing races on it. A nil p (never started) leaves wait to report it.
func waitOrKill(vm core.VM, p *os.Process, wait func() error) error {
	if p == nil {
		return wait()
	}
	ctx := vm.Context()
	stop := context.AfterFunc(ctx, func() { _ = p.Kill() })
	err := wait()
	if !stop() && ctx.Err() != nil {
		return core.ErrAborted
	}
	return err
}

// runCommand is exec.Cmd.Run made cancellable: nothing starts once the run is aborted, and an abort while the child
// runs kills it.
func runCommand(vm core.VM, c *exec.Cmd) error {
	if vm.Context().Err() != nil {
		return core.ErrAborted
	}
	if err := c.Start(); err != nil {
		return err
	}
	return waitOrKill(vm, c.Process, c.Wait)
}

// commandOutputOf is exec.Cmd.Output made cancellable: stdout captured, "Stdout already set" refused. Stderr the
// script left unset goes to the null device (Output's capture of it into ExitError.Stderr is not observable: the
// io error keeps only the error's text).
func commandOutputOf(vm core.VM, c *exec.Cmd) ([]byte, error) {
	return captureOutput(vm, c, false)
}

// commandCombinedOutputOf is exec.Cmd.CombinedOutput made cancellable: stdout and stderr into one buffer, "Stdout
// already set" / "Stderr already set" refused.
func commandCombinedOutputOf(vm core.VM, c *exec.Cmd) ([]byte, error) {
	return captureOutput(vm, c, true)
}

// captureOutput runs c with its stdout (and, when combined, its stderr) writing into a pipe of our own, read by our
// own goroutine: the write end is an *os.File, so os/exec starts no copy goroutine of its own, and Wait does not
// wait for one. That matters when the child leaves a grandchild holding the pipe — an abort kills the child and stops
// reading; the grandchild is not ours to kill. Nothing is touched once the run is aborted.
func captureOutput(vm core.VM, c *exec.Cmd, combined bool) ([]byte, error) {
	ctx := vm.Context()
	if ctx.Err() != nil {
		return nil, core.ErrAborted
	}
	if c.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	if combined && c.Stderr != nil {
		return nil, errors.New("exec: Stderr already set")
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c.Stdout = w
	if combined {
		c.Stderr = w
	}
	err = c.Start()
	_ = w.Close() // the child holds its own copy; ours would keep the reader from ever seeing end of file
	if err != nil {
		_ = r.Close()
		return nil, err
	}

	// the reader owns buf until it closes read; an abandoned read leaves buf to it
	var buf bytes.Buffer
	read := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(read)
	}()

	err = waitOrKill(vm, c.Process, c.Wait)
	if errors.Is(err, core.ErrAborted) {
		_ = r.Close()
		return nil, core.ErrAborted
	}
	select {
	case <-read:
	case <-ctx.Done():
		_ = r.Close()
		return nil, core.ErrAborted
	}
	_ = r.Close()
	return buf.Bytes(), err
}
