# Extending types: implementing operators

This is the implementor-facing contract behind every builtin and embedder `ValueTypeDescr` in
`core/*.go` — the counterpart to [Purity Contract](purity.md) for a different obligation:
**how `BinaryOp`/`UnaryOp` hooks must behave so cross-type operator dispatch stays correct and
predictable.** Read this before implementing `BinaryOp`, `UnaryOp`, or `Equal` for any new builtin
type, or before registering an embedder type via `SetValueType` (type IDs 192–255) that participates in
operators at all. For what a *script author* sees as the result of any expression, see
[Type Reference § Members and operators correspond](types.md#members-and-operators-correspond) and each type's
Operators table under [reference/types/](reference/types/array.md) — this
document is implementation vocabulary a script author never needs.

## The problem this solves

Kavun's operators (`+ - * / % & | ^ &^ << >> < > <= >=`, unary `+ - ! ^`) dispatch through a
per-type `BinaryOp`/`UnaryOp` hook in `core.ValueTypeDescr`, one per builtin/embedder type, stored
in `ValueTypes[256]`. Unary `+` reaches `UnaryOp` as `tokens.Add`: a numeric host type answers it with the
operand (the builtin numeric types do), any other declines and so raises `invalid_unary_operator`. A naive lhs-only dispatch (call the left operand's hook, done) has two
recurring failure modes once more than one type wants to participate in the same pairing:

- **Asymmetric bugs.** If only the lhs type's hook can ever fire, `a op b` and `b op a` can only
  agree by accident — one side has to happen to implement the mirror image of the other's logic,
  and nothing enforces that they stay consistent: `byte(255) + 1` and `1 + byte(255)` would each
  answer whatever its own left-hand hook decided.
- **Implicit-conversion footguns.** A hook that calls a generic `other.AsX()` conversion instead of
  checking `other.Type` against an explicit allowlist will silently accept *any* type that happens
  to implement that conversion — including types that were never meant to participate at all. A
  string hook calling `rhs.AsString()` unconditionally would make `"a" + 5`, `"a" + true` and
  `"a" + array(...)` silently stringify instead of raising; a time hook trusting `other.AsTime()`
  instead of checking `other.Type == value.Time` would let `time(...) < "2024-01-01"` succeed,
  because `int`, `string` and `runes` all implement `AsTime()` for unrelated reasons.

The three-rule dispatch model below exists to make "exactly one type owns any given pairing, and
every other type either recognizes it too via a shared narrow mechanism or explicitly opts out" a
structural property of the code, not a matter of hoping every implementor got it right.

## The three-rule dispatch model

`Value.BinaryOp(vm, op, rhs)` (`core/value.go`) is a single-line dispatch — `ValueTypes[v.Type].BinaryOp(vm, v,
rhs, op, false)` — exactly like every other per-type hook (`CallNamedMethod`, `AccessIndex`, `Copy`, ...). All
three dispatch rules live inside the hooks themselves, not in `Value.BinaryOp`:

1. **Domain-specific (rule 1).** The lhs type's `BinaryOp` hook recognizes `other.Type` directly and
   implements the operation because it has a genuine, meaningful interpretation for that specific
   pairing. Hand-authored per pair; can be asymmetric (`time + int` defined, `int + time` not) or
   symmetric (`byte + int` both directions, same result either way). This is where the large
   majority of pairings live.
2. **Narrow safe-conversion (rule 2).** A small, closed mechanism reserved for pairings where "safe
   conversion" has one unambiguous meaning — pure magnitude/representation widening, no judgment
   call. A richer type declares "I safely accept this narrower type" and converts it on the way in
   (e.g. `float` accepts `int`; `rune` accepts `byte` in `-`, ordering and `==`, reading the byte as text
   first — the total `rune(b)` conversion: ASCII as itself, `0x80`–`0xFF` as the octet's escape
   `U+DC80`–`U+DCFF`, never its Latin-1 code point; `bytes`/`runes`/`string` each accept their scalar). By default the narrower type must **not** also claim the same
   pairing via rule 1/2 in the other direction — it declines via rule 3, the richer type's reflected
   branch answers, and the semantics live in exactly one place. The one sanctioned exception is a
   deliberate performance mirror — see "Mirrored ownership" below.
3. **Reflected delegate (rule 3).** If a hook applies neither rule 1 nor rule 2 for this
   `other.Type`, **the hook itself** calls the other type's hook directly, with the operands
   swapped and a `reflected: true` flag, and returns whatever comes back:
   `ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)`. This gives the other type a fair shot via
   its own rules 1/2. There is no central retry point — every hook that might need rule 3 performs
   this call itself, in its own non-reflected branch, on any type/op it doesn't recognize as its
   own.

No shared rank/arbiter data structure exists anywhere in this model — every family resolves via
rule 1 and/or a couple of rule 2 declarations. See `docs/types.md` for the concrete per-family
outcomes this produces.

## The shape every hook follows

Every `BinaryOp` implementation is structured as **two separate top-level cases**, not one switch
threaded with the `reflected` flag:

```go
func xTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		// v is the original rhs (self, playing receiver); other is the original lhs. Every case
		// here computes "other OP v". This branch is TERMINAL: it either answers or returns a
		// real error — it must never delegate further.
		switch other.Type {
		// ... whatever this type answers for when it's the delegate target ...
		default:
			return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
		}
	}

	// v is genuinely the lhs; other is genuinely the rhs. This branch performs rules 1/2, and rule
	// 3 (delegate) on anything it doesn't recognize.
	switch other.Type {
	// ... this type's own rule 1/2 pairings ...
	default:
		return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
	}
}
```

This is deliberate, not incidental style: the set of types/ops a hook answers for genuinely
differs by direction (a non-commutative operator like `-`, or a pairing that's only ever valid one
way, means the reflected and non-reflected cases are *not* mirror images of each other — see
"non-commutative and one-directional pairings" below). Writing them as one shared switch with
`reflected` checked inline invites exactly the class of bug this shape exists to prevent: a branch
that forgets to check the flag. `core/rune.go`'s `runeTypeBinaryOp` and `core/byte.go`'s
`byteTypeBinaryOp` are the canonical examples to copy from.

Most types' reflected branch is a bare, one-line decline — nothing ever delegates into them,
because they either recognize both directions of their own pairings directly (`int`, `float` and
`decimal` each implement their own side of `int op float`/`int op decimal`, so neither ever needs
the other to answer for it — the deliberate mirror described under "Mirrored ownership" below) or
answer everything on their own non-reflected side (`bool`, `record`).
Real reflected-branch logic is only needed by types that another operand's decline can land in: the
text sequence types answer for a scalar-on-the-left (`b'a' + "bc"`, `'a' + u"bc"` — the scalar takes
the sequence's type), and `dict` answers for `record + dict`. `array`'s reflected branch is a bare refusal:
`+` joins two arrays, and an array on the left answers that itself, so `3 + [1, 2]` raises
`invalid_binary_operator`. In the text family the RECEIVER —
the left operand — decides the result type, so each sequence type handles every text operand in
its own NON-reflected branch (`"ab" + u"cd"` is string's cell and answers a string); a sequence
type's reflected branch therefore only ever sees scalars and comparisons. Trace who might delegate
into a given type before assuming its reflected branch needs real logic; `record`'s is a bare
decline because `dict` always answers itself and never delegates into `record`.

A reflected branch that does real work must still honour the universal contracts: an `error` on the
left raises through every operator, never becomes an operand of the type's own reading. (`undefined` never
reaches a reflected branch — its own hook refuses the pair without handing over.)

### The VM parameter

The hooks that can build a value whose size follows the data or a number — `Copy`, `UnaryOp`, `BinaryOp`,
`Iterator`, `Append`, `Delete`, `Slice`, `SliceStep`, `Gather` — receive the running VM as their first parameter,
the layout a member function has (`func(vm core.VM, v core.Value, …)`); `Call`, `CallNamedMethod`,
`AccessNamedProperty` and `AssignNamedProperty` receive it too, and so does `Contains` (the `in` operator), whose
comparisons can run long over a nested value: comparing through `core.EqualChecked(vm, …)` polls the run's abort.
The hooks that only answer a question about the value (`Len`, `IsTrue`, `Equal`, `AccessIndex`, the `As*`
conversions, …) do not. The VM is passed so
that what such a hook allocates is accounted to the run that asked for it: pass it on unchanged to every hook or
member you call (`ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)`, `e.Copy(vm, true)`), and never keep it
beyond the call. It is `nil` when Go code calls the hook outside a run (a host converting or copying a value
itself): a hook must accept a nil VM and does not need one to do its work.

### Charging the memory budget

A run may be given a memory budget (`vm.Limits.MaxMemory`): the bytes it may hold, estimated. Every allocation
a Kavun body makes is charged to it, and a host type's hooks and a host native's body charge theirs the same way,
with `core.Charge(vm, name, n)` — the VM the hook or native received, the operation's name for the message, and
the estimated bytes — ALWAYS BEFORE the allocation it pays for:

```go
if count < 0 || count > maxCount { // your argument's own ceiling (makeslice panics): a recoverable invalid_value
    return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(%s) count out of range: %d", name, count))
}
if err := core.Charge(vm, name, core.ArrayFootprint(int(count))); err != nil {
    return core.Undefined, err // the fatal memory_limit: nothing was allocated
}
out := make([]core.Value, count)
```

A result built in steps, whose final size is not known up front (a filter, an expansion, a reader), charges each
growth step before it is made, with a `core.Growth`: it charges the result's cumulative size, so a result that
cannot fit is refused at the step that would pass the budget:

```go
var g core.Growth
for _, e := range elems {
    if keep(e) {
        if err := g.Grow(vm, name, core.ArrayFootprint(len(out)+1)); err != nil {
            return core.Undefined, err
        }
        out = append(out, e)
    }
}
```

- **What to charge**: the estimated size in bytes of what you make, from the estimates in `core/footprint.go`
  (`ValueSize`, `StringFootprint(n)`, `ArrayFootprint(n)`, `BytesFootprint(n)`, `RunesFootprint(n)`,
  `MapFootprint(n, keyOctets)`, …) or your own Go sizes. An estimate is enough.
- **When**: before every growth of what the run can hold — a new value, whatever its size comes from (a number,
  or data already held: a value shared many times can be copied many times), and also a write that adds an
  entry or an element to a container (an in-place push, a new key), even when each one is small. A path that
  grows held data without charging lets a script grow it without the budget noticing. A transient Go buffer that
  the run never holds (a scratch slice freed before the hook returns) needs no charge.
- **The error**: a non-nil error is the fatal `memory_limit` (category system; no `recover()` sees it). Return
  it unchanged — never wrap it, translate it or swallow it.
- **A nil VM charges nothing**: Go code calling a hook outside a run passes `nil`, and `core.Charge` and
  `Growth.Grow` answer nil. Without a limit (`MaxMemory` 0, the default) a charge is an addition and a comparison.
- **Renders**: a `format([spec])` member is `return core.FormatWithSpec(vm, v, id, args)`, which charges the render
  (`core.ChargeFormat`: `core.RenderBudget`'s estimate, a shared body counted per occurrence, plus the spec's width)
  before your `Format` hook builds it. Your `String` / `Format` / `EncodeJSON` hooks take no VM: a hook that renders
  more than the value holds charges nothing itself — the callers that render a run's values estimate first.
- **A typed default** read through `core.WithDefault` / `core.ConvDefault` is converted without a charge: the copy is
  bounded by the argument the script passed.

A host native that calls back into the script (a callback argument, `vm.Call`) and KEEPS what the callbacks answer
until it returns — a map's results, the keys of a sort, an accumulator — also makes them part of what the run holds
for the duration of the call. The run is measured while a callback runs (whatever the callback allocates is
charged), and the values your native keeps in Go variables are not reachable from the script: register them with
`core.PushRoot` (a slice, read through the pointer at every measurement, so one that grows with `append` is seen
whole), `core.PushRootFixed` (a slice made at its full length and filled by index: no pointer, so nothing moves to
the heap) or `core.PushRootValue` (one value), and end the registration with `core.PopRoot` on every exit:

```go
out := make([]core.Value, 0, len(elems))
core.PushRoot(vm, &out) // the results so far, while the next callback runs
defer core.PopRoot(vm)
for _, e := range elems {
    r, err := fn.Call(vm, []core.Value{e})
    if err != nil {
        return core.Undefined, err
    }
    out = append(out, r)
}
```

Registrations are LIFO: pop what you pushed, in reverse order, before you return (a `defer` right after the push
does it on every path). The VM drops whatever is left when a run ends, so a native that stops in a panic leaves
nothing behind. A nil VM does nothing; without a limit a registration is an append and a pop. Values your native
only reads from its receiver or arguments need no registration: the run holds them already.

### Reporting what a value holds

A run with a memory budget measures what it holds by walking its values (see
[Limiting a run](embedding.md#memory)). The builtin types are walked directly; a value of your type counts
`core.HostValueSize` (64 bytes) and nothing it references is seen — unless its descriptor sets the optional
`Footprint` hook, which reports the bytes of the value's own body and hands the walk every `core.Value` it holds:

```go
Footprint: func(v core.Value, visit func(core.Value)) int64 {
    t := (*Table)(v.Ptr)
    for _, row := range t.rows {
        visit(row) // counted with everything else the run holds; a body shared elsewhere counts once
    }
    return int64(unsafe.Sizeof(Table{})) + int64(cap(t.rows))*core.ValueSize
},
```

- **Own bytes only**: answer the body's size, estimated with the `core/footprint.go` sizes or your own Go sizes;
  never count a `core.Value` you pass to `visit` — the walk counts it, once however many values share it.
- **Quick and quiet**: the hook runs during the pause of the run that is measured, on its goroutine. It must not
  call back into the run, change the value, allocate much, or keep `visit` after it returns. It may be called once
  per reference to the value (a value of your type is not marked as visited), so keep it proportional to the body.
- **No error**: the hook answers a size; it never fails and never panics.

### Nesting depth

A hook that walks into the values your type holds (rendering, equality, a deep copy, encoding) recurses through
`Value.String` / `Value.Equal` / `Value.Copy` / `Value.EncodeJSON`, and each builtin container it reaches walks its
own parts with the bound `core.MaxNestingDepth` (10 000 levels; past it the fatal `stack_overflow`, see
`core.NestingError`). The count restarts below your type: a value that holds itself only THROUGH your type is your
hook's to bound — count your own levels, or refuse a value that holds your instance.

### JSON output

`json.encode` writes what your `EncodeJSON` hook answers as it is, escapes included, checked as JSON: output that is
no single JSON value, holds invalid UTF-8 or a lone surrogate escape raises `json_encoding`, naming your type and the
path to the value (`.a[0]: (hooked) its JSON is invalid: unexpected EOF`). The one lone surrogate escape accepted is
`\udc80`–`\udcff`, the escape `json.encode` writes for an octet that is not a symbol (what `Value.EncodeJSON()`
answers for such a `string` your hook encodes) and `json.decode` reads back as that octet. When the script asks for an
indent, your output is re-indented with the rest, so the hook need not indent (any JSON whitespace it writes is fine).

**Duplicate names are your contract.** An object in your output holds each member name once: `json.encode` does not
check it (a dict's or record's names are unique by construction, and checking every host object would slow every
encode), so output such as `{"a":1,"a":2}` is written as it stands — and `json.decode` refuses it when it reads it
back.

The hook's signature is the same for every caller: `Value.EncodeJSON()` on a value of your type answers your hook's
bytes as written, unchecked, while on a builtin container holding one it checks them as `json.encode` does.

### A hook must never panic

A hook signals every failure by returning an error — `errs.NewInvalidBinaryOperatorError`,
`errs.NewInvalidArgumentTypeError`, and the rest of the `errs` constructors. A Go panic is not a signalling
path: it is a defect in the host type.

From a `BinaryOp` hook, `invalid_binary_operator` means **these types never work together** under the operator, whatever
their values; a pair the operator takes, with a value it cannot handle, raises another kind (`invalid_value`,
`division_by_zero`, …). The compiler's static relations between the builtin types (`core.OrderTypes`) are held to the
hooks on that reading (`TestOrderTypesMatchesRuntime`). A host type is in no relation: its operators are decided at
run time.

The runtime contains one anyway. `VM.Run` recovers a panic from anywhere inside a run and answers a **fatal**
`internal` error carrying the panic text and the script's stack trace, so a defective hook cannot take the host
process down. Fatal means the script's own `recover()` never sees it — the script did nothing wrong and has
nothing to handle. Treat such an error as a bug report about the host type, not as a condition to catch.

The same containment applies to a slice index, a nil dereference or a type assertion inside a hook. Do not rely
on it: validate arguments and answer an error, so the failure reads as a script-level diagnosis instead of
`internal: panic: runtime error: index out of range`.

### A native that blocks must be cancellable

`VM.Abort` (and a `RunContext` deadline) is polled only at loop back-edges, script-function calls, callback
elements and every 4096 parts an operation walks inside a value (`core.EqualChecked`, a deep copy, a render), so a member, builtin or hook that blocks in Go would hold the host past its deadline. Such a function selects on `vm.Context().Done()` — the run's context,
cancelled by the abort, never nil — releases what it waits on, and answers `core.ErrAborted`:

```go
func waitFor(vm core.VM, args []core.Value) (core.Value, error) {
    select {
    case r := <-work:              // whatever the native waits on
        return core.IntValue(r), nil
    case <-vm.Context().Done():
        stopWork()                 // release it: stop the timer, kill the child, close the connection
        return core.Undefined, core.ErrAborted
    }
}
```

Return `core.ErrAborted` as-is: never wrap it into an `errs.Error` (it is deliberately left
untranslated). Not being an `*errs.Error` makes it fatal, so no `recover()` or `defer` in the script sees it, and
`Run` answers it as the abort it is — no error (`RunContext` answers `ctx.Err()`). Answer it only when
`vm.Context()` is done: from a run that was not aborted, `Run` reports it as a fatal `internal` error. The same
holds for an error a `VM.Call` answers your builtin: return it unchanged — besides the abort, it may be the
`*core.ExitError` of an `os.exit` in the callback, which ends the run the same way.

### A frozen value changes nothing

Immutability lives on the value's header (`core.Value.Immutable`), and its meaning is the same for every type: **a
frozen value changes nothing it holds**. A host type keeps that contract itself:

- **A type whose members or hooks change the value is created mutable** (`Immutable: false`). Creating such a value
  frozen would leave `freeze` meaningless for it: every frozen copy would go on changing.
- **Every member or hook that changes the value refuses a frozen receiver** with `not_mutable`, checked first —
  before the arguments are read, before anything is written: `if v.Immutable { return core.Undefined,
  errs.NewNotMutableError(name, v.TypeName()) }`. The message is `(name) type T is immutable`, with the name your
  refusal passes and the type name the value renders: a frozen builtin container's `T` is its `immutable-` name
  (`(sort_in_place) type immutable-array is immutable`), a module-owned type passes its member's context as `name`
  (`(rand.generator.draw_int) type rand.generator is immutable`). A handle on the world is simplest kept to one
  rule — **a frozen handle answers reads only**: `fs.file`'s `name` and `stat` work frozen, every other member
  refuses.
- **A function that changes such a value given as an argument refuses a frozen one** the same way:
  `core.FrozenArgError(name, param, v)` (`(uuid.v4) argument g is a frozen rand.generator: the call changes it`).
- **`freeze` answers what the `Copy` hook copies, frozen** (`Value.Freeze`: `Copy(vm, true)`, then the header marked;
  so a `Copy` that thaws — answers a mutable header — still freezes correctly).
  A type whose state can be copied implements `Copy`, so `freeze(x)` is independent of `x` and `copy` thaws it
  (`rand.generator`). Without a `Copy` hook (the default answers the value itself) `freeze(x)` is the same body with a
  frozen header, sharing it with `x` — right for a handle that cannot be duplicated (`fs.file`, `exec.process`).
  Declare the `freeze()` member as `return v.Freeze(vm)` so the two spellings agree. A value that holds a function
  holds it, not what it reaches: `freeze` does not freeze a bound member's receiver or a closure's captured variables.

A source module's scope is frozen in place when its initialisation ends ([language.md §
Modules](language.md#modules)): every value it reaches gets a frozen header, whatever its type — through a
function's receiver and captured variables too. The contract above is
what makes a value of your type safe there — a type that ignores the flag keeps changing inside a module that is
meant to hold nothing that changes. Like the purity contract ([purity.md](purity.md)), it is documented and held by
review, not checked: the runtime cannot know which of a type's members change it.

## Declining vs. delegating

There is no shared "decline" sentinel error, and nothing inspects a hook's return value to
decide whether to retry — `Value.BinaryOp` doesn't see any of this, since it's a single dispatch.
"Declining" means something different depending on which of the two top-level branches you're in:

- **In the non-reflected branch**, declining a type/op combination means performing rule 3
  yourself: call `ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)` directly and `return` its
  result exactly as given — success or error, don't inspect or reformat it. The callee is
  responsible for producing the final, correctly-ordered answer.
- **In the reflected branch**, declining means the pairing is genuinely invalid — return a real,
  final `errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())`. Note the
  argument order: `other` (the original lhs) first, `v` (the original rhs, self) second — this
  reconstructs the order the caller actually wrote, since inside a reflected call `v` and `other`
  have swapped roles relative to the written expression. Never delegate further from here: the
  reflected branch is the end of the chain by construction, which is also what makes rule 3
  terminate without a loop guard — a genuinely invalid pairing bounces at most once (non-reflected
  decline → the other side's reflected branch → real error), never twice.

**One exception, an optimization, not a new mechanism:** if a hook recognizes `other.Type`
generally but knows *no* operator the delegate could support applies either — `byteTypeBinaryOp`'s
bitwise-with-`bool` case is the concrete example: `bool` is a type `byte` has a real relationship
with (arithmetic, ordering), but `&` `|` `^` take two bools or two numbers, never a mix, so delegating to `bool`
would just pay for a hop that's certain to fail — the hook may reject directly instead of
delegating. This is a hard-won judgment call about a *specific, known* type/op combination, not a
general license to skip delegation for anything that looks unlikely to work; when in doubt,
delegate.

## Mirrored ownership — the sanctioned hot-path deviation

The base rule is single ownership: one type implements a pairing, the other declines via rule 3, and
the semantics exist in exactly one place. Delegation costs one extra indirect hook call, invisible
everywhere except the arithmetic inner loop of a running script — so **a pairing may be implemented
on both sides for performance**, and the numeric family already is.

`int op float` and `int op decimal` are implemented twice: once in `intTypeBinaryOp`'s non-reflected
branch (`core/int.go`'s `value.Float`/`value.Decimal` cases) and once in
`floatTypeBinaryOp`/`decimalTypeBinaryOp`'s own `Int` cases. `int` is by far the most common lhs in
real scripts — `x * 0.05d`, `i + 1.5` — and the mirror saves the delegate hop on every one of them,
the same motivation as the `int`/`int` fast track in the VM's `OpBinaryOp`. The consequence is that
neither `float` nor `decimal` ever *receives* an `int` in its reflected branch — nor a `bool` or a `byte`, which
answer their own pairings non-reflected (each widens through `int`); those branches exist only for `rune` and the
`decimal`↔`float` ordering bridge.

The secondary win is that no arithmetic in the numeric family is written with inverted operands. A
reflected branch has to compute `other OP v` while `v` is the receiver — cheap and obvious for
ordering (`core/decimal.go`'s reflected branch uses `r.LessThan(*l)`), but for `-`, `/` and `%` it
means every expression written backwards, in the one branch nothing but a test can check. The mirror
keeps every arithmetic implementation in the "`v` really is the lhs" orientation.

**If you mirror, these are the obligations — all of them:**

- **Both copies produce identical results, including the result type.** A mirror is an optimization,
  never a place to differ: `int + decimal` and `decimal + int` both yield `decimal`, `int / float`
  and `float / int` both yield `float`.
- **Keep the operator allowlists in lockstep.** `decimal`'s arithmetic accepts `Decimal`/`Int` and
  deliberately not `Float`; `int`'s mirror accepts exactly `Decimal`, no more and no less. If one
  side gains or loses an operator, the other changes in the same commit.
- **Cross-reference both copies in the doc comments.** Each side names the other — the comments on
  `intTypeBinaryOp`, `floatTypeBinaryOp` and `decimalTypeBinaryOp` are the pattern to copy — so
  nobody edits one half without discovering the other.
- **The mirrored type's reflected branch declines the mirrored type.** Once both sides own the
  pairing directly nothing delegates, and an unreachable case left in a reflected branch is dead
  code that invites drift. `int`'s reflected branch answers only for `bool`.
- **Test both directions in `value_binaryop_matrix_test.go`, non-commutative operators especially.**
  Test the *result*, never which side answered: which hook handled a row is precisely the
  implementation detail a mirror makes unobservable, so asserting it would only pin today's
  optimization decision in place. `a - b` vs `b - a` and `a / b` vs `b / a` are where an inverted
  mirror hides.

**Do not mirror by default.** Two copies of a pairing is two places to get it wrong, and the reason
to pay that is a hot path, not symmetry for its own sake. Everything outside the numeric family —
the sequence/text rank chain, `dict`/`record`, `byte`/`rune` against `int` — keeps single ownership,
and so does `Equal` even within the numeric family: `intTypeEqual` has no `Float`/`Decimal` case at
all and delegates up (see "`Equal`'s one-hop delegate mechanism" below). `==` has no operand order
to invert and no per-operator allowlist to keep in sync, so a mirror there would buy only the hop,
which hasn't been judged worth a second copy.

## The `reflected` flag — why it matters

When `reflected` is `true`, this call is rule 3's retry: the hook is being asked to evaluate
`originalLhs op originalRhs`, but `v` here is what was originally the *rhs*, and `other` here is
what was originally the *lhs*. For a commutative pairing this distinction doesn't matter. For a
**non-commutative** operator (`- /` and friends), it matters a great deal — from `core/rune.go`'s
actual `Int` handling, non-reflected and reflected side by side:

```go
// non-reflected: v (self) is the real lhs, other is the real rhs — "rune - int" is defined
// (offset backward, stays rune).
case value.Int:
    l, r := int64(v.Data), int64(other.Data)
    switch op {
    case tokens.Sub:
        return RuneValue(rune(l - r)), nil
    // ...
    }

// reflected: other is the real lhs, v (self) is the real rhs — "int - rune" has no natural
// "position minus offset" reading (contrast rune - int above), so Sub isn't among the cases this
// branch handles at all, and it falls through to the terminal decline.
case value.Int:
    l, r := int64(other.Data), int64(v.Data)
    switch op {
    case tokens.Add:
        return RuneValue(rune(l + r)), nil
    // no case tokens.Sub here — reaches `default:` and declines.
    }
```

Because the two branches are separate switches (see "The shape every hook follows" above), a
one-directional pairing like this is expressed simply by **omitting** the case from the branch
where it doesn't apply — there's no `if reflected { decline }` scattered inside a shared `Sub`
case to remember. The same pattern covers operator families with **no reflected direction at
all**: sequence removal (`-`) only ever means "remove from the lhs sequence," so
`stringTypeBinaryOp`/`bytesTypeBinaryOp`/`runesTypeBinaryOp`'s reflected branches simply have no
`tokens.Sub` case anywhere in their switches — any reflected call for `Sub` falls straight to the
terminal decline, by the same structural omission, not a special check.

**When writing a new hook:** if an operator is commutative and your logic is symmetric either way,
give it the same case in both branches (or compute from `other`/`v` symmetrically). If it's
non-commutative, or your type's pairing with the other side has no meaning in one particular
direction, that direction's branch simply omits the case — never assume `v op other` is what the
caller actually wrote just because you're in the reflected branch too.

## The implementor contract: never wildcard-match `undefined`

**The one hard, cross-cutting rule every implementor must uphold**, builtin or embedder alike: a
rule-1 (or rule-2) match must never be a wildcard that silently includes `undefined`.

For the common case — your rule 1 logic is an enumerated list of specific `other.Type` values
(e.g. `time` matching `int`/`time`, `byte` matching `int`/`byte`) — this is automatic and requires
no extra code: `undefined` simply isn't in your list, so your non-reflected branch naturally
delegates to it via rule 3, and `undefined`'s own hook always matches and **raises**
`invalid_binary_operator` (`x op undefined` and `undefined op x`, for any `op` other than `==`/`!=`,
regardless of which side triggered the call). `undefined` answers questions about itself — equality,
membership as the element looked for, truthiness — and an operator that needs its value has none to
use, so it refuses, with one message for every pair that names the way out:

```go
// core/undefined.go — never inspects the other operand's type: every pair is refused the same way
// (the left and right operands as written; an error operand outranks undefined's guidance).
func undefinedTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, undefinedOperandRefusal(op, other, v)
	}
	return Undefined, undefinedOperandRefusal(op, v, other)
}
```

It becomes a real, explicit obligation only for a type whose rule 1 is itself phrased as a broad
catch-all over "any type I don't otherwise specifically recognize" — where declining would mean
implementing some *other* real behavior for the catch-all, not just handing off. Today, no builtin
type does this: `error` (`core/error.go`) is the type that looks like a catch-all at first glance,
but its actual contract is to have **zero** special-casing, because its "catch-all" is *always* to
delegate, never to compute a value of its own:

```go
// error has no rule-1/rule-2 pairing with anything, in either direction — every non-reflected case
// delegates unconditionally, so that undefined's own BinaryOp, which never itself declines, gets a
// chance to claim it (the "error declines to undefined" contract: the pair is refused once, by
// undefined's hook, as an error operand's pair). The reflected branch is terminal like every other hook's.
func errorTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}
	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}
```

`defaultBinaryOp` (`core/tools.go`) — the fallback for any built-in slot or embedder type that
doesn't override `BinaryOp` at all — follows the identical shape for the identical reason.

If you ever *do* write a hook whose non-reflected branch wants a genuine broad "anything else"
behavior (a real computed value, not a decline-or-delegate), you must explicitly check
`other.Type == value.Undefined` and delegate before applying that behavior, so `undefined`'s
guarantee (an operator that needs its value raises, with the same message for every pair) still holds
no matter what other types exist in the runtime.

**No other cross-type obligation exists.** A type is otherwise completely free to recognize exactly
the `other` types it chooses to via rule 1/2, and delegate (or, per the narrow exception above,
reject) everything else — there is no requirement to support any particular operator, or to be
symmetric with any other specific type.

## `Equal` is a separate, narrower mechanism — not `BinaryOp`

`==`/`!=` **never reach `BinaryOp`/`UnaryOp` at all.** The VM's `opcodes.Equal`/`opcodes.NotEqual` opcodes
dispatch to the separate `Value.Equal(rhs Value) bool` hook (`core/value.go`) — after one check of their own, the
refusal of an operand of the builtin `function` type (`core.EqualOperator`; see [A callable host type keeps its own
equality and truth](#a-callable-host-type-keeps-its-own-equality-and-truth)) — and unary `!` (`UnaryNot`) calls `Value.IsTrue()` directly — neither goes through the dispatch model above. This
is a real, easy mistake to make when writing type tests or new hooks: don't implement `==`/`!=`
semantics inside `BinaryOp`, and don't test them by calling `v.BinaryOp(vm, tokens.Equal, rhs)` — call
`.Equal()` directly.

### `Equal`'s one-hop delegate mechanism

`Equal`'s signature is `func(v Value, other Value, final bool) bool` — no error return, ever: the hook
answers every pair it is given, so an unrecognized `other.Type` means `false`, never a runtime error, matching
every type's behavior (`array() == 5`, `1 == "foo"`). The one refusal of `==`/`!=` — an operand of the builtin
`function` type — is made before any hook is called; `Value.Equal` likewise answers a pair with such a value on
either side (the slot rule) without asking a hook.

`final` is `Equal`'s counterpart to `BinaryOp`'s `reflected` flag, but simpler — equality doesn't
care which operand is which, so there's no direction to track, only "has this already had its one
chance to delegate." `Value.Equal` (the entry point) always calls in with `final: false`:

```go
func xTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case <own type>:
		return <direct comparison>
	case <types this type recognizes directly>:
		return <convert other into this type's domain, compare>
	default:
		if final {
			return false
		}
		return ValueTypes[other.Type].Equal(other, v, true)
	}
}
```

If a type doesn't recognize `other.Type` and isn't already `final`, it takes one delegate call —
`ValueTypes[other.Type].Equal(other, v, true)`, giving the other side a chance to recognize *this*
type instead — with `final: true`, so that call must decide immediately, no further delegation. This
bounds delegation to exactly one hop in either direction: at most **A asks B, B answers (or declines
to `false`)** — never a chain.

**The delegate is mandatory, not a design decision.** Every `default` arm delegates unless `final`,
whatever `other.Type` happens to be — including a type with nothing "above" it in the builtin
hierarchy, and including the container and identity-semantics types (`array`, `dict`, `record`,
`time`, `error`, `int_range`, the iterators, `compiled_function`, `format_spec`) whose only
recognized pairing is their own type. "Nothing among the builtins could answer differently" is a
closed-world argument, and `ValueTypes[256]` is open: embedder types register at IDs 192–255, a
builtin's `switch other.Type` allowlist can never name a type ID that didn't exist when it was
written, and therefore **every embedder/builtin pairing must be owned by the embedder's hook and
reached through the builtin's `default` delegate** — it is the only place such a pairing can live.
Dropping the delegate doesn't just remove the pairing, it removes it *asymmetrically*: an embedder
`money` type would compare equal to `decimal` (which delegates) but not to `dict` (which wouldn't),
reintroducing exactly the commutativity bug this mechanism exists to prevent. The cost of a
guaranteed-`false` hop is one call on a comparison that was returning `false` anyway.

Types that register no `Equal` hook at all inherit `defaultEqual` (`core/tools.go`), which follows
the same rule: same-type values compare by raw `Value` identity, everything else takes the hop.

**`undefined` is the single sanctioned exception.** `undefinedTypeEqual` never delegates and equals
nothing but itself, `final` or not. "We don't know" is not a value another type is allowed to claim
equality with, however null-like it is — letting it be claimed would make `undefined == false`
silently succeed. Note this is `Equal` only: `undefined`'s `BinaryOp`
claims every pair and refuses it — equality is a question about `undefined` itself, an arithmetic or
order operator needs a value it does not have.

This is also the one place where [Type Reference](types.md)'s "equality is always commutative"
guarantee is conditional: an embedder type whose own `Equal` claims equality with `undefined` gets
`myNull == undefined` → `true` and `undefined == myNull` → `false`, because the second order never
reaches its hook. Among the builtins the guarantee is unconditional, since none of them claims
equality with `undefined`. If you write a null-like embedder type, don't claim it.

A single lhs-typed `Equal` dispatch with no delegation would let the builtin numeric/text types disagree
on commutativity (`byte(1) == float(1.0)` and `float(1.0) == byte(1)` answering differently, whichever
side's hook happened to trust `AsX()`). The one-hop delegate model is what makes
commutativity structurally guaranteed instead of merely hoped for: exactly one side's hook computes
the real answer for any given pairing (see [Type Reference](types.md)'s equality matrix for which
builtin type owns which pairing), and the other side reaches that same computation by delegating —
they can't disagree because there's only ever one implementation actually deciding.

**The one hard rule, same as `BinaryOp`'s: never wildcard-match `undefined`/`error`.** A gate
phrased as "does `other` implement conversion X" rather than an explicit `other.Type` allowlist will
leak — `undefined` and `error` both implement almost every `AsX` conversion as a uniform
default/propagation behavior (`undefined.AsBool()` is always `false`, every `error.AsBool()` is
`true`), not because they're meaningfully equal to anything: a `boolTypeEqual` trusting
`rhs.AsBool()` unconditionally would make `undefined == false` and `error == true` both silently
succeed (the operator matrix in `value_binaryop_matrix_test.go` pins that they do not). Use an
explicit `switch other.Type` allowlist, as in the shape above, and this class of bug is structurally
impossible — `undefined`/`error` simply aren't in the list, so they fall through to the delegate (or
a bare `false`), exactly like any other unrelated type.

## Hard rejection — use it sparingly

Declining does not have to mean "let the other operand try": because rule 3 is performed by each
hook directly rather than by a central dispatcher, a hook's non-reflected branch *can* simply return
an error instead of delegating for a type it doesn't recognize, and nothing will retry the other
side. This is exactly the "recognized type, no supported op" optimization described above under
"Declining vs. delegating" — reject directly only when you can articulate *specifically why*
delegating is certain to fail (you know the other type's own rules, not just a guess), and delegate
in every other case. A hook that hard-rejects unrecognized types by default, "just in case,"
reintroduces the asymmetric-bug failure mode this whole model exists to prevent — the other operand
never gets the fair shot rule 3 is supposed to guarantee it.

## Worked examples from the builtin types

- **Widening owned by both sides:** `byte + int → int`, `int + byte → int` (and `bool` the same way, as 0 / 1).
  Each hook answers the pairing in its non-reflected branch — `int`'s `value.Bool`/`value.Byte` case, `byte`'s
  `value.Int`/`value.Bool` case, `bool`'s own hook reading itself as the int it is — so none of them is reached
  reflected for it, and every result is computed with the operands in their written order. See `core/int.go`,
  `core/byte.go`, `core/bool.go`.
- **Asymmetric rule 1, reflected branch omits a case:** `rune ± int → rune` is owned entirely by
  `rune` (raising when the result leaves the code-point space — see `runeArithResult`); `int`
  declines (delegates) for any `rune` rhs. `rune - rune → int` and `int - rune` is a deliberate
  non-definition — `rune`'s reflected branch's `Int` case has no `tokens.Sub` arm at all, so it
  falls straight to that branch's terminal decline. See `core/rune.go`.
- **Rule 2 in the numeric family, mirrored on both sides:** `float` declares "I safely accept
  `int`" and `decimal` declares the same, independently — two hand-authored declarations, no shared
  rank table. Unlike every other family, each of `int`/`float`/`decimal` then implements *both*
  directions of its own pairings directly (see `core/int.go`'s `value.Float`/`value.Decimal` cases
  and `core/float.go`/`core/decimal.go`'s own `int` handling), so none of the three ever delegates
  into another for these pairings and their reflected branches decline for them. That is the
  sanctioned hot-path mirror, with the obligations it carries — see "Mirrored ownership" above.
  `float` and `decimal` deliberately do **not** accept each other for arithmetic (`0.1 + 2.5d` is a
  vm error, not a silently-wrong answer); ordering between them is defined and exact.
- **The text family: the receiver decides.** Every text operand of `+`/`-` is read as content
  encoded into the LEFT operand's representation, and the result is the left operand's type
  (`"ab" + u"cd"` → string, `u"ab" + bytes("cd")` → runes; the decode is total — an octet that is not a
  symbol becomes its escape, see `internal/text`).
  Each of `string`/`runes`/`bytes` therefore answers all text operands in its own non-reflected
  branch through one shared operand reader; the reflected branches carry only the scalar-on-left
  `+` cells (`b'a' + "bc"` → `"abc"`, ASCII-limited; `'a' + u"bc"`) and the cross-type comparisons.
  There is no reflected direction for `-` — a scalar has no content to remove from. Operand
  acceptance is an explicit allowlist, never a trusted `AsString` fallback — see `core/tools.go`'s
  `textOperandString`/`textOperandOctets` (`"a" + 5` stays a vm error; an int operand keeps its
  arithmetic reading).
- **`dict`/`record`, one-directional delegation:** `dict` is the more general of the pair and
  always wins a merge; `record`'s non-reflected branch declines (delegates) against `dict` so
  `dict`'s reflected branch — the only place this pairing is actually computed — can claim it.
  `record` never needs a reflected branch of its own beyond a bare decline, because `dict` never
  delegates into `record`. See `core/dict.go`, `core/record.go`.
- **The `undefined` contract in practice:** `core/undefined.go`'s `BinaryOp`/`UnaryOp` always match
  and unconditionally raise (`invalid_binary_operator` / `invalid_unary_operator`) regardless of
  `op`/`v`/`other`/`reflected` — they never need to inspect the other operand's type, which is what
  makes the refusal "just work" whichever type delegates into it.
- **The catch-all contract in practice:** `core/error.go`'s `BinaryOp` needs **zero** special-casing
  for "decline to `undefined`," because its non-reflected branch *always* delegates unconditionally
  — since `undefined` never itself declines, delegating into it whenever `other.Type ==
  value.Undefined` lets undefined's hook refuse the pair once (reporting it as an error operand's
  pair), with no extra branch required.

## Extensibility for embedder types

Registering an embedder type makes your **host version** mandatory: set it with `core.SetHostVersion` beside the
registration and bump it when your types change, or encoding and decoding bytecode refuses (`docs/embedding.md`
§ Bytecode: persisting, signing, compatibility).

A type is registered under one static name — `core.SetValueType(id, name, descr)`, and a module's own type through
`ModuleBuilder.Type(id, name, descr)` under its full name, the module's name and a dot first (`fin.year_fraction`).
It is the name the type registry holds for the type: `core.LookupTypeName(name)` answers its id and
`core.StaticTypeName(id)` its name. A name is one or more dot-separated lowercase snake_case identifiers, none a
keyword (`money`, `acme.list`; a prefix is the convention). Registration refuses, with a `host` error, a name that
breaks that rule, a builtin type's name (`int`, `function`, `module`, …), a reserved one (`any`, `immutable-array`,
an iterator's), a name another type holds, and — through `SetValueType` — an id that is a module's type or a type
a module owns. A type is registered once, at init: an id registered already (the same registration repeated
included) and any registration after the first compile, decode or run, which seal the configuration, are `host`
errors too ([embedding.md § Registration: once, at init](embedding.md#registration-once-at-init)). The descriptor's
`Name` hook still renders each value.

A type whose values are a closed set of named elements needs no descriptor: register an **enum**
(`core.RegisterEnum("level", "low", "high")`; `core.RegisterEnumOf` when each element also has a name of its own or a
value; or the `//kavun:enum` directive), which takes a name from the same registry and behaves in scripts as Kavun's
own `rounding` does ([embedding.md § Enums](embedding.md#enums)).

The registered name is also the type's name **in a declaration**: a script declares a variable, a parameter or a
result of your type with it (`money price = cost(order)`, `func(acme.list ?xs) money { … }`). The compiler resolves
it against the registry when the script compiles, so register the type before compiling; the bytecode carries the
id. A slot of a host type accepts that type only — the widening table
([types.md](types.md#implicit-conversion-the-widening-table)) has no row for it — and refuses any other value with
the same errors as a builtin type's slot (`(price) expects type money, got int`). The builtin functions' headers name
builtin types only; a builtin that works through a type hook (`len`, `copy_shallow`, `freeze_shallow`, `remove`,
`min` / `max`) serves your type too when it implements that hook.

An embedder using `SetValueType` (type IDs 192–255, one space shared with embedder modules — `docs/embedding.md`
§ Your own builtin module) participates in this exact dispatch model with no
special casing — but **rule 3 is not automatic**: no central dispatcher retries the other operand
when your hook declines. If your
`BinaryOp` hook wants a pairing with some other type (built-in or another embedder type) to succeed
when *that other type* is the one that actually knows how to compute it, your hook must perform the
delegation itself:

```go
func myTypeBinaryOp(vm core.VM, v core.Value, other core.Value, op token.Token, reflected bool) (core.Value, error) {
	if reflected {
		// answer for whatever pairings you accept when you're the delegate target, or:
		return core.Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}
	switch other.Type {
	// your own rule 1/2 pairings
	default:
		return core.ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
	}
}
```

If you skip the `default` delegate call and return a decline error directly instead, that pairing
will simply fail — the other operand never gets a turn. That may be exactly what you want (see
"Hard rejection" above), but it is a choice your hook makes explicitly. The `undefined`-wildcard contract above applies
identically to embedder types; nothing else is required.

The same applies to `Equal`, with the simpler one-hop shape described above:

```go
func myTypeEqual(v core.Value, other core.Value, final bool) bool {
	switch other.Type {
	case MyType:
		return <direct comparison>
	// any other type you want to recognize directly
	default:
		if final {
			return false
		}
		return core.ValueTypes[other.Type].Equal(other, v, true)
	}
}
```

No error return, ever — an unrecognized type is `false`, not a panic or an error. And the same
wildcard warning applies here too: gate recognition on an explicit `other.Type` allowlist, never on
"does `other` implement some conversion I use," or `undefined`/`error` will leak in via whatever
default `AsX()` behavior they happen to expose.

**What you can rely on from the other side.** Every builtin type's `BinaryOp` delegates on any
pairing it doesn't recognize (including `defaultBinaryOp`, for the builtin slots that register no
hook of their own), and so does every builtin `Equal` — `undefined` being the one exception, for
`Equal` only. So a pairing you implement in *your* hook works in **both** written orders: `myType op
builtin` runs your non-reflected branch directly, and `builtin op myType` reaches your reflected
branch (or your `Equal` with `final: true`) through the builtin's delegate. You own every pairing
between your type and a builtin, in both directions, because a builtin's allowlist can never name
your type ID — which is also why you must handle both branches, not just the non-reflected one. The
two exceptions where a builtin rejects without delegating are `byte`/`bool` bitwise and
`float`/`decimal` arithmetic; both name specific builtin types, so neither can affect an embedder
type.

## Hints on a host type's errors

An error a host type returns — from a member, a hook, a module function — may carry a **hint** the way the
builtin types' errors do: the message says what happened, and `errs.Error.Hint`, a `func() string`, says what to
write instead ([conventions.md § Writing hints](conventions.md#writing-hints); the host reads it with
`RuntimeError.Hint()`, [embedding.md § Hints](embedding.md#hints)). Set it on the error you build:

```go
// meterReadingTimes answers x.reading_times(n): the meter's reading times n, for a positive n.
func meterReadingTimes(_ core.VM, v core.Value, id member.ID, args []core.Value) (core.Value, error) {
	n, err := core.IntArg(id.String(), "n", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if n <= 0 {
		e := errs.NewInvalidValueError("(" + id.String() + ") factor " + strconv.FormatInt(n, 10) + " is not positive")
		e.Hint = func() string { return "pass a factor of 1 or more" } // a closure: no args, no script code
		return core.Undefined, e
	}
	return core.IntValue(int64(v.Data) * n), nil
}
```

`m.reading_times(0)` then fails with `invalid_value: (reading_times) factor 0 is not positive`, and its hint is
`pass a factor of 1 or more`. The closure runs only when the host asks for the hint, after your function has
returned, so it follows the rules of every hint: it captures copies — a name, a type id, at most one value — and
never `args` (a window on the VM stack, reused after the call); it runs no script code and has no side effects; it
may answer `""` for "no hint after all", and a panic inside it reads as no hint. Keep it to one line, starting
lower-case, with no final period, naming what to write — and give it only where following it works.

An **unknown name** on a host type gets its hint from the runtime when the runtime reports the miss: a call of a
name the type does not answer (the default `CallNamedMethod`, or a name switch that ends in
`core.CallMemberByLookup`) and a selector its `AccessNamedProperty` answers as a miss are refused with
did-you-mean over the type's own `Methods` and `Properties` tables (`m.reading_time(2)` → `did you mean
reading_times?`), and with the foreign-name rows whose targets the type has (a type declaring the `string`
conversion gets `use string()` for `x.toString`). An error your name hook builds itself carries only the hint you
set on it.

## A callable host type keeps its own equality and truth

Only a value of the builtin `function` type — a script function, a builtin, a host closure passed in as a Go
function, a bound member — has no equality and no truth value ([design_principles.md](design_principles.md) P-23).
A host type whose `IsCallable` hook answers `true` is not that type: it keeps its own type name and its own hooks,
so a value of it behaves as any other host value.

- `==` / `!=` call its `Equal` hook (or the default, when it declares none), with the one-hop delegate described
  above; `x == undefined` is whatever that hook answers.
- Inside a container's equality (array, record, dict, an error's payload) it is compared through its `Equal` hook:
  `[a] == [b]` is `true` exactly when the hook says `a` equals `b`.
- A boolean context (`if x`, `!x`, `if x then a else b`, `&&` / `||`, `is_true(x)`, a test callback answering it) calls its
  `IsTrue` hook — a callable container type can answer its emptiness there.
- `unique` / `dedup` (and their `_by` keys) compare it through its `Equal` hook, as any other element.
- It is a value wherever a value is taken. As the argument of a value form (`contains`, `in`, `index`,
  `index_last`, `count`, `keep`, `remove`, `separate`, the `trim` set, `replace`'s `old`, and their `_in_place`
  twins), an array compares it with its elements through its `Equal` hook; a text or range receiver refuses it as
  it refuses any value of a type it does not read, and a dict refuses it as a key — a key is text, a `rune` or a
  `byte` (the `d[k]` rule), so a host value is no key even when it has a string conversion — the same errors as for
  a non-callable host value, with no function hint. As
  the default of `first` / `last` / `min` / `max` / `sum` / `avg` it is answered as-is on an empty receiver and
  unused on a non-empty one where the default is any value (an array's); a range, a string, runes and bytes
  declare the default of their answer's type (an `int`, a `rune`, a `byte`) and refuse it there as any other value
  of another type. Only a value of the builtin `function` type is refused in every one of those places.
- `is_same` is a member of the builtin `function` type; a host callable type has it only if its own `Methods` table
  declares it.

Where a host value meets a value of the builtin `function` type, the function decides: `x == len` raises
`invalid_binary_operator` (with the function's hint — call it, or compare identity), whatever `x` is, and inside a
container a function slot matches only a function, so `[x] == [len]` is `false` without asking `x`'s hook.

## Parts: the hooks behind reading and writing

A type's parts are read and written through a few hooks and one fact; each section below describes one. What a
type gets with and without each:

| hook / fact | gives | without it |
| --- | --- | --- |
| `AccessIndex`, `AccessNamedProperty` | `x[k]`, `x.name`, their soft slots, and every form built on them: key lists, name forms, destructuring | `x[k]` raises `not_accessible`; `x.name` answers the type's members only |
| `Positional` (a fact) | `x[k]` reads by position: a miss is `index_out_of_bounds`, and the value destructures and is unpacked by a multi-write by position | a miss is `key_not_found`; the value has no positions |
| `Len` | the count a positional destructuring and a multi-write check | a type cannot be `Positional` (refused at registration, below) |
| `Slice`, `SliceStep` | `x[lo:hi]`, `x[lo:hi:step]` with soft bounds; the rest destructuring target | those raise `not_sliceable` |
| `AccessIndexMany` | a key list read in runs, one call per run | `AccessIndex` per key — the same results |
| `Gather` | the subset access `x@(…)` in the type's own type | `x@(…)` raises `not_accessible` once its keys are read |
| `AssignIndex`, `AssignNamedProperty` | `x[k] = v`, `x.name = v`, `x[k] ?= v` | the writes raise `not_assignable` (`x.name = v`: as the type's members answer it) |
| `AssignIndexMany` | the multi-write `x[k1, k2] = v`, `x[k,] = v`, `x[ks] = v`, all or nothing | every multi-write is refused with `not_assignable` before anything is written — never written part by part |

Some of these build on others, and the type must declare the one beneath itself (a default answers for no type in
particular). `core.SetValueType` checks the descriptor as given and refuses an incoherent one with a `host` error
naming the missing hook — the same check runs for a type a module registers (`ModuleBuilder.Type`) and for the
module's own descriptor amended through `ModuleBuilder.Descr()`, both at `Register`, whose error names the module:

| declared | requires | refused as |
| --- | --- | --- |
| `Positional: true` | `Len` and `AccessIndex` | `Positional requires Len`, `Positional requires AccessIndex` |
| `AccessIndexMany` | `AccessIndex` | `AccessIndexMany requires AccessIndex` |
| `Gather` | `AccessIndex` | `Gather requires AccessIndex` |
| `AssignIndexMany` | `AssignIndex` | `AssignIndexMany requires AssignIndex` |

## Single reads: a miss is an outcome

`AccessIndex` (`x[k]`) and `AccessNamedProperty` (`x.name`) answer three outcomes, `(core.Value, bool, error)`:

- **the part** — `(v, true, nil)`;
- **a miss** — `(core.Undefined, false, nil)`: a position outside the sequence (negative positions count from the end;
  only a position outside it misses), a key or field the value does not hold, a name the type does not answer;
- **an error** — anything that is not a miss: a key of the wrong type (`invalid_index_type`), a receiver with no
  parts (`not_accessible`), a value the read cannot produce.

A hook never decides what a miss does and never builds a miss error: the VM does, in one place. A strict read
(`x[k]`, `x.name`) raises the error `core.MissError(v, key, selector)` builds; a soft read (`x[?k]`, `x.?name`)
answers `undefined` instead. Go code that reads a part calls `Value.AccessIndex` / `Value.AccessProperty`, gets the
same three outcomes, and answers a miss itself — with `core.MissError` when it wants the script's error.

Which error a strict miss raises follows the descriptor's **`Positional`** field — a fact about the type, not a
hook: `true` when `x[k]` reads the parts **by position**, as a sequence does (array, string, bytes, runes, range);
`false` (the default) when it reads them **by key** (dict, record). A positional type's miss on an int key is
`index_out_of_bounds` (with the type's `Len` in the message); a keyed type's miss is `key_not_found`; a selector
miss is `invalid_selector`. `Value.IsPositional()` answers the field.

```go
core.SetValueType(MyList, "acme.list", core.ValueTypeDescr{
	// ...
	Len:        func(v core.Value) int64 { return int64(len(toMyList(v).Items)) }, // PURE by contract
	Positional: true,                                                             // x[k] reads by position
	AccessIndex: myListAccessIndex,                                                 // PURE by contract
})
```

```go
AccessIndex: func(v core.Value, k core.Value) (core.Value, bool, error) { // PURE by contract
	i, ok := k.AsInt()
	if !ok {
		return core.Undefined, false, errs.NewInvalidIndexTypeError("index access", "int", k.TypeName())
	}
	o := toMyList(v)
	if i < 0 || i >= int64(len(o.Items)) {
		return core.Undefined, false, nil // a miss: the caller decides
	}
	return o.Items[i], true, nil
},
```

## Multi-reads: the optional `AccessIndexMany`

A type with a single read takes the key list `x[k1, k2, …]` and the list forms `x[ks]`, `x[lo..hi]` with no further
work: the VM splices the lists and reads every key through `AccessIndex`, one call per key. A type whose keys are
cheaper to read together — one decode of the receiver, one lock, one lookup structure — can add the optional hook:

```go
AccessIndexMany func(v Value, keys []Value, vals []Value, found []bool) (missed int, err error) // PURE by contract
```

It reads one run of plain keys (the caller has already spliced the lists, and never passes one): for every `keys[i]`
it writes `vals[i]` (the part, `core.Undefined` on a miss) and `found[i]`, and answers how many keys missed. It must
answer, key by key, exactly what `AccessIndex` answers — a miss is a miss there too, never an error, and strictness
is the caller's: the hook never raises a miss. `err` is for anything that is not a miss; the caller then reads the
run key by key to raise the first failure in key order, so a strict miss before the failing key raises first.
`keys` may be the VM's own operand stack or the storage of a script's list: the hook must never change it or keep it.
`vals` and `found` have `len(keys)` elements. Runs hold at most 1024 keys, so a hook is called several times for a
long list.

```go
AccessIndexMany: func(v core.Value, keys, vals []core.Value, found []bool) (int, error) { // PURE by contract
	o := toMyList(v)
	missed := 0
	for i, k := range keys {
		j, ok := k.AsInt()
		if !ok {
			return missed, errs.NewInvalidIndexTypeError("index access", "int", k.TypeName())
		}
		if j < 0 || j >= int64(len(o.Items)) {
			vals[i], found[i] = core.Undefined, false
			missed++
			continue
		}
		vals[i], found[i] = o.Items[j], true
	}
	return missed, nil
},
```

Go code reads several parts with `core.ReadMany(v, items, mask, nil)` — the same splicing, the same softness (one
`core.KeyMask` bit per item) and the same errors as the script's key list.

## Subset access: the optional `Gather`

The subset access `x@(k1, k2, …)` answers the receiver narrowed to those parts, in its own type. The keys are read
exactly as the key list reads them (through `AccessIndex` / `AccessIndexMany`, with the same splicing, raises and
guards); rebuilding the parts into a value of the type is the type's own optional hook:

```go
Gather func(vm VM, v Value, keys []Value, vals []Value, kept []bool) (Value, error) // PURE by contract
```

It receives the flattened keys (never a list among them), what `AccessIndex` answered for each in `vals`, and
`kept[i]` — false for a soft miss (`x@(?k)`), which the result leaves out; every strict miss has already raised.
It answers a **new, independent** value — mutable also from an immutable receiver, unless the type is immutable by
construction (as `string` is) — holding the kept parts: in key order, a repeated key repeated, for a positional type;
ordered as the type orders its keys, a repeated key held once, for a keyed one (as `dict` and `record` are); each
part shared as `x[k]` answers it. The three
slices are the caller's scratch: never change or keep them. A type without the hook raises `not_accessible` for
`x@(…)` once its keys are read. The builtin types rebuild themselves (a `range` answers an `array`, a module a
`record`).

```go
Gather: func(vm core.VM, v core.Value, _ []core.Value, vals []core.Value, kept []bool) (core.Value, error) { // PURE by contract
	items := make([]core.Value, 0, len(vals))
	for i, e := range vals {
		if kept[i] {
			items = append(items, e)
		}
	}
	return newMyList(items), nil
},
```

Go code takes a subset with `core.ReadSubset(vm, v, items, mask, nil)` (`vm` nil outside a run).

## Slices: strict bounds, soft bounds

`Slice` (`x[lo:hi]`) and `SliceStep` (`x[lo:hi:step]`) take the bounds as values — `core.Undefined` for an omitted
one — and a `core.SliceSoft` that marks the bounds the script wrote soft (`x[?lo:?hi]`: `core.SliceSoftLow`,
`core.SliceSoftHigh`). A strict bound outside `-len … len`, or strict bounds against the step's direction, raise
`index_out_of_bounds`; a soft bound clamps, and bounds against the direction answer the empty slice when either is
soft. The hook does not implement that rule: it resolves its bounds with `core.ResolveSliceBounds` /
`core.ResolveSliceStep`, which read the bounds as positions, apply the rule and build its errors, so every type
slices alike. The step `ResolveSliceStep` answers is capped to the length (a larger one selects the start alone
all the same), so a hook's `i += step` loop never overflows.

```go
Slice: func(vm core.VM, v core.Value, s, e core.Value, soft core.SliceSoft) (core.Value, error) { // PURE by contract
	o := toMyList(v)
	i, j, err := core.ResolveSliceBounds("slice", s, e, soft, len(o.Items))
	if err != nil {
		return core.Undefined, err
	}
	return newMyList(slices.Clone(o.Items[i:j])), nil
},
SliceStep: func(vm core.VM, v core.Value, s, e, step core.Value, soft core.SliceSoft) (core.Value, error) { // PURE by contract
	o := toMyList(v)
	start, stop, st, err := core.ResolveSliceStep(s, e, step, soft, len(o.Items))
	if err != nil {
		return core.Undefined, err
	}
	var out []core.Value
	for i := start; (st > 0 && i < stop) || (st < 0 && i > stop); i += st {
		out = append(out, o.Items[i])
	}
	return newMyList(out), nil
},
```

Go code that slices a value calls `Value.Slice(vm, s, e, soft)` / `Value.SliceStep(vm, s, e, step, soft)`; `0` is the
strict slice.

## Writes: `AssignIndex` and the optional `AssignIndexMany`

`AssignIndex` (`x[k] = v`) and `AssignNamedProperty` (`x.name = v`) write one part; they answer an error for a key
of the wrong type, a position outside the sequence, a value the type cannot hold, a receiver that cannot be
written (`not_assignable`). The conditional write `x[k] ?= v` reads the part softly through `AccessIndex` and, when it
answers `undefined`, writes through `AssignIndex`.

The multi-write `x[k1, k2, …] = v` (see [language.md § Multi-write](language.md#multi-write-xk1-k2--v)) unpacks a
positional `v` into the parts. `core.WriteMany` checks the value (it must be `Positional`) and the count against
its `Len`, splices the lists among the keys, reads the value's positions (through `AccessIndex` / `AccessIndexMany`
for an embedder sequence, so an embedder sequence works as a right-hand side too), and then hands the keys and the
values to the receiver's optional hook:

```go
AssignIndexMany func(v Value, keys []Value, vals []Value) error // IMPURE by contract
```

It writes `vals[i]` at `keys[i]` exactly as `AssignIndex` would, but only once the receiver, every key and every
value passed the checks the single write makes — in key order, a key before its value — so a call that answers an
error leaves the receiver as it was. A repeated key is written in order (the last value wins). `keys` never holds a
list, `len(vals) == len(keys)`, and both slices are the caller's: never change or keep them. The hook is called with
no keys too (`x[[]] = []`): it writes nothing and checks only the receiver, answering what `AssignIndex` answers for
a receiver that cannot be written (`not_assignable` for a frozen one).

**Without the hook the multi-write is refused, never partial.** A type that declares `AssignIndex` but not
`AssignIndexMany` takes single writes only: every multi-write on it — `x[k1, k2] = v`, one key `x[k,] = v`, a list in
the slot `x[ks] = v`, an empty key list `x[[]] = []` — raises `not_assignable` ("type T does not support the
multi-write x[k1, k2] = v") before anything is written. A type that declares neither refuses every write with the
single write's `not_assignable`, an empty key list too. So a multi-write is all-or-nothing on every type; the builtin
containers provide the hook (`array`, `bytes`, `runes`, `dict`, `record`).

```go
AssignIndexMany: func(v core.Value, keys, vals []core.Value) error { // IMPURE by contract
	o := toMyList(v)
	at := make([]int, len(keys))
	for i, k := range keys { // every check first
		j, ok := k.AsInt()
		if !ok {
			return errs.NewInvalidIndexTypeError("index assign", "int", k.TypeName())
		}
		if j < 0 || j >= int64(len(o.Items)) {
			return errs.NewIndexOutOfBoundsError("index assign", int(j), len(o.Items))
		}
		at[i] = int(j)
	}
	for i, j := range at { // then every write
		o.Items[j] = vals[i]
	}
	return nil
},
```

The name form `x.(a, b) = v` is taken by a `record` only — its fields are its keys, so it is written all-or-nothing
through its `AssignIndexMany`. Any other receiver raises before anything is written: a builtin type the error its
single write `x.a = v` raises, an embedder type `not_assignable` ("type T does not support the multi-write x.(a, b)
= v") whatever selector writes it takes — a `Properties` setter or `AssignNamedProperty` writes one name, and names
written one by one are not all-or-nothing (`ValueTypeDescr.TakesSelectorWrite()` answers whether a type takes a
selector write at all). Go code makes a multi-write with `core.WriteMany(recv, items, v)` /
`core.WriteNames(vm, recv, names, v)`.

## Destructuring

A destructuring (`a, ?b, ...rest := v`, see [language.md § Destructuring
assignment](language.md#destructuring-assignment)) needs nothing of its own from a type. An embedder type with
`Positional: true` destructures **by position** through the hooks above: `Len` for the exact count, `AccessIndex`
for each single position (`a`, `?b`), and `Slice` for the rest part (`...rest`), which therefore comes back in the
type's own type. Without a `Slice` hook a rest target raises `not_sliceable`, as `x[i:j]` does; single positions
still work. By name only `dict`, `record` and modules destructure (an embedder
module through its member table, as `m.name` reads it); an embedder type that is not `Positional` raises
`invalid_unpack_type`. Go code destructures a value with `core.Unpack(vm, v, targets, dst)`, the function
the `Unpack` instruction calls.

## Members as values

`x.name` without a call answers a **bound member** when `name` is a member function of `x`'s type and not a
property: `core.Value.AccessProperty` checks the type's `Properties[id]` first, then `Methods[id]`, and only then
calls `AccessNamedProperty`. A type with a `Methods` table therefore gets bound members for free; give each entry
its signature template — the parameter list a script author would write, `"(n)"` or `"(x[, default])"` — because a
bound member reports the pair derived from it: the **arity** (the count of required parameters) and whether it is
**variadic** (accepts more). A callback-taking member (`map`, `keep`, `reduce`, …) calls a callable in the fewest form
that pair accepts — `core.CallbackForm(fn, fewest, most)`, e.g. `(1, 2)` for an element callback: the element when it
accepts one argument, else `(index, element)` — so `x.scaled` below is called with each element.
`core.NewPureMethod` claims the member pure (the optimizer may fold its calls), `core.NewMethod` does not:

```go
Methods: []core.Method{
	memberScaled: core.NewPureMethod("(n)", myScaled), // x.scaled(n); [1, 2].map(x.scaled) passes each element
},
```

The template is also the **count check**: every call through the table checks the argument count against it before
the function runs — exactly the arity for a fixed template, at least the arity for a variadic one — and raises
`wrong_num_arguments` quoting it (`(scaled) expected (n), got (int, int)`). The function indexes its fixed
arguments unguarded; one whose template names an optional tail (`"(n[, mode])"`) or a gap bounds it itself and
refuses with `return core.Undefined, core.ErrArgCount`, which the dispatcher reports the same way. A script calling
a function of your module by its name, or a member of a value it declared with your type, gets the dispatcher's
refusal as a compile error; a count only the body refuses is refused when the call runs. So
`Method.Fn`, `BuiltinFunction.Func` and `BuiltinClosure.Func` assume the dispatcher's floor check: Go code invoking an
entry calls `Value.CallMember`, `Method.Call`, `BuiltinFunction.Call` or `BuiltinClosure.Call`, never the body
directly — a body called with fewer arguments indexes past them. A hook with no
declaration — a `CallNamedMethod` name, a host type's `Call` — reports a wrong count through
`core.ArgCountError(core.SignatureOf(1, false), "mytype.raw", args)` (it reads the arguments' types, never
changes them).

A member answered by name (`CallNamedMethod`) has no table entry, so the type binds it itself from its own
`AccessNamedProperty`; the bound member then calls through the name path, and reports arity 0, fixed — so a
callback-taking member refuses it, and a script wraps it in a lambda (`xs.map(e => x.raw(e))`):

```go
AccessNamedProperty: func(_ core.VM, v core.Value, name string) (core.Value, bool, error) {
	if name == "raw" {
		return core.NewBoundMemberValue(v, member.Unknown, name), true, nil
	}
	return core.Undefined, false, nil // a miss: x.missing raises invalid_selector
},
```

A **host callable type** (one whose `Call` hook answers) declares its pair through the `Arity` and `IsVariadic`
hooks, with the same meaning: `Arity` is the count of required parameters, `IsVariadic` that it accepts more. They are
what its render should state (`/N`, `/N+`), what a callback-taking member reads to pick the form, and what its
`Call` hook checks — reporting a wrong count through `core.ArgCountError(core.SignatureOf(arity, variadic), name,
args)`, the one wrong-count text every callable shares (`(name) expected 2 arguments, got (int)`).
Its descriptor (`Value.FuncInfo()`: name, definition location, signature, result) needs no code: the default
`FuncInfo` hook answers a callable's pair with no name and no template. A type that knows more — a name, a
signature template — sets the `FuncInfo` hook itself, keeping its `Sig` pair equal to what `Arity` and
`IsVariadic` answer.

**Generating the table.** The builtin types' tables are generated by `cmd/kavun-gen` from `//kavun:member` directives
(see [conventions.md § Declaring native
functions](conventions.md#declaring-native-functions-directives-and-kavun-gen)), and an embedder's module runs the
same tool over its packages (`//go:generate go run github.com/jokruger/kavun/cmd/kavun-gen ./...` at its root) to get
one `kavun_gen.go` per package and its `kavun_reference.json`. Members beyond the builtin names are declared with
`//kavun:names` on a `map[member.ID]string` literal keyed by the embedder's `member.ID` constants; the generated file
binds them (`member.Define`) while the package's variables are initialized, before any `init()` — so the `init()` that
calls `SetValueType` with `Methods: <stem>Methods` finds them bound — and the table is indexed by the constants. The
doc blocks' `kavun:` links may target Kavun's own types and modules: the run checks them against Kavun's
`kavun_reference.json`, read from the Kavun module it builds against. `cmd/kavun-docs` then renders the pages
(`go run github.com/jokruger/kavun/cmd/kavun-docs -out docs/reference -with "$(go list -m -f '{{.Dir}}'
github.com/jokruger/kavun)/kavun_reference.json" kavun_reference.json` — Kavun's `kavun_reference.json` sits at the
root of the Kavun module the build uses), linking into Kavun's published docs. A table can also be written by hand with
`core.NewMethod` / `core.NewPureMethod`, exactly as the generated code does.

**The universal members and the conversions.** Every module-owned type and every builtin type except `record`
(which has no members) declares the five universal members — `is_true()`, `format([spec])`,
`copy()`, `freeze()` and `array([default])` (a new one-element array holding the receiver, for a type without
elements); `undefined` declares no `copy()`/`freeze()`. They let generic code call them without a type check; declare
them on an embedder type as well. **A conversion's name is its contract**: a `Methods` entry named after a
conversion (`array`, `bool`, `byte`, `bytes`, `date`, `decimal`, `dict`, `float`, `int`, `record`, `rune`, `runes`,
`string`, `time` — `member.IsConversion`) `T` must be pure with the template `([T ?default])` — the declaration
`func([T ?default]) T ?value`, its default a `T` or `undefined` (`int([int ?default])`, `string([string ?default])`,
…) — or the untyped `([default])`, which a hand-built table may keep (the language's design rules shape Kavun's
own declarations; an embedder decides its own), and `SetValueType` refuses the type with a `host` error otherwise — the free
conversions are pure builtins and call that entry ([purity.md](purity.md#method-purity)), so a different operation
cannot sit under a conversion's name; give it another name. The free spelling `int(x)` calls the entry when `x`'s type
has it in its `Methods` table (a member answered only through the named `CallNamedMethod` hook is not seen), so the two
answer the same. Whatever the template, the entry — and an `As*` hook the free form falls back to — must answer a
`T`: the untyped `([default])` frees the declaration, never the result. The compiler takes `int(x)` to be an `int`
when it checks `==` between known types
([language.md § Comparisons between declared types](language.md#comparisons-between-declared-types)), and nothing checks
the answer at run time; a conversion that answers another type can make that check refuse a comparison that would
have answered `true`. An embedder type (type id 192 and up) without the entry reaches the free form through
its hooks instead (`AsInt`, `AsString`, `AsBytes`, `AsArray`, `AsTime`, … — `array(x)`
wraps the value when `AsArray` declines); `dict(x)` and `record(x)` have no hook fallback. A module-owned type has
no hook fallback either: like a builtin type it converts through its members only, so it declares each conversion
it answers (`string([default])` and `runes([default])` together). A module, builtin or embedder, converts through
nothing but its universal `array()`: its functions are never conversions and are not held to the rule (an embedder
module may declare a function `int(lo, hi)` or even `int([default])`; `int(m)` still raises), and its descriptor's
`As*` hooks are not read.

An `AccessNamedProperty`/`AssignNamedProperty` that wants the table behaviour for a name the access site carried no
member id for ends in `core.PropertyByLookup(vm, v, name)` / `core.AssignPropertyByLookup(vm, v, name, r)`, which
answer `ok == false` on a miss. `PropertyByLookup` is the default `AccessNamedProperty`, and its miss is the read's
miss; an assignment hook keeps its own error.

