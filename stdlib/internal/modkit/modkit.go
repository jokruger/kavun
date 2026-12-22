// Package modkit holds what every builtin module shares at its boundary: the one translation point from a Go
// error to a raise.
package modkit

import (
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// Done is the answer of a "statement-like" module function — one whose success has no result. Success answers
// undefined, the language's spelling of "no result"; failure raises. Nothing to check after the call.
func Done(context string, err error) (core.Value, error) {
	if err == nil {
		return core.Undefined, nil
	}
	if Fatal(err) {
		return core.Undefined, err
	}
	return core.Undefined, errs.NewIOError(context, err)
}

// Fatal reports whether err is a fatal *errs.Error — the memory_limit a charge (core.Charge, core.Growth) refused
// with, or an internal error — which every translation here passes through UNCHANGED: it already is the run's
// error, and wrapping it into a recoverable kind would let a script recover() from it.
func Fatal(err error) bool {
	e := errs.AsError(err)
	return e != nil && !e.Recoverable
}

// RaiseIO translates a Go error from the os/exec family into a recoverable "io" error. Call it at the point a
// value-returning module function has already failed.
func RaiseIO(context string, err error) (core.Value, error) {
	if Fatal(err) {
		return core.Undefined, err
	}
	return core.Undefined, errs.NewIOError(context, err)
}

// RaiseGo translates a Go error from any other library (regexp, encoding/*, time) into a recoverable error of
// the kind that module answers with. This is the SINGLE translation point for that module: a Go error must never
// travel further into the runtime, because errs.IsCritical reads a non-*errs.Error as fatal.
func RaiseGo(kind string, context string, err error) (core.Value, error) {
	if Fatal(err) {
		return core.Undefined, err
	}
	return core.Undefined, errs.NewRecoverableError(kind, "("+context+") "+err.Error())
}

// RaiseKeyNotFound is the miss of a module function that looks one thing up in the world by its key — an
// environment variable, a pid — and was given no default: key_not_found, the kind of every read of an absent key,
// never io (the world did not refuse; it holds no such key). key is spelled by the caller, where names the place
// looked in, and hint names the default spelling.
func RaiseKeyNotFound(context, key, where string, hint func() string) (core.Value, error) {
	e := errs.NewKeyNotFoundError(context, key, where)
	e.Hint = hint
	return core.Undefined, e
}
