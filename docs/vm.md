# Virtual Machine

Each bytecode instruction has fixed size: 8 bytes total.

- 1 byte opcode (Op)
- 1 byte operand (Op1)
- 2 byte operand (Op2)
- 4 byte operand (Op3)

## Limits

- Maximum number of opcodes is 256.
- One count limit, 255, applies to every count a program writes out: the parameters of one function (a
  variadic `...rest` counts as one), the literal arguments of one call — plain or member, deferred or not
  (`f(a, b, …)`, `x.name(a, b, …)`, `defer f(…)`) — and the targets of one destructuring assignment
  (`a, b, … := x`, every target counted, `_` included), the items of one key list (`x[k1, k2, …]`, a list item
  counted once), the names of one name form (`x.(a, b, …)`), read or written, and the results one function
  declares (`func(a) any q, any r { … }`). It fits `Op1`, the narrowest operand that carries
  one of these counts. More is a compile error.
- A spread argument (`f(xs...)`, `x.name(xs...)`) counts as one literal argument; its elements are not counted
  and are bounded only by memory. They are never expanded on the operand stack: a builtin, a member or a host
  callable receives them in a fresh argument slice, and a compiled function as its parameters, the rest in a fresh
  variadic array, so a spread behaves the same at every call depth. A spread the callee does not accept raises
  the callee's recoverable `wrong_num_arguments`. `defer` with a spread argument is a compile error.
- Maximum number of variables one closure captures is 65535 (`Op2` of `MakeClosure`). More is a compile error.
- Maximum number of elements of one enum is 65536 (`core.MaxEnumElements`: an element's position is the `Op2` of
  `LoadStaticEnum`). More is a compile error.
- The operand stack holds `vm.DefaultStackSize` (2048) values unless the host sets another size (`vm.Limits.StackSize`).
  Each function's maximum stack depth is computed at compile time and checked before the function runs — on
  entry for a call, before the first instruction for the main function — so a body that needs more (a literal
  with thousands of elements) fails with the fatal `stack_overflow: operand stack` before anything is pushed.
- An assignment target has no depth limit (`a.b[c].d… = x`): the chain is compiled as ordinary reads,
  left to right, and one `AssignProperty` or `AssignIndex` instruction performs the write (`AssignIndexN` /
  `AssignPropertyN` for a multi-write).
- Maximum length of a count-driven sequence allocation is `4294967296` elements. It bounds the
  allocation a *count* asks for — `repeat(n)`, its `*` operator form, and `pad_start(n)` / `pad_end(n)`
  on `array`, `string`, `runes` and `bytes`, materializing a `range`'s elements (`array()`, `join()`,
  `for_each`, … — see the range page), `rand.generator`'s `draw_bytes(n)` / `draw_perm(n)` and a `regex`'s
  replacement expansion, the keys of a key list whose lists hold them (`a[?0..n]`), the keys and values of a
  multi-write (`a[0..n] = v`, checked only once `v` holds as many positions) — and a count past it raises a
  catchable `invalid_value` rather than panicking the host. It is not a limit on a sequence's length: a
  sequence grown by appending or concatenation is bounded only by memory.
- The bytes a run holds are bounded by `vm.Limits.MaxMemory` (estimated; 0, the default, = no limit): every
  allocation charges its estimated size before it is made, and the charges pace a walk of everything the run can
  reach (globals, the operand stack, live frames, modules) — at the run's first charge, then after about twice what
  it held. Holding more than the limit, or a request that does not fit what is left, is the fatal `memory_limit`,
  raised before the allocation. The walk is iterative (any nesting depth, cycles included) and counts a shared body
  once (`docs/embedding.md` § Memory).
- Maximum nesting an operation walks through is `core.MaxNestingDepth` (10 000) levels of arrays, dicts, records
  and error payloads: rendering, equality, deep copy and freeze, JSON and binary encoding, `flatten`,
  a module's export and `Value.Interface` descend one Go call per level, so a deeper value — or one that holds
  itself — raises the fatal `stack_overflow` (`nesting deeper than 10000 levels (<op>)`) instead of exhausting the
  Go stack. Building such a value is not refused; walking it is. The `String`, `Equal` and `Interface` hooks have
  no error to answer: past the bound `String` answers the bound's message in angle brackets, `Equal` false and
  `Interface` the error value at the cut — a run raises through `core.Render` / `core.EqualChecked` instead.
  `json.decode` stops at the same depth with the recoverable `json_decoding`: deeper input is malformed text.

## Single reads, writes and `?=`

`AccessIndex` (`x[k]`; stack: receiver, key) and `AccessProperty` (`x.name`; stack: receiver; `Op2` the member id,
`Op3` the static name) carry read flags in `Op1` (`core/bytecode`):

- **`ReadSoft`** (bit 0) — the soft slot `x[?k]` / `x.?name`: when the type's hook answers a miss, the VM pushes
  `undefined`; without the bit it raises the miss (`core.MissError`). Softness is written at the read and known to
  the compiler: no value carries it, and a hook never learns of it. An error that is not a miss (a key of the
  wrong type, a receiver with no parts) raises either way.
- **`ReadKeep`** (bit 1) — the operands stay on the stack below the result (receiver and key; receiver): the read
  of a conditional assignment's target, whose write reuses them.
- **`ReadCompound`** (bit 2) — the read of a compound assignment's target (`x[k] += v`, `x.f++`): the read is the
  same, and a miss raises the same error with the hint of a target (`core.CompoundTargetMissError`: give the part a
  starting value with `?=`) instead of the read's (`?` cannot be written in a target). Bytecode without the bit
  raises the read's miss.

`AssignIndex` and `AssignProperty` take write flags in `Op1`:

- **`WriteValueOnTop`** (bit 0) — the value is above the target's operands (receiver, key, value) instead of below
  them (value, receiver, key): the write of a conditional assignment.
- **`WriteOneKey`** (bit 1, `AssignIndex` only) — the key is one key: the write of a compound assignment
  (`x[k] += v`, `x[k]++`).

A plain `AssignIndex` (no flag) whose key is a list when it runs (`x[ks] = v`, `x[lo..hi] = v`) is the multi-write of
the list's keys (`core.WriteMany`, below); the VM tests the key's type once, as the read does. Under either flag a
list is one key, and the type's `AssignIndex` raises its key error (`invalid_index_type`).

`JumpDefined` pops the top and, when it is not `undefined`, pops `Op1` more values and jumps to `Op3`. With them
`x ?= y` is one soft read of the target that keeps its operands, a `JumpDefined` over the value and the write, and
the write with the value on top — so the receiver and the key are evaluated once and `y` only when it is written:

```text
d[k] ?= y:   <d> <k> ACCESS_INDEX(ReadSoft|ReadKeep)  JUMP_DEFINED(2, end)  <y> ASSIGN_INDEX(WriteValueOnTop)  end:
x ?= y:      <load x> JUMP_DEFINED(0, end)  <y> <store x>  end:
```

With **`JumpKeep`** (bit 0 of `Op2`, `Op1` 0) a tested value that is not `undefined` stays on the stack when the jump
is taken, and only an `undefined` one is popped — the absence fallback, whose right side runs only in its place:

```text
a ?? b:      <a> JUMP_DEFINED(JumpKeep, end)  <b>  end:
```

`x.?name(args)` is not a member call (`CallMember`): it is the soft `AccessProperty` and a `CallFunction` of what it
read — a bound member, a field's function, or `undefined`, whose call raises `not_callable`.

## Optional parameters

A compiled function records its parameter slots (`NumParameters`, the rest's included), whether the last is a rest
(`VarArgs`) and how many of the slots before the rest are optional (`NumOptional`: `?x`, `x = d`). Every path that
enters it — a call (spread or not, a recursive call in tail position included), a callback through `VM.Call`, a
deferred call — accepts a count from the required parameters up to the slots (any count above with a rest), and
otherwise raises `wrong_num_arguments`. An omitted optional argument is filled with `undefined` (and a rest with no
argument is an empty array), so the callee always starts with all its parameter slots, and the callee slot below
them — where `Return` writes the result — holds the count the call passed, as an int. A call that passes every
argument leaves the callee there and stores nothing for the defaults.

A function with a typed parameter also records `ParamChecks`: per parameter slot the `TypeChecks` index of its check
(the rest's checks each extra argument), `-1` for an untyped one; a function with none has no list, so its calls pay
one branch. Every path that enters the function checks the arguments the call passed against it — after the count is
accepted and the rest rolled up, before the callee's frame is pushed — in parameter order, each replaced by what its
parameter holds (converted: a new value) or refused (`invalid_argument_type`, `invalid_value` for a value out of
range), so the refusal is positioned at the call (a deferred call's at its `defer` statement; a callback's
`VM.Call` answers it to the member that called back). An omitted argument is not checked: its default is a store
into the parameter, checked in the prologue like any store into a typed variable (`CheckType`).

The defaults are code at the head of the callee, in parameter order. `JumpPassed` jumps to `Op3` when the call passed
the argument of parameter `Op2` (the callee slot holds no int, or one above `Op2`); it pushes and pops nothing:

```text
x = d:       JUMP_PASSED(i, end)  <d> STORE_LOCAL(i)  end:
?x = d:      LOAD_LOCAL(i) JUMP_DEFINED(0, end)  <d> STORE_LOCAL(i)  end:
?x:          (no code: an omitted argument is undefined)
```

## Results

A compiled function records how many named results it declares (`NamedResults`); they hold the local slots right
after the parameters, in order, and start `undefined` on every call (a named result's value, `any r = a * 2`, is code
after the defaults' prologue). A bare `Return`, the end of the body and a raise recovered by a deferred call answer
them: one named result as is, several as a new array of their values, read after the deferred calls ran. A function
with several named results never returns a value: `return a, b` evaluates every value, stores them into the named
results, then returns bare.

`return a, b` against unnamed results (or none declared) builds the array (`MakeArray`) and returns it.
`SpreadResults` is `return xs...` against `Op1` declared results: it pops an array that must hold exactly `Op1`
elements (`unpack_count` otherwise; `invalid_unpack_type` for a value that is not an array) and pushes the elements,
the last on top; with `Op2` = `SpreadCopy` (a function that declares no result) it pushes a new array of the elements
instead, whatever their count. `NoResults` raises the `unpack_count` error of a function declaring `Op1` unnamed
results whose body ended without a return; with `Op1` = 1 it is the end of one unnamed typed result (`func(a) int`)
and raises the refusal of the `undefined` the end answers by the result's check, the `TypeChecks` entry `Op3`
(`(f) result expects type int, got undefined`). The compiler places it at the end of such a body and keeps it there
even where no statement reaches it, because a raise a deferred function recovers resumes the function at it; only an
empty body is a compile error.

A value `return` stores into a typed result is checked by `CheckType` (the result's site: `(f) result expects …`,
`(f) result q expects …`, in a list of unnamed results `(f) result 2 expects …`) before `Return`, `MakeArray` or the stores into the named results; with several values,
every check runs before the first store. A named result's own stores are checked as a typed variable's; a bare typed
named result (`int r`, no value) starts `undefined`, so a bare `Return` and the end of the body answer it after
`CheckResult`, which checks named result `Op1` (its local slot) against the `TypeChecks` entry `Op3` in place and
raises on a refusal (`(f) result r expects type int, got undefined`). The end's `CheckResult`s stay where no
statement reaches them, before the final `Return`: a recovered raise resumes the function there.

```text
return a, b    (named q, r):   <a> <b> STORE_LOCAL(r) STORE_LOCAL(q) RETURN(0)
return a, b    (unnamed):      <a> <b> MAKE_ARRAY(2) RETURN(1)
return xs...   (named q, r):   <xs> SPREAD_RESULTS(2) STORE_LOCAL(r) STORE_LOCAL(q) RETURN(0)
return xs...   (unnamed):      <xs> SPREAD_RESULTS(2) MAKE_ARRAY(2) RETURN(1)
return xs...   (none):         <xs> SPREAD_RESULTS(0, SpreadCopy) RETURN(1)
end of body    (unnamed, 2):   NO_RESULTS(2)
return e       (int):          <e> CHECK_TYPE(0, result) RETURN(1)
return a, b    (int, string):  <a> <b> CHECK_TYPE(1, result) CHECK_TYPE(0, result) MAKE_ARRAY(2) RETURN(1)
end of body    (int):          NO_RESULTS(1, result)
end of body    (int r):        CHECK_RESULT(0, r) RETURN(0)
```

## Multi-reads

`AccessIndexN` is the key list `x[k1, ?k2, …]` (stack: receiver, item1 … itemN; it pushes one array):

| operand | meaning |
| --- | --- |
| `Op1` | N, the written items |
| `Op2` | `KeyMaskStatic` (bit 0) when the soft mask is in the static pool; `KeyGather` (bit 1) for the subset access `x@(…)` |
| `Op3` | the soft mask, bit i for item i (`?` written before it); with `KeyMaskStatic`, the `Bytes` index of the mask |

The mask is inline for up to 32 items, and for any count when no item is soft; otherwise (more than 32 items, one of
them soft) the compiler stores it as a static bytes value, one bit per item, low bit first in each octet.
`core.ReadMany` does the work: an item that is an `array` or a `range` is a list and contributes its elements as
keys (a list inside a list raises), the result's length is checked against the sequence limit before anything is
allocated, and the keys are read in runs — a stretch of written keys, the elements of a list — of at most 1024, one
call of the type's optional `AccessIndexMany` hook per run (or `AccessIndex` per key without it, see
[extending_types.md](extending_types.md)). The hook answers a miss count; only when it is not zero does the VM look
at which keys missed: a strict one raises the single read's miss (`core.MissError`), the first in key order, and a
soft one leaves `undefined`. The VM owns the hook's scratch storage and reuses it.

A single index `x[k]` stays `AccessIndex`. Its key can still be a list at run time (`x[ks]`, `x[lo..hi]`): the VM tests
the key's type once — an int or a string key, below `value.Array`, takes no further branch — and reads a list as a
key list of one item, every key soft under `ReadSoft`. Under `ReadKeep` (the read of `x[k] ?= y`) a list is not
read at all: it answers `undefined`, so the write (`WriteValueOnTop`, one key) runs and raises its key error (after
`y` is evaluated, as the plain write evaluates it).

`AccessPropertyN` is the name form `x.(a, ?b)` (stack: receiver; it replaces it with one array): `Op3` is the index of
a name list in the `Unpacks` pool (see below; `Name` and `Soft` per name). Each name is read exactly as
`AccessProperty` reads it — a field's value, a module's member, a bound member — and a strict miss raises as the
selector does.

The subset access `x@(k1, ?k2, …)` is `AccessIndexN` with **`KeyGather`** (bit 1 of `Op2`): the keys are read as
the multi-read reads them (the same flattening, guard, runs and raises), and `core.ReadSubset` hands the flattened
keys, their parts and which were kept — a soft miss is not — to the receiver's optional `Gather` hook, which
rebuilds them in its own type (see [extending_types.md](extending_types.md)); a receiver without the hook raises
`not_accessible` once its keys are read.

A key list of one item, `x[k,]`, is `AccessIndexN` with `Op1` = 1: it answers an array of one, where `x[k]`
(`AccessIndex`) answers the part itself.

## Multi-writes

`AssignIndexN` is the multi-write `x[k1, …, kN] = v` (stack: value, receiver, item1 … itemN; it pushes nothing; `Op1`
is N), and `AssignPropertyN` its name form `x.(a, b) = v` (stack: value, receiver; `Op3` the `Unpacks` index of the
names). The compiler emits the right-hand side, then the receiver, then each item from left to right — the single
write's order. No soft mask: a `?` in a write target is a compile error.

`core.WriteMany` does the work. It checks, in this order and before anything is written: that the value has
positions (`Positional`, else `invalid_unpack_type`); that it holds exactly one per flattened key (`unpack_count`,
counted from the items' lengths, so a huge range among the keys is refused before anything proportional to it is
allocated); then it splices the keys (a list inside a list raises `invalid_index_type`), reads the value's positions
into a fresh slice and hands both to the receiver's `AssignIndexMany` hook, which checks the receiver (with no keys
too), every key and every value and only then writes. A type that declares `AssignIndex` without the hook refuses
every multi-write with `not_assignable` before anything is written (see [extending_types.md](extending_types.md)).
`core.WriteNames` is the name form: a record through its hook; any other receiver raises before anything is
written — a builtin type the error of its single write `x.a = v`, an embedder type `not_assignable`.

## Slices

`Slice` (`x[lo:hi]`; stack: receiver, low, high) and `SliceStep` (`x[lo:hi:step]`; stack: receiver, low, high, step)
push `undefined` for an omitted bound or step and carry the soft bounds in `Op1`:

- **`SliceSoftLow`** (bit 0) — the low bound is soft, `x[?lo:hi]`;
- **`SliceSoftHigh`** (bit 1) — the high bound is soft, `x[lo:?hi]`.

The VM hands the bits to the type's `Slice` / `SliceStep` hook as a `core.SliceSoft` (the same bits); the hook
resolves its bounds through `core.ResolveSliceBounds` / `core.ResolveSliceStep`, where a strict bound out of range
raises and a soft one clamps.

## Bytecode format

`Bytecode.Encode(w, signer)` writes an envelope around the gob stream of the `Bytecode`; integers are
little-endian:

```text
"KVN" | tag length (u16) | tag | core major (u16) | core minor | host major | host minor | gob(Bytecode)
                               |<----------------------- signed region ---------------------------->|
```

- **tag** — the embedder's `vm.Signer` output over the signed region, at most `vm.MaxTagLen` bytes; length 0 means
  unsigned. The versions sit inside the signed region, so a changed version is a trust failure.
- **core version** — `vm.CoreVersion()`, the engine's. A *minor* bump is an addition to a frozen, append-only table
  (an opcode, a member id, a builtin-function slot, a type id, a static pool kind, an operand flag bit that bytecode
  without it reads as before); a *major* bump is a change of
  meaning (an operand layout, a moved, reused or removed (retired) id or slot — bytecode naming it no longer answers
  as it did —, a new field of `Bytecode`/`core.CompiledFunction` — its
  `core.FunctionProto` and `core.FuncInfo` included — or a change to an existing field of any of them or of
  `core.Static`, the envelope or gob format). A behaviour fix bumps nothing.
  This engine's core version is 19.0.
- **host version** — `core.SetHostVersion`, the embedder's, by the same two rules for its own types, modules and
  grant policy. `0.0` means unset, which is legal only while no embedder type, module or enum is registered.

`Bytecode.Decode(r, signer)` reads to EOF and checks, in this order, each refusal a distinct sentinel error for
`errors.Is`:

1. **trust** — with a signer, the tag must be present and verify (`vm.ErrUntrusted`); with `nil`, the tag is
   ignored.
2. **host identity** — embedder types or modules registered and the host version unset: `vm.ErrHostVersionUnset`
   (`Encode` refuses the same way).
3. **compatibility** — the core version, then the host version: accepted iff the major is equal and the file's
   minor is not above the engine's; a host version `0.0` is accepted everywhere, since such bytecode can reference
   only what the engine provides. Otherwise `vm.ErrIncompatible`, naming both versions — recompile from source.
   The pre-envelope format (`KVN002`) is refused the same way.
4. **decode** — the gob stream (`vm.ErrNotBytecode` for a foreign, truncated or corrupt stream). Decoding refuses
   only what it cannot decode without panicking — a truncated field, a count out of range for an `int`, a function
   layout whose signature cannot be built (more optional parameters than fixed ones, a variadic function with no
   parameter slot) — and never panics on any input. A registered enum the bytecode names must be registered here
   with the same elements (below, `Enums`); otherwise `vm.ErrIncompatible`.

Nothing else is checked: a loaded bytecode is **trusted or refused**, and trusted bytecode is our compiler's output,
valid by construction (the compiler's invariants — the static primitive pool holds only `undefined`, `bool`,
`byte`, `rune`, `int`, `float` and `date` — are pinned by tests, not re-checked at load). A party you do not trust
hands you source, not bytecode. Code is serialized only here: the static pool holds no `core.Value`, and the value
codec (`Value.EncodeBinary`) refuses every function and module value. The module grant is not part of the
envelope: `Bytecode.Imports` lists the builtin modules the code can import, and the VM checks it against its own
grant (`VM.SetAllowedModules`) at `Reset`, once per bytecode; `Run` answers a refusal before the first
instruction, so no import is checked while a script runs. `Bytecode.Bindings` names the host's bindings
(`kavun.NewScript`) in global-slot order, and `Bytecode.BindingChecks` gives each typed one (`int limit`) its
`Static.TypeChecks` entry — `-1` for an untyped binding, `nil` when none is typed. The compiler reads a typed binding
as holding its type, so the VM checks the value each typed binding's global holds at the host's two entries into the
code: at the start of every `Run` (after the grant, before the first instruction) and on every host `VM.Call` (one
made outside a run, before the callee's frame is pushed). It stores the value converted (the store rule of a typed
variable) and answers a refusal (`invalid_type`, `(limit) expects type int, got undefined`) there: `Run` stops, the
`Call` answers the error. A callback inside a run is not checked again; the script's own stores into a binding are
checked by its compiled code, and `Compiled.Set` checks before it stores.

## Defaults

- Stack slots = 2048
- Call frames = 1024
- Global slots when no globals provided = 1024

Embedders can choose a different stack size and frame limit with `vm.NewVM(vm.Limits{MaxFrames: …, StackSize: …})`
(a zero field takes the default; `VM.SetLimits` changes them from the next `Reset`), and can pass custom global
storage to `VM.Reset`.

A call from Go back into the script — a callback member (`map`, `for_each`, `reduce`, …) calling its function, a
host builtin calling `VM.Call`, a deferred call — takes two frames: the callee's, and one beneath it whose only
instruction hands control back to Go. Nested callback members (`a.map(e => b.map(f))`, or a function that maps
with itself) therefore reach the frame limit at about half the depth of plain calls; running out raises a fatal
`stack_overflow: native callback frames`. The boundary bounds error handling the way a function call does: a
callback's own deferred `recover()` catches its own raise and the member continues; an error the callback does
not recover leaves the member as the member's error; `recover()` in a function that a deferred body calls through
a member answers `undefined`, as in any function that is not itself deferred.

## Static data pools

Compiled constants live in per-kind pools on `core.Static` (strings, decimals, format specs, compiled functions,
etc.), each referenced from bytecode by pool index (`Op3`). `Unpacks` is one such pool: each entry is the target
list of one destructuring assignment (see [language.md § Destructuring
assignment](language.md#destructuring-assignment)), one `core.UnpackTarget` per target, in source order: `Name`
(`""` for `_`), `Kind` (`UnpackOne` — a name, `_` or `?name`; `UnpackRest` — `...name`, `..._`) and `Soft`
(`?name`). Equal lists share one entry. The same pool holds the names of a name
form `x.(a, ?b)` (`AccessPropertyN`) and of a multi-write by name `x.(a, b) = v` (`AssignPropertyN`), each an
`UnpackOne` with its `Soft`.

It backs the `Unpack` opcode:

| operand | meaning |
| --- | --- |
| `Op1` | N, the targets that bind a name (`_` binds none) |
| `Op2` | `UnpackDeclared` (bit 0) when the list declares its targets by type (`any a, any b = v`): a count refusal's hint writes them declared; bits 1–15 hold 1 + the `Strings` index of the type the targets share (`int a, int b = v`: `"int"`, the hint's optional position `int ?y`), 0 for `any` |
| `Op3` | the `Unpacks` index |

The stack holds the value (the compiler emits the right-hand side). `Unpack` pops it and pushes N parts, the first
named target's part on top, so the stores that follow take them in target order; nothing is pushed when it raises.
`core.Unpack` does the work: it checks the count (by position) or the target forms (by name) before it reads any
part, then reads each part — by position `AccessIndex` for one position and `Slice` for the rest part (an array of
elements for a range), by name `AccessIndex` for a dict/record and `AccessNamedProperty` for a module. A strict part the
value does not hold raises as the single read does (`core.MissError`); a soft one is `undefined`.

`TypeChecks` holds the store checks of typed slots: one `core.TypeCheck` per variable, parameter and result — its
declared type, a `core.TypeSet` (the members' type ids in declared order, `Soft` for a `?` name), and the site its
refusal names (the variable; the function and the parameter; the function and the result). It backs a function's
`ParamChecks` (see Optional parameters) and `CheckType`, which the compiler emits before every store into a typed variable — `=`, a compound
assignment (after the operator), `++` / `--`, a for-in step, a destructuring, a store from a closure or into a
global — except where it proves the value stored as is (a literal of a declared type, a typed variable listing
only declared types), and where the value is a constant the variable accepts converted: the compiler converts it
and pushes the converted constant (`float f = 3` loads `3.0`), unless the result is of a mutable type (`bytes`,
`runes`), which the check builds anew on each store. A store into an undeclared variable has none.

| operand | meaning |
| --- | --- |
| `Op1` | the depth of the value below the top of the stack (0: the top) |
| `Op2` | `CheckElements` (bit 0) for a typed rest (`int ...tail = xs`): the value is an array, each element checked |
| `Op3` | the `TypeChecks` index |

The type test `x is T` reads the same pool: the compiler adds `T`'s type set as an entry (no site) and emits
`TypeTest` after the operand.

| opcode | `Op1` | `Op2` | `Op3` | does |
| --- | --- | --- | --- | --- |
| `TypeTest` (78) | — | — | the `TypeChecks` index | replaces the top of the stack with whether its value is of a type the entry lists, exactly (`core.TypeSet.Holds`: no conversion, an enum by identity, `undefined` when listed); never raises |

`CheckType` replaces the value in place with what the variable holds — the value itself, or its conversion
(`core.TypeSet.Store`) — or raises (`invalid_type`, `invalid_value` for a value out of range); it pushes and pops
nothing. A destructuring or a parallel assignment checks every typed target's value, each at its depth, before the
first store, so a refusal leaves every target as it was:

```text
int x = e:              <e> CHECK_TYPE(0, x) STORE_GLOBAL(x)
n += 1.5:               LOAD_GLOBAL(n) <1.5> BINARY_OP(+) CHECK_TYPE(0, n) STORE_GLOBAL(n)
int q, int r = v:       <v> UNPACK(2) CHECK_TYPE(0, q) CHECK_TYPE(1, r) STORE_GLOBAL(q) STORE_GLOBAL(r)
```

`UUIDs` holds the 16 octets of each distinct uuid constant — a `uuid"…"` literal, or a `uuid(…)` the optimizer
folded — once each, whatever spelling the source used. `LoadStaticUUID` pushes an immutable value pointing at the
entry itself, allocating nothing; `Times` and `LoadStaticTime` work the same way for `t"…"`.

`Regexes` holds one compiled pattern (`*core.Regex`) per distinct regex source — a `re"…"` literal, or a `regex(…)`
the optimizer folded — keyed on the source as written. `LoadStaticRegex` pushes an immutable value pointing at the
entry itself, so every evaluation of one literal answers the same shared value, allocating nothing. The bytecode
carries each entry as its source; decoding compiles it again, and a source that does not compile is a decode error
(`vm.ErrNotBytecode`).

`Enums` holds one descriptor (`*core.Enum`: its name, where it is declared, and per element in declaration order its
identifier, its name and its value, plus the value type of a typed enum) per enum declaration of the program — a
declaration in a function body included, however often the function runs — so an element's identity is its entry.
An element is a value of the one type id `enum` (38) whose `Data` is its position and whose pointer is the entry. The
bytecode carries each entry as its name, its location, its identifiers, its names, its value type and its values —
the values through the binary value codec (`Value.EncodeBinary`); decoding builds it once, and every value the
decoded program makes points at that one entry, so its elements compare equal among themselves (and never with
another decode's). A value type naming an enum records that enum's `Enums` index (`core.TypeMember.EnumIndex`, the
enum added to the pool with it); decoding points it at the entry again, and an index outside the pool is a decode
error (`vm.ErrNotBytecode`). A **registered enum** — one declared in Go, `rounding` or an embedder's
`core.RegisterEnum` — is an entry by reference: the bytecode carries its name and identifiers with a mark, and
decoding resolves the entry to the one descriptor this process registered under that name, so its elements keep their
identity across an encode and a decode (`==`, `x is rounding`, a typed slot). A name this process does not register,
or identifiers that differ from the registered ones (an element is loaded by its position), is refused as
`vm.ErrIncompatible` (`core.ErrUnknownEnum` in the chain). A `TypeChecks` member naming an enum records its `Enums` index
(`core.TypeMember.EnumIndex`); decoding points it at the entry again, and an index outside the pool is a decode
error (`vm.ErrNotBytecode`). Two opcodes read the pool:

| opcode | `Op1` | `Op2` | `Op3` | does |
| --- | --- | --- | --- | --- |
| `LoadStaticEnum` (76) | `bytecode.EnumType` (bit 0) | the element's position | the `Enums` index | pushes the element; with `EnumType`, the enum's namespace value instead — the operand `for e in status` and `array(status)` take, which no other form produces |
| `EnumConvert` (77) | — | — | the `Enums` index | replaces the top of the stack with the element its text names (`status(x)`), or raises `conversion` |

A source module's exported enum is one declaration, so one entry, however often the module is imported: every
importer's element points at it.

A source module's body is a compiled function (below) that its first import in a run calls; it ends by building the
module value from the names it exports, each frozen, and returning it. Every import of a source module is the same
three instructions, `ImportModule`, `CallFunction 0`, `StoreModule`; each source module of the program has a slot
(numbered from 0 as the compiler meets the modules), and the VM keeps the module values a run has initialised by slot,
cleared by `VM.Reset`:

| opcode | `Op1` | `Op2` | `Op3` | does |
| --- | --- | --- | --- | --- |
| `MakeModule` (79) | — | the distance back to the first instruction of the module value's code (the first export's load, or `MakeRecord`) | the `Strings` index of the module's name | replaces the record on top of the stack (export name → value, built by `MakeRecord`) with a source-module value of type id 39 (`module`) answering those names as its members |
| `ImportModule` (80) | — | the module's slot | the `CompiledFunctions` index of the module's body | when the run has initialised the module: pushes its module value and skips the two instructions that follow; otherwise pushes the body, which the `CallFunction 0` after it runs, and counts the module as initialising |
| `StoreModule` (81) | — | the module's slot | — | ends the initialisation: marks immutable, in place, every value the module value on top reaches — its exports, their contents, the variables its functions capture (each `core.FreeVar` marked `Frozen`) — and keeps it under the slot for the rest of the run (the top stays) |

A raise that a top-level `defer` of the module recovers resumes the body at the start of that code (`Op2` back from
`MakeModule`), with an empty operand stack: the import answers the module, its exports as they stand. A raise that
leaves the body ends its initialisation unfinished — from the moment the unwinding passes the body's frame, before
the defers of the frames below it run: nothing is kept under the slot, and the next import runs the body again.

A captured variable lives in a `core.FreeVar` (its `Value`, then a `Frozen` flag; every `ValuePtr` points at one).
`StoreFree` (`Op3` the free variable's index, `Op2` the `Strings` index of its name plus one, 0 for none) raises
`not_mutable` on a frozen one — `cannot assign to 'n': it belongs to a module, which holds nothing that changes` —
so a closure a module's initialisation left behind cannot change what it captured; a variable captured after
initialisation (a closure a module function makes when called) is not frozen.

While a module initialises (from `ImportModule` to its `StoreModule`, nested imports counted), a function of a world
module (a builtin or embedder module registered not pure) raises `module_not_allowed` instead of running
(`core.VM.InitialisingModule`); the check is in the world module's functions only, so no other call pays for it.

`CompiledFunctions` holds one entry per function literal (and per imported source module's body): a
`core.CompiledFunction` whose `*core.FunctionProto` carries everything static — with a nil `Free`:

| field | holds |
| --- | --- |
| `Instructions`, `SourceMap` | the code and the source position of each instruction |
| `NumLocals`, `MaxStack` | the local slots (parameters and named results included) and the operand-stack depth |
| `NumParameters` | the parameter slots, the rest's included |
| `NumOptional` | the optional slots before the rest (`?x`, `x = d`) |
| `VarArgs` | the last slot is a rest |
| `NamedResults` | the named results, in the local slots right after the parameters |
| `ParamChecks` | per parameter slot its `TypeChecks` index, `-1` untyped; nil when no parameter is typed |
| `Info` | the `core.FuncInfo` descriptor: name, definition location, the signature template spelled from the parameter list, the result declaration as written |

`LoadStaticCompiledFunction` pushes a value pointing at the entry itself, allocating nothing; `MakeClosure` builds
a new `CompiledFunction` sharing the entry's proto and holding only the captured variables. In the encoded pool
each entry is the proto's fields followed by its descriptor: the name, the location (file as trace lines spell it, line, column), the template (empty: the bare
pair, rebuilt from the parameter count and the variadic flag) and the result; a template that does not parse
refuses the decode (`vm.ErrNotBytecode`).

## Type ids

Every value carries a one-byte type id (`core/value`); `core.ValueTypes[256]` holds one descriptor per id. Bytecode
records type ids (in the static pool's primitives) and builtin-function slots, so moving either is a bytecode break.
A removed builtin retires its slot for good (`vm.RetiredBuiltinSlots`: the slots of the type tests `is_int` … that
the syntax `x is T` replaced); a new builtin takes a new slot. A module function is reached by its member id and
name, never by its slot, yet a removed one retires both the same way: its id stays commented out in
`core/member/members` (unless another owner answers the name: `per_year`, which moved from `fin` to `calendar`),
its slot stays empty. The slot record starts with `fin` (`fin.RetiredSlots`: `fin.is_year_fraction` … that
`x is fin.T` replaced, `fin.per_year`, and `fin.conventions`, which the enum `fin.day_count`'s namespace forms
replaced); the module functions removed before it (from `math`, `rand`,
`os`, `exec`) left their slots empty without a record and are pinned by name (`TestRetiredModuleFunctions`).

| ids | group |
| --- | --- |
| 0–15 | data-only primitives: `undefined` 0 (must be zero), `bool`, `byte`, `rune`, `int`, `float`, `date`; the rest reserved. Contiguous from 0: only these go into the static pool as primitives |
| 16–31 | internal values and callables: value pointer, builtin function, builtin closure, compiled function, bound member, format spec |
| 32–47 | heap scalars: `string`, `decimal`, `time`, `error`, `uuid`, `regex`, `enum` (38), source module (39, Kavun type `module`) |
| 48–79 | containers: `array`, `dict`, `record`, `range`, `bytes`, `runes`; the rest reserved for planned containers and vectors |
| 80–111 | iterators, each at its container's id + 32 |
| 112–143 | builtin module types |
| 144–191 | module-owned types (`fin.year_fraction`, the `fin.*` tables, …) |
| 192–255 | embedder types (`kavun.UserDefinedType` is 192) |

The language owns ids 0–191, embedders 192–255. Ids 112–191 are frozen: allocated alphabetically on first use,
then append-only, never renumbered; a retired id stays allocated and is never reused (today 124 and 152). A
builtin module's id is its type id (`ImportBuiltinModule`'s `Op3`); its functions live in `core.BuiltinFunctions`
at slot *type id* × `core.ModuleSlotSize` (128) + their index, and the global builtins use slot base 0.
