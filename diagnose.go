package kavun

import (
	"encoding/json"
	"errors"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// Diagnose converts err into the diagnostic record (package diag): a parse error (a parser.ErrorList reports its
// first error only), a compile error (*compiler.CompilerError), a run error (*vm.RuntimeError: its trace, category,
// severity and, for the script's own errors, the payload as JSON) or a compiled program's load refusal (vm's
// ErrUntrusted, ErrIncompatible, ErrNotBytecode, ErrHostVersionUnset: phase load, no position — the caller knows the
// file; an incompatible program has the hint to recompile it from its source). A bare *errs.Error — one the engine
// answers outside a run's trace, such as Compiled.RunContext's internal error for a contained panic — is a run
// record of its kind, category, severity, message and hint, with no position. err may wrap any of them. Any other
// error answers nil: it is no diagnostic of the program (a host's own error, an unreadable file, an *ExitError —
// os.exit ended the run, which is no failure), and the caller reports it as it reports such errors.
//
// The answer holds one record today; a slice, so that a report of several errors or warnings fits it unchanged.
func Diagnose(err error) []diag.Diagnostic {
	if err == nil {
		return nil
	}
	var (
		list  parser.ErrorList
		pe    *parser.Error
		pv    parser.Error
		ce    *compiler.CompilerError
		re    *vm.RuntimeError
		found bool
		d     diag.Diagnostic
	)
	switch {
	case errors.As(err, &re):
		d, found = runDiagnostic(re), true
	case errors.As(err, &ce):
		d, found = compileDiagnostic(ce), true
	case errors.As(err, &list):
		if len(list) > 0 && list[0] != nil {
			d, found = parseDiagnostic(list[0]), true
		}
	case errors.As(err, &pe):
		d, found = parseDiagnostic(pe), true
	case errors.As(err, &pv):
		d, found = parseDiagnostic(&pv), true
	default:
		d, found = loadDiagnostic(err)
		if !found {
			d, found = bareDiagnostic(err)
		}
	}
	if !found {
		return nil
	}
	return []diag.Diagnostic{d}
}

// parseDiagnostic is the record of a parse error: kind syntax, the offending token's span.
func parseDiagnostic(e *parser.Error) diag.Diagnostic {
	d := diag.Diagnostic{
		Severity: diag.SeverityError,
		Phase:    diag.PhaseParse,
		Kind:     e.Kind(),
		Message:  e.Msg,
		Hint:     e.Hint,
	}
	setSpan(&d, e.Pos, e.End)
	return d
}

// compileDiagnostic is the record of a compile error: its kind, the node's span.
func compileDiagnostic(e *compiler.CompilerError) diag.Diagnostic {
	d := diag.Diagnostic{
		Severity: diag.SeverityError,
		Phase:    diag.PhaseCompile,
		Kind:     e.Kind,
		Message:  e.Err.Error(),
		Hint:     e.Hint,
	}
	setSpan(&d, e.Pos(), e.End())
	return d
}

// setSpan sets d's position to pos and, when end is a valid position of the same file, its end to end.
func setSpan(d *diag.Diagnostic, pos, end ast.SourceFilePos) {
	d.File, d.Line, d.Col = pos.Filename, pos.Line, pos.Column
	if end.IsValid() && end.Filename == pos.Filename {
		d.EndLine, d.EndCol = end.Line, end.Column
	}
}

// runDiagnostic is the record of a run error: the innermost frame's position, the trace, the category and severity,
// and the payload of the script's own error when it encodes to JSON. An error that carried no kind is internal.
func runDiagnostic(e *vm.RuntimeError) diag.Diagnostic {
	d := diag.Diagnostic{
		Severity: diag.SeverityError,
		Phase:    diag.PhaseRun,
		Kind:     e.Kind,
		Message:  e.Message,
		Hint:     e.Hint(),
		Category: e.Category.String(),
		Fatal:    e.Fatal,
	}
	if d.Kind == "" {
		d.Kind = errs.KindInternal
	}
	for _, f := range e.Trace {
		d.Trace = append(d.Trace, diag.Frame{
			Function: f.Function,
			File:     f.Pos.Filename,
			Line:     f.Pos.Line,
			Col:      f.Pos.Column,
			Deferred: f.Deferred,
		})
	}
	if len(e.Trace) > 0 {
		p := e.Trace[0].Pos
		d.File, d.Line, d.Col = p.Filename, p.Line, p.Column
	}
	if e.Category == errs.CategoryUser || e.Category == errs.CategoryRequirement {
		d.Payload = payloadJSON(e.Payload)
	}
	return d
}

// payloadJSON answers v encoded as json.encode encodes it, or nil when v is undefined (no payload) or does not
// encode.
func payloadJSON(v core.Value) json.RawMessage {
	if v.Type == value.Undefined {
		return nil
	}
	b, err := core.EncodeJSONChecked(nil, v)
	if err != nil || !json.Valid(b) {
		return nil
	}
	return b
}

// loadDiagnostic is the record of a compiled program's load refusal, when err is one: phase load, the kind of its
// sentinel, no position.
func loadDiagnostic(err error) (diag.Diagnostic, bool) {
	var kind string
	switch {
	case errors.Is(err, vm.ErrUntrusted):
		kind = errs.KindUntrusted
	case errors.Is(err, vm.ErrIncompatible):
		kind = errs.KindIncompatible
	case errors.Is(err, vm.ErrHostVersionUnset):
		kind = errs.KindHostVersionUnset
	case errors.Is(err, vm.ErrNotBytecode):
		kind = errs.KindNotBytecode
	default:
		return diag.Diagnostic{}, false
	}
	d := diag.Diagnostic{
		Severity: diag.SeverityError,
		Phase:    diag.PhaseLoad,
		Kind:     kind,
		Message:  err.Error(),
	}
	if kind == errs.KindIncompatible {
		d.Hint = recompileHint
	}
	return d, true
}

// recompileHint is the hint of an incompatible compiled program: the engine (or the host) it was compiled for is
// not this one, and compiling the source again with this one makes a program it runs.
const recompileHint = "recompile it from its source"

// bareDiagnostic is the run record of err when it is (or wraps) an *errs.Error that no run error carries: its kind
// (internal when it has none), category, severity, message and hint; no position and no trace.
func bareDiagnostic(err error) (diag.Diagnostic, bool) {
	e := errs.AsError(err)
	if e == nil {
		return diag.Diagnostic{}, false
	}
	d := diag.Diagnostic{
		Severity: diag.SeverityError,
		Phase:    diag.PhaseRun,
		Kind:     e.Kind,
		Message:  e.Message,
		Category: e.Category.String(),
		Fatal:    e.IsFatal(),
	}
	if d.Kind == "" {
		d.Kind = errs.KindInternal
	}
	if e.Hint != nil {
		d.Hint = safeHint(e.Hint)
	}
	return d, true
}

// safeHint answers h(), or "" when it panics: a hint is advice, never a failure.
func safeHint(h func() string) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	return h()
}
