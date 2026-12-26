# Kavun Cheat Sheet

A one-page, skimmable reference to the Kavun language. For full semantics see
[Language Reference](language.md), [Type Reference](types.md), and [Standard Library](stdlib.md); the generated
reference has a page per [builtin function](reference/builtins.md), per [module](reference/modules.md) and per type
(`reference/types/<type>.md`, e.g. [array](reference/types/array.md)), and the [function
matrix](reference/function_matrix.md).

## Hello world

```go
io := import("io")
io.print("hello, world")
```

```sh
kavun hello.kvn                    # run (arguments after the file: os.args())
kavun run -e '[3, 1, 2].sort()'    # run code, print its value: [1, 2, 3]
kavun check hello.kvn              # parse + compile, never run; --json for diagnostic records
kavun test rules_test.kvn          # check the file's // => and // Error: lines
kavun doc array.keep_if            # the reference; kavun doc -k filter searches
```

The whole command: [cli.md](cli.md).

## What makes Kavun different

- **Single-threaded, sandboxed, embeddable in pure Go** — no cgo, no goroutines/channels exposed to scripts;
  the host controls concurrency and resource limits, the script stays deterministic.
- **Deterministic & reproducible by design** — same input, same bytecode, same output, every time; this is what
  makes the AST optimizer's constant-folding safe (see [purity contract](purity.md)) and what makes scripts
  auditable for finance/decisioning use cases.
- **`decimal` is a first-class type**, not a float workaround — exact arithmetic for money.
- **`defer`/`recover`** give Go-style cleanup and error handling without Go panics on the hot path.
- **A read of a missing part raises** — `d["zz"]`, `r.zz`, `a[9]`, `m.zz` and any index or field of `undefined`
  are catchable errors, never a silent `undefined`; where absence is acceptable, the read says so: `d[?"zz"]`,
  `r.?zz` answer `undefined`, `d.?port ?? 80` falls back, and `x ?= v` fills in what is missing. Counts are exact
  too: a destructuring or a multi-write (`a[0, 1] = v`) takes exactly as many values as it names. Nor does
  `undefined` flow through an operator: it answers questions about itself (`==`, `!=`, `??`, truthiness,
  `undefined in` an array), and `undefined + 1`, `u < 18`, `[2, undefined].sort()` raise.
- **Non-mutating by default** — collection methods return new values; the mutating twin of a member is named
  `..._in_place`.

## Comments & statements

```go
// line comment
/* block comment */

x := 1; y := 2      // ';' separates statements on one line (auto-inserted at line end)
obj
    .method()        // leading '.' continues the previous statement
```

## Variables & assignment

A variable is declared by `:=` or by a type name before it (`any` for any value), and only by them. `=` — and `?=`,
the compound operators, `++` / `--` — assigns a declared variable: on a name no scope declares it is a compile error,
whose hint writes the declaration. A host binding is declared by the host, so the script assigns it with `=`; one the
host declares with a type (`int limit`) is checked as a typed variable is.

```go
any x             // declares x = undefined
any y = 1         // declares + assigns
z := 1            // the same as any z = 1

int n = 10        // typed: n only ever holds an int — every store is checked
int t = true      // 1: a bool widens to an int (the variable holds the converted value)
int | string id = 7
float | int r = 3 // 3: a listed type is kept as is; else the first listed type that accepts it converts
rand.generator ?g // a module-owned type by its full name; a host type by the name the host registered
int ?m            // '?': may have no value (undefined); `int k` alone is a compile error
// int | undefined u, any | int a, int | int i: compile errors -- '?' goes on the name, any takes no other type,
// a type expression lists each type once; there are no family names: name one with a type alias. Widening (types.md, the one table for operators, parameters and declarations):
// int <- byte, bool; float <- int, byte, bool; decimal <- int, byte, bool; string/runes/bytes <- each other,
// rune, byte; byte <- int 0..255, bool, an ASCII rune; rune <- int (a code point), byte. Nothing else converts.
n += 1.5          // runtime error: invalid_type: (n) expects type int, got float
string s = "a"; int k = s   // compile error: (k) expects type int, got string
for i, string name in names { }  // a for-in name takes a type too; int q, int r = [1, 2] destructures typed
type number = int | float | decimal   // a type alias: names a type expression, compile time only, never a value
number amt = 2.5                      // ... in any type position: func(number v) number { … }, number ?x,
                                      //     for number v in xs
type status = enum { pending, shipped, delivered }   // an enum: a type of its own, its elements named
type level = enum { low as "Low" = 1, high as "High" = 2 }   // element: identifier [as "name"] [= constant]
type http = enum int { ok = 200, not_found = 404 }           // enum T: every value checked and converted as a T slot
status st = status.pending            // a typed slot holds this enum's elements only (no string, no other enum)
st = status("shipped")                // text -> element by exact name; anything else raises conversion
string(level.low)                     // "Low" -- the name; level.low.value() is 1 (undefined when none is declared)
// status names a type and its elements, never a value: x := status, f(status), len(status), keys(status) are
// compile errors; its forms are status.x, status(s), for e in status { }, array(status) (the elements)
// an element is no text: d[e], e in d, "x" + e raise -- write its name, d[e.string()]
rounding r = rounding.half_even       // a builtin enum: named globally, every form above; rounding modes take it only
parse_rounding("Half Even")           // rounding.half_even -- every builtin enum has a lenient parse_x(s[, default])
calendar.month m = d.month()          // a module's enum: the type name as written, no import needed in a type position
cal := import("calendar")             // its elements and forms go through the module: cal.month.may, cal.month("may"),
                                      // array(cal.weekday), cal.parse_month("Sep"); x := cal.month is a compile error;
                                      // d.month() is no int: compare the number, calendar.month_number(m) == 12

z = 2             // assigns the declared z
w = 1             // compile error: 'w' is not declared (hint: declare it: w := …)
z += 1            // compound ops (+= -= *= /= %= &= |= ^= <<= >>= &^=) need a declared variable
z++; z--          // increment / decrement
x ?= 10           // conditional: assigns when x is undefined; 10 is evaluated only then (x must be declared)
                  //   -- x = x ?? 10, and nothing is written when x holds a value
d["k"] ?= 0       // ... creates a missing key (or replaces one holding undefined); r.port ?= 8080 likewise
                  //   -- d["k"] = d[?"k"] ?? 0 with the soft read (d["k"] ?? 0 would raise on the miss)

a, b := 1, 2      // parallel declaration (both sides same count, LHS = plain names)
a, b = b, a       // swap — RHS fully evaluated before any LHS is stored

a, b, c := [10, 20, 30]     // destructuring by position (array, string, bytes, runes, range): count is exact
a, b = v                    // runtime error: unpack_count when v has 3 elements -- write a, b, ..._ = v
a, b = [1, 2, 3]            // compile error: (unpack) expected 2 positions -- a literal count is checked early
a, _, c := [1, 2, 3]        // '_' takes one position (never readable, may repeat)
a, ?b := [1]                // soft target: b is undefined when the value is shorter
a, ...rest := [1, 2, 3]     // rest = [2, 3]: all that is left, in the value's type ("hello" -> "ello")
y, m, d := "20261201".cut_exact(4, 2, 2)   // fixed-width fields: cut them, then unpack (a target takes no size)
magic, ver, flags, payload := data.cut(4, 1, 2)  // cut keeps what remains as the last piece
f, ...r := "hello"          // 'h', "ello" -- a rune, then a string
a, b := {a: 1, b: 2, c: 3}  // destructuring by name (dict, record, module): a missing key raises
name, ?email := user        // ... ?name binds undefined when absent
name, ...others := user     // ... others is user without name (a module cannot be narrowed)
hypot, pi := import("math") // a module, by name (a missing name, a ?name or a rest is a compile error)
```

`:=` in an inner scope declares a new variable that shadows the outer one:

```go
x := 0
if x := 10; x > 0 {   // a fresh LOCAL x scoped to this if, shadowing the outer x
    use(x)              // sees 10
}
// outer x is still 0 here
```

Builtins (`len`, `int`, `range`, ...) behave like pre-seeded globals — shadow with `:=` (any scope), per-script only;
`=` on a builtin's name is a compile error (it has no storage).

## Types at a glance

| Type      | Literal                | Mutable?     | Notes                              |
| --------- | ----------------------- | ------------ | ----------------------------------- |
| `int`     | `42`, `0x1f`, `0b1010`, `0o755` | value | 64-bit signed                     |
| `float`   | `3.14`, `1f`, `1e3`     | value        | IEEE-754 double                    |
| `decimal` | `1.23d`, `1d`           | value        | exact, for money/finance           |
| `bool`    | `true`, `false`         | value        |                                     |
| `rune`    | `'A'`, `'\udcff'`       | value        | Unicode code point, or octet escape |
| `byte`    | `b'A'`, `b'\xff'`       | value        | one octet; non-ASCII only as `\xNN` |
| `string`  | `"hi"`, `` `raw` ``, `r"\d+"` | immutable | UTF-8 storage, symbol-indexed    |
| `runes`   | `u"привіт"`             | reference    | mutable symbol array               |
| `bytes`   | `b"hi"`                 | reference    | binary data                        |
| `time`    | `t"2024-01-01"`         | value        | instant in time                    |
| `date`    | `d"2024-01-01"`         | value        | civil day, no clock or zone        |
| `uuid`    | `uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"` | value | RFC 9562 identifier, 16 octets |
| `regex`   | `re"[0-9]+"`            | value        | compiled RE2 pattern; raw literal  |
| `array`   | `[1, 2, 3]`             | reference    | heterogeneous, ordered             |
| `record`  | `{a: 1, b: 2}`          | reference    | dot + index access, fields only    |
| `dict`    | `dict({a: 1})`          | reference    | index access only (`.` = methods)  |
| `range`   | `1..5`                  | lazy         | see below                          |
| `error`   | `error("msg")`          | value        | payload can be any value           |
| enum      | `type s = enum { a, b }` then `s.a` | value | `type_name` is the enum's name; == identity, order by declaration; `string(e)` its name, `e.value()` its value |
| `undefined` | `undefined`           | value        | absence of a value                 |

Reference types (`array`, `runes`, `bytes`, `record`, `dict`, frozen containers) alias on assignment — use `copy()` for an
independent copy. Value types (everything else) copy by value.

```go
type_name(x)     // runtime type name, e.g. "int", "array"
x is int; x is int | float; x is status   // the type test: exact type, any type expression (x is int | undefined)
is_callable(x); is_iterable(x); is_immutable(x); is_view(x)   // properties that are no type
s.is_utf8(); s.is_ascii()   // string/runes/rune/bytes: well-formed UTF-8 (no octet escapes)? / all below 0x80?

freeze(x)         // deep copy, then deep-immutable -- the source is untouched
freeze_shallow(x) // x's header marked immutable (array/dict/record); shares the body, so `x = freeze_shallow(x)`
                  // to make it stick. Mutating a frozen value raises not_mutable / not_assignable.
                  // A frozen value changes nothing it holds, whatever its type: freeze(g).draw_int(6) raises
                  // not_mutable (a rand.generator); a frozen fs.file / exec.command / exec.process is the same
                  // handle, frozen, and answers reads only. A frozen function's receiver and captures stay live.
```

## Truthiness & equality

```go
// falsy: undefined, false, 0, 0.0, decimal(0), "", [], {}, dict(), range(), time() (the unix epoch), date() (1970-01-01),
//        uuid() (the Nil uuid), regex() (the empty pattern)
// every error value is TRUTHY; asking NaN for its truth RAISES (an error state has no truth value)
// a function has no truth value either: if f, !f, if f then a else b RAISE -- presence is f != undefined
// nor has an enum element: if status.pending RAISES -- compare it: e == status.pending
// two spellings: x.is_true() member, is_true(x) free
// && and || read truthiness and answer a bool, short-circuiting: 1 && "a" is true, true && 0 || 2 is true;
// the fallback for an absent value is ??, not ||: x ?? "default"

1 == 1.0      // true  -- numbers compare exact values: bool (0/1), byte, int, float, decimal
true == 1     // true
n == "1"      // false (n := 1) -- text is never equal to a number or a bool: string(n) == s, n == int(s)
int k = 1; k == "1"   // compile error -- types that can never be equal, both known (literal, typed name, builtin result)
int k = 1; k == undefined   // compile error -- a typed slot without ? always holds a value; int ?k may be undefined
// known types are checked by the run-time relation: numbers together, text (+ rune, byte) together, dict ~ record,
// every other type itself; an untyped (x := …) or any value, an element, a script call: decided at run time
[1] == ["1"]  // false -- and so is everything built on ==: "1" in [1], [1, "1"].unique() is [1, "1"]
'a' == "a"    // true  -- a rune / byte equals its text and its number ('a' == 97); not transitive
u == "f81d4fae-7dec-11d0-a765-00a0c91e6bf6"   // false (u := uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6") -- a uuid equals only a uuid
e == "pending"                // false (e := status.pending) -- an enum element equals only itself; string(e) is its name
status st = status.pending; st == "pending"   // compile error; hint: compare with the element: st == status.pending
// as a dict/record key an element is its name everywhere: d[e] is d["pending"], e in d, d.contains(e), d.remove(e)

int k = 1; k < "2"            // compile error -- types with no common order, both known; untyped: raises when it runs
// text orders with text, date / time / uuid / an enum with its own type; array, dict, record, range, regex have no order
// bool/byte/rune/int/decimal/float all order against each other (true < 2, byte(1) < 2.5, etc.)
// -- exact, via math/big.Rat where needed, never a lossy float64 round-trip:
9007199254740993 == float(9007199254740992)   // false -- no silent large-int precision collapse
decimal("0.1") == 0.1                         // false -- float 0.1 isn't exactly a tenth; decimal("0.5") == 0.5 is true
// byte vs rune reads the byte as text: b'A' == 'A', b'\xe9' == '\udce9' (its escape), b'\xe9' != 'é'

// a function has NO equality: f == g, s.is_empty == true RAISE (a forgotten call is caught, not compared)
f.is_same(g)            // identity
cb != undefined         // presence -- the one comparison a function takes
cb ?= default_fn        // a default for an optional callback
[1, f] == [1, len]      // true -- inside a container a function slot matches a function slot, uncompared
[f, 1].unique()         // RAISES -- unique / dedup never compare a function element (a nested one is a slot)
xs.keep_if(_.a == 1)    // compile error -- '_' binds to _.a, the lambda would be compared: x => x.a == 1
```

## Operators

```go
+ - * / % & | ^ << >> &^        // arithmetic & bitwise
== != < <= > >= && || !          // comparison & logical: && || ! answer a bool (short-circuit)
in / not in                      // membership: substring / element / key -- y in x is x.contains(y)
x is T                           // type test: exact type, T any type expression -- x is int | undefined, x is status
??                               // absence fallback: a ?? b is a unless it is undefined, then b (evaluated only then)
if c then a else b               // conditional value: a when c is true, else b (only the chosen one evaluated)
.. / ..:                         // range literal, see below
```

Precedence (low -> high): `||`  →  `&&`  →  `== != < <= > >= in not in is`  →  `??`  →  `..` (range)
→  `+ - | ^`  →  `* / % << >> & &^`.
`..` binds tighter than `??`, the comparisons, `in`, `&&` and `||`: `3 in 0..5` is `3 in (0..5)`. A bound or step that
is an operation takes parentheses: `1..n+1` → `1..(n+1)`, `1 + 1..4` → `(1 + 1)..4`; `..` does not chain.

Comparisons do not chain, and `!` does not bind into one — each has two readings, so both are parse errors whose
hint writes the forms: `a < b < c` → `a < b && b < c`; `x > 0 & y > 0` (parses `x > (0 & y) > 0`)
→ `(x > 0) & (y > 0)`; `!x > 0` → `!(x > 0)` or `(!x) > 0`. `flags & 4 == 0` is one comparison: `(flags & 4) == 0`.
`is` is a comparison: `x is int == true` → `(x is int) == true`, `!x is int` → `!(x is int)` (no `is not`); an
operator right after a test takes parentheses (`(x is int) & y`); `int n; n is string` (always false) is a compile
error.
`??` next to `&&`, `||`, a comparison or `..` takes parentheses: `a ?? b || c` → `(a ?? b) || c`,
`0..d.?n ?? 10` → `0..(d.?n ?? 10)`; `??=` is refused →
`x ?= v`. A conditional value extends as far as it can, so as an operand, as a condition, or directly in a `then`
branch it takes parentheses: `1 + (if c then a else b)`, `if (if a then b else c) { }`; a key, an argument, an
element and else-if chains take it bare. A line may break before or after `then` / `else` (one arm per line). At a
statement's start `if ok then save() else log()` is the form used as a statement. `c ? a : b` is refused →
`if c then a else b`.

```go
"el" in "hello"        // run check      -> true
2 in [1, 2, 3]          // element check  -> true
[2, 3] in [1, 2, 3]     // false          -- the operand is ONE element; [1, 2] in [[1, 2]] is true
"a" in {a: 1}           // key check      -> true
1.5 in "abc"            // Runtime Error -- an unacceptable operand raises, never a silent false
97 in "abc"             // Runtime Error -- an int is no text: rune(97) in "abc"; on bytes too: byte(98) in b"abc"
1 in dict({"1": 2})     // Runtime Error -- a key is text (a rune / byte widens): string(1) in d
"value: " + 42          // Runtime Error -- no implicit stringification; use f"value: {42}"
[1, 2] + [3]            // [1, 2, 3]     -- + is concat: array + ARRAY only
[1, 2] + 3; 3 + [1, 2]  // Runtime Error -- one element is a.push(3) / a.push_first(3)
[9] + (1..4).array()    // [9, 1, 2, 3]  -- a range is not an array; spell the conversion
[1, 2, 1] - 1; "ab" - "b" // Runtime Error -- no - (or -=) on array/string/runes/bytes/dict: use remove
[1, 2] * 3              // [1, 2, 1, 2, 1, 2] -- * is repeat's operator form (count, not element)
"-" * 40                // "----..."     -- same on string/runes/bytes; 3 * "ab" raises (no reflected form)
"ab" * "2"; "ab" * 2.0  // raise invalid_binary_operator -- a count is an int, a byte, a bool: x.repeat(int(n))
"ab" * true             // "ab"          -- a bool is the int 0 / 1 in every syntax slot that takes an int
"ab" + u"cd"             // "abcd"        -- the LEFT operand decides the result type
9223372036854775807 + 1 // Runtime Error -- int overflow raises (int never wraps; byte is the one modular type)
true + 1; (x > 0) * 10.25d // 2; 10.25d or 0.00d -- a bool is 0 / 1 next to a number; true + true is 2, -true is -1
1 + byte(255)           // 256           -- byte widens to int next to a number; byte(255) + byte(1) is byte(0)
bs[i] += 1              // raises at 255 -- an int stored into bytes is range-checked; bs[i] += byte(1) wraps
true & false; (x > 0) | ok // bool AND / OR (both sides evaluated); true & 1 raises -- & | ^ are bool-with-bool
undefined + 1; u < 18   // Runtime Error -- an operator that needs the value raises, either side (-u, x += 1 on undefined too)
u == 0                  // false (u := undefined) -- undefined answers questions about itself: == != , truthiness, `undefined in` an array
x != undefined && x < 3 // the ways out: test first, or a default --
                        //   (x ?? 0) + 1, d.get("k", 0) + 1, x ?= 0, x.int(0)
0 ?? 10; undefined ?? 10 // 0; 10 -- ?? tests undefined only; a ?? b ?? c is the first that is not undefined
d.?port ?? 80           // a part that may be missing: the soft read, then the fallback (d.port ?? 80 raises on a miss)
```

## Indexing & slicing

```go
a := [1, 2, 3, 4, 5]
a[-1]        // 5      -- negative index counts from the end
a[10]        // runtime error: index_out_of_bounds -- reports the index as written (a[-7]: -7)
a[1:3]       // [2, 3] -- half-open: start inclusive, stop exclusive
a[:-1]       // [1,2,3,4]
a[1:5:2]     // [2, 4] -- start:stop:step, step may be negative
a[::-1]      // [5,4,3,2,1] -- reverse
a[::undefined] // [1,2,3,4,5] -- an undefined step (or bound) is omitted
a[1:99]      // runtime error: index_out_of_bounds -- a slice is strict: bounds within -len..len
a[1:?99]     // [2,3,4,5] -- '?' on a bound makes it soft: clamped (a[:?n] = the first n or fewer)
a[3:1]       // runtime error: index_out_of_bounds -- bounds against the step's direction; a[3:?1] is []
a[2:2]       // []     -- equal bounds: the empty slice
undefined[0:1] // runtime error: key_not_found; undefined[?0:1] is undefined
a[true]      // 2      -- a position is an int, a byte, or a bool (0 / 1), in every syntax slot that takes an int
a["1"]       // runtime error: invalid_index_type -- text is no position: a[int(s)]; nor is a float (a[1.0]), a rune
```

Works on `string`, `runes`, `array`, `bytes` (slicing); `range` supports indexing only; `dict` and `record` take
keys (a module takes none: its exports are read by name).
A missing part raises: an index outside the sequence (`index_out_of_bounds`), a dict key or record field not held
(`key_not_found`), any index or field of `undefined`. A `?` on the slot makes that one read soft:

```go
a[?10]       // undefined -- a miss answers undefined (a[?"x"] still raises: a wrong key is no miss)
d[?"zz"]     // undefined; d[?"a"] is d["a"]
r.?zz        // undefined -- on every receiver (a module excepted): d.?zz, undefined.?a, undefined[?0]
r.?a.?b.?c   // undefined at the first missing step -- each step is soft only where marked (r.?a.b raises)
r.?f(1)      // calls what the soft read answered: a member, a field's function; a miss calls undefined (raises)
d[?"k"] = 1  // compile error -- '?' marks a read; a write target takes none
a[?1:?9]     // a slice bound is a slot too: soft bounds clamp (see above); a step takes no '?'
```

A **key list** reads several parts into an array, one per key, each read as `x[k]`; an array or a range among the
keys is a list of keys (so `..` inside brackets is never a slice):

```go
a[0, 2]                   // [1, 3]
a[[0, 2]]; a[0..2]        // [1, 3]; [1, 2] -- a list of keys; the slice is a[0:2]
"hello"[0, 4]             // ['h', 'o'] -- runes; "hello"[0..2] is ['h', 'e'], "hello"[0:2] is "he"
a[0, ?9]; a[?[0, 9]]      // [1, undefined] -- '?' per key, or for every key of a list
a[0,]; a[0]               // [1]; 1 -- a trailing comma makes one key a key list of one
d["a", "b"]; r.(x, ?y)    // [d["a"], d["b"]]; [r.x, r.?y] -- the name form reads selectors
r.(x)                     // [r.x] -- the name form is an array also for one name; names only
x, y := d["a", "b"]       // read + rename by unpacking the array
a[0, 9]                   // runtime error: index_out_of_bounds -- a strict miss raises
```

A **multi-write** writes the same key list: the value is unpacked by position into the parts, all or nothing:

```go
a[0, 2] = [10, 30]        // a[0] = 10, a[2] = 30 -- exactly one value per key (unpack_count otherwise)
a[[1, 3]] = "xy"; a[0..2] = 7..9   // a list of keys; a string gives runes, a range ints
d["a", "b"] = [1, 2]      // a missing dict key / record field is created; r.(x, y) = [1, 2] likewise
a[0, 9] = [1, 2]          // runtime error: index_out_of_bounds -- every key is checked first: a[0] is untouched
a[0, 1] = 5               // runtime error: invalid_unpack_type -- no broadcast; a keyed value is not copied by name
a[0,] = [5]               // a[0] = 5 -- one key with a comma is a key list: v is unpacked (a[0,] = 5 raises)
a[?0, 1] = v; a[0, 1] += v; a[0, 1] ?= v   // compile errors -- only '=' writes a key list
```

The **subset access** `x@(…)` takes the same key list and answers `x` narrowed to those parts, in its own type (a
range: an array; a module: a record) -- a new value, mutable unless it is a string; a soft miss is left out; a
positional result keeps key order and repeats, a dict or record result is ordered by key. The members `get` / `pick`
are the twins of `x[…]` / `x@(…)` with a default (not on record or module):

```go
"hello"@(4, 0, 0)         // "ohh"; "hello"@(1) is "e" -- one key is still a container
"hello"@(0..2)            // "he" -- the slice "hello"[0:2]
a@(2, 0); a@(0, ?9)       // [3, 1]; [1] -- a soft miss is absent
d@("a", ?"zz")            // dict({"a": 1}) -- a dict stays a dict
r@("x", ?"y"); m@("pi")   // a record of the named fields / members -- names are string keys
a@l; a@[0]; r@.(x)        // parse errors -- '@' takes only its parenthesised list: a@(l), a@(0), r@("x")
a.get(9, 0); a.get([0, 9], 0)    // 0; [1, 0] -- x[k] / x[ks], the default at a miss
"hello".pick([0, 9], '?')        // "h?" -- x@(ks), the default fills a miss
a@(0) = v                 // compile error -- a subset access is a read
```

## Range literals

```go
1..5          // range(1, 5)    -> 1,2,3,4     (exclusive stop, like range()/slices)
5..1          // range(5, 1)    -> 5,4,3,2      (direction auto-detected)
1..5:2        // range(1, 5, 2) -> 1,3
array(1..5)   // [1,2,3,4] -- materialize into an array
-big..big     // runtime error: the element count must fit an int (big = 9223372036854775807)
```

## Control flow

```go
if x > 0 { ... } else if x < 0 { ... } else { ... }
if x := compute(); x > 0 { use(x) }    // init clause, shares scope with then/else

for { }                          // infinite
for x < 10 { }                    // while-style
for i := 0; i < 10; i++ { }       // C-style
for v in collection { }           // iterator: array/string/runes/bytes -> value; record/dict -> value
for k, v in collection { }        // iterator with index (seq) or key (dict/record; keys in lexical order)

break; continue                   // innermost loop only, no labels: return from a function to leave several
```

## Functions & lambdas

```go
double := x => x * 2                       // arrow lambda, expression body
add := (a, b) => a + b
clamp := (v, lo, hi) => {                   // block body needs explicit return
    if v < lo { return lo }
    if v > hi { return hi }
    return v
}
f := func(x, y) { return x + y }            // regular function literal

f = func(a, b, ...rest) { return rest }     // variadic -> immutable array
f(1, 2, 3, 4)                                // rest == [3, 4]
args := [3, 4]
f(1, 2, args...)                             // spread into a call
g := func(a, ?b, c = a * 2) { }              // optional: g(1), g(1, 2), g(1, 2, 3); arity 1, /1+
                                             // ?b: omitted -> undefined; c = d: d when omitted only;
                                             // ?c = d: d when omitted or undefined; defaults run per call
scale := (x, by = 2) => x * by               // a lambda takes the same list
func(_, _) { }                               // '_' may repeat; any other repeated parameter
                                             // (or for-in name) is a compile error

counter := func() any n = 0 {  // named result: a local variable, its value set per call;
    n = n + 1                  // a bare `return` / the end answers it
}
counter()   // 1

divmod := func(a, b) any, any { return a / b, a % b }   // several results: one array
q, r := divmod(17, 5)                                   // [3, 2] destructured
mm := func(xs) any lo = xs[0], any hi = xs[0] { … }     // named: the end answers [lo, hi]
pair := func(xs) any, any { return xs... }              // spread: length checked at run time
pair2 := func() { return 1, 2 }                         // no declaration: [1, 2]; return xs... a new array
// `return` takes exactly as many values as results (else compile error); one result is never wrapped;
// unnamed results: a bare `return` is a compile error, and so is an empty body; ending the body without a
// return raises unpack_count, and so does a raise recovered by a deferred function (name the results to set them)

// typed parameters and results: each argument / returned value is a checked store
pad := func(string s, int width, string | rune fill = ' ') string { … }
pad("7", "3")             // invalid_argument_type: (pad) argument width expects type int, got string -- at the call
f := func(int ?x = 10) { }  // int x: undefined refused; ?x: undefined accepted; = 10: when omitted
sum := func(int ...xs) { }  // each extra argument checked; xs holds the converted values
d := int x => x * 2         // a bare lambda parameter takes one type name: (int | string x) => …
(int a) int => a * 2        // parse error: a lambda takes no result declaration -- func(int a) int { return a * 2 }
h := func(a) int { return a }  // h("x"): invalid_type: (h) result expects type int, got string -- at the return
func(a) int { if a { return 1 } }    // f(false): invalid_type: (f) result expects type int, got undefined -- at the end
func(a) int { }           // compile error: an empty body answers none
func(a) int r { }         // starts undefined; never set, the end raises (f) result r expects type int, got undefined
func(a) int r = 0 { }     // starts 0; int ?r may answer undefined
func(a) int q = 0, int r = 0 { }      // several typed results
func(a) undefined { }     // no return value: return x is a compile error
```

Reaching the end of a body answers `undefined` — the named result(s) when declared; with one unnamed typed result
or several unnamed results, reaching the end raises when it happens — only an empty body (and a bare `return` with
one unnamed typed result) is a compile error (language.md § Results). A function is named by its static path — `f := func…` is `f`,
`x := {a: {h: func…}}` is `x.a.h`, `obj.h = func…` is `obj.h`; an index, array element, call argument or a branch of
`if … then … else` ends the path, none is `anonymous@q.kvn:3:9` — and shown by it: `format(f)` is `"<compiled-function:f/2>"`, a wrong
count raises `(f) expected (x, y), got (int)` — the types of the arguments passed. Every callable is of type [`function`](reference/types/function.md).

## Placeholder syntax (`_`)

```go
add := func(a, b, c) { return a + b + c }
add(1, _, 3)          // same as: x => add(1, x, 3)
_(2, 5)                // same as: f => f(2, 5) -- '_' can be the callee too
_.name                 // same as: x => x.name
_ + _                  // same as: (x, y) => x + y
arr[_]                 // same as: x => arr[x]
_[?0]; _.?name         // same as: x => x[?0]; x => x.?name -- a soft slot stays soft
_[_, _]; _.(a, b)      // same as: (x, i, j) => x[i, j]; x => x.(a, b)
_@(_); _[_,]           // same as: (x, i) => x@(i); (x, i) => x[i,]
if _ then "yes" else "no"   // same as: x => if x then "yes" else "no"

foo(1, bar(_, 2))      // '_' binds to the CLOSEST qualifying node -- here bar(_,2), not foo
```

Sugar for the simple, single-application case only -- no aliasing (`foo(_, _)` is always 2 params), no expression
boundaries. Need either? Write the arrow lambda by hand, e.g. `x => foo(x) + bar(x)`. Deliberate, not an
implementation gap: the whole point is that `_` stays mechanical to read at a glance -- see
[full corner-case table](language.md#placeholder-syntax-_).

```go
_._                 // same as: x => x._  -- '_' is a legal FIELD NAME, receiver is the placeholder
_._(_, _)           // same as: (a, b, c) => a._(b, c) -- method/field NAME is never a placeholder target
[1, _, 3]           // compile error -- '_' inside a composite literal is not a placeholder position at all
```

## Defer / errors / recover

```go
open_and_use := func(path) {
    f := fs.open(path)
    defer f.close()               // LIFO order, runs on return / fallthrough / error
    use(f)
}

safe_div := func(a, b) any result {
    defer func() {
        e := recover()              // must be called directly inside the defer literal
        if e != undefined {
            result = error({op: "safe_div", cause: e.value()})
        }
    }()
    result = a / b                 // may raise on b == 0
}

r := safe_div(10, 0)
if r is error { io.print("failed:", r.value()) }

// e.kind()            -- "division_by_zero", ... / "user" for raise / "requirement" for require
// e.is_runtime()      -- category: raised by a builtin, member or module
// e.is_user()         -- category: the script's own error(...) / raise(...)
// e.is_requirement()  -- category: the script's own require(...)
// e.value()           -- the payload
// (no is_fatal / is_system: fatal errors never reach a script; the host reads RuntimeError.Fatal)

raise("boom")          // == raise(error("boom")); unwinds until a recover() catches it
error({code: 42})       // build an error value directly (doesn't unwind)

require(cond, payload)  // input check: undefined when cond is true, else raises kind "requirement"
                        // carrying payload untouched -- the script's opening lines
require(amount > 0d, {field: "amount", reason: "must be positive"})

// defer works at the top level of a script too: runs at script end (LIFO), runs when an error
// escapes the body, and a recover() there ends the script normally. Fatal errors skip them.
status := "ok"
defer func() {
    e := recover()
    if e != undefined { status = "failed: " + e.kind() }
}()
```

Common runtime error kinds (from `e.kind()` / error messages, full list in [language reference](language.md#errors-and-diagnostics)):

| Kind | Means |
| ---- | ----- |
| `invalid_binary_operator` | operator not supported for the given types |
| `wrong_num_arguments` | call arg count doesn't match the function; a compile error for a builtin, a builtin module's function or a member of a known type (`len()`, `math.hypot(1)`, `"a".pad_start()`) |
| `not_callable` | tried to call a non-function value |
| `unresolved reference` | variable not declared |
| `'x' is not declared` | `=`, `?=`, `+=`, `++` on a name no scope declares (compile error) — declare it: `x := …` |
| `redeclared` | `:=` used on an already-declared name in the same scope |
| `index_out_of_bounds` | out-of-range array/string/bytes index; a strict slice bound out of range or against the step |
| `not_found` | a selection with no answer: `[].first()`, `[1].index(5)`, `first_if` nothing passes — pass the default |
| `not_sliceable` | a slice of a value without positions, or a zero step |
| `not_assignable` | type doesn't support assignment via indexing/field access |
| `not_resizable` | a twin that can change the length, on a view: `xs.slice_view(0, 2).push_in_place(9)` — materialize: `array(v)` |
| `requirement` | a `require(cond, payload)` whose condition was falsy |
| `division_by_zero` | `/` or `%` with a zero divisor |

Errors come with a hint — what to write instead — on the line after the error (CLI; `--no-hints` turns it off; in
colour on a terminal, `--color never` or `NO_COLOR` for plain text; the host reads `RuntimeError.Hint()`, a script
never sees it):

```text
Runtime Error: invalid_method: type string has no method uper
	hint: did you mean upper?
```

## Modules

```go
// math_utils.kvn
export square := func(x) { return x * x }
export type size = int | float
cube := x => x * x * x
export cube                         // a name declared above

// main.kvn
m := import("math_utils")           // a module name: a namespace, not a value (also module m = import(…))
m.square(4)                         // 16
m.size s = 2.5                      // an exported type, through the module name
square, cube := import("math_utils")
c := import("math_utils").cube
sq, cu := m.(square, cube)          // the name form
r := m@("square", "cube")           // a record of the named exports -- the way to pass them on
f(m); x := m; m == n; len(m)        // compile errors: module 'm' used outside a read
m["square"]; m.?square; m = 1       // compile errors: no names computed at run time, no soft reads, no stores
m.sqare(2)                          // compile error: module 'math_utils' has no member 'sqare' (did you mean square?)
```

A module is no function (`import("m")(x)` is a compile error); `export` is written at the top level, and has no
effect in the main script, so a module file also runs on its own.

A source module is named by its path from the module root, without the extension: `import("rules/vat")` is
`rules/vat.kvn` from anywhere. `./x`, `../x`, `/x`, `a//b` and `import("vat.kvn")` are compile errors; so is a name
that is a builtin module's and a file's (`math.kvn`). The host mounts the module sources (`Script.MountModules(prefix,
fsys)`, `fstest.MapFS` or `os.OpenRoot(dir).FS()`); the CLI mounts the script's directory, plus `--mount prefix=dir`.

A module initialises once per run, at its first import (every later import is the same module; a top-level raise
leaves it uninitialised, and the next import runs it again), and holds nothing that changes: when its top-level code
ends, everything its scope reaches is frozen, the variables its closures captured included (a `rand.generator` kept
there draws while the module initialises, then raises `not_mutable`). In a module, `count += 1`
inside a function (`count` declared outside every function) and a world call at the top level (`io.print("x")`, or
`p := io.print; p("x")`) are compile errors; any other world call while it initialises raises `module_not_allowed`. Import cycles are compile
errors (hint: move the shared names into a third module). None of this applies to the main script.

Builtin modules: `io`, `math`, `os`, `fs`, `exec`, `path`, `regex`, `clock`, `json`, `base64`, `hex`, `rand`, `fin`, `uuid`,
`calendar`.

```go
io := import("io");       io.print("sum:", 20 + 22); io.write("no newline"); line := io.read_line(undefined)  // undefined at end of input
math := import("math");   math.hypot(3, 4)  // sqrt, cbrt, pow, ln, round(n, mode) are float members: 144.0.sqrt(); an int has pow: 2.pow(10)
re := import("regex");    regex(f"^{re.escape(s)}$"); re.date.match_all(text)  // bound as re: regex(s) stays the conversion
json := import("json");   json.encode({a: 1}); json.encode(v, 2)  // compact / indented (0…255); json.decode(s): one value, strict
clock := import("clock"); clock.now()  // durations are int members: 30.seconds(), d.in_hours(), "1h".nanoseconds()
rand := import("rand");   g := rand.generator(1); g.draw_int(1, 7); [1, 2, 3].shuffle(g)  // os.rand_generator(): entropy
fs := import("fs");       fs.read_file("./data.txt")  // fs.open/create answer an fs.file
exec := import("exec");   exec.exec("echo", "hi").output()
path := import("path");   path.join("a", "b.txt")
fin := import("fin");     fin.payment(0.005d, 60, 25000, 0, fin.timing.arrears, 2, rounding.half_even)  // -483.32
calendar := import("calendar"); calendar.per_year(calendar.frequency.monthly)   // 12; month, weekday, frequency, month_step
v7, v8 := import("uuid"); v7(rand.generator(1), clock.now())   // v1/v4/v6/v7 take a generator; os.uuid_v4()/os.uuid_v7(): CSPRNG
```

`fin` money/rates are `decimal|int` (a float or text raises: `decimal(s)`), counts an `int`, dates a `date` (`date(s)` for text), every rounding is the trailing `(scale, mode)` with `mode` a
`rounding` element, options are fin's enums — `fin.timing.arrears`/`advance`, `fin.banding.whole`/`marginal`, `fin.day_count.act_365`, … (an element only, never its name as
text) — and `npv`'s first flow is at t = 0 (undiscounted, unlike a spreadsheet). Interest over a period takes an exact year fraction: `fin.accrue_simple(p, rate,
fin.year_fraction_between(start, end, fin.day_count.act_365), 2, rounding.half_even)`; a stored market name is read with `fin.parse_day_count("ACT/365F")`
and written with `fin.day_count_name(c)`. Product tables are built once from their text form:
`fin.tiered_rates("0:0.005, 1000:0.007").charge(15000, fin.banding.marginal, 2, rounding.half_even)`.

## Strings, f-strings & format

```go
"hello" + " " + "world"          // concatenation
// no printf verbs ("Hi %s" is just text) -- use f-strings or format() instead

name := "world"; n := 42
f"hello, {name}! n={n:5d}"       // f-string: compiled once, evaluated at each run
f"{{literal braces}}"            // '{{' / '}}' escape to a literal brace
f"{\"a\" + 'b'}"                 // "ab" -- inside {…} write the expression as outside, only " as \"
f"{b'\xff':q}"                   // "b'\xff'" -- byte q: a byte literal; byte c: the octet itself

format("hello {x} from {y}!", {x: "Kavun", y: "Kherson"})   // runtime template, same {…} syntax
format("pi = {x:.3f}", {x: 3.14159})                         // "pi = 3.142"
(42).format(">5")                // "   42" -- the spec is text: string, runes, bytes, rune or byte; (42).format(5) raises
```

Text members (`string`, `runes`, `bytes`) — an argument is a symbol or a piece of text:

```go
" a b ".trim(); " a b ".split()     // "a b"; ["a", "b"] -- the defaults: whitespace and NUL
"a,b;c".split(',', ';')            // ["a", "b", "c"] -- several separators are a set
"a-b_c".split_if(c => c == '-' || c == '_')   // ["a", "b", "c"]
"k=v=w".split_once("=")            // ["k", "=", "v=w"] -- always three parts: a, sep, b := s.split_once("=")
"kv".split_once("=")               // ["kv", undefined, undefined] -- the miss; split_once_if(fn) takes a test
"banana".remove('a'); "banana".remove("an")   // "bnn"; "ba" -- a symbol or a piece of text
"banana".separate('a')             // ["aaa", "bnn"] -- [passing, rest]
" a\tb ".remove_if(c => c.is_space())   // "ab" -- rune/byte is_space(); NUL is not a space
"xyabyx".trim('x', 'y')            // "ab" -- the trim set and contains_only take one symbol per argument
"2024".contains_only("0123456789".array()...)  // true -- a set held in a value is spread at the call
"abc".contains(["a"])              // Runtime Error -- a member never unpacks a collection
```

Format spec (after `:`) — `[[fill]align][sign][width][,|_][.precision][~|!][verb]`:

```go
f"{n:5d}"     // width 5, decimal
f"{n:05d}"    // zero-padded
f"{n:+d}"     // force sign
f"{x:.2f}"    // 2 decimal places
f"{n:,d}"     // thousands grouping
f"{s:>10}"    // right-align in width 10
```

## Collections cheat sheet

```go
len(x); copy(x); is_true(x); is_view(x)   // is_view: is THIS header borrowing another's body?
min(3, 1, 2); max(3, 1, 2)  // 1; 3 -- two or more ARGUMENTS are compared; min() raises
min(a); max(a)              // ONE argument is a sequence: a.min(), a.max(); empty raises (a.min(default) answers one)
min(a...); min(x, a...)     // a call that spreads always compares values: min([[3, 1]]...) is [3, 1]

// array
a := [3, 1, 2]
a.sort()                           // [1, 2, 3]; a.sort_in_place() is the mutating twin (answers the receiver); every sort is STABLE
a.rsort()                          // [3, 2, 1] -- descending, stable (not sort().reverse())
a.map(x => x * 2)                  // [6, 2, 4] (1:1); a.flat_map(x => [x, x]) concatenates
a.reduce(0, (acc, v) => acc + v)   // 6
// the match family: a VALUE form (values to look for; several arguments = a set) and an _if form (one test)
a.keep(1, 2); a.keep_if(x => x > 1)       // [1, 2]; [3, 2] -- remove / remove_if are the drop side
a.keep(x => x > 1)                 // Runtime Error -- a function is never a value to match: use keep_if
a.contains(2); a.count(2, 3); a.contains_only(1, 2, 3)   // true; 2; true -- value forms REQUIRE an argument
a.contains_if(fn); a.count_if(fn); a.contains_only_if(fn)   // contains_if == any, contains_only_if == all
a.any(fn); a.all(fn); a.none(fn)   // quantifiers take a test only; on [] they answer false, true, true
a.index(2); a.index_if(fn); a.index_last(2); a.index_last_if(fn)   // a miss RAISES not_found (never -1) unless a default:
                                                                    // a.index(9, -1); ask first with 9 in a / contains_if
a.first_if(x => x > 1); a.last_if(fn)   // 3; 2 -- the element; a miss RAISES unless a default: a.first_if(fn, 0)
a.take_while(x => x > 1); a.drop_while(x => x > 1)   // [3]; [1, 2]
a.separate(1); a.separate_if(x => x > 1)   // [[1], [3, 2]]; [[3, 2], [1]] -- [passing, rest]
a.replace(1, 9); a.replace_if(x => x > 2, 0)   // [3, 9, 2]; [0, 1, 2]
a.reverse(); a.dedup(); a.unique(); a.flatten(); a.chunk(2)
a.sum(); a.avg(); a.min(); a.max(); a.first(); a.last()   // aggregation; an EMPTY receiver RAISES --
                                                          // pass the trailing default to answer instead: a.first(0)
a.max(x => -x)              // Runtime Error -- a function is never the default: a.max_by(fn), a.first_if(fn),
                            //   a.map(fn).sum() -- the hint names the form
a.push([4, 5])              // [3, 1, 2, [4, 5]] -- push adds ELEMENTS: one per argument, an array included
a.concat([4, 5])            // [3, 1, 2, 4, 5] -- concat (and +) joins SEQUENCES: every argument an array
a.push_first(0); a.concat_first([0])   // front forms; arguments stay in order
a.insert(1, 9)              // element insert at a position (raises out of range); a.splice(i, del, ...) edits
a.trim(); a.trim(undefined, 0)   // the default set is undefined alone (0 is data) / your own element set
a.trim_if(fn); a.trim_start_if(fn); a.trim_end(0)   // test forms; trim_start / trim_end for one end
a.has_prefix([3, 1]); a.remove_prefix([3, 1]); a.pad_end(5)   // prefix/suffix take ARRAYS: a.has_prefix(3) raises
a.slice(1, 3)               // strict, as a[1:3]; a.slice_view(1, 3)/a.chunk_view(2) share storage (is_view(x) tells)
// a view is a fixed window: a twin that can change its length raises not_resizable (sort_in_place etc. write
//   through); materialize with array(v); the source keeps its length while its views are in use (unchecked)
a.cut(1, 1)                 // [[3], [1], [2]] -- k widths, k+1 pieces (what remains last); a width past the end raises
a.cut_exact(2, 1)           // [[3, 1], [2]] -- exactly k pieces; raises unless the widths cover a (string/bytes/runes too)
a.copy_shallow(); a.freeze(); a.freeze_shallow()
// every mutating member has the _in_place suffix and raises kind "not_mutable" on a frozen receiver
// with an _in_place twin: keep_if remove_if trim_if trim_start_if trim_end_if replace_if, concat concat_first,
//   rsort, sort_by rsort_by sort_with unique_by dedup_by
// no twin: count_if contains_if contains_only_if index_if index_last_if first_if last_if, any all none,
//   separate separate_if, take_while drop_while, split split_if split_once split_once_if split_lines,
//   min_by max_by, group_by count_by

// order and grouping by a function: the answer is made of the ORIGINAL elements (array only)
rs := [{n: "b", v: 2}, {n: "a", v: 1}, {n: "c", v: 2}]
rs.sort_by(r => r.v); rs.rsort_by(r => r.v, r => r.n)   // stable; later functions break ties
rs.sort_with((x, y) => x.v > y.v)   // comparator: true when x goes first; a non-bool result raises
rs.min_by(r => r.v); rs.max_by(r => r.v)   // the element ({n: "a", …}; the first of a tie: {n: "b", …})
[1, 2, 3, 4].unique_by(x => x % 2)   // [1, 2]; dedup_by(fn) drops neighbors with equal results
[1, 2, 3, 4].group_by(x => if x % 2 == 0 then "even" else "odd")   // dict({"even": [2, 4], "odd": [1, 3]})
["a", "bb", "c"].count_by(s => string(s.len()))   // dict({"1": 2, "2": 1}) -- a key is text; s.len() alone raises

// dict / record
r := {a: 1, b: 2}           // record: dot access, fields only, NO member functions (free builtins serve it)
d := dict({a: 1, b: 2})     // dict: index access d["a"]; a dict is a set of KEYS with attached values
d.keys(); d.values()        // key order on a map is LEXICAL everywhere -- iteration, members, render, encode
keys(r); values(r)          // the free forms: a record's keys / values (sorted); keys(d) is d.keys()
d.keep_if((k, v) => v > 1)  // a test gets the KEY, or (key, value) when it does not accept one argument
d.remove("a", "b")          // value forms take KEYS (a set); d.remove_in_place(...) mutates
d.index_if((k, v) => v > 1) // "b" -- a dict's locator is the test form only
d.merge(dict({c: 3}))       // the whole add side (variadic, last wins); merge_in_place mutates
d.map((k, v) => v * 10)     // transforms the ATTACHMENT, keys fixed
remove(r, "a")              // free forms serve record: len/copy/freeze/format/is_true/remove/is_view
for k in d { }              // yields KEYS in lexical order (dict and record alike); for _, v in d for values

// callbacks take the forms `for` takes, the FEWEST the callable accepts (map, for_each, the _if tests,
// the quantifiers, the _by functions): the element (dict: the key) if it accepts 1 argument, else
// (index, element) (dict: (key, value)); reduce: (acc, element), else (acc, index, element);
// sort_with: (a, b). func(x, ...rest) gets the element.
rows.map(min); ["1", "2"].map(int); ["a", "z"].keep_if("abc".contains)   // builtins and bound members are callbacks too
a.map((i, x) => x * i)      // a lambda is the one way to pick another form, reorder, fix or drop arguments
// for_each makes a FULL pass, ignores the callback's return, and returns the receiver
```

## Value constructors / conversions

```go
int("42")           // 42
int("bad")          // Runtime Error -- a failed conversion RAISES, never a silent undefined
"bad".int(0)         // 0             -- the MEMBER form's trailing default is the explicit opt-out (free form takes none)
decimal("bad")       // Runtime Error -- parse always raises on invalid input, for every type
array(0, 3)          // [0, 0, 0]     -- T(x, count): n copies of x, kept whole (array/string/bytes/runes only)
dict([["a", 1]])     // dict({"a": 1}) -- the entries reading: each element is exactly [key, value]; a key is text
dict([[1, "x"]])     // Runtime Error -- a number is no key: [string(k), v]
array(a)             // a NEW array   -- T(x) on an x of type T constructs: shallow copy, always mutable
a.array()            // a NEW array   -- ... and so does the member spelling; NO conversion ever aliases
5.array()            // [5]           -- array() is universal: a value without elements is one element
'є'.bytes()          // bytes([209, 148]) -- a rune's UTF-8 octets (an escape rune: its one octet); b'A'.bytes() is bytes([65])
bytes(b"ab")         // bytes([97,98]) -- so this is how a constant literal becomes a writable buffer
(5).int(0)           // 5             -- a same-type default is unreachable but accepted (every builtin type: a T or undefined)
"2026-08-29".time()  // the canonical grammar, = time(s); every conversion member is x.T([default])
"29/08/2026".parse_date("%d/%m/%Y")   // a layout is its own member: parse_time / parse_date(layout[, default])
d.record_view()      // shares d's map -- the `_view` family is the ONLY shared storage (is_view(x) tells)
```

Literals come in two kinds: `"..."`, `u"..."`, `b"..."` and the scalars are **compile-time constants**, one
shared immutable value (`type_name(b"ab")` is `"immutable-bytes"`); `[...]` and `{...}` hold expressions, so
they are **built at run time** — a fresh, mutable body per evaluation. `bytes`/`runes` are mutable *types*:
only their literal form is constant.

`bool`, `byte`, `rune`, `int`, `float`, `decimal`, `time`, `date`, `uuid`, `regex`, `string`, `runes`, `bytes`,
`array`, `dict` are all callable as top-level conversion functions: `T(x)` calls `x.T([default])`, so the two spellings agree wherever that
member exists (a type without it raises; `record` has no members and converts through the free forms only); see
[the builtins](reference/builtins.md) for the full 0-arg/1-arg/count rules and per-type outliers.

An `int` next to a `time` means two different things, decided by position — **operator: a duration in
nanoseconds; conversion: a unix timestamp**. There is no `time` vs `int` ordering or equality; convert first.

```go
t + 1000000000        // +1 second   -- operator position: nanoseconds
t2 - t                // nanoseconds between the two instants
time(1704067200)      // conversion position: unix SECONDS
(1704067200123).time_ms()          // ... milliseconds (JS Date.now(), Java currentTimeMillis())
time(1704067200.5)                 // ... sec.frac -- float is lossy sub-second
time(1704067200.123456789d)        // ... sec.frac -- decimal is exact to nanoseconds
time(253402300800)                 // Runtime Error: conversion -- years 1..9999 only; t + n past them: invalid_value
t.unix() / t.unix_ms() / t.unix_micro() / t.unix_nano()   // out, same four encodings
t.unix_nano().time_nano() == t     // true -- the only pair that round-trips sub-second exactly
t < 1704067200        // Runtime Error: invalid_binary_operator -- which role would the int be?
t < time(1704067200)  // say it explicitly instead
```

Text → `time` is strict: `t"…"` / `time(s)` read only `YYYY-MM-DD[(T| )HH:MM[:SS[.f]]][Z|±HH:MM]`; any other shape
names its layout — `time(s, layout)`, `s.parse_time(layout[, default])` (`s.time([default])` is `time(s)`).
Calendar moves keep the wall clock and state the end-of-month rule; a wall clock a DST gap skips or an overlap
repeats raises.

```go
time("2026-08-29 15:04")                     // canonical grammar; "12/01/2026" raises
time("29/08/2026", "%d/%m/%Y")               // free form: 2nd argument is the layout
"29/08/2026".parse_time("%d/%m/%Y", undefined)   // member: layout, then default; s.time() reads the canonical grammar
time("1700000000", "unix")                   // a digit string names its unit
time({year: 2026, month: 3, day: 29, hour: 15, zone: "Europe/Kyiv"})   // wall clock in a zone; day: 32 raises
t.in_zone("Asia/Tokyo")                      // same instant, other view ("Local" is not a zone)
t.add_days(1)  t.add_months(1, cal.month_step.clamp)  t.add_years(1, cal.month_step.keep_month_end)   // eom rule required
t.is_leap_year()  t.days_in_month()  d"2027-02-01".days_in_month()   // facts: members
time()                                       // 1970-01-01T00:00:00Z -- the zero value, falsy
```

A `date` is a civil day: an int OPERAND is days, an int in CONVERSION is epoch days; it never orders against
`time` or `int`. Moving to or from `time` names the zone.

```go
d"2026-01-31" + 1                            // d"2026-02-01" -- days
d"2026-03-01" - d"2026-02-01"                // 28
d"2026-01-31".add_months(1, cal.month_step.clamp)   // d"2026-02-28" -- eom rule required (cal := import("calendar"))
d"2026-05-31".months_since(d"2026-01-31", cal.month_step.clamp)   // [4, 0]
d"2026-12-19".weekday()  d.month()  d.weekday_name()   // calendar.weekday.saturday, calendar.month.december, "Saturday"
date("31/01/2026", "%d/%m/%Y")               // layouts as for time, date directives only
t"2026-03-31T23:30:00Z".date_in("Europe/Kyiv")   // d"2026-04-01" -- which day depends on the zone
d"2026-01-31".time()  d"2026-01-31".time_in("Europe/Kyiv")   // midnight UTC / start of day in a zone
(20484).date()  d"2026-01-31".int()          // epoch days, both ways
```

A `uuid` (RFC 9562) is 16 octets: text parses, `bytes` are the raw octets, it equals and orders only against a
uuid (octet order: creation order for v6/v7). New ones come from the `uuid` module (pure: a `rand.generator` and a
`time` are arguments) or from `os.uuid_v4()` / `os.uuid_v7()` (CSPRNG, the current time; needs the `os` grant).

```go
u := uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"   // literal: bad text is a compile error
uuid("{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}")    // also urn:uuid:… and 32 bare hex digits; "x".uuid(undefined)
uuid(u.bytes()) == u                              // true -- bytes are the 16 octets, never text
u.string()  u.version()  u.time()                 // canonical lowercase / 1 / 1997-02-03T17:43:12.216875Z (v1, v6, v7)
f"{u:X#hex}"                                      // "F81D4FAE7DEC11D0A76500A0C91E6BF6" -- also #urn, #braces
v7, v8, namespace_dns := import("uuid")
v7(import("rand").generator(1), t"2026-01-02T03:04:05Z")   // seeded: reproducible, so predictable
v8(namespace_dns, "www.example.com")              // uuid("5c146b14-3c52-8afd-938a-375d0df1fbf6") -- name-based, SHA-256
import("os").uuid_v7()                            // carries its creation time: use uuid_v4() where that is sensitive
```

A `regex` is a compiled RE2 pattern (linear-time matching; no backreferences, no lookaround; flags inline, `(?i)`).
It equals another regex with the same source. Results follow the subject: pieces in its text type (string / runes /
bytes), positions in its own indices (symbols, runes, octets). Matching decodes UTF-8 on every subject; `\w \d \s \b`
are ASCII, `\pL` and `(?i)` are Unicode.

```go
p := re"([a-z]+)([0-9]+)"                         // literal: raw, compiled by the compiler; a bad pattern is a parse error
q := regex(prefix + "[0-9]+")                     // built at run time: a bad pattern raises conversion; "(".regex(undefined)
p.has_match("ab12")  p.is_full_match("ab12")      // true true
m := p.match_first("-- ab12")                     // {text, begin, end, groups, names}, frozen; a miss raises not_found
m.begin  m.groups[1].text                         // 3 "ab" -- groups[0] is the whole match; named groups in m.names
p.match_first("--", undefined)                    // undefined -- the default; match_full(s[, default]): the whole text
p.match_all("ab12 cd34").map(m => m.text)         // ["ab12", "cd34"] -- [] when none; match_all(s, count)
p.replace("ab12 cd34", "$2$1")                    // "12ab 34cd" -- $1, ${name}; replace(u"…", …) answers runes
re",\s*".split("a, b,c")                          // ["a", "b", "c"] -- split(s, count); re"say \"hi\"": \" stays in
re"b".match_first("éb").begin                     // 1 -- a symbol index; on bytes("éb") it is 2, an octet offset
re := import("regex")                             // the helpers, bound as re: re"…" is unaffected (as regex it would shadow regex(s))
re.escape("v1.2+")                                // "v1\\.2\\+" -- regex(f"^{re.escape(s)}$") matches exactly s
re.int  re.number  re.date  re.time  re.uuid      // patterns of the text int(s), float(s)/decimal(s), date(s), … read
re.date.match_all("2026-01-31, 2026-02-28").len() // 2 -- unanchored, no \b; is_full_match(s) asks for the whole text
```

## Decimal money math

Compute wide, round once at the boundary. A rounding mode is an element of the builtin enum `rounding`, with
Python's names: `ceiling` `floor` `down` (toward zero) `up` (away from zero) `half_down` `half_up` `half_even`.
A mode's name as a string is refused; text from configuration converts with `rounding(s)`.

```go
rule := rounding.half_even               // rounding(config.mode) when the name is read at run time
(2.345d).round(2, rule)                  // 2.34d  -- EXACTLY n places: (1.5d).round(2, rule) is 1.50d
(2.345d).round_half_up(2)                // 2.35d  -- the fixed-mode twin: round_<mode>(n)
(1234.5d).round(-2, rule)                // 1200d  -- negative n: tens, hundreds, ...
(1.55d).rescale(1)                       // Runtime Error -- rescale never changes the value; it pads or drops zeros
(10d).div_round(4, 2, rule)              // 2.50d  -- every (scale, mode) member ends in _round, one rounding each
(1000d).mul_div_round(31, 365, 2, rule)  // 84.93d -- x*b/c, e.g. a day count
(100.00d).mul_percent_round(7.5d, 2, rule)   // 7.50d
(2.37d).round_to_multiple(0.05d, rounding.half_up)  // 2.35d -- cash rounding
(1000.00d).allocate_equal(7, 2)          // 5 x 142.86d, 2 x 142.85d -- shares sum to EXACTLY the amount
(1000.00d).allocate_equal_residual(7, 2, -1, rounding.half_up)  // 6 x 142.86d, then 142.84d -- the last share absorbs it
q, r := (-7.5d).quo_rem(2)               // -3d, -1.5d -- truncated toward zero
```

## Naming conventions (for the code you write)

```go
snake_case                        // all member names
len(); is_empty(); has_prefix()   // is_/has_ prefixes for booleans
sort() / sort_in_place()          // non-mutating default; the _in_place twin mutates and returns the receiver
push_first; index_last; trim_start; pad_end   // qualifiers are SUFFIXES; ends are start/end, never left/right
trim_start_if_in_place; rsort_by  // order: operation + variant, then _if / _by / _with, then _in_place
upper(), string(), array()        // no to_ prefix: the receiver already says what converts
```

## Gotchas

```go
rows.concat(row)                // joins the row's CELLS -- one element is rows.push(row); rows + [row] joins it whole
r := {a: 1}; d := dict({a: 1})
r.a                             // 1             -- record: '.' is field access
d.a                             // Runtime Error -- dict: '.' is reserved for methods, use d["a"]
a := [1, 2]; b := a             // b aliases a (array is a reference type)
b[0] = 9                        // a[0] is now 9 too -- use copy(a) for an independent array
for k in dict({a: 1}) { }      // k is the KEY -- a map's element is its key; use for _, v for values
"ім'я".len()                    // 4 -- symbols, not bytes; but symbols are code points, not grapheme clusters
bytes([97,255]).string().bytes() // bytes([97,255]) -- byte<->text conversion is TOTAL and lossless: an octet
                                //   that is not a symbol becomes its escape (U+DC80..DCFF); is_utf8() finds it
'\udcff'; u"\udcff"             // the escape for 0xFF, spelled in a rune/runes literal; a string writes "\xff"
r.zz.b.c                        // Runtime Error -- key_not_found at r.zz: a missing part raises; r.?zz.?b.?c is undefined
x := 0; x ?= 5                  // x stays 0 -- ?= tests for undefined, not falsiness (0, "", false are values)
[3, undefined].sum()            // Runtime Error -- sum adds, and + needs a value; xs.remove(undefined).sum()
(-2.5d).round_down(0)           // -2d -- "down" is toward ZERO (Python's ROUND_DOWN); toward -inf is round_floor
"ab".repeat(true); "ab".repeat(byte(2))  // "ab"; "abab" -- a parameter converts PER TYPE only (stdlib.md): bool 0/1, byte
"ab".repeat("2"); "ab".repeat(2.0); math.sin(1.5d)  // raise -- write int(s), int(f), x.float(); dates take date(s)
```

## Quick syntax index

| Want to...                | Syntax |
| -------------------------- | ------ |
| Declare a variable         | `x := 1` / `any x = 1` (`x = 1` assigns a declared `x`) |
| Declare a typed variable   | `int x = 1` / `int ?x` (may be `undefined`) / `int \| string id = v` |
| Name a type expression     | `type number = int \| float` then `number x = 1` |
| Declare an enum            | `type status = enum { pending, shipped }` then `status s = status.pending` |
| Use a module's enum        | `cal := import("calendar")` then `calendar.month m = cal.month.may` |
| Force a new local (shadow) | `if x := ...; ... { }` |
| Swap two variables         | `a, b = b, a` |
| Unpack an array            | `a, b := [1, 2]` / `a, ...rest := xs` / `a, ?b := xs` |
| Split a fixed-width text   | `y, m, d := s.cut_exact(4, 2, 2)` / with a tail: `head, rest := s.cut(4)` |
| Unpack module members      | `hypot, pi := import("math")` / one: `hypot := import("math").hypot` |
| Loop N times                | `for i := 0; i < n; i++ { }` or `for v in 0..n { }` |
| Loop over a collection      | `for v in c { }` / `for k, v in c { }` |
| Choose a value              | `if c then a else b` / `if c then a else if d then b else e` |
| Read a part that may be missing | `d[?"k"]` / `r.?name` (`undefined` on a miss) |
| Default a missing value     | `x ?= v` / `d["k"] ?= v` / `r.k ?= v` |
| A value or a fallback       | `x ?? v` / `d[?"k"] ?? v` / `r.?k ?? v` |
| Anonymous function          | `x => x * 2` / `func(x) { return x * 2 }` |
| Partial application (simple)| `foo(1, _, 2)` (same as `x => foo(1, x, 2)`) |
| Ensure cleanup runs          | `defer f.close()` |
| Catch an error               | `defer func() { e := recover(); ... }()` |
| Interpolate a string         | `f"n={n:5d}"` |
| Import a module              | `m := import("name")` |
| Copy a reference type        | `copy(x)` |
| Lock a container immutable   | `freeze(x)` (deep) / `freeze_shallow(x)` (header only) |
| Check a value's type         | `type_name(x)` / `x is int` |
