# Container semantics

Cross-container rules shared by `array`, `bytes`, `runes`, `dict`, and `record`: which assignments share a
body and which copy, how `_in_place` mutation interacts with aliases, deep and shallow `copy`/`freeze`, what a
frozen container still allows, storage-sharing views, nesting, the entries boundary between sequences and
maps, and structural equality. The per-type pages carry each type's member roster; [types.md](types.md)
carries the family model.

## Value vs reference

Five types have a heap **body**: `array`, `bytes`, `runes`, `dict`, `record`. Assignment binds a second name
to the *same* body — it never copies:

```go
a := [1, 2, 3]
b := a
b[0] = 99
a                        // [99, 2, 3] — one body, two names
```

The same holds for the other body types:

```go
d1 := dict({x: 1})
d2 := d1
d2.merge_in_place(dict({y: 2}))
d1                       // dict({"x": 1, "y": 2})

bs := bytes("abc")
bs2 := bs
bs2[0] = byte(90)
bs                       // bytes([90, 98, 99])

r1 := {a: 1}             // record
r2 := r1
r2.a = 9
r1.a                     // 9
```

Every other type — the scalars, `string`, `range` — is an immutable **value**. There is nothing to share:
no operation can change one, so rebinding is the only way a variable's content moves on, and other names are
never affected:

```go
s1 := "abc"
s2 := s1
s2 = s2 + "d"            // rebinds s2 to a new string
s1                       // "abc"
```

## Pure members and `_in_place` twins

Every not suffixed member is non-mutating: it answers a new value and never touches the receiver. The
`_in_place` twin performs the same operation on the receiver's own body and returns the receiver (so mutators
chain). `y = x.m(...)` and `x.m_in_place(...)` leave the same content in `x`'s role — the difference is only
*where* it lands:

```go
a := [3, 1, 2]
b := a                   // alias
s := a.sort()            // pure: new array
a                        // [3, 1, 2] — untouched
s                        // [1, 2, 3]

a.sort_in_place()
a                        // [1, 2, 3]
b                        // [1, 2, 3] — visible through every alias
a.sort_in_place() == a   // true — the twin returns the receiver
```

Write the non-mutating member: `a = a.sort()` does what `a.sort_in_place()` does, reads as well, and cannot
surprise an alias. The twin exists for **performance** — it works in the receiver's own storage instead of building
a new value — so reach for it where that cost matters. A function passed to a twin (a test, a key, a comparator)
must not change the receiver; one that does leaves it in an unspecified state
([P-31](design_principles.md#p-31-a-callback-leaves-its-members-receiver-alone)). A twin checks its call before its
first write, so a refused call (a frozen receiver, a view, a wrong argument) changes nothing; a raise from inside the
pass (a callback, key or comparator that raises, elements that cannot be compared) leaves the receiver in an
unspecified state ([P-15](design_principles.md#p-15-non-mutating-by-default-_in_place-mutates-the-body)) — the
non-mutating member keeps it as it was.

`string` and `range` have no `_in_place` members at all — no mutable body.

## `copy()` — deep; `copy_shallow()` — top level only

`copy()` is a **deep** copy: the result shares nothing with the source, at any depth. `copy_shallow()` copies
only the top-level body — the elements themselves are shared:

```go
nested := [[1], [2]]

dc := nested.copy()
dc[0][0] = 99
nested                   // [[1], [2]] — unaffected at every depth

sc := nested.copy_shallow()
sc[0][0] = 77
nested                   // [[77], [2]] — inner bodies shared
sc.push_in_place([3])
nested.len()             // 2 — the top level itself is independent
```

`copy_shallow` (like `freeze_shallow`) exists only on `array` and `dict` — plus the free forms for `record` —
the only types whose elements can themselves be containers. On `bytes`/`runes` the elements are scalars, so
the distinction has nothing to observe and only `copy()` exists.

```go
d := dict({a: [1]})
c := d.copy();          c["a"][0] = 9;  d["a"][0]   // 1 — deep
c2 := d.copy_shallow(); c2["a"][0] = 9; d["a"][0]   // 9 — attachments shared
```

## `freeze()` — deep; `freeze_shallow()` — header only

`freeze()` answers an **independent frozen value**; the receiver itself stays mutable and the two do not
share:

```go
n := [1, 2]
f := n.freeze()
n[0] = 9
n                        // [9, 2] — still mutable
f                        // [1, 2] — frozen snapshot, unaffected
is_immutable(n)          // false
is_immutable(f)          // true
type_name(f)             // "immutable-array"
```

`freeze()` is deep — every nested container is frozen too. `freeze_shallow()` freezes only the header: the
container refuses mutation, but mutable elements inside stay mutable:

```go
f1 := [[1], [2]].freeze()
is_immutable(f1[0])      // true — deep

f2 := [[1], [2]].freeze_shallow()
is_immutable(f2)         // true
is_immutable(f2[0])      // false
f2[0].push_in_place(9)
f2[0]                    // [1, 9] — the header is frozen, the elements are not
```

On a frozen container **reads work unchanged** — indexing, `len()`, iteration, and every pure member (whose
result is an ordinary mutable value again). The two write paths raise, each with its own error kind:

| operation | raises | message shape |
| --- | --- | --- |
| element assignment `f[0] = x`, `f.k = x` | kind `not_assignable` | `type immutable-array does not support assignment via indexing or field access` |
| any `_in_place` member | kind `not_mutable` | `(sort_in_place) type immutable-array is immutable` |

```go
fz := [3, 1].freeze()
fz[0]                    // 3
fz.sort()                // [1, 3] — pure members work
is_immutable(fz.sort())  // false — results are mutable again
fz.sort_in_place()       // raises, kind "not_mutable"
```

Thawing is spelled `copy()` — the deep copy of a frozen container is mutable:

```go
is_immutable([1].freeze().copy())   // false
```

`is_immutable(x)` is a free predicate with universal domain; it reads the header, so it answers `true` for
every immutable value (`is_immutable("abc")`, `is_immutable(5)`, `is_immutable(1..3)` are all `true`).

## A frozen value changes nothing

The rule is not the containers' alone: **a frozen value changes nothing it holds, for every type** ([P-36](design_principles.md#p-36-a-frozen-value-changes-nothing-it-holds)). A type whose
members change the value itself is created mutable, and on a frozen value each such member raises `not_mutable`
before it changes anything — so does a function that would change such a value given as an argument. The
module-owned types:

| type | refused on a frozen value (`not_mutable`) | work on a frozen value | `freeze()` answers |
| --- | --- | --- | --- |
| `rand.generator` | every `draw_*`; `array.shuffle(g)` / `shuffle_in_place(g)`, `uuid.v1` / `v4` / `v6` / `v7(g, …)` given it | `copy`, `format`, `array`, … | a seeded generator: a frozen copy at the same state; an entropy one: the same source, frozen |
| `fs.file` | every other member: `read`, `write`, `write_string`, `seek`, `read_dir_names`, `close`, `sync`, `chmod`, `chown`, `chdir` | `name`, `stat` | the same handle, frozen |
| `exec.command` | every other member: `set_path`, `set_dir`, `set_env`, `run`, `start`, `wait`, `output`, `combined_output` | `process` (answers the process frozen) | the same command, frozen |
| `exec.process` | every other member: `wait`, `release`, `kill`, `signal` | `pid` | the same handle, frozen |

**A frozen handle answers reads only.** A generator's state can be copied, so its `freeze()` is independent like a
container's, and `copy()` thaws it. A file, a command and a process are handles on the world, which cannot be
duplicated: `freeze()` answers the same handle with a frozen header — nothing changes the handle through it, while
the receiver still can, as with `freeze_shallow()` — and `copy()` answers the handle itself, frozen or not.

`freeze` freezes values, not what a function reaches: a frozen function's receiver and captured variables are not
frozen (`freeze(xs.push_in_place)(2)` still pushes onto `xs`, `freeze(g.draw_int)` draws from the live `g`). A
module's freeze at the end of its initialisation does reach them (below).

```go
g := import("rand").generator(1)
f := freeze(g)
f.draw_int(100)          // raises, kind "not_mutable": a draw changes the generator
g.draw_int(100)          // 59 — the receiver draws on, unaffected
copy(f).draw_int(100)    // 59 — a copy at f's state, mutable
```

This is what makes a value safe in a source module's scope, which is frozen when the module's initialisation ends
([language.md § Modules](language.md#modules)): a generator kept there draws while the module initialises and
refuses every draw afterwards. A host type follows the same contract ([extending_types.md](extending_types.md#a-frozen-value-changes-nothing)).

## Views

`slice_view(i, j)` and `chunk_view(n)` are the storage-sharing twins of `slice`/`chunk`: the result is a
window onto the receiver's own body. Mutations travel in **both** directions:

```go
src := [1, 2, 3, 4]
v := src.slice_view(1, 3)
v                        // [2, 3]
v[0] = 99
src                      // [1, 99, 3, 4] — through the view into the source
src[2] = 55
v                        // [99, 55] — source changes visible in the view

cv := src.chunk_view(2)  // [[1, 99], [55, 4]] — each chunk shares storage
cv[0][0] = 11
src                      // [11, 99, 55, 4]
```

A view is a **performance tool**: it reads and writes a part of the source without copying it. The price is a
window of **fixed position and length** onto the source's storage, with one checked limitation and one documented
contract ([P-32](design_principles.md#p-32-a-view-is-a-fixed-window-onto-its-source)):

- **The view keeps its length — checked.** Every write that keeps the length goes through the view into the
  source: an element assignment, and the `_in_place` twins that keep the length (`sort_in_place`,
  `rsort_in_place`, `reverse_in_place`; on `array` also `sort_by_in_place`, `rsort_by_in_place`,
  `sort_with_in_place`, `shuffle_in_place`, `replace_in_place`, `replace_if_in_place`). A twin that **can** change
  the length raises kind `not_resizable` on a view — decided by member, even when this call would not change it
  (`v.pad_end_in_place(0)`, `v.remove_in_place(x)` with no `x` in `v`). On `bytes` / `runes`, `replace_in_place`
  and `replace_if_in_place` refuse too: a text replacement can change the length. A refused call changes nothing.
- **The source keeps its length while its views are in use — documented, not checked.** After a length change
  of the source (its own `push_in_place`, `remove_in_place`, …) its views are unspecified: they may still show
  part of it or not. Nothing detects it; keeping the source's length is the caller's side of the bargain.

To change a view's length, **materialize** it first: the constructor `array(v)` (`bytes(v)`, `runes(v)`), `v.slice()`
or `v.copy()` answers a new, independent value that takes every twin and leaves the source alone:

```go
src := [3, 1, 2, 0]
v := src.slice_view(0, 3)
v.sort_in_place()        // [1, 2, 3]
src                      // [1, 2, 3, 0] — through the view
v.push_in_place(4)       // raises not_resizable — hint: copy it first: x = array(x)
v.pad_end_in_place(0)    // raises not_resizable — by member, whatever this call would do
v = array(v)             // a new array, not a view
v.push_in_place(4)       // [1, 2, 3, 4]
src                      // [1, 2, 3, 0] — the source keeps its length
```

The `dict` ↔ `record` views (`record_view`, `dict_view`) share the **map**, and a map has no position or length
to fix: every change through either side — an assignment, `remove_in_place`, `keep_in_place`, `keep_if_in_place`,
`remove_if_in_place`, `merge_in_place` — is seen through the other, both ways:

```go
d := dict({a: 1, b: 2, c: 3})
r := d.record_view()
d.remove_in_place("a")
r                        // {"b": 2, "c": 3}
r.z = 9
d                        // dict({"b": 2, "c": 3, "z": 9})
```

Plain `slice`/`chunk` copy — mutating their result never touches the source, and so do the parts a destructuring
binds: a rest target (`head, ...tail := src`) answers a new, mutable value as `src[i:]` does, and a
rest by name (`a, ...others := d`) a new `dict` or `record` without the named keys — top level only, the elements
themselves are shared. A key list (`src[0, 2]`, `d["a", "b"]`, `r.(x, y)`) answers a new, mutable array of the parts
read, the parts themselves shared; a subset access (`src@(0, 2)`, `d@("a", "b")`, `r@("x", "y")`) and its member twin
`pick` answer a new value of the receiver's type — mutable also from a frozen receiver (a `string` result is
immutable, as every string is) — never a view, its parts shared the same way:

```go
row := [[1, 2], [3, 4]]
s := row.freeze_shallow()@(1)   // [[3, 4]] — a new, mutable array
s.push_in_place(5)              // fine: s is not frozen, and row keeps two elements
s[0][0] = 30                    // the part itself is shared: row is [[1, 2], [30, 4]]
```

A multi-write (`a[0, 2] = v`, `r.(x, y) = v`) writes into its receiver what the single writes would, all or
nothing, and stores each value as `a[k] = x` stores it — shared, not copied. It needs a mutable receiver (a frozen
one raises `not_assignable` before anything is written), and it reads every position of `v` before the first write, so a value
that shares storage with the receiver is unpacked as it was:

```go
a := [1, 2, 3]
a[0, 2] = a[2, 0]               // [3, 2, 1] — the parts swap
a[1, 0] = a[0..2]               // [2, 3, 1]
inner := [9]
a[0, 1] = [inner, inner]        // both parts hold the same array: a[0].push_in_place(8) is seen in a[1]
```

A view keeps its receiver's type
(`type_name(v)` is `"array"`); the free predicate `is_view(x)` tells them apart, and answers `false` on
anything that is not a view:

```go
is_view(v)               // true
is_view(src)             // false
is_view(5)               // false
is_view(copy(v))         // false — copy materializes
```

`is_view` is a question about **one header**: is this value borrowing another's body, or does it own one? It
is deliberately not a "is this body shared" test, which no flag could answer — a plain `b := a` shares a body,
and so does `freeze_shallow(a)` (that is precisely its purpose), and neither is a view. Nor is it symmetric:
after `r = d.record_view()` the map is reachable from both, but only `r` is borrowing it, so `is_view(d)` stays
`false`. The `_view` constructors are the **only** way to obtain a borrowing header — no conversion,
constructor or member hands out shared storage, so the ways to reach one are exactly the four names above.

### Views and freezing

**A view inherits its source's mutability at the moment it is built.** Every `_view` constructor
(`slice_view`, `chunk_view`, `dict_view`, `record_view`) copies the source's header flag, so a view of a
frozen value is frozen and every write through it raises — there is no way to launder a writable window out
of an immutable value, `freeze_shallow`ed sources and `b""`/`u""` literal constants included:

```go
freeze([1, 2, 3, 4]).slice_view(1, 3)     // immutable-array — writes raise
b"abcd".chunk_view(2)[0]                  // immutable-bytes — a literal's body stays constant
freeze(dict({a: 1})).record_view()        // immutable-record
```

**That check happens once, at construction — freezing later does not reach an existing view.** A view is a
sibling binding onto a shared body, so the `freeze_shallow` rule applies to it in full: the header you flag
is the only one that refuses writes. Both directions are observable, and neither is a way to mutate through
an immutable *reference* — it is the same body being reached by a second, still-mutable one:

```go
// freezing the SOURCE leaves an existing view writable
src := [1, 2, 3, 4]
v := src.slice_view(1, 3)
src = freeze_shallow(src)
is_immutable(src)        // true
v[0] = 99                // succeeds — v's own header was never flagged
src                      // [1, 99, 3, 4] — the write landed in the frozen value

// freezing the VIEW leaves the source writable, so an immutable value's content still changes
src2 := [1, 2, 3, 4]
w := freeze_shallow(src2.slice_view(1, 3))
is_immutable(w)          // true — w refuses your writes
src2[1] = 77
w                        // [77, 3] — the source's write is still visible through it
```

A frozen view refuses every twin with `not_mutable`, the length-changing ones included: the frozen check comes
before the view check, so `freeze([1, 2, 3]).slice_view(0, 2).push_in_place(4)` raises `not_mutable`, and its hint
(`x.copy()`) answers a mutable, independent value that takes every twin.

**`freeze()` is the form with no such hole**: it is deep and it *detaches*, so the result shares nothing and
nothing can reach it. Reach for `freeze()`, not `freeze_shallow()`, whenever the body might be shared:

```go
f := v.freeze()          // an independent frozen copy; is_view(f) is false
```

The `_view` members exist only where sharing is observable — on the mutable sequence bodies `array`, `bytes`,
`runes`. `string` and `range` have none: on an immutable value sharing cannot be observed, so `slice` already
*is* the zero-copy form (`(1..9).slice(1, 3)` answers a `range` computed from the bounds, nothing
materialized).

## Nesting, rows, and the spread trap

Arrays nest freely — `[[1, 2], [3, 4]]` is an array of arrays, and that shape is the **entries idiom**: a
`[[key, value], ...]` array crosses the boundary to maps and back.

```go
dict([["a", 1], ["b", 2]])         // dict({"a": 1, "b": 2})
dict([["a", 1], ["a", 2]])         // dict({"a": 2}) — last wins
[["a", 1]].record()                // a record
dict({b: 2, a: 1}).array()         // [["a", 1], ["b", 2]] — entries, key-sorted
```

Key order on a map is **lexical everywhere** — the entries above, iteration, every key-visiting member,
rendering and encoding all share that one order — so a round-trip through the entries boundary is stable, and
`d.array().dict() == d` holds on every run. A map still has no *positions*: the order is how it is visited,
not an index (`dict` has no `first`/`slice`/`sort`). A key is text, a rune or a byte; an
[enum](reference/types/enum.md) element is no key — `d[e]`, `d[e] = x`, `e in d`, every key parameter (`d.contains(e)`,
`d.remove(e)`, `d.get(e)`, `remove(r, e)`, …), a `group_by` / `count_by` key and a `dict(pairs)` key refuse one, hinted
`e.string()` — so a map keyed by an enum's elements is keyed by their names, written out: `d[status.pending.string()]`.

**Elements and sequences.** On the add side the verb says what an argument is: `push`, `push_first`, `insert`
and `splice`'s items add each argument as **one element**, whatever its type — an array included — while
`concat`, `concat_first` and `+` join **sequences**, so every argument must be an array and its elements are
joined. Building a list of rows is `push`; `concat` would join the rows' cells:

```go
rows := []
rows.push_in_place([10, 20])
rows.push_in_place([30, 40])
rows                         // [[10, 20], [30, 40]]

[].concat([10, 20], [30, 40])   // [10, 20, 30, 40] — the cells, joined
```

No member unpacks an array it is given as an element; the caller spreads one at the call:

```go
[9].insert(1, [1, 2])           // [9, [1, 2]]
[9, 8].splice(1, 0, [1, 2])     // [9, [1, 2], 8] — one item
[9, 8].splice(1, 0, [1, 2]...)  // [9, 1, 2, 8] — spread at the call
[] + [[1, 2]]                   // [[1, 2]] — + joins arrays: wrap one level to add an array as an element
```

## Equality

`==` is **deep and structural** across containers — element by element, entry by entry, at every depth:

```go
[1, [2, dict({a: 3})]] == [1, [2, dict({a: 3})]]   // true
[1, 2] != [1, 3]                                   // true
```

A `dict` and a `record` with the same entries are equal — equality compares content, not container kind — and
frozen-ness does not participate either:

```go
dict({a: 1, b: [2]}) == {a: 1, b: [2]}   // true
[1, 2].freeze() == [1, 2]                // true
```

A function inside a container is a slot: it matches any function, uncompared, and no other value — comparing two
records asks whether they hold the same data fields and the same state, never whether their functions are the
same. A function as a direct operand of `==` raises ([types.md § Callables](types.md#callables)):

```go
{x: 1, area: func() { return 1 }} == {x: 1, area: len}   // true — function slots match
{x: 1, area: len} == {x: 1, area: 1}                     // false — a function against a value
[len, len].unique()                                      // raises invalid_value — it would compare two functions
```

`string` and `runes` holding the same text are equal (`"abc" == u"abc"`), and a view equals any container with
the same elements — `is_view`/`is_immutable`/`type_name` are the header questions, `==` never asks them.

## Nesting depth and containers that hold themselves

A container may hold itself, directly or through others (`a := [1]; a.push_in_place(a)`), and containers may nest
as deep as a script builds them (`x = [x]` in a loop). Every operation that walks a value **through its nesting** —
rendering (`format`, `.format()`, f-strings, `io.print`, an error's `string()`), `json.encode`,
`==` / `!=` and the members that compare elements (`unique`, `contains`, `in`, `index`, `dedup`, `replace`, …),
`copy()`, `freeze()`, `flatten`, a module's `export` — descends at most **10 000 levels** of arrays, dicts, records
and error payloads. Past that — and so on any value that holds itself, which is infinitely deep — it raises the
**fatal** `stack_overflow` naming the operation (`nesting deeper than 10000 levels (format)`): the same condition as
a call chain too deep for the stack, and like it beyond `recover()`.

```go
a := [1]
a.push_in_place(a)   // fine: a holds itself
a.len()              // 2 — reading a part, a level at a time, is fine too
a == a               // true — the same value
format(a)            // stack_overflow: nesting deeper than 10000 levels (format)
```

`flatten(-1)` (no depth bound) on an array that holds itself raises the recoverable `invalid_value` instead: it has
no full flattening, and it says so before descending. `json.decode` of text nested deeper than 10 000 arrays and
objects raises the recoverable `json_decoding`: that is malformed input, which a script decoding untrusted text
can answer.

