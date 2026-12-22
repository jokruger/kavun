package exec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	m.Type(value.ExecCommand, commandTypeName, TypeCommand)
	m.Type(value.ExecProcess, processTypeName, TypeProcess)
}

// Prepare a command; configure it, then run it once.
//
// `name` and every argument are `string`s.
//
//kavun:fn exec slot=0 impure func(string name, string ...args) exec.command
func execExec(vm core.VM, args []core.Value) (core.Value, error) {
	name, err := core.TextArg("exec.exec", "name", args[0])
	if err != nil {
		return core.Undefined, err
	}
	var execArgs []string
	for _, arg := range args[1:] {
		execArg, err := core.TextArg("exec.exec", "args", arg)
		if err != nil {
			return core.Undefined, err
		}
		execArgs = append(execArgs, execArg)
	}
	return NewCommandValue(exec.Command(name, execArgs...)), nil
}

// Search `PATH` for an executable named `file`.
//
// `file` is a `string`: a name searched in each `PATH` directory, or a path (one holding a `/`) checked as it is. A
// search that finds nothing — no such name in `PATH`, no file at the path — is a miss: it raises `not_found`, or
// answers the `default` — a path, or `undefined` — when one is given. A failure of the search itself (a file found
// but not executable, a directory that cannot be read) raises `io`, default or not.
//
// ```go norun — a world effect
// exec := import("exec")
// exec.exec_look_path("sh")                        // "/bin/sh"
// exec.exec_look_path("no-such-tool", undefined)   // undefined
// exec.exec_look_path("no-such-tool")              // Error: not_found
// ```
//
//kavun:fn exec_look_path slot=1 impure func(string file[, string ?default]) string ?path
func execLookPath(vm core.VM, args []core.Value) (core.Value, error) {
	const name = "exec.exec_look_path"
	if len(args) > 2 {
		return core.Undefined, core.ErrArgCount
	}
	s1, err := core.TextArg(name, "file", args[0])
	if err != nil {
		return core.Undefined, err
	}
	args, err = core.WithDefault(args, 1, core.ConvDefault(name, "string"), nil)
	if err != nil {
		return core.Undefined, err
	}
	res, err := exec.LookPath(s1)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			if len(args) == 2 {
				return args[1], nil
			}
			return core.Undefined, errs.NewNotFoundError(name, err.Error())
		}
		return modkit.RaiseIO(name, err)
	}
	if err := core.Charge(vm, name, core.StringFootprint(len(res))); err != nil {
		return core.Undefined, err
	}
	return core.NewStringValue(res), nil
}

// Start a process.
//
// `name` is a `string`, `argv` is an array of strings, `dir` is a `string` and `env` is an array of strings.
//
//kavun:fn start_process slot=2 impure func(string name, array argv, string dir, array env) exec.process
func execStartProcess(vm core.VM, args []core.Value) (core.Value, error) {
	name, err := core.TextArg("exec.start_process", "name", args[0])
	if err != nil {
		return core.Undefined, err
	}
	argv, err := StringsArg("exec.start_process", "argv", args[1])
	if err != nil {
		return core.Undefined, err
	}

	dir, err := core.TextArg("exec.start_process", "dir", args[2])
	if err != nil {
		return core.Undefined, err
	}

	env, err := StringsArg("exec.start_process", "env", args[3])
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
// `pid` is an `int`; a `pid` outside `1 … 2147483647` raises `invalid_value`, with or without a default. A pid that
// names no process raises `key_not_found` (`(exec.get_process) pid 12345 not found in the running processes`), unless
// a default is given — then the default is answered: an `exec.process`, or `undefined` to tell "no such process"
// (another type raises `invalid_argument_type`, found or not). On Unix a process that exists but belongs to another user is found; what it lets you do with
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
//kavun:fn get_process slot=4 impure func(int pid[, exec.process ?default]) exec.process ?process
func execGetProcess(vm core.VM, args []core.Value) (core.Value, error) {
	var i1 int64
	args, err := core.WithDefault(args, 1, core.ConvDefault("exec.get_process", processTypeName), func() (err error) {
		i1, err = core.IntArg("exec.get_process", "pid", args[0])
		return err
	})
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
func commandOutputOf(vm core.VM, name string, c *exec.Cmd) ([]byte, error) {
	return captureOutput(vm, name, c, false)
}

// commandCombinedOutputOf is exec.Cmd.CombinedOutput made cancellable: stdout and stderr into one buffer, "Stdout
// already set" / "Stderr already set" refused.
func commandCombinedOutputOf(vm core.VM, name string, c *exec.Cmd) ([]byte, error) {
	return captureOutput(vm, name, c, true)
}

// captureOutput runs c with its stdout (and, when combined, its stderr) writing into a pipe of our own, read by our
// own goroutine: the write end is an *os.File, so os/exec starts no copy goroutine of its own, and Wait does not
// wait for one. That matters when the child leaves a grandchild holding the pipe — an abort kills the child and stops
// reading; the grandchild is not ours to kill. Nothing is touched once the run is aborted.
//
// The reader hands each chunk to this goroutine — the run's — which charges the output's cumulative size to the run
// (core.Growth, for name) before keeping it: a child printing more than the budget is killed, the pipe closed and the
// charge's refusal (the fatal memory_limit) answered unchanged.
func captureOutput(vm core.VM, name string, c *exec.Cmd, combined bool) ([]byte, error) {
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

	// The reader sends a chunk, then waits until it is taken (its buffer is reused) or it is told to stop; it closes
	// chunks at end of file or on a read error (the pipe closed by us).
	chunks := make(chan []byte)
	taken := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(chunks)
		buf := make([]byte, 32*1024) // transient: one chunk in flight
		for {
			n, err := r.Read(buf)
			if n > 0 {
				select {
				case chunks <- buf[:n]:
				case <-stop:
					return
				}
				select {
				case <-taken:
				case <-stop:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	waited := make(chan error, 1)
	go func() { waited <- c.Wait() }()

	// abandon stops reading and kills the child, reaping it; a grandchild holding the pipe is left running.
	abandon := func() {
		close(stop)
		_ = r.Close()
		_ = c.Process.Kill()
		<-waited
	}

	var out []byte
	var g core.Growth
	for chunks != nil {
		select {
		case b, ok := <-chunks:
			if !ok {
				chunks = nil
				continue
			}
			if err := g.Grow(vm, name, core.BytesFootprint(len(out)+len(b))); err != nil {
				abandon()
				return nil, err
			}
			out = append(out, b...)
			taken <- struct{}{}
		case <-ctx.Done():
			abandon()
			return nil, core.ErrAborted
		}
	}
	_ = r.Close()
	select {
	case err = <-waited:
		return out, err
	case <-ctx.Done():
		_ = c.Process.Kill()
		<-waited
		return nil, core.ErrAborted
	}
}
