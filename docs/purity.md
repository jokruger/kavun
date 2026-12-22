# Purity Contract

This document defines the purity contract that operators, methods, and type-descriptor hooks in Kavun must obey. It
is the source of truth used by the AST optimizer to decide which subexpressions may be evaluated at compile time.

The contract is enforced mostly by convention and code review. There is no per-operator purity metadata; the
categories below are properties of the descriptor field a function is bound to, not of the specific token it
dispatches on. When a new hook function is added, its author is responsible for ensuring it obeys the category rule.

Member calls are the one exception: they carry per-*member-name* purity metadata within a type — a `Methods` table
entry's `Pure` flag, or `ValueTypeDescr.IsNamedMethodPure(name string) bool` for a name answered by the
`CallNamedMethod` hook — because unlike operators, purity genuinely varies by member name within a single type (e.g.
an `_in_place` member mutates while its siblings do not; `record`'s member dispatch redirects to an
arbitrary stored callable of unknown purity). See "Method purity" below.

A folded constant is part of the bytecode, not of a run: it is never charged to a run's memory budget
(`vm.Limits.MaxMemory`), so the optimizer folds only results that build at most 64 KB and leaves a bigger one as
written, for the run to build and charge.

## Definitions

A function is **pure** in Kavun when all of the following hold:

- It does not read any external state (wall-clock time, random, environment variables, filesystem, network,
  imports, module globals, static registries).
- It does not write to any state observable outside itself (its receiver, its arguments, any captured or shared
  container, or any of the above external sinks).
- Given the same inputs (receiver + arguments), it always returns an equal result (or the same runtime error).

A **runtime error** raised by a pure function does not make it impure. A pure function may raise `division by zero`,
`index out of bounds`, `decimal overflow`, `invalid conversions`, etc. — the error is a deterministic function of the
inputs.

Iterator advancement is a special case: advancing an iterator mutates the iterator's internal cursor. This is a
localized, encapsulated write and is documented explicitly below rather than being treated as a general impurity.

## Categories

### 1. Always pure (foldable by the optimizer)

The following `ValueTypeDescr` hooks must be pure for every registered type. Adding a type whose implementation
breaks the contract is a bug.

| Hook | Notes |
| --- | --- |
| `UnaryOp` | All unary operators. |
| `BinaryOp` | All binary operators except `==`/`!=` — `+ - * / % & | ^ &^ << >>`, `< <= > >=`, `in`, `not in`. |
| `AccessIndex`, `AccessNamedProperty` | Read-only index or property access (`a[i]`, `r.k`), answering the part, a miss or an error; a `Properties` table entry's `Get` likewise. |
| `AccessIndexMany` | The optional multi-read over a run of keys (`a[i, j]`): `AccessIndex` key by key, writing only the caller's `vals`/`found` and never the keys. |
| `Gather` | The optional rebuild of the subset access (`a@(i, j)`): a new value of the receiver's type from the parts already read, never changing the receiver or the caller's slices. |
| `Slice` | Two-part slice (`a[i:j]`). |
| `SliceStep` | Three-part slice (`a[i:j:k]`). |
| `Contains` | the `in` operator — contains' value readings; returns `(bool, error)`, raising on an unacceptable operand rather than answering a silent false. |
| `Elem` | the single-variable `for x in ...` binding — the container's element (a map iterator answers the key); defaults to the `Value` hook. |
| `Len` | Container length. |
| `Equal` | Value equality. |
| `IsTrue` | Truthiness test. |
| `IsIterable`, `IsCallable`, `IsVariadic`, `Arity` | Value-shape predicates. |
| `FuncInfo` | A callable's descriptor (name, definition location, signature, result); `false` for a non-callable. |
| `Name`, `String`, `Format`, `Interface` | Textual / host projections. |
| `EncodeJSON`, `EncodeBinary` | Serialization. |
| `Copy` | Copy hook backing `copy()`/`copy_shallow()`. `deep=true` recursively copies nested `Value`s (`copy()`); `deep=false` only clones the top-level container/wrapper, leaving nested structure shared with the source (`copy_shallow()`). Sharing on the `deep=false` path doesn't make this impure — nothing is mutated or read from external state either way; returning a value that aliases the receiver's nested storage is not itself a write. |
| `Iterator` | Constructs a fresh iterator. Iterator advancement is a separate hook — see below. |
| `As*` | Value conversions. |
| `Footprint` | The optional size report of a host type for the memory walk: the body's bytes, handing the walk every `Value` it holds; never changes the value. |

Operators additionally must not mutate their receivers or arguments. When constructing a new value, prefer
`slices.Concat` or an explicit `make + copy` over `append(receiver, ...)`, because `append` will silently write into
the receiver's backing storage when spare capacity exists.

Member calls (`Methods` table entries and the `CallNamedMethod` hook) are deliberately absent from this table: unlike
every hook above, they are not pure for every registered type by contract — purity varies per member name within a
type. See the "Method-dependent" category below.

The VM's `Unpack` opcode (destructuring assignment, `a, b := ...`; `core.Unpack`) is not a `ValueTypeDescr` hook,
but is pure by composition for every value except a module: it only ever calls the already-pure `Len`,
`AccessIndex` and `Slice` hooks (by position) or `AccessIndex` (by name, for a dict/record), builds a new value for
the rest part, and never mutates the value it destructures; a module's exports are read through
`AccessNamedProperty`, which takes the VM. The optimizer does not fold a destructuring as a whole: its constant and
copy propagation and dead-assignment elimination act on single-target assignments only (see the
`len(as.LHS) != 1` guards in `compiler/optimizer.go`), and treat every target of a list — plain, soft or rest — as
a definition of its name, so a name bound by one is never replaced by an earlier value.

The multi-reads are pure by composition too: `core.ReadMany` (the key list `x[k1, k2]`, `AccessIndexN`, and a list
in a single index slot) only calls `AccessIndex` / `AccessIndexMany` and builds a new array; the name form
`x.(a, b)` (`AccessPropertyN`) calls what the selector calls. A key list of foldable operands is foldable
(`len("hello"[0, 4])` folds to `2`); its array result is never a literal, so it folds only inside an enclosing
foldable expression. The name form, like the selector, is never folded. The subset access `x@(k1, k2)`
(`core.ReadSubset`) reads its keys as `ReadMany` does and calls `Gather`, so it is foldable on the same terms; a
text result is a literal (`"hello"@(4, 0)` folds to `"oh"`), a container one folds only inside an enclosing
foldable expression, and a read that raises is left to raise at run time.

### 2. Always impure (never folded)

| Hook | Reason |
| --- | --- |
| `AssignIndex`, `AssignNamedProperty` | Write into the receiver (`a[i] = v`, `r.k = v`); a `Properties` table entry's `Set` likewise. |
| `AssignIndexMany` | The multi-write (`a[i, j] = v`, `core.WriteMany`; a type without it refuses every multi-write): writes into the receiver, all or nothing, never the caller's `keys`/`vals`. A multi-write is a statement; the optimizer treats its receiver as written and its keys and value as read, as for `a[i] = v`. |
| `DecodeBinary` | Writes into a `*Value` target. |

### 3. Localized state (documented exception)

| Hook | Reason |
| --- | --- |
| `Next`, `Key`, `Value` (on iterator values only) | Advance and read the iterator's cursor. The iterator itself is expected to be held by a single consumer for the duration of the iteration; the optimizer never speculatively evaluates iterator advancement. |
| `rand.generator` draws (`draw_int`, `draw_float`, `draw_bytes`, `draw_perm`, `draw_norm`, `draw_exp`) and `array.shuffle(g)` | Move the generator's state — the same localized write as an iterator's cursor, registered with `NewMethod` so the optimizer never folds a draw. The `rand` module itself is pure (it reads nothing from the world); only `os.rand_generator()` reads entropy. A frozen generator refuses every draw (`not_mutable`): see below. |

A member or hook that changes a value a script holds — a draw, an `_in_place` twin, an assignment hook — refuses a
frozen receiver before it changes anything (`not_mutable`; an assignment hook `not_assignable`): **a frozen value
changes nothing it holds**, for every type, and a type whose members change the value is created mutable. A
function's receiver and captured variables are not frozen by `freeze` (they are by a module's freeze at the end of
initialisation). Like the purity contract, a host type keeps this by
review ([extending_types.md](extending_types.md#a-frozen-value-changes-nothing)); it is what makes a value safe in a
source module's scope, frozen when the module's initialisation ends ([language.md § Modules](language.md#modules)).

### 4. Mutate-dependent: takes an explicit `mutate bool`

| Hook | Rule |
| --- | --- |
| `Delete` | `mutate=false` returns an independent container without the given key (the free `remove()`) — pure, works regardless of the receiver's mutability. `mutate=true` removes the entry from the receiver in place (`remove_in_place()`) — impure, raises `not_mutable` on an immutable receiver. |
| `Append` | `mutate=false` returns a fresh, independent value with the items joined (`concat()`) — pure, works regardless of the receiver's mutability, even with zero items. `mutate=true` mutates the receiver's own backing struct in place and returns it (`concat_in_place()`) — impure, rejects an immutable receiver (`not_mutable`) and then a view (`not_resizable`: a `slice_view` or `chunk_view` window has a fixed length) before reading the items; the resulting backing storage may or may not be reused/reallocated, mirroring Go's own `append`, but the receiver mutation itself is unconditional and deterministic either way. |

Only the `mutate=false` branch is ever a folding candidate — the optimizer's method-call gate resolves this per
method *name* (`"remove"` vs. `"remove_in_place"`, `"concat"` vs. `"concat_in_place"`) via `core.MemberIsPure`, exactly
like any other method-dependent case (see category 6 below); the hook's own `mutate` parameter is Go-internal
plumbing shared between both spellings; it isn't itself consulted by the optimizer.

### 5. Callable-dependent

| Hook | Rule |
| --- | --- |
| `Call` | Pure iff the callable is (a) `*BuiltinFunction` with `Pure == true`, or (b) a `*CompiledFunction` whose body has been proven pure by an interprocedural purity pass. Never pure for arbitrary closures. A bound member (`x.name` read as a value) calls exactly as `x.name(args)` does, so its purity is that member's; the optimizer never folds the binding itself — a selector is not a foldable expression. **Currently, only (a) is implemented** — the optimizer never folds a call to a user-defined function; (b) is the contract such a pass would need to satisfy if one is added (see `compiler/optimizer.go`'s `foldConstantSubexpressions` doc comment). |

### 6. Method-dependent

| Hook | Rule |
| --- | --- |
| `Methods` entries, `CallNamedMethod` | Not one fixed category — purity varies per member name within a type. A call is a folding candidate only when `core.MemberIsPure(type, name)` returns `true` for the member being invoked **and** every argument independently satisfies `isFoldableExpr`. See "Method purity" below for the full mechanics, including the higher-order caveat. |

## Method purity

A member call is dispatched by member ID to the type's `Methods` table, or by name to its `CallNamedMethod` hook, so
the dispatch itself tells the optimizer nothing about which specific member is being invoked or what was passed to
it. Two independent checks gate folding a member call, both of which must pass: `core.MemberIsPure` decides whether
*this member, on this type* is eligible at all; argument foldability (covered by the higher-order caveat below)
decides whether *this particular call* is safe given what was actually passed to it.

### `MemberIsPure`: the per-member-name gate

`core.MemberIsPure(t, name) bool` answers the bound `Methods[id]` entry's `Pure` flag when the type tables the name,
and otherwise the type's `ValueTypeDescr.IsNamedMethodPure(name string) bool`. Both report whether calling the named
member on this type is safe for the optimizer to fold. A table entry's `Pure` is the optimizer's claim — on the call
path nothing reads it — and `SetValueType` refuses a `Pure` entry whose name ends in `_in_place`, and an entry named
after a conversion `T` that is not `Pure` with the template `([T ?default])` or `([default])` (below).
The contract for `IsNamedMethodPure`: it answers `true` only for a name the type actually answers on the name path;
an unknown name is `false`.

- **Signature is name-only, no `Value` or args.** Purity of a method is a property of the *type*, not of any
  particular receiver instance or call site — the same method name is pure (or not) for every value of that type.
- **Conservative by construction.** `DefaultValueType.IsNamedMethodPure` always returns `false`, and a table entry is
  impure unless it was built with `NewPureMethod`. A type — built-in or registered via `SetValueType` — that
  doesn't explicitly claim a member is treated as "unknown, don't fold." This means adding a new type, or a new
  method to an existing type, never silently becomes foldable; it must opt in.
- **Only consulted when the receiver's type is already statically known** — i.e. the receiver AST node is already a
  literal (either written directly in source, or already folded to one earlier in the same bottom-up optimizer
  pass — see `isFoldableExpr`'s `MethodCall` case in `compiler/optimizer_impl.go`). If the receiver isn't (yet) a
  literal, its type is unknown and the method call is never a folding candidate, regardless of `MemberIsPure`.
- **Where the claims sit.** Every builtin type except `record` tables its members, and each entry's claim is the
  `pure`/`impure` word of its `//kavun:member` directive — the generated table builds a `pure`
  entry with `NewPureMethod`, an `impure` one with `NewMethod` ([conventions.md § Declaring native
  functions](conventions.md#declaring-native-functions-directives-and-kavun-gen)). The name path claims nothing:
  the two builtin types that set `IsNamedMethodPure` — `record` and `module` — set it to a constant `false`, and
  every other builtin type keeps the default `false`. A mutating member carries the `_in_place` suffix and is declared `impure`, and
  `SetValueType` refuses a `Pure` entry whose name ends in `_in_place`, so the suffix stays load-bearing: a
  mutating member is never folded. The composite-literal receiver check (`IsScalarLiteral()` is `false` for
  array/bytes/runes/dict literals, so `isFoldableExpr` rejects the receiver before `MemberIsPure` is consulted)
  is a second, independent line of defence. `record`'s constant `false` has its own reason: it has no member
  surface at all — a method call on a record is field access to a stored callable, whose purity is unknowable by
  name. `module` answers its functions through its table (each `fn` directive's `pure`/`impure`), so its name path
  is never a folding candidate either.
- **The free conversions rely on the claim being enforced at registration.** The conversion builtins (`int`,
  `string`, `array`, …) are declared pure, and `T(x)` answers by calling `x`'s `T` entry. A member named after a
  conversion `T` is that conversion, so it must be `Pure` with the template `([T ?default])` (or the untyped
  `([default])`): type registration refuses
  any other entry under the name (`SetValueType` and `ModuleBuilder.Register` — for a module-owned type — answer a
  `host` error; a builtin type panics at init, and so does a builtin module, whose generated init panics on the
  error), and `kavun-gen` refuses the directive. A pure builtin therefore never runs an impure body. A module's own
  functions are exempt, because a module converts through nothing but its universal `array()`.

### The higher-order caveat: function-valued arguments

Some methods that `MemberIsPure` marks pure are higher-order — `string.keep`, `.count`, `.for_each`,
`.index`, `.all`, and `.any` all accept a callback. (`array`/`dict` have the analogous
`keep`/`map`/`reduce`/`for_each`/`all`/`any`/`index`/`count` members, but as noted above those never reach
this point today: their receivers are never foldable literals in the first place.)

A method's own logic — iteration, predicate application, result construction — being pure doesn't make the call as a
whole safe to fold if a function-valued argument's own behavior is unknown. The correct rule, in principle, is:

> A method call is pure iff every function-valued argument passed to it is also pure.

## Module purity is a grant class, not a folding claim

A builtin module carries one `Pure` flag (`core.NewModule(id, name, pure)`): whether the module as a whole only
computes. It decides the **default grant** — a pure module is importable without the host's permission — and
nothing else. Folding is still per function: `PureFn` registers a function the optimizer may fold, `Fn` one it
never folds, exactly as `NewPureMethod`/`NewMethod` do for a type's members. A module itself is never folded
(an `import` is not a foldable expression).

A source module declares no flag: it reaches the world exactly when it imports a world module, directly or through
another source module, and the grant of that module covers it. It holds no state of its own (a function storing
into a module-scope variable is a compile error, and its values are frozen when its top-level code ends), and its
initialisation has no world effects (a world function called there is refused: at compile time when written in the
top-level code, at run time when reached indirectly), so initialising it is deterministic — computed once per run,
whose count and moment are unobservable (docs/language.md § Modules).

## Escape hatch: `_in_place` methods

If a mutating method is ever required on a container type, it MUST be exposed under a name ending in `_in_place`
(see [Conventions](conventions.md#mutating-vs-non-mutating-methods)). Such methods are covered by the impure
category above and are never folded.

Prefer, in order:

1. Adding the operation as a pure method that returns a new value.
2. Exposing the impure operation as a top-level builtin function (registered with `Pure = false`).
3. Only as a last resort, adding an `_in_place` method on the type descriptor.
