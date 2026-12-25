# Type Reference

Kavun's types form a small number of **shape families** that share one member surface, rather than a flat list
of types each with its own API. This page is the map: what types exist, which family each belongs to, and the
handful of language-wide rules — argument roles, contextual defaults, the universal members, conversions,
member/operator correspondence, callbacks, mutability, truthiness — that every family obeys. The per-type pages
carry the full contracts; [reference/function_matrix.md](reference/function_matrix.md) is the existence table, and
[container_semantics.md](container_semantics.md) covers copying, freezing, aliasing, and views.

## The roster

| type | identity |
| --- | --- |
| [undefined](reference/types/undefined.md) | the absence of a value; answers questions about itself, raises where its value is needed |
| [bool](reference/types/bool.md) | `true` / `false`; the int `1` / `0` next to a number |
| [int](reference/types/int.md) | signed 64-bit integer; overflow raises |
| [float](reference/types/float.md) | IEEE 754 double; NaN/±Inf are storable error states, not domain values |
| [decimal](reference/types/decimal.md) | exact decimal arithmetic for money and precision-critical work |
| [byte](reference/types/byte.md) | one octet, 0–255; byte with byte stays a byte (`+ -` wrap mod 256; `* / %` raise), with any other number it widens |
| [rune](reference/types/rune.md) | one Unicode code point; ordinal, not numeric |
| [time](reference/types/time.md) | one instant, nanosecond precision, zone-aware |
| [date](reference/types/date.md) | one civil calendar day, `0001-01-01`…`9999-12-31`; no clock, no zone |
| [uuid](reference/types/uuid.md) | a 128-bit identifier (RFC 9562): 16 octets, one canonical rendering, ordered by its octets |
| [regex](reference/types/regex.md) | a compiled regular expression (RE2: linear time), written `re"…"`; equal by its source; results follow the subject's text type |
| [enum](reference/types/enum.md) | the elements of the enum types — a script's own (`type status = enum { … }`) and the builtin ones (`rounding`, `calendar.month`, …): immutable, equal only to themselves, ordered by declaration, each with a name (its text) and an optional constant value; `type_name` is the enum's name |
| [error](reference/types/error.md) | a wrapped payload plus classification (`kind`, and the category predicates `is_runtime`/`is_user`/`is_requirement`); always truthy |
| [string](reference/types/string.md) | immutable Unicode text in compact UTF-8; element = the symbol (rune) |
| [runes](reference/types/runes.md) | mutable Unicode text as a materialized symbol array; element = the rune |
| [bytes](reference/types/bytes.md) | mutable raw octet sequence; element = the byte |
| [array](reference/types/array.md) | mutable heterogeneous sequence; the general-purpose container |
| [range](reference/types/range.md) | lazy integer sequence `start..stop` (stop excluded); immutable, computed, never materialized |
| [dict](reference/types/dict.md) | mutable set of keys with attached values; the key is the element |
| [record](reference/types/record.md) | field bag with `r.field` access; **no member surface by design** — free builtins only |
| [function](reference/types/function.md) | callables — script functions, builtins, host closures, bound members; `type_name()` answers `"function"` for all four |
| [module](reference/types/module.md) | a namespace, not a value: `m := import("x")` declares a module name, read only by name (`m.x`, `m.x(…)`, `m.(a, b)`, `a, b := m`, `m@("a", "b")` a record); every other use is a compile error |
| [fs.file](reference/types/fs_file.md), [exec.command](reference/types/exec_command.md), [exec.process](reference/types/exec_process.md) | handles on the world owned by the `fs` and `exec` modules: identity equality, every member impure; a frozen handle refuses the members that change it |
| [rand.generator](reference/types/rand_generator.md) | a random source owned by the `rand` module: seeded (reproducible) or entropy; draws are its own state, so a frozen generator refuses them |
| [fin.year_fraction](reference/types/fin_year_fraction.md) | a length of time in years as an exact ratio, owned by the `fin` module: what a day-count convention counts |
| [fin.tiered_rates](reference/types/fin_tiered_rates.md), [fin.tiered_charges](reference/types/fin_tiered_charges.md) | amount-banded rate and fee tables owned by the `fin` module: immutable, validated, built from text or band records |
| [fin.dated_rates](reference/types/fin_dated_rates.md), [fin.dated_charges](reference/types/fin_dated_charges.md) | date-banded rate and fee tables owned by the `fin` module: immutable, validated, built from text or band records |

## The type-shape families

Every type belongs to exactly one family; the family decides which member blocks it carries.

### Scalars

`bool`, `int`, `float`, `decimal`, `byte`, `rune`, `time`, `date`, `uuid`, `regex`, `enum`, `error`, `undefined` — values
with no elements: no `len()`, no iteration, no indexing (an index or a field of `undefined` is a missing part and raises, as on any
value, and so does a strict slice of it; a soft read or a soft slice bound answers `undefined` — see its page). Their surface is conversions plus domain members (numeric predicates and
`abs`/`sign` on `int`/`float`/`decimal`; on `decimal` also the money surface — `round(n, mode)` with a
`rounding` mode (`rounding.half_even`, a builtin enum), the `*_round(…, scale, mode)` arithmetic, and `allocate`/`allocate_equal` shares that sum
exactly; calendar accessors on `time`; `version` on `uuid`; the matching members on `regex`;
`kind`/`value`/`is_runtime`/`is_user`/`is_requirement` on `error`; the universal set and `value` on an `enum`
element, [§ Enums](#enums)). `byte` and `rune` are *ordinal* — comparable and orderable, with arithmetic of their own (a byte with a byte wraps
mod 256 under `+` / `-` and widens next to any other number; a rune moves by an int offset) — and they are the
two scalars with text content: they promote into `bytes`/`runes` and carry `.string()`/`.runes()` as content
conversions (`byte(65).string()` is `"A"`, not `"65"`; the render `byte(65).format()` is `"65"`).

### The sequence family

`array`, `string`, `runes`, `bytes`, `range` — one shared surface:

- size and edges: `len` `is_empty` `first` `last` `first_if` `last_if`
- the match members, each a value form beside its test form: `contains`/`contains_if`
  `contains_only`/`contains_only_if` `count`/`count_if` `index`/`index_if` `index_last`/`index_last_if`
  `keep`/`keep_if` `remove`/`remove_if` `separate`/`separate_if` `replace`/`replace_if` `trim`/`trim_if` (with
  `_start`/`_end`); the quantifiers `any` `all` `none`; `take_while` `drop_while`
- add: `push` `push_first` (elements), `concat` `concat_first` (sequences), `insert` `splice`, the pad and
  prefix/suffix verbs
- slicing and order: `slice` `chunk` `cut` `cut_exact` `reverse` `sort` `rsort` `dedup` `unique` (and on
  `array` the function forms `sort_by` `rsort_by` `sort_with` `min_by` `max_by` `unique_by` `dedup_by`
  `group_by` `count_by`)
- iteration / aggregation: `for_each` `reduce` `map` `flat_map` `min` `max` (`sum`/`avg` where the elements
  are numeric)

Each type takes the subset its traits allow — `string` drops the mutating twins (it has none), `range` drops
every member that would answer a new materialized sequence (`(1..3).map(f)` raises; write
`(1..3).array().map(f)`; it has no `keep`/`remove`/`trim` family and no `cut`/`cut_exact` either), the text triple
owns `split`/`split_if`/`split_once`/`split_once_if`/`split_lines`, `array` and `range` own `join`.

What one argument is depends on the receiver's element (see [One name, one argument role](#one-name-one-argument-role)):

- **The text triple** — `string`, `runes`, `bytes`. Closed: every accepted argument is *text content* — a symbol
  or a piece of text — encoded into the receiver's representation. An `array` or `range` argument raises.
- **`array`** — any value is one element, an `array` included; the sequence verbs (`concat`, `+`, the
  prefix/suffix family) take arrays.
- **`range`** — an int is one element.

### The map family

`dict` — a set of **keys**, each with an attached value; the key is the element. It shares the element-based
sequence members where they read on keys — the value forms take keys (`contains`, `contains_only`, `count`,
`keep`, `remove`), the test forms and quantifiers a callback (`contains_if`, `contains_only_if`, `count_if`,
`keep_if`, `remove_if`, `index_if`, `any`, `all`, `none`), and `map`, `reduce`, `for_each` — plus `keys`,
`values`, and `merge`. Position/order members (`first`, `index`, `sort`, `index_last`, `slice`, …) do not exist
on it, and members that would have to choose between the key axis and
the value axis are spelled through the axis explicitly: `d.keys().min()`, `d.values().sum()`.

**Key order on a map is lexical**, on `record` as much as on `dict`, and it is one order shared by everything:
iteration, every key-visiting member, `keys()`/`values()`, the `array()` entries, rendering and encoding. A
map-driven program is reproducible run to run. That order is a visit order, not an index — a map still has no
positional members (see the `dict` page's Exclusions).

`record` belongs here semantically but has **no member surface at all** — that is deliberate. Everything a
record needs is a free builtin with universal domain: `len(r)`, `copy(r)`/`freeze(r)` (and the `_shallow`
pair), `format(r)`, `is_true(r)`, `remove(r, key)`, `keys(r)`/`values(r)` (sorted, as `d.keys()`/`d.values()`), and the free conversions `array(r)`, `dict(r)`, `record(r)`,
`time(r)`/`date(r)` (components). Field access and assignment (`r.name`, `r.name = v`) are
the operator surface.

A read of a key a map does not hold raises `key_not_found` — `d["zz"]`, `r["zz"]`, `r.zz` — as a read past the end
of a sequence raises `index_out_of_bounds`; `"zz" in d` tests presence, and an assignment creates the key. The soft
slot `d[?"zz"]` / `r.?zz` (`a[?9]` on a sequence) answers `undefined` on a miss, and `d["zz"] ?= v` creates the key
only when it is missing (see [language.md § Soft reads](language.md#soft-reads-xk-and-xname)).

### Reading many parts

Every value with a single read `x[k]` also takes a **key list** `x[k1, k2, …]`, which answers an `array` of the
single reads, one per key, in key order — whatever the receiver's type: an array's elements, the runes of a string or
`runes`, the bytes of `bytes`, the ints of a range, a dict's or a record's values (a module takes no key: its
exports are read by name, `m.(pi, e)`). One key and a trailing comma is a key list of one: `x[k,]` is
`[x[k]]`, while `x[k]` is the bare part. The name form `x.(a, b)` is the selector read the same way, an array also
for one name. Every per-key rule — the key's reading, the bounds, the miss — is the single read's; a `?` marks
one key soft, or every key of a list.

An `array` or a `range` in the index slot is a **list of keys**: it contributes its elements to the key list
(`a[[0, 2]]` is `a[0, 2]`, `a[1..3]` is `a[1, 2]`), so it is never a key itself — a dict cannot hold an array or a
range as a key, and writing through one writes the keys it lists. Text in the slot is always one key. A key reads
per type only: a position of a sequence is an `int`, a `byte` or a `bool` (never text or a float: `a["1"]` raises);
a key of a dict or record is text, a `rune` or a `byte` (never a number or a `bool`: `d[1]` raises), and so is
a key built from computed values — an entry of `dict([[k, v], …])` / `record(…)`, a result of `group_by` /
`count_by` (`[1, 2].count_by(x => x)` raises: write `count_by(x => string(x))`). The same-type part of a
sequence is a slice, `x[lo:hi]`. See [language.md § Key lists](language.md#key-lists-xk1-k2).

The same key list is written by the **multi-write** `x[k1, k2, …] = v` (and `x.(a, b) = v`): `v` must have
positions, exactly one per key, and the i-th key receives `v[i]`, each written as `x[k] = v` writes one part (a
dict key or a record field created when missing). Every key and value is checked before the first write, so a
failing multi-write leaves the receiver as it was; one value is never written to every part, and a keyed value is
not copied by name. See [language.md § Multi-write](language.md#multi-write-xk1-k2--v).

The **subset access** `x@(k1, k2, …)` takes the same key list and answers the receiver **narrowed** to those parts,
in its own type — `"hello"@(4, 0)` is `"oh"`, `d@("a", "b")` a dict, `r@("a")` a record — a soft miss left out. A
positional result holds its parts in key order, a repeated key repeated; a dict or a record result is ordered by key,
a repeated key held once. A type that holds no subset of its own answers the nearest one: a `range` an `array` of its
ints, a module a `record` of the named exports; a record's fields and a module's exports are named by string keys
(`r@("a", "b")`, a module's by literal names only). `x@(…)` is the one spelling: `@` takes nothing but its parenthesised list. The result is always new — mutable, except a `string`, which is
immutable like every string. The member twins are
`get` (`x[k]`, with a default at a miss) and `pick` (`x@(ks)`, with a default filling a miss), on every type with
positions or keys except `record` and `module`. See
[language.md § Subset access](language.md#subset-access-xk1-k2).

### Callables

Functions, closures, builtins and bound members carry the universal set — `copy`, `freeze`, `format`, `is_true`,
`array` — and `is_same`, nothing else. `is_true` raises (a function has no truth value, see below);
`copy`/`freeze` are provable no-ops kept so generic code never type-errors; `format()`
renders the detail form, which states the callable's name, its **arity** — the count of its required parameters —
and a `+` when it is **variadic** (accepts more: "N or more"). A script function's optional parameters (`?x`,
`x = 1`) and its rest parameter `...r` are not counted; its name is its static path, or `anonymous@file:line:col` ([language.md § Functions and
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
parameter list (`(join) expected ([sep]), got (string, string)`), and so does a script function, by its name and
as its header is written (`(f) expected (a, b), got (int)`, `(g) expected (a, ...rest), got ()`). The `got` part
lists the types of the arguments passed, never their values. Where the callee is certain — a builtin, a builtin
module's function, a member of an operand whose one type is known — the wrong count is a compile error of the same
kind, whose `got` part is the count: `(math.hypot) expected (float p, float q), got 1 argument`
([language.md § Errors](language.md#errors-and-diagnostics)).

A function is not data, so it has **no equality and no truth value**. As an operand of `==` / `!=` it raises
`invalid_binary_operator` — except beside `undefined`, the presence test — and a function literal written as such
an operand is a compile error, as is a placeholder expression (`_.phase == "Running"`: the placeholder wraps only
`_.phase`; write `x => x.phase == "Running"`). In a boolean context (`if`, `if … then … else`, `!`, an operand of `&&` / `||`
that is read, `is_true`, a test callback's result) it raises `invalid_value`. Inside a container's equality a
function slot matches a function slot, uncompared, and nothing else; `unique` and `dedup` raise on any function element (and
`unique_by` / `dedup_by` on any function key). Identity is `f.is_same(g)`; presence is `cb != undefined`; a default
is `cb ?= default_fn`. A forgotten call is what this catches: the hint names the call. The rule is the type
`function`'s: a host type whose values are callable keeps its own equality and truth
([extending_types.md](extending_types.md#a-callable-host-type-keeps-its-own-equality-and-truth)).

```go
s := "abc"
s.is_empty == true                       // raises invalid_binary_operator; hint: is_empty is a function: call it, x.is_empty()
f := func(x) { return x }
f == f                                   // raises invalid_binary_operator
f.is_same(f)                             // true
f != undefined                           // true
[1, f] == [1, len]                       // true — a function slot matches a function slot
[f, 1, 1].unique()                       // raises invalid_value — a function element cannot be compared
!f                                       // raises invalid_value
```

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
  callbacks](#lambda-callbacks)). `"abc".contains` (`/1+`) and `[].push` (`/0+`) both accept one
  argument, so both get the element; `"ab".upper` (`/0`) accepts none and is refused. To call a member in another
  form — another argument, another order — wrap it in a lambda: `[2, 3].map(n => "7".pad_start(n, '0'))` →
  `["07", "007"]`.
- **Only dot access binds.** `x["len"]` is an index, `x.len = 1` raises (`not_assignable`; a dict keeps its own
  `has no property` text), and a record field is a field — `r.f` reads the field, a record has no members to bind.
  An unknown name still raises `has no property` (`invalid_selector`).
- Two bound members are the same function when they bind the same member to equal receivers:
  `a.len.is_same(a.len)` is `true` (`a.len == a.len` raises, as for every function). `string(f)` raises like every
  callable; `format(f)` renders.

Two tests, two questions: `x is function` is the **type** test (`function` is a type name, and the type test
takes every type name — [language.md § The type test](language.md#the-type-test-x-is-t)); `is_callable(x)` is the
**capability** predicate — the unifier that also answers `true` for host-defined callable types that keep their own
type name.

These equivalences, like every contract in this document, are stated for Kavun's own types. A host-defined type
holds them only as far as its implementation does — and a host type can never register the name `function`, so
`x is function` stays `false` for its values while `is_callable(x)` answers its capability.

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
render uses too, so a render reads back as its value. JSON carries such text too: `json.encode` writes the
escape as the JSON escape `\udcff` and `json.decode` reads it back as the octet.
See [string: Undecodable octets](reference/types/string.md#undecodable-octets).

```go
b := bytes([0x61, 0xFF, 0x62])
b.string().bytes() == b     // true — read it, hold it as text, write it back unchanged
b.is_utf8()           // false — asked of the bytes, or of the string or runes they decode to
b.string()[1].byte()        // byte(255) — and now it can be repaired
```

Choose `string` by default: it is correct-by-default (symbol-based everywhere, cached count) at the price of
O(n) worst-case positional work. Choose `runes` for index-heavy or mutating text work. Choose `bytes` for
binary data; it may operate on literal values, subsequences, and caller-supplied element sets, never on symbol
classes or case mappings — so `split`/`trim`/`replace`/`index` exist on `bytes`, while `upper`/`lower`/the
casing family require decoding first (`b.string().upper()`).

## One name, one argument role

A member name has **one argument role**: what an argument is never depends on its type. Where a function can
stand in for a criterion the plain name already has, the function form is its own name, with a suffix that says
which criterion it replaces:

| form | the argument | members |
| --- | --- | --- |
| the value form | values to look for | `contains`, `contains_only`, `count`, `index`, `index_last`, `keep`, `remove`, `separate`, `replace`, `trim`, `split`, `split_once` |
| `_if` | a **test**, in place of "equals this value" | `contains_if`, `contains_only_if`, `count_if`, `index_if`, `index_last_if`, `first_if`, `last_if`, `keep_if`, `remove_if`, `separate_if`, `replace_if`, `trim_if`, `split_if`, `split_once_if` |
| `_by` | a function whose result is compared or grouped on, in place of the element itself | `sort_by`, `rsort_by`, `min_by`, `max_by`, `unique_by`, `dedup_by`, `group_by`, `count_by` (`array`) |
| `_with` | a comparator, in place of the ordering | `sort_with` (`array`) |
| plain | a function that is the operation's own subject — nothing to replace | `map`, `flat_map`, `for_each`, `reduce`, the quantifiers `any`/`all`/`none`, `take_while`/`drop_while`, `fin.root`, `fin.brackets` |

A function is never a value to match: a value form given one raises `invalid_argument_type` at the argument, and
the hint names the `_if` form. The reverse is refused as well — a test form given a value raises as `map(3)`
does. Nor is a function the trailing default of `first`, `last`, `min`, `max`, `sum` or `avg`: it raises at the
argument, the hint naming the function form for a function of one argument (`first_if`, `last_if`, `min_by`,
`max_by`, `map(fn).sum()`) — a function that needs two arguments gets no hint, since those forms would call it with
`(index, element)`. Every other trailing default is a value of what the member answers, or `undefined`
([P-29](design_principles.md#p-29-a-trailing-default-is-the-results-type-or-undefined)) — so a function is a
default only where the answer is any value (an array's element). A host value whose type is callable is not a
function here: it is taken as any other value.

```go
"banana".remove('a')                  // "bnn"   — a symbol
"banana".remove("an")                 // "ba"    — a piece of text
[1, 2, 3].contains_if(x => x > 2)     // true    — a test
[1, 2, 3].contains(x => x > 2)        // raises invalid_argument_type; hint: a function is a test: use contains_if or any
[3, 1].max(x => -x)                   // raises invalid_argument_type; hint: a function goes to max_by
[1, 2, 3, 1].take_while(x => x < 3)   // [1, 2]  — the function is the subject
["bb", "a"].min_by(s => s.len())      // "a"     — the element, compared by its length
```

**One argument is one thing to look for; several things are several arguments.** Several arguments are a
**set**: "equals the argument" becomes "is in the set". A member never unpacks a collection — a set held in an
array is spread by the caller:

```go
"a,b;c".split(',', ';')               // ["a", "b", "c"]
"abc".contains('a', 'z')              // true
[1, 2, 3, 2, 3].remove(2, 3)          // [1]
xs := [2, 3]
[1, 2, 3, 2, 3].remove(xs...)         // [1] — spread at the call
"abc".contains(["a"])                 // raises; hint: to pass several, spread it: s.contains(xs...)
```

One free function is the documented exception: `min(x)` / `max(x)` read their single argument as a sequence and
answer its member `x.min()` / `x.max()` (several arguments are compared), so `rows.map(min)` answers each row's
smallest element. The call as written decides: a call that spreads always compares values, so `min(xs...)` with one
element answers that element.

```go
min(3, 1, 2)                          // 1     — several arguments, compared
min([3, 1, 2])                        // 1     — one argument: a sequence
[[3, 1], [2]].map(min)                // [1, 2]
min([])                               // raises not_found; hint: use the member form for a default: xs.min(default)
min([[3, 1]]...)                      // [3, 1] — a spread: one value
```

**The verb fixes whether an argument is an element or a sequence**; the argument's type never chooses:

| receiver | an element verb takes | a sequence verb takes |
| --- | --- | --- |
| `array` | any value, an `array` included — always one element | an `array` (anything else raises) |
| `string` / `runes` / `bytes` | a symbol or a piece of text; `push`, `push_first`, `insert`, the pad fill, the `trim` set and `contains_only` take one symbol per argument | text or a symbol |
| `range` | an int | — |
| `dict` | a key | — |

The sequence verbs are `concat`, `concat_first`, `+`, `has_prefix`, `has_suffix`, `remove_prefix` and
`remove_suffix`; every other member is an element verb — `push`, `push_first`, `insert`, `splice`'s items,
`replace`'s `old` and `new`, the pad fill, the `trim` set and the whole match family. On a text, a range or a dict
an `array` argument raises, with the hint to spread it.

```go
rows := [[1, 2], [3]]
rows.contains([1, 2])                 // true  — an array is one element
[1, 2, 3].contains([2, 3])            // false — no element equals [2, 3]
[1].push([2, 3])                      // [1, [2, 3]]
[1].concat([2, 3])                    // [1, 2, 3]
[1, 2, 3].has_prefix([1, 2])          // true
[1, 2, 3].has_prefix(1)               // raises; hint: to match one element, wrap it: [x]
"ab".push('c', 'd')                   // "abcd"
"2024".contains_only("0123456789")    // raises: one symbol per argument
"2024".contains_only("0123456789".array()...)   // true
```

On text, pieces match **leftmost-longest, non-overlapping** — in a set where one piece prefixes another, the
longest wins, so the set is order-independent. A symbol is a piece of one (on `bytes`, the run of its octets), so a
set mixes symbols and pieces freely:

```go
"abcd".remove("ab", "abc")            // "d"
"banana".remove("na", 'b')            // "a" — a symbol is a piece of one
"banana".count('a', "an")             // 3 — leftmost-longest: "an", "an", 'a'
bytes("banana").remove("na", 'b')     // bytes([97]) — on bytes as on text
```

On the **add** side several arguments are operands in order — mixing is the point there:
`s.concat("ab", 'c')` ≡ `s + "ab" + 'c'` on a text `s`.

Argument **acceptance** is by safe, unambiguous conversion into the argument's role, and it can be
value-dependent — then the error names the range, not the type:

```go
bytes("ab").push(98)     // bytes([97, 98, 98]) — int reads as the element type
"abc" + b'a'             // "abca" — a byte is an octet of text: its symbol in ASCII range
"abc" + b'\xff'          // "abc\xff" — above it the octet itself, exactly as + bytes([255])
"ab".repeat(true)        // "ab" — a bool is the count 0 / 1
"ab".repeat(2.0)         // raises invalid_argument_type — a float is no count, whole or not: int(f)
"ab".repeat("2")         // raises invalid_argument_type — text is no count: int(s)
```

A numeric, `date` or `time` parameter converts per type only, as the operators do — the table is in
[stdlib.md § The parameter decides the role](stdlib.md#the-parameter-decides-the-role).

On `range`, a range argument is a piece, and that reading is **deferred, not approximated**:
`(0..10).contains(2..4)` raises `not_implemented`, saying the vectorized integer sequence type does not exist
yet — it never silently materializes an `array`.

## Contextual defaults

An argument has a default only where a reader can say what the call does without the docs, and no other language
gives the call another meaning. The default is a value — a set, a fill — never a test. Four arguments have one:

| member | text (`string` / `runes` / `bytes`) | `array` |
| --- | --- | --- |
| `trim()`, `trim_start()`, `trim_end()` (+ `_in_place`) | whitespace ∪ NUL (`bytes`: ASCII whitespace ∪ NUL) | `undefined` |
| `split()` | runs of whitespace ∪ NUL | — |
| the fill of `pad_start(n)` / `pad_end(n)` (+ `_in_place`) | the space | `undefined` |

Every other member of the match family requires its argument — `count()`, `keep()`, `index()`, `contains()`
are refused with `wrong_num_arguments`; a test is spelled with the `_if` form (`xs.count_if(is_true)`,
`s.remove_if(c => c.is_space())`). Optional arguments outside the match family — `join([sep])`,
`first([default])`, … — are not defaults of this kind.

```go
"  a  b ".split()                        // ["a", "b"]
" x\x00".trim()                     // "x" — the Unicode White_Space class, and NUL
[undefined, 0, 1, 2, 0, undefined].trim()  // [0, 1, 2, 0] — zeros are data
[0, 5, 0].trim(0)                        // [5]
"7".pad_start(3, '0')                    // "007"
"7".pad_end(3)                           // "7  "
[1].pad_end(3)                           // [1, undefined, undefined]
[1, 2].count()                           // compile error: wrong_num_arguments (raised by the run on an untyped xs)
```

## Implicit conversion: the widening table

One table says which values a type accepts besides its own, converted. It governs every place where a type is
known: the operands of every operator and syntax form (an index, a count, an offset — the type deduced), every
native parameter (declared in its header), and every typed variable, parameter and result of a script
([language.md § Typed variables](language.md#typed-variables)). A slot with no declared type accepts any value and
converts nothing. A declared type is a type expression — type names joined by `|` — and a type alias
(`type number = int | float | decimal`) is a name for one, no type of its own: a slot declared `number` accepts, and
converts, exactly what `int | float | decimal` does, and `type_name` answers the value's own type
([language.md § Type aliases](language.md#type-aliases)).

| declared | also accepts (converted) |
| --- | --- |
| `int` | `byte`, `bool` (0 / 1) |
| `float` | `int` (a declared slot raises past 2^53; an operator rounds it), `byte`, `bool` |
| `decimal` | `int`, `byte`, `bool` |
| `string`, `runes`, `bytes` | each other, `rune`, `byte` |
| `byte` | `int` in 0…255 (else raises), `bool`, a `rune` as text: an ASCII rune or an octet escape U+DC80…U+DCFF (else raises) |
| `rune` | `int` in the rune range (else raises), `byte` as text: ASCII as is, 128…255 as its octet escape |
| `bool` | nothing |
| `any` | every value, `undefined` included; nothing is converted |
| every other type | nothing |

A converted value is a new value: a `runes` parameter given `bytes` works on its own copy. Never between text and a
number, never `float` → `int`, never `bool` → `rune` (the reasons are
[P-26](design_principles.md#p-26-implicit-conversion-is-decided-per-type)). An operator applies the table to its
operands: arithmetic between two numbers answers in the type that accepts the other (`1 + 1.5` is a float,
`true + 1` an int, `1 + 1d` a decimal), and raises where neither does (`1.5 + 1d`); an int past 2^53 met with a
float is rounded there (`0.5 + 9007199254740993` is `9007199254740992.0`: `int` → `float` is the one named lossy
conversion), where a declared `float` slot refuses it; text operators keep the
receiver's type (§ [string, runes, bytes](#string-runes-bytes--the-text-role-model)).

**The type test reads no row of it.** `x is T` asks for the value's own type, exactly: `true is int`, `byte(1) is
int`, `1 is float` and `'a' is string` are false, although a slot of those types takes such a value converted
([language.md § The type test](language.md#the-type-test-x-is-t)).

**Widening and conversion agree.** Where a type widens to `T`, the explicit conversion `T(x)` / `x.T()` accepts it
too and answers the value the `T` slot stores; where it does not, nothing converts implicitly. An explicit conversion
without a widening exists only where its context gives it a meaning — parsing text (`"12".int()`), a rune's code point
(`'A'.int()`), a float's truncation, `float(n)` of an int past 2^53 (it rounds: the way to ask for the rounding a
`float` slot refuses) — and its type's page says so. A list conversion converts each element as the scalar
conversion does (`bytes([65, true])` is `bytes([65, 1])`; `runes([true])` raises, as `rune(true)` does).

**The kind follows who refuses.** A conversion raises `conversion` whenever its input has no counterpart in `T`,
a value out of range included; a slot raises `invalid_type` (an argument `invalid_argument_type`) for a type it does
not accept and `invalid_value` for a value of an accepted type out of range. Calendar validity — month 13, day 32, a
clock a daylight-saving gap skips, a `zone_offset` or a clock part out of range — is the calendar's own check: a
components record and the calendar builders raise `invalid_value` (`date({month: 13})`), while text that names no
valid date or time fails to parse and raises `conversion` (`date("2024-13-01")`). A year outside 1…9999 and a zone
that does not exist have no counterpart in `date` / `time`, so a conversion refuses them with `conversion`
(`time(253402300800)`, `date({year: 10000})`, `time({zone: "Mars/Base"})`, text naming an instant outside the range
in UTC); time arithmetic or a zone change whose result leaves the range raises `invalid_value`, and so does an
elapsed time or a nanosecond reading an `int` cannot hold, as all arithmetic raises rather than wraps.

```go
byte(300)                 // raises conversion — the conversion refuses
bytes([1, 300])           // raises conversion: cannot convert array to bytes: element 1: byte value out of range [0, 255]: 300
byte b = 300              // compile error: (b) byte value out of range [0, 255]: 300 — the slot refuses
xs := bytes([0]); xs[0] = 300 // raises invalid_value — an element store is a slot
date({month: 13})         // raises invalid_value — calendar validity
range({start: 0, stop: 3, step: 0})   // raises conversion — the record has no range
```

## The universal surface

Five members exist on (nearly) everything; `record` reaches them through the free forms.

| member | domain | contract |
| --- | --- | --- |
| `is_true()` | every type except `record` (`r.is_true()` calls a field; use `is_true(r)`) | truthiness (see the table below); raises on an error state (NaN) and on a function |
| `copy()` / `freeze()` | every type except `undefined` | never type-errors in generic code; no-ops on scalars and callables, real deep operations on containers and `error` |
| `format([spec])` | every type | the render — total, callables included; f-strings use the same path. `spec` is a text parameter (`string`, `runes`, `bytes`, `rune` or `byte`); any other type raises |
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
(`int("12x", -1)` is a compile error, `wrong_num_arguments`). Every conversion member has the same `([default])` interface on
every type, so code holding a value of unknown type can call it without a type check; a total conversion takes the
default and never uses it. Text → `time` / `date` reads the canonical grammar both ways — `s.time([default])` ≡
`time(s)` — and reading under a **layout** is its own member, `s.parse_time(layout[, default])` /
`s.parse_date(layout[, default])`, beside the free form's `time(s, layout)` (see
[reference/types/time.md](reference/types/time.md#text-layouts)). A free constructor's second argument is always a
construction parameter like that (or the sequences' count), never a default.
**Widening and conversion agree** (§ [Implicit conversion](#implicit-conversion-the-widening-table)): where a type
widens to `T`, the conversion `T(x)` / `x.T()` accepts it too and answers the value the slot stores (`byte(true)` is
`byte(1)`; `rune(true)` raises, and so does `runes([true])`), and a conversion's refusal is of kind `conversion`, an
out-of-range value included.
One failure mode everywhere — a valid `T` or a catchable raise, never a silent zero, `undefined`, or `false`;
the explicit default converts the miss into a value. The same holds for every **selection** — a member that answers
one part of the receiver or one value derived from it (`first`, `min`, `index`, `first_if`, `sum`): a miss raises
`not_found` unless the trailing `[default]` is given, which is answered instead — a value of the answer's type or
`undefined` ([P-29](design_principles.md#p-29-a-trailing-default-is-the-results-type-or-undefined); `[1, 2].index(9, -1)` is `-1`; `[1, 2].index(9, "none")` and `bytes("ab").index('z', "none")` raise
`invalid_argument_type`); so does a builtin module's function (`os.get_env("UNSET", "")` is `""`,
`os.get_env("UNSET", 0)` raises). Transformations
(`remove`, `replace` of an absent thing), predicates (`contains`), counts and plural answers (`keep_if`, `split`) are
total and never miss; a structured answer marks an absent part `undefined` (`"ab".split_once("=")` is
`["ab", undefined, undefined]`). A conversion:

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
instant (the unix epoch, `1970-01-01T00:00:00Z`), `uuid()` the Nil uuid (all zero octets), `regex()` the empty
pattern. **A conversion to your own type still constructs**, in either spelling: `array`, `dict`, `record`,
`bytes` and `runes` answer a new, independent, **mutable** value — a shallow copy, exactly `x.copy_shallow()`
— so neither `array(a)` nor `a.array()` ever writes through to `a`, and `bytes(b"ab")` turns a constant
literal into a writable buffer. Elements are the values handed in (a frozen element stays frozen); `x.copy()`
is the deep spelling. A conversion **never** hands back shared storage: that is the [`_view`
constructors'](container_semantics.md#views) job and only theirs, and `is_view()` marks their results.
`string` and the scalars are immutable and have no identity, so the same question cannot be asked of them —
`"ab".string()` is the receiver.

A same-type conversion cannot fail, so its trailing default is unreachable; it is declared all the same, as every
conversion's is — `x.T([T ?default]) T ?value`, a `T` or `undefined`
([P-29](design_principles.md#p-29-a-trailing-default-is-the-results-type-or-undefined)) —, and a default of another
type raises even where it would never be used (`[1].array(999)`, `"ab".string(999)` and `b'A'.byte("x")` raise
`invalid_argument_type`), on every type, module-owned ones included:

```go
a := [1, 2]
b := a.array()       // a NEW array — a.copy_shallow(), not a
b.push_in_place(9)
a                    // [1, 2] — untouched
(5).int(0)           // 5 — the default is accepted and ignored, on every type alike
```

`.string()` converts *content* (`byte(65).string()` → `"A"`); where the content has no text form —
`dict`, `record`, callables — `.string()` is absent and the free `string(x)` raises too: `format()` is the
answer there. On `undefined` the conversion members exist but demand a default (`undefined.string("-")` →
`"-"`; without one it raises) — see [reference/types/undefined.md](reference/types/undefined.md).

## Members and operators correspond

An operator is its member **narrowed to one value operand**, after the universal operator rules (an `undefined`
operand whose value is needed raises, an `error` operand raises): the same readings and the same results wherever the operator accepts, though it may
accept less. An operator exists on a type only where a reader can say what it does:

| member | operator |
| --- | --- |
| `x.concat(y)` | `x + y` — `array`/`string`/`runes`/`bytes`: concatenation; `array + array` only, text + text or a symbol |
| `x.contains(y)` | `y in x` — `y` is one element (a key on a `dict`), whatever its type; on text an `int` is no element (`97 in "abc"` raises), on a `dict` a key is text, a `rune` or a `byte` |
| `x.repeat(n)` | `x * n` — `array`/`string`/`runes`/`bytes` only; the count is an `int`, a `byte` or a `bool` — text, a `float`, a `decimal` raise (`"ab" * "2"`) — and there is no reflected `n * x` |
| `x.merge(y)` | `x + y` — `dict` only: its add side is a **merge** (last one wins), so it has `merge` where a sequence has `concat` |
| `x.slice(i, j)` | `x[i:j]` — the strict slice: a bound out of range, or bounds against the direction, raise `index_out_of_bounds` in both; the soft bounds `x[?i:?j]` (clamped) have no member spelling |
| `x.get(k)`, `x.get(ks)` | `x[k]`, `x[ks]` — the read, one part or an array of the parts of a list of keys; a miss raises the same error in both, and only the member takes a default (answered at a miss). The soft key `x[?k]` has no member spelling (the default is its spelling) |
| `x.pick(ks)` | `x@(ks)` — the subset access, the receiver's type (a `range`: an `array`); a miss raises the same error in both; the member's default fills a miss where the soft key `x@(?k)` leaves it out |

The writes — `x[k] = v`, `x[k] ?= v`, and the multi-write `x[ks] = v` / `x.(a, b) = v` — are statements, with no
member spelling.

The cells where an operator exists **without** the member are on `record` and `module`, all deliberate: a record
can have no members at all (`r.name` is always the field `"name"`), so `record + record` is a merge with no `merge`
member, `k in r` works with no `contains` (it borrows `dict`'s key rules), and `r[k]` / `r@(ks)` have no
`get` / `pick`; a module has no members of its own and takes no key, and its subset `m@("a", "b")` has no member
twin either. Everywhere else the pair either
both exist and agree, or both are absent: `range` has
`contains` and `in` and no `+`/`*`; `record` has no `remove` (field removal is the free `remove(r, k)`).

`-` (and `-=`) is not defined on `array`, `string`, `runes`, `bytes` or `dict`: what `"banana" - "an"` or
`[1, 2, 1] - [1]` removes — one element, every element of the operand, a run — has no one reading, so removal is
spelled with the member that states it, and the operator raises `invalid_binary_operator`, its hint naming
`remove`. `-` stays on numbers, `date` and `time`.

The member accepts every operand the operator accepts, with the same results; the operator may accept less. An
operator converts its operand per type only — its type is known — so `x * n`, `a[i]` and `a[i:j]` take an `int`, a
`byte` or a `bool` (the count or position 0 / 1) and refuse text, a `float` and a `decimal` whatever their value
(`"ab" * "2"`, `a["1"]`, `a[1.0]`), and `y in s` refuses an `int` on text. An operand the member refuses is
refused by both, with the operator's kind — **an operator never raises `invalid_argument_type`**: `"ab" * 'c'`
raises `invalid_binary_operator` where `"ab".repeat('c')` raises `invalid_argument_type` (the operator declines a
type that is no count at all, so an embedder type on the right can still answer it), and `a[i]` raises
`invalid_index_type`. A negative count raises the same `invalid_value` from both (`"ab" * -1`,
`"ab".repeat(-1)`).

```go
[9] + [1, 2, 3]          // [9, 1, 2, 3]
[9].concat([1, 2, 3])    // [9, 1, 2, 3]
[1, 2] + 3               // raises invalid_binary_operator: array + int; hint: + joins two arrays; to add one element, use push
[1, 2].concat(3)         // raises invalid_argument_type — the same refusal, with the member's kind
[1, 2].push(3)           // [1, 2, 3]
[1, 2] - [2]             // raises invalid_binary_operator: array - array; hint: - is not defined on a collection: use remove
[1, 2].remove(2)         // [1]
"ell" in "hello"         // true
[1, 2] in [[1, 2], [3]]  // true — the operand is one element
"a" in dict({a: 1})      // true — the key is the element
dict({a: 1}) + dict({b: 2})   // dict({"a": 1, "b": 2})
```

Operators take only **values** — a test belongs to the `_if` members. `y in x` with a callable `y` raises
outright (`(in) an operator operand is always a value`, with the hint `to test the elements, use contains_if(f) or
any(f)`), and `+` refuses a callable as it refuses every operand that is not a sequence.

The **receiver — the left operand — decides the result type**:

```go
type_name(u"ab" + bytes("cd"))          // "runes"
type_name(u"ab".concat(bytes("cd")))    // "runes"
```

`+` and `concat` accept the same operands: whatever `+` refuses, `concat` refuses — `bytes("ab") + 98` raises
(`98` as text is ambiguous — `"98"` or `'b'`), and so does `bytes("ab").concat(98)`; one element by code point
is the element verb, `bytes("ab").push(98)`. Both refuse `undefined` too: `[1] + undefined` raises
`invalid_binary_operator` with `undefined`'s hint, and `[1].concat(undefined)` raises `invalid_argument_type`.

`undefined` **answers questions about itself** — `==`, `!=` and truthiness — and **any operator that needs its
value raises**, with `undefined` on either side; an `error` operand raises through every operator. `undefined in
xs` answers on an array, where `undefined` is an element like any other; text, a dict and a range refuse it as any
argument of the wrong type. Unary `+` is the numeric identity, so it raises on `undefined` as unary `-` does:

```go
u := undefined
u == 1                   // false (undefined == 1, both known, is a compile error)
undefined in [1, undefined]   // true
undefined in "abc"       // raises invalid_argument_type
+undefined               // raises: + undefined
undefined + 1            // raises: undefined + int; hint: undefined has no value: test for it with == / !=, or supply a fallback with ??
undefined < 1            // raises: undefined < int
error("x") + 1           // raises: error + int
```

Everything built on an operator follows it: `sum`, `avg`, `min`, `max`, `sort` and the `_by` orderings raise on
an `undefined` element they apply an operator to. On a one-element receiver they apply none and answer the element,
whatever it is ([P-25](design_principles.md#p-25-a-member-raises-from-the-calls-it-makes)):
`[undefined].sum()` and `[undefined].min()` are `undefined`, while `[undefined, 1].min()` and `[undefined].avg()`
(which divides) raise. The ways out are a test (`x != undefined && x < 3`) or a default (`(x ?? 0) + 1`,
`d.get("k", 0) + 1`, `x ?= 0`, `x.int(0)`, `xs.remove(undefined).sum()`).

## Enums

`type status = enum { pending, shipped }` declares a type of its own whose values are its elements, each with three
faces: its literal (`status.pending`, its identity), its name (`as "…"`, else the identifier: its one text) and its
value (`= constant`, else `undefined`; `enum T { … }` declares the value type)
([language.md § Enums](language.md#enums), [reference/types/enum.md](reference/types/enum.md)). All enums are one
builtin kind, `enum`, but every declaration is its own type: `type_name(status.pending)` is `"status"`, and a slot
declared `status` holds that enum's elements only — the check is the enum itself, not its name. An element converts
nowhere and nothing converts into one implicitly: enums are in no row of the
[widening table](#implicit-conversion-the-widening-table). Enum → text is total and one-to-one, yet it is no
widening on purpose: the table feeds `==` as well as the operators, so `s == "pending"` would become true and undo
the identity equality below, and narrowing it to `+` alone would take a per-operator exception the table does not
have. The explicit conversions are `string(e)` (its name) and `status(text)` (the element of that exact name). `==` is identity (never equal to its name or another enum's
element), order is declaration order within one enum, every other operator raises (`status.pending == color.pending` and
`s == "pending"` for a `status s` are compile errors: the types can never be equal); the name and the value take no
part. Its text is its name only by rendering: `string(e)`, f-strings, `format`, `join`, `json.encode`, `io.print`.
Every position that uses text refuses an element, hinted to add `.string()` to the element: a dict or record key in every form — `d[e]`,
`d[e] = x`, `e in d`, every key parameter (`contains`, `remove`, `get`, …), a `group_by` / `count_by` key,
`dict(pairs)` — `+` / `concat` with text, and every text slot or parameter. The members are the universal ones —
`string`, `format`, `array`, `copy`, `freeze`, `is_true` — and `value`. The type name `enum` (every
enum's elements) appears only in the builtin declarations; a script names the enum it declares. Whether a value is
an element of an enum is the type test, by identity: `x is status`.

A **builtin enum** — Kavun's [`rounding`](reference/types/rounding.md), one a host registers — is the same kind,
declared once per process and named globally ([language.md § Builtin enums](language.md#builtin-enums)). A native
parameter declared with it takes its elements only: `x.round(2, rounding.half_even)`; the name as a string is
refused (`invalid_argument_type`), `rounding(s)` converts text read at run time, and `parse_rounding(s[, default])`
reads it leniently (case and the separators space `_` `-` `/` `.` ignored; every builtin enum has such a parse
function). A builtin enum's element is named by its identifier; its value, where it has one, is a frozen record of
named fields (`calendar.month.march.value().short` is `"Mar"`). A **module enum** —
`calendar.month`, `calendar.weekday`, `calendar.frequency`, `calendar.month_step`, `fin.timing`, `fin.banding`,
`fin.day_count`, or a host module's — is a builtin enum named by its module: the name is written as it is in a type
position, and its elements are read through the module ([language.md § Module enums](language.md#module-enums)). A
date's or time's `month()` and `weekday()` answer one, the end-of-month rule of `add_months` / `add_years` /
`months_since` is one, and so are `fin`'s annuity timing, tiered banding rule and day-count convention.

## Equality across types

`==` / `!=` compare exact values. Across the numbers — `bool` (as 0 / 1), `byte`, `int`, `float`, `decimal` — the
values themselves are compared, with no conversion (`1 == 1.0`, `true == 1`, `1.5 == 1.5d` are `true`;
`0.1 == 0.1d` is `false`). Text equals text across `string` / `runes` / `bytes` by content. Text is **never** equal
to a number or a `bool`: not every text reads as a number, and a number's text depends on its format, so neither
side converts (`1 == "1"`, `true == "true"`, `bytes("5") == 5` are `false` at run time); the comparison is written
(`string(n) == s`, `n == int(s)`). A `rune` and a `byte` each have one conversion to a number and one to text, so
they equal both (`'a' == 97`, `'a' == "a"`, `byte(97) == "a"`) — equality through them is not transitive
(a string holding `"a"` never equals `97`), and `unique` over such a mix depends on order. Everything built on equality follows the same rule:
`in` / `contains` / `index` / `count` / `remove` on an array, `unique`, `dedup`, and the equality of arrays,
dicts and records, element by element:

```go
n := 1
n == "1"                    // false
[1] == ["1"]                // false
{a: 1} == {a: "1"}          // false
{a: 1} == {a: true}         // true — a bool equals its number
"1" in [1]                  // false
[1, "1"].unique()           // [1, "1"]
["a", 'a', 97].unique()     // ["a", 97]
[97, 'a', "a"].unique()     // [97, "a"] — order-dependent: the rune equals both
```

The relation by type — which types have values that can be equal — is the compiler's too: `==` / `!=` between two
operands whose types it knows (a literal, a typed variable, parameter or result, an enum element, a builtin
conversion's result, a native member's declared result on an operand of known type, …) and that can never be equal is a **compile error**, not a constant `false`
([P-33](design_principles.md#p-33-a-comparison-the-declared-types-already-decide-is-a-compile-error),
[language.md § Comparisons between declared types](language.md#comparisons-between-declared-types)). An operand of
unknown or `any` type is compared at run time.

| type | can equal a value of |
| --- | --- |
| `bool`, `int`, `float`, `decimal` | `bool`, `byte`, `rune`, `int`, `float`, `decimal` |
| `byte`, `rune` | the numbers above, and `string`, `runes`, `bytes` |
| `string`, `runes`, `bytes` | `string`, `runes`, `bytes`, `byte`, `rune` |
| `dict`, `record` | `dict`, `record` |
| an enum | the same enum (each declaration its own type) |
| `undefined`, `array`, `range`, `date`, `time`, `uuid`, `regex`, `error` | its own type only |
| `function`, a module-owned or host type | not checked: decided at run time (a module is never compared) |

A typed slot without `?` never holds `undefined`, so `int n = 1; n == undefined` is a compile error; `int ?n` may
hold it.

```go
int n = 1
n == "1"                    // Compile Error: '==' compares int with string: a value of one is never equal to a value of the other
n == 1.0                    // true
```

`<` `<=` `>` `>=` between two known types that have no order are a compile error in the same way; where a type is not
known they raise `invalid_binary_operator`:

| type | is ordered with |
| --- | --- |
| `bool`, `byte`, `rune`, `int`, `float`, `decimal` | each other |
| `string`, `runes`, `bytes` | each other (not a `rune` or a `byte`) |
| `date`, `time`, `uuid` | its own type only |
| an enum | the same enum, by declaration |
| `undefined`, `array`, `range`, `dict`, `record`, `regex`, `error` | nothing |
| `function`, a module-owned or host type | not checked: decided at run time |

## Lambda callbacks

A member that takes a function calls it in the **fewest form it accepts**, and the forms are the ones `for`
takes: `for x in xs` binds the element (on a `dict`, the key), `for i, x in xs` the index and the element (the key
and the value). Every callable — a script function, a builtin, a bound member — answers its arity and whether it
is variadic, and "accepts `k` arguments" means `k` equals the arity, or the callable is variadic and `k` is larger:

| callback | gets | when it accepts |
| --- | --- | --- |
| element (`map`, `for_each`, the `_if` tests, the quantifiers, `take_while`, the `_by` functions, …) | the element (`dict`: the key) | one argument |
| | `(index, element)` (`dict`: `(key, value)`) | two arguments, not one |
| `reduce` | `(acc, element)` (`dict`: `(acc, key)`) | two arguments |
| | `(acc, index, element)` (`dict`: `(acc, key, value)`) | three arguments, not two |
| `sort_with`'s comparator | `(a, b)`, two elements | two arguments |
| `fin.root` / `fin.brackets` | `x` | one argument |

No member defines a form of its own, and the result never depends on the form (`first_if((i, x) => …)` answers the
element). Anything else raises `invalid_value` — the function is of the parameter's type, its shape is the value's fault
(`expects type f/1 or f/2, got <compiled-function:anonymous@q.kvn:3:12/0>`). The kind of callable never
matters — only its pair:

| callable | arity, variadic | element callback gets |
| --- | --- | --- |
| `func(x)` | 1, no | the element |
| `func(i, x)` | 2, no | `(index, element)` |
| `func(x, ...rest)`, `func(x, i = 0)`, `min`, `"ab".has_prefix`, `"ab".contains` | 1, yes | the element |
| `func(...args)`, `int`, `[].push` | 0, yes | the element |
| `func()`, `"ab".upper` | 0, no | refused |

```go
["a", "b"].map(func(i, x) { return string(i) + x })      // ["0a", "1b"]
[[3, 1], [2]].map(min)                                   // [1, 2] — min(xs) is xs.min()
["1", "2"].map(int)                                      // [1, 2]
["a", "z"].keep_if("abc".contains)                       // ["a"]
[1, 2, 3].reduce(0, func(acc, x) { return acc + x })     // 6
[1, 5, 2].reduce(0, max)                                 // 5
[3, 1, 2].sort_with((a, b) => a > b)                     // [3, 2, 1]
dict({a: 1, b: 2}).keep_if(func(k, v) { return v > 1 })  // dict({"b": 2})
dict({a: 1, b: 2}).any(k => k == "b")                    // true — one argument: the key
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

**A callback leaves the member's receiver alone** ([P-31](design_principles.md#p-31-a-callback-leaves-its-members-receiver-alone)):
it must not write, add, remove or reorder the receiver's elements, by any path. A callback that does breaks the
contract — the member's answer is unspecified, and after an `_in_place` twin so is the receiver's state; nothing
checks it. Side effects anywhere else (a counter, a log, another container, the contents of an element) are the
callback's own business.

`for_each(fn)` makes a **full pass**, ignores the callback's return value, and returns the receiver — a return
value is never a control signal. Early exit belongs to `for`/`break` or to a search member (`index_if(fn)`,
`first_if(fn)`, `any(fn)`, `all(fn)`, `take_while(fn)`):

```go
total := [0]
[10, 20].for_each(func(x) { total[0] += x; return false })  // return value ignored
total[0]                                                     // 30 — both elements visited
```

`map` is strictly 1:1 and returns the receiver's type. On the text triple a callback answering a piece of text or
`undefined` raises `invalid_value`, its hint naming `flat_map`; any other result that is not one symbol (an array, a
float) raises `invalid_argument_type`, with no hint. `flat_map` is the map-then-concatenate form — it
splices sequence results and drops `undefined`. On `array`, a nested result simply nests.

## Mutability

Four types have mutable bodies — `array`, `bytes`, `runes`, `dict`; everything else is an immutable value.
Every member is non-mutating by default; where working in the receiver's own storage can be cheaper the member
has an `_in_place` twin that leaves the same content in the receiver as `y = x.m(...)` leaves in `y`, mutates the
receiver, and returns it (so mutators chain). The twin is a **performance** tool — it gives nothing
`x = x.m(...)` cannot do, so the non-mutating member is the one to write by default. A twin checks its call before
it writes (a refused call changes nothing), but a raise from inside the pass — a callback, key or comparator —
leaves the receiver in an unspecified state; the non-mutating member, and every mutation spelled as syntax
(assignment, multi-write, destructuring), is all-or-nothing. On a frozen receiver an `_in_place` member raises an error of
kind `not_mutable`; on a view (`slice_view`, a `chunk_view` chunk), whose position and length are fixed, a twin
that can change the length raises `not_resizable` (decided by member; the length-keeping twins write through the
view). `string` is the one sequence type with **no mutating member at all** — the single fact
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
| `regex()` (the empty pattern) | `false` |
| `false`, `undefined` | `false` |
| every `error` — payload truthy or not | `true` (an error without a payload is not an error) |
| `float("nan")` | **raises** — NaN is neither true nor false in a boolean context |
| a function (all four kinds) | **raises** — a function has no truth value; presence is `f != undefined` |
| an `enum` element | **raises** — an enum has no zero value; compare it (`e == status.pending`), or test presence with `e != undefined` |

```go
error("").is_true()      // true — the single stated base case
float("nan").is_true()   // raises
len.is_true()            // raises invalid_value
len != undefined         // true — the presence test
```

NaN and ±Inf on `float` are storable, sortable (total order, NaN first, NaN reflexively equal to itself) and
comparable, but every arithmetic on them raises — so they are interrogable without triggering the raise:
`is_nan()` / `is_inf()` exist on every numeric type and answer constant `false` where the type cannot
represent the sentinel (`(5).is_nan()` is `false`; `decimal` has no infinities).
