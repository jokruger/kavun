package exec

import (
	"fmt"
	"os/exec"
	"unsafe"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
)

// exec.command is a prepared external command. It is owned by the exec module — answered by exec.exec(name,
// args...) — and registered by it (core.ModuleBuilder.Type). It is configured (set_dir, set_env, …) and
// then run once; two values are equal only when they are the same command. A command is created mutable, and a
// frozen one answers reads only — process(), itself frozen; every other member raises not_mutable: a frozen value
// changes nothing it holds (docs/extending_types.md).

const commandTypeName = "exec.command"

// NewCommandValue wraps a prepared command, as a mutable value: configuring and running change it.
func NewCommandValue(c *exec.Cmd) core.Value {
	return core.Value{Type: value.ExecCommand, Ptr: unsafe.Pointer(c)}
}

// CommandOf unwraps an exec.command value.
func CommandOf(v core.Value) *exec.Cmd {
	return (*exec.Cmd)(v.Ptr)
}

// A prepared external command, as `exec.exec(name, args...)` answers it.
//
// ## Overview
//
// `exec.command` is owned by the [`exec`](kavun:module/exec) module. Configure it (`set_dir`, `set_env`, `set_path`),
// then run it once — `run()`, `output()`, `combined_output()`, or `start()` followed by `wait()`. A refusal or a failed
// run raises `io` naming the member. It renders as `<exec.command:NAME>`; no `string()`.
//
// An abort of the run while `run`, `wait`, `output` or `combined_output` waits kills the child and ends the run.
// Only that child: a grandchild it started is left running (`output`/`combined_output` stop reading the pipe it may
// hold), and so is a command started with `start()` and not being waited on (see the module's
// [cancellation](kavun:module/exec) note).
//
// ```go
// exec := import("exec")
// string(exec.exec("echo", "hi").output())   // => "hi\n" — output() answers bytes
// c := exec.exec("sh", "-c", "exit 3")
// c.start()
// c.process().wait().success            // => false
// ```
//
// ## Frozen commands
//
// A frozen handle answers reads only: `process()` works on a frozen command and answers the process frozen, and
// every other member — `set_path`, `set_dir`, `set_env`, `run`, `start`, `wait`, `output`, `combined_output` — raises
// `not_mutable`. A command cannot be duplicated, so `freeze` answers the same command frozen: nothing changes it
// through the frozen value, while the receiver can still configure and run it (and `copy` answers the command itself,
// frozen or not).
//
// ```go
// exec := import("exec")
// c := exec.exec("echo", "hi")
// z := freeze(c)
// z.run()                       // Error: not_mutable
// string(c.output())            // => "hi\n"
// ```
//
// ## Operators
//
// | operator | reading |
// | --- | --- |
// | `==` / `!=` | the same command (identity) |
// | `!` | a command is always truthy |
// | everything else | raises |
//
//kavun:type exec.command

// TypeCommand is the exec.command type descriptor.
var TypeCommand = core.ValueTypeDescr{
	Name:   core.ConstHook(commandTypeName),         // PURE by contract
	String: commandTypeString,                       // PURE by contract
	Format: core.RenderFormat,                       // PURE by contract
	IsTrue: core.Const2Hook[bool, error](true, nil), // PURE by contract
	Equal:  core.SamePtrEqual,                       // PURE by contract
	Footprint: func(v core.Value, _ func(core.Value)) int64 { // PURE by contract: the command and its texts
		c := CommandOf(v)
		n := int64(unsafe.Sizeof(*c)) + int64(len(c.Path)+len(c.Dir))
		for _, s := range c.Args {
			n += core.StringFootprint(len(s))
		}
		for _, s := range c.Env {
			n += core.StringFootprint(len(s))
		}
		return n
	},

	Methods: commandMethods,
}

// A command renders as <exec.command:NAME>, the name it was given.
func commandTypeString(v core.Value) string {
	c := CommandOf(v)
	name := c.Path
	if len(c.Args) > 0 {
		name = c.Args[0]
	}
	return fmt.Sprintf("<%s:%s>", commandTypeName, name)
}
