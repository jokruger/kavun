# Language Reference

Kavun (кавун, watermelon) is a lightweight, high-performance dynamically typed scripting language designed for embedding
in Go. It emphasizes expression-oriented programming with first-class records, arrow-function lambdas, and fluent method
chaining. It runs on a sandbox-able bytecode VM implemented in Go, with a module system supporting explicit exports.
Source files have a `.kvn` extension and content is UTF-8 encoded.

## Builtin types overview

Kavun values are grouped into scalar and container types.

Scalar types:

- [`undefined`](reference/types/undefined.md)
- [`bool`](reference/types/bool.md)
- [`int`](reference/types/int.md)
- [`float`](reference/types/float.md)
- [`decimal`](reference/types/decimal.md)
- [`rune`](reference/types/rune.md)
- [`string`](reference/types/string.md)
- [`runes`](reference/types/runes.md)
- [`bytes`](reference/types/bytes.md)
- [`time`](reference/types/time.md)
- [`date`](reference/types/date.md)
- [`uuid`](reference/types/uuid.md)
- [`error`](reference/types/error.md)

Container types:

- [`array`](reference/types/array.md)
- [`record`](reference/types/record.md)
- [`dict`](reference/types/dict.md)
- [`range`](reference/types/range.md)

Every value in Kavun is shared, not copied, when you assign it to a new name or pass it as a function argument —
the new name and the original refer to the very same value. Mutating that value — through indexed assignment
(`a[0] = x`) or an `_in_place` method — is visible through every name that shares it, including a function's own
parameter name reaching back to the caller's value. Plain `x = ...` is never a mutation, for any type: it always
rebinds the name `x` to a new value, so afterward `x` no longer shares anything with whatever it held before.
Scalars (`int`, `bool`, `string`, ...) simply have no mutating operations at all, so none of this is ever
something you can actually observe for them — from your perspective they behave exactly as if they were copied.

Literal examples:

```go
i = 42
f = 3.14
d = 1.23d
c = 'A'              // rune (Unicode code point, or an octet escape '\udcNN' — see docs/reference/types/string.md)
bc = b'A'            // byte (single-byte literal)
s = "hello"          // string, double-quoted
rs = u"привіт"       // runes (unicode string), u"..." syntax
bs = b"hello"        // bytes, b"..." syntax
ts = t"2024-01-01"   // time, t"..." syntax — the strict grammar of docs/reference/types/time.md; a bad literal is a compile error
ds = d"2024-01-01"   // date, d"YYYY-MM-DD" syntax — a civil day, no clock or zone (docs/reference/types/date.md)
id = uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"   // uuid, uuid"..." syntax — the text uuid(s) reads (docs/reference/types/uuid.md); a bad literal is a compile error
r = `raw string`     // raw string, backtick-quoted
raw_re = r"\d+\w*"   // raw string (no escape processing), r"..." syntax
fs = f"x={i:5d}"     // f-string (interpolated), f"..." syntax
b = true
u = undefined
```

The quoted literals share one escape set (`\n`, `\t`, `\r`, `\\`, `\xNN`, octal `\NNN`, `\uNNNN`, `\UNNNNNNNN`; a quote
is escaped by its own delimiter). A [surrogate](reference/types/string.md#undecodable-octets) code point is refused
in every literal, with one exception: an octet escape rune U+DC80–U+DCFF is spelled `\udcNN` (or `\U0000DCNN`) in a
rune `'…'` or runes `u"…"` literal. A string `"…"` holds octets, so it writes the octet itself as `\xNN` —
`"\udcff"` is a parse error naming `\xff`. In `u"…"` every other escape writes octets, each run of octets is read as
one text (`u"\xc3\xa9"` is the one symbol `é`, `u"\xff"` is the escape U+DCFF), and a `\udcNN` escape is inserted
between the runs as that rune (`u"\udcc3\udca9"` is two escapes). Raw strings (`r"…"`, backticks) process no
escapes.

See [F-Strings](f_strings.md) and [Format Mini-Language](format_mini_language.md) for the full f-string syntax
(expression interpolation, format specs, escape rules, semantics, and differences from Python's f-strings).
For runtime templating with the same placeholder syntax see the [`format(template, args)` builtin](format_function.md).

### Truthiness and equality

Truthiness:

| Value                  | Truthy?                                            |
| ---------------------- | -------------------------------------------------- |
| `undefined`            | no                                                 |
| `false`                | no                                                 |
| `0` (int)              | no                                                 |
| `0.0` (float)          | no                                                 |
| NaN (float)            | truthiness **raises** — an error state has no truth value |
| `decimal(0)`           | no                                                 |
| `""` (empty string)    | no — empty sequences and containers are falsy      |
| `[]`, `{}`, `dict()`   | no                                                 |
| `range()`              | no — the empty range                               |
| the zero time          | no — `time()`, the unix epoch                      |
| the zero date          | no — `date()`, `1970-01-01`                        |
| the Nil uuid           | no — `uuid()`, all zero octets                     |
| any `error` value      | **yes** — an error without a payload is still an error |
| everything else        | yes                                                |

Truthiness has two spellings — the member `x.is_true()` and the free `is_true(x)` (which also serves `record`,
the one type with no member surface — `r.is_true()` calls a field named `is_true`) — plus the implicit contexts (`if`, `!`, `&&`/`||`).

Equality is coercive across types. `==` tries to convert both sides to a common type, exactly and
commutatively — never approximately, and never with an error, even for unrelated types:

```go
1 == "1"      // true
true == 1     // true
true == 2     // false (bool converts to 0/1)
[1] == ["1"]  // true
array() == 5  // false, not an error -- unrelated types simply aren't equal
```

`uuid` takes no part in the coercion: a uuid equals only a uuid, so `uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6" ==
"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"` is `false` (compare `u.string()`, or parse the text), and it orders only
against another uuid.

Ordering (`< > <= >=`) crosses the same numeric boundaries — `bool`/`byte`/`rune`/`int`/`decimal`/`float`
all order against each other — but stops there: it doesn't cross into text the way equality does
(`byte(1) < "1"` is a runtime error). A `byte` meeting a `rune` is read as text first — `rune(b)`: ASCII as
itself, `0x80`–`0xFF` as the octet's escape `U+DC80`–`U+DCFF` — so `b'\xe9' == 'é'` is false while
`b'\xe9' == 233` and `'é' == 233` are true. Comparisons against `float` are exact, not a lossy
round-trip through `float64`, which matters once numbers get large or have a fractional part with no
exact binary form:

```go
9007199254740993 == float(9007199254740992)  // false -- no silent large-int precision loss
decimal("0.1") == 0.1                         // false -- float 0.1 isn't exactly a tenth
decimal("0.5") == 0.5                         // true  -- 0.5 has an exact binary form
```

Use `type_name(x)` to inspect the actual runtime type.

## Lexical basics

Line comments start with `//`. Block comments use `/* ... */`. Statements are separated by newlines; semicolons are
inserted automatically after identifiers, literals, closing brackets, and keywords like `break`, `continue`, `return`.
A newline before a dot (`.`) is treated as line continuation, not a statement break.

### Numeric literals

Kavun supports several ways to write numeric values:

```go
1         // int
0b1010    // int, binary
0o755     // int, octal
0x1f      // int, hexadecimal

1.0       // float
1f        // float
1.5f      // float
1e3       // float

1d        // decimal
1.23d     // decimal
```

Rules:

- A number without a suffix is an `int` unless it has a fractional part or exponent, in which case it is a `float`.
- After an integer's digits, a `.` followed by a letter starts a **member call**, not a fraction: `30.seconds()`,
  `7.string()` (so `1.e5` is not a float — write `1e5` or `1.0e5`). A `.` followed by a digit, or by nothing, is
  the decimal point (`1.5`, `30.`), and `..` is the range operator (`1..5`).
- The `f` suffix forces a base-10 number to be parsed as `float`.
- The `d` suffix forces a base-10 number to be parsed as `decimal`.
- Prefix forms like `0b`, `0o`, and `0x` are integer literals.
- In hexadecimal literals such as `0x1f`, the `f` is a hex digit, not a float suffix.
- Suffix parsing applies only to base-10 numbers.

### Byte literals

Kavun supports explicit single-byte literals with `b'...'` syntax:

```go
b'A'        // byte(65)
b'\x00'     // byte(0)
b'\n'       // newline byte
```

The content is read the way `b"..."` reads its content — a character contributes its UTF-8 octets, `\xNN` and octal
one octet, `\uNNNN` / `\UNNNNNNNN` the UTF-8 of the code point — and must come to exactly one octet: `b'x'` is
`b"x"[0]` whenever `b"x"` is one octet long. So an ASCII character or escape spells itself, and every other octet is
written `\xNN`: `b'ÿ'` and `b'\u00ff'` are parse errors (each is two octets — write `b'\xff'`), as are empty and
multi-character contents. Hex literals such as `0x41` remain `int` literals.

### Constant literals and constructed literals

Kavun has two kinds of literal, and the difference is visible in one place only: whether the value you get
can be written into.

| literal | kind | value you get |
| --- | --- | --- |
| `1`, `1.5`, `b'A'`, `'x'`, `"text"`, `u"text"`, `b"text"`, `t"…"`, `d"…"`, `uuid"…"` | **constant** | shared, **immutable** |
| `[1, 2]`, `{a: 1}` | **constructed** | fresh, **mutable** |

**A constant literal is fixed at compile time.** Its content is written out in full in the source, so the
compiler can evaluate it once, store it in the bytecode's static pool, and have every evaluation load that one
shared value. That is what makes it immutable: a shared constant that could be written into would not be a
constant — `l[0] = b'X'` inside a loop would rewrite the program's own literal, and the next iteration would
read the edited value. So the text types report themselves accordingly, and writing raises:

```go
type_name(b"ab")            // "immutable-bytes"
type_name(u"ab")            // "immutable-runes"
l := b"abc"
l[0] = b'X'                 // raises: type immutable-bytes does not support assignment ...
```

This is also how these types are normally used. `string`, `bytes` and `runes` are most often *constant text* —
a message, a key, a separator, a magic prefix — and the short `"..."` / `u"..."` / `b"..."` forms exist
precisely for writing that text down. A mutable buffer is the other case, and you say so by constructing one:

```go
m := bytes("abc")           // a constructor builds a new, writable body
m[0] = b'X'                 // bytes([88, 98, 99])
m := bytes(b"abc")          // same, starting from a literal's content
m := b"abc".copy()          // same, spelled as a copy
```

**A constructed literal is built while the program runs.** `[1, 2]` and `{a: 1}` are not fixed text: their
elements are arbitrary expressions — `[f(x), i + 1]` — that can only be evaluated when execution reaches
them. There is nothing to bake into a constant, so the VM builds a fresh body every time the literal is
evaluated. That body belongs to whoever evaluated it, so it is mutable, and two evaluations of the same
literal never share storage:

```go
a := [1, 2]
a[0] = 9                    // fine — [9, 2]
for i in range(0, 3) {
  b := [1, 2]               // a new array each iteration, never the previous one
  b.append_in_place(i)
}
```

The rule is not about which types are mutable — `bytes` and `runes` are fully mutable sequences, and only
`string` and the scalars are immutable as *types*. It is about where the value came from: a compile-time
constant is shared, and anything constructed at run time is yours.

## Variables and scope

Kavun supports three declaration forms:

- `var x` declares `x` in the current scope and initializes it to `undefined`.
- `var x = expr` declares `x` in the current scope and assigns `expr`.
- `x := expr` is shorthand for `var x = expr`.

By default, plain `=` assignment is **smart**:

- If the identifier already exists in current or outer scope, `x = expr` assigns to that variable.
- If it does not exist, `x = expr` declares it in the current scope and assigns `expr`.

Compound assignment operators (`+=`, `-=`, etc.) are always strict and require an existing variable.

You can switch plain `=` to strict mode in the compiler/CLI, where unresolved `x = expr` becomes a compile error.

Redeclaring with `:=` in the same scope is a compile error. Variables declared inside `if`/`for` blocks are local to
that block. Closures capture free variables by reference, so mutations are visible from the outer scope:

```go
counter = func() {
    n = 0
    return func() { n += 1; return n }
}
inc = counter()
inc() // 1
inc() // 2
```

### Parallel assignment

When both sides name the same number (2 or more) of items, `=`/`:=` assigns them positionally — the left-hand side
must be plain identifiers (or `_`); the right-hand side can be any expressions:

```go
a, b := 1, 2          // a=1, b=2
a, b = b, a           // swap: every right-hand expression is evaluated before any left-hand target is stored
a, _, c := 1, 2, 3     // '_' discards a position, same convention as destructuring below
```

A left/right count mismatch (and neither side has exactly one item, which would instead be destructuring — see
below) is a compile-time error, since both counts are known statically.

### Destructuring assignment

When the left-hand side names 2 or more targets and the right-hand side is a single expression, `=`/`:=`
de-structures that value instead of performing an ordinary assignment. A single name (`a = expr`) is always an
ordinary assignment — destructuring syntax adds no new punctuation, it is purely a function of how many names are
on the left and how many expressions are on the right.

```go
a, b, c := [10, 20, 30]     // array unpack: positional - a=10, b=20, c=30
a, b := {a: 1, b: 2, c: 3}  // dict/record unpack: keyed by name - a=1, b=2 ("c" ignored)
cbrt, pi := import("math")  // module unpack: keyed by name - cbrt=math.cbrt, pi=math.pi
```

Destructuring targets must be plain identifiers (or `_`, see below) — selectors and indexed targets
(`a.b, c = ...`) are not supported.

**Array unpack** is positional: the right-hand side must be at least as long as the number of targets, or the
statement fails the same way `arr[i]` fails on an out-of-range index. Extra elements beyond the number of targets
are ignored:

```go
a, b := [1, 2, 3]       // a=1, b=2 - the 3rd element is never accessed
a, b, c := [1, 2]       // runtime error: index_out_of_bounds - there is no element for c
```

**Dict/record unpack** is keyed by name: each target's identifier is looked up as a key in the right-hand side. A
missing key fills the target with `undefined` rather than erroring — the same behavior as indexing a dict/record
with a missing key (`d["missing"]`). Keys present in the value but not named on the left are ignored:

```go
a, b := {a: 1, c: 2}   // a=1, b=undefined - "b" is not a key of the right-hand side
```

**Module unpack** is keyed by name too: each target reads the module member of that name exactly as `m.name` does
(its functions and constants). A name the module does not have **raises**, as `m.name` does (`invalid_selector`).
When the right-hand side is written `import("<name>")` of a builtin module, the names are known when the script is
compiled, so a missing one is a compile error; for any other module value (one held in a variable, say) it is the
runtime raise. The module grant is unchanged — the `import` is what is granted. A source module's import answers
whatever it exports, so a module exporting a dict unpacks as a dict. To take a single member, select it:
`f := import("m").f`.

```go
hypot, pi := import("math")       // hypot=math.hypot, pi=math.pi
cbrt, nope := import("math")      // compile error: module 'math' has no member 'nope'
m := import("math")
cbrt, nope := m                   // runtime error: invalid_selector - module 'math' has no member 'nope'
cbrt := import("math").cbrt       // one name: a plain selector
```

**`_` discards a target.** It is never a real variable — it cannot be read back, and it may appear more than once
in the same statement. Any other repeated name on the left is a compile error. For array unpack, `_` still consumes
a position (and is still subject to the out-of-range check); for dict/record and module unpack, `_` performs no
lookup at all and never requires a corresponding key or member to exist:

```go
a, _, c := [1, 2, 3]     // a=1, c=3 - position 1 is still bounds-checked
a, _ := {a: 1}           // a=1 - no key lookup happens for the "_" position
a, c, c := [1, 2, 3]     // compile error: 'c' used more than once in destructuring assignment
```

This is also why a plain `_ = expr` / `_ := expr` (a single discarded target, not destructuring at all) is a no-op:
the right-hand side is still evaluated for any side effects, but nothing is stored, and `_` can never be read back
afterward.

### Variable scope and shadowing in block initialization

In `if` and `for` statements, plain `=` and `:=` create different scope contexts:

```go
x = 0
y = 0
if x = 10; x > 0 {
    y = 1
} else {
    y = 2
}
// x == 10, y == 1 (= modifies outer x)
```

vs

```go
x = 0
y = 0
if x := 10; x > 0 {
    y = 1
} else {
    y = 2
}
// x == 0, y == 1 (:= declares new local x in if block)
```

In the first example, `x` already exists in outer scope, so `x = 10` modifies that outer variable. In the second
example, `x := 10` declares a new local variable `x` confined to the if block scope. The outer `x` remains unchanged.

#### Headers share scope with their own block

A *header* — a function/lambda's parameter list and named result, an `if`'s init clause, a `for`'s init clause, or a
`for ... in` loop's key/value names — shares **one scope** with the block(s) it introduces. A name declared by a
header cannot be redeclared with `:=` or `var` directly in that block; use `=` to reassign it instead:

```go
if x := 10; x > 5 {
    x = 0      // OK: reassignment
    x := 0     // Compile Error: 'x' redeclared in this block
}

for i := 0; i < 3; i++ {
    i = 0      // OK: reassignment
    i := 0     // Compile Error: 'i' redeclared in this block
}

func(x) {
    x = 0      // OK: reassignment
    x := 0     // Compile Error: 'x' redeclared in this block
}

for k, v in collection {
    k = 0      // OK: reassignment
    k := 0     // Compile Error: 'k' redeclared in this block
}
```

An `if` with both a `then` block and an `else` block shares its header with **both** — reusing the header's name with
`:=` is an error in either one:

```go
if x := 0; x == 0 {
    x := 1     // Compile Error: 'x' redeclared in this block
} else {
    x := 2     // Compile Error: 'x' redeclared in this block
}
```

A block nested **one level deeper** than a header's own block is always a fresh scope, free to reuse the header's
name — whether through an ordinary `:=`, or through its own nested header (a nested `if`/`for`'s own init clause, an
`else if`, or a nested function's own parameter list):

```go
if x := 10; true {
    if true { x := 20 }          // OK: fresh scope one level deeper
    if x := 20; true { y = x }   // OK: the nested if's own init reopens the name
} else if x := 30; true {
    y = x                        // OK: else-if is its own if-statement, not a
}                                 // continuation of the outer one

func(x) {
    if true { x := 99 }          // OK: fresh scope one level deeper
}
```

This only applies to a name a header actually declares. A header is always free to shadow some *other*, unrelated
outer variable of the same name — that's ordinary lexical shadowing, unaffected by the rule above:

```go
x := 1
if x := 2; true {
    x = 10     // reassigns the if-scoped x, not the outer one
}
out = x        // 1: the outer x was never touched
```

### Shadowing and reassigning builtins

Builtin functions (`len`, `copy`, `int`, `string`, etc.) behave like pre-seeded global values: they may be shadowed
in inner scopes via `:=` and reassigned at the top level via `:=` or `=`.

```go
len := func(x) { return 0 }       // top-level: replaces `len` in this script
out := len("anything")             // 0

f := func() {
    len := 10                      // shadows builtin inside this function
    return len
}
g := f()                           // 10
h := len("ab")                     // outer scope still sees the builtin: 2
```

Reassignment is **per-script** and does not affect:

- the original builtin registry inside the VM (a single VM running multiple scripts is unaffected — each script
  compiles against a fresh symbol table);
- imported modules (each module compiles with its own table seeded from the original builtins);
- already-emitted bytecode at earlier call sites in the same script (a reference compiled before the reassignment line
  still resolves to the original builtin).

Compound assignments (`+=`, `-=`, etc.) on a builtin name remain a compile error, since builtins have no addressable
storage to read-modify-write.

One exception: the `low..high` range literal (see [Range literals](#range-literals)) is sugar for `range(...)` but is
not itself a reference to the identifier `range`, so reassigning `range` has no effect on it — only on `range(...)`
written out explicitly.

## Expressions

Kavun has arithmetic, comparison, logical, bitwise, membership, and conditional operators.

```go
x = 10 > 5 ? "yes" : "no"
found = "el" in "hello"      // true - substring check
found2 = 2 in [1, 2, 3]      // true - element check
has_key = "a" in {a: 1}      // true - key check
missing = "z" not in "hello" // true - negated membership check
```

### Operator precedence

From lowest to highest:

| Level | Operators                                 |
| ----- | ----------------------------------------- |
| 1     | `\|\|`                                    |
| 2     | `&&`                                      |
| 3     | `==` `!=` `<` `<=` `>` `>=` `in` `not in` |
| 3.5   | `..` (range literal, see below)           |
| 4     | `+` `-` `\|` `^`                          |
| 5     | `*` `/` `%` `<<` `>>` `&` `&^`            |

Unary operators: `-`, `+`, `!`, `^` (bitwise complement). Ternary `?:` binds looser than all binary operators. The
range literal `..` binds looser than arithmetic but tighter than comparison, so `1..n+1` means `1..(n+1)` and
`1..n < 5` means `(1..n) < 5` (a runtime error, since a range isn't comparable with `<` — wrap the range in `.array()`
or similar first if you need that).

### Complete operator list

| Category                   | Operators                                                  |
| -------------------------- | ---------------------------------------------------------- |
| Arithmetic and bitwise     | `+` `-` `*` `/` `%` `&` `\|` `^` `<<` `>>` `&^`            |
| Comparison and logical     | `==` `!=` `<` `<=` `>` `>=` `&&` `\|\|` `!`                |
| Membership and conditional | `in` `not in` `?:`                                         |
| Range literal               | `..` `..:`                                                 |
| Assignment and declaration | `=` `:=`                                                   |
| Compound assignment        | `+=` `-=` `*=` `/=` `%=` `&=` `\|=` `^=` `<<=` `>>=` `&^=` |
| Increment and decrement    | `++` `--`                                                  |
| Variadic spread in calls   | `...`                                                      |

Text concatenation uses `+` between `string`/`bytes`/`runes` and the `byte`/`rune` scalars — the LEFT operand
(the receiver) decides the result type, and there is no implicit stringification of unrelated types in either
direction:

```go
"value: " + "42"        // "value: 42" -- string + string
"a" + 'b'                // "ab" -- string + rune
"ab" + u"cd"             // "abcd" -- string + runes answers a string (the receiver decides)
u"ab" + "cd"             // u"abcd" -- runes + string answers runes
b'a' + "bc"              // "abc" -- a scalar on the left takes the sequence's type
"value: " + 42          // runtime error -- int keeps its arithmetic reading
1 + "x"                  // runtime error
```

`-` removes every occurrence of the run and accepts exactly what `+` accepts. Arrays share the same shape:
`+` takes append's reading (only an `array` operand spreads — every other value, `range` and the text types
included, is one element), `-` takes remove's. An `array` on the **right** of `+` means `prepend`: a left
operand with no reading of its own hands the operation over, so `3 + [1, 2]` is `[3, 1, 2]`. Only `+` has
that mirror, because only the add side has a front member. `*` is `repeat`'s operator form on the four
buildable sequences (`array`/`string`/`runes`/`bytes`) — `x * n` is `x.repeat(n)`, the right operand being a
**count**, not an element, read exactly as `repeat` reads it (`"ab" * "2"` is `"abab"`, `"ab" * 2.5` raises
`invalid_value`; a type that is no count, or text that does not read as an int, raises `invalid_binary_operator`); there is no reflected `n * x`, and element-wise arithmetic is reserved for a future dotted family
(`.+ .- .* ./`).
`undefined` propagates through every operator; an `error` operand raises. Use `.string()`, an f-string
(`f"value: {42}"`), or `print()`/`format()` to convert explicitly. See
[Type Reference](types.md) for the full cross-type operator map and
[Extending types: operators](extending_types.md) for the dispatch mechanism behind it.

Indexing works on strings, runes, arrays, bytes, and ranges. Slicing works on strings, runes, arrays, and bytes.
Single-element indexing supports negative indices: `[-1]` is the last element, `[-2]` the second from the end, and
so on. Out-of-bounds index access raises `index_out_of_bounds`, naming the index as written (`[1, 2][-5]` reports
`-5`, not the counted-from-the-end position). Two-part slices follow the same rules: negative bounds
count from the end, omitted bounds default to the natural edge, oversized bounds clamp silently, and an inverted slice
returns an empty result. Arrays, strings, runes, and bytes also support three-part slices `start:end:step`: `step` is
optional, can be negative, and cannot be zero; an explicit `undefined` step is an omitted one (`a[::undefined]` is
`a[:]`).

An index, a slice bound and a step are int positions, read the way an int parameter reads its argument (see
[stdlib.md § The parameter decides the role](stdlib.md#the-parameter-decides-the-role)): an `int`, a `byte`, a whole
`float` or `decimal`, int text. A fractional number raises `invalid_value` — never a truncation — and any other type
(`bool`, `rune`, `time`, text that is not an int, …) raises `invalid_index_type` — an operator never raises
`invalid_argument_type`, and its messages name the position (`(index access) index must be a whole number, got
1.5`), never an argument. An omitted bound, or an explicit
`undefined` one, is the natural edge. Assignment `a[i] = x` reads `i` the same way.

```go
a = [1, 2, 3, 4, 5]
a[-1]      // 5
a[10]      // runtime error: index_out_of_bounds: (index access) 10 out of range [0, 5]
a[-7]      // runtime error: index_out_of_bounds: (index access) -7 out of range [0, 5]
a[-1:]     // [5]
a[:100]    // [1,2,3,4,5]
a[:-1]     // [1,2,3,4]
a[-3:-1]   // [3,4]
a[3:1]     // []
a[1:5:2]   // [2,4]
a[::-1]    // [5,4,3,2,1]
a[::undefined] // [1,2,3,4,5] — an undefined step is omitted
a[1.0]     // 2 — a whole number is a position
a["1"]     // 2 — so is int text
a[1.5]     // runtime error: invalid_value (never truncated)
a[true]    // runtime error: invalid_index_type
```

### Range literals

`low..high` and `low..high:step` are syntax sugar for `range(low, high)` / `range(low, high, step)` (see
[`range`](reference/builtins.md#range)) — `step` defaults to whatever the builtin itself defaults to (currently
`1`), not something the syntax hardcodes. `low` and `high` can be any expression, not just literals, and the range
is exclusive of `high`, matching `range()`, Python's `range()`, and Go slice semantics — see
[Range/Slice Bounds](conventions.md#rangeslice-bounds-inclusive-start-exclusive-stop) for why this was a deliberate
choice rather than an inherited default:

```go
1..5           // range(1, 5)      -> 1, 2, 3, 4
5..1           // range(5, 1)      -> 5, 4, 3, 2 (direction is auto-detected)
1..5:2         // range(1, 5, 2)   -> 1, 3
n := 3
1..n+2         // range(1, 5)      -> '..' binds looser than '+', so this is 1..(n+2), not (1..n)+2
```

Inside index brackets, `..` is an alternate spelling of the `:` low/high separator — `arr[low..high]` and
`arr[low:high]` parse to the exact same slice, and both accept the usual omitted bounds (`arr[..3]`, `arr[1..]`).
The step separator is always `:`, in both spellings:

```go
a := [10, 20, 30, 40, 50]
a[1..3]      // same as a[1:3]      -> [20, 30]
a[1..4:2]    // same as a[1:4:2]    -> [20, 40]
a[..3]       // same as a[:3]       -> [10, 20, 30]
```

A bare range literal (outside of brackets) has no container to default a missing bound against, so unlike a slice,
both `low` and `high` are required — `5..` and `..5` on their own are parse errors.

`low..high` is a language construct, not a reference to the identifier `range` — the same way a `b"..."` bytes
literal never references the identifier `byte`. That means reassigning `range` in scope has no effect on it, unlike
writing `range(...)` yourself:

```go
range := func(a, b) { return a + b }
1..5           // still the real range(1, 5) — unaffected by the reassignment above
range(1, 5)    // 6 — calls the reassigned function, like any other shadowed builtin
```

Accessing any field, index, or slice on `undefined` returns `undefined`:

```go
undefined.x         // undefined
undefined[0]        // undefined
undefined[0:1]      // undefined
undefined.a.b.c     // undefined
```

### Placeholder syntax (`_`)

A bare `_` used as a direct operand of a call, method call, field selector, unary/binary operator, index, slice, or
ternary is pure syntax sugar for an arrow lambda: each distinct `_` becomes a fresh parameter (left to right), and
the enclosing node becomes the lambda body.

```go
add := func(a, b, c) { return a + b + c }
w := add(1, _, 3)    // same as: x => add(1, x, 3)
w(10)                // 14

_(2, 5)              // same as: f => f(2, 5) -- '_' can be the callee too
_.name               // same as: x => x.name
_ + _                // same as: (x, y) => x + y
arr[_]               // same as: x => arr[x]
_ ? "yes" : "no"     // same as: x => x ? "yes" : "no"
```

**Scope is exactly the closest qualifying node** — `_` nested inside a deeper qualifying node binds to that inner node
only and never bubbles out:

```go
foo(1, bar(_, 2))    // '_' binds to bar(_, 2), NOT to foo -- equivalent to foo(1, (x => bar(x, 2)))
```

One consequence of that rule, worth knowing rather than working around: `foo(_) + 1` binds `_` to the call
`foo(_)` only, producing `(x => foo(x)) + 1` — an operator applied to a function value, which fails at runtime.
If you want the whole arithmetic expression to be the lambda body, write it by hand: `x => foo(x) + 1`.

#### Design principle: simplicity over reach

This is deliberately a sugar for the **simple, single-application case only** — it has no notion of expression
boundaries, and every `_` is a distinct parameter (no aliasing: `foo(_, _)` is always a 2-arg function, never "the
same value twice"). For anything that needs an explicit boundary, reuses a value, or spans more than one
call/operator, write the arrow lambda directly — that's what it's for; `_` only elides the cases where writing
`x => ...x...` by hand would be pure ceremony.

This is a considered trade-off, not an accident of the implementation: every extension to *where* `_` is
recognized was evaluated against "does the reader still know what this means without mentally re-running the
desugaring rule?" A placeholder that could reach outward through parentheses, into composite literals, or stand in
for a method/field *name* would each individually still be mechanical to define — but stacked together they turn
`_` from "obviously an elided lambda parameter" into a second, silent expression-rewriting language layered on top
of the visible one, which is exactly the kind of implicit, hard-to-statically-read code Kavun's non-expert-
readability and auditability goals (see [purpose & conventions](conventions.md)) are meant to rule out. Each
boundary below exists for that reason, not because it was hard to implement.

#### What's covered, and the explicit exceptions

| Expression | De-sugars to | Notes |
| --- | --- | --- |
| `x[_]` | `w => x[w]` | receiver `x` is a normal captured variable; only the index is a param |
| `_[1]` | `w => w[1]` | receiver is the param; index is fixed |
| `_[_]` | `(a, b) => a[b]` | both slots are placeholders → 2 params, in slot order `(Expr, Index)` |
| `_(1)` | `f => f(1)` | the **callee** is a placeholder slot on `Call`, same as any argument |
| `_(_)` | `(f, x) => f(x)` | callee and argument both placeholders → a general 2-arg "apply" falls out for free |
| `f(1, _...)` | `w => f(1, w...)` | `_` as the whole spread source is supported — the param is bound to the iterable, not to one of its elements |
| `x._` | *(untouched)* | plain field access; `x` isn't a placeholder, so nothing to rewrite |
| `_._` | `w => w._` | receiver is the param; **the field name `_` itself is never a placeholder target** — see below |
| `_._(_, _)` | `(a, b, c) => a._(b, c)` | de-sugars fine (3 placeholders: receiver + 2 args) — the method **name** is untouched; this fails at *call* time unless the receiver actually has a callable field/method literally named `_` |
| `(_) + 1` | *(untouched)* | a parenthesized `_` is not detected — the placeholder must be bare |
| `[1, _, 3]` | *(untouched, compile error)* | `_` inside an array/record **composite literal** is not a placeholder position at all — `Array`/`Record` aren't in the rewrite's node list, so this is a plain unresolved-reference error, same as `_` anywhere else outside a qualifying node |
| `func(x){ return x }(_)` | `w => (func(x){return x})(w)` | well-defined but degenerate — wrapping a lambda you just wrote adds a layer without changing behavior |

**Method and field names are never placeholder targets — this is an explicit exception to the general rule, not
an oversight.** `x.name` and `x.name(...)` parse the `name` part as a compile-time string baked into the AST at
parse time (`Selector.Sel` is a string literal node; `MethodCall.MethodName` is a plain Go string, not an
expression at all) — there is no runtime-evaluated slot there for a placeholder (or anything else) to fill, the
same reason Kavun has no `x.(someVariable)` syntax at all, independent of this feature. Dynamic lookup-by-name
already has a home in the language: `dict`'s bracket indexing (`d[key_expr]`) is exactly "access by a
runtime-computed key", which is why `dict` reserves `.` for methods and forces `[]` for keys (see [Types at a
glance](../docs/cheatsheet.md)). Even setting the structural reason aside, `_` is already a legal literal field
name (`{_: 99}`), so overloading it to also mean "placeholder" in name position would collide with real programs
— another reason this boundary is permanent, not a "not yet".

`_` cannot appear as the target of a variadic spread **element** (there is no such notion — spread has no
"elements" to place a hole in); it *can* be the entire spread source, as shown in the table above. Discard-`_` in
assignment/destructuring targets is unaffected by any of this — the two uses are disambiguated by syntactic
position (assignment target vs. expression operand), the same way `.` means different things in field access vs.
statement continuation.

## Statements and control flow

`if` and `for` look like Go. An `if` can include an init statement:

```go
if x = compute(); x > 0 {
    use(x)
} else {
    fallback()
}
```

`for` has four forms:

```go
for { }                         // infinite loop
for condition { }               // while-style
for i = 0; i < 10; i++ { }     // C-style
for v in collection { }         // iterator
for k, v in collection { }      // iterator with key/index
```

The iterator form (`for in`) works on arrays, strings, runes, bytes, records, dicts, and ranges. The
single-variable form binds the container's ELEMENT — the value on sequences, and the KEY on maps (a map's
element is its key; the value is the attachment). The two-variable form binds (index, element) on sequences and
(key, value) on maps:

```go
for i, v in [10, 20, 30] { }   // i = 0,1,2; v = element
for x in [10, 20, 30] { }      // x = 10, 20, 30
for k, v in {a: 1, b: 2} { }   // k = key string; v = value
for k in {a: 1, b: 2} { }      // k = "a", "b" -- KEYS, not values
for _, v in {a: 1, b: 2} { }   // the values spelling
                               // a map ALWAYS iterates in lexical key order, dict and record alike
for c in "hello" { }           // c = rune (a symbol, not a byte)
```

The two names are distinct unless both are `_`: `for k, k in m { }` is a compile error
(`'k' used more than once in for-in`), `for _, _ in m { }` just counts.

`break` and `continue` work at the innermost loop. `return` exits the current function.

## Functions and lambdas

Functions are first-class values, of type [`function`](reference/types/function.md). The short arrow syntax is
idiomatic for callbacks:

```go
double = x => x * 2
add = (a, b) => a + b

// Block body needs explicit return
clamp = (v, lo, hi) => {
    if v < lo { return lo }
    if v > hi { return hi }
    return v
}

// Regular function literal
f = func(x, y) {
    return x + y
}
```

A variadic parameter — the last one, spelled `...rest` — collects the arguments past the fixed ones into an
immutable array, `[]` when there are none:

```go
f = func(a, b, ...rest) { return rest }
f(1, 2, 3, 4)   // [3, 4]
f(1, 2)         // []
format(f)       // "<compiled-function:f/2+>"
```

A name appears once per parameter list, the variadic rest included, and only `_` may repeat; any other repeated
name is a compile error:

```go
f = func(_, _) { return 1 }        // two ignored parameters
g = func(a, a) { return a }        // compile error: 'a' used more than once in parameters
h = (a, ...a) => a                 // compile error: 'a' used more than once in parameters
```

A function's **arity** is the count of its fixed parameters, and a variadic one accepts that many **or more**:
`func(a, b, ...rest)` has arity 2 and renders `/2+`. Every callable — builtins and bound members included —
answers the same pair, and a member that takes a callback calls it in the fewest form it accepts
([types.md § Lambda callbacks](types.md#lambda-callbacks)).

A function value's **name** — shown in its render and in its wrong-count errors — is the **static path** it is
defined at: walking outward from the literal, each step that is a static name adds a segment (the variable it is
assigned to, a `.field` or `["field"]` target, a key of an enclosing record literal), and the first other step (an
integer or computed index, an array element, a call argument, `return`, a `?:` branch) ends the walk. A function
with no segment is anonymous, shown as `anonymous@file:line:col` — where its literal starts. A function exported
by a source module is rooted at the module's name (the file's stem, or the key the embedder gave its source), and
the name is the definition's: assigning the function elsewhere keeps it.

```go
f := func(a, b) { return a }       // f
x := {a: {b: func() {}}}           // x.a.b
obj.h = func() {}                  // obj.h
xs := [{h: func() {}}]             // h — the array element ends the walk
k(func(a) { return a })            // anonymous@q.kvn:5:3
g := f                             // still f
export {square: x => x * x}        // math_utils.square, in math_utils.kvn
```

To spread an array into a call, use `...` after the last argument:

```go
args = [3, 4]
f(1, 2, args...)
```

A function declares at most 255 parameters and a call passes at most 255 literal arguments (`docs/vm.md`
§ Limits). A spread counts as one of them; the array's elements are not counted, so `min(xs...)` works for an
array of any length.

A function with no `return` statement returns `undefined`.

Arguments follow the same shared-body rule as any other assignment (see "Builtin types overview" above): passing
a container to a function shares it with the caller, so mutating it through the parameter name is visible to the
caller too.

A member function read without a call is a function too — a **bound member** of its receiver (`docs/types.md`
§ "Member functions are values"):

```go
up := "ab".upper
up()                                // "AB"
["a", "x"].map("abc".has_prefix)    // [true, false]
```

### Named return value

A function can declare an optional named result between the parameter list and the body. The name is bound as a local
variable initialized to `undefined`. A bare `return` (or falling off the end of the body) yields the current value of
that variable; an explicit `return expr` overrides it.

```go
counter := func() n {
    n = 0
    n = n + 1
    // implicit return n
}
counter()   // 1

clamp := func(x, lo, hi) result {
    if x < lo { result = lo; return }
    if x > hi { result = hi; return }
    result = x
}
```

Named results are most useful in combination with `defer` (see below): a deferred function can read or modify the
named result before the caller sees it.

The result name must not be `_` and must not collide with a parameter name.

## Deferred calls

The `defer` statement schedules a function or method call to run when the surrounding function exits — whether through
a `return`, falling off the end, or a runtime error. Deferred calls run in LIFO order.

```go
open_and_use := func(path) {
    f := fs.open(path)
    defer f.close()      // always runs, even on error
    use(f)
}
```

Argument expressions of a `defer`'d _plain_ call are evaluated immediately; the values are captured for later use:

```go
f := func() {
    x := 10
    defer record(x)      // records 10
    x = 20
}
```

Defer the call of an anonymous function to capture variables by reference instead:

```go
f := func() {
    x := 10
    defer func() { record(x) }()   // records 20
    x = 20
}
```

The deferred expression must be a function or method call.

An error a deferred call raises — of any callable, a builtin's wrong argument count included — names the `defer`
statement in its stack trace, marked `(deferred)`, below the frames of the deferred call itself
([embedding § Handling errors](embedding.md#handling-errors)):

```text
Runtime Error: division_by_zero: division by zero
	at q.kvn:2:11 in inner
	at q.kvn:5:22 in anonymous@q.kvn:5:8
	at q.kvn:5:2 in h (deferred)
	at q.kvn:7:2 in q
```

### `defer` at the top level of a script

`defer` also works in a script's own body, outside any function. Those defers belong to the script as a whole and
run when it ends:

```go
defer io.print("done")   // runs last, after everything below
io.print("working")
```

The rules match a function's:

- they run in LIFO order, after the last statement of the body;
- they run when a recoverable error escapes the body, and a `recover()` in one of them ends the script normally
  (the host is told the run succeeded);
- a **fatal** error skips them entirely, as it skips a function's defers.

A script body has no named result, so a top-level defer reports its outcome by assigning a variable the host reads
back after the run:

```go
status := "ok"
defer func() {
    e := recover()
    if e != undefined { status = "failed: " + e.kind() }
}()

// … the rules the script came to run …
```

Note that a module's body is a function body: a `defer` in a module runs when the module finishes, before the
importing script sees its exported value.

## Errors and recovery

### The shape of a script

A Kavun script is normally two parts and nothing else: **check the inputs, then run the happy path.**

```go
require(is_decimal(input.amount), {field: "amount", reason: "not a number"})
require(input.amount > 0d,        {field: "amount", reason: "must be positive"})

score := base_rate + input.amount * factor
decision = {approved: score > threshold, score: score}
```

Anything that goes wrong after that point **leaves the script**: the run stops and the host is handed a typed
error carrying the kind, the payload and a stack trace (see [embedding](embedding.md#handling-errors)). That is
the default and usually the right thing — a rules script is not the place to decide what to do about a defect
in itself. Handling inside a script is for the cases below, not for routine failure.

### `require(cond, payload)`

The input check. If `cond` is true it answers `undefined`; otherwise it raises a recoverable error of kind
`requirement` carrying `payload` exactly as given — a string, a dict, a record, anything. Truthiness is the
same `is_true()` uses; exactly two arguments.

```go
require(len(items) > 0, "no items to price")
require(customer.age >= 18, {field: "age", reason: "under 18"})
```

`requirement` is its own kind so the host can tell "the caller sent bad data" from "the rules have a bug"
without reading messages.

### Errors, severity, and category

Kavun has a built-in `error` value type (see [reference/types/error.md](reference/types/error.md)). Two ways an error can flow:

1. **As a value** — built with `error(payload)` and passed around explicitly. `is_error(v)` checks for one.
2. **As a raised error** — the runtime aborts the current execution and unwinds frames until a `recover()` catches it.

Errors are split into two **severities**:

- **Recoverable** — the script or its data is wrong, the world refused, or a declared limit was hit. Catchable
  by `recover()`. Everything raised by a builtin, a member, a stdlib module, `raise()` or `require()` is
  recoverable unless the script explicitly asked otherwise with `raise(x, true)`.
- **Fatal** — the VM cannot continue: stack overflow, an internal invariant violation (a Go panic caught at the
  boundary included), a host setup mistake. Not catchable; they always terminate the script and reach the host.

Independently, every error has a **category** saying where it came from — `is_runtime()`, `is_user()`,
`is_requirement()`, and a fourth, *system*, that is always fatal and therefore never reaches a script. See
[reference/types/error.md § Categories](reference/types/error.md#categories).

### `raise(err)`

The `raise(err)` builtin raises a Kavun error so that surrounding deferred `recover()` calls can catch it. If `err` is
not already an error value, it is wrapped: `raise("boom")` is equivalent to `raise(error("boom"))`, and
`raise({code: 42})` is equivalent to `raise(error({code: 42}))`. An `err` that is **already** an error is raised
as it stands — neither `raise` nor `error()` ever wraps an error in an error, so a caught error keeps its own
`kind()` and category when it is re-raised or passed back through `error()`.

### `recover()`

`recover()` is a builtin that, when called **directly inside a deferred function**, returns the in-flight error and
clears it (so the caller sees a normal return). Outside a deferred function, or when there is no in-flight error,
`recover()` returns `undefined`.

Because `defer` works at the top level too, a whole script can carry one handler for its own body — see
[`defer` at the top level of a script](#defer-at-the-top-level-of-a-script).

Combine `defer`, `recover()`, and a named result for Go-style error handling:

```go
safe_div := func(a, b) result {
    defer func() {
        e := recover()
        if e != undefined {
            result = error({op: "safe_div", cause: e.value()})
        }
    }()
    result = a / b   // may raise on b == 0
}

r := safe_div(10, 0)
if is_error(r) { io.print("failed:", r.value()) }
```

Inside `recover()`'s returned error you can inspect:

- `e.kind()` — stable string tag: `"division_by_zero"` for a runtime failure, `"requirement"` for a failed
  `require`, `"user"` for an error the script built
- `e.is_runtime()` / `e.is_user()` / `e.is_requirement()` — the category; exactly one is true
- `e.value()` — the payload: the message string for a runtime error, and whatever was passed to `error(...)`,
  `raise(...)` or `require(...)` otherwise

#### Where `recover()` is effective

`recover()` only clears an in-flight error when called **directly** inside a deferred function literal — concretely, the
current call frame must be a script function that was invoked as a defer. The following forms do **not** enable
recovery, and a raised error will escape:

- `defer obj.method()` — method dispatch does not establish a deferred-for frame.
- `defer some_builtin()` — host/builtin calls run without a Kavun frame.
- `defer func() { helper() }()` where `helper` calls `recover()` — `helper` is a separate frame and its
  `recover()` returns `undefined`.

Do the `recover()` call in the deferred literal itself and pass the recovered value to any helpers:

```go
defer func() {
    if e := recover(); e != undefined {
        log_failure(e)   // helper handles the value; recover() stays in the literal
    }
}()
```

#### `return EXPR` and named results

For a function with a named result, `return EXPR` is sugar for `name = EXPR; return` — the expression is assigned to
the named result before defers run, so a deferred function can observe and mutate it by name:

```go
inc := func(x) r {
    defer func() { r = r + 1 }()
    return x   // returns x + 1
}
```

This matches Go. Functions without a named result return EXPR unchanged regardless of any defers.

### When the script must answer instead of fail

Sometimes the host wants a **decision** back rather than an error — "rejected, and here is why" is a valid
answer, not a failure. Then the script handles its own body with a top-level `defer` and assigns the outcome to
a variable the host reads back:

```go
decision := undefined
stage := "inputs"

defer func() {
    e := recover()
    if e != undefined {
        decision = {ok: false, stage: stage, kind: e.kind(), why: e.value()}
    }
}()

require(is_decimal(input.amount), "amount is not a number")

stage = "scoring"
decision = {ok: input.amount > limit}
```

Two ordering rules, both from the [header-scope](#variables-and-scope) model:

- the `defer` must be registered **before** the code it guards — a defer that has not run yet cannot catch
  anything;
- every variable the handler reads must be **declared before** the `defer` statement, or the handler will not
  see it.

The `stage` variable is the whole "which part failed" mechanism; there is no separate checkpoint construct.
Reassigning it *is* the single replacing slot such a construct would give you.

### Fatal errors

`raise(x, true)` and `error(x, true)` mark an error fatal. A fatal error unwinds past every `recover()`,
skips every remaining `defer`, and stops the script. Use it when no handler should be allowed to paper over
the state — and note that the script can never read the flag back off a caught error, because a caught error
is recoverable by construction.

## Modules

`import("name")` is an expression that loads a module and returns its exported value. Module source can be a builtin
module or a Kavun source file.

A **builtin module** answers a value of type [`module`](reference/types/module.md) whose functions and constants
are its members (`math.hypot(3, 4)`, `math.pi`, `arr.map(math.cbrt)`), each listed on the module's page under
[reference/modules/](reference/modules.md); it is read-only, and a name it does not have raises
(`math.pii` → `module 'math' has no member 'pii'`). Its members can be unpacked by name, `hypot, pi :=
import("math")`, or taken one at a time, `hypot := import("math").hypot` (see
[Destructuring assignment](#destructuring-assignment)). `len`, `in` and `for k, v in m` see its members, sorted by
name. Which builtin modules a script may import is the host's decision: by default only the pure ones (no world
access); `clock`, `exec`, `fs`, `io` and `os` need a grant (`docs/embedding.md` § The module grant). The `kavun` CLI
grants everything.

A Kavun module uses `export` to publish its result. The exported value is automatically made immutable. `export` inside
a function body is a compile error.

```go
// math_utils.kvn
export {
    square: func(x) { return x * x },
    cube:   func(x) { return x * x * x },
}
```

```go
// main.kvn
m = import("math_utils")
m.square(4)   // 16
```

A module can also export a single function directly, making the import callable:

```go
// double.kvn
export func(x) { return x * 2 }
```

```go
double = import("double")
double(21)   // 42
```

A source module's export is whatever it exports — a record keeps record rules (a missing field is `undefined`),
a function is callable — and it is frozen.

## Built-in functions

A built-in function is callable everywhere without an `import(...)`: the value constructors / conversions named after
the types (`int(x)`, `array(x, n)`, `range(a, b)`, …), the type predicates (`is_int(x)`, …), and the helpers a member
cannot provide (`len`, `copy`, `freeze`, `remove`, `format`, `min`/`max`, `error`/`raise`/`recover`/`require`, …).
Conversion is construction: the free form `T(x)` and the member form `x.T()` are one operation with one failure
contract. The complete list, with each function's signature, contract and examples, is
[reference/builtins.md](reference/builtins.md), generated from the source.

## Errors and diagnostics

Error messages include a source position and, for a runtime error, the function that holds it (the script's own
body is named by its file stem):

```sh
Runtime Error: invalid_binary_operator: int + string
    at myfile.kvn:12:5 in myfile
```

A runtime error points at the step that failed: the operator of a unary or binary expression (`+`, `-`, `in`, …,
and the `+=` or `++` of an assignment), the `[` of an index or slice, the `(` of a call, and the name of a property
or member (`a.b.c` reports `c` when `.c` fails). For runtime errors that bubble through multiple call frames, each
frame is shown, at the call that entered the next one — a deferred call's at its `defer` statement, marked
`(deferred)` ([Deferred calls](#deferred-calls)). Common runtime errors:

- `invalid_binary_operator: T op T` - operator not supported for the given types
- `wrong_num_arguments: (f) expected (a, b), got 1 argument` - a script function called with the wrong count,
  named by its name (`(anonymous@q.kvn:3:9)` for an anonymous one) and quoting its parameter list, the same
  message for a direct, deferred or callback call
- `wrong_num_arguments: (join) expected ([sep]), got 2 arguments` - a builtin, module function or member called
  with a count its signature template does not accept; the template is quoted verbatim, several readings joined
  with ` | ` (`(range) expected () | (x) | (start, stop[, step]), got 4 arguments`)
- `not_callable: type T is not callable` - tried to call a non-function value
- `unresolved reference 'x'` - variable not declared
- `redeclared: 'x'` - `:=` used on an already-declared variable in the same scope
- `index_out_of_bounds` - assignment to an out-of-range array index
- `not_sliceable` / invalid slice bounds
- `not_assignable: type T does not support assignment via indexing or field access`

The `error(payload)` built-in creates an error value that can be returned from functions and inspected. The payload
can be any value — typically a string message, or a structured dict/record for programmatic recovery:

```go
e1 = error("something went wrong")
e1.value()    // "something went wrong"
is_error(e1)  // true

e2 = error({code: 42, message: "boom"})
e2.value().code    // 42
```

Calling `error()` with no arguments is rejected — an empty error carries no information.

## Detailed type documentation

For detailed per-type semantics, conversions, member functions, and type-specific edge cases, see
[Type reference](types.md).
