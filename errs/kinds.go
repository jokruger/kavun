package errs

// The kinds of the errors found before a program runs. A parse error has one kind, KindSyntax. A compile error has a
// kind naming its situation: one of the runtime kinds above when the situation is that kind's (an unresolved name —
// read or assigned — is undefined_variable, a destructuring count unpack_count, a module the host did not grant
// module_not_allowed, …),
// otherwise one of these. Like every kind, each is a stable name: a consumer may match on it.
const (
	// KindSyntax — the source does not parse (every parse error).
	KindSyntax = "syntax"

	// KindDuplicateName — a name declared twice where one declaration is allowed: in one block, one parameter list,
	// one destructuring list, one enum, one module's exports.
	KindDuplicateName = "duplicate_name"
	// KindInvalidName — a name a declaration may not take: a type name, '_', 'var', a module's name, an empty name.
	KindInvalidName = "invalid_name"
	// KindUnknownType — a type name no scope declares (a module that exports no such type included).
	KindUnknownType = "unknown_type"
	// KindUnknownMember — a name a module does not export, or an element an enum does not have.
	KindUnknownMember = "unknown_member"
	// KindInvalidTypeExpression — a type expression that says what no type expression may: a type written twice,
	// 'any' with another type, 'undefined' listed among types, '?' inside it, an alias naming itself.
	KindInvalidTypeExpression = "invalid_type_expression"
	// KindNotAValue — a type name, a type alias, an enum type or a module name used where a value is needed: a type
	// or module name is a compile-time name read in its own forms only.
	KindNotAValue = "not_a_value"
	// KindInvalidAssignmentTarget — what is written left of the operator is nothing an assignment can write: not
	// rooted at a variable, not a plain name in a destructuring list, a soft slot, a misplaced rest, a builtin's or a
	// module's name, a module's variable from inside a function.
	KindInvalidAssignmentTarget = "invalid_assignment_target"
	// KindInvalidAssignmentOperator — the assignment operator does not apply to its target form: ':=' with a
	// selector or a key list, a compound operator in a destructuring, '?=' on a slot that always holds a value.
	KindInvalidAssignmentOperator = "invalid_assignment_operator"
	// KindAssignmentMismatch — the number of names left of the operator does not match the number of values right of
	// it.
	KindAssignmentMismatch = "assignment_mismatch"
	// KindMissingValue — a declaration that needs a value is written without one: a typed variable declared bare
	// (`int x`), an element of a typed enum without a value.
	KindMissingValue = "missing_value"
	// KindResultCount — a return statement, or the end of a body, answers a number of values the function's result
	// declaration does not take: too many, too few, or none (a bare return, an empty body) where it declares one.
	KindResultCount = "result_count"
	// KindForwardReference — a parameter's default or a result's value reads a slot that is not set when it runs.
	KindForwardReference = "forward_reference"
	// KindMisplaced — a statement or an expression where the language does not allow it: break / continue outside a
	// loop, return outside a function or at a module's top level, export below the top level, defer of no call, a
	// placeholder inside a range.
	KindMisplaced = "misplaced"
	// KindInvalidExport — an export of something a module cannot export: a value, a builtin, a module name.
	KindInvalidExport = "invalid_export"
	// KindInvalidEnum — an enum declaration the language refuses: no element, a value that is no constant.
	KindInvalidEnum = "invalid_enum"
	// KindImpossibleComparison — ==, != or a type test between static types whose values can never match, or an order
	// operator between static types that have no order: the outcome is known before the program runs.
	KindImpossibleComparison = "impossible_comparison"
	// KindModuleWorldEffect — a module's top level calls a function with world effects: initialising a module has
	// none.
	KindModuleWorldEffect = "module_world_effect"
	// KindModuleAmbiguous — an import name two sources hold: two mounts, or a builtin module and a source module.
	KindModuleAmbiguous = "module_ambiguous"
	// KindCyclicImport — a module imports itself, directly or through others.
	KindCyclicImport = "cyclic_import"
	// KindLimitExceeded — a program passes a fixed limit of the bytecode format: arguments of a call, parameters,
	// results, captured variables, names in one assignment, items of a key list, enum elements, source modules,
	// exported names.
	KindLimitExceeded = "limit_exceeded"
)

// The kinds of a compiled program refused before it runs (vm.Bytecode.Decode): one per load sentinel of package vm.
const (
	// KindUntrusted — the program is unsigned, or its signature does not verify, where a signature is required
	// (vm.ErrUntrusted).
	KindUntrusted = "untrusted"
	// KindIncompatible — the program was compiled for another engine or host version, or names what this one does
	// not register (vm.ErrIncompatible): compile it again from source.
	KindIncompatible = "incompatible"
	// KindNotBytecode — the data is no compiled program, or a damaged one (vm.ErrNotBytecode).
	KindNotBytecode = "not_bytecode"
	// KindHostVersionUnset — the host registers types, modules or enums of its own but declares no host version, so
	// no compiled program can be checked against it (vm.ErrHostVersionUnset).
	KindHostVersionUnset = "host_version_unset"
)

// The kinds of a test file's failure that is no error of the program (kavun test): its checks.
const (
	// KindCheckFailed — a `// =>` line whose value renders otherwise, or a `// Error:` line that raises another kind
	// or none.
	KindCheckFailed = "check_failed"
	// KindInvalidCheck — a check that cannot be checked as it is written: a check comment inside a multi-line
	// statement or with no statement to check, a `// =>` on a statement that is neither an expression nor an
	// assignment, unbalanced brackets, a check that never ran, a check whose instrumented statement does not
	// compile.
	KindInvalidCheck = "invalid_check"
)

// Phase is a phase of a program's life an error kind is reported in. A kind may belong to several.
type Phase uint8

const (
	// PhaseParse — reported by the parser (a parser.Error).
	PhaseParse Phase = 1 << iota
	// PhaseCompile — reported by the compiler (a compiler.CompilerError).
	PhaseCompile
	// PhaseRun — raised while a program runs (an *Error, a vm.RuntimeError).
	PhaseRun
	// PhaseLoad — a compiled program refused before it runs (vm.Bytecode.Decode).
	PhaseLoad
	// PhaseTest — a test file's check that does not hold (kavun test).
	PhaseTest
)

// KindInfo is a kind's entry in the registry: its name, the phases it is reported in and, for a kind raised at run
// time, its severity and category (one kind, one severity, one category). Fatal and Category say nothing of a kind
// that is never raised at run time.
type KindInfo struct {
	Name     string
	Phases   Phase
	Fatal    bool
	Category Category
}

// Has reports whether the kind is reported in phase p.
func (k KindInfo) Has(p Phase) bool { return k.Phases&p != 0 }

const runCompile = PhaseRun | PhaseCompile

// kinds is the one registry of the engine's error kinds: every kind a parse, a compile, a run, a load or a test
// reports.
// An embedder's own kinds (NewRecoverableError) are not in it.
var kinds = []KindInfo{
	// raised at run time; the ones a compile reports for the same situation are marked
	{Name: KindDivisionByZero, Phases: PhaseRun},
	{Name: KindInvalidArgumentType, Phases: PhaseRun},
	{Name: KindInvalidType, Phases: runCompile},
	{Name: KindIndexOutOfBounds, Phases: PhaseRun},
	{Name: KindKeyNotFound, Phases: PhaseRun},
	{Name: KindNotFound, Phases: PhaseRun},
	{Name: KindWrongNumArguments, Phases: runCompile},
	{Name: KindNotAccessible, Phases: PhaseRun},
	{Name: KindNotAssignable, Phases: runCompile},
	{Name: KindNotCallable, Phases: runCompile},
	{Name: KindNotIterable, Phases: PhaseRun},
	{Name: KindNotAppendable, Phases: PhaseRun},
	{Name: KindNotDeletable, Phases: PhaseRun},
	{Name: KindNotSliceable, Phases: PhaseRun},
	{Name: KindNotMutable, Phases: PhaseRun},
	{Name: KindNotResizable, Phases: PhaseRun},
	{Name: KindInvalidIndexType, Phases: PhaseRun},
	{Name: KindInvalidSelector, Phases: PhaseRun},
	{Name: KindInvalidUnaryOperator, Phases: PhaseRun},
	{Name: KindInvalidBinaryOperator, Phases: runCompile},
	{Name: KindInvalidMethod, Phases: PhaseRun},
	{Name: KindUnsupportedFormatSpec, Phases: PhaseRun},
	{Name: KindNotImplemented, Phases: runCompile},
	{Name: KindConversion, Phases: PhaseRun},
	{Name: KindInvalidValue, Phases: runCompile},
	{Name: KindModuleNotFound, Phases: runCompile},
	{Name: KindModuleNotAllowed, Phases: runCompile},
	{Name: KindUndefinedVariable, Phases: runCompile},
	{Name: KindJSONEncoding, Phases: PhaseRun},
	{Name: KindJSONDecoding, Phases: PhaseRun},
	{Name: KindBinaryEncoding, Phases: PhaseRun},
	{Name: KindFormatting, Phases: PhaseRun},
	{Name: KindInvalidUnpackType, Phases: runCompile},
	{Name: KindUnpackCount, Phases: runCompile},
	{Name: KindRequirement, Phases: PhaseRun, Category: CategoryRequirement},
	{Name: KindIO, Phases: runCompile},
	{Name: KindUser, Phases: PhaseRun, Category: CategoryUser},
	{Name: KindStackOverflow, Phases: PhaseRun, Fatal: true, Category: CategorySystem},
	{Name: KindMemoryLimit, Phases: PhaseRun, Fatal: true, Category: CategorySystem},
	{Name: KindInternal, Phases: runCompile, Fatal: true, Category: CategorySystem},
	{Name: KindHost, Phases: runCompile, Fatal: true, Category: CategorySystem},

	// reported before a program runs
	{Name: KindSyntax, Phases: PhaseParse},
	{Name: KindDuplicateName, Phases: PhaseCompile},
	{Name: KindInvalidName, Phases: PhaseCompile},
	{Name: KindUnknownType, Phases: PhaseCompile},
	{Name: KindUnknownMember, Phases: PhaseCompile},
	{Name: KindInvalidTypeExpression, Phases: PhaseCompile},
	{Name: KindNotAValue, Phases: PhaseCompile},
	{Name: KindInvalidAssignmentTarget, Phases: PhaseCompile},
	{Name: KindInvalidAssignmentOperator, Phases: PhaseCompile},
	{Name: KindAssignmentMismatch, Phases: PhaseCompile},
	{Name: KindMissingValue, Phases: PhaseCompile},
	{Name: KindResultCount, Phases: PhaseCompile},
	{Name: KindForwardReference, Phases: PhaseCompile},
	{Name: KindMisplaced, Phases: PhaseCompile},
	{Name: KindInvalidExport, Phases: PhaseCompile},
	{Name: KindInvalidEnum, Phases: PhaseCompile},
	{Name: KindImpossibleComparison, Phases: PhaseCompile},
	{Name: KindModuleWorldEffect, Phases: PhaseCompile},
	{Name: KindModuleAmbiguous, Phases: PhaseCompile},
	{Name: KindCyclicImport, Phases: PhaseCompile},
	{Name: KindLimitExceeded, Phases: PhaseCompile},

	// reported when a compiled program is loaded
	{Name: KindUntrusted, Phases: PhaseLoad},
	{Name: KindIncompatible, Phases: PhaseLoad},
	{Name: KindNotBytecode, Phases: PhaseLoad},
	{Name: KindHostVersionUnset, Phases: PhaseLoad},

	// reported when a test file is checked
	{Name: KindCheckFailed, Phases: PhaseTest},
	{Name: KindInvalidCheck, Phases: PhaseTest},
}

// KindUser is the kind of an error a script builds or raises itself (error(x), raise(x)); its category is user. Its
// severity is the script's choice (error(x, true) is fatal), so the registry's Fatal says nothing of it.
const KindUser = "user"

// Kinds answers the registry: every error kind the engine reports, in a fixed order (a new slice).
func Kinds() []KindInfo {
	return append([]KindInfo(nil), kinds...)
}

// LookupKind answers the registry's entry of the kind name, false when the engine reports no such kind.
func LookupKind(name string) (KindInfo, bool) {
	for _, k := range kinds {
		if k.Name == name {
			return k, true
		}
	}
	return KindInfo{}, false
}
