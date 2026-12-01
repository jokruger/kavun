// Package errs defines the structured error type used throughout the Kavun runtime.
//
// Severity policy (encoded as the Recoverable bool flag):
//   - Recoverable (Recoverable=true): ordinary script-level mistakes (wrong types, bad indexing, division by zero,
//     missing methods, etc). Visible to deferred recover().
//   - Fatal (Recoverable=false, the zero value for safety): VM/host invariant violation (resource exhaustion,
//     internal logic errors, host-side setup mistakes). Bypasses recover; the VM stops and the error escapes to
//     the host.
package errs

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jokruger/kavun/fspec"
)

const (
	// Recoverable kinds.
	KindDivisionByZero        = "division_by_zero"
	KindInvalidArgumentType   = "invalid_argument_type"
	KindIndexOutOfBounds      = "index_out_of_bounds"
	KindWrongNumArguments     = "wrong_num_arguments"
	KindNotAccessible         = "not_accessible"
	KindNotAssignable         = "not_assignable"
	KindNotCallable           = "not_callable"
	KindNotIterable           = "not_iterable"
	KindNotAppendable         = "not_appendable"
	KindNotDeletable          = "not_deletable"
	KindNotSliceable          = "not_sliceable"
	KindNotMutable            = "not_mutable"
	KindInvalidIndexType      = "invalid_index_type"
	KindInvalidSelector       = "invalid_selector"
	KindInvalidUnaryOperator  = "invalid_unary_operator"
	KindInvalidBinaryOperator = "invalid_binary_operator"
	KindInvalidMethod         = "invalid_method"
	KindUnsupportedFormatSpec = "unsupported_format_spec"
	KindNotImplemented        = "not_implemented"
	KindConversion            = "conversion"
	KindInvalidValue          = "invalid_value"
	KindModuleNotFound        = "module_not_found"
	KindModuleNotAllowed      = "module_not_allowed"
	KindUndefinedVariable     = "undefined_variable"
	KindJSONEncoding          = "json_encoding"
	KindJSONDecoding          = "json_decoding"
	KindBinaryEncoding        = "binary_encoding"
	KindFormatting            = "formatting"
	KindInvalidUnpackType     = "invalid_unpack_type"
	KindRequirement           = "requirement"
	KindIO                    = "io"

	// Fatal kinds. Fatal is for "the VM cannot continue" only: a limit the script's own arguments drove is
	// recoverable (invalid_value), because the script could have asked for less.
	KindStackOverflow = "stack_overflow"
	KindInternal      = "internal"
	KindHost          = "host"
)

// Category is where an error came from. It is independent of severity: a recoverable error may come from any
// category except System, and a fatal error is always System (or a script's own error(x, true)).
//
// One kind, one category — the same rule the Recoverable flag follows. Every constructor in this package sets it;
// the zero value is Runtime, which is the right answer for the bulk of them.
type Category uint8

const (
	// CategoryRuntime — a builtin, a member function or a stdlib module refused what the script asked of it.
	CategoryRuntime Category = iota
	// CategoryUser — the script's own error(...) / raise(...).
	CategoryUser
	// CategoryRequirement — the script's own require(...) input check.
	CategoryRequirement
	// CategorySystem — the VM itself cannot continue. Always fatal, so a script can never hold one.
	CategorySystem
)

func (c Category) String() string {
	switch c {
	case CategoryUser:
		return "user"
	case CategoryRequirement:
		return "requirement"
	case CategorySystem:
		return "system"
	default:
		return "runtime"
	}
}

var (
	ErrDivisionByZero        = &Error{Kind: KindDivisionByZero, Recoverable: true}
	ErrInvalidArgumentType   = &Error{Kind: KindInvalidArgumentType, Recoverable: true}
	ErrUnsupportedFormatSpec = &Error{Kind: KindUnsupportedFormatSpec, Recoverable: true}
	ErrStackOverflow         = &Error{Kind: KindStackOverflow}
)

// Error is the structured runtime error used across the Kavun runtime.
// Construction MUST go through one of the constructors in this package so that Kind and Recoverable stay consistent
// for a given Kind. Constructing *Error literals directly is supported but discouraged; the convention is
// "one Kind, one severity". The zero value is a *fatal* error (Recoverable=false): this default biases unfamiliar /
// hand-constructed errors toward stopping the VM rather than silently being swallowed by recover().
type Error struct {
	Message     string   // human-readable detail
	Kind        string   // stable machine-readable tag (e.g. "division_by_zero")
	Category    Category // where the error came from; one kind, one category
	Recoverable bool     // if true, visible to deferred recover(); if false, bypasses recover and stops the VM
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Kind
	}
	return e.Kind + ": " + e.Message
}

// IsFatal reports whether the error should bypass recover() and stop the VM.
func (e *Error) IsFatal() bool {
	return !e.Recoverable
}

// IsRecoverable reports whether the error is visible to deferred recover().
func (e *Error) IsRecoverable() bool {
	return e.Recoverable
}

// Is matches by Kind so that errors.Is(err, sentinel) keeps working when callers compare against package-level sentinel
// values.
func (e *Error) Is(target error) bool {
	o, ok := target.(*Error)
	if !ok {
		return false
	}
	return o.Kind == e.Kind
}

// IsCritical reports whether err should bypass deferred recover() and stop the VM.
// Errors that do not implement *Error default to fatal.
func IsCritical(err error) bool {
	if err == nil {
		return false
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return !e.Recoverable
	}
	return true
}

// AsError extracts a *Error from any wrapped error chain. Returns nil if no *Error is present.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return nil
}

// NewRecoverableError constructs a recoverable error with the given kind tag.
// Use from third-party builtins/types when no specific helper applies.
func NewRecoverableError(kind, message string) *Error {
	return &Error{
		Message:     message,
		Kind:        kind,
		Recoverable: true,
	}
}

// NewFatalError constructs a fatal (VM-stopping) error with the given kind tag.
func NewFatalError(kind, message string) *Error {
	return &Error{
		Message: message,
		Kind:    kind,
	}
}

func NewDivisionByZeroError() *Error {
	return &Error{
		Kind:        KindDivisionByZero,
		Recoverable: true,
		Message:     "division by zero",
	}
}

func NewStackOverflowError(context string) *Error {
	return &Error{
		Kind:     KindStackOverflow,
		Category: CategorySystem,
		Message:  context,
	}
}

func NewInternalError(context string) *Error {
	return &Error{
		Kind:     KindInternal,
		Category: CategorySystem,
		Message:  context,
	}
}

func NewHostError(context string) *Error {
	return &Error{
		Kind:     KindHost,
		Category: CategorySystem,
		Message:  context,
	}
}

func NewInvalidArgumentTypeError(context string, name string, expected string, got string) *Error {
	// the position slot names a specific argument ("first", "count"); a caller that has no specific
	// position passes "argument"/"arguments", which must not double the word in the rendered message
	pos := "argument " + name
	if name == "argument" || name == "arguments" {
		pos = name
	}
	return &Error{
		Kind:        KindInvalidArgumentType,
		Recoverable: true,
		Message:     fmt.Sprintf("(%s) %s expects type %s, got %s", context, pos, expected, got),
	}
}

func NewIndexOutOfBoundsError(context string, idx int, size int) *Error {
	return &Error{
		Kind:        KindIndexOutOfBounds,
		Recoverable: true,
		Message:     fmt.Sprintf("(%s) %d out of range [0, %d]", context, idx, size),
	}
}

func NewInvalidUnpackTypeError(gotType string) *Error {
	return &Error{
		Kind:        KindInvalidUnpackType,
		Recoverable: true,
		Message:     fmt.Sprintf("cannot destructure value of type %s, expected array, dict, record, or module", gotType),
	}
}

// NewWrongNumArgumentsError is the wrong_num_arguments error "(context) expected <expected>, got <got>": both
// halves are spelled by the caller, which is core.ArgCountError only — every native callable ("(join) expected
// ([sep]), got 2 arguments") and the VM's script-function paths ("(f) expected (a, b, ...rest), got 1
// argument").
// TestArgCountSingleSource pins that nothing else calls it.
func NewWrongNumArgumentsError(context string, expected string, got string) *Error {
	return &Error{
		Kind:        KindWrongNumArguments,
		Recoverable: true,
		Message:     fmt.Sprintf("(%s) expected %s, got %s", context, expected, got),
	}
}

func NewNotAccessibleError(valType string) *Error {
	return &Error{
		Kind:        KindNotAccessible,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s does not support indexing or field access", valType),
	}
}

func NewNotAssignableError(valType string) *Error {
	return &Error{
		Kind:        KindNotAssignable,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s does not support assignment via indexing or field access", valType),
	}
}

func NewNotCallableError(valType string) *Error {
	return &Error{
		Kind:        KindNotCallable,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s is not callable", valType),
	}
}

func NewNotIterableError(valType string) *Error {
	return &Error{
		Kind:        KindNotIterable,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s is not iterable", valType),
	}
}

func NewNotAppendableError(valType string) *Error {
	return &Error{
		Kind:        KindNotAppendable,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s does not support append", valType),
	}
}

// NewNotMutableError is THE refusal when a mutating member meets an immutable receiver — one kind for the one
// cause, whatever the verb, so a script catches "I mutated a frozen value" with a single kind test. The
// assignment statement keeps not_assignable (that kind also covers types with no index assignment at all), and
// not_appendable/not_deletable stay as TYPE-level refusals (a type that supports neither form).
func NewNotMutableError(member, valType string) *Error {
	return &Error{
		Kind:        KindNotMutable,
		Recoverable: true,
		Message:     fmt.Sprintf("(%s) type %s is immutable", member, valType),
	}
}

func NewNotDeletableError(valType string) *Error {
	return &Error{
		Kind:        KindNotDeletable,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s does not support delete", valType),
	}
}

func NewNotSliceableError(valType string) *Error {
	return &Error{
		Kind:        KindNotSliceable,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s does not support slicing", valType),
	}
}

func NewSliceStepZeroError() *Error {
	return &Error{
		Kind:        KindNotSliceable,
		Recoverable: true,
		Message:     "step cannot be zero",
	}
}

func NewInvalidIndexTypeError(context string, expected string, got string) *Error {
	return &Error{
		Kind:        KindInvalidIndexType,
		Recoverable: true,
		Message:     fmt.Sprintf("(%s) expected %s, got %s", context, expected, got),
	}
}

func NewInvalidSelectorError(valType string, sel string) *Error {
	return &Error{
		Kind:        KindInvalidSelector,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s has no property %s", valType, sel),
	}
}

func NewNotImplementedError(feature string) *Error {
	return &Error{
		Kind:        KindNotImplemented,
		Recoverable: true,
		Message:     feature,
	}
}

func NewInvalidUnaryOperatorError(op string, valType string) *Error {
	return &Error{
		Kind:        KindInvalidUnaryOperator,
		Recoverable: true,
		Message:     fmt.Sprintf("%s %s", op, valType),
	}
}

func NewInvalidBinaryOperatorError(op string, left string, right string) *Error {
	return &Error{
		Kind:        KindInvalidBinaryOperator,
		Recoverable: true,
		Message:     fmt.Sprintf("%s %s %s", left, op, right),
	}
}

func NewInvalidMethodError(method string, valType string) *Error {
	return &Error{
		Kind:        KindInvalidMethod,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s has no method %s", valType, method),
	}
}

func NewUnsupportedFormatSpec(valType string, spec fspec.FormatSpec) *Error {
	return &Error{
		Kind:        KindUnsupportedFormatSpec,
		Recoverable: true,
		Message:     fmt.Sprintf("type %s does not support format spec %q", valType, spec.String()),
	}
}

// FromFormatSpecError is the SINGLE translation point for the fspec parser's Go errors. A malformed format spec
// is a bad argument the script can catch, not a VM stop — and a raw fspec error travelling further would be read
// as fatal by IsCritical, because it is not an *Error.
func FromFormatSpecError(context string, err error) *Error {
	msg := err.Error()
	// fspec labels its own errors: the spec parser with "fspec: " (a Go package name, meaningless to a script)
	// and the template parser with "format: " (which is already the context) — and a nested spec inside a
	// template carries both. Strip whichever are there rather than doubling up.
	for {
		trimmed := strings.TrimPrefix(strings.TrimPrefix(msg, context+": "), "fspec: ")
		if trimmed == msg {
			break
		}
		msg = trimmed
	}
	return &Error{
		Kind:        KindUnsupportedFormatSpec,
		Recoverable: true,
		Message:     "(" + context + ") " + msg,
	}
}

// NewUnsupportedFormatSpecMsg constructs an unsupported_format_spec error from a hand-written explanation, for the
// cases where the spec is well-formed but the combination it asks for is not supported by the receiver.
func NewUnsupportedFormatSpecMsg(detail string) *Error {
	return &Error{
		Kind:        KindUnsupportedFormatSpec,
		Recoverable: true,
		Message:     detail,
	}
}

func NewConversionError(from string, to string, detail string) *Error {
	msg := fmt.Sprintf("cannot convert %s to %s", from, to)
	if detail != "" {
		msg += ": " + detail
	}
	return &Error{Kind: KindConversion, Recoverable: true, Message: msg}
}

// NewIOError translates a Go error from the world — a file, a directory, an environment variable, a process —
// into a recoverable error of kind "io". context is the operation as the script spells it ("os.chmod").
func NewIOError(context string, err error) *Error {
	return &Error{
		Kind:        KindIO,
		Recoverable: true,
		Message:     "(" + context + ") " + err.Error(),
	}
}

// NewRequirementError constructs the error the require() builtin raises. The script-visible payload is the value
// require was given, carried on the Kavun error value; this Message is the rendering used for host text.
func NewRequirementError(detail string) *Error {
	return &Error{
		Kind:        KindRequirement,
		Category:    CategoryRequirement,
		Recoverable: true,
		Message:     detail,
	}
}

func NewInvalidValueError(detail string) *Error {
	return &Error{Kind: KindInvalidValue, Recoverable: true, Message: detail}
}

func NewModuleNotFoundError(name string, path string) *Error {
	return &Error{
		Kind:        KindModuleNotFound,
		Recoverable: true,
		Message:     fmt.Sprintf("module '%s' not found at: %s", name, path),
	}
}

// NewModuleNotAllowedError is the VM's refusal of a builtin module the host did not grant (VM.SetAllowedModules).
func NewModuleNotAllowedError(name string) *Error {
	return &Error{
		Kind:        KindModuleNotAllowed,
		Recoverable: true,
		Message:     fmt.Sprintf("module '%s' is not allowed", name),
	}
}

func NewUndefinedVariableError(name string) *Error {
	return &Error{
		Kind:        KindUndefinedVariable,
		Recoverable: true,
		Message:     fmt.Sprintf("'%s' is not defined", name),
	}
}

func NewJSONEncodingError(context string) *Error {
	return &Error{
		Kind:        KindJSONEncoding,
		Recoverable: true,
		Message:     context,
	}
}

// NewJSONDecodingError is the single translation point for the JSON decoder's Go errors.
func NewJSONDecodingError(detail string) *Error {
	return &Error{
		Kind:        KindJSONDecoding,
		Recoverable: true,
		Message:     detail,
	}
}

func NewNoJSONEncodingError(valType string) *Error {
	return NewJSONEncodingError(fmt.Sprintf("value type %s does not support JSON encoding", valType))
}

func NewBinaryEncodingError(context string) *Error {
	return &Error{
		Kind:        KindBinaryEncoding,
		Recoverable: true,
		Message:     context,
	}
}

func NewNoBinaryEncodingError(valType string) *Error {
	return NewBinaryEncodingError(fmt.Sprintf("value type %s does not support binary encoding", valType))
}

func NewFormattingError(context string) *Error {
	return &Error{
		Kind:        KindFormatting,
		Recoverable: true,
		Message:     context,
	}
}

func NewNoFormattingError(valType string) *Error {
	return NewFormattingError(fmt.Sprintf("value type %s does not support formatting", valType))
}
