# Type Reference

Kavun's types form a small number of **shape families** that share one member surface, rather than a flat list
of types each with its own API. This page is the map: what types exist, which family each belongs to, and the
handful of language-wide rules — argument dispatch, the blank set, the universal members, conversions,
member/operator correspondence, callbacks, mutability, truthiness — that every family obeys. The per-type pages
carry the full contracts; [reference/function_matrix.md](reference/function_matrix.md) is the existence table, and
[container_semantics.md](container_semantics.md) covers copying, freezing, aliasing, and views.

## The roster

| type | identity |
| --- | --- |
| [undefined](reference/types/undefined.md) | the absence of a value; propagates through operators, raises at the point of use |
| [bool](reference/types/bool.md) | `true` / `false` |
| [int](reference/types/int.md) | signed 64-bit integer; overflow raises |
| [float](reference/types/float.md) | IEEE 754 double; NaN/±Inf are storable error states, not domain values |
| [decimal](reference/types/decimal.md) | exact decimal arithmetic for money and precision-critical work |
| [byte](reference/types/byte.md) | one octet, 0–255; ordinal, not numeric — arithmetic wraps mod 256 |
| [rune](reference/types/rune.md) | one Unicode code point; ordinal, not numeric |
| [time](reference/types/time.md) | one instant, nanosecond precision, zone-aware |
| [date](reference/types/date.md) | one civil calendar day, `0001-01-01`…`9999-12-31`; no clock, no zone |
| [uuid](reference/types/uuid.md) | a 128-bit identifier (RFC 9562): 16 octets, one canonical rendering, ordered by its octets |
| [error](reference/types/error.md) | a wrapped payload plus classification (`kind`, and the category predicates `is_runtime`/`is_user`/`is_requirement`); always truthy |
| [string](reference/types/string.md) | immutable Unicode text in compact UTF-8; element = the symbol (rune) |
| [runes](reference/types/runes.md) | mutable Unicode text as a materialized symbol array; element = the rune |
| [bytes](reference/types/bytes.md) | mutable raw octet sequence; element = the byte |
| [array](reference/types/array.md) | mutable heterogeneous sequence; the general-purpose container |
| [range](reference/types/range.md) | lazy integer sequence `start..stop` (stop excluded); immutable, computed, never materialized |
| [dict](reference/types/dict.md) | mutable set of keys with attached values; the key is the element |
| [record](reference/types/record.md) | field bag with `r.field` access; **no member surface by design** — free builtins only |
| [function](reference/types/function.md) | callables — script functions, builtins, host closures, bound members; `type_name()` answers `"function"` for all four |
| [module](reference/types/module.md) | a builtin module as `import` answers it: read-only members, dot access only |
| [fs.file](reference/types/fs_file.md), [exec.command](reference/types/exec_command.md), [exec.process](reference/types/exec_process.md) | handles on the world owned by the `fs` and `exec` modules: identity equality, every member impure |
| [re.pattern](reference/types/re_pattern.md) | a compiled regular expression owned by the `re` module: immutable, pure members, equal by source |
| [rand.generator](reference/types/rand_generator.md) | a random source owned by the `rand` module: seeded (reproducible) or entropy; draws are its own state |
| [fin.year_fraction](reference/types/fin_year_fraction.md) | a length of time in years as an exact ratio, owned by the `fin` module: what a day-count convention counts |
| [fin.tiered_rates](reference/types/fin_tiered_rates.md), [fin.tiered_charges](reference/types/fin_tiered_charges.md) | amount-banded rate and fee tables owned by the `fin` module: immutable, validated, built from text or band records |
| [fin.dated_rates](reference/types/fin_dated_rates.md), [fin.dated_charges](reference/types/fin_dated_charges.md) | date-banded rate and fee tables owned by the `fin` module: immutable, validated, built from text or band records |

## The type-shape families

Every type belongs to exactly one family; the family decides which member blocks it carries.

### Scalars

`bool`, `int`, `float`, `decimal`, `byte`, `rune`, `time`, `date`, `uuid`, `error`, `undefined` — values with no elements: no
`len()`, no iteration, no indexing (an index or a field of `undefined` is a missing part and raises, as on any
value, and so does a strict slice of it; a soft read or a soft slice bound answers `undefined` — see its page). Their surface is conversions plus domain members (numeric predicates and
`abs`/`sign` on `int`/`float`/`decimal`; on `decimal` also the money surface — `round(n, mode)` with a
string rounding mode, the `*_round(…, scale, mode)` arithmetic, and `allocate`/`allocate_equal` shares that sum
exactly; calendar accessors on `time`; `version` on `uuid`; `kind`/`value`/`is_runtime`/`is_user`/`is_requirement`
on `error`). `byte` and `rune` are *ordinal* — comparable and orderable but not arithmetic — and they are the
two scalars with text content: they promote into `bytes`/`runes` and carry `.string()`/`.runes()` as content
conversions (`byte(65).string()` is `"A"`, not `"65"`; the render `byte(65).format()` is `"65"`).

### The sequence family

`array`, `string`, `runes`, `bytes`, `range` — one shared surface:

- size and edges: `len` `is_empty` `first` `last`
- the match members: `contains` `count` `index` `index_last` `any` `all`
- add / search / remove: `append` `prepend` `push` `push_first` `insert` `remove` `keep` `splice`,
  the trim/pad/replace/prefix/suffix verbs
- slicing and order: `slice` `chunk` `cut` `cut_exact` `reverse` `sort` `dedup` `unique`
- iteration / aggregation: `for_each` `reduce` `map` `flat_map` `min` `max` (`sum`/`avg` where the elements
  are numeric)

Each type takes the subset its traits allow — `string` drops the mutating twins (it has none), `range` drops
every member that would answer a new materialized sequence (`(1..3).map(f)` raises; write
`(1..3).array().map(f)`; it has no `cut`/`cut_exact` either), the text triple owns
`split`/`partition`/`split_lines`, `array` and `range` own `join`.

Within the family, two **sub-families** decide what a run argument is (see the dispatch section below):

- **The text triple** — `string`, `runes`, `bytes`. Closed: every accepted argument is *text content*, encoded
  into the receiver's representation. An `array` or `range` argument raises.
- **The general family** — `array` and `range` (future homogeneous vector types — `ints`, `decimals` — will
  join it). To an `array`, another `array` or a `range` is a run; anything else, the triple included, is one
  element.

### The map family

`dict` — a set of **keys**, each with an attached value; the key is the element. It shares the element-based
sequence members (`contains`, `count`, `index`, `any`, `all`, `remove`, `keep`, `map`, `reduce`, `for_each`)
where they read on keys, plus `keys`, `values`, and `merge`. Position/order members (`first`, `sort`,
`index_last`, `slice`, …) do not exist on it, and members that would have to choose between the key axis and
the value axis are spelled through the axis explicitly: `d.keys().min()`, `d.values().sum()`.

**Key order on a map is lexical**, on `record` as much as on `dict`, and it is one order shared by everything:
iteration, every key-visiting member, `keys()`/`values()`, the `array()` entries, rendering and encoding. A
map-driven program is reproducible run to run. That order is a visit order, not an index — a map still has no
positional members (see the `dict` page's Exclusions).

`record` belongs here semantically but has **no member surface at all** — that is deliberate. Everything a
record needs is a free builtin with universal domain: `len(r)`, `copy(r)`/`freeze(r)` (and the `_shallow`
pair), `format(r)`, `is_true(r)`, `remove(r, key)`, and the free conversions `array(r)`, `dict(r)`, `record(r)`,
`time(r)`/`date(r)` (components). Field access and assignment (`r.name`, `r.name = v`) are
the operator surface.

A read of a key a map does not hold raises `key_not_found` — `d["zz"]`, `r["zz"]`, `r.zz` — as a read past the end
of a sequence raises `index_out_of_bounds`; `"zz" in d` tests presence, and an assignment creates the key. The soft
slot `d[?"zz"]` / `r.?zz` (`a[?9]` on a sequence) answers `undefined` on a miss, and `d["zz"] ?= v` creates the key
only when it is missing (see [language.md § Soft reads](language.md#soft-reads-xk-and-xname)).

### Reading many parts

Every value with a single read `x[k]` also takes a **key list** `x[k1, k2, …]`, which answers an `array` of the
single reads, one per key, in key order — whatever the receiver's type: an array's elements, the runes of a string or
`runes`, the bytes of `bytes`, the ints of a range, a dict's or a record's values, a module's members (a module's
index takes a member name: `m["pi"]` is `m.pi`). One key and a trailing comma is a key list of one: `x[k,]` is
`[x[k]]`, while `x[k]` is the bare part. The name form `x.(a, b)` is the selector read the same way, an array also
for one name. Every per-key rule — the key's conversion, the bounds, the miss — is the single read's; a `?` marks
one key soft, or every key of a list.

An `array` or a `range` in the index slot is a **list of keys**: it contributes its elements to the key list
(`a[[0, 2]]` is `a[0, 2]`, `a[1..3]` is `a[1, 2]`), so it is never a key itself — a dict cannot hold an array or a
range as a key, and writing through one writes the keys it lists. Text in the slot is always one key. The
same-type part of a sequence is a slice, `x[lo:hi]`. See [language.md § Key lists](language.md#key-lists-xk1-k2).

The same key list is written by the **multi-write** `x[k1, k2, …] = v` (and `x.(a, b) = v`): `v` must have
positions, exactly one per key, and the i-th key receives `v[i]`, each written as `x[k] = v` writes one part (a
dict key or a record field created when missing). Every key and value is checked before the first write, so a
failing multi-write leaves the receiver as it was; one value is never written to every part, and a keyed value is
not copied by name. See [language.md § Multi-write](language.md#multi-write-xk1-k2--v).

The **subset access** `x@(k1, k2, …)` takes the same key list and answers the receiver **narrowed** to those parts,
in its own type — `"hello"@(4, 0)` is `"oh"`, `d@("a", "b")` a dict, `r@("a")` a record — a soft miss left out. A
positional result holds its parts in key order, a repeated key repeated; a dict or a record result is ordered by key,
a repeated key held once. A type that holds no subset of its own answers the nearest one: a `range` an `array` of its
ints, a module a `record` of the named members; a record's fields and a module's members are named by string keys
(`r@("a", "b")`). `x@(…)` is the one spelling: `@` takes nothing but its parenthesised list. The result is always new — mutable, except a `string`, which is
immutable like every string. The member twins are
`get` (`x[k]`, with a default at a miss) and `pick` (`x@(ks)`, with a default filling a miss), on every type with
positions or keys except `record` and `module`. See
[language.md § Subset access](language.md#subset-access-xk1-k2).

### Callables

Functions, closures, builtins and bound members carry exactly the universal set: `copy`, `freeze`, `format`,
`is_true`, `array` — nothing else. `copy`/`freeze` are provable no-ops kept so generic code never type-errors; `format()`
renders the detail form, which states the callable's name, its **arity** — the count of its fixed parameters — and
a `+` when it is **variadic** (accepts more: "N or more"). A script function's rest parameter `...r` is not
counted; its name is its static path, or `anonymous@file:line:col` ([language.md § Functions and
lambdas](language.md#functions-and-lambdas)):

```go
f := func(a, b) { return a }
format(f)                                // "<compiled-function:f/2>"
g := func(a, ...rest) { return a }
format(g)                                // "<compiled-function:g/1+>" — one fixed parameter, then any number
format(func() {})                        // "<compiled-function:anonymous@q.kvn:5:8/0>"
format(min)                              // "<builtin-function:min/1+>"
type_name(func() { return 1 })           // "function" — uniformly for all four kinds
```

A call with a count the callable does not accept raises `wrong_num_arguments`: a builtin or member quotes its
parameter list (`(join) expected ([sep]), got 2 arguments`), and so does a script function, by its name
(`(f) expected (a, b), got 1 argument`, `(g) expected (a, ...rest), got 0 arguments`).

### Member functions are values

A member function read without a call — `x.name` — is a **bound member**: a callable that answers exactly what
`x.name(args)` would. It is a function like any other (`type_name` → `"function"`, `is_callable` → `true`), so it
can be stored, passed and used as a callback:

```go
up := "ab".upper
up()                                  // "AB"
["a", "x"].map("abc".has_prefix)      // [true, false]
format("ab".split)                    // "<bound-member:string.split/0+>" — receiver type, member, arity
```

- **The receiver is captured by value at bind time.** A heap receiver (`array`, `dict`, `bytes`, `runes`, …)
  shares its body, so a later `_in_place` on the original is visible through the bound member
  (`a := [1]; f := a.len; a.push_in_place(2); f()` → `2`); a scalar receiver is a snapshot. Rebinding the
  variable afterwards (`a = a.freeze()`) does not move the bound member: it keeps the value it was bound to.
- **Its arity is the member's.** A bound member reports the fewest arguments the member takes, `+` when it
  takes more, and is a callback like any other function: it is called in the fewest form it accepts (see [Lambda
  callbacks](#lambda-callbacks)). `"abc".contains` (`/0+`) and `"abc".has_prefix` (`/1+`) both accept one
  argument, so both get the element; `"ab".upper` (`/0`) accepts none and is refused. To call a member in another
  form — another argument, another order — wrap it in a lambda: `[2, 3].map(n => "7".pad_start(n, '0'))` →
  `["07", "007"]`.
- **Only dot access binds.** `x["len"]` is an index, `x.len = 1` raises (`not_assignable`; a dict keeps its own
  `has no property` text), and a record field is a field — `r.f` reads the field, a record has no members to bind.
  An unknown name still raises `has no property` (`invalid_selector`).
- Two bound members are equal when they bind the same member to equal receivers (`a.len == a.len`).
  `string(f)` raises like every callable; `format(f)` renders.

Two predicates, two questions: `is_function(x)` is the **type** predicate (`"function"` is a type name, and
every type name has its `is_T`); `is_callable(x)` is the **capability** predicate — the unifier that also
answers `true` for host-defined callable types that keep their own type name.

These equivalences, like every contract in this document, are stated for Kavun's own types. A host-defined type
holds them only as far as its implementation does — one whose registered name is `"function"` answers that from
`type_name` while `is_function` stays `false` — and Kavun does not restrict what an embedder registers.

## string, runes, bytes — the text role model

| type | role | mutability | indexing |
| --- | --- | --- | --- |
| `string` | Unicode text in compact UTF-8, cached symbol count | immutable | O(n) worst case |
| `runes` | Unicode text as materialized symbols | mutable | O(1) |
| `bytes` | raw octets: binary data, ASCII-range text | mutable | O(1) |

`string` and `runes` are **semantically interchangeable** — the same text, two storage strategies — and they
compare equal:

```go
"abc" == u"abc"       // true
```

The element of all text is the **symbol** (a `rune`): `len()` counts symbols, `s[i]` yields a `rune`, `s[i:j]`
slices at symbol boundaries, every member offset is symbol-based. Only `bytes` differs — its element is the
octet. Octet access on a string is `.bytes()`:

```go
s := "héllo"
s.len()              // 5 — symbols, not octets
s[1]                 // 'é'
s[1:3]               // "él"
s.bytes().len()      // 6 — 'é' is two octets in UTF-8
```

Symbols are code points, **not** grapheme clusters — a decomposed character is several symbols:

```go
"é".len()      // 2 — e + a combining accent renders as é but is two symbols
"é".len()            // 1 — the precomposed code point U+00E9
```

**Text that is not valid UTF-8 is data too**, so every conversion among `byte`/`bytes`/`string`/`runes` is
total and lossless: an octet no decoder can read as a symbol becomes its own reserved rune (`U+DC80`–`U+DCFF`)
and encodes straight back to that octet. Nothing raises, nothing becomes `U+FFFD`, and `is_utf8()` is how a
script asks — on `bytes`, `string`, `runes` and `rune` alike, with the same answer for a value and for every
conversion of it, since the conversions are lossless. In source, a `string` literal writes the octet
(`"\xff"`) and a rune or runes literal writes the escape rune (`'\udcff'`, `u"\udcff"`) — the spelling the `v`
render uses too, so a render reads back as its value.
See [string: Undecodable octets](reference/types/string.md#undecodable-octets).

```go
b = bytes([0x61, 0xFF, 0x62])
b.string().bytes() == b     // true — read it, hold it as text, write it back unchanged
b.is_utf8()           // false — asked of the bytes, or of the string or runes they decode to
b.string()[1].byte()        // byte(255) — and now it can be repaired
```

Choose `string` by default: it is correct-by-default (symbol-based everywhere, cached count) at the price of
O(n) worst-case positional work. Choose `runes` for index-heavy or mutating text work. Choose `bytes` for
binary data; it may operate on literal values, subsequences, and caller-supplied element sets, never on symbol
classes or case mappings — so `split`/`trim`/`replace`/`index` exist on `bytes`, while `upper`/`lower`/the
casing family require decoding first (`b.string().upper()`).

## One name, one operation — the argument's type selects the reading

Sequence members never encode the argument's role in the name (there is no `remove_slice`, no `index_any`).
One name per operation; the **argument's type** picks the reading:

| argument | reading |
| --- | --- |
| absent | the type's **blank set** (below) |
| a function | **predicate** — it gets the element, or `(locator, element)` when it does not accept one argument (see [Lambda callbacks](#lambda-callbacks)) |
| the receiver's own kind (own sub-family) | a contiguous **run** |
| anything else | one **element** |
| variadic | a homogeneous **set** on the match side; operands in order on the add side |

```go
"banana".remove('a')          // "bnn"      — element
"banana".remove("an")         // "ba"       — run
[1,2,3,2,3].remove([2,3])     // [1]        — run (own kind)
[1,2,3].contains(func(x) { return x > 2 })   // true — predicate
"a,b;c".split(',', ';')       // ["a", "b", "c"] — variadic set
"abc".contains('a', 'z')      // true — set: "∈ the set" replaces "== the argument"
```

A one-element sequence is the uniform "as one element" hatch: `[1,2].remove([2])` removes the run `[2]`, which
is the element `2`. Runs match **leftmost-longest, non-overlapping** — in a variadic run set where one run
prefixes another, the longest wins, so the set is order-independent:

```go
"abcd".remove("ab", "abc")    // "d"
```

A match set is homogeneous — all elements or all runs; mixing raises and names the mixture, and a function
among several arguments always raises. On the **add** side variadic means operands in order — mixing is the
point: `x.append("ab", 'c')` ≡ `x + "ab" + 'c'`.

Each member declares which readings it takes; an absent reading raises and names the ones it has. Notable
declarations: `push` is the element-only add (a sequence argument raises — that refusal is its purpose);
`any`/`all` refuse the run reading permanently; `trim` takes an element set, never a run (the run forms are
`remove_prefix`/`remove_suffix`); `replace(old, new)` takes element or run in both positions, never a set or a
predicate.

Argument **acceptance** is by safe, unambiguous conversion into the reading's target, and it can be
value-dependent — then the error names the range, not the type:

```go
bytes("ab").push(98)     // bytes([97, 98, 98]) — int reads as the element type
"abc" + b'a'             // "abca" — a byte is an octet of text: its symbol in ASCII range
"abc" + b'\xff'          // "abc\xff" — above it the octet itself, exactly as + bytes([255])
"ab".repeat(2.0)         // "abab" — lossless numeric accepted
"ab".repeat(1.5)         // raises: must be a whole number — never silent truncation
"ab".repeat(true)        // raises: a bool is not a count
```

A numeric, `date` or `time` parameter reads its argument through its type's exact conversion only — the table is in
[stdlib.md § The parameter decides the role](stdlib.md#the-parameter-decides-the-role).

On `range`, the run reading is **deferred, not approximated**: `(0..10).contains(2..4)` raises saying the
vectorized integer sequence type does not exist yet — it never silently materializes an `array`.

## The blank set

The no-argument form of the match members (`trim()`, `split()`, `count()`, `index()`, `keep()`, `remove()`, …)
reads against the type's **blank set** — its notion of insignificant content, one notion projected into each
element domain. Each member reads against it as its own verb implies, so `keep()` keeps the significant
elements while `remove()` removes the blank ones: two different actions that land on the same answer, not one
operation with two names.

| receiver | blank set | canonical member (default pad fill) |
| --- | --- | --- |
| `string` / `runes` | NUL ∪ the Unicode White_Space class | the space `' '` |
| `bytes` | NUL ∪ ASCII whitespace (all the whitespace an octet can express) | the space octet |
| `array` | `undefined` ∪ each element's own zero (`0` **is** blank) | `undefined` |
| `range` | `{0}` | — |
| `dict` | excluded — keys are identities, never filler | — |

```go
"  a  b ".split()                        // ["a", "b"]
[undefined, 0, 1, 2, 0, undefined].trim()  // [1, 2]
[0, "", 5].index()                       // 2 — first significant element
"7".pad_start(3, '0')                    // "007"
"7".pad_end(3)                           // "7  " — default fill is the canonical member
[1].pad_end(3)                           // [1, undefined, undefined]
```

A script that means amounts, where `0` is significant, passes its own set: `amounts.trim(undefined)`.

## The universal surface

Five members exist on (nearly) everything; `record` reaches them through the free forms.

| member | domain | contract |
| --- | --- | --- |
| `is_true()` | every type except `record` (`r.is_true()` calls a field; use `is_true(r)`) | truthiness (see the table below); raises on an error state (NaN) |
| `copy()` / `freeze()` | every type except `undefined` | never type-errors in generic code; no-ops on scalars and callables, real deep operations on containers and `error` |
| `format([spec])` | every type | the render — total, callables included; f-strings use the same path. `spec` is text (`string`, `runes` or `bytes`); any other type raises |
| `array([default])` | every type except `record` (`r.array()` calls a field; use `array(r)`); `undefined` raises without a default | a conversion: a sequence decomposes into its elements, a map into its entries; any other value is one element — `5.array()` is `[5]`, a new mutable array (total there, so the default is never used) |
| `copy_shallow()` / `freeze_shallow()` | `array` and `dict` only (+ `record` free forms) | one level deep — the only types whose elements can be containers |

`undefined` takes no `copy` or `freeze` — `copy(undefined)` raises — but predicates about it answer honestly
(`is_view(undefined)` is `false`, `is_immutable(undefined)` is `true`).

**Conversions** are `x.T([default])`; the free spelling `T(x)` is the same conversion — `"123".int()` ≡
`int("123")`, on `x`'s own type as much as any other: the free form calls `x`'s conversion member, so the two
answer the same value or raise the same error. A type without the member has no conversion to `T` and the free form
raises — a module-owned type as much as a builtin one — except where the free form is the only spelling: `record`,
and an embedder type's own hooks (see
[extending_types.md](extending_types.md)). The default slot is the member's alone
(`int("12x", -1)` raises `wrong_num_arguments`). Every conversion member has the same `([default])` interface on
every type, so code holding a value of unknown type can call it without a type check; a total conversion takes the
default and never uses it. Text → `time` / `date` reads the canonical grammar both ways — `s.time([default])` ≡
`time(s)` — and reading under a **layout** is its own member, `s.parse_time(layout[, default])` /
`s.parse_date(layout[, default])`, beside the free form's `time(s, layout)` (see
[reference/types/time.md](reference/types/time.md#text-layouts)). A free constructor's second argument is always a
construction parameter like that (or the sequences' count), never a default.
One failure mode everywhere — a valid `T` or a catchable raise, never a silent zero, `undefined`, or `false`;
the explicit default converts the miss into a value:

```go
"123".int()          // 123
int("12x")           // raises: cannot convert string to int
"12x".int(-1)        // -1
undefined.int(7)     // 7 — the maybe-missing form rescues absent data...
undefined.array(def)  // answers def ITSELF — a default is answered as-is, never copied
error("boom").int(0)  // raises — ...but never a program error, default or not
(1.9).int()          // 1 — in-range resolution loss is silent, toward zero
(256).byte()         // raises — range violations always raise
[1, 2, "x3"].string()  // raises — container conversions are element-wise, all-or-nothing
[72, 105].runes().string()  // "Hi" — decoding is conversion composition
```

`T()` with no argument is the zero value: `int()` is `0`, `range()` the empty range, `time()` the zero
instant (the unix epoch, `1970-01-01T00:00:00Z`), `uuid()` the Nil uuid (all zero octets). **A conversion to your own type still constructs**, in either spelling: `array`, `dict`, `record`,
`bytes` and `runes` answer a new, independent, **mutable** value — a shallow copy, exactly `x.copy_shallow()`
— so neither `array(a)` nor `a.array()` ever writes through to `a`, and `bytes(b"ab")` turns a constant
literal into a writable buffer. Elements are the values handed in (a frozen element stays frozen); `x.copy()`
is the deep spelling. A conversion **never** hands back shared storage: that is the [`_view`
constructors'](container_semantics.md#views) job and only theirs, and `is_view()` marks their results.
`string` and the scalars are immutable and have no identity, so the same question cannot be asked of them —
`"ab".string()` is the receiver.

A same-type conversion cannot fail, so its trailing default is unreachable; it is still **accepted** on every
type, so generic `x.T(fallback)` code does not break on the one receiver that already has type `T`:

```go
a = [1, 2]
b = a.array()        // a NEW array — a.copy_shallow(), not a
b.append_in_place(9)
a                    // [1, 2] — untouched
(5).int(0)           // 5 — the default is accepted and ignored, on every type alike
```

`.string()` converts *content* (`byte(65).string()` → `"A"`); where the content has no text form —
`dict`, `record`, callables — `.string()` is absent and the free `string(x)` raises too: `format()` is the
answer there. On `undefined` the conversion members exist but demand a default (`undefined.string("-")` →
`"-"`; without one it raises) — see [reference/types/undefined.md](reference/types/undefined.md).

## Members and operators correspond

Members and operators accept and read alike — same readings, same acceptance:

| member | operator |
| --- | --- |
| `x.append(y)` | `x + y` |
| `x.remove(y)` | `x - y` |
| `x.contains(y)` | `y in x` |
| `x.repeat(n)` | `x * n` — `array`/`string`/`runes`/`bytes` only; the operand is a count read exactly as `repeat` reads it (`"ab" * "2"` is `"abab"`), and there is no reflected `n * x` |
| `x.merge(y)` | `x + y` — `dict` only: its add side is a **merge** (last one wins), so it has `merge` where a sequence has `append` |
| `x.slice(i, j)` | `x[i:j]` — the strict slice: a bound out of range, or bounds against the direction, raise `index_out_of_bounds` in both; the soft bounds `x[?i:?j]` (clamped) have no member spelling |
| `x.get(k)`, `x.get(ks)` | `x[k]`, `x[ks]` — the read, one part or an array of the parts of a list of keys; a miss raises the same error in both, and only the member takes a default (answered at a miss). The soft key `x[?k]` has no member spelling (the default is its spelling) |
| `x.pick(ks)` | `x@(ks)` — the subset access, the receiver's type (a `range`: an `array`); a miss raises the same error in both; the member's default fills a miss where the soft key `x@(?k)` leaves it out |

The writes — `x[k] = v`, `x[k] ?= v`, and the multi-write `x[ks] = v` / `x.(a, b) = v` — are statements, with no
member spelling.

The cells where an operator exists **without** the member are on `record` and `module`, all deliberate: a record
can have no members at all (`r.name` is always the field `"name"`), so `record + record` is a merge with no `merge`
member, `k in r` works with no `contains` (it borrows `dict`'s key rules), and `r[k]` / `r@(ks)` have no
`get` / `pick`; a module's names are its functions and constants, so `m[k]` / `m@(ks)` have none either. Everywhere else the pair either
both exist and agree, or both are absent: `range` has
`contains` and `in` and no `+`/`-`/`*`; `record` has neither `-` nor `remove` (field removal is the free
`remove(r, k)`).

Acceptance agrees for every operand the member accepts, and a bad value of an accepted type raises the same
`invalid_value` from both (`"ab" * 2.5`, `"ab".repeat(2.5)`). An operand the member refuses is refused by both,
with the operator's kind — **an operator never raises `invalid_argument_type`**: `"ab" * true` raises
`invalid_binary_operator` where `"ab".repeat(true)` raises `invalid_argument_type` (the operator declines a type
that is no count at all, so an embedder type on the right can still answer it), and so does text that does not
read as an int (`"ab" * "cd"`). In the same way `a[i:j]` reads its bounds as `a.slice(i, j)` does, with
`invalid_index_type` for a refused type or unreadable text. An operator's message names the operand's role, never
an argument: `(*) the count must be a whole number, got 2.5` against the member's `(repeat) argument first must be
a whole number, got 2.5`.

```go
[9] + [1, 2, 3]          // [9, 1, 2, 3] — own kind: run
[9].append([1, 2, 3])    // [9, 1, 2, 3]
[1, 2] + "ab"            // [1, 2, "ab"] — not an array: element
[9] + (1..4)             // [9, range(1, 4)] — a range is an element too
[1, 2, 3] - [2, 3]       // [1] — removes every occurrence of the run, not set difference
"ell" in "hello"         // true
"a" in dict({a: 1})      // true — the key is the element
```

Operators take only the **value** readings — the predicate reading belongs to members. `y in x` with a
callable `y` raises outright (`(in) an operator operand is always a value`); `+` and `-` treat a callable as
an ordinary element value (`[1, 2] + func() { return 1 }` appends the function).

The **receiver — the left operand — decides the result type**:

```go
type_name(u"ab" + bytes("cd"))          // "runes"
type_name(u"ab".append(bytes("cd")))    // "runes"
```

A member may be wider than its operator exactly where the operator has no receiver context to resolve an
ambiguity: `bytes("ab").push(98)` works, `bytes("ab") + 98` raises (`65` as text is ambiguous — `"65"` or
`'A'`).

Through every operator except `==`/`!=` (which answer honestly) and `in` (membership is a question that raises on an absent container), `undefined` **propagates** and `error` **raises**:

```go
undefined + 1            // undefined
undefined < 1            // undefined
error("x") + 1           // raises: error + int
```

## Lambda callbacks

A member that takes a function calls it in the **fewest form it accepts**. Every callable — a script function, a
builtin, a bound member — answers its arity and whether it is variadic, and "accepts `k` arguments" means `k`
equals the arity, or the callable is variadic and `k` is larger:

| callback | gets | when it accepts |
| --- | --- | --- |
| element (`map`, `for_each`, a predicate, …) | the element (`dict`: the key) | one argument |
| | `(index, element)` (`dict`: `(key, value)`) | two arguments, not one |
| `reduce` | `(acc, element)` (`dict`: `(acc, key)`) | two arguments |
| | `(acc, index, element)` (`dict`: `(acc, key, value)`) | three arguments, not two |

Anything else raises (`expects type f/1 or f/2, got <compiled-function:anonymous@q.kvn:3:12/0>`). The kind of callable never
matters — only its pair:

| callable | arity, variadic | element callback gets |
| --- | --- | --- |
| `func(x)` | 1, no | the element |
| `func(i, x)` | 2, no | `(index, element)` |
| `func(x, ...rest)`, `min`, `"ab".has_prefix` | 1, yes | the element |
| `func(...args)`, `int`, `"ab".contains`, `[].append` | 0, yes | the element |
| `func()`, `"ab".upper` | 0, no | refused |

```go
["a", "b"].map(func(i, x) { return string(i) + x })      // ["0a", "1b"]
[3, 1].map(min)                                          // [3, 1]
["1", "2"].map(int)                                      // [1, 2]
["a", "z"].keep("abc".contains)                          // ["a"]
[1, 2, 3].reduce(0, func(acc, x) { return acc + x })     // 6
[1, 5, 2].reduce(0, max)                                 // 5
dict({a: 1, b: 2}).keep(func(k, v) { return v > 1 })   // dict({"b": 2})
dict({a: 1, b: 2}).map(func(k, v) { return v * 10 })     // dict({"a": 10, "b": 20}) — keys fixed
dict({a: 1, b: 2}).reduce(0, func(acc, k, v) { return acc + v })  // 3
```

**A lambda is the one way to call a callable in another form** — to choose the form, reorder, fix or drop
arguments. There is no adapter builtin:

```go
["a", "b"].map((i, x) => x + string(i))      // ["a0", "b1"] — reorder
["7", "42"].map(x => x.pad_start(3, '0'))    // ["007", "042"] — fix an argument
[5, 6].map((i, x) => x * 2)                  // [10, 12] — drop the index the form supplies
```

`for_each(fn)` makes a **full pass**, ignores the callback's return value, and returns the receiver — a return
value is never a control signal. Early exit belongs to `for`/`break` or to a search member (`index(fn)`, `any(fn)`, `all(fn)`):

```go
total := [0]
[10, 20].for_each(func(x) { total[0] += x; return false })  // return value ignored
total[0]                                                     // 30 — both elements visited
```

`map` is strictly 1:1 and returns the receiver's type. On the text triple a callback answering a sequence or
`undefined` raises (the message names the alternative); `flat_map` is the map-then-concatenate form — it
splices sequence results and drops `undefined`. On `array`, a nested result simply nests.

## Mutability

Four types have mutable bodies — `array`, `bytes`, `runes`, `dict`; everything else is an immutable value.
Every member is non-mutating by default; where mutation is observable and worthwhile the member has an
`_in_place` twin that leaves the same content in the receiver as `y = x.m(...)` leaves in `y`, mutates the
receiver, and returns it (so mutators chain). On a frozen receiver an `_in_place` member raises an error of
kind `not_mutable`. `string` is the one sequence type with **no mutating member at all** — the single fact
that decides between `string` and `runes`. Freezing is `freeze()` (deep) / `freeze_shallow()` (header-only);
see [container_semantics.md](container_semantics.md) for copying, freezing, aliasing, and views.

## Truthiness

Truthiness is inequality with the type's own zero value: `x.is_true()` ⟺ `x != T()`. Derived, not enumerated —
spelled `is_true` in member and free form (the free `bool(x)` is the *conversion*, not truthiness).

| value | `is_true()` |
| --- | --- |
| `0`, `0.0`, `decimal(0)`, `byte(0)`, `rune(0)` | `false` |
| `""`, `u""`, empty `bytes`, `[]`, empty `dict`/`record`, `range()` | `false` |
| `time()` (the zero instant: the unix epoch, in any zone) | `false` |
| `date()` (`1970-01-01`) | `false` |
| `uuid()` (the Nil uuid, `00000000-0000-0000-0000-000000000000`) | `false` |
| `false`, `undefined` | `false` |
| every `error` — payload truthy or not | `true` (an error without a payload is not an error) |
| `float("nan")` | **raises** — NaN is neither true nor false in a boolean context |

```go
error("").is_true()      // true — the single stated base case
float("nan").is_true()   // raises
```

NaN and ±Inf on `float` are storable, sortable (total order, NaN first, NaN reflexively equal to itself) and
comparable, but every arithmetic on them raises — so they are interrogable without triggering the raise:
`is_nan()` / `is_inf()` exist on every numeric type and answer constant `false` where the type cannot
represent the sentinel (`(5).is_nan()` is `false`; `decimal` has no infinities).
