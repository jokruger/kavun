package exec

import (
	"fmt"
	"os"
	"unsafe"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
)

// exec.process is a running (or finished) process. It is owned by the exec module — answered by
// exec.start_process, exec.get_process and command.process() — and registered by it (core.ModuleBuilder.Type). Two values are equal when they name the same process (pid).
// A process is created mutable, and a frozen one answers reads only — pid; every other member raises not_mutable: a
// frozen value changes nothing it holds (docs/extending_types.md).

const processTypeName = "exec.process"

// NewProcessValue wraps a process, as a mutable value: a frozen one answers reads only.
func NewProcessValue(p *os.Process) core.Value {
	return core.Value{Type: value.ExecProcess, Ptr: unsafe.Pointer(p)}
}

// ProcessOf unwraps an exec.process value.
func ProcessOf(v core.Value) *os.Process {
	return (*os.Process)(v.Ptr)
}

// A process, as `exec.start_process`, `exec.get_process` and `command.process()` answer it.
//
// ## Overview
//
// `exec.process` is owned by the [`exec`](kavun:module/exec) module. Every member reaches the operating system; a
// refusal raises `io` naming the member. It renders as `<exec.process:PID>`; no `string()`.
//
// An abort of the run while `wait()` blocks kills the process and ends the run; a process nothing waits on is left
// running (see the module's [cancellation](kavun:module/exec) note).
//
// ```go
// exec := import("exec")
// p := exec.start_process("/bin/sleep", ["sleep", "0"], "", [])
// p.pid() > 0                // => true
// st := p.wait()             // {pid: …, exited: true, success: true, status: "exit status 0"}
// st.success                 // => true
// ```
//
// ## Frozen processes
//
// A frozen handle answers reads only: `pid` works on a frozen process, and every other member — `wait`, `release`,
// `kill`, `signal` — raises `not_mutable`; so does a frozen command's process, which it answers frozen. A handle cannot
// be duplicated, so `freeze` answers the same handle frozen: nothing changes it through the frozen value, while the
// receiver can still wait for it (and `copy` answers the process itself, frozen or not).
//
// ```go
// exec := import("exec")
// p := exec.start_process("/bin/sleep", ["sleep", "0"], "", [])
// z := freeze(p)
// z.wait()                   // Error: not_mutable
// z.pid() == p.pid()         // => true
// p.wait().success           // => true
// ```
//
// ## Operators
//
// | operator | reading |
// | --- | --- |
// | `==` / `!=` | the same process (by pid) |
// | `!` | a process is always truthy |
// | everything else | raises |
//
//kavun:type exec.process

// TypeProcess is the exec.process type descriptor.
var TypeProcess = core.ValueTypeDescr{
	Name:   core.ConstHook(processTypeName),         // PURE by contract
	String: processTypeString,                       // PURE by contract
	Format: core.RenderFormat,                       // PURE by contract
	IsTrue: core.Const2Hook[bool, error](true, nil), // PURE by contract
	Equal:  processTypeEqual,                        // PURE by contract

	Methods: processMethods,
}

// A process renders as <exec.process:PID>.
func processTypeString(v core.Value) string {
	return fmt.Sprintf("<%s:%d>", processTypeName, ProcessOf(v).Pid)
}

func processTypeEqual(v core.Value, other core.Value, final bool) bool {
	if other.Type == value.ExecProcess {
		return ProcessOf(v).Pid == ProcessOf(other).Pid
	}
	if final {
		return false
	}
	return core.ValueTypes[other.Type].Equal(other, v, true)
}

// NewWaitValue is the frozen record process.wait() answers: facts about how the process ended, not behaviour.
func NewWaitValue(s *os.ProcessState) core.Value {
	return core.NewRecordValue(map[string]core.Value{
		"pid":     core.IntValue(int64(s.Pid())),
		"exited":  core.BoolValue(s.Exited()),
		"success": core.BoolValue(s.Success()),
		"status":  core.NewStringValue(s.String()), // "exit status 1", "signal: killed", …
	}, true)
}
