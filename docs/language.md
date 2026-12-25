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
- [`regex`](reference/types/regex.md)
- [`error`](reference/types/error.md)
- [`enum`](reference/types/enum.md) — the elements of the enum types: a script's own and the builtin ones
  ([§ Enums](#enums))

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
i := 42
f := 3.14
d := 1.23d
c := 'A'             // rune (Unicode code point, or an octet escape '\udcNN' — see docs/reference/types/string.md)
bc := b'A'           // byte (single-byte literal)
s := "hello"         // string, double-quoted
rs := u"привіт"      // runes (unicode string), u"..." syntax
bs := b"hello"       // bytes, b"..." syntax
ts := t"2024-01-01"  // time, t"..." syntax — the strict grammar of docs/reference/types/time.md; a bad literal is a compile error
ds := d"2024-01-01"  // date, d"YYYY-MM-DD" syntax — a civil day, no clock or zone (docs/reference/types/date.md)
id := uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"  // uuid, uuid"..." syntax — the text uuid(s) reads (docs/reference/types/uuid.md); a bad literal is a compile error
r := `raw string`    // raw string, backtick-quoted
raw_re := r"\d+\w*"  // raw string (no escape processing), r"..." syntax
rx := re"[0-9]+"     // regex, re"..." syntax — raw, compiled by the compiler (docs/reference/types/regex.md); a bad pattern is a parse error
fs := f"x={i:5d}"    // f-string (interpolated), f"..." syntax
b := true
u := undefined
```

The quoted literals share one escape set (`\n`, `\t`, `\r`, `\\`, `\xNN`, octal `\NNN`, `\uNNNN`, `\UNNNNNNNN`; a quote
is escaped by its own delimiter). A [surrogate](reference/types/string.md#undecodable-octets) code point is refused
in every literal, with one exception: an octet escape rune U+DC80–U+DCFF is spelled `\udcNN` (or `\U0000DCNN`) in a
rune `'…'` or runes `u"…"` literal. A string `"…"` holds octets, so it writes the octet itself as `\xNN` —
`"\udcff"` is a parse error naming `\xff`. In `u"…"` every other escape writes octets, each run of octets is read as
one text (`u"\xc3\xa9"` is the one symbol `é`, `u"\xff"` is the escape U+DCFF), and a `\udcNN` escape is inserted
between the runs as that rune (`u"\udcc3\udca9"` is two escapes). Raw strings (`r"…"`, backticks) process no
escapes.

A regex literal `re"…"` is raw too, and on one line: the text between the quotes is the pattern as RE2 reads it
(`re"\d+"`). A backslash pairs with the character after it, so `\"` does not end the literal — RE2 reads it as
`"` — and `\\` is one escaped backslash; nothing is unescaped. Flags are written inline (`re"(?i)abc"`). The
compiler compiles the pattern, so a pattern that does not compile is a parse error at the literal, with RE2's
reason, at every optimization level. A pattern built at run time is `regex(text)`, and text from data enters it
through the `regex` module's `escape`.

The prefixes `u`, `b`, `t`, `d`, `r`, `f`, `uuid` and `re` make a literal only when the quote follows directly: a
variable of the same name is unaffected (`re := import("regex")` and `re"[0-9]+"` live side by side).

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
| a function             | truthiness **raises** — a function has no truth value; test presence with `f != undefined` |
| `decimal(0)`           | no                                                 |
| `""` (empty string)    | no — empty sequences and containers are falsy      |
| `[]`, `{}`, `dict()`   | no                                                 |
| `range()`              | no — the empty range                               |
| the zero time          | no — `time()`, the unix epoch                      |
| the zero date          | no — `date()`, `1970-01-01`                        |
| the Nil uuid           | no — `uuid()`, all zero octets                     |
| the empty pattern      | no — `regex()`                                     |
| any `error` value      | **yes** — an error without a payload is still an error |
| everything else        | yes                                                |

Truthiness has two spellings — the member `x.is_true()` and the free `is_true(x)` (which also serves `record`,
the one type with no member surface — `r.is_true()` calls a field named `is_true`) — plus the implicit contexts (`if`,
the condition of `if c then a else b`, `!`, `&&`/`||`).

`&&` and `||` answer a `bool`. Each reads its operands by their truthiness, as `!` does, and short-circuits: `a && b`
evaluates `b` only when `a` is truthy, `a || b` only when `a` is falsy. An operand that is read and has no truth value
(a function, NaN) raises; one that the short circuit skips is never read. A fallback for a value that may be absent
is `a ?? b` ([Absence fallback](#absence-fallback-)), not `||`:

```go
1 && "a"            // true
"" || 0             // false
true && 0 || 2      // true
0 && len            // false -- len is never read
1 && len            // runtime error: invalid_value -- a function has no truth value
undefined ?? "x"    // "x"
```

Equality compares exact values, commutatively — never approximately. At run time two values of unrelated types are
simply not equal (the one operand `==` refuses is a function, below); where the compiler knows both operands' types
and they can never be equal, the comparison is a compile error instead (below, [comparisons between declared
types](#comparisons-between-declared-types)). Across the numbers — `bool` (as 0 / 1), `byte`, `int`, `float`,
`decimal` — it compares the values themselves, with no conversion. Text (`string`, `runes`, `bytes`) equals text by
content, and a `rune` or a `byte` equals both its number and its one-symbol text; text is **never** equal to a
number or a `bool` — not every text reads as a number, and a number's text depends on its format — so the
conversion is written (`string(n) == s`, `n == int(s)`). Everything built on equality follows: `in`, `contains`,
`index`, `count`, `remove`, `unique`, `dedup`, and the equality of arrays, dicts and records, element by element:

```go
1 == 1.0           // true
true == 1          // true
true == 2          // false (a bool is 0 / 1)
1.5 == 1.5d        // true -- exact values
0.1 == 0.1d        // false -- float 0.1 is not exactly a tenth
n := 1
n == "1"           // false -- text is never equal to a number (1 == "1" is a compile error)
b := true
b == "true"        // false
[1] == ["1"]       // false -- element by element, the same rule
"1" in [1]         // false
[1, "1"].unique()  // [1, "1"]
"ab" == u"ab"      // true -- text equals text across the family
'a' == "a"         // true -- a rune equals its text ...
'a' == 97          // true -- ... and its code point (so "a" == 'a' == 97, yet text never equals a number)
xs := array()
xs == 5            // false, not an error -- unrelated types simply aren't equal
```

The one operand `==` refuses is a function: equality asks whether two values hold the same data, and a function is
not data. `f == g`, `f == 1` and `s.is_empty == true` raise `invalid_binary_operator` (the hint names the call or
`is_same`); `f == undefined` and `f != undefined` answer, the presence test; a function literal written as an
operand of `==` / `!=` is a compile error, and so is a placeholder expression there (`xs.keep_if(_.phase ==
"Running")` — see [Placeholder syntax](#placeholder-syntax-_)). Inside a container a function is a slot: it
matches any function, uncompared, and nothing else — two records with the same data fields and function fields are
equal. Identity is `f.is_same(g)`. The rule is the type `function`'s: a host type whose values are callable keeps
its own equality and truth ([extending_types.md](extending_types.md#a-callable-host-type-keeps-its-own-equality-and-truth)):

```go
f := func(x) { return x }
f == f                    // raises invalid_binary_operator
f.is_same(f)              // true
f != undefined            // true
{a: 1, h: f} == {a: 1, h: len}   // true -- function slots match, uncompared
{a: 1, h: f} == {a: 1, h: 0}     // false
```

`uuid` takes no part in the cross-type equality: a uuid equals only a uuid, so `u == "f81d4fae-7dec-11d0-a765-00a0c91e6bf6"`
is `false` for an untyped `u` holding that uuid (compare `u.string()`, or parse the text), and it orders only
against another uuid. `regex` is the same: a regex equals only a regex with the same source, so `p == "a+"` is
`false` for an untyped `p` holding `regex("a+")` (compare `string(p)`).

#### Comparisons between declared types

Where the compiler knows the types of both operands of `==` / `!=` and no value of one can ever equal a value of
the other, the comparison is a compile error, not a constant `false`; so is `<` `<=` `>` `>=` between two types that
have no order, which could only raise. It knows the type of a literal (an f-string
is a `string`, `a..b` a `range`), a typed variable, parameter, named result or rest (an `array`), an enum element (`status.pending`,
`status(x)`) and the `value()` of a typed enum's element, the result of a builtin function called by its name when one type list declares it (`int(x)`,
`string(x)`, `len(xs)`), the result of a native member called on an operand whose one type it knows, when one type
list declares it (`d.month()` on a `date d` or a date literal is a `calendar.month`), `!x`, a comparison, `in`,
`&&` / `||` (a `bool`), and a conditional value whose branches it knows (either type).

```go
int n = 10
string s = "10"
n == s             // Compile Error: '==' compares int with string: a value of one is never equal to a value of the other
n == int(s)        // true -- the conversion is written
n == undefined     // Compile Error: '==' compares int with undefined: … -- a typed variable without '?' holds a value
d"2026-12-19".month() == 12   // Compile Error: '==' compares calendar.month with int: … (hint: compare the number: …)
int ?m
m == undefined     // true -- '?' may hold no value
x := 10
x == "hello"       // false -- x is untyped: decided at run time
n < s              // Compile Error: '<' orders int and string: values of these types have no order (hint: compare the numbers: n < int(s))
n < int(s)         // false
x < "hello"        // Error: invalid_binary_operator -- untyped: raises when it runs
```

"Never equal" is the run-time relation above, read by type: the numbers (`bool`, `byte`, `rune`, `int`, `float`,
`decimal`) with each other, the text (`string`, `runes`, `bytes`) with each other and with `rune` and `byte`, `dict`
with `record`, and every other type only with itself — an enum's element only with an element of the same enum
(each declaration is its own type, also when two have the same name: the message then says where each is
declared). An operand declared with `?` (and a bare typed named result) may also be `undefined`. A string literal
beside an enum element whose name it is gets a hint: `s == "pending"` → `s == status.pending`.

"No order" is the run-time relation too: the numbers order with each other, `string` / `runes` / `bytes` with each
other (a `rune` or a `byte` orders as a number, never with text), `date`, `time`, `uuid` and an enum with their own
type only; `undefined`, `array`, `range`, `dict`, `record`, `regex` and `error` have no order at all. An operand
declared with `?` is ordered as its type is: `int ?m; m < 1` compiles, and raises if `m` holds no value.

An operand whose type the compiler does not know — an untyped (`x := …`) or `any` variable, an element or a part
read from a container, the result of a script function or of a member — is compared at run time, as is a function
(its own rule, above), and a value of a host type (a module is never compared: [Modules](#modules)). The check reads the source as written, so the answer is
the same at every optimization level, and a comparison is refused wherever it is written — in a branch or a
function that never runs too.

Ordering (`< > <= >=`) crosses the same numeric boundaries — `bool`/`byte`/`rune`/`int`/`decimal`/`float`
all order against each other — but stops there: it doesn't cross into text the way equality does
(`byte(1) < "1"` is a compile error, and raises at run time where a type is not known). A `byte` meeting a `rune` is read as text first — `rune(b)`: ASCII as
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
- A decimal integer of two or more digits cannot start with `0`: `010` and `00` are parse errors (the hint writes
  `0o10` for octal, or `10`), `0` is valid. Octal is written with `0o` only. Float and decimal literals are always
  decimal, so `01.5`, `01e3` and `010d` read as written.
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
| `1`, `1.5`, `b'A'`, `'x'`, `"text"`, `u"text"`, `b"text"`, `t"…"`, `d"…"`, `uuid"…"`, `re"…"` | **constant** | shared, **immutable** |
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
  b.push_in_place(i)
}
```

The rule is not about which types are mutable — `bytes` and `runes` are fully mutable sequences, and only
`string` and the scalars are immutable as *types*. It is about where the value came from: a compile-time
constant is shared, and anything constructed at run time is yours.

## Variables and scope

A variable is declared by `:=` or by a type name before it, and only by them:

| statement | the new variable |
| --- | --- |
| `x := 0` | any, holds `0` — short for `any x = 0` |
| `any x = 10` | any, holds `10` |
| `any x` | any, holds `undefined` |
| `int x = 10` | int, holds `10` |
| `int x` | compile error: a typed variable is declared with a value |
| `int ?x = f()` | int or `undefined`, holds what `f()` answers |
| `int ?x` | int or `undefined`, holds `undefined` |

`any` declares a variable that holds any value and converts nothing. There is no `var`.

### Typed variables

A variable declared with a type only ever holds a value of that type. Its type is one type name (`int`, `string`,
`fs.file`) or several joined by `|` (`int | string id = lookup(key)`). It is declared with a value, and every later
store into it is checked, whatever writes it — `=`, a compound assignment (the operator's result is what is
stored), `++` / `--`, a for-in step, a destructuring, a parallel assignment, an assignment made inside a closure. A
store has three outcomes:

- **accepted as is** — the value is of a declared type;
- **accepted converted** — the value's type widens to a declared one; the variable holds the converted value, a
  new value (`int n = true` holds `1`; a `runes` variable given `bytes` holds its own runes);
- **refused** — a compile error where the source proves it (a literal or a constant expression, `byte b = 300`; a
  literal array, record or function; a variable whose declared type the slot refuses), otherwise a run-time
  error: `invalid_type` — `(n) expects type int, got string` — or `invalid_value` for a value of an accepted type
  out of range — `(b) byte value out of range [0, 255]: 300`. The error is at the store. The compiler refuses a
  store that would certainly fail if it ran, wherever it is written — in a branch or a function that never runs
  too, as the [literal count checks](#destructuring-assignment) do. A source declared with `?` names both what it
  may hold: `int ?s; string t = s` is `(t) expects type string, got int | undefined`.

A constant the variable accepts converted is converted when the script compiles: `float f = 3` stores the
constant `3.0`, as `x := 1 + 2` stores `3`. A conversion into `bytes` or `runes` (mutable types) builds a new value
each time the store runs.

What a type accepts converted is the one widening table of
[types.md § Implicit conversion](types.md#implicit-conversion-the-widening-table), the same for operators, native
parameters and declarations: `int` takes a `byte` and a `bool`; `float` an `int` (past 2^53 a declared slot raises, an operator rounds), a `byte` and a
`bool`; `decimal` an `int`, a `byte` and a `bool`; the text types each other, a `rune` and a `byte`; `byte` an `int`
in 0…255, a `bool` and an ASCII rune or octet escape; `rune` an `int` in the rune range and a `byte`; `bool` and
every other type nothing.

With several types, a value whose type is listed is stored as is; otherwise the first listed type that accepts the
value's type takes it, converted (`int | string id = true` holds `1`; `float | int x = 3` holds `3`). The type is
chosen by the value's type, never by the value: `300` into `byte | float` raises on byte's range.

```go
int n = 5;      n += 1.5       // invalid_type: the result is a float
byte b = 255;   b += 1         // invalid_value: 256 is out of range;  b += byte(1) wraps to 0
bool ok = true; ok += 1        // invalid_type: the result is an int
string s = "a"; int m = s      // Compile Error: (m) expects type int, got string
```

`undefined` is refused by a typed variable (`int x = d.?k` raises when the key is missing; write
`int x = d.?k ?? 0`). A variable that may have no value is marked `?` on its name: `int ?x` accepts `undefined` too,
may be declared bare, and may be given `undefined` again at any time. A bare declaration makes the variable
`undefined` each time it runs (in a loop, on every pass). `x ?= e` assigns a typed variable only when it is marked
`?`; on one without `?` it is a compile error — it always holds a value. For the same reason `x == undefined` on it
is a compile error, and so is `==` / `!=` with a value of a type it can never equal (`int n = 1; n == "1"`,
[§ Comparisons between declared types](#comparisons-between-declared-types)).

A `for` header reads the same: `for i = 0; …` uses an existing variable, `for i := 0; …` and `for any i = 0; …` a
new untyped one, `for int i = 0; …` a new typed one. `for … in` always creates its names, so a type is optional per
name: `for i, string name in names`, `for int ?v in xs`; each step's value is checked as a store.

A parameter and a function's result take a type the same way ([§ Typed parameters](#typed-parameters),
[§ Results](#results)).

Every other assignment — `x = expr`, `x ?= expr`, the compound operators (`+=`, `-=`, …) and `x++` / `x--` — writes
a variable already declared, in the current scope or an enclosing one. On a name no scope declares it is a compile
error, and the hint writes the declaration:

```go
total := 0
total = total + 1  // assigns the declared total
count = 1          // Compile Error: 'count' is not declared (hint: declare it: count := …)
totl = total + 1   // Compile Error: 'totl' is not declared (hint: declare it: totl := …, or did you mean total?)
```

So `x = expr` has one reading — it never creates a variable — and a misspelled name is caught when the script
compiles instead of silently becoming a new variable. A name the host binds is declared by the host: the script
assigns it with `=` ([embedding.md § Inputs and Outputs](embedding.md#inputs-and-outputs)).

Redeclaring with `:=` in the same scope is a compile error. Variables declared inside `if`/`for` blocks are local to
that block. Closures capture free variables by reference, so mutations are visible from the outer scope:

```go
counter := func() {
    n := 0
    return func() { n += 1; return n }
}
inc := counter()
inc() // 1
inc() // 2
```

### Type expressions

What a declaration writes before a name — a variable's, a parameter's, a result's — is a **type expression**: one
type name, or several joined by `|`. It names the types a slot holds and never describes the inside of a value:
there are no element types, no shapes, no function signatures. An array is declared `array`, a callable
`function`.

| name | what it is |
| --- | --- |
| `bool int float decimal byte rune string runes bytes array dict record range date time uuid regex error function module` | the builtin types, spelled as `type_name` answers them |
| `fs.file`, `rand.generator`, `fin.year_fraction`, … | a type a builtin module owns, by its full name — whether or not the script imports the module, and whatever name it imports it under |
| a host type's name | a type the embedding host registered, under its one name ([extending_types.md](extending_types.md)) |
| an enum's name | an enum the script declared, `type status = enum { … }`, or a builtin one (`rounding`, a module's `calendar.month`, a host's) ([§ Enums](#enums)): its elements only |
| `any` | no contract: any value, `undefined` included; nothing is converted. It takes no other type (`any \| int` is a compile error) |
| `undefined` | only as a function's whole result declaration: it returns no value ([§ Results](#results)). Never listed with other types, never the type of a variable or a parameter |

There are no family names (`number`, `text`): several types are written out, or named once by a
[type alias](#type-aliases). A name that is no type is a compile error (`unknown type 'strng'`, hint
`did you mean string?`). Type position has its own lookup — the registered type names, `any` and the type aliases in
scope — so a variable never shadows a type, and `any` is a type name only (`any(x)` is a compile error).

**Each type once.** A type expression lists each type once: a name written twice in one type expression is a compile
error (`int | int x`, `func(int | float | int x)`, `type n = int | int`), whose hint writes the expression with each
name once (`write int | float`). The repeat is of the names as the source writes them in that one expression: an
alias counts as its own name, so `n | n x` is a repeat, while a type an alias stands for that is also written beside
it counts once (with `type n = int | float`, `n | int x` declares `int | float`).

**Several types.** A store into a slot listing several types picks the type in two steps: a value whose type is
listed is stored as is; otherwise the first listed type that accepts the value's type takes it, converted. The type
is chosen by the value's type, never by the particular value: `300` into `byte | float` picks `byte` and raises on
its range. To prefer another type, list it first; to keep a type as it is, list it.

| declared | stored | holds |
| --- | --- | --- |
| `float \| int` | `3` | `3` (int is listed) |
| `float \| int` | `3.0` | `3.0` |
| `int \| string` | `true` | `1` (the first that accepts a bool) |
| `float \| decimal` | `3` | `3.0` (the first that accepts an int) |
| `decimal \| float` | `3` | `3d` |

**Absence and `?`.** A declared type is a contract about a value that is there: an `int` slot given `undefined`
refuses it. A slot that may have no value marks its NAME with `?` — `int ?x`, `func(int ?n)`, `func(a) int ?r`,
`int a, int ?b = v`, `for i, int ?v in xs` — and then accepts `undefined` too. `?` goes on any declared name except
a rest; on an `any` name it changes nothing. It belongs to the name, never to the type: there is no `?int`, and
`undefined` is never listed among the types (`int | undefined x` is a compile error whose hint writes `int ?x`).
`?` has one meaning throughout the language — there may be no value here: `x[?k]`, `x.?name` and a soft slice bound
or destructuring target answer `undefined` on a miss, `int ?x` may hold it, `a ?? b` and `x ?= v` act on it.

```go
d := {port: 8080}
int | string id = 7             // 7
float | int ratio = 3           // 3, an int: int is listed
int ?limit = d.?limit           // undefined when d has no limit
int limit2 = d.?limit ?? 100    // a typed variable takes a fallback for a part that may be missing
number n = 1                    // Compile Error: unknown type 'number' (no alias of that name declared)
any | int a = 1                 // Compile Error: 'any' takes no other type
int | undefined u = 1           // Compile Error: hint: write int ?u
```

A refused store names the value's type as a declaration writes it (`got bytes` for a frozen bytes too), and a
source declared with `?` names both what it may hold (`got int | undefined`).

### Type aliases

`type name = <type expression>` names a type expression. After the statement the alias stands for its types in every
type position — a variable, a parameter, a result, a for-in name, a typed rest, a destructuring target, another
alias:

```go
type number = int | float | decimal
type key = number | string           // an alias in another alias

number x = 1
scale := func(number v, number ?k) number { return v * (k ?? 2) }
total := func(number ...xs) number r { r = xs.sum(); return }
scale(x)                              // 2
scale(1.25)                           // 2.5
total(1, 2.5)                         // 3.5
for number v in [1, 2.5] { }
key k = "a"
```

An alias is no new type. A store through it is the store into its types ([§ Type expressions](#type-expressions)):
`number x = true` holds `1`, `type_name(x)` answers the value's own type, and a refusal names the types —
`(x) expects type int | float | decimal, got string`. A function's template quotes its parameter list as written:
`scale()` raises `(scale) expected (number v, number ?k), got ()`.

- **Declared before use.** An alias is visible from the end of its statement to the end of the block holding it,
  in the functions written there too. There is no hoisting: a use before the statement, in an earlier function or
  in its own expression is no use of it — `type a = b; type b = int` is `unknown type 'b'`, and an alias naming
  itself (`type t = array | t`) is a compile error.
- **Scope.** An alias shares the scope rules of a variable: an alias and a variable, or two aliases, of one name in
  one block — or in the header the block belongs to, as with `:=` — are a compile error (`'n' redeclared in this
  block`); an inner block may shadow either, and the inner alias ends with its block. A variable never hides an
  alias from type position, as a variable named `int` leaves `int x` alone. An alias may take a builtin function's
  name, as a variable may: in its scope the name is then the alias (`type format = string` makes `format(1)` a
  compile error).
- **A name of its own.** A type's name — `int`, `any`, a module-owned or host type — is never an alias's
  (`type int = float` is a compile error), nor are `_` and `var`. One statement names one alias, by a plain name:
  `type n, m = int` and `type fs.file = int` are parse errors, and `type n int` is a compile error whose hint
  writes the `=`.
- **Never a value.** An alias exists in type position only: `number(x)`, `f(number)`, `number.x`, `x := number` and
  `number = 1` are compile errors (`'number' is a type alias: it names a type where a declaration writes one (number
  x = …) and is no value`). A call of an alias of one type that has a conversion is hinted with it
  (`type money = decimal`, then `money(x)`: hint `write decimal(…)`). The rule is [P-34](design_principles.md#p-34-a-type-name-or-a-module-name-is-never-a-value).
- **`?` belongs to the name.** An alias names types only: `type opt = ?int` is a compile error — write
  `type opt = int` and declare `opt ?x`. `undefined` is never in an alias; `any` may be aliased alone.
- **The word `type`.** `type` is a keyword only in this statement, `type name = …`; everywhere else it is an
  ordinary identifier (`type := "a"`, `r.type`, `type_name(x)`).
- **Compile time only.** Nothing of an alias reaches the bytecode. A module may export one (`export type t = …`,
  written through the module name by its importers, [Modules](#modules)); a host binding's declaration
  (`kavun.NewScript(src, "int limit")`) names types only — never a script's alias.

```go
type number = int | float | decimal
y := number(2)            // Compile Error: 'number' is a type alias: … and is no value
type int = float          // Compile Error: 'int' is a type name: a type alias takes a name of its own
type opt = ?int           // Compile Error (hint: write type opt = int and declare opt ?x)
```

### Enums

`type name = enum { … }` declares an **enum**: a new type whose values are the declared elements, a closed set in
declaration order. Each element has three faces:

| face | example | what it is | declared by |
| --- | --- | --- | --- |
| literal | `level.low` | the source spelling: the element's identity | the identifier |
| name | `"Low"` | the one text the element is, `string(e)` | `as "…"`, else the identifier |
| value | `1` | one constant of any type, `e.value()` | `= constant`, else `undefined` |

```go
type color  = enum { red, green, blue }
type level  = enum { low as "Low" = 1, high as "High" = 2 }
type http   = enum int { ok = 200, not_found = 404 }
type planet = enum {
    earth = {mass: 5.97e24, moons: ["moon"]},
    mars  = {mass: 6.42e23, moons: []},
}

level l = level.low                  // the name is a type: a typed slot holds its elements only
string(l)                            // "Low"
l.value()                            // 1
l = level("High")                    // text → element, by exact name; anything else raises conversion
http.not_found.value()               // 404
planet.earth.value().moons           // ["moon"]
color.green.value()                  // undefined
for e in color { }                   // the elements in declaration order
array(color)                         // [color.red, color.green, color.blue]
color.red < color.blue               // true: declaration order
```

An element is written `identifier [as "name"] [= constant]`; elements are separated by commas, and a trailing comma
and line breaks are allowed. An enum has at least one element, each identifier declared once, `_` never.

- **The name** is a string literal, not empty, and need not be an identifier (`as "Half Even"`). Names — declared
  and defaulted together — are unique within the enum: `{ red, x as "red" }` is a compile error. `as` is a keyword
  only inside an enum body; everywhere else it is an identifier.
- **The value** is a constant: a scalar or text literal (`u"…"`, `b"…"`, date and time literals included), an array
  or record literal whose parts are constants, unary `-` on a number literal. A variable, a call, an operator,
  another element, a function literal, a range, a regex literal or an f-string with parts is a compile error (an
  operator on literals is hinted with the constant it computes). The value is evaluated when the script compiles,
  deeply frozen, and need not be unique: two elements with one value are two elements. `e.value()` answers the one
  shared value without a copy, so changing it raises; `copy(e.value())` is a mutable copy.
- **The value type.** `enum T { … }` — any type expression after `enum` — makes every value a typed slot's: each is
  checked and converted when the script compiles (`enum decimal { low = 5 }` holds `5d`; `enum decimal { low = 7.5 }`
  is a compile error, as `decimal x = 7.5` is), every element needs a value, and `e.value()` has the static type `T`
  (so `http.ok.value() == "ok"` is a compile error, as any `==` between an `int` and a `string` is). `enum ?T` is a
  parse error. Without a type, each element has any constant or none, and `value()` is of type `any`.

The enum's name works where a type name does, and is the namespace of its elements. It is never a value: it is
written only in four forms, each compiled from the declaration — `status.x`, `status(s)`, `for e in status` and
`array(status)` (the elements in declaration order, a new mutable array each time) — and in every type position.
Anything else written with the name is a compile error, and where a form above answers what was written, the hint
writes it:

| written | hint |
| --- | --- |
| `len(status)` | `array(status).len()` |
| `"x" in status` | `array(status).map(e => e.string()).contains("x")` |
| `keys(status)` | `array(status).map(e => e.string())` |
| `values(status)`, `x := status` | `array(status)` |
| `for name, e in status { }` | `for e in status`; its name is `e.string()` |
| `status[0]` | `array(status)[0]` |

A misspelt element is a compile error with a did-you-mean hint; `status()` is a compile error too — an enum has no
zero value. The rule is [P-34](design_principles.md#p-34-a-type-name-or-a-module-name-is-never-a-value).

`status(s)` is the exact inverse of `string(e)`: `status(string(e)) == e` for every element, and any other value
raises `conversion` (with a did-you-mean hint over the names). There is no non-raising form and no lookup by value —
values need not be unique; search the elements instead: `array(level).first_if(e => e.value() == 2)`.

- **An element** is immutable, equal only to itself — by identity: never to its name or its value, never to an
  element of another enum, also one spelled alike (where the types are known, a compile error:
  `status.pending == color.pending`, `s == "pending"` for a `status s`, hinted `s == status.pending`) — ordered by
  declaration within its enum (across enums the order operators raise), and neither true nor false: a boolean
  context raises, as for a function — compare it (`e == status.pending`), or, for an untyped `e` or a `status ?e`,
  test presence with `e != undefined` (a `status e` always holds an element, and the test is a compile error). No
  arithmetic, bitwise or concatenation operator takes one. `type_name(e)` is the enum's name and `e is status` tests
  it. The members are the universal ones — `string`, `format`, `array`, `copy`, `freeze`, `is_true` (which raises)
  — and `value` (the full contract: [reference/types/enum.md](reference/types/enum.md)).
- **Text only by rendering.** The name is what `string(e)`, `e.string()`, f-strings, `format`, `io.print`, `join`
  and `json.encode` write (decoding never produces an element); inside a printed container an element renders as
  its literal (`[level.low]`), as a string inside one renders with its quotes. Every position that uses text
  refuses an element, hinted to add `.string()` to the element: a dict or record key in every form (`d[e]`, `d[e] = x`, `e in d`,
  `d.contains(e)`, `d.remove(e)`, `get`, `pick`, a `count_by` / `group_by` key, `dict(pairs)`), `+` and `concat`
  with text, a text slot or parameter. The key is the name, written out: `d[e.string()]`.
- **One declaration, one type.** Each `type … = enum` statement is its own type, also in a function body however
  often it runs, and also when another enum has the same name and elements. A typed slot checks the enum itself:
  `color.red` and the string `"pending"` are refused by `status s`, and where two enums of one name meet, the
  refusal says where each is declared (`expects type status (declared at q.kvn:1:6), got status (declared at
  q.kvn:4:10)`).
- **Scope** is an alias's ([§ Type aliases](#type-aliases)): declared before use, block scoped, a same-block clash
  with a variable or another type statement is a compile error, an inner block may shadow it, a type name is never
  an enum's name. An alias of an enum (`type st = status`) names the type in type positions only: `st.pending`,
  `st("x")` and `array(st)` are compile errors. A source module may export an enum (`export type t = enum { … }`),
  which its importers reach through the module name as a builtin module's ([Modules](#modules)).
- **The word `enum`** is a keyword only right after `type name =`; everywhere else it is an identifier.
  `enum { … }` anywhere else — in a type expression beside other types, a parameter's or a result's type — is a
  parse error: an enum is declared by a type statement of its own. `type t = enum` without braces is a compile
  error (an enum lists its elements), and so is `enum` as a type (`enum x`, `func(enum e)`): the builtins'
  declarations write it for every enum's elements (an element's `copy()` answers an `enum`), a script names its own
  enum.
- **Encoding.** The binary value codec refuses an element (encode `string(e)`, read it back with `status(name)`);
  the bytecode carries every enum the program declares — its identifiers, names, value type and values — and names
  each builtin one it uses.

```go
type status = enum { pending, shipped }
type color = enum { red, pending }
x := status                          // Compile Error: 'status' is an enum type: … and is no value (hint: for its elements, write array(status))
y := status.pendng                   // Compile Error: enum 'status' has no element 'pendng' (hint: did you mean pending?)
type dup = enum { red, x as "red" }  // Compile Error: the name "red" is declared twice in enum 'dup': elements 'red' and 'x'
status.pending == color.pending      // Compile Error: '==' compares status with color: …
e := status.pending
e == color.pending                   // false -- e is untyped: decided at run time
status.pending < color.red           // Compile Error: '<' orders status and color: …
if status.pending { }                // Error: invalid_value
d := dict()
d[status.pending] = 1                // Error: invalid_index_type (hint: key by the element's name: add .string() to the element)
d[status.pending.string()] = 1       // d is dict({"pending": 1})
```

#### Builtin enums

A few enums are declared by Kavun itself, and a host may declare its own ([embedding.md](embedding.md#enums)). Such an
enum is named globally, as a builtin type is: no `import` and no declaration, in every type position and with every
form above (`rounding.half_even`, `rounding(s)`, `for e in rounding`, `array(rounding)`), its elements behaving as
every enum's do. One exists per process, so its elements are the same in every script and every decoded program;
the bytecode names it, and a program naming one this process does not declare is refused when decoded. A builtin
enum's name is always its identifier; where an element has a value, it is a frozen record of named fields (the type
pages list them). Kavun's own:

| enum | elements | what takes it |
| --- | --- | --- |
| [`rounding`](reference/types/rounding.md) | `ceiling` `floor` `down` `up` `half_down` `half_up` `half_even` (no values) | every rounding-mode parameter: `x.round(n, mode)`, the `_round` members, `fin`'s `(scale, mode)`; [`parse_rounding(s)`](reference/builtins.md#parse_rounding) reads one leniently |

A parameter declared with such an enum takes its elements only: its name as a string is refused, and the hint
writes the element (`rounding.half_even`) or the conversion of text read at run time (`rounding(s)`), which refuses
a name that is no element.

Every builtin enum has a **parse function**, `parse_x(s[, default])` — `parse_rounding` a builtin, the others in
their module (`calendar.parse_month`, `fin.parse_day_count`, …): the lenient reader of text from configuration or
from people. It compares `s` with each element's identifier and every text field of its value (and, for
`fin.day_count`, the market's other names), ignoring case, spaces, `_`, `-`, `/` and `.`; text that names no
element answers `default` when one is passed (an element or `undefined`), else raises `conversion`. The conversion
`T(s)` stays exact, and its hint names the parse call when that call would read the text.

```go
(2.345d).round(2, rounding.half_up)          // 2.35d
(2.345d).round(2, rounding(config_mode))     // a name read at run time, converted where it enters
(2.345d).round(2, "half_up")                 // Error: invalid_argument_type (hint: pass an element of the enum rounding: …)
rounding r = rounding.floor                  // a typed slot, as for a script's enum
parse_rounding("Half Even")                  // rounding.half_even
rounding("Half Even")                        // Error: conversion (hint: read it leniently: parse_rounding("Half Even"))
parse_rounding("bank", undefined)            // undefined
```

The name is a type's, so no type statement takes it (`type rounding = …` is a compile error). A variable, a
parameter or a host binding of the name hides the enum's forms in its scope — `rounding := 5` makes `rounding.up` a
read of the variable — while the name in a type position (`rounding r`, `func(rounding m)`) is always the enum.

#### Module enums

An enum may belong to a builtin module, and then its name is the module's name, a dot and its own:
`calendar.month`. A host's module may declare its own the same way ([embedding.md](embedding.md#enums)). Kavun's:

| enum | elements | value | what takes it |
| --- | --- | --- | --- |
| [`calendar.month`](reference/types/calendar_month.md) | `january` … `december` | `{number, short, long, quarter}` | answered by `d.month()` / `t.month()`; `calendar.month_number(m)`, `calendar.month_of(n)`, `calendar.parse_month(s)` |
| [`calendar.weekday`](reference/types/calendar_weekday.md) | `monday` … `sunday` (ISO order) | `{number, short, long}` | answered by `d.weekday()` / `t.weekday()`; `calendar.weekday_number(w)`, `calendar.weekday_of(n)`, `calendar.parse_weekday(s)` |
| [`calendar.frequency`](reference/types/calendar_frequency.md) | `annual` `semiannual` `quarterly` `monthly` `weekly` `daily` | `{per_year}` | `calendar.per_year(f)`, `calendar.parse_frequency(s)` |
| [`calendar.month_step`](reference/types/calendar_month_step.md) | `clamp` `keep_month_end` | none | the end-of-month rule of `add_months`, `add_years`, `months_since`; `calendar.parse_month_step(s)` |
| [`fin.timing`](reference/types/fin_timing.md) | `arrears` `advance` | none | the `timing` of `fin.payment`, `present_value`, `future_value`, `periods`, `rate`, `balance`, …; `fin.parse_timing(s)` |
| [`fin.banding`](reference/types/fin_banding.md) | `whole` `marginal` | none | the `rule` of a tiered table's `charge`, `rate`, `charge_parts`, `accrue`; `fin.parse_banding(s)` |
| [`fin.day_count`](reference/types/fin_day_count.md) | `act_360` `act_365` `act_366` `act_act` `nl_365` `thirty_360_us` `thirty_360_bond` `thirty_360_eurobond` `thirty_360_german` `thirty_360_isda` | `{market}` | every day-count `convention`: `fin.year_fraction_between`, `days_between`, `xnpv`, `xirr`, …; `fin.parse_day_count(s)` reads a market name, `fin.day_count_name(c)` writes it |

In a type position the name is written as it is, with no import (`calendar.month m`, `func(calendar.weekday w)`,
`x is calendar.month`). Its elements and the other forms above are reached through the module: a module name
declared `x := import("calendar")` (or `module x = import("calendar")`) — under any name — or the import written in
place ([Modules](#modules)). A declaration of the same name elsewhere (a parameter, a loop variable, an inner
`x := 3`) is another variable and changes nothing.

```go
cal := import("calendar")
cal.month.may                                // its text is `may`; a container's render names the enum: calendar.month.may
cal.month("may")                             // text -> element, exact, as rounding(s)
cal.parse_month("Sep.")                      // cal.month.september: the lenient reader
cal.month.may.value().quarter                // 2
array(cal.weekday).len()                     // 7
for f in cal.frequency { }                   // every form of an enum
import("calendar").month_step.clamp          // the import in place
calendar.month m = d"2026-05-01".month()     // a type position: no import needed
cal.weekday_number(d"2026-12-19".weekday())  // 6
```

The enum as a value is a compile error (`x := cal.month`, as `x := rounding`), and so is an assignment into an
element (`cal.month.may = 1`) and a destructuring target naming an enum (`month, weekday := import("calendar")`),
whose hint writes the enum through a module name visible there, or binds the module under its own name when that
name is free in the file, or else writes the import in place. A module exports no function named like one of its
enums, and no type statement takes a module's name (`type calendar = …` is a compile error).

### Conditional assignment (`?=`)

`x ?= y` assigns `y` to `x` only when a soft read of `x` (see [Soft reads](#soft-reads-xk-and-xname)) answers
`undefined`: `x` holds `undefined`, or the target `d[k]`, `r.k`, `a[i]` is a missing part or a part holding
`undefined`. Otherwise `x` is untouched. `y` is evaluated **only** when the assignment happens, and the target's
receiver and key are evaluated once. It is an assignment, never a declaration: a name no scope declares is a compile
error, as for `=`. For a variable, `x ?= y` is `x = x ?? y` (see [Absence fallback](#absence-fallback-)); for a
part it is the same with the soft read, `d[k] = d[?k] ?? y`, `r.k = r.?k ?? y`. Either way a target already holding
a value is not written at all.

```go
any x
x ?= 10            // x is undefined: x = 10
x ?= 20            // x is 10: nothing happens
n := 0
n ?= 5             // 0 is a value: n stays 0 (as "", false and [] do)
port := undefined
port ?= 8080       // 8080
any opts
opts ?= f()        // f() is called only when opts is undefined
limit ?= 10        // Compile Error: 'limit' is not declared

d := dict({a: 1})
d["a"] ?= 0        // present: untouched
d["k"] ?= 0        // missing: created
r := {}
r.port ?= 8080     // a record field, by selector
a := [undefined, 1]
a[0] ?= 5          // a holding undefined: [5, 1]
a[9] ?= 0          // runtime error: index_out_of_bounds — the write raises, as a[9] = 0 does
```

The write is the one `=` performs, with its errors (`not_assignable` on a frozen receiver, `index_out_of_bounds`
past the end of an array). `?=` is a statement with one target: there is no unpack form (`a, b ?= v` is an error,
as `a, b += v` is), and the target's slot takes no `?` mark — it is a write.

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

When the left-hand side is a target list — two or more targets, or a single rest target — and the
right-hand side is a single expression, `=`/`:=` destructures that value instead of performing an ordinary
assignment. A single plain name (`a = expr`) is always an ordinary assignment.

A target list reads like a parameter list. Each target is one of:

| target | by position | by name |
| --- | --- | --- |
| `name` | the next position, `v[i]` | the key (field, member) `name` |
| `_` | the next position, taken and discarded | nothing |
| `?name` | the next position, `undefined` when the value ends before it | the key `name`, `undefined` when absent |
| `...name` | all that is left, `v[i:]` in the value's type, possibly empty | the value without the named keys |
| `..._` | all that is left, discarded | nothing |

```go
a, b := [1, 2]                         // exact: a=1, b=2
a, _, c := [1, 2, 3]                   // '_' is exactly one position
a, ?b := [1]                           // b is undefined
a, ...rest := [1, 2, 3]                // rest is [2, 3]
a, ..._ := [1, 2, 3]                   // the tail discarded
first, ...rest := "hello"              // 'h', "ello" — the rest keeps the value's type
name, ?email := user                   // by name; email is undefined when user has none
name, ...others := user                // others is user without name
hypot, pi := import("math")            // a module, by name
```

Targets are plain identifiers (or `_`) behind their marks — selectors and indexed targets (`a.b, c = ...`) are not
supported. A rest target is last and single, and never soft (`...?name` is a compile error: a rest is never
absent, only empty). `?` marks a target only in a target list: a lone `?x = v` is a compile error, and `?` on a
value is the soft-slot error. A target takes no size: an expression before `...` (`4...y`) is a parse error.
Fixed-width fields are cut by the sequence members `cut` and `cut_exact` (on `string`, `bytes`, `runes`, `array`)
and then unpacked: `cut(w1, …, wk)` answers the k pieces of those widths and what remains, `cut_exact` exactly the k
pieces and raises unless they cover the value. Each width is one argument; a layout held in an array is spread into
the call:

```go
y, m, d := "20261201".cut_exact(4, 2, 2)        // "2026", "12", "01"
magic, ver, flags, payload := data.cut(4, 1, 2)  // three header fields, then the rest of the bytes
layout := [4, 2, 2]
y, m, d = "20261201".cut_exact(layout...)       // the same, spread
```

**Which reading.** The value decides, when the statement runs: a value whose type has positions (`array`,
`string`, `bytes`, `runes`, `range`, an embedder sequence) is destructured by position; a `dict`, a `record` or a
module by name (a module decided when the script compiles). Anything else raises `invalid_unpack_type`.

**By position, the count is exact.** Without a rest target the value must hold exactly the positions the list
takes; with one, at least that many. Too many or too few raises `unpack_count`, naming both counts. A soft
target's position may be past the end of the value — but a soft target never excuses extra elements, and a strict
target after a missing position still raises:

```go
v := [1, 2, 3]
a, b := v                   // runtime error: unpack_count: (unpack) expected 2 positions, got array of length 3
a, b, c, d := v             // runtime error: unpack_count
a, b, ..._ := v             // the explicit spelling of "the first two"
a, ?b := v                  // runtime error: unpack_count — expected 1 to 2 positions
a, ?b, c := [1]             // compile error: (unpack) expected 3 positions, got array of length 1 — c is strict
a, ?b, ?c, ?d := v          // d is undefined
```

When the count of positions is written out — an array literal, or a key list whose keys are all plain literals
(`d["x", "y", "z"]`, `d["x",]`, `r.(a, b)`, each answering one element per key), a mismatch is a compile error with
the same message; anything computed (a variable, a call, a key that may be a list) is checked when the statement
runs.

These compile-time checks — the counts that literals prove here and in a multi-write, the names read from a
module — read the source as written: a statement inside a branch or a function that never runs is
checked too (`if false { a, b := [1] }` does not compile). Such an error stops the compile, so it is never something
`recover()` can catch.

One position reads as `v[i]` does: an array's element, a `rune` of a string or of runes, a `byte` of bytes, an
`int` of a range. A rest target binds a part in the value's own type — `string`, `bytes`, `runes`, `array` — a new
value; a range has no slice, so its rest is an array (`a, ...r := 0..4` → `r` is `[1, 2, 3]`).

**By name**, each plain target reads the key named like it, exactly as `v["name"]` does (a module's export as
`m.name` does), so a missing one **raises** `key_not_found` for a dict or a record; `?name` binds `undefined`
instead. Keys not named are ignored. `...name` binds a new `dict` (or `record`) without the keys the list names,
soft names included. `_` and `..._` read nothing.

```go
a, b := {a: 1, b: 2, c: 3}        // a=1, b=2 - "c" is never read
a, b := {a: 1, c: 2}              // runtime error: key_not_found - "b" is not a key of the right-hand side
a, ...r := dict({a: 1, b: 2})     // r is dict({b: 2})
hypot, pi := import("math")       // hypot=math.hypot, pi=math.pi
hypot, nope := import("math")     // compile error: module 'math' has no member 'nope'
m := import("math")
hypot, e := m                     // a module name destructures the same way
hypot := import("math").hypot     // one name: a plain selector
```

A module's names are known when the script is compiled, so on a module (`import("<name>")` or a module name) a
missing name, a soft target `?name` and a named rest are compile errors ([Modules](#modules)). The module grant is
unchanged — the `import` is what is granted. A source module destructures the same way, by the names it exports.

**Evaluation order, all or nothing.** The right-hand side is evaluated first; then the count (by position) or the
target forms (by name) are checked, then the parts are read, and only when every part has been read are the
targets assigned. A raise at any point leaves every target as it was. The right-hand side sees the names as they
were before the statement: a target of `:=` is declared after it.

**`_` discards a target.** It is never a real variable — it cannot be read back, and it may appear more than once
in the same statement. Any other repeated name on the left is a compile error. By position `_` still takes its
position (and counts toward the exact count); by name it performs no lookup at all:

```go
a, _, c := [1, 2, 3]     // a=1, c=3 - position 1 is still counted
a, _ := {a: 1}           // a=1 - no key lookup happens for the "_" position
a, c, c := [1, 2, 3]     // compile error: 'c' used more than once in destructuring assignment
```

This is also why a plain `_ = expr` / `_ := expr` (a single discarded target, not destructuring at all) is a no-op:
the right-hand side is still evaluated for any side effects, but nothing is stored, and `_` can never be read back
afterward.

**Declared targets.** Every target of a list is new, or every target is existing. A list declares with types the
way one name does — the typed form of a target is its type followed by the untyped form unchanged — and its typed
targets are [typed variables](#typed-variables); existing typed variables are checked the same way. The checks run
before the first store, so a refused part leaves every target as it was:

| statement | meaning |
| --- | --- |
| `q, r := divmod(17, 5)` | both new, untyped |
| `q, r = divmod(17, 5)` | both existing; typed ones are checked |
| `int q, int r = divmod(17, 5)` | both new, typed |
| `int q, any r = divmod(17, 5)` | both new; `r` untyped |
| `int q, _ = divmod(17, 5)` | `_` ignores the value at its position; it takes no type |
| `string name, int age = person` | by name, from a dict or a record |
| `int a, int ?b = v` | a soft target: a miss answers `undefined`, which `?` lets the slot hold; a value that is there is checked as an int |
| `int head, int ...tail = xs` | a typed rest: each remaining element is checked; `tail` holds the converted values |
| `int q, r = divmod(17, 5)` | parse error: where one target declares, every named target declares |
| `int q, r := divmod(17, 5)` | parse error: `:=` declares untyped names |

A typed rest takes the elements of an array: the rest of a `string`, `bytes` or `runes` value (in its own type) or
of a `dict` or `record` is refused with `invalid_type`.

The type of a typed rest is a contract on its elements, kept by every later store into the variable too — `=`, a
compound assignment, a destructuring or a parallel assignment, a store from a closure or a deferred function: the
value must be an array, and each element is checked and converted (`tail = [4, true]` holds `[4, 1]`; `tail = ["x"]`
raises `(tail) expects type int, got string`; `tail = 5` raises `(tail) a typed rest takes the elements of an array,
got int`). The variable holds an array, so `array a = tail` takes it as is and `int n = tail` is refused. A write
into a part (`tail[0] = "x"`) and an in-place member (`tail.push_in_place("x")`) are not checked: a declaration
never looks inside a value, so only a store into the variable itself keeps the contract. A typed rest parameter
(`func(int ...xs)`, § Typed parameters) is the same contract.

### Variable scope and shadowing in block initialization

In `if` and `for` statements, plain `=` and `:=` create different scope contexts:

```go
x := 0
y := 0
if x = 10; x > 0 {
    y = 1
} else {
    y = 2
}
// x == 10, y == 1 (= modifies outer x)
```

vs

```go
x := 0
y := 0
if x := 10; x > 0 {
    y = 1
} else {
    y = 2
}
// x == 0, y == 1 (:= declares new local x in if block)
```

In the first example, `x = 10` assigns the outer `x` — an assignment never declares. In the second
example, `x := 10` declares a new local variable `x` confined to the if block scope. The outer `x` remains unchanged.

#### Headers share scope with their own block

A *header* — a function's or lambda's parameter list and a function's named result, an `if`'s init clause, a `for`'s
init clause, or a `for ... in` loop's key/value names — shares **one scope** with the block(s) it introduces. A name
declared by a header cannot be redeclared with `:=` or a type name directly in that block; use `=` to reassign it
instead:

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
y := 0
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
out := x       // 1: the outer x was never touched
```

### Shadowing builtins

Builtin functions (`len`, `copy`, `int`, `string`, etc.) behave like pre-seeded global values: they may be shadowed
via `:=` in any scope, the top level included. A builtin has no storage, so `=` on its name is a compile error
(`cannot assign to builtin 'len'`, hint `declare it: len := …`).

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

Shadowing is **per-script** and does not affect:

- the original builtin registry inside the VM (a single VM running multiple scripts is unaffected — each script
  compiles against a fresh symbol table);
- imported modules (each module compiles with its own table seeded from the original builtins);
- already-emitted bytecode at earlier call sites in the same script (a reference compiled before the shadowing line
  still resolves to the original builtin).

Compound assignments (`+=`, `-=`, etc.) on a builtin name remain a compile error, since builtins have no addressable
storage to read-modify-write.

One exception: the `low..high` range literal (see [Range literals](#range-literals)) is sugar for `range(...)` but is
not itself a reference to the identifier `range`, so shadowing `range` has no effect on it — only on `range(...)`
written out explicitly.

## Expressions

Kavun has arithmetic, comparison, logical, bitwise and membership operators, and the conditional value.

```go
x := if 10 > 5 then "yes" else "no"
found := "el" in "hello"      // true - substring check
found2 := 2 in [1, 2, 3]      // true - element check
has_key := "a" in {a: 1}      // true - key check
missing := "z" not in "hello" // true - negated membership check
```

### Operator precedence

From lowest to highest:

| Level | Operators                                 |
| ----- | ----------------------------------------- |
| 1     | `\|\|`                                    |
| 2     | `&&`                                      |
| 3     | `==` `!=` `<` `<=` `>` `>=` `in` `not in` `is` |
| 4     | `??` (absence fallback, see below)        |
| 4.5   | `..` (range literal, see below)           |
| 5     | `+` `-` `\|` `^`                          |
| 6     | `*` `/` `%` `<<` `>>` `&` `&^`            |

Unary operators: `-`, `+` (the numeric identity: answers on the types `-` answers on — `int`, `float`, `decimal`, `byte` — and raises `invalid_unary_operator` on any other), `!`, `^` (bitwise complement). The conditional value
`if c then a else b` is not in the table: it extends as far as it can ([Conditional value](#conditional-value-if--then--else)). The
range literal `..` binds tighter than `??`, the comparisons, `in` / `not in`, `&&` and `||`, so the range is their
operand: `3 in 0..5` is `3 in (0..5)`, `x == 0..5` compares `x` with the range, and `n < 1..5` is `n < (1..5)` (a
runtime error, since a range isn't comparable with `<`). A bound or step is an operand, a unary expression (`-n..n`)
or anything parenthesized — an arithmetic or bitwise operation next to `..` takes parentheses (`1..(n+1)`,
`(a * 2)..b`), and so does `??` (below). `..` does not chain: `0..5..7` is a parse error.

**An expression has one reading.** An operand of a comparison is never itself a comparison written without
parentheses: `a < b < c`, `a == b == c`, `a in xs == true` are parse errors, because each has two readings —
`a < b && b < c` in mathematics, `(a < b) < c` by evaluation order. So is `x > 0 & y > 0`, which by the levels above
parses `x > (0 & y) > 0`. An unparenthesized `!` operand of a comparison is refused the same way: `!x > 0` reads
`!(x > 0)` in some languages and `(!x) > 0` in others. Unary `-` is unaffected (`-x > 0`). `??` written without
parentheses next to `&&`, `||`, a comparison or `..` is refused too: `a ?? b || c` reads `(a ?? b) || c` or
`a ?? (b || c)`, `0..d.?n ?? 10` reads `0..(d.?n ?? 10)` or `(0..d.?n) ?? 10`. So is an operation as a range bound:
`1..n+1` reads `1..(n+1)` or `(1..n)+1`, `1 + 1..4` reads `(1 + 1)..4` or `1 + (1..4)`. A conditional value inside another expression or as a condition takes parentheses too
(`1 + if c then a else b * 2` reads two ways). Parentheses make one reading, and `&&` / `||` join comparisons; the error's hint writes the forms
from your operands:

```go
a < b && b < c       // each pair
(a < b) == c         // the result of a < b compared with c
(x > 0) & (y > 0)    // bool & bool: AND, both sides evaluated
!(x > 0)             // the comparison negated
(!x) > 0             // the negation compared
flags & 4 == 0       // (flags & 4) == 0 -- one comparison, one reading
(d.?n ?? 0) > 5      // the fallback compared
1..(n+1)             // the sum as the high bound
0..(d.?n ?? 10)      // the fallback as the high bound
3 in 0..5            // 3 in (0..5) -- the range is the operand, one reading
a < b < c            // Parse Error: comparisons do not chain
!x > 0               // Parse Error: a '!' operand of a comparison takes parentheses
a ?? b || c          // Parse Error: '??' next to '&&', '||', a comparison or '..' takes parentheses
0..d.?n ?? 10        // Parse Error: '??' next to '&&', '||', a comparison or '..' takes parentheses
1..n+1               // Parse Error: an operation as a range bound takes parentheses
1 + (if c then a else b)  // the conditional value as an operand
1 + if c then a else b    // Parse Error: a conditional value inside another expression takes parentheses
```

### Absence fallback (`??`)

`a ?? b` answers `a` unless it is `undefined`, and then `b` — `b` is evaluated only then. `a ?? b ?? c` answers the
first that is not `undefined`, left to right. It tests `undefined` and nothing else: `0`, `""`, `false`, `[]` and an
`error` value are values, and answered. A strict read on its left still raises on a miss — the soft read is what
answers `undefined` for a part that may be missing:

```go
0 ?? 10                       // 0 -- a value, however falsy
undefined ?? 10               // 10
d := {port: 8080}
d.?host ?? "localhost"        // "localhost" -- the soft read answers undefined on a miss
d.?port ?? 80                 // 8080
d.?a ?? d.?b ?? 0             // the first that is not undefined
limit := d.?limit ?? f()      // f() is called only when d has no limit
d.host ?? "localhost"         // runtime error: key_not_found -- a strict read raises before ?? sees it
```

`??` binds looser than arithmetic (`a ?? b + 1` is `a ?? (b + 1)`); next to `&&`, `||`, a comparison or `..` it
takes parentheses (`(d.?n ?? 0) > 5`, `0..(d.?n ?? 10)`), and the error's hint writes them around the `??`. There is no `??=` (a parse
error whose hint writes `x ?= v`): `x ?= v` is `x = x ?? v` for a variable, and `d[k] = d[?k] ?? v` /
`r.k = r.?k ?? v` for a part, with the soft read ([Conditional assignment](#conditional-assignment-)).

### Conditional value (`if … then … else`)

`if c then a else b` answers `a` when `c` is true and `b` otherwise; only the chosen one is evaluated. `c` is read by
its truthiness, as the `if` statement reads its condition (a function or NaN raises). `else` is required, and
`else if` chains. The statement `if c { … }` chooses what to do; this form chooses a value:

```go
rate := if income > 50000 then 0.2 else 0.1
tier := if score > 700 then "A" else if score > 600 then "B" else "C"
abs := x => if x < 0 then -x else x
total := 1 + (if member then 0 else fee)
```

It starts where an expression starts — after `:=`, `=`, `return`, `=>`, in a call argument, an element, a field
value, an index key or slice bound (`xs[if c then 0 else 1]`), an f-string's `{…}` — and its last branch extends as
far as it can: `if c then a else b + 1` adds 1 to `b` only. So where something could follow it, it takes
parentheses: as an operand of an operator, as a condition (`if (if a then b else c) { … }`, the condition of a
loop or of another conditional value), and as an `if` written directly in a `then` branch
(`if a then (if b then x else y) else z`). `then` is a keyword only right after the condition; it stays usable as a
name.

A line may break before or after `then` and `else`, so a chain is written one arm per line:

```go
tier := if score > 700 then "A"
        else if score > 600 then "B"
        else "C"
```

At a statement's start, `if c then a else b` is the form used as a statement — `if ok then save() else log()` —
and takes no init statement; `if c { … }` is the `if` statement, whose `else` stays on the line of its `}`. A `{`
after `then` or `else` is a record literal (`cfg := if dev then {debug: true} else {debug: false}`); statements go in
the `if` statement's blocks, and a record that fails to parse there says so.

There is no `c ? a : b`: it is a parse error whose hint writes `if c then a else b` from your operands.

```go
x := if c then 1 else 2 + 3       // 1, or 5 -- the last branch takes `+ 3`
x := (if c then 1 else 2) + 3     // 4 or 5
x := 1 + if c then 2 else 3       // Parse Error: a conditional value inside another expression takes parentheses
x := if a then if b then 1 else 2 else 3   // Parse Error: a conditional value written in a 'then' branch takes parentheses
if if a then b else c { }         // Parse Error: a conditional value as a condition takes parentheses
x := c ? 1 : 2                    // Parse Error: there is no '? :' operator
```

### The type test (`x is T`)

`x is T` answers whether the value of `x` is of a type `T` lists — a `bool`, never an error. `T` is a type
expression as a declaration writes it ([§ Type expressions](#type-expressions)): a builtin type, a type a module
owns (`fs.file`), a host type, several joined by `|`, a [type alias](#type-aliases), an [enum](#enums) — and
`undefined`, which is a type in a test:

```go
x := 1
x is int                  // true
x is int | float          // true
x is float                // false -- the value's own type: nothing is converted
b := true
b is int                  // false -- a bool is 0 / 1 where a number is expected, but its type is bool
c := 'a'
c is string               // false
f := len
f is function             // true -- every kind of function
u := undefined
u is undefined            // true
u is int | undefined      // true
type number = int | float | decimal
x is number               // true
type status = enum { pending, shipped }
type color = enum { red }
s := status.pending
s is status               // true
s is color                // false
```

- **Exact.** The test asks for the value's own type — the one `type_name(x)` names, `function` for every kind of
  function — and never converts: a `bool` is never an `int`, an `int` never a `float`, a
  `rune` never a `string` and a `byte` never an `int`, although a slot of those types takes such a value converted
  ([§ Type expressions](#type-expressions)); with a literal operand such a test is a compile error (below). An enum's element is of its own enum only, by identity: two enum declarations
  are two types, also when their names are the same. A value of a host type is of the type its host registered.
- **`undefined` is a type here.** A test has no slot for `?` to mark, so `undefined` is written as a type:
  `x is undefined`, `x is int | undefined`. `x is ?int` is a compile error whose hint writes `x is int |
  undefined`. `x is undefined` answers what `x == undefined` answers. `any` alone answers `true`; `enum` is no type
  a script writes, here as in every type position.
- **A comparison.** `is` binds as the comparisons do (level 3 of [Operator precedence](#operator-precedence)):
  `n + 1 is int` tests the sum, `x is int && x > 0` joins two tests. It has one reading, so the forms with two
  are parse errors whose hints write the parentheses: a chain (`x is int is bool`, `x is int == true` → `(x is
  int) == true`), an unparenthesized `!` operand (`!x is int` → `!(x is int)`) and `??` (`d.?n ?? 0 is int` →
  `(d.?n ?? 0) is int`). The type ends at its last name, so an operator after the test takes parentheses too:
  `x is int & y > 0` is a parse error; written `(x is int) & (y > 0)` it joins two `bool`s. There is no `is not`: the test is negated with `!`,
  `!(x is int)`.
- **Decided by the declarations.** Where the compiler knows the operand's type — the operands [comparisons between
  declared types](#comparisons-between-declared-types) knows: a literal, a typed variable, parameter or result, an
  enum element, a builtin's declared result, a `bool` expression — and no value of that type is of `T`, the test
  is a compile error. A test that is always true is allowed. An operand whose type it does not know (an untyped or
  `any` variable, an element, a call of a script function or a member) is tested at run time. The check reads the
  source as written: the same at every optimization level.

```go
int n = 1
n is int                  // true -- always, and allowed
n is string               // Compile Error: 'is' tests int for string: a value of int is never a value of string
n is undefined            // Compile Error: … -- an int slot always holds a value
int ?m
m is undefined            // true
1 is float                // Compile Error -- the literal's type is known
x is ?int                 // Compile Error (hint: write x is int | undefined)
!x is int                 // Parse Error: a '!' operand of a comparison takes parentheses (hint: write !(x is int))
```

The questions about a value that are no type — can it be called, iterated, changed through this reference, is it a
view, is it true — are the builtins `is_callable`, `is_iterable`, `is_immutable`, `is_view` and `is_true`
([builtins](reference/builtins.md)).

### Complete operator list

| Category                   | Operators                                                  |
| -------------------------- | ---------------------------------------------------------- |
| Arithmetic and bitwise     | `+` `-` `*` `/` `%` `&` `\|` `^` `<<` `>>` `&^`            |
| Comparison and logical     | `==` `!=` `<` `<=` `>` `>=` `&&` `\|\|` `!`                |
| Membership                 | `in` `not in`                                              |
| Type test                  | `is`                                                       |
| Conditional value          | `if` … `then` … `else` …                                   |
| Absence fallback           | `??`                                                       |
| Range literal               | `..` `..:`                                                 |
| Assignment and declaration | `=` `:=`                                                   |
| Conditional assignment     | `?=`                                                       |
| Compound assignment        | `+=` `-=` `*=` `/=` `%=` `&=` `\|=` `^=` `<<=` `>>=` `&^=` |
| Increment and decrement    | `++` `--`                                                  |
| Variadic spread in calls   | `...`                                                      |

Numbers mix only where nothing is lost: `int` with `float` answers a `float`, `int` with `decimal` a `decimal`
(`float` with `decimal` raises). A `bool` is the int `1` / `0` and a `byte` its value wherever a number is expected —
on either side of arithmetic and ordering, in an index, a slice bound, the `*` count, a time / date offset (a
`bool` is a rune offset too) — and the result takes the other side's type; two bools add as ints. A byte with a byte
stays modular for `+`, `-`, the bitwise operators and the shifts; `*`, `/` and `%` between two bytes raise
([byte](reference/types/byte.md#operators)). `&`, `|` and
`^` between two bools are AND, OR and XOR (both sides evaluated; `&&` / `||` short-circuit and read any operand by
its truthiness); a bool next to an int there raises, so `member & x > 0` — which reads `(member & x) > 0` — is refused:

```go
true + 1                 // 2
(3 > 0) * 10.25d         // 10.25d
true + true              // 2
-true                    // -1
1 + byte(255)            // 256 -- the richer type wins; byte(255) + byte(1) is byte(0)
"ab" * true              // "ab"
true & false             // false
true & 1                 // runtime error: invalid_binary_operator: bool & int
```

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

`+` on a sequence is concatenation, exactly the `concat` member: text + text or a symbol, and `array + array`
only — `[1, 2] + [3]` is `[1, 2, 3]`, while `[1, 2] + 3` raises (one element is added with `push`), and so does an
array on the right of anything that is not an array (`3 + [1, 2]`). `-` (and `-=`) is not defined on `array`,
`string`, `runes`, `bytes` or `dict` — what it would remove has no one reading — and raises, its hint naming
`remove`; it stays on numbers, `date` and `time`. `in` is the `contains` member: `y in x` tests whether `y` is one
element of `x` (a key of a dict, a symbol or a piece of a text), whatever `y`'s type, found by `==` on an array
(`"1" in [1]` is `false`); on text an `int` raises (not every int is a code point: `rune(97) in "abc"`), and a
dict or record key is text, a `rune` or a `byte` (`1 in d` raises: `string(1) in d`). `*` is `repeat`'s operator form on the four
buildable sequences (`array`/`string`/`runes`/`bytes`) — `x * n` is `x.repeat(n)`, the right operand being a
**count**, not an element: an `int`, a `byte`, or a `bool` (the count 0 / 1); text, a `float` and a `decimal` raise
`invalid_binary_operator` whatever their value (`"ab" * "2"`, `"ab" * 2.0` — write `x.repeat(int(n))`), and so does a
type that is no count; there is no reflected `n * x`, and element-wise arithmetic is reserved for a future dotted family
(`.+ .- .* ./`).
An `undefined` operand answers only questions about itself: `==` and `!=`, `??`, and truthiness (`!`, `&&`, `||`,
`if`, `if … then … else`) answer as they do for any value; `undefined in xs` answers on an array (an element like any other), while
text, a dict and a range refuse `undefined` as any argument of the wrong type (`invalid_argument_type`). Every
other operator that needs the value raises — `invalid_binary_operator` with `undefined` on either side (`undefined + 1`,
`"a" + u`, `u < 18`), `invalid_unary_operator` for `-u`, `+u` and `^u` — and so do the compound assignments and `++` /
`--` built on them. A member built on an operator follows it, and on a one-element receiver, where it runs no
operator, answers that element: `[undefined].sum()` is `undefined`, `[undefined, 1].min()` and `[undefined].avg()`
raise. Test for absence first (`x != undefined && x < 3`) or replace it with a default
(`x ?? 0`, `d.get("k", 0)`, `x ?= 0`, `x.int(0)`); an f-string formats `undefined` as `undefined`. An `error`
operand raises too. Use `.string()`, an f-string (`f"value: {42}"`), or `format()` (the builtin, or the member
`x.format()`) to convert explicitly. See
[Type Reference](types.md) for the full cross-type operator map and
[Extending types: operators](extending_types.md) for the dispatch mechanism behind it.

A container's parts are read and written through a small family of forms, each described below:

| form | reads or writes |
| --- | --- |
| `x[k]`, `x.name` | one part; a miss raises |
| `x[?k]`, `x.?name` | one part, `undefined` on a miss ([Soft reads](#soft-reads-xk-and-xname)) |
| `x[k1, ?k2, ks]`, `x[k,]`, `x.(a, ?b)` | an `array` of the parts, one per key — also for one key with a comma, or one name; a list of keys spliced in ([Key lists](#key-lists-xk1-k2)) |
| `x@(k1, ?k2, ks)` | `x` narrowed to the parts, in its own type — also for one key; a soft miss left out ([Subset access](#subset-access-xk1-k2)) |
| `x[lo:hi]`, `x[?lo:?hi]` | a slice; strict bounds, a `?` bound clamps ([Slices](#slices)) |
| `x.get(k \| ks[, default])`, `x.pick(ks[, default])` | the member twins of `x[…]` and `x@(…)`, with a default at a miss |
| `x[k] = v`, `x.name = v` | writes one part |
| `x[k] ?= v`, `x.name ?= v` | writes one part when a soft read of it answers `undefined` ([Conditional assignment](#conditional-assignment-)) |
| `x[k1, k2, ks] = v`, `x[k,] = v`, `x.(a, b) = v` | writes the positions of `v` into the parts, all or nothing ([Multi-write](#multi-write-xk1-k2--v)) |
| `a, _, ?b, ...rest := v` | binds the parts of `v` to names ([Destructuring assignment](#destructuring-assignment)) |

A read of a missing part raises, for every receiver: an index outside a sequence (`index_out_of_bounds`), a key a
dict does not hold or a field a record does not hold, by index or by selector (`key_not_found`), a name a type does
not answer (`invalid_selector`), any index or field of `undefined` (a name a module does not export is a compile
error). Where a missing part is an
acceptable answer, mark the read soft (below), or test for a key first with `in` (`"k" in d`). A compound
assignment reads before it writes, so `d["k"] += 1` raises on a missing `k`; a plain assignment `d["k"] = v`
creates it, and `d["k"] ?= v` creates it only when it is missing.

#### Soft reads (`x[?k]` and `x.?name`)

A `?` in front of the key of an index, or in front of the name of a selector, marks that one slot **soft**: a miss
answers `undefined` instead of raising. The `?` belongs to the slot — it is not an operator and never a value
(`i := ?1`, `f(?x)`, `[?1]` are errors). In a key list each key is a slot of its own (`d["a", ?"b"]`, see
[Key lists](#key-lists-xk1-k2)). The one other slot it marks is a target of a destructuring list, `a, ?b := v`
(see [Destructuring assignment](#destructuring-assignment)).

```go
d := dict({a: 1})
d[?"zz"]           // undefined
d[?"a"]            // 1
a := [10, 20]
a[?9]              // undefined — a position outside the sequence
a[?-1]             // 20
r := {a: 1}
r.?zz              // undefined
undefined[?0]      // undefined — undefined has no parts
import("math").?zz // undefined — on every receiver, member-reading ones included
[1].?len           // the bound member, as [1].len
```

A soft slot covers a **miss** only — a position outside the sequence, a key or field not held, a name the value does
not answer, any part of `undefined`. Anything else still raises:

```go
a[?"x"]            // runtime error: invalid_index_type — a key of the wrong type is no miss
(5)[?0]            // runtime error: not_accessible — a value with no parts
```

Each step of a chain is soft only where it is marked:

```go
r.?zz.b            // runtime error: invalid_selector — r.?zz is undefined, and .b reads it strictly
r.?zz.?b.?c        // undefined
```

A call on a soft selector is an ordinary call of whatever the soft read answered: `[1, 2].?len()` calls the member
(`2`), `{f: g}.?f(x)` calls the field's function, and `r.?zz()` with no `zz` calls `undefined`, which raises
`not_callable`.

`?` marks a read only: in an assignment target the written slot takes no `?` — `d[?"k"] = v`, `r.?k = v`,
`a[?0] += 1`, `a[?0]++` are compile errors. A soft read inside the target is a read like any other: `x.?a.b = 1`
writes `.b` on whatever `x.?a` answers. A slice is a read only — there is no slice assignment (`a[0:2] = v` is a
compile error).

#### Key lists (`x[k1, k2]`)

`x[k1, k2, …]` reads several parts at once and answers an **array** of them, one element per key, in key order —
each exactly what the single read `x[k]` answers, with its key reading, its bounds and its miss. Every value that
has a single read takes it: an array answers its elements, a string or runes its runes, bytes its bytes, a range its
ints, a dict or a record its values. A module reads by name only, never by key ([Modules](#modules)).

```go
a := [10, 20, 30, 40]
a[0, 2]                       // [10, 30]
"hello"[0, 4]                 // ['h', 'o'] — runes; the same-type part of a string is a slice, "hello"[0:2]
dict({x: 1, y: 2})["y", "x"]  // [2, 1]
x, y := dict({x: 1, y: 2})["x", "y"]   // read and rename in one step: the array unpacks
```

An `array` or a `range` among the keys is a **list of keys**: it contributes its elements (the key list is flat).
So `x[[i, j]]` is `x[i, j]`, `x[0, 5..8]` reads four parts, and inside the brackets `lo..hi` is the range — a list
of keys, never a slice (a slice is spelled with `:`, see [Slices](#slices)). One list makes the result an array even
for one key or none: `x[[i]]` is `[x[i]]`, `x[[]]` is `[]`. Lists are spliced at the comma level only: a list held
by a list raises `invalid_index_type`. Text in the slot — a string, bytes or runes — is always one key: a key of a
dict or a record (which also takes a `rune` or a `byte` as its text, never a number or a `bool`), and no position of
a sequence (`a["1"]` raises; positions are an `int`, a `byte`, a `bool`). Duplicate
keys are read twice. An empty list reads no key at all, so `x[[]]` answers `[]` on any receiver — one with no parts
too (`(5)[[]]`, `undefined[[]]`).

A **trailing comma** after one key makes it a key list of one: `x[k]` is the single read and answers the part
itself, `x[k,]` answers an array holding it — `x[[k]]` spelled without the inner brackets. The comma changes the
shape only after one key: `x[k1, k2,]` is `x[k1, k2]`. A list item still splices, so `x[ks,]` is `x[ks]`. `x[,]`,
`x[,k]` and `x[k,,]` are parse errors, and a slice takes no comma (`x[lo:hi,]` is refused as a slice among keys).

```go
a[1]               // 20
a[1,]              // [20]
a[?9,]             // [undefined]
d := dict({x: 1})
d["x",]            // [1]
```

Every key is evaluated first, left to right, before any part is read: `a[9, f()]` calls `f`, then raises
`index_out_of_bounds` for `9`.

```go
a[[0, 2]]          // [10, 30]
a[1..3]            // [20, 30]
a[0, 2..4]         // [10, 30, 40]
a[[]]              // []
a[[0, [1]]]        // runtime error: invalid_index_type — a list cannot hold a list
"hello"[0..2]      // ['h', 'e']
```

A `?` before a key makes that key soft, a `?` before a list makes every key of it soft: a soft miss answers
`undefined` at its position — the result always holds one element per key. A strict miss raises the single read's
error for the first missing key, in key order; an error that is not a miss (a key of the wrong type, a value with no
parts, for any key it reads) raises whatever the marks say. On `undefined` every key is a miss.

```go
a[0, ?9]           // [10, undefined]
a[?[0, 9]]         // [10, undefined]
a[?2..6]           // [30, 40, undefined, undefined]
a[0, 9]            // runtime error: index_out_of_bounds
x, ?y := dict({x: 1})["x", ?"y"]   // y is undefined
undefined[?0, ?1]  // [undefined, undefined]
```

The result's length is known only at run time: a key list whose lists hold more keys than the sequence limit (see
[vm.md § Limits](vm.md#limits)) raises `invalid_value` before anything is allocated.

A module takes no key: `m["name"]`, `m[k]` and a key list on a module are compile errors (`module 'm' has no names
computed at run time`, hint `read it by name: m.name`), and its names are known when the script is compiled, so a
name it lacks in a selector, a name form, a subset access or a destructuring is a compile error
(`import("math").(pi, zz)`: `module 'math' has no member 'zz'`), and a `?` on a module's name is one too.

The **name form** `x.(a, ?b, …)` is the selector read pointwise: `[x.a, x.?b, …]` — always an array, also for one
name (`r.(x)` is `[r.x]`). What follows the `.` is a list of names, as a parameter list is: each item is a selector
name, optionally marked `?` — no expressions, no literals, no lists (`x.(1)`, `x.("a")` are parse errors; the key
list `x[k1, k2]` reads keys). A trailing comma is accepted and changes nothing; `x.()` is a parse error, and so is
`x.?(a)` — the `?` goes on a name, `x.(?a)`. Whatever the selector reads, the name form reads: a record's fields, a
module's exports, a bound member where the selector answers one:

```go
r := {x: 1, y: 2}
r.(y, x)                      // [2, 1]
r.(x, ?zz)                    // [1, undefined]
r.(x)                         // [1]
h, p := import("math").(hypot, pi)
[1, 2].(len, first)           // two bound members
```

The name form binds as tightly as a selector and chains like one (`r.(x, y).len()`, `r.(x, y)[0]`, a next line
starting with `.(`); a call after it calls what it answers — `x.(a)(1)` calls the array `[x.a]` and raises, while
`x.f(a, b)` stays the member call.

#### Subset access (`x@(k1, k2)`)

`x@(k1, k2, …)` answers `x` **narrowed** to those parts, in the receiver's own type: what follows `@` is a
parenthesised list of exactly the items of the key list of `x[…]` — the same keys and lists of keys, the same
per-key `?`, the same reads and raises — and the parts are rebuilt into a value of `x`'s type instead of an
array. A positional result (array, string, bytes, runes, and the array of a range) holds its parts in key order, a
repeated key repeated; a dict or a record result is ordered by key, like every dict and record, and a repeated key
is held once. Even one key gives a container (`"hello"@(1)` is `"e"`), and an empty list the empty one.

```go
"hello"@(4, 0, 0)          // "ohh"
"hello"@(0..2)             // "he" — the slice "hello"[0:2]
[10, 20, 30]@(2, 0)        // [30, 10]
d := dict({a: 1, b: 2, c: 3})
d@("a", "c")               // dict({a: 1, c: 3})
{a: 1, b: 2}@("b")         // {b: 2} — a record
```

| receiver | result |
| --- | --- |
| array, string, bytes, runes | the same type, parts in key order |
| dict, record | the same type, ordered by key; a repeated key is held once |
| range | an `array` of its ints — a range holds no subset of its own |
| module | a `record` of the named exports (literal names, no `?`) |
| `undefined` | a strict key raises; when every key is soft, `undefined` |
| a value with no parts (`int`, …) | raises as `x[k]` does (`not_accessible`) |

A **soft** miss (`x@(?k)`, `x@(?ks)`) is simply absent from the result — there is no `undefined` in it; a strict
miss raises the single read's error, the first in key order, as in a key list:

```go
"hello"@(0, ?9)            // "h"
dict({a: 1})@(?"a", ?"zz") // dict({a: 1})
[1, 2]@(0, 9)              // runtime error: index_out_of_bounds
```

The result is a new, independent value — also from a frozen receiver — whose parts are shared as `x[k]` answers them
(see [container semantics](container_semantics.md)); it is mutable, except a `string`, which is immutable like every
string. Its member twin is
[`pick`](reference/types/array.md#pick), which can fill a miss with a default instead.

A record's fields and a module's exports are named by string keys:

```go
r := {name: "Ann", email: "a@x", age: 30}
r@("name", ?"phone")           // {name: "Ann"}
import("math")@("sin", "pi")  // {sin: <builtin-function:math.sin/1>, pi: 3.141592653589793}
```

`x@(…)` is the one spelling: `@` is followed by its parenthesised list and nothing else — `x@l`, `x@10`,
`x@[1, 2]` are parse errors (write `x@(l)`, `x@(10)`, `x@(1, 2)`), and there is no name form after `@`. A trailing
comma is accepted and changes nothing; `x@()` is a parse error. `@` binds as tightly as an index
(`s@(0, 4).len()`, `x.y@(0)`, `f()@(0)`, a call after it calls the result: `x@(a)(b)`); a line that starts with `@(`
does not continue the line before it.

A subset access is a read only: assigning to one (`a@(0) = v`, `r@("x") = v`, or a compound, `++` or `?=` form) is
a compile error. A key list and a name form are also written, by the multi-write below.

#### Multi-write (`x[k1, k2] = v`)

`x[k1, k2, …] = v` writes several parts at once: `v` is **unpacked by position** into the parts the key list names
— the i-th key receives `v[i]`. The key list is the one a key list reads: plain keys and lists of keys, an `array`
or a `range` contributing its elements (a list held by a list raises `invalid_index_type`). One key with a trailing
comma is a key list of one: `x[k,] = [v]` writes `x[k]`, and `x[k,] = v` with a `v` that has no positions raises.
The name form `x.(a, b) = v` writes `x.a` and `x.b`. A single index whose key is a list when the statement runs is
a multi-write too: `a[ks] = v`, `a[0..3] = v`.

```go
a := [1, 2, 3, 4]
a[0, 2] = [10, 30]         // [10, 2, 30, 4]
a[1..3] = "xy"             // [10, 'x', 'y', 4] — a string gives its runes
d := dict({a: 1})
d["a", "b"] = [5, 6]       // dict({a: 5, b: 6}) — a missing key is created
r := {}
r.(x, y) = [1, 2]          // {x: 1, y: 2}
a[0, 0] = [7, 8]           // a repeated key is written in order: a[0] is 8
```

- **`v` must have positions** — an `array`, a `string` (its runes), `bytes` (its bytes), `runes`, a `range` (its
  ints), an embedder sequence — and exactly one per key: a different length raises `unpack_count`, as a
  destructuring does. A value without positions raises `invalid_unpack_type`: one value is never written to every
  part (`a[0, 1] = 5` raises), and a keyed value (`dict`, `record`) is not copied by name.
- **Each part is written as the single write `x[k] = v` writes it**: a sequence position must exist
  (`index_out_of_bounds`), a dict key or a record field is created when missing, a `bytes` or `runes` element
  takes a byte or a rune, or an int or a bool by value (out of range raises `invalid_value`, never wraps), a frozen
  receiver raises `not_assignable`, and so does a value with no assignable parts (a
  `string`, a `range`; a write into a module is a compile error). A type that takes single writes but no multi-write (an embedder type without the
  hook, [extending_types.md](extending_types.md)) raises `not_assignable` for every multi-write. The name form
  writes a record's fields; on a dict or an array it raises what `x.a = v` raises, and on an embedder type
  `not_assignable`.
- **All or nothing.** The count, the receiver, every key and every value are checked before the first part is
  written: a multi-write that raises leaves the receiver exactly as it was. An empty list of keys writes nothing,
  but the receiver is still checked: on a frozen container, a `string`, a `range` or a value with no
  parts it raises what a single write raises (`s := "abc"; s[[]] = ""` raises `not_assignable`).
- **Evaluation order** is the single write's, extended over the keys: the right-hand side first, then the receiver
  (once), then each key from left to right; then the checks, then the writes. A value that is the receiver itself
  is read before anything is written (`a[1, 0] = a` swaps two elements).

```go
a := [1, 2, 3]
a[0, 9] = [7, 8]           // runtime error: index_out_of_bounds — and a[0] is still 1
v := [7, 8, 9]
a[0, 1] = v                // runtime error: unpack_count: (multi-write) expected 2 values, got array of length 3
a[0, 1] = 5                // runtime error: invalid_unpack_type — no broadcast
a[0, 1] = [7]              // compile error: (multi-write) expected 2 values, got array of length 1
```

Only `=` writes a key list: a `?` on a key (`a[?0, 1] = v`, `r.(?x) = v`), a compound operator or `++`/`--`
(`a[0, 1] += v`, `a[0,] += v`), `?=` and `:=` with a key list are compile errors, and so is a key list among the
targets of a destructuring (`a[0, 1], b = v` — targets there are names). A single index keeps its compound and
conditional forms, which take one key: `a[ks] += v` and `a[ks] ?= v` with a list `ks` raise the write's
`invalid_index_type`.

Indexing works on strings, runes, arrays, bytes, ranges, dicts and records. Slicing works on strings,
runes, arrays, and bytes. Single-element indexing supports negative indices: `[-1]` is the last element, `[-2]` the
second from the end, and so on. Out-of-bounds index access raises `index_out_of_bounds`, naming the index as written (`[1, 2][-5]` reports
`-5`, not the counted-from-the-end position).

#### Slices

`x[lo:hi]` answers the part from `lo` up to (not including) `hi`, in the receiver's type. Arrays, strings, runes, and
bytes also take three-part slices `x[lo:hi:step]`: `step` is optional, can be negative, and cannot be zero
(`not_sliceable`); an explicit `undefined` step is an omitted one (`a[::undefined]` is `a[:]`).

A slice is **strict**, like an index:

- A bound is a position of the sequence: `0 … len`, or `-len … -1` counting from the end. A bound outside that
  raises `index_out_of_bounds`, naming the bound and the length.
- An omitted bound is the natural edge for the step's direction: `0` and `len` for a positive step, the last
  element and "past the first" for a negative one (`a[::-1]` is the whole sequence reversed, `a[2::-1]` reaches
  `a[0]`).
- Bounds against the step's direction — `lo` after `hi` with a positive (or no) step, `lo` before `hi` with a
  negative one — raise `index_out_of_bounds`. Equal bounds are the empty slice (`a[1:1]`, `a[3:3]` on length 3).

A `?` in front of a bound makes **that bound soft**: out of range, it is clamped to the nearest valid position
instead of raising; and when either bound is soft, bounds against the direction answer the empty slice. That is the
spelling of "up to n" (`s[:?10]`, the first ten or fewer) and of computed bounds that may cross (`s[i+1:?j]`). The
step takes no `?`.

A slice of `undefined` is a read of something that has no parts: a strict slice raises `key_not_found`, as
`undefined[0]` does, and with a soft bound it answers `undefined` (`r.?items[?0:?3]`).

The `slice(start, end)` member of each sequence is the strict slice with a name usable in a chain:
`a.slice(1, 99)` raises as `a[1:99]` does.

An index, a slice bound and a step are int positions, converted per type only: an `int`, a `byte`, and a `bool` as
the position 0 / 1, as in every syntax slot that takes an int. Text, a `float` and a `decimal` are no position,
whatever their value — not every text reads as an int, not every float is whole — and raise `invalid_index_type`, as
does any other type (`rune`, `time`, …); the conversion is written (`a[int(s)]`, `a[int(f)]`), and the hint names
it where it keeps the value. An operator never raises `invalid_argument_type`, and its messages name the operation
(`(index access) expected int, got string`), never an argument. The same holds in a key list `a[i, j]` and a subset
access `a@(i, j)`. An omitted bound, or an explicit `undefined` one, is the natural edge. Assignment `a[i] = x`
reads `i` the same way.

```go
a := [1, 2, 3, 4, 5]
a[-1]      // 5
a[10]      // runtime error: index_out_of_bounds: (index access) 10 out of range [0, 5]
a[-7]      // runtime error: index_out_of_bounds: (index access) -7 out of range [0, 5]
a[-1:]     // [5]
a[:100]    // runtime error: index_out_of_bounds: (slice) end 100 out of range [-5, 5] for length 5
a[:?100]   // [1,2,3,4,5] — a soft bound clamps
a[?-9:2]   // [1,2]
a[:-1]     // [1,2,3,4]
a[-3:-1]   // [3,4]
a[3:1]     // runtime error: index_out_of_bounds: (slice) start 3 is after end 1
a[3:?1]    // [] — against the direction, with a soft bound
a[1:5:2]   // [2,4]
a[::-1]    // [5,4,3,2,1]
a[3:0:-1]  // [4,3,2]
a[0:3:-1]  // runtime error: index_out_of_bounds — against the direction of the step
a[::undefined] // [1,2,3,4,5] — an undefined step is omitted
a[true]    // 2 — a bool is the position 0 / 1
a[1.0]     // runtime error: invalid_index_type — a float is no position, whole or not
a["1"]     // runtime error: invalid_index_type — nor is text; hint: convert the position: x[int(s)]
a[int("1")] // 2
a['1']     // runtime error: invalid_index_type
```

### Range literals

`low..high` and `low..high:step` are syntax sugar for `range(low, high)` / `range(low, high, step)` (see
[`range`](reference/builtins.md#range)) — `step` defaults to whatever the builtin itself defaults to (currently
`1`), not something the syntax hardcodes. `low` and `high` are not only literals — an operand, a call, a unary
expression or anything parenthesized — and the range is exclusive of `high`, matching `range()`, Python's `range()`, and Go slice semantics — see
[Range/Slice Bounds](conventions.md#rangeslice-bounds-inclusive-start-exclusive-stop) for why this was a deliberate
choice rather than an inherited default. A bound or step that is an arithmetic or bitwise operation, or a `??`,
is written in parentheses ([Operator precedence](#operator-precedence)):

```go
1..5           // range(1, 5)      -> 1, 2, 3, 4
5..1           // range(5, 1)      -> 5, 4, 3, 2 (direction is auto-detected)
1..5:2         // range(1, 5, 2)   -> 1, 3
n := 3
1..(n+2)       // range(1, 5)
-n..n          // range(-3, 3)     -> a unary operand needs no parentheses
1..n+2         // Parse Error: an operation as a range bound takes parentheses (hint: parenthesize: 1..(n+2))
2 in 1..n      // true             -> '..' binds tighter than `in` and the comparisons
```

Inside index brackets, `low..high` is the same range — a list of keys (see [Key lists](#key-lists-xk1-k2)), never
a slice: `a[1..3]` is `a[1, 2]`, an array whatever the receiver. A slice is spelled with `:` only; `a[..3]`,
`a[1..]`, `a[1..4:2]` and `a[?1..?3]` are parse errors. A range with a step is written in parentheses there. Its
bounds take parentheses as the range literal's do (`a[0..(n-1)]`; `a[0..n-1]` is a parse error). A
placeholder cannot stand inside a range (`a[_..3]` is a compile error; the slice placeholder is `a[_:3]`):

```go
a := [10, 20, 30, 40, 50]
a[1..3]      // [20, 30] — the elements at 1 and 2
a[1:3]       // [20, 30] — the slice
a[(0..5:2)]  // [10, 30, 50]
"hello"[0..2]  // ['h', 'e'] — runes; the slice "hello"[0:2] is "he"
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

`undefined` has no parts: any field or index of it raises, as any other missing part does, and a soft read of it
answers `undefined`. A slice of it is a read too: strict, it raises; with a soft bound, it answers `undefined`:

```go
undefined.x         // runtime error: invalid_selector
undefined[0]        // runtime error: key_not_found
undefined.?x        // undefined
undefined[0:1]      // runtime error: key_not_found
undefined[0:?1]     // undefined
r := {a: 1}
r.zz.b.c            // runtime error: key_not_found - at r.zz, the first missing step
r.?zz.?b.?c         // undefined - every step that may be absent is marked
```

### Placeholder syntax (`_`)

A bare `_` used as a direct operand of a call, method call, field selector, unary/binary operator, index, key list,
name form, subset access, slice, or conditional value is pure syntax sugar for an arrow lambda: each distinct `_` becomes a
fresh parameter (left to right), and the enclosing node becomes the lambda body.

```go
add := func(a, b, c) { return a + b + c }
w := add(1, _, 3)    // same as: x => add(1, x, 3)
w(10)                // 14

_(2, 5)              // same as: f => f(2, 5) -- '_' can be the callee too
_.name               // same as: x => x.name
_ + _                // same as: (x, y) => x + y
arr[_]               // same as: x => arr[x]
if _ then "yes" else "no"   // same as: x => if x then "yes" else "no"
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
| `_[?_]`, `_.?name` | `(a, b) => a[?b]`, `w => w.?name` | a soft slot stays soft in the lambda |
| `_[_, _]`, `x[_, 0]` | `(a, b, c) => a[b, c]`, `w => x[w, 0]` | each `_` of a key list is a param, in slot order; a `?` stays on its key |
| `_[_,]` | `(a, b) => a[b,]` | a key list of one: the lambda answers an array of one |
| `_.(a, b)` | `w => w.(a, b)` | the name form's receiver; its names are never placeholders |
| `_@(_)`, `_@(_, 0)`, `x@(_)` | `(a, b) => a@(b)`, `(a, b) => a@(b, 0)`, `w => x@(w)` | the subset access takes its slots as a key list does |
| `_@("a", "b")` | `w => w@("a", "b")` | a record's fields by name: string keys, the receiver the only param |
| `_[?_:_]`, `x[1:?_]` | `(a, b, c) => a[?b:c]`, `w => x[1:?w]` | a soft slice bound stays soft in the lambda |
| `_(1)` | `f => f(1)` | the **callee** is a placeholder slot on `Call`, same as any argument |
| `_(_)` | `(f, x) => f(x)` | callee and argument both placeholders → a general 2-arg "apply" falls out for free |
| `f(1, _...)` | `w => f(1, w...)` | `_` as the whole spread source is supported — the param is bound to the iterable, not to one of its elements |
| `x._` | *(untouched)* | plain field access; `x` isn't a placeholder, so nothing to rewrite |
| `_._` | `w => w._` | receiver is the param; **the field name `_` itself is never a placeholder target** — see below |
| `_._(_, _)` | `(a, b, c) => a._(b, c)` | de-sugars fine (3 placeholders: receiver + 2 args) — the method **name** is untouched; this fails at *call* time unless the receiver actually has a callable field/method literally named `_` |
| `(_) + 1` | *(untouched)* | a parenthesized `_` is not detected — the placeholder must be bare |
| `_ == 1` | `w => w == 1` | the comparison itself is the qualifying node: a test lambda |
| `_.phase == "Running"` | *(compile error)* | `_` binds to `_.phase`, so the lambda would be an operand of `==` — a function has no equality: `a placeholder expression cannot be an operand of ==`, hint `write the whole test as a function: x => x.name == value`; write `x => x.phase == "Running"` |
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
if x := compute(); x > 0 {
    use(x)
} else {
    fallback()
}
```

`for` has four forms:

```go
for { }                         // infinite loop
for condition { }               // while-style
for i := 0; i < 10; i++ { }    // C-style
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

**A loop leaves the length of what it iterates alone.** A body that adds or removes elements or keys of the
container being iterated — by any path: its members, an alias, a view — gets unspecified elements for the rest of the
loop; nothing checks it ([P-31](design_principles.md#p-31-a-callback-leaves-its-members-receiver-alone)). A write
that keeps the length (`xs[i] = …`, `d[k] = …` on a present key, `sort_in_place`) is fine, and the loop sees each
element as it is when it reaches it. To change the length, iterate a copy or apply the changes after the loop:

```go
xs := [3, 1, 2]
for i, x in xs { xs[i] = x * 10 }                           // xs is [30, 10, 20]
for x in array(xs) { if x > 15 { xs.remove_in_place(x) } }  // xs is [10] — the loop walks a copy
d := dict({a: 1, b: 2})
for k in dict(d) { if d[k] > 1 { d.remove_in_place(k) } }   // d is dict({"a": 1})
```

`break` and `continue` work at the innermost loop. `return` exits the current function. A loop has no label
(`break outer` and `outer: for …` are parse errors): to leave or continue an outer loop, put the loops to stop in a
function and return from it.

```go
find := func(rows, x) {
  for i, row in rows {
    for j, v in row { if v == x { return [i, j] } }  // leaves both loops
  }
  return undefined
}
find([[1, 2], [3, 4]], 3)  // [1, 0]
```

## Functions and lambdas

Functions are first-class values, of type [`function`](reference/types/function.md). The short arrow syntax is
idiomatic for callbacks:

```go
double := x => x * 2
add := (a, b) => a + b

// Block body needs explicit return
clamp := (v, lo, hi) => {
    if v < lo { return lo }
    if v > hi { return hi }
    return v
}

// Regular function literal
f := func(x, y) {
    return x + y
}
```

A variadic parameter — the last one, spelled `...rest` — collects the arguments past the fixed ones into an
immutable array, `[]` when there are none:

```go
f := func(a, b, ...rest) { return rest }
f(1, 2, 3, 4)   // [3, 4]
f(1, 2)         // []
format(f)       // "<compiled-function:f/2+>"
```

A parameter marked `?` or given a default value is **optional**: a call may leave it out. Optional parameters come
after the required ones and before a rest:

| parameter | `f()` | `f(undefined)` |
| --- | --- | --- |
| `x` | `wrong_num_arguments` | `x` is `undefined` |
| `?x` | `x` is `undefined` | `x` is `undefined` |
| `x = 10` | `x` is `10` | `x` is `undefined` |
| `?x = 10` | `x` is `10` | `x` is `10` |

`?` says the caller may have no value — not written, or `undefined`, the same thing; the default is what the
parameter holds then. Without `?`, the default is for an argument not written, and an explicit `undefined` is a
value the parameter holds. A default is evaluated at each call that needs it, in parameter order, so `xs = []` is a
new array per call; it may use the parameters before it (`func(a, b = a * 2)`) — reading its own parameter or a
later one is a compile error, also when a variable outside the function has that name: the parameter list is one
scope, so the name is the parameter (rename the parameter to read the outer variable). A default that raises raises at that call. A lambda takes the same list:

```go
pad := func(s, width, fill = ' ') { return s.pad_start(width, fill) }
pad("7", 3)           // "  7"
pad("7", 3, '0')      // "007"
scale := (x, ?by = 2) => x * by
scale(5)              // 10
scale(5, undefined)   // 10
f := func(a, b = 1, ...rest) { return [a, b, rest] }
f(1)                  // [1, 1, []]
f(1, 2, 3)            // [1, 2, [3]]
```

### Typed parameters

A parameter may declare a type, as a variable does: `int width`, `string | rune fill = ' '`, `int ?n`; a rest's
type is the type of each extra argument, `int ...xs`, and `xs` is the array of the accepted values — a contract on
its elements every later store into `xs` keeps, as a destructured typed rest's
([§ Destructuring](#destructuring-assignment)). A typed
parameter is a contract with the caller: each argument the call passes is a store into its parameter, checked —
accepted as is, accepted converted (a new value: a `runes` parameter given `bytes` works on its own copy), or
refused with `invalid_argument_type` (`invalid_value` for a value out of range) **at the call**:
`(pad) argument width expects type int, got string`. `undefined` means the caller has no value, and `?` and a default
say what happens then:

| parameter | accepts | `f()` | `f(undefined)` |
| --- | --- | --- | --- |
| `int x` | int-compatible | `wrong_num_arguments` | refused |
| `int ?x` | int-compatible, `undefined` | `x` is `undefined` | `x` is `undefined` |
| `int x = 10` | int-compatible | `x` is `10` | refused |
| `int ?x = 10` | int-compatible, `undefined` | `x` is `10` | `x` is `10` |

The default is a store too, checked and converted: `func(int n = "x")` is a compile error, `func(float f = 3)` holds
`3.0`. A typed parameter is a typed variable of the function: assigning it in the body (or from a closure) is
checked. Every way a function is called checks its arguments — a spread call, a recursive call in tail position, a
deferred call (refused at its `defer` statement), a callback: `[1, "a"].map(int x => x * 2)` raises at the element
`"a"`. An unparenthesized lambda parameter takes one type name (`int x => x * 2`); several types need the
parentheses (`(int | string x) => …`). A lambda takes no result declaration: `(int a) int => a * 2` is a parse
error. Where the result is a contract — a long body, a documented function — write `func`:
`func(int a) int { return a * 2 }`; a `func` body is always a block, never written after `=>`. The template a count
error and the reference show is the header as written, types and defaults included:
`(pad) expected (string s, int width, string | rune fill = ' '), got (string)`.

```go
pad := func(string s, int width, string | rune fill = ' ') string {
    for len(s) < width { s = fill + s }
    return s
}
pad("7", 3, '0')      // "007"
pad("7", byte(3))     // "  7": a byte is accepted by an int parameter, converted to the int 3
pad("7", "3")         // invalid_argument_type: (pad) argument width expects type int, got string
sum := func(int ...xs) int total = 0 { for x in xs { total += x } }
sum(1, true, byte(3)) // 5
```

A name appears once per parameter list, the variadic rest included, and only `_` may repeat; any other repeated
name is a compile error:

```go
f := func(_, _) { return 1 }       // two ignored parameters
g := func(a, a) { return a }       // compile error: 'a' used more than once in parameters
h := (a, ...a) => a                // compile error: 'a' used more than once in parameters
```

A function's **arity** is the count of its required parameters, and one with an optional parameter or a rest is
variadic: it accepts that many **or more**. `func(a, b, ...rest)` has arity 2 and renders `/2+`, `func(x, i = 0)`
arity 1, `/1+`. Every callable — builtins and bound members included — answers the same pair, and a member that
takes a callback calls it in the fewest form it accepts ([types.md § Lambda callbacks](types.md#lambda-callbacks)):
`xs.map(func(x, i = 0) { … })` is called with the element alone.

A function value's **name** — shown in its render and in its wrong-count errors — is the **static path** it is
defined at: walking outward from the literal, each step that is a static name adds a segment (the variable it is
assigned to, a `.field` or `["field"]` target, a key of an enclosing record literal), and the first other step (an
integer or computed index, an array element, a call argument, `return`, a branch of `if … then … else`) ends the walk. A function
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
export square := x => x * x       // math_utils.square, in math_utils.kvn
```

To spread an array into a call, use `...` after the last argument:

```go
args := [3, 4]
f(1, 2, args...)
```

A function declares at most 255 parameters and a call passes at most 255 literal arguments (`docs/vm.md`
§ Limits). A spread counts as one of them; the array's elements are not counted, so `f(xs...)` works for an
array of any length.

Reaching the end of a function's body answers `undefined` when it declares no result, one `any` result or
`undefined`; a named result answers itself (several named results, the array of them), checked against its type;
one unnamed typed result and several unnamed results have nothing to answer there, so reaching the end raises
(§ Results and § Several results below).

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

### Results

After the parameter list a function may declare its result, written like a variable (an identifier right after `)`
is a type, so `func(a) r { … }` is a compile error, unknown type `r`):

| written | result |
| --- | --- |
| `func(a) { }` | none declared: the function may return any value, or nothing |
| `func(a) any { }` | one result, unnamed, any value |
| `func(a) int { }` | one result, unnamed, an int |
| `func(a) any r { }` | one named result `r`; starts `undefined` |
| `func(a) any r = a * 2 { }` | one named result `r`; starts with its value |
| `func(a) int r = 0 { }` | one named result `r`, an int; starts `0` |
| `func(a) int \| string r = "" { }` | one named result, several types |
| `func(a) int r { }` | one named result `r`, an int; starts `undefined`, an int when the function answers it |
| `func(a) int ?r { }` | one named result, an int or `undefined`; starts `undefined` |
| `func(a) any, any { }` | several results, unnamed |
| `func(a) any q, any r = 0 { }` | several named results |
| `func(a) undefined { }` | no return value: `return x` is a compile error |

A **named result** is a local variable of the function. Without a value it starts `undefined`; a value is evaluated
at each call, after the parameters are bound, so it may use them and the results before it — reading its own result
or a later one is a compile error. A bare `return`, or reaching the end of the body, answers the named result;
`return expr` stores `expr` into it and answers it.

A typed result is a contract with the caller. `return e` stores `e` into the result: checked and converted like
any store, refused with `invalid_type` **at the `return`** — `(pad) result expects type string, got int`, or for a
named result `(divmod) result q expects type int, got string`, for one in a list of unnamed results its 1-based
position, `(f) result 2 expects type string, got int` — and at compile time where the compiler proves it
(`func() int { return "x" }`). Every store into a typed named result is checked as a typed variable's, and what the
function answers is checked too: the result's contract holds when the function answers, so `undefined` is refused
unless the result is named and marked `?` (`int ?r`). A bare `return`, reaching the end of the body and a recovered
raise answer the named result — `int r` never set raises `(f) result r expects type int, got undefined` there — or,
for an unnamed result, `undefined`: one unnamed typed result raises `(f) result expects type int, got undefined` at
the closing brace. A bare typed named result may be unset, so `r ?= e` assigns it while it is `undefined` (on a typed
variable without `?`, `?=` is a compile error). The compiler does not trace which paths return; it refuses only what
certainly fails: a bare `return` of an unnamed typed result, and an empty body declaring one unnamed typed result or
several unnamed results:

```go
sign := func(int n) int {
    if n < 0 { return -1 } else if n > 0 { return 1 } else { return 0 }
}
half := func(int a) float { return a / 2 }
half(3)                 // 1 (a float): the int 1 converted
label := func(id) string { return id }
label(7)                // invalid_type: (label) result expects type string, got int
first := func(xs) int { for x in xs { return x } }
first([])               // invalid_type: (first) result expects type int, got undefined
empty := func(a) int { }                             // compile error: an empty body answers none
```

A function declaring `undefined` returns no value: a bare `return` and the end of the body answer `undefined`, and
`return x`, `return a, b` and `return xs...` are compile errors.

```go
counter := func() any n = 0 {
    n = n + 1
    // reaching the end answers n
}
counter()   // 1

clamp := func(x, lo, hi) any result = x {
    if x < lo { result = lo; return }
    if x > hi { result = hi }
}
clamp(15, 0, 10)   // 10
```

Named results are most useful in combination with `defer` (see below): a deferred function can read or modify the
named result before the caller sees it.

A result name must not be `_`, must not collide with a parameter name, and appears once in the list. A function
declares at most 255 results.

### Several results

A function may declare several results, written as a list like the parameters; the results are all named or all
unnamed. `return a, b` answers them as **one array**, `[a, b]`, which the caller destructures:

```go
divmod := func(a, b) any, any { return a / b, a % b }
divmod(17, 5)             // [3, 2]
q, r := divmod(17, 5)     // q is 3, r is 2

minmax := func(xs) any lo = xs[0], any hi = xs[0] {
    for x in xs {
        if x < lo { lo = x }
        if x > hi { hi = x }
    }
}
minmax([3, 1, 4])         // [1, 4]
```

With several results declared, `return` takes exactly as many values as there are results — any other count is a
compile error — or one spread array, `return xs...`, whose length is checked when it runs (`unpack_count` when it
differs, `invalid_unpack_type` when the value is not an array). `return g()...` forwards another function's results:

```go
pair := func(xs) any, any { return xs... }
pair([1, 2])              // [1, 2]
pair([1, 2, 3])           // unpack_count: (pair) expected 2 results, got array of length 3
both := func() any, any { return divmod(9, 2)... }
both()                    // [4, 1]
```

Named results take the values of `return a, b` — every value is evaluated first, then each typed result's checked,
then stored — and a bare `return` or the end of the body answers them as an array. Unnamed results have nothing to
answer at the end: a bare `return` is a compile error, and so is an empty body; a body that ends without a `return`
raises `unpack_count` at run time (`(f) expected 2 results, got undefined: the body ended without return`). Typed
results check each value: `func(int a, int b) int, int { return a / b, a % b }`, `int q = 0, int r = 0`.

One declared result is answered as is, never wrapped; `return a, b` and `return xs...` in such a function are
compile errors. A function that declares no result may write `return a, b`, which answers `[a, b]`, and
`return xs...`, which answers a new array of the elements (never `xs` itself; a value that is not an array raises
`invalid_unpack_type`).

A raise that a deferred function recovers ends the function as reaching the end of its body does: it answers
`undefined` when no result, one `any` result or `undefined` is declared, the named results as the deferred
functions left them; one unnamed typed result refuses that `undefined` at the end of the body
(`(f) result expects type int, got undefined`), and several unnamed results raise `unpack_count` there
(`(f) expected 2 results, got undefined: a recovered raise ended the body`) — name the results so the deferred
function can set them:

```go
parse := func(s) any value, any err {
    defer func() {
        e := recover()
        if e != undefined { err = e.value() }
    }()
    value = int(s)
}
parse("12")    // [12, undefined]
parse("x")     // [undefined, "cannot convert string to int"]
```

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
importing script sees the module.

## Errors and recovery

### The shape of a script

A Kavun script is normally two parts and nothing else: **check the inputs, then run the happy path.**

```go
require(input.amount is decimal, {field: "amount", reason: "not a number"})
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

1. **As a value** — built with `error(payload)` and passed around explicitly. `v is error` checks for one.
2. **As a raised error** — the runtime aborts the current execution and unwinds frames until a `recover()` catches it.

Errors are split into two **severities**:

- **Recoverable** — the script or its data is wrong, the world refused, or a declared limit was hit. Catchable
  by `recover()`. Everything raised by a builtin, a member, a stdlib module, `raise()` or `require()` is
  recoverable unless the script explicitly asked otherwise with `raise(x, true)`.
- **Fatal** — the VM cannot continue: stack overflow (a call chain too deep, or a value nested too deep for an
  operation that walks it), the host's memory budget exhausted (`memory_limit`), an internal invariant violation
  (a Go panic caught at the boundary included), a host setup mistake.
  Not catchable; they always terminate the script and reach the host.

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
safe_div := func(a, b) any result {
    defer func() {
        e := recover()
        if e != undefined {
            result = error({op: "safe_div", cause: e.value()})
        }
    }()
    result = a / b   // may raise on b == 0
}

r := safe_div(10, 0)
if r is error { io.print("failed:", r.value()) }
```

What the function answers after a recovered raise is what reaching the end of its body answers (§ Several results):
`undefined`, or its named results; with several unnamed results it raises `unpack_count`.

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
inc := func(x) any r {
    defer func() { r = r + 1 }()
    return x   // returns x + 1
}
```

This matches Go. With several named results, `return a, b` (or `return xs...`) stores each value into its result the
same way, and the caller receives the array of the results as the deferred functions left them. Functions without
a named result return EXPR unchanged regardless of any defers.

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

require(input.amount is decimal, "amount is not a number")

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

A module is a **namespace**, not a value. `m := import("name")` declares the **module name** `m` (`module m =
import("name")` is the same declaration), and `import("name")` written in place is a module too; a module name is
used only to read what the module exports. The module is builtin or a Kavun source file; either way it is of the
one type [`module`](reference/types/module.md), which names no value: `x is module`, a `module` parameter or any
other `module` slot is a compile error ([P-34](design_principles.md#p-34-a-type-name-or-a-module-name-is-never-a-value)).

| Read | Answers |
|---|---|
| `m.x` | the export `x`: a function value, a constant, a value a source module exports |
| `m.x(…)` | the export, called |
| `m.(a, b)` | an array of the exports, in the order written |
| `a, b := m` | the exports named like the targets (also `a, b := import("name")`) |
| `m@("a", "b")` | a new **record** of the named exports (literal names only) |

Every other use of a module is a compile error, decided on the source as written, the same at every optimization
level:

| Refused | Message |
|---|---|
| passing it, storing it, answering it: `f(m)`, `{k: m}`, `[m]`, `return m`, `x := m`, `if c then m else n` | `module 'm' used outside a read` |
| an import in a parallel assignment: `m, j := import("math"), import("json")` | `module 'math' used outside a read` (hint: declare each module name on its own line) |
| comparing, testing, rendering, computing: `m == n`, `if m`, `type_name(m)`, `f"{m}"`, `m + 1` | `module 'm' used outside a read` |
| iterating, measuring, asking: `for k in m`, `len(m)`, `"x" in m`, `keys(m)`, `values(m)` | `module 'm' used outside a read` |
| a name computed at run time: `m[k]`, `m["x"]`, `m["a", "b"]` | `module 'm' has no names computed at run time` |
| a subset with a name that is no literal: `m@(k)` | `the subset of module 'm' takes the names it reads as string literals` |
| a soft read: `m.?x`, `m.(a, ?b)`, `m@(?"x")`, `?x := m` | `module 'm' has no soft reads` |
| a destructuring rest: `a, ...r := m` | `cannot destructure module 'm' with a rest target` |
| a store into the name: `m = …`, `m ?= …`, `m += 1`, `m++`, a destructuring target | `cannot assign to module 'm'` |
| a store into the module: `m.x = 1`, `m["x"] = 1` | `module 'm' is read-only` |
| a call: `m(1)`, `defer m(1)` | `module 'm' is not callable` |
| `export m` | `module 'm' cannot be exported` |
| any other `module` declaration: `module m = 1`, `module m = import("x") + 1`, `module m, module n = …` | `module m = import("…") declares one module name, from the import alone` |
| an enum or a type alias in a name list or a subset: `g.(status, area)`, `cal@("month")` | `'month' is an enum of module 'calendar': an enum is no value, and a subset reads values` (a name list: `… and a name list reads values`) |
| a call of a constant: `math.pi()` | `'pi' is a constant of module 'math', not a function` |

A use refusal names the module as written (`m`, or `math` for `import("math")` in place); a refusal of a name the
module does or does not export names the module itself (`module 'math' has no member 'pii'`, whatever name it was
imported under). A call of an export is refused when the compiler knows the export is no function: a builtin
module's constant, or a source module's export whose declared type holds no function or that is declared once with
a value of a known type (`export rate := 0.05d`) and never stored into again; any other export is called at run
time.

Every name read — a selector, a call, a name list, a subset, a destructuring target — is checked when the script
compiles, for a builtin module and a source module alike: a name the module does not export is a compile error
with a did-you-mean where one is close (`math.pii` → `module 'math' has no member 'pii'`, hint `did you mean pi?`).
The hints write the form that works where there is one: `x := m` gets `import it under the new name: x :=
import("math")`, `m["pi"]` gets `read it by name: m.pi`, `m.?pi` gets `drop the '?': m.pi`, and a module passed as
a value gets `pass what it exports as a record: m@("a", "b")` when the list is short enough to write. A closure
reads a module name it captures like any other name; `import("name")` written alone as a statement initialises the
module (when the run has not yet) and binds nothing. A module has no members of its own: no
conversion, no `format`, no `copy`.

A **builtin module**'s functions and constants are its members (`math.hypot(3, 4)`, `math.pi`,
`arr.map(math.sin)`), each listed on the module's page under [reference/modules/](reference/modules.md). Which
builtin modules a script may import is the host's decision: by default only the pure ones (no world access);
`clock`, `exec`, `fs`, `io` and `os` need a grant (`docs/embedding.md` § The module grant). The `kavun` CLI grants
everything.

A **source module** is a Kavun file the host makes available (`docs/embedding.md` § Source modules; the `kavun` CLI
makes the script's own directory available): a library that contributes names and holds nothing that changes (see
[What a module holds](#what-a-module-holds)). Its top-level code initialises it, and its members are the names it
marks with `export`, as they stand when the body ends — also when a top-level `defer` recovers a raise, which ends
the body there. A module's top level has no `return`.

A source module is **named by its path from the module root, without the extension**: `import("rules/vat")` is the
file `rules/vat.kvn`, the same module whichever script or module imports it and wherever that one lives. There are no
relative names: `import("./vat")`, `import("../vat")`, an absolute path, an empty path element and the extension
written out (`import("vat.kvn")`) are compile errors, with a hint that writes the name when it resolves (`write
import("vat")`). A name that is both a builtin module's and a source file's (`math.kvn`) is a compile error at the
import (`module name 'math' is ambiguous: a builtin module and the source module math.kvn`): rename the file. A name
nothing provides is `module 'x' not found`. When the host provides modules from several places, each under a path
prefix (a **mount**: `vendor/fin` for a vendored library), a name is read from the mount with the longest prefix
covering it, which owns that subtree: a name it does not hold is not found, whatever another mount holds, and a name
it and another covering mount both hold is a compile error (`module 'vendor/fin/vat' is ambiguous: …`).

| Export form | Exports |
|---|---|
| `export limit := 10` | a declaration: the names it declares |
| `export int n = 3` | a typed declaration |
| `export a, b := f()` | each name the declaration declares (`_` none) |
| `export area := r => pi * r * r` | a function, named `module.area` (`rules/vat.area` in `rules/vat`) |
| `export type shape = int \| float` | a type alias |
| `export type status = enum { pending, done }` | an enum |
| `export pi, area` | names the module declares above, at its top level |

`export` is written at the top level: inside a function or a block it is a compile error. In the main script it
follows the same rules and has no effect (no import reads it), so a module file can also be run on its own. A name is
exported once (`'x' is already exported`); a name the module does not declare is an unresolved reference; a builtin
function's name is refused, and so is a module name (`export m`: a module is a namespace, not a value; export what
it reads from the other module instead, `export f := m.f`). A module exports names, never a value: `export {a: 1}`
and `export func(x) { … }` are compile errors whose hint, where following it compiles, writes the names form
(`export square, cube`) or the declaration (`export a := …`). There is no renaming: declare the name the module
answers.

```go
// geometry.kvn
pi := 3.14159265358979d
export area := r => pi * r * r
export circ := r => 2 * pi * r
export pi
export type shape = int | float
export type status = enum { pending, done }
```

| Import form | Binds |
|---|---|
| `geo := import("geometry")` | the module name; `geo.area(2)` |
| `module geo = import("geometry")` | the same, declared with its type |
| `area := import("geometry").area` | one export |
| `area, circ := import("geometry")` | exports by name (one target or more) |
| `a1, c1 := import("geometry").(area, circ)` | exports, bound under other names |
| `r := import("geometry")@("area", "pi")` | a record of the named exports |

A module is no function: `import("double")(21)` is a compile error whose hint, when the module exports one
function, writes the call through it (`import("double").double(…)`). A misspelt name is a compile error with a
did-you-mean (`geo.aera` → `module 'geometry' has no member 'aera'`), and so is a destructuring rest (`area, ...r :=
import("geometry")`: a module cannot be narrowed).

**Exported types** are written through the module name, in every type position, and its enums the way a builtin
module's are ([Enums](#enums)):

```go
geo := import("geometry")
geo.shape x = 3                       // the alias: int | float
s := geo.status("done")               // text -> element; its text is `done`
s is geo.status                       // true
s == geo.status.done                  // true
array(geo.status).len()               // 2
f := func(geo.shape r) geo.status { return if r > 1 then geo.status.done else geo.status.pending }
```

An alias is compile time only: `x := geo.shape` is a compile error, and so is a destructuring target naming an
exported type (`shape, area := import("geometry")`). An exported enum is one type however often its module is
imported, by one importer or by several, so `==` and `is` agree across them; an element's text is its
name, and a container's render names the enum with its module (`[geometry.status.done]`). Inside the module, its
own types are written by their plain names.

### What a module holds

A source module initialises **at most once per run, before its first use**: the first import in a run runs its
top-level code, and every later import — by the same script, by another module, from a function — is the same
module. How many times and when a module initialises cannot be observed: its initialisation reads nothing but its
own code and the modules it imports. Every run initialises afresh, so two runs of a script share nothing through a
module. Only an initialisation that finishes counts: a module whose top-level code raised (and the importer
recovered) is not initialised, and the next import runs its top-level code again — a failure is never kept.

A module **holds nothing that changes**. Its top-level code computes its values (stores, part writes, calls of its
own functions are all fine there); when that code ends, every value the module's scope reaches — each top-level
name, exported or not, what it holds, and what the module's functions capture — is frozen, and so is every variable
those functions capture: a closure the initialisation made cannot count (`counter := mk()` where `mk` returns `func()
{ n += 1; return n }` raises `not_mutable` at `n += 1`), while a closure a module function makes when the importer
calls it is the importer's and keeps working (`c := m.mk(); c()`). A frozen value changes nothing it holds, whatever its type
([container_semantics.md](container_semantics.md#a-frozen-value-changes-nothing)): a `rand.generator` kept in the
module's scope draws while the module initialises and raises `not_mutable` at its next draw afterwards, since a draw
changes it — a module function that needs draws takes a generator as an argument or creates one per call. A module
function then depends on its arguments only (and, in a module that imports a world module, on the world the host
granted); state that changes belongs to a value the caller holds. The rule is [P-35](design_principles.md#p-35-a-module-holds-nothing-that-changes); the freeze is
[P-36](design_principles.md#p-36-a-frozen-value-changes-nothing-it-holds)'s.

```go
// counter.kvn
table := []
table.push_in_place(1)                           // initialisation: fine
export add := func(xs, x) { return xs.push(x) }  // works on the caller's value
export grow := func() { table.push_in_place(2) } // compiles; raises not_mutable when called: table is frozen

g := import("rand").generator(7)
export order := [1, 2, 3].shuffle(g)             // initialisation: g draws
export next := func() { return g.draw_int(6) }   // compiles; raises not_mutable when called: g is frozen
export roll := func(seed) { return import("rand").generator(seed).draw_int(6) } // works: the generator is the call's
```

Initialising a module **has no world effects**: a module reaches the world (`clock`, `exec`, `fs`, `io`, `os`, or
a host's module registered not pure) only when a function the importer calls does.

| In a source module | Answers |
|---|---|
| a store into a variable declared outside every function, from inside one: `count = 1`, `count += 1`, `count ?= 1`, `count++`, a destructuring target naming it | compile error `cannot assign to module-scope 'count' inside a function: a module holds nothing that changes` |
| a world module's function called in top-level code (also in a block, a loop, a `defer`), qualified — `io.print("x")`, `import("io").print("x")`, `x := fs.read_file(p)` — or through a top-level name declared once directly from it and never stored into again — `p := io.print; p("x")`, `print, write := io`, `p, w := io.(print, write)` | compile error `module 'lib' calls io.print at its top level: initialising a module has no world effects` (hint: `call it from a function the importer calls`) |
| any other world call while a module initialises — through a function its top-level code calls, a callback (`xs.for_each(io.print)`), a record (`io@("print")`), a top-level deferred function, any value the compiler does not follow | raises `module_not_allowed` (`module 'lib' calls io.print while it initialises: …`), recoverable |
| a part write after initialisation (`table.push_in_place(x)`, `table[k] = v`) in a module function or by an importer | raises: the value is frozen |
| a member or function that changes a value of the module's scope after initialisation, the value's own (`g.draw_int(6)`, `[1, 2].shuffle(g)` with a generator `g` of the module) | raises `not_mutable`: the value is frozen |
| a store into a variable a closure of the initialisation captured, after it ended | raises `not_mutable` |

Both compile errors are decided on the source as written, the same at every optimization level. The main script is
no module — none of this applies to it, `export` or not: its top level reaches the world when granted, and its
functions assign its variables.

A source module reaches the world exactly when it imports a world module, directly or through another source module:
its import then needs that module's grant (`docs/embedding.md` § The module grant). Imports form no cycle: a module
importing itself through others is a compile error, `cyclic module import: a` (hint: `move the shared names into a
third module`), which both import.

## Built-in functions

A built-in function is callable everywhere without an `import(...)`: the value constructors / conversions named after
the types (`int(x)`, `array(x, n)`, `range(a, b)`, …), the property predicates (`is_callable(x)`, …), and the helpers
a member cannot provide (`len`, `copy`, `freeze`, `remove`, `format`, `min`/`max`, `error`/`raise`/`recover`/`require`,
…). Whether a value is of a type is no function: it is the [type test](#the-type-test-x-is-t), `x is int`.
Conversion is construction: the free form `T(x)` and the member form `x.T()` are one operation with one failure
contract. The complete list, with each function's signature, contract and examples, is
[reference/builtins.md](reference/builtins.md), generated from the source.

## Errors and diagnostics

Error messages include a source position and, for a runtime error, the function that holds it (the script's own
body is named by its file stem); the CLI prints the error's [hint](#hints), when it has one, on the line after
it:

```sh
Runtime Error: invalid_binary_operator: int + string
	hint: convert one side: int(s) for a number, string(x) for text
	at myfile.kvn:2:12 in myfile
```

An error found before the program runs has a kind too: every parse error `syntax`, a compile error a kind per
situation (`undefined_variable`, `duplicate_name`, `unknown_type`, `impossible_comparison`, …; the runtime kind
where the situation is a runtime one). A script never sees these; `kavun check --json` and `kavun.Diagnose` report
them ([cli.md § Diagnostics](cli.md#diagnostics)). `kavun check` finds them without running the program.

A runtime error points at the step that failed: the operator of a unary or binary expression (`+`, `-`, `in`, …,
and the `+=` or `++` of an assignment), the `[` of an index or slice, the `(` of a call, and the name of a property
or member (`a.b.c` reports `c` when `.c` fails). For runtime errors that bubble through multiple call frames, each
frame is shown, at the call that entered the next one — a deferred call's at its `defer` statement, marked
`(deferred)` ([Deferred calls](#deferred-calls)). Common runtime errors:

- `invalid_binary_operator: T op T` - operator not supported for the given types
- `wrong_num_arguments: (f) expected (a, b), got (int)` - a script function called with the wrong count,
  named by its name (`(anonymous@q.kvn:3:9)` for an anonymous one) and quoting its parameter list as written,
  the same message for a direct, deferred or callback call
- `wrong_num_arguments: (join) expected ([sep]), got (string, string)` - a builtin, module function or member
  called with a count its signature template does not accept; the template is quoted verbatim, several readings
  joined with ` | ` (`(range) expected () | (any x) | (int start, int stop, int step = 1), got (int, int, int, int)`)

  The `got` part lists the types of the arguments passed, never their values: `got ()` for none, and past eight
  the count of the others (`got (int, int, int, int, int, int, int, int, …, 492 more)`).

  When the callee is certain, the wrong count is a compile error instead, and the `got` part is the count: a builtin
  called by its name (`len()`), a builtin module's function (`math.hypot(1)`: `(math.hypot) expected (float p, float q),
  got 1 argument`), a member of an operand whose one type is known (`"ab".pad_start()`, `date d; d.month(1)`). A script
  function, a function held in a variable, a member of an untyped operand, a soft call and a call that spreads its last
  argument (`min(xs...)`) are counted when they run.
- `not_callable: type T is not callable` - tried to call a non-function value
- `unresolved reference 'x'` - variable not declared
- `'x' is not declared` - `=`, `?=`, a compound assignment or `++`/`--` on a name no scope declares (a compile
  error; hint `declare it: x := …`)
- `redeclared: 'x'` - `:=` used on an already-declared variable in the same scope
- `index_out_of_bounds` - a read of, or an assignment to, an out-of-range position; a strict slice bound out of
  range, or strict slice bounds against the step's direction
- `key_not_found: (key access) "k" not found in dict` - a read of a key or field the value does not hold
- `not_found: (index) the value is not found` - a selection whose data holds no answer: a locator that finds
  nothing, `first`/`min`/`sum`/… of an empty sequence, a `first_if` no element passes; the member's trailing default
  (`xs.index(x, -1)`, `xs.first(0)`) answers instead, and `x in xs` / `contains_if` asks first
- `invalid_selector` - a name the value does not answer (`[1].zz`, `math.zz`)
- `not_sliceable` - a slice of a value that has no positions, or a zero step
- `not_assignable: type T does not support assignment via indexing or field access`
- `not_mutable: (push_in_place) type immutable-array is immutable` - any `_in_place` member on a frozen receiver
  (or a `b"…"` / `u"…"` literal); `x.copy()` answers a mutable copy
- `not_resizable: (push_in_place) a view has a fixed length` - an `_in_place` member that can change the length,
  on a view (`slice_view`, a `chunk_view` chunk); `array(v)` / `bytes(v)` / `runes(v)` materializes it

### Hints

The message of an error says what happened: who refused, what was expected, what was given. Many errors also carry
a **hint** that says what to write instead — the member a name from another language stands for, the name a typo
was meant to be, the call a forgotten `()` leaves out, the `?` that makes a read soft:

```sh
Runtime Error: invalid_argument_type: (max) argument default expects type a default value (not a function), got <compiled-function:anonymous@myfile.kvn:2:15/1>
	hint: a function goes to max_by
	at myfile.kvn:2:11 in myfile
```

A hint is advice for the author, given only where following it works. It is not part of the message, and a script
cannot read it: `recover()` answers the error with its kind and message, and an error raised again keeps its hint
for the host. The host reads it with `RuntimeError.Hint()` (compile and parse errors carry a `Hint` field), and the
CLI prints it, in colour on a terminal (`--color never` or `NO_COLOR` prints plain text), unless run with
`--no-hints` — [embedding.md § Hints](embedding.md#hints), [cli.md](cli.md). How hints are written:
[conventions.md § Writing hints](conventions.md#writing-hints).

The `error(payload)` built-in creates an error value that can be returned from functions and inspected. The payload
can be any value — typically a string message, or a structured dict/record for programmatic recovery:

```go
e1 := error("something went wrong")
e1.value()    // "something went wrong"
e1 is error   // true

e2 := error({code: 42, message: "boom"})
e2.value().code    // 42
```

Calling `error()` with no arguments is rejected — an empty error carries no information.

## Detailed type documentation

For detailed per-type semantics, conversions, member functions, and type-specific edge cases, see
[Type reference](types.md).
