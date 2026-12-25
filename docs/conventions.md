# Conventions

## Coding Conventions

This section outlines coding conventions for Go code, including VM specific guidelines and general best practices.
Tests run with `t.Parallel()`; a test that registers anything process-global (a module, an enum, a member name, a
type, the host version), reads a package-level counter, uses `testing.AllocsPerRun`, measures the process heap
(`runtime.ReadMemStats`) or calls `t.Chdir` / `t.Setenv` stays serial, and so does every subtest of it.
A test that registers resets the registries first (`internal/registry.Reset`, not safe for concurrent use: the
first compile, decode or run seals them) and stays serial; a registration several tests share goes in the test
file's `init()`.

### Variadic Arguments: Immutability Contract

Functions that accept variadic arguments (`...Value`) or slice of arguments (`[]Value`) must **never mutate** the
arguments slice or its elements. This is both a Go best practice and a critical requirement for performance in this VM.

To avoid allocations, the VM passes stack slices directly to callees. The full capacity of these slices extends to the
end of the stack array. If a callee appends to `args`, it corrupts subsequent stack frames.

Functions should not have side effects on caller state beyond their explicit return values. Mutating arguments violates
this principle.

The contract also covers *keeping* the slice: a callback member fills one argument buffer per member call and
passes it to every callback (`ElemCallback`/`ReduceCallback` in `core/tools.go`), so a callee that stored `args`
— or a variadic roll-up that built its rest array over it — would see the next element's values. Copy what you
keep.

### Value model: scalars vs. containers

Every `core.Value` is a fixed-size header — `Type`, `Immutable`, a `Data` word, and a `Ptr` (`core/value.go`).
Assigning or passing a `Value` always copies this header only, never anything it may point to. For types that
store their whole payload in `Data` (`int`, `float`, `bool`, `decimal`, ...), that header copy is a full,
independent copy of the value. For types that store payload behind `Ptr` (`array`, `dict`, `record`, `bytes`,
`runes`, and also `string`), the header copy shares the same backing storage as the original — mutating through
one binding is visible through every other binding that shares that pointer.

`string` is the one type in the second group (`Ptr`-backed) that scripts still perceive as scalar, and that's
not an accident of implementation — it's what makes the user-facing model correct: `string` has no mutating
operation at all, so its shared backing bytes are never observable as shared. Whether a type is "scalar" or
"container" from a script author's point of view is determined entirely by whether it has a mutating operation,
not by whether its `Value` is `Data`-inline or `Ptr`-backed internally.

**Constraint for anyone adding a new builtin type:** if it's `Ptr`-backed (heap storage, shared on
assignment/passing — the normal case for anything non-trivial), it must never gain a mutating operation unless
it's meant to behave as a container in the user-facing model. If a new type should read as scalar to script
authors — copied, never surprising, no shared-body behavior — it must never be given an `_in_place` method or
any other body-mutating hook, regardless of whether it happens to be `Ptr`-backed internally (see `string`).

### Implementing operators (`BinaryOp`/`UnaryOp`/`Equal`)

See [Extending types: operators](extending_types.md) for the full contract — the three-rule dispatch model
(domain-specific, narrow safe-conversion, reflected delegate) for `BinaryOp`/`UnaryOp`, the simpler one-hop
delegate model for `Equal` (`final` flag, no error return — the hook answers every pair it is given; the one
refusal of `==`/`!=`, a function operand, is made before any hook runs), and the one hard
cross-cutting rule shared by both (never wildcard-match `undefined`/`error`). Same weight as the Purity Contract
above: enforced by code review, not by any automated check, and required of any new builtin or embedder
(`SetValueType`) type that implements operators at all. An unmatched `undefined` operand reaches `undefined`'s own
hook, which raises the operator's refusal for every pair (`undefined + int`), its hint naming the test or the
default ([design_principles.md](design_principles.md) P-21): a hook
never answers `undefined` for it, and a member built on an operator (`sum`, `min`, `sort`) adds no rule of its own
for it.

### Implementing members (`Methods` tables)

Readability beats deduplication here: a member is read far more often than it is added, and a script author's
question — "what exactly does `bytes.keep("ab")` do?" — should be answerable from one function. So:

- **One name, one entry.** A builtin type's members form a `Methods []Method` table keyed by `members.*` ids,
  generated into `core/kavun_gen.go` (`var arrayMethods = []Method{…}`, named after the root file's stem) and
  referenced at the bottom of its descriptor (`Methods: arrayMethods,`). Each entry names one function
  `<type><Member>(vm VM, v Value, id member.ID, args []Value) (Value, error)` in `core/<type>_members.go`, declared
  by the `//kavun:member` directive in its doc comment (see [Declaring native
  functions](#declaring-native-functions-directives-and-kavun-gen)); source order carries no meaning. Every entry
  names its own function, and two bodies share logic only through a helper they call; a body may report through
  `id.String()` (so an error names the member that was called), but never branches on which member was called.
  `record` and embedder types without a table answer by name through `CallNamedMethod`, one `case` per name under
  the same rule. Nothing is answered centrally: even `is_true` is an entry each builtin type declares
  (`//kavun:member is_true pure func() bool` on `boolIsTrue`, generated as `members.IsTrue: NewPureMethod("()",
  boolIsTrue)`), and a host type has it only if it declares it too.
- **Build every entry with a constructor, never a struct literal.** `NewPureMethod(template, fn)` claims the member
  pure (the optimizer may fold it — docs/purity.md); `NewMethod(template, fn)` is the safe default, so a forgotten
  claim costs speed, not correctness. `template` is the signature template — the parameter list a script author
  would write, receiver excluded: `"()"`, `"(n[, fill])"`, `"(...xs)"` (see [Arity and
  templates](#arity-and-templates)). The generated tables call exactly these constructors; a host type writes its
  entries by hand the same way (or runs `kavun-gen`, see [extending_types.md](extending_types.md)). Properties
  likewise: `NewPureProperty(get, set)` / `NewProperty(get, set)`, the claim covering `get` (`set` is impure by
  definition, `nil` when read-only).
- **The template is the count check's floor; the body bounds its rest.** The dispatcher (`Method.Call`,
  `BuiltinFunction.Call`, `BuiltinClosure.Call` — every table-driven path, the VM's fast tracks included) checks
  the count against the entry's signature before the body runs: exactly the arity when fixed, at least the arity
  when variadic. A fixed body indexes `args[N-1]` unguarded. A body whose template names an upper bound
  (`([sep])`) or a gap (`(a[, b, c])`, `() | (text) | (bands, min, max)`) keeps that one check and refuses by
  `return Undefined, ErrArgCount`; the dispatcher turns the sentinel into the `wrong_num_arguments` error quoting
  the template (`(join) expected ([sep]), got (string, string)`), so a body never spells its own template. A count the
  template accepts is never a count error: an argument of the wrong type for the reading that count selects is
  `invalid_argument_type`. `errs.NewWrongNumArgumentsError` is called only by `core.ArgCountError` — the VM's
  script-function paths reach it through `CompiledFunction.ArgCountError` (`TestArgCountSingleSource`); a host hook with no declaration (`CallNamedMethod`, a host
  type's `Call`) reports through `core.ArgCountError` with `core.SignatureOf`. `TestMemberArity` calls every entry
  of every table through the dispatcher with every count `0 … max+1` and fails wherever the refusals and the
  template's count set (`signature.Parse(sig.Template())`, `Shape.Accepts`) disagree.
- **One function per member, `_in_place` twins included.** `arrayKeep` and `arrayKeepInPlace` are separate
  functions with the member shape. When twins share a body, it is a lowercase helper taking what differs as a
  parameter (`arrayTypeConcat(v, name, push, args, mutate)`, `decimalRoundFixed(v, id, args, mode)`), never the member name.
- **Concrete code per type.** Logically identical members on `array`, `string`, `runes` and `bytes` are written
  out per type, over the type's own element slice. Duplication is accepted; cross-type parity is pinned by
  tests (`TestSequenceMemberParity` in `kavun_test.go`), not by a shared engine.
- **Generics only without function parameters.** A generic helper over `comparable` elements (find a run, measure
  a match) is fine; a generic that has to be configured with callbacks (`toElem`, `encode`, `alloc`, `resolve`,
  ...) is an engine, and is not.
- **Sharing is inside the body, in two forms by size.** A body too short to earn a name is **written out per
  type**, even where it is the same everywhere: `copy`/`freeze` of an always-immutable type (`return v, nil`),
  `is_true` (the type's `IsTrue` hook wrapped in a `bool`), `slice` on the sequence types (`readSliceArgs`, then the
  `Slice` hook). A body with real logic and a clear name is a **helper called from a one-line wrapper**:
  `format([spec])` is `return FormatWithSpec(vm, v, id, args)` on every type (`core.FormatWithSpec` — exported, since
  module-owned types call it too; it charges the render to the run before building it), and `undefined`'s conversions each `return undefinedConvert(id.String(), args)`.
  A helper keeps a helper's shape (only what it needs, no `VM` it does not use), not a member's.
- **Share leaves, not flows.** Shared helpers are small, non-generic leaves: argument parsing (the parameter readers
  `IntArg`/`FloatArg`/`DecimalArg`/`DateArg`/`TimeArg`/`TextArg`/`OctetsArg` in `core/arg_readers.go`,
  `readElemCallback`), bounds and allocation guards (`core/tools.go` for the core-bound ones, `internal/seq` for the generic ones), and error builders, so duplicated code still raises
  byte-identical messages.
- **A parameter of a numeric, `date`, `time` or text role is read by its reader**, never by a raw `AsInt`/`AsFloat`/
  `AsDecimal`/`AsDate`/`AsTime`/`AsString` (those are the conversions, lossy by design): `core.IntArg`, `FloatArg`,
  `DecimalArg`, `DateArg`, `TimeArg`, `TextArg`, `OctetsArg` accept exactly the table in [stdlib.md § The parameter decides the
  role](stdlib.md#the-parameter-decides-the-role), for members, builtins and module functions alike. Operators and
  syntax forms follow the same per-type rule ([design_principles.md](design_principles.md) P-26), their argument
  type deduced from the slot: an index, a slice bound and a `*` count read as an `int` parameter does, a dict key as
  a key parameter does — each raising the error kind of its form.
- **A native that blocks is cancellable.** A member, builtin or module function that waits on the world (a timer,
  a child process, a network or file read it controls) selects on `vm.Context().Done()` — the run's context,
  cancelled by `VM.Abort` and a `RunContext` deadline — releases what it waits on (stops the timer, kills the
  child), and answers `core.Undefined, core.ErrAborted` (`clock.sleep`, the `exec` package's `waitOrKill`). A Go
  library error becomes an `errs.Error` exactly once, at the module boundary (`stdlib/internal/modkit`); `ErrAborted`
  is a sentinel that boundary passes through **untranslated**: it is not an `*errs.Error`, so it is fatal —
  no `recover()` or `defer` sees it — and `Run` answers it as the abort it is, no error (answered while the run is
  not aborted, it is a fatal `internal` error). `os.exit`'s `*core.ExitError` passes through the same way: fatal,
  untranslated, and `Run` answers it as it is (`vm.ExitError`), no runtime error. A blocking body that
  cannot watch the context (a read inside a host-supplied `io.Reader`) is cancelled only as far as that reader is.
- **Every allocation is charged before it is made.** A member, builtin, module function or hook that builds
  something the run can hold calls `core.Charge(vm, name, n)` with its estimated size (`core/footprint.go`) BEFORE
  the `make` — after the argument's `seq.MaxSequenceLen` check for a count-driven size — and returns a non-nil error
  unchanged (the fatal `memory_limit`). A result built in steps charges each step's cumulative size with a
  `core.Growth`; an in-place growth that will reallocate charges the new capacity; a write that adds an entry
  charges too, however small: every growth of held data must reach the trigger, or a script grows it unmeasured. A
  piece of a string goes through `core.Substring` / `SubstringOf` (it shares its source only when it is all of it
  or the source is at most `core.SmallStringShare` octets; else a charged copy). A native that keeps values across
  its callbacks (map's results, a sort's keys, an accumulator) registers them with `core.PushRoot` /
  `PushRootFixed` / `PushRootValue` and pops them on every exit. A recursive walk over a value bounds its depth
  (`core.MaxNestingDepth`) and polls the abort; a render into an error message is capped (`core.MaxMessageLen`).
  [extending_types.md § Charging the memory budget](extending_types.md#charging-the-memory-budget) has the details.
- **The message states the fact; advice is a hint.** An error built by a member, a builtin, a module function or an
  operator says what happened and nothing about what to write instead — that belongs in the error's hint
  ([Writing hints](#writing-hints)). A description of what is expected stays in the message (`expects type one
  symbol (a rune, a byte, or an int code point), got string`); `use keep_if` does not.

### Writing hints

An error has two parts with two jobs ([design_principles.md](design_principles.md) P-22). The **message** says what
happened: who refused, what was expected, what was given — `(keep) argument x expects type a value to match, got
function`. The **hint** says what to do instead — `a function is a test: use keep_if`. The check
that sorts a sentence into one or the other: *would the sentence change if a better alternative were added to the
language?* If yes, it is advice, and it is a hint. A host reads the hint with `RuntimeError.Hint()`, a compile or
parse error's `Hint` field, or on the CLI's `hint:` line ([embedding.md § Hints](embedding.md#hints)); a script never
sees it.

**A hint is a closure on the error.** `errs.Error.Hint` is a `func() string` (nil = no hint) set at the raise site,
where the facts are; it runs only when a host asks for the hint, so a raise that nobody reports costs nothing. A
helper that adds one to an error built elsewhere copies the error instead of writing to it (`withHint` in
`core/hints.go`). Compile and parse errors compute theirs when the error is made (`Hint string` on
`compiler.CompilerError` and `parser.Error`). The closure rules:

- **It captures copies** — a name, a type id or type name, at most one value — **never `args`**: the argument
  slice is a window on the VM stack, overwritten after the call returns (see [Variadic
  Arguments](#variadic-arguments-immutability-contract)). Read what the hint needs at the raise
  (`firstFunction(args)` answers a `bool` to capture) and capture that.
- **It captures at most what it can quote.** The closure outlives the raise inside the error, and a run's memory
  walk never sees it, so text that may be data — a key, a field or member name read from data, a value — is
  captured only when the hint could quote it (`hint.Quotable`: at most `hint.MaxCandidateLen` runes, one line;
  `hintText` in `core/hints.go`), else not at all: the hint is then given without the quote, or none. A value
  (a function, a container) is never captured whole: read the name or the fact the hint needs at the raise.
- **It runs no script code and has no side effects.** It may read the runtime registries (a type's member tables,
  a module's exports); it never calls a function value, a hook that could, or anything that writes.
- **It may answer `""`** when there turns out to be no advice. A panic inside it is contained by the caller and
  also reads as no hint — a backstop, not a way to signal one.

**The style.** One line; it starts lower-case; it has no final period; it is imperative, or names the spelling to
write (`use keep_if`, `write r.?age if the field may be absent`, `did you mean upper?`); at most 100 characters; the
same text on every run — candidates in a fixed order, never map order. `hint.CheckStyle` (`internal/hint`) states
the rules, and `hint.Fit` answers a hint only when it keeps them: a hint assembled from parts — a name the script
wrote, a list of candidates — goes through `hint.Fit`, so a text that would break the style (a name with a line
break in it, three very long candidates) is dropped instead of shown. A name the script wrote is quoted only when
`hint.Quotable` accepts it; otherwise the hint falls back to its generic spelling (`d["x"]`). A hint writes the
receiver as a placeholder letter (`x`, `r`, `d`, `a`, `s`: `x.upper()`, `r.x ?= 0`, `x[?ks]`), because the receiver
expression is not known at run time; the author substitutes their own expression.

**Names that can be data are never listed.** A did-you-mean offers member names, module exports, the identifiers in
scope and the builtin modules — names a program defines. It never lists the keys a dict holds or a record's field
names: a record decoded from JSON carries its data in its field names, and a hint must not echo data into a log.
A hint may repeat the one name the script itself wrote (`write d[?"k"] or d.get("k", default)`).

**The standard: wrong advice is worse than no advice.** A hint is given only where following it works. A spelling
the hint names must exist on that receiver and do what the author meant; where the right spelling depends on
something the closure cannot know, the hint stays generic or is not given. Every hint has a test that follows it:

- `TestMistakeCorpus` (`kavun_test.go`) — the acceptance test: each row a script someone could write by mistake,
  the kind it must raise (or the parse / compile error) and the EXACT hint, `""` for none; every row runs through
  the embedding API at O0 and at O3. A new hint, and every name a table row answers, adds a row; a near miss that
  must stay silent adds a row with `""`.
- `TestHintAdvice` — runs the advice of every row of the name tables on EVERY receiver the row fires on: a row
  that reaches a type with no advice script fails.
- `TestSituationalHintAdvice` — runs the advice of every situational hint the corpus produces, one script per
  receiver or operand type it fires on; a hint with no advice script fails, and so does advice no row produces.
- `TestHintTables` — the stale-row test (below); `TestHintWordMisfires` — the parse-error words never fire on a
  program that uses them as ordinary names.

**Where the shared pieces live.** `internal/hint` holds what several raise sites call, and imports nothing of the
runtime: `DidYouMean` (the same name ignoring case and underscores; else an edit distance where a swapped pair is
one edit — none for a name of 1–2 letters, one inserted, deleted or swapped letter for 3–4, one edit for 5–9, two
for 10 or more, and the first letter kept unless the edit swaps the first two; at most three candidates, nearest
first, ties alphabetical), `SnakeCase` (the camelCase → snake_case fix), and the three name tables with their
lookup (`Table.Unknown`: a row, then the spelling fix, then did-you-mean, then a row reached through one swapped
pair). The candidates are always read from the runtime registries by the caller (`core.MemberNames`, a module's
exports, the compiler's scope) — there is no second copy of a roster, so a new member is a candidate at once.
`core/hints.go` holds the hints of particular situations: an unknown member or module member, a strict read miss,
a function used as an operand or as a truth value, text + number, a failed conversion, a callback slot given
something else, a value called, `not_mutable`, an empty receiver, the module grant.

**The name tables** (`internal/hint/table.go`) map a name another language uses to the Kavun spelling: `Members`
(an unknown member or property, by receiver type), `Names` (an unknown module export, by module; an unresolved
identifier, `hint.Identifier`; an `import` that finds no module, `hint.Import` — a builtin module's former name)
and `Words` (a word at a parse error, each with the position where it applies). A
row says only what to use, never what another language does. To add one:

- Write each target **qualified**, so the stale-row test can resolve it: a plain name is a member of the receiver,
  `module.name` a module export, `type.name` a member of that type, `builtin:name` a builtin function.
- A row applies only where all of its targets exist (`Where` lists the types or modules it may fire on; the lookup
  skips the ones lacking a target), and it never names a name that already exists there — `TestHintTables` checks
  both against the runtime registries, so a renamed member fails the row instead of leaving it stale. A row whose
  `Where` lists a type that lacks one of its targets (a family row on `range`, which has no `keep_if`) fails
  `TestHintTables` unless that row id and type are in the test's `notApplied` list (`"A1 range": true`); add the
  pair there when the gap is meant, and drop it when the type gains the target. Rows are matched on the receiver's
  type, so a frozen or literal-immutable value (`u"abc"`, `xs.freeze()`) gets the rows of its type.
- Give it an advice script in `TestHintAdvice` (a table C word: the parse script `TestHintTables` runs), and a
  corpus row in `TestMistakeCorpus`.

### Declaring native functions: directives and `kavun-gen`

Every native function — a member, a free builtin, a module function — is a named Go function whose **doc comment
is its declaration and its documentation**, in this order:

1. **the summary** — the first paragraph, one sentence ending in a period (required: it leads the reference entry
   and its index line);
2. **the body** — optional Markdown: contracts, fenced `go` examples (each one runs as written — see
   [Examples](#examples-are-tests) below);
3. **the directive, last** — one `//kavun:` line (no space after the slashes; gofmt keeps it at the end).

```go
// Pad with the fill element until length `n`.
//
// The fill is always **one element**, whatever its type, and defaults to `undefined`.
//
// ```go
// [1, 2].pad_start(5, 0)     // => [0, 0, 0, 1, 2]
// ```
//
//kavun:member pad_start pure func(int n[, any fill]) array
func arrayPadStart(_ VM, v Value, id member.ID, args []Value) (Value, error) { … }
```

The directive kinds:

| directive | where | declares |
| --- | --- | --- |
| `//kavun:type <name>` | free-standing, in `<stem>.go` | a type; its doc block is the head of the type's page (Overview, Literals, Operators, …) |
| `//kavun:member <name> pure\|impure func(<params>) <result>` | on the member body, in `<stem>_members.go` (or `<stem>.go`) | one `Methods` entry |
| `//kavun:builtins` | free-standing, in `vm/builtins.go` | the head of the builtins page |
| `//kavun:builtin <name> slot=<n> pure\|impure func(<params>) <result>` | on the builtin body | one free builtin function |
| `//kavun:module <name> id=<go ident> pure\|impure` | free-standing, in the module package | the module, its type id and its default grant; its doc block heads the module page |
| `//kavun:fn <name> slot=<n> pure\|impure func(<params>) <result>` | on the module function body | one module function |
| `//kavun:const <type> <name>` | on the package-level `var` holding the value, in the module package | one module constant |
| `//kavun:names` | on a package-level `var` holding a `map[member.ID]string{Key: "name", …}` literal | an embedder's member names |
| `//kavun:enum <name> [values=<GoVar>] <element> …` | on a package-level `var X *core.Enum` with no value | a builtin enum (`rounding`, a module's `calendar.month` or `fin.timing`, an embedder's): the generated `init()` registers it into `X` — core's through `mustRegisterBuiltinEnum`, a builtin module package's (`stdlib/fin`) through `internal/builtinenum`, which embedders cannot import, an embedder's through `core.MustRegisterEnum`; `values=` names a package-level `[]core.Value` holding the elements' values, one per element in declaration order (the `…Values` form of each registration takes it); its doc block is the type's page, the elements listed under `## Elements`, the value's fields documented in the body |

**A native function is declared with the header a script function has**, parsed by the compiler's parser
(`parser.ParseFuncHeader`): `func`, the parameter list with each parameter's type, and the result declaration after
it, written as a function literal writes them ([language.md](language.md)):

```go
//kavun:member pad_start pure func(int n, string | rune fill = ' ') string
//kavun:member divmod pure func(int other) int quotient, int remainder
//kavun:member for_each impure func(function fn) undefined
//kavun:member int pure func([int ?default]) int ?value
//kavun:member index pure func(any x[, int ?default]) int ?index
//kavun:builtin range slot=30 pure func() | func(int stop) | func(int start, int stop, int step = 1) range
```

Two notations exist for native declarations only:

| notation | meaning |
| --- | --- |
| `func(…) \| func(…) result` | several headers, joined by ` \| func(`; the argument count chooses one. The result is written once, after the last |
| `[, T name]` | the parameters with and without these: optional, with no default value — the body knows whether they were written (`T ?name` reads "not written" and `undefined` alike: `get(k, undefined)` is not `get(k)`). Groups nest, `[T name]` opens an empty list (`func([int ?default])`); a group's parameter may be soft, `[, T ?name]` (it also takes `undefined`), never with a default |

**A native declares its real contract**: per parameter and result, the types that make sense for that call — `any`
only where every value does (an array's element), `?` only where `undefined` is meant. A body that accepts more is
narrowed to its declaration; a rare context-dependent exception is a probe exception with its reason. **A trailing
`default`** — the value answered when there is no answer — is of the result's type or `undefined`
([P-29](design_principles.md#p-29-a-trailing-default-is-the-results-type-or-undefined)): declared
`[T ?default]`, the result `T ?name` (`index(any x[, int ?default]) int ?index`, range `first([int ?default]) int
?first`, the conversion `int([int ?default]) int ?value`); where the result is any value (an array's element) the
default is `any`. The body reads it before the operation runs, after the parameters before it, through
`withDefault` and the declared type's reader (`intDefault`,
`textDefault`, `convDefault`), so another type raises `invalid_argument_type` naming `default` whether a miss
happens or not.

`kavun-gen` holds every declaration to: a type on every parameter, the rest included (`any` for any value), a
name in lowercase ASCII snake_case (`[a-z_][a-z0-9_]*`) once per header, the blank `_` included; type names that
name a type — a builtin type, a type the module declares (`//kavun:type`: a module-owned or embedder type), a type
of a loaded reference — or `any`, which is never combined with other types; `undefined` only as the whole result
(`func(…) undefined`: no value; a part that may be absent is a named result marked `?`, `T ?name`); a result
declaration after the last header; named results without a value (the names document the parts of what it
answers — no variable exists). A partial run (part of a module) checks the type names it can see only. A directive
takes single spaces between its fields, and its header is written in the one spelling the parser renders it in
(`string | rune`, `int q, int r`, a default's tokens one space apart where the source has a space; nothing after the
result, no comment). What the compiler refuses in a script function's header is refused here too, in its words: a
named result declared twice, named like a parameter or `_`; a default that reads its own parameter, a later one or a
named result (a record key and a selector name read no variable). Whether a default is a valid value of its
parameter's type (`byte b = 300`, `int n = "x"`, a call) is not `kavun-gen`'s check: it belongs to the default
probe, the test that holds a native called without an optional parameter to what it answers given the declared
default.

The callable's **template** — what a count error quotes and the reference records — is the parameter lists as
written, joined by ` | `: `(int n, string | rune fill = ' ')`, `() | (int stop) | (int start, int stop, int step =
1)`. It is a signature template (package `signature`, grammar in its package doc — see [Arity and
templates](#arity-and-templates)), and `kavun-gen` checks that the counts `signature.Parse` derives from it are the
counts the parsed headers accept. The result declaration as written is the callable's `FuncInfo.Result` (the
generated tables set it: `NewPureMethod(…).WithResult("string")`, `NewBuiltinFunction(…).WithResult(…)`,
`m.Returns(id, …)`). The declaration states the contract; the **body enforces it**, through the
parameter readers (`IntArg`, `TextArg`, …) — the engine does not check, convert or fill defaults for a native.

A declaration that is no function header — a bare template and a result, `(n[, fill]) -> array` — is refused, and
the error names the header to write.

`pure`/`impure` is the purity claim (the optimizer may fold a `pure` entry — [purity.md](purity.md)).
`go generate ./...` runs two tools in turn (`gen.go`):

1. **`cmd/kavun-gen`** reads the directives and writes **one `kavun_gen.go` per body-owning package** — `core`
   (every type's table), `vm` (the builtin function table), each `stdlib/<module>` (the module's `init()`
   registration — functions, then constants; a package with owned types adds `func moduleExtras(m
   *core.ModuleBuilder)`, which the `init()` calls last to register them) — and **`kavun_reference.json`**, the
   language reference as data (package `reference`: every type, member, builtin, module, function and constant with
   its signature, purity and doc blocks — examples included);
2. **`cmd/kavun-docs`** renders `docs/reference/` from `kavun_reference.json` alone (one page per type, per module
   under `modules/`, the builtins page, the module index `modules.md` and the function matrix).

All of it is committed and never edited by hand; `TestGeneratedInSync` regenerates both stages in memory and fails
on any difference, and `just generate-check` does the same from the command line (a bare `go run ./cmd/kavun-gen
-check ./...` lacks `gen.go`'s `-docs-url` and so reports the reference as different).

Neither tool links package `core`: kavun-gen reads the sources, parses a declaration's header with the compiler's
parser (which, like the AST, depends only on leaf packages) and checks a type name against the builtin type-name
table of `core/value`. So a member function renamed or removed in its body leaves a `kavun_gen.go` of `core` that no
longer compiles, and `go generate ./...` still runs and repairs it (`TestGeneratorDoesNotLinkCore` pins that neither
tool links `core`).

A module constant is a package-level `var` holding its value, its doc comment the same summary, body and directive
(one `var`, one name; a Go `const` cannot hold a `core.Value` and is refused). Its name is a bound member name not
taken by a function of the same module. It is declared as a typed variable is, a type expression and the name
(`float pi`, `string | rune sep`), parsed by the compiler's parser (`parser.ParseTypedName`) and written in the
spelling it renders; its type names are checked as a header's are, `undefined` is refused, and no `?`, `...` or value
follows the name. `TestReferenceMatchesRuntime` holds each constant's value to its declared type, by the rule of a
declared result (`examples.ResultHolds`). The module's `init()` calls `m.Const(members.<Name>, <var>)` for each; the
module page lists them under `## Constants`, each headed by its declaration (`float pi`), after the functions.

```go
// The ratio of a circle's circumference to its diameter.
//
//kavun:const float pi
var constPi = core.FloatValue(math.Pi)
```

`id=` names the module's type id as a Go expression the generated `init()` passes to `core.NewModule`: an
identifier of the package (a constant or variable — an embedder's own id), or a `core/value` constant
(`id=value.ModuleMath` for Kavun's modules).

A member, `fn` or constant name is a builtin member name (`core/member/builtin.go`) or one an embedder declares
with `//kavun:names` on a package-level `map[member.ID]string` literal: every key a `member.ID` constant of the
package (the generated tables are indexed by it), every value a string literal. The generated `kavun_gen.go` of
that package binds each name with `member.Define(key, "name")` while the package's variables are initialized —
before any `init()` of the package, so a type the package registers in an `init()` finds its members' names bound
(register types in `init()`: a package-level variable initializer that registers one is not ordered after the
binding) — and the tables name the key: bare in its own package, qualified (`names.MemberDouble`, so exported) from
another package of the same run, which the generated file then imports (two packages using each other's names are
refused: the imports would form a cycle). The names of every package of the run are collected before any table is
checked.

```go
const (
	MemberDouble member.ID = member.FirstUserDefined + iota
	MemberLabel
)

//kavun:names
var memberNames = map[member.ID]string{
	MemberDouble: "double",
	MemberLabel:  "label",
}
```

Generation is strict and stops on: an unknown directive kind or key, a malformed line or template, a `//kavun:module`
without `id=` or whose bare `id=` the package does not declare, a member, `fn` or constant name that is neither a
builtin member name nor declared by a `//kavun:names` of the run (nor, from another package, under an exported key),
a `//kavun:names` that is not a `map[member.ID]string` literal of constant keys and string-literal member names, or
that declares a builtin member name or a name or key twice, a duplicate member, slot or constant, a constant named
like a function of its module, a `//kavun:const` that is not a type expression and a name (`<name> -> <type>`
included: the error writes `<type> <name>`) or not on a package-level `var` of one name in a module package, a
missing or two-sentence summary, a `#`/`##` heading outside a type, module or builtins block, a root
block's `##` heading named like the entry list the docs tool adds to that page (`## Members` on a type with
members, `## Elements` on an enum, `## Functions` on a module or the builtins, `## Constants` on a module with constants; any letter case),
an indented line outside a fenced block, a `~~~` fence, a `go` fence with anything after the language but the
`norun` marker, a members file that declares no member, a `pure` member named `_in_place`, and a member named after a conversion (`member.IsConversion`: `array`,
`bool`, `byte`, `bytes`, `date`, `decimal`, `dict`, `float`, `int`, `record`, `rune`, `runes`, `string`, `time`)
that is not `pure` `func([T ?default]) T ?value`, `T` its own name; a declaration that is no function header, and in
a header everything listed above it; and on links (below): a relative link, a `kavun:` link that names
nothing the run declares, and a root-block heading whose anchor is an entry's name on the same page. A
`//kavun:enum` stops it too when its name is malformed, dotted outside its module's package (a module's enum,
`calendar.month`, is declared beside the module — core's own excepted — and needs that module declared, not exporting
a function of the enum's own name; a builtin module's package declares no undotted enum), a part of it a keyword, or another type's of the run, when it lists no element, an element twice, `_`, a keyword or a name that is
not lowercase snake_case, when its `values=` names no variable of the package or another key is written, and when it
is not on a package-level `var` of one name with no value.

Lists are single-level, and a list must be followed by a blank line: an unindented line right after a list item
continues that item (CommonMark lazy continuation), which the generator cannot tell from intent and does not refuse.

#### Native declarations are probed

The engine checks a script function's arguments and results against its header; a native's body enforces its own,
through the parameter readers. Three tests hold every native — every `Methods` entry, builtin and module function the
runtime tables hold, each declared by a function header — to its declaration:

| probe | holds |
| --- | --- |
| type probe (`TestNativeTypeProbe`) | every parameter (a rest by its first element), given a probe value of every type, has the outcome its declared type gives that value when stored (`core.TypeSet.Store`, the rule of [typed variables](language.md#typed-variables)): **accepted** — the call answers, or raises a kind that is a reason of the value, not of its type (`probeValueReasons`: `invalid_value`, `conversion`, `unsupported_format_spec`, `index_out_of_bounds`, `key_not_found`, `not_found`, `division_by_zero`, `not_mutable`, the JSON and binary codec kinds, `unpack_count`, `requirement`, `io`); any other kind fails (`invalid_index_type` on a key declared `any` is a type refusal by another name); a function given to a `function` parameter is accepted whatever the call raises (a callback's shape is no type); **accepted converted** — besides, the call answers what the call given the converted value answers (type and render, or the raise's kind); **refused** — the native raises `invalid_argument_type` for that parameter with the message the declared slot's store would raise, word for word (`(format) argument spec expects type string, got int`, under the member's name or the module-qualified one; one raised inside a callback names another function and is no refusal); **out of range** for an accepted type — `invalid_value`. Every call that answers a value answers one of the declared result type |
| default probe (`TestNativeDefaultProbe`) | a call without an optional parameter written with a default (`x = d`, `?x = d`) answers what the call given the default answers, and that call answers a value; the default's text is evaluated as the body of a function of the parameters before it, called with the values passed for them. A `?x` without a default answers what it answers given `undefined`; a `?x = d` given `undefined`, what it answers given `d`. The outcomes compare by type and render, a raise by kind and message. A group parameter (`[, T name]`) has no default and is not probed |
| result probe (`TestDocExamples`) | a `// =>` line of a doc example that calls the native its block documents answers a value of the declared result type ([Examples are tests](#examples-are-tests)) |

The probe values are one of every builtin type and of every module-owned type, three lambdas
(`func(x) { return x }`, `func(x) { return true }`, `func(a, b) { return true }`) and the other kinds of function,
the edges of the widening table (byte 0 / 65 / 200 / 255, an ASCII, a non-ASCII and an octet-escape rune, ints
outside the byte and the rune ranges, a surrogate, ±(2^53 + 1)) and a frozen copy of every container. The probes
call through the dispatcher, as `TestMemberArity` does; a member is called on a sample receiver of its type, a fresh
copy per call. A call passes the fewest arguments that reach the parameter and that only its own reading accepts;
every other argument is a probe value its declared type holds as is, searched until the call **answers a value**
(each parameter's values in turn, keeping the first with which the call answers) — so a native whose parameters take
only particular values (a rounding mode, a layout) needs given arguments. Both probes run in a temporary working
directory.

A native with an effect on the world is not called, by name (`probeWorldEffects`, `kavun_test.go`): one that ends
the run, changes its environment or working directory, waits, reads or writes a stream or the file system, runs,
starts or signals a process — every `fs` and `io` function, `os.exit`, `os.chdir`, `os.set_env` / `unset_env` /
`clear_env`, `clock.sleep`, `exec.exec` / `start_process` / `get_process`, and those members of `fs.file`,
`exec.command` and `exec.process`. The rest of the world modules (an environment read, the clock, a path lookup)
and the members that only read a handle are probed. A name in the list that is no callable fails.

Converting a native to a header follows two rules besides the probes': every parameter reader is given the
parameter's NAME as its position (`TextArg("format", "spec", …)`, never an ordinal such as `"first"`), so a refusal
names the parameter as the header does; and a text parameter read by `TextArg` — which takes text, a rune and a
byte — is declared `string` (§ 2's widening makes `string` accept `runes`, `bytes`, `rune` and `byte`), as the
readers' refusals say (`expects type string`). The readers word every refusal as a script function's typed
parameter does (`core.DeclaredTypeName` on the "got" side).

A body that accepts more or less than its declared type is the defect, unless its type page documents the
difference as deliberate. That case, and a native that cannot be probed generically, is an entry of
`nativeProbeExceptions` (`kavun_test.go`), keyed by the entry (`bool.format`, `fin.irr`), with its reason and what
the probes do instead: skip it (and nothing else), call it with given valid arguments for a count (`args`, a Kavun
array literal; the call must answer), call a member on another receiver of its type than the sample (`recv`, a Kavun
expression: `"2026-01-02"` for `parse_time`, which reads no layout on the sample), expect the documented outcome for one parameter and type (`cells`:
`accepts`, `invalid_argument_type`, `invalid_value`, `not_implemented` for a reading the page reserves, or
`invalid_index_type` for a key list whose keys the index refuses), expect every refusal of one parameter to raise
another documented kind with the declared slot's message (`refusedAs`: `invalid_index_type`, for `get` and `pick`,
the index's member twins), or not
hold one parameter's default (`noDefault`). An entry
without a reason, or one, a cell, an argument list or a `noDefault` name that no longer applies, fails the probes,
so the table cannot go stale; `TestNativeProbesCatchWrongDeclarations` pins that a declaration its body does not
keep — a parameter type, a result type, a default — is reported.

#### Reviewing declarations against the principles

The probes hold a body to its declaration; whether the declaration itself is right is a design rule, held by
review. This is the brief of every such review — the validator of a change that adds or rewrites `//kavun:`
directives, and a periodic cold read of the whole surface. Read [design_principles.md](design_principles.md) first,
then each changed directive beside its body and its type's page, and check:

1. **P-28, the real contract.** Is every parameter's type the set of values that make sense for that call — `any`
   only where every value does, `?` only where `undefined` is meant, a text parameter `string`, a callback
   `function`, a count or position `int`? Does a parameter that means an element, a key or a piece of the receiver
   take the receiver's type — on a text, by its role (a piece, a stored element `rune`, one matched or fill symbol)?
   Is the result flat and real (several results a named list)?
2. **P-28, one name across types.** Does a name shared with another type keep its meaning, its parameter names,
   readings and depths ([P-5](design_principles.md#p-5-one-name-one-template))? A parameter's type may differ only
   where the type's specifics require it, with the same meaning (`decimal.pow(int exponent)`: an exact power needs an
   integer exponent).
3. **P-29, the trailing default.** Is a `default` declared `[T ?default]` with the result `T ?name` (`any` where the
   result is any value), a conversion `func([T ?default]) T ?value`? Does the default answer only a miss — never
   rescue a misuse (a refused argument, a wrong type of key, a raise of the operation itself)?
4. **Conversions** ([P-26](design_principles.md#p-26-implicit-conversion-is-decided-per-type)). Does a free
   conversion take `any` and refuse an input with no counterpart with `conversion` (out of range included), and
   does a conversion-shaped member raise `conversion` for a value it cannot convert?
5. **P-6 / P-24 and the naming rules** for anything the change named or renamed. Does a lookup that can miss have a
   trailing default or a test to ask first (P-24)? Does any member unpack a collection given as one argument
   (P-11 — the caller spreads)?
6. **Purity.** Does the `pure` / `impure` word say what the body does ([purity.md](purity.md)): pure only where the
   answer depends on the arguments alone and nothing outside is read or written; an `_in_place` member or one that
   advances a stateful value `impure`?
7. **Constants.** Is a `//kavun:const` declared with the type its value holds, and named as a value (P-4)?
8. **The exception lists.** Every design-reason entry of `nativeProbeExceptions` (`kavun_test.go`) — a `cells`,
   `refusedAs` or `noDefault` part, a body doing by design what its declaration does not say — has a matching bullet
   in the Exception list of P-28 or P-29, and every such bullet has its entries; the entries that only help the
   probes build a call (`args`, `recv`, `skip`) need none, and neither does a deviation the header itself declares
   (P-29's `pick`, `get` and `fin.dated_rates.at` / `fin.dated_charges.at`: the probes read the header as written). A builtin serving a host type through a type hook (P-28's
   rule) has no entry: the probes hold no host type, and the header names the builtin types only.
9. **The type page.** Its prose and its examples say what the header declares: the types a parameter takes, the
   default's type, the result — a page still describing a reading the header no longer has is a finding.

Report each finding as one of three kinds, never mixed:

- **a violation** — the declaration breaks a principle and nothing documents why: name the native
  (`string.pad_start`), the principle, what is declared, what the rule asks for, and the behaviour change fixing it
  would make (what is accepted or refused after it);
- **an unlisted exception** — the declaration deviates on purpose (the type page documents it, or the body cannot
  do otherwise), but the principle's **Exception** list does not name it: name the native, the deviation and the
  documented reason, so the list can gain the entry or the behaviour can change;
- **a principle defect** — the rule as written contradicts another principle or the accepted design (a decision, a
  documented contract), so following it would be wrong: name the two statements, quote both, and what each would
  have the declaration be.

A finding is a statement for the author to decide, never a silent fix; where the code and a type page disagree,
say which and quote both.

#### Links

A doc block links by **what** it names, never by a page path — the pages are laid out by the docs tool, and an
embedder's docs link into Kavun's with the same links. A link is an ordinary Markdown link with a `kavun:` target:

| target | link |
| --- | --- |
| a type · its member · a heading of its block | `kavun:type/array` · `kavun:type/array/splice` · `kavun:type/string#undecodable-octets` |
| a module · its function or constant · a heading of its block | `kavun:module/fin` · `kavun:module/fin/irr` · `kavun:module/math/pi` · `kavun:module/fin#rate-and-charge-tables` |
| the builtins · a builtin | `kavun:builtins` · `kavun:builtin/range` |
| a hand-written page under `docs/` | `kavun:doc/embedding#handling-errors` |

Within a page, `#x` is the shorthand for the entry `x` of the same type, module or builtins (a member, a function,
a constant), else for the heading of its block whose anchor is `x`. A heading is named by its anchor, GitHub's slug
of its text (`## Rate and charge tables` → `#rate-and-charge-tables`); a heading of the block may not take an
entry's anchor. A relative target (`string.md`, `../../embedding.md`) is refused; an absolute URL (`https://…`) is left as it is.
`kavun-gen` checks every `kavun:` target against the declarations (except `kavun:doc/`, a file the docs tool checks
when it renders) — the run's own, plus, when the main module is not Kavun, Kavun's `kavun_reference.json` from the
Kavun module the run builds against, and each `-with <kavun_reference.json>` given (a name declared twice among them
is refused) — writes the shorthand in its `kavun:` form into the reference, and the docs tool renders each link
as a path relative to its page, or under the docs URL of a `-with` origin.

#### Examples are tests

A fenced ```` ```go ```` block in a doc block is a **standalone Kavun script**, and its comments say what it shows:

| line | claims |
| --- | --- |
| `expr // => <render>` | the expression's value renders as `<render>` — its `format()` spelling as an element (`[1, 2]`, `"ab"`, `u"ab"`, `bytes([1])`, `1.5d`, `date("2026-01-31")`, `undefined`); on an assignment, the assigned target's value |
| `stmt // Error: <kind>[: text]` | the statement raises an error of that kind (the text after the kind is prose); the script goes on with the next line |
| any other `// …` | prose |

A note may follow a render after ` — ` (`// => [1, 2, 3] — spreads`). A check comment goes on the line that ends its
statement, or alone on the line right after it when the statement is too long to share its line. A block that is
not a runnable script — placeholders (`len(x)`, `{ ... }`), a signature summary, a block that needs a host binding
or the previous block's variables — is fenced ```` ```go norun ````, optionally followed by the reason
(```` ```go norun — a signature summary ````); the page shows a plain ```` ```go ```` fence. Prefer a setup line
(`fin := import("fin")`, `t := t"2026-08-29T15:04:05Z"`) over `norun` when one line makes the block standalone.

The harness has three edges. A `// Error:` statement runs inside a closure, so a declaration on that line does not
reach the lines after it: bind first, then check the raising use (`x := …` on one line, `x.m() // Error: …` on the
next). A `// =>` checks an expression or an assignment only: a `defer`, `for` or `if` line cannot carry one (check a
value the block leaves behind instead), and a `defer` on an `// Error:` line would run when its closure returns.
An unexpected raise stops the block: the checks evaluated before it are reported with the raise, and the lines
after it are not checked.

The runner is package `reference/examples` (`examples.All` lists a reference's example blocks, `examples.Runner`
runs one and answers its checks and problems), so an embedder checks its own examples the same way
([embedding.md § Checking your doc examples](embedding.md#checking-your-doc-examples)).
`TestDocExamples` (`kavun_test.go`) enforces all of it for Kavun: it reads every example block of `kavun_reference.json`
through package `reference` (a block carries the line of its first code line, its declaration's `pos` the file; an
edited example is checked once `go generate ./...` has regenerated the reference, and `TestGeneratedInSync` fails
until then), runs each block that is not `norun` as one script — every module granted, an empty standard
input, output discarded, a temporary working directory — and fails, naming the example's file:line, on a block that
does not compile, a line that raises unexpectedly, a render that differs, and an `Error:` line that does not raise
that kind. The render is the binary's truth: a page that spells a value differently is the page to fix.

A `// =>` line whose expression is a call of the native the block documents — `x.name(…)` on a receiver of the
member's type, `m.name(…)` on the module for a module function, `name(…)` for a builtin — is also checked against the native's
declared result: its value must be of a declared type, as is (`any` holds
every value, a `?` result `undefined` too, `undefined` declares no value; several results are an array of as many
values, each of its result's type). This is the result probe ([Native declarations are
probed](#native-declarations-are-probed)); a line that calls something else (`x := true.format()`, a same-named
member of another type, a free conversion in a member's block) is not checked so.

## Kavun Language Conventions

This section defines conventions for naming, behavior, and design choices affecting the Kavun language itself.

### Properties vs Member Functions

For builtin scalar/container types, use **member functions for all operations**, including zero-argument operations.

- Use `len()` instead of `len`.
- Use `sum()` instead of `sum`.
- Use `min()` instead of `min`.
- Use `is_empty()` instead of `empty`.

Rationale:

- One mental model: `name(...)` always means "evaluate behavior now".
- Future-proofing: zero-arg APIs can later accept optional parameters without breaking style.
- Better chain consistency: methods compose predictably.
- Avoids ambiguity around computed properties vs stored fields.

Reserved use of properties:

- Properties are allowed for plain data objects/records/modules that expose stored fields.
- Builtin type capabilities should remain method-based.

### Naming Style

- Use `snake_case` for all member APIs.
- Use short, concrete verbs/nouns.
- Avoid abbreviations unless universally recognized (`len`, `min`, `max`, `avg`).
- Use verb-based names for transformations and aggregations, noun-based names for queries.

Examples:

- Transformations: `map`, `keep`, `sort`, `reverse`, `upper`, `lower`, `trim`
- Aggregations: `reduce`, `sum`, `avg`, `min`, `max`, `count`
- Queries: `len`, `is_empty`, `contains`, `index`

### Names from other languages

A name another language uses is a member only when it has one reading across the languages that use it, no other
meaning in Kavun, and no member already spells the operation — or it is half of a pair whose other half has no
spelling ([design_principles.md P-7](design_principles.md#p-7-a-member-name-exists-because-a-rule-generates-it)).
Otherwise it is never an alias: it raises `invalid_method`, and a row of the hint tables ([Writing
hints](#writing-hints)) names the Kavun spelling.

- Members by that rule: `any` / `all` / `none` (Ruby's `any?` / `all?` / `none?`), `take_while` / `drop_while`,
  `rsort`.
- Not members: `filter` — it keeps in JavaScript and Python (as Ruby's `select` does) while "filter out" drops;
  `keep_if` states it. `find` — the element in JavaScript, an index in Python's `str.find`; `first_if` / `index`.
  `append` — elements in Python, Ruby and Go (`append(s, x)`), joining sequences elsewhere; `push` / `concat`.
  `prepend` — its pair (elements in Ruby); `push_first` / `concat_first`. `partition` — two piles on a Ruby array, head / separator / tail on a
  string; `separate_if` / `split_once`. `tally` — `count_by`.

### No `to_` Prefix on Members

A member name never carries a `to_` prefix: the receiver already says what is being converted, so `to_` is pure
noise. It is `.upper()`, `.title_case()`, `.string()`, `.array()` — never `to_upper`, `to_title`, `to_string`.
The conversion family's shape is `x.T([default])`: the target type *is* the name.

`parse_T()` is the one prefixed family the convention reserves, and the exception is principled: it names a
*different reading* of the receiver, not a direction of travel. A prefix that distinguishes two readings earns
its place; a prefix that restates the receiver does not. Text ships two: `s.parse_time(layout[, default])` and
`s.parse_date(layout[, default])` read the text under a layout, beside the plain conversions `s.time([default])` /
`s.date([default])`, which read the canonical grammar like every other `x.T([default])`.

### Qualifiers Are Suffixes

A name is *verb first, qualifier after*: `push_first`, `index_last`, `trim_start`, `pad_end`, `sort_in_place`,
`slice_view`, `copy_shallow`. No member name is prefix-qualified — a vocabulary where most qualifiers trail and
one leads disagrees with itself.

The qualifiers come in one order: the operation and its variant (`trim_start`, `index_last`, `rsort`), then the
argument-role suffix (`_if` a test, `_by` a function whose result is compared or grouped on, `_with` a comparator),
then `_in_place` — `trim_start_if_in_place`, `index_last_if`, `rsort_by_in_place`. The argument-role suffixes are
stated in [design_principles.md](design_principles.md).

The positional vocabulary is `first`/`last` for elements and `_start`/`_end` for the ends of a sequence — never
`left`/`right`, which are visual words: an array has no left, it has a start. A *prefix* is at the start, so
`has_prefix`/`remove_prefix` sort with `trim_start`/`pad_start`.

### Predicate Prefixes (`is_`, `has_`, `can_`)

Boolean-returning members must use explicit predicate prefixes.

- State checks: `is_empty()`, `is_zero()`, `is_nan()`, `is_true()`
- Anchored/content checks: `has_prefix()`, `has_suffix()`
- `can_` is reserved for capability checks; no builtin uses it yet

Do not expose bare adjectives/nouns for booleans (`empty()`, `sorted()`, `zero()`).

A type is never a predicate: whether a value is of a type is the type test, `x is int` (syntax). The `is_`
builtins answer questions about a value that are no type, and two may sit next to a type test when they answer
different questions: `x is function` is the *type* test, `is_callable(x)` the *capability* predicate — a
host-defined callable type satisfies the second without being the first. The one-case divergence is deliberate and
documented.

### Mutating vs Non-mutating Methods

Default convention: methods are non-mutating and return new values where relevant.

- `sort()` returns a sorted copy.
- `upper()` returns a new string.

If an in-place variant is required, mark it explicitly with `_in_place`. The twin has the same argument
contract as its pure sibling, mutates the receiver's shared body (visible through every alias without
reassignment), and **returns the receiver**, so twins correspond: `y = x.m(args)` and `x.m_in_place(args)`
leave the same content in `x`. On a frozen receiver every mutating member raises the one error kind
`not_mutable` — `(member) type immutable-array is immutable` — so a script catches "I mutated a frozen value"
with a single kind test. The mutability check comes **first** in the body, before the types and values of the
arguments are read: a frozen receiver raises `not_mutable` whatever arguments it was given, once the dispatcher has
accepted their count (a wrong count raises `wrong_num_arguments` before the body runs). Next comes the view check,
also before the arguments are read: a twin that can change
its receiver's length raises `not_resizable` on a view (`slice_view`, a `chunk_view` chunk) — decided by member,
never by what the call would do; a twin that keeps the length writes into the existing storage (`copy` into the
elements, never a new slice installed), so it goes through a view into its source. A new twin is classified in
`TestViewFixedWindow` (design_principles P-32). Every error a twin raises names the twin itself
(`sort_in_place`, never `sort`), with the same argument wording as its sibling.

A twin exists only where three conditions hold: the receiver has a mutable heap body (not `string`, immutable
by construction; not `range`, which has no storage); the result is the receiver's own type (so `map`, `split`,
`chunk` never have twins); and the reuse is the whole receiver (so `repeat` has none — its result is n× the
receiver). The suffix is load-bearing at the optimizer layer: the mutable types derive method purity from it,
so an unsuffixed mutating member would be silently constant-folded — never overload a non-mutating name with
mutation.

Never provide two methods with the same base name where one mutates and one does not. Note that
`push`/`push_first` are **not** a twin pair — they are two operations at two ends; the twins are
`push`/`push_in_place` and `push_first`/`push_first_in_place`.

`_in_place` marks the mutating twin of a pure member on a data type. A member that only advances a stateful
module-owned value — `rand.generator`'s `draw_*`, `exec.process.wait`, `fs.file`'s members — has no pure twin: it
is named by its verb and declared `impure`.

This convention is a direct consequence of the [Purity Contract](purity.md): operators and methods must be pure by
default so the AST optimizer can fold constant subexpressions safely. On the builtin data types, impure operations
should be exposed as top-level builtin functions (registered with `Pure = false`); `_in_place` methods are the
last-resort escape hatch.

### Mutating vs Non-mutating Functions (Kavun-language, user-defined)

This is a **requirement**, not a recommendation: a Kavun function must not mutate any of its arguments' shared
body unless its own name carries the `_in_place` suffix. This extends the member-method convention above from
builtin types up to whole functions written in Kavun — since containers share their body across assignment and
argument-passing by design, a caller can only trust what a function does to what they passed by reading its
name, not its implementation.

```go
// Wrong: mutates the caller's array with no signal at the call site.
normalize := func(items) {
    items.sort_in_place()
    return items
}

// Right: the name tells the caller items will be mutated.
normalize_in_place := func(items) {
    items.sort_in_place()
    return items
}
```

A function that invokes a caller-supplied callback on its own arguments is held to the same rule: unless it can
guarantee the callback never mutates, it must be named `_in_place` too — a callback's behavior isn't known
until runtime, so it can't be assumed safe by default.

**Current status:** this rule is enforced today only by code review and this documented contract — the compiler
and VM do not yet verify it. Compiler-enforced checking is planned but requires a sound alias-tracing/interprocedural
static analysis (parameter alias tracking through a function body, propagated across calls to other user-defined
functions, with any runtime-supplied callback treated as unprovable/mutating by default) that hasn't been designed
yet. Until that
lands, follow this convention as a hard rule, not a "usually" — a violation won't be caught for you.

### Range/Slice Bounds: Inclusive-Start, Exclusive-Stop

`range()`, three-part slicing (`a[start:stop:step]`), and the `..`/`..:` range literal (`low..high[:step]`, see
[Range literals](language.md#range-literals)) all use the same bound convention: the start is inclusive, the stop is
exclusive. `1..5` and `range(1, 5)` both mean 1, 2, 3, 4 — never 5.

This was a deliberate choice, not just "that's what `range()` already did." The half-open convention (inclusive
start, exclusive stop) is the stronger engineering default independent of which language you're coming from — see
Dijkstra's ["Why numbering should start at zero"](https://www.cs.utexas.edu/users/EWD/transcriptions/EWD08xx/EWD831.html)
for the canonical argument:

- **Composes cleanly**: `a..b` followed by `b..c` covers `a..c` with no gap or overlap. An inclusive `a..b` would
  need `a..(b-1)` then `b..c` to compose the same way.
- **Empty ranges need no sentinel**: `a..a` is naturally empty. Inclusive semantics have no way to spell "empty
  starting at `a`" without something like `a..(a-1)`.
- **Length is just subtraction**: `stop - start`, with no `+1` anywhere to get wrong.
- **No boundary overflow**: an inclusive upper bound at a type's max value has no valid "one past the end" to fall
  back to (this is exactly why Rust needed a dedicated `..=` operator alongside plain `..`).

It also keeps `..` honest as *pure sugar*: `compileRangeExpr` (`compiler/compiler_impl.go`) compiles it to a call to
the exact same underlying `range` builtin as writing `range(...)` by hand, so it must mean exactly what `range()`
means. If `..` were inclusive while `range()` stayed exclusive, the sugar would have to translate `a..b` into
`range(a, b+1)` — which only makes sense for integers and breaks the moment `range()` grows support for another type
with no well-defined "successor" (a float, a decimal, a string).

Note this is "the same call" in the sense of always invoking `range`'s one true implementation, not "the same
identifier reference": `low..high` is a language construct, immune to a local `range := ...` reassignment, the same
way a `b"..."` bytes literal is immune to reassigning `byte` — see
[Shadowing builtins](language.md#shadowing-builtins).

### Modules and module-owned types

- **A builtin module** has a short, well-known, one-word lowercase name that is never a builtin identifier
  (`io`, `fs`, `regex`, `clock`), and is either *pure* (only computes; importable by default) or *world access*
  (needs a grant) — never both: a module is the grant unit, so world access splits into its own module (`os`,
  `fs`, `exec`). No function exists both as a module function and as a type member (`x.sqrt()`, not
  `math.sqrt(x)`), and no module is named after a type's plural. Arithmetic, powers, roots, logarithms and
  rounding are members of the number; `math` holds constants, trigonometry, the special functions and floating-point
  tools (`expm1`, `log1p`, `ldexp`, …). `float` and `decimal` agree on every member they share, but neither has to have
  what the other has. A codec keeps both directions together in its module
  (`hex`, `base64`: `encode` beside `decode`), so `bytes` has no `hex()` / `base64()` member; the format verbs `x`, `b`
  and `B` render octets the same way, as a display form.
- **A module-owned type** (one that exists only for one module) is named `<module>.<constructor>` in Kavun —
  `fs.file`, `exec.command`, `exec.process`, `rand.generator`, `fin.year_fraction` — and is built only by that
  module's constructor. On the Go side it lives in its module's package (`stdlib/fs/file.go`), registered by the
  module (`core.ModuleBuilder.Type`); its Go identifiers drop the prefix the package already gives
  (`fs.TypeFile`), while its type id keeps it (`value.FsFile`).
- **A handle on the world** (`fs.file`, `exec.*`) is equal by identity, has no `string()`, renders as
  `<type:detail>`, and every member is impure; **a value with text content** (`fin.year_fraction`) has `string()` and
  renders as the expression that builds it.

### One Name, One Template

A member name shared by two or more types means the same thing on each, so it has the **same signature template
on every type** — the same count set and the same parameter names — and code holding a value of unknown type can
call it without a type check: every conversion is `x.T([T ?default])`, including the total ones (the default is
then never used; its type is [P-29](design_principles.md#p-29-a-trailing-default-is-the-results-type-or-undefined)'s) and the same-type copies; every locator is `index(x[, default])`, every test locator
`index_if(pred[, default])`. A type may **lack** a member it cannot give meaning to — `dict` has no `index` (a key's
locator would be the key itself), only `index_if` — but never silently accept a narrower or different template. A different meaning under a shared name is a naming defect, not a
licence for a second template. `TestMemberTemplateParity` walks every `Methods` table and pins the mechanical
part — the same parameter names in the same readings and the same accepted counts on every type; its exception
table (name, types, reason) is the record of every documented divergence. The rest is a design rule held by
review ([P-28](design_principles.md#p-28-a-declaration-is-the-real-contract),
[P-29](design_principles.md#p-29-a-trailing-default-is-the-results-type-or-undefined)): two headers of one name
mean the same thing and are written alike, except the type of a parameter that means a part of the receiver,
which takes the receiver's type — any value on an array, an `int` on a range, a key (`string`) on a dict, on a text
by its role: a piece `string` / `runes`, a stored element `rune` (`push`), one symbol matched or used as a fill a
one-symbol `string` / `runes`: `contains(any x, any ...more)` on an array is `contains(int x, int ...more)` on a
range — and the trailing `default`, of the result's type: `first([any default])` is `first([int ?default])`.

- **A different form of input is a qualifier in the name**, never an overload of the template: `_between` takes
  the period as `start, end, convention` (`fin.dated_rates.accrue_between`, beside `fin.year_fraction_between`),
  `_in` takes a zone (`date_in`, `time_in`), `_equal` is `allocate`'s equal-ratio variant (`allocate_equal(k, n)`),
  `_residual` hands the rounding leftover to one share. A unit is part of the name (`int.time_ms()`), never an
  argument that would break the conversion template.
- **A type whose value is an operation takes the subject as its argument.** `regex` is a compiled
  operation, not a sequence: its `split(s[, count])` and `replace(s, repl)` read the subject `s`, not the
  receiver. Both entries share one reason in the exception table.
- **Leaving an exact type is rounding**, spelled `round(n, mode)`: `decimal`, `float` and `fin.year_fraction`
  — the last answers a `decimal`, since the exact type cannot hold a rounded result.

The free conversion builtins (`vm/builtins.go`) do not implement the conversions a second time: `T(x)` calls
`x`'s `T` entry through the dispatcher whenever the type has one, so the two spellings cannot drift. **The name is
the contract**: a member named after a conversion (`member.IsConversion`) is that conversion, so it is `pure`
`func([T ?default]) T ?value` — it answers exactly a `T` (an embedder's untyped `([default])` entry too: the
compiler reads `T(x)` as a `T`, unchecked), and its default is a `T` or `undefined` — `kavun-gen`
refuses any other declaration of it with file:line, and type registration (`SetValueType`, a builtin or
module-owned type's descriptor) refuses such a `Methods` entry unless it is pure with the template `([T ?default])`
or, in a table built by hand, the untyped `([default])` — the embedder decides: the design rules shape Kavun's own
declarations and are not enforced on an embedder's tables ([purity.md](purity.md#method-purity)). A module's own functions are not held to it: they are never conversions. The
free builtin keeps only what has no member: the zero value, the construction
parameters of its second argument, `undefined`, `record`, and an embedder type's hook fallback.
`TestFreeConversionParity` pins it.

### Arity and templates

Every callable — script function, builtin, module function, bound member, host closure — answers one pair:

| term | meaning |
| --- | --- |
| **arity** `N` | the count of required parameters |
| **variadic** | the callable also accepts more; the tail is its **rest** |
| accepts `k` | `k == N`, or variadic and `k > N` |
| render | the name, then `/N` fixed, `/N+` variadic ("N or more"): `<compiled-function:f/2+>`, `<builtin-function:min/1+>` |

A script function's rest is its last parameter, an immutable array (`[]` when nothing follows):
`func(a, b, ...c)` has arity 2 and is variadic; so is a script function with an optional parameter (`?x`,
`x = d`, which a call may leave out): `func(a, ?b, c = 1)` has arity 1. A native function's parameters are its
**signature template** — the parameter lists of its declaration, receiver excluded:

| grammar | example | pair |
| --- | --- | --- |
| names, typed or not | `(int width, string fill)`, `(width, fill)` | 2, fixed |
| optional group `[, T x]` | `(int width[, string fill])`, `([any default])` | 1 / 0, variadic |
| marked optional `?x`, `x = d` | `(int n, string \| rune fill = ' ')` | 1, variadic |
| rest `...name` | `(any first, any ...rest)` | 1, variadic |
| readings ` \| ` | `() \| (int stop) \| (int start, int stop, int step = 1)` | the fewest over the readings (0), variadic |

The arity is the fewest arguments the body accepts; variadic when it accepts more. Every reading must accept a
count no other reading does — `(a) | (b)` or `([a]) | ()` is refused: one spelling per shape, and readings that
share a count but differ by role belong in prose.

The dispatcher checks the floor from the template before the body runs (see [Implementing
members](#implementing-members-methods-tables)); a body keeps only a bound or a gap on its rest and refuses with
`core.ErrArgCount`. A wrong count raises `wrong_num_arguments` in one shape: a native callable quotes its
template — `(int) expected ([int ?default]), got (int, int)`, `(join) expected ([sep]), got (string, string)`,
`(range) expected () | (any x) | (int start, int stop, int step = 1), got (int, int, int, int)`; a script function quotes its parameter list as written, under its name —
`(f) expected (a, b), got (int)`, `(anonymous@q.kvn:3:9) expected (a, ...rest), got ()`, `(g) expected (any a,
?b, c = a * 2), got ()`; a callable without a template (a closure built with `core.SignatureOf`) states its pair —
`(f) expected 2 arguments, got (int)`, `(f) expected 2 or more arguments, got ()`. The `got` part lists the types
of the arguments passed (`core.StaticTypeName`), never their values; past eight it counts the others
(`got (int, int, int, int, int, int, int, int, …, 492 more)`). `core.ArgCountError` takes the arguments and only
reads them.

### Callbacks

A member that takes a function calls it in the **fewest form it accepts**, read from its pair, never from what
kind of callable it is (`core.CallbackForm`):

- an element callback gets the element when it accepts one argument, else `(index, element)` (a dict: the key,
  else `(key, value)`) — the forms `for` takes. The element callbacks are `map`, `flat_map`, `for_each`; the test of
  every `_if` member (`keep_if`, `remove_if`, `contains_if`, `contains_only_if`, `count_if`, `index_if`,
  `index_last_if`, `first_if`, `last_if`, `separate_if`, `replace_if`, `trim_if` / `trim_start_if` /
  `trim_end_if`, `split_if`, `split_once_if`); the quantifiers `any`, `all`, `none`; `take_while`, `drop_while`;
  and the function of every `_by` member (`sort_by`, `rsort_by`, `min_by`, `max_by`, `unique_by`, `dedup_by`,
  `group_by`, `count_by`);
- a `reduce` callback gets `(acc, element)` when it accepts two, else `(acc, index, element)`;
- a `sort_with` comparator gets two elements `(a, b)`, and must accept two arguments; it answers `true` when `a`
  goes first, and any other result than a `bool` raises;
- a `fin.root` / `fin.brackets` callback gets `x`, and must accept one argument.

No member defines a form of its own, and the result never depends on the form the callback took
(`first_if((i, x) => …)` answers the element).

Anything else raises `invalid_value` — a function is of the parameter's type whatever its shape, so the shape is a
reason of the value (`expects type f/1 or f/2, got <compiled-function:anonymous@q.kvn:3:12/0>`). A callback's
result of the wrong type (a test answering no bool) keeps its own kind. So
`func(x, ...rest)` and `func(...args)` get the element, and `min`, `int`, `"abc".contains`, `"abc".has_prefix` are
element callbacks like any lambda. **A lambda is the one way to call a callable in another form** — to choose the
form, reorder, fix or drop arguments: `xs.map((i, x) => f(x, i))`, `[2, 3].map(n => "7".pad_start(n, '0'))`. There is
no adapter builtin and no per-callable dispatch rule.

### Optional arguments

Two argument devices exist, and a member may use **one or the other, never both**:

- **The optional trailing `[default]`** — for members that can *miss*: `first(d)`, `min(d)`, `index(x, d)`, and
  every conversion `x.T(d)`. A miss answers the default instead of raising — a value of the answer's type or
  `undefined`, declared `[T ?default]` (every builtin type, every module-owned type and every builtin module's
  function).
- **The variadic set** — for members whose arguments are peers: `push(...items)`, `concat(...xs)`,
  `contains(x, ...more)`, `trim(...set)`, `split(...seps)`.

The two cannot share a member because no type test separates a second needle from a fallback: in `x.m(a, b)`,
`b` is a set member under one device and a default under the other. The mechanical test is *can this member
miss?* — if yes, it takes the default and is never variadic.

An **optional argument with a default value** (`join([sep])` — no separator means the empty separator;
`format([spec])`) is fine. A **behavior-switching scalar option** is not: an extra scalar that changes the
operation's meaning collides with the variadic reading (`split(",", 1)` would silently read the `1` as a second
separator) and hides a second operation under one name — give the second operation its own name instead
(`split_once` is the split-once spelling; `split` itself takes no limit).

A name has **one argument role**, never selected by the argument's type or by a flag: a value form takes values
(one argument is one thing; several are a set; a collection is spread by the caller, never unpacked by the
member), and a function argument has its own name — `_if` a test, `_by` a function whose result is compared or
grouped on, `_with` a comparator — unless the function is the operation's own subject (`map`, `reduce`, `any`,
`take_while`). The verb fixes whether an argument is an element or a sequence: on an `array`, `concat`,
`concat_first` and the prefix/suffix family take arrays, every other member takes elements, an array included.
A **contextual default** exists only where a reader states the call's meaning without the docs: `trim()` /
`trim_start()` / `trim_end()`, `split()` and the pad fill (text: whitespace ∪ NUL, the space; array: `undefined`).
Every other member of the match family requires its argument. The reasons are in
[design_principles.md](design_principles.md).
