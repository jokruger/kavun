# Standard Library

The builtin modules are listed, with their grants and summaries, in [reference/modules.md](reference/modules.md); each
has its own generated page under `reference/modules/`.

Notes:

- Each module is of type [`module`](reference/types/module.md), a namespace: `math := import("math")` declares the
  module name, and its functions and constants are read through it by name; every name read is checked when the
  script compiles, so a name the module lacks is a compile error. Take several by name with `hypot, pi :=
  import("math")`, one with `hypot := import("math").hypot`, several into an array with the name form
  `math.(hypot, pi)`, or a record of them with `math@("hypot", "pi")` — the way to pass what a module exports on as
  a value. A module itself is never a value: passing it, storing it, comparing it, iterating it, a name computed at
  run time (`math[k]`) and a soft read (`math.?pi`) are compile errors (see
  [language.md § Modules](language.md#modules)).

  ```go
  math := import("math")
  math.pi                              // 3.141592653589793
  root, tau := import("math").(cbrt, pi)
  consts := math@("pi", "e")           // {e: 2.718281828459045, pi: 3.141592653589793}
  ```
- **Grant.** `base64`, `calendar`, `fin`, `hex`, `json`, `math`, `path`, `rand`, `regex` and `uuid` are *pure* (they only
  compute) and importable by default. `clock`, `exec`, `fs`, `io` and `os` touch the world and must be granted by the
  host (`docs/embedding.md` § The module grant); the `kavun` CLI grants every module ([cli.md](cli.md)). A world module's function never
  runs while a source module initialises (`module_not_allowed`; `docs/language.md` § What a module holds).
- A module may own enums, named by it (`calendar.month`, `fin.day_count`): the type name is written as it is, and
  the elements are read through the module (`cal := import("calendar"); cal.month.may`). Each has a parse function
  in its module, `parse_x(string s[, T ?default])` (`cal.parse_month("Sep")`, `fin.parse_day_count("ACT/360")`; for
  the builtin enum `rounding`, the builtin `parse_rounding`): the lenient reader of text, ignoring case, spaces, `_`,
  `-`, `/` and `.`, where the conversion `T(s)` is exact — see
  [language.md § Builtin enums](language.md#builtin-enums) and [§ Module enums](language.md#module-enums).
- Signatures on the module pages use Kavun-facing names and argument order.
- A module function either answers the documented value or **raises** — nothing answers an error value, and
  nothing answers a `true` that means "it worked". A function whose success has no result answers `undefined`.
  Each module page's **Failures** line names the kind it raises; catch one with `defer`/`recover()` (see
  [language.md § Errors and recovery](language.md#errors-and-recovery)) or let it reach the host. Every kind is
  listed in [reference/types/error.md § Every error kind](reference/types/error.md#every-error-kind). Not listed
  there because any function may raise them: the fatal `memory_limit`, when the run has a memory budget
  (`vm.Limits.MaxMemory`) and what the function would build does not fit it — refused before it is built — and the
  fatal `stack_overflow` on a value nested past 10 000 levels; neither reaches `recover()`. A decoder given input
  nested that deep (`json.decode`) raises its own recoverable kind instead: that is malformed input.
- **A lookup that finds nothing raises a miss**, never `undefined`: a key the world does not hold — an unset variable
  (`os.get_env`), a pid that names no process (`exec.get_process`) — is `key_not_found`; a selection with no answer —
  a dated table's `at` before its first band, a solver with no root in its bracket (`fin.rate`, `irr`, `xirr`,
  `root`) — is `not_found`. Where the function takes a trailing default (`os.get_env(k, default)`) or fallback
  (`dr.at(on, fallback)`), it answers that instead, and the hint names that spelling. `fin.root` has no default: a
  test asks first, `fin.brackets(f)`, and its hint names it. `fin.rate`, `irr` and `xirr` have no test that answers
  the same question, so their miss carries no hint. `os.has_env` asks before `os.get_env`.
- **The parameter decides the role** — see [below](#the-parameter-decides-the-role).
- Some modules also export constants (for example `math`, `fs`, `os`, `uuid`).
- A pure module takes randomness as an argument: `uuid`'s generating functions (like `array.shuffle`) take a
  [`rand.generator`](reference/types/rand_generator.md) — `rand.generator(seed)` for reproducible runs,
  `os.rand_generator()` (granted) for `crypto/rand`. The ready-made RFC 9562 defaults are in `os` (granted):
  [`os.uuid_v4()`](reference/modules/os.md#uuid_v4) and [`os.uuid_v7()`](reference/modules/os.md#uuid_v7) take no
  arguments: their random bits come from `crypto/rand`, and v7's time is the current time.

## The parameter decides the role

A parameter of a module function, a member or a builtin has a declared type — its role — so it converts its
argument **per type only**, exactly as the operators do: it accepts its own type and the types every value of which
has one counterpart in it, with nothing lost, and refuses every other type **whatever the value**. Text does not
always read as a number, a float is not always whole, a number is not a date: those conversions depend on the value,
so the caller writes them — `int(s)`, `int(f)`, `decimal(s)`, `date(s)`, `time(n)`, `rune(n)`, `string(k)` — and
the refusal's hint names the one to write wherever following it keeps the value. What each role accepts is the
widening table of [types.md § Implicit conversion](types.md#implicit-conversion-the-widening-table), the one table
for operators, parameters and declarations; the table below adds the refusals and the conversion each hint names.

| Parameter | Accepts | Raises |
|---|---|---|
| `int` (a count, a width, a position, an exponent; a duration is int nanoseconds) | `int`, `byte`, `bool` (0 / 1) | `invalid_argument_type` for `float` and `decimal` (whole or not: `int(f)`), text (`int(s)`), `rune`, `date`, `time`, `bytes` |
| `float` | `float` (NaN and ±Inf included), `byte`, `bool`; an `int` only when exact, \|n\| ≤ 2^53 | `invalid_value` for an `int` past 2^53 (a range check, never a rounding); `invalid_argument_type` for `decimal` (write `x.float()`), text (`float(s)`), `rune`, `date`, `time`, `bytes` |
| `decimal` | `decimal`, `int`, `byte`, `bool` | `invalid_argument_type` for `float` (write `x.decimal()`), text (`decimal(s)`, its scale kept), `rune`, `date`, `time`, `bytes` |
| `date` | `date` | `invalid_argument_type` for `YYYY-MM-DD` text (`date(s)`), an `int` of epoch days (`date(n)`), a `time` (`t.date()` or `t.date_in(zone)` — its date depends on the zone), and every other type |
| `time` | `time` | `invalid_argument_type` for unix seconds as an `int`, `float` or `decimal` (`time(n)`), a `date` (`time(d)`, midnight UTC), time text (`time(s)`), and every other type |
| text match (`contains`, `count`, `index`, `replace`, `split`, the `trim` set, the pad fill, … on `string` and `runes`) | text (`string`, `runes`, `bytes`), `rune`, `byte` | `invalid_argument_type` for an `int` (not every int is a code point: `rune(n)`), `bool`, `float`, `decimal` and every other type |
| a key (`contains`, `count`, `keep`, `remove`, … on a `dict`; the `remove` builtins on a `dict` or `record`) | text, `rune`, `byte` — as `d[k]` reads a key | `invalid_argument_type` (`invalid_index_type` for the builtins and for `get` / `pick`, which read as the index does) for a number or a `bool` (`string(k)`) and every other type |
| text (a path, a name, a command argument, an environment entry, a pattern, encoded text: `fs`, `os`, `exec`, `path`, `regex.escape`, `hex` / `base64` decoding, `json.indent`'s prefix and indent) | text (`string`, `runes`, `bytes`), `rune`, `byte` | `invalid_argument_type` for a number or a `bool` (`string(x)`, except where a number's text is no reading of the argument: encoded text, an indent) and every other type |
| an enum (`rounding` — every rounding mode: the `round` / `_round` members, `fin`'s `(scale, mode)`; `calendar.month_step` — the end-of-month rule of `add_months` / `add_years` / `months_since`; `calendar.month`, `calendar.weekday`, `calendar.frequency` — the `calendar` functions; `fin.timing`, `fin.banding`, `fin.day_count` — `fin`'s annuity timing, tiered banding rule and day-count convention) | that enum's elements (`rounding.half_even`, `cal.month_step.clamp`, `fin.day_count.act_365`) | `invalid_argument_type` for the element's name as text (`rounding(s)` / `cal.month_step(s)` converts it exactly, `parse_rounding(s)` / `cal.parse_month_step(s)` / `fin.parse_day_count(s)` read it leniently — a day count's market name too; the hint writes the element when the text names one), another enum's element and every other type |
| octets (data: `hex` / `base64` encoding, `json.decode` / `indent` / `html_escape`, `fs.file`'s `write`) | `bytes`, `string`, `runes` (the octets of the text), `rune`, `byte` | `invalid_argument_type` for an `array` (`bytes(xs)` converts an array of octets), a number, a `bool` and every other type |

An argument of the declared type whose parts are not what the parameter takes — an `array` or a record whose parts
must be of declared types: `exec`'s argv and environment, `fin`'s cash flows, table bands and solver — raises
`invalid_value` naming the part (`(exec.command.set_env) argument env[1] expects type string, got int`): the type is
accepted, a part of it is a value check ([design_principles.md § P-28](design_principles.md#p-28-a-declaration-is-the-real-contract)).

A refusal reads as a script function's typed parameter refuses: `(math.sin) argument x expects type float, got
decimal` — the role's declared type (`int`, `float`, `decimal`, `date`, `time`, `string` for text, `bytes` for octets)
and the argument's type as a declaration writes it (`got runes` for a frozen runes,
`got function` for any function).

A `bytes` receiver's match members and `in` take text or a symbol, as `string`'s and `runes`' do: an `int` and a
`bool` are no text there (`b"abc".index(98)` raises; `b"abc".index(byte(98))` is `1`). A range's match members and
`in` take an `int`, a `byte` or a `bool`, by equality (`byte(3) in (0..5)`, `(0..5).index(true)` is `1`). The
adding members (`push`, `push_first`, `insert`, `splice`) store an element: on `string` and `runes` a `rune`, an
`int` read as its code point, range-checked, as an element store does (a `bool` is no rune); on `bytes` a `byte`, an
`int` in 0–255 or a `bool` as 0 / 1, as a declared `byte` takes them. The element lists of the conversions
`bytes([…])`, `runes([…])` and `[…].string()` convert each element as the scalar conversion does: an `int` out of
range raises `conversion` (`bytes([1, 300])`, as `byte(300)` does), never wraps; a `bool` is 0 / 1 in `bytes([…])`
only — `runes([true])` and `[true].string()` raise, as `rune(true)` does.

The numeric fields of a components map (`time({...})`, `date({...})`, `range({...})`), the arguments of
`range(start, stop[, step])` and the bounds of the range literal `a..b` are `int` parameters; a date read from data
(a fin table's `from`, a cashflow's `date`) is a `date` parameter. Data read from text — a JSON document, a CSV row —
carries its numbers and dates as text: convert each field once, where the data enters
(`bands.map(b => b + {from: date(b.from), rate: decimal(b.rate)})`).

The operators and the syntax forms follow the same rule, their argument type deduced from the slot. An index, a
slice bound and a slice step (`a[i]`, `a[i] = x`, `a[i:j:k]`, a key list, a subset access) and the count of `*` on a
sequence take an `int`, a `byte` or a `bool` (0 / 1); text, a `float` and a `decimal` are refused whatever their
value — the index forms raise `invalid_index_type` (`a["1"]`), the count `invalid_binary_operator` (`"ab" * "2"`,
`"ab" * 2.0`). A dict or record key in the index slot (`d[k]`) is text, a `rune` or a `byte`; a number or a `bool`
raises `invalid_index_type`. The operands that `in` and the range literal `a..b` read are parameters of the member
they stand for, so their refusals are `invalid_argument_type`: `1 in d` (a key), `97 in "abc"` (text, as
`contains`), `"1" in (0..5)` (an element of the range), `0.."2"` (a bound, as `range(start, stop)`). Next to a `time` an `int` operand is a duration, not a timestamp
(see [reference/types/time.md § Overview](reference/types/time.md#overview)); `d"2026-01-01" + 1.0` and `1d / "2"`
raise. Only the conversions themselves (`int(x)`, `x.float()`, `date(s)`, `time(n)`) convert by value, by design.
