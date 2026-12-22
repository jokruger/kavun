// Package diag is the diagnostic record: one shape for every failure Kavun reports about a program — it does not
// load, does not parse, does not compile, fails while it runs, or fails a test. The kavun command writes it with
// --json, kavun.Diagnose converts an error into it and kavun.Script.Check answers it; editors and agents read it.
// The package imports nothing of the engine: a consumer of the record needs only this package.
//
// # The record
//
// A record is one JSON object. In JSON Lines (Write, the kavun command's --json) each object is on a line of its
// own and is self-contained: there is no header and no version field. Fields:
//
//	severity   always: "error" (SeverityError). "warning" (SeverityWarning) is reserved; none is emitted.
//	phase      always: "load" (a compiled program refused before it runs: untrusted, incompatible, not bytecode),
//	           "parse", "compile", "run" or "test" (the Phase* constants).
//	kind       always: a stable name of the situation. Every parse error is "syntax"; a compile error has a kind
//	           per situation (shared with the run's kinds where the situation is theirs: "undefined_variable",
//	           "invalid_type", …); a run error its runtime kind ("index_out_of_bounds", "requirement", "user", …);
//	           a load refusal "untrusted", "incompatible", "not_bytecode" or "host_version_unset"; a failing test
//	           check "check_failed", a check that cannot be checked as written "invalid_check".
//	message    always: what happened, without the kind and without advice.
//	hint       advice — what to write or do instead — when there is any; omitted otherwise. Never part of message.
//	file       always: the file the position is in, as the program names it ("(main)" for a kavun.Script whose
//	           file has no name); for a record without a position (a load refusal) the program's file as the caller
//	           named it, or "".
//	line       the 1-based line of the position; omitted when the record has none (a load refusal, a refused
//	           binding declaration, an error the engine answers outside a run's trace).
//	col        the 1-based character column of the position; omitted when unknown (a program decoded from
//	           bytecode keeps no source text, so its run positions have none).
//	end_line,  the position right after the span (exclusive): the offending token of a parse error, the node of a
//	end_col    compile error. Omitted for the other phases.
//	category   run only, always present there: "runtime" (a builtin, member or module refused), "user" (the
//	           script's raise / error(...)), "requirement" (the script's require) or "system" (the VM itself).
//	fatal      run only, always present there: true when the error bypassed every recover() and stopped the VM.
//	trace      run: the frames the error passed through, innermost first; omitted when there are none.
//	payload    run: the payload of the script's own error (raise, error(...), require — category user or
//	           requirement) as JSON, by json.encode's rules (a decimal or a time as a string, an enum element its
//	           name); omitted when there is none or it does not encode (a function, say). A runtime error has none:
//	           its message is its payload.
//	want, got  test, a failing check (kind "check_failed", positioned at the check's comment): the expected and the
//	           actual render of a `// =>` line, the expected and the raised kind of a `// Error:` line (got omitted
//	           when the line raises nothing); omitted otherwise.
//
// A trace frame is an object:
//
//	function   always: the display name of the function holding the position (the file stem for a script's main
//	           body, "anonymous@file:line:col" for an anonymous function).
//	file       the file of the position; omitted when the frame has no position.
//	line       its 1-based line; omitted when the frame has no position.
//	col        its 1-based character column; omitted when unknown.
//	deferred   true when the frame is a defer statement that ran the frame above it; omitted otherwise.
//
// Positions are character columns: each Kavun symbol counts one (an undecodable octet of the source one too),
// whatever its octets — the column an editor shows, not a byte offset. Ends are exclusive.
//
// # Stability
//
// The record changes by additions only: a new optional field, a new phase or a new kind. A consumer ignores what it
// does not know. Anything else — a field removed, renamed or given another meaning — would be a new format with a
// name of its own, never a change of this one.
package diag

import (
	"bytes"
	"encoding/json"
	"io"
)

// The severities. Only SeverityError is emitted today.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// The phases a diagnostic is reported in.
const (
	PhaseLoad    = "load"
	PhaseParse   = "parse"
	PhaseCompile = "compile"
	PhaseRun     = "run"
	PhaseTest    = "test"
)

// Diagnostic is one reported failure (see the package documentation for each field's meaning and presence). In JSON,
// Category and Fatal are written for a record of PhaseRun, always, and for no other phase.
type Diagnostic struct {
	Severity string          `json:"severity"`
	Phase    string          `json:"phase"`
	Kind     string          `json:"kind"`
	Message  string          `json:"message"`
	Hint     string          `json:"hint,omitempty"`
	File     string          `json:"file"`
	Line     int             `json:"line,omitempty"`
	Col      int             `json:"col,omitempty"`
	EndLine  int             `json:"end_line,omitempty"`
	EndCol   int             `json:"end_col,omitempty"`
	Category string          `json:"category,omitempty"`
	Fatal    bool            `json:"fatal,omitempty"`
	Trace    []Frame         `json:"trace,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Want     string          `json:"want,omitempty"`
	Got      string          `json:"got,omitempty"`
}

// Frame is one frame of a run diagnostic's trace.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
	Deferred bool   `json:"deferred,omitempty"`
}

// record is a Diagnostic as JSON writes it, in the schema's order: Category and Fatal are pointers, set for a run
// record only.
type record struct {
	Severity string          `json:"severity"`
	Phase    string          `json:"phase"`
	Kind     string          `json:"kind"`
	Message  string          `json:"message"`
	Hint     string          `json:"hint,omitempty"`
	File     string          `json:"file"`
	Line     int             `json:"line,omitempty"`
	Col      int             `json:"col,omitempty"`
	EndLine  int             `json:"end_line,omitempty"`
	EndCol   int             `json:"end_col,omitempty"`
	Category *string         `json:"category,omitempty"`
	Fatal    *bool           `json:"fatal,omitempty"`
	Trace    []Frame         `json:"trace,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Want     string          `json:"want,omitempty"`
	Got      string          `json:"got,omitempty"`
}

// MarshalJSON writes d as the record: category and fatal present exactly when d is of PhaseRun. Its own text is not
// HTML-escaped, but encoding/json escapes <, > and & again in what a Marshaler answers when the caller is
// json.Marshal or an Encoder with HTML escaping on (the default); Write writes the text as it is.
func (d Diagnostic) MarshalJSON() ([]byte, error) {
	r := record{
		Severity: d.Severity, Phase: d.Phase, Kind: d.Kind, Message: d.Message, Hint: d.Hint,
		File: d.File, Line: d.Line, Col: d.Col, EndLine: d.EndLine, EndCol: d.EndCol,
		Trace: d.Trace, Payload: d.Payload, Want: d.Want, Got: d.Got,
	}
	if d.Phase == PhaseRun {
		r.Category, r.Fatal = &d.Category, &d.Fatal
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Write writes ds to w as JSON Lines: each record one compact object on a line of its own, in order, its text as it
// is (no HTML escaping of <, > and &).
func Write(w io.Writer, ds ...Diagnostic) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, d := range ds {
		if err := enc.Encode(d); err != nil {
			return err
		}
	}
	return nil
}
