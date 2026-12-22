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
	"unicode/utf8"

	"github.com/jokruger/kavun/fspec"
)

const (
	// Recoverable kinds.
	KindDivisionByZero        = "division_by_zero"
	KindInvalidArgumentType   = "invalid_argument_type"
	KindInvalidType           = "invalid_type"
	KindIndexOutOfBounds      = "index_out_of_bounds"
	KindKeyNotFound           = "key_not_found"
	KindNotFound              = "not_found"
	KindWrongNumArguments     = "wrong_num_arguments"
	KindNotAccessible         = "not_accessible"
	KindNotAssignable         = "not_assignable"
	KindNotCallable           = "not_callable"
	KindNotIterable           = "not_iterable"
	KindNotAppendable         = "not_appendable"
	KindNotDeletable          = "not_deletable"
	KindNotSliceable          = "not_sliceable"
	KindNotMutable            = "not_mutable"
	KindNotResizable          = "not_resizable"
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
	KindUnpackCount           = "unpack_count"
	KindRequirement           = "requirement"
	KindIO                    = "io"

	// Fatal kinds. Fatal is for "the VM cannot continue" only: a limit the script's own arguments drove is
	// recoverable (invalid_value), because the script could have asked for less. The host's budgets are fatal
	// (stack_overflow, memory_limit): a recoverable refusal would let a script probe the host's limit.
	KindStackOverflow = "stack_overflow"
	KindMemoryLimit   = "memory_limit"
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

	// Hint answers advice for the script's author — what to write instead — or nil when there is none. It is called
	// only when a hint is asked for (vm.RuntimeError.Hint), never at the raise, and travels with the error to the
	// host, through recover() and a re-raise included. The closure captures COPIES (a name, a type name, one
	// value) and never a member's args slice, which is a slice of the VM stack reused after the call returns; it
	// runs no script code and has no side effects. It may answer "" (no hint after all); a panic inside it is
	// contained by the caller and also reads as no hint. Error() never includes it, and it takes no part in Is.
	Hint func() string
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
		Message:     CapMessage(message),
		Kind:        kind,
		Recoverable: true,
	}
}

// NewFatalError constructs a fatal (VM-stopping) error with the given kind tag.
func NewFatalError(kind, message string) *Error {
	return &Error{
		Message: CapMessage(message),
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
		Message:  CapMessage(context),
	}
}

// NewMemoryLimitError is the run's memory budget exhausted (vm.Limits.MaxMemory): what the run holds, or one request
// it made, would pass the limit. Fatal, category system, like stack_overflow.
func NewMemoryLimitError(context string) *Error {
	return &Error{
		Kind:     KindMemoryLimit,
		Category: CategorySystem,
		Message:  CapMessage(context),
	}
}

func NewInternalError(context string) *Error {
	return &Error{
		Kind:     KindInternal,
		Category: CategorySystem,
		Message:  CapMessage(context),
	}
}

func NewHostError(context string) *Error {
	return &Error{
		Kind:     KindHost,
		Category: CategorySystem,
		Message:  CapMessage(context),
	}
}

func NewInvalidArgumentTypeError(context string, name string, expected string, got string) *Error {
	// the position slot names a specific argument ("n", "count"); a caller that has no specific
	// position passes "argument"/"arguments", which must not double the word in the rendered message
	pos := "argument " + name
	if name == "argument" || name == "arguments" {
		pos = name
	}
	return &Error{
		Kind:        KindInvalidArgumentType,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) %s expects type %s, got %s", context, pos, expected, got)),
	}
}

// NewParameterTypeError is the refusal of an argument by a script function's typed parameter named name:
// "(pad) argument width expects type int, got string" — the name always written, even when it is "argument".
func NewParameterTypeError(context string, name string, expected string, got string) *Error {
	return &Error{
		Kind:        KindInvalidArgumentType,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) argument %s expects type %s, got %s", context, name, expected, got)),
	}
}

// NewInvalidTypeError is the refusal of a store into a declared slot that is no parameter: a variable — slot "",
// "(n) expects type int, got string" — or a function's result — slot "result", "(pad) result expects type string,
// got int". context is the variable's or the function's name, expected the declared type as written, got the
// stored value's type. A refused argument is invalid_argument_type (NewInvalidArgumentTypeError), as a native's.
func NewInvalidTypeError(context string, slot string, expected string, got string) *Error {
	if slot != "" {
		slot += " "
	}
	return &Error{
		Kind:        KindInvalidType,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) %sexpects type %s, got %s", context, slot, expected, got)),
	}
}

// NewTypedRestError is the refusal of a typed rest target whose part is no array (invalid_type): "(tail) a typed
// rest takes the elements of an array, got string".
func NewTypedRestError(name string, got string) *Error {
	return &Error{
		Kind:        KindInvalidType,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) a typed rest takes the elements of an array, got %s", name, got)),
	}
}

func NewIndexOutOfBoundsError(context string, idx int, size int) *Error {
	return &Error{
		Kind:        KindIndexOutOfBounds,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) %d out of range [0, %d]", context, idx, size)),
	}
}

// NewKeyNotFoundError is the key_not_found error "(context) <key> not found in <type>": a strict read of a key or
// a field the receiver does not hold. key is spelled by the caller (core.MissError, the one builder of a miss).
func NewKeyNotFoundError(context string, key string, valType string) *Error {
	return &Error{
		Kind:        KindKeyNotFound,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) %s not found in %s", context, key, valType)),
	}
}

// NewInvalidUnpackTypeError is the invalid_unpack_type error of a destructuring whose value has neither positions
// nor names.
func NewInvalidUnpackTypeError(gotType string) *Error {
	return &Error{
		Kind:        KindInvalidUnpackType,
		Recoverable: true,
		Message: fmt.Sprintf("cannot destructure value of type %s, expected a value with positions "+
			"(array, string, bytes, runes, range) or names (dict, record, module)", gotType),
	}
}

// NewInvalidUnpackTargetError is the invalid_unpack_type error of a target form the value cannot answer: a named
// rest target on a module. detail is spelled by the caller.
func NewInvalidUnpackTargetError(detail string) *Error {
	return &Error{
		Kind:        KindInvalidUnpackType,
		Recoverable: true,
		Message:     CapMessage(detail),
	}
}

// NewUnpackCountError is the unpack_count error "(unpack) expected <expected>, got <got>": a destructuring by
// position whose value holds more or fewer positions than the target list takes. Both halves are spelled by the
// caller (core.Unpack).
func NewUnpackCountError(expected string, got string) *Error {
	return &Error{
		Kind:        KindUnpackCount,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(unpack) expected %s, got %s", expected, got)),
	}
}

// NewResultCountError is the unpack_count error "(fn) expected <k> results, got <got>" of a function that declares k
// unnamed or named results (k ≥ 2) and answered another count: a spread `return xs...` whose array holds more or fewer
// elements ("array of length 3"), or the end of the body of a function whose results are unnamed. got is spelled by
// the caller.
func NewResultCountError(fn string, k int, got string) *Error {
	return &Error{
		Kind:        KindUnpackCount,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) expected %d results, got %s", fn, k, got)),
	}
}

// NewResultSpreadError is the invalid_unpack_type error of a spread `return xs...` whose value is not an array: the
// spread of a return, as a call's, takes an array. k is the count of declared results, 0 when none is declared.
func NewResultSpreadError(fn string, k int, gotType string) *Error {
	msg := fmt.Sprintf("(%s) expected %d results, got %s: return xs... spreads an array", fn, k, gotType)
	if k == 0 {
		msg = fmt.Sprintf("(%s) return xs... spreads an array, got %s", fn, gotType)
	}
	return &Error{
		Kind:        KindInvalidUnpackType,
		Recoverable: true,
		Message:     CapMessage(msg),
	}
}

// NewMultiWriteCountError is the unpack_count error "(multi-write) expected <keys>, got <got>" of a multi-write
// x[k1, …, kn] = v whose value holds more or fewer positions than the key list names parts: the count of a
// multi-write is exact, as a destructuring's is. got is spelled by the caller ("array of length 3").
func NewMultiWriteCountError(keys int64, got string) *Error {
	what := "values"
	if keys == 1 {
		what = "value"
	}
	return &Error{
		Kind:        KindUnpackCount,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(multi-write) expected %d %s, got %s", keys, what, got)),
	}
}

// NewMultiWriteValueError is the invalid_unpack_type error of a multi-write x[k1, …, kn] = v whose value has no
// positions: the value is unpacked by position, never broadcast to every part (keyed false), and a keyed value (a
// dict, a record, a module) is not copied by name (keyed true).
func NewMultiWriteValueError(gotType string, keyed bool) *Error {
	msg := fmt.Sprintf("(multi-write) cannot unpack %s into the parts: the value must have positions "+
		"(array, string, bytes, runes, range), one per key; one value is never written to every part", gotType)
	if keyed {
		msg = fmt.Sprintf("(multi-write) cannot unpack %s into the parts: the value is unpacked by position "+
			"(array, string, bytes, runes, range), one per key; a keyed value is not copied by name", gotType)
	}
	return &Error{
		Kind:        KindInvalidUnpackType,
		Recoverable: true,
		Message:     CapMessage(msg),
	}
}

// NewWrongNumArgumentsError is the wrong_num_arguments error "(context) expected <expected>, got <got>": both
// halves are spelled by the caller, which is core.ArgCountError only — every native callable ("(join) expected
// ([sep]), got (string, string)") and the VM's script-function paths ("(f) expected (a, b, ...rest), got
// (int)").
// TestArgCountSingleSource pins that nothing else calls it.
func NewWrongNumArgumentsError(context string, expected string, got string) *Error {
	return &Error{
		Kind:        KindWrongNumArguments,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) expected %s, got %s", context, expected, got)),
	}
}

// NewNotAccessibleError is the not_accessible error of x[k] on a value that has no parts to index.
func NewNotAccessibleError(valType string) *Error {
	return &Error{
		Kind:        KindNotAccessible,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support indexing", valType)),
	}
}

// NewNoSubsetError is the not_accessible error of the subset access x@(k1, k2) on a value that cannot be rebuilt
// from its parts.
func NewNoSubsetError(valType string) *Error {
	return &Error{
		Kind:        KindNotAccessible,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support the subset access x@(k1, k2)", valType)),
	}
}

// NewNoMultiWriteError is the not_assignable error of a multi-write on a value whose type takes single writes but
// no all-or-nothing multi-write: form is the spelling refused ("x[k1, k2] = v", "x.(a, b) = v").
func NewNoMultiWriteError(valType string, form string) *Error {
	return &Error{
		Kind:        KindNotAssignable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support the multi-write %s", valType, form)),
	}
}

func NewNotAssignableError(valType string) *Error {
	return &Error{
		Kind:        KindNotAssignable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support assignment via indexing or field access", valType)),
	}
}

func NewNotCallableError(valType string) *Error {
	return &Error{
		Kind:        KindNotCallable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s is not callable", valType)),
	}
}

func NewNotIterableError(valType string) *Error {
	return &Error{
		Kind:        KindNotIterable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s is not iterable", valType)),
	}
}

// NewNotAppendableError is the refusal of a type with no concat (the Append hook): reached only by host code
// calling Value.Append, so it names the operation, not a script member.
func NewNotAppendableError(valType string) *Error {
	return &Error{
		Kind:        KindNotAppendable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support concatenation", valType)),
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
		Message:     CapMessage(fmt.Sprintf("(%s) type %s is immutable", member, valType)),
	}
}

// NewNotResizableError is THE refusal when a member that can change its receiver's length meets a view
// (slice_view, a chunk_view chunk): a view is a window with a fixed position and length onto its source's
// storage. Decided by member, not by what the call would do — the twin refuses even when this call would keep the
// length. A frozen view raises not_mutable first.
func NewNotResizableError(member string) *Error {
	return &Error{
		Kind:        KindNotResizable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) a view has a fixed length", member)),
	}
}

func NewNotDeletableError(valType string) *Error {
	return &Error{
		Kind:        KindNotDeletable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support delete", valType)),
	}
}

func NewNotSliceableError(valType string) *Error {
	return &Error{
		Kind:        KindNotSliceable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support slicing", valType)),
	}
}

// NewSliceBoundError is the index_out_of_bounds error of a strict slice "(context) detail": a bound outside the
// positions the sequence has, or two bounds against the step's direction. detail is spelled by seq.ResolveSlice,
// the one resolver of slice bounds.
func NewSliceBoundError(context string, detail string) *Error {
	return &Error{
		Kind:        KindIndexOutOfBounds,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("(%s) %s", context, detail)),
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
		Message:     CapMessage(fmt.Sprintf("(%s) expected %s, got %s", context, expected, got)),
	}
}

func NewInvalidSelectorError(valType string, sel string) *Error {
	return &Error{
		Kind:        KindInvalidSelector,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s has no property %s", valType, sel)),
	}
}

func NewNotImplementedError(feature string) *Error {
	return &Error{
		Kind:        KindNotImplemented,
		Recoverable: true,
		Message:     CapMessage(feature),
	}
}

func NewInvalidUnaryOperatorError(op string, valType string) *Error {
	return &Error{
		Kind:        KindInvalidUnaryOperator,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("%s %s", op, valType)),
	}
}

func NewInvalidBinaryOperatorError(op string, left string, right string) *Error {
	return &Error{
		Kind:        KindInvalidBinaryOperator,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("%s %s %s", left, op, right)),
	}
}

func NewInvalidMethodError(method string, valType string) *Error {
	return &Error{
		Kind:        KindInvalidMethod,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s has no method %s", valType, method)),
	}
}

func NewUnsupportedFormatSpec(valType string, spec fspec.FormatSpec) *Error {
	return &Error{
		Kind:        KindUnsupportedFormatSpec,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("type %s does not support format spec %q", valType, spec.String())),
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
	e := &Error{
		Kind:        KindUnsupportedFormatSpec,
		Recoverable: true,
		Message:     CapMessage("(" + context + ") " + msg),
	}
	// the format-spec parsers keep their advice apart from the message (a Hint method), as a runtime error does
	var h interface{ Hint() string }
	if errors.As(err, &h) {
		hint := h.Hint()
		e.Hint = func() string { return hint }
	}
	return e
}

// NewUnsupportedFormatSpecMsg constructs an unsupported_format_spec error from a hand-written explanation, for the
// cases where the spec is well-formed but the combination it asks for is not supported by the receiver.
func NewUnsupportedFormatSpecMsg(detail string) *Error {
	return &Error{
		Kind:        KindUnsupportedFormatSpec,
		Recoverable: true,
		Message:     CapMessage(detail),
	}
}

func NewConversionError(from string, to string, detail string) *Error {
	msg := fmt.Sprintf("cannot convert %s to %s", from, to)
	if detail != "" {
		msg += ": " + detail
	}
	return &Error{Kind: KindConversion, Recoverable: true, Message: CapMessage(msg)}
}

// NewIOError translates a Go error from the world — a file, a directory, an environment variable, a process —
// into a recoverable error of kind "io". context is the operation as the script spells it ("os.chmod").
func NewIOError(context string, err error) *Error {
	return &Error{
		Kind:        KindIO,
		Recoverable: true,
		Message:     CapMessage("(" + context + ") " + err.Error()),
	}
}

// NewRequirementError constructs the error the require() builtin raises. The script-visible payload is the value
// require was given, carried on the Kavun error value; this Message is the rendering used for host text.
func NewRequirementError(detail string) *Error {
	return &Error{
		Kind:        KindRequirement,
		Category:    CategoryRequirement,
		Recoverable: true,
		Message:     CapMessage(detail),
	}
}

func NewInvalidValueError(detail string) *Error {
	return &Error{Kind: KindInvalidValue, Recoverable: true, Message: CapMessage(detail)}
}

// NewNotFoundError is a selection's miss: the call was well-formed, but the data holds no answer — an empty receiver
// of an end reader or aggregator, no element passing a test, a locator's absent value, a band or root that does
// not exist. Positional and key reads keep index_out_of_bounds / key_not_found, conversions keep conversion.
// context is the member as the script spells it ("index", "fin.irr").
func NewNotFoundError(context string, detail string) *Error {
	return &Error{
		Kind:        KindNotFound,
		Recoverable: true,
		Message:     CapMessage("(" + context + ") " + detail),
	}
}

func NewModuleNotFoundError(name string, path string) *Error {
	return &Error{
		Kind:        KindModuleNotFound,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("module '%s' not found at: %s", name, path)),
	}
}

// NewModuleNotAllowedError is the VM's refusal of a builtin module the host did not grant (VM.SetAllowedModules).
func NewModuleNotAllowedError(name string) *Error {
	return &Error{
		Kind:        KindModuleNotAllowed,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("module '%s' is not allowed", name)),
	}
}

func NewUndefinedVariableError(name string) *Error {
	return &Error{
		Kind:        KindUndefinedVariable,
		Recoverable: true,
		Message:     CapMessage(fmt.Sprintf("'%s' is not defined", name)),
	}
}

func NewJSONEncodingError(context string) *Error {
	return &Error{
		Kind:        KindJSONEncoding,
		Recoverable: true,
		Message:     CapMessage(context),
	}
}

// NewJSONDecodingError is the single translation point for the JSON decoder's Go errors.
func NewJSONDecodingError(detail string) *Error {
	return &Error{
		Kind:        KindJSONDecoding,
		Recoverable: true,
		Message:     CapMessage(detail),
	}
}

func NewNoJSONEncodingError(valType string) *Error {
	return NewJSONEncodingError(fmt.Sprintf("value type %s does not support JSON encoding", valType))
}

func NewBinaryEncodingError(context string) *Error {
	return &Error{
		Kind:        KindBinaryEncoding,
		Recoverable: true,
		Message:     CapMessage(context),
	}
}

func NewNoBinaryEncodingError(valType string) *Error {
	return NewBinaryEncodingError(fmt.Sprintf("value type %s does not support binary encoding", valType))
}

func NewFormattingError(context string) *Error {
	return &Error{
		Kind:        KindFormatting,
		Recoverable: true,
		Message:     CapMessage(context),
	}
}

func NewNoFormattingError(valType string) *Error {
	return NewFormattingError(fmt.Sprintf("value type %s does not support formatting", valType))
}

// MaxMessageLen bounds an error's Message, in octets: every constructor here cuts a longer one there and ends it with
// MessageCut — a message built from a Go error that quotes its input (a pattern that does not compile, a value that
// does not parse) can quote a big one, and the error is held while it travels. A value rendered into a message is
// cut at the same length as it is rendered (core.MessageText), so the render past it is never built.
const MaxMessageLen = 64 << 10

// MessageCut ends a message cut at MaxMessageLen.
const MessageCut = "… (truncated)"

// CapMessage is s cut at MaxMessageLen octets (at a UTF-8 sequence's start), then MessageCut — a new string, so it
// keeps nothing of s; s itself when it is not longer.
func CapMessage(s string) string {
	if len(s) <= MaxMessageLen {
		return s
	}
	n := MaxMessageLen
	for n > MaxMessageLen-utf8.UTFMax && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + MessageCut
}
