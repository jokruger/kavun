# Standard Library

The builtin modules are listed, with their grants and summaries, in [reference/modules.md](reference/modules.md); each
has its own generated page under `reference/modules/`.

Notes:

- Each module is a value of type [`module`](reference/types/module.md): `import("math")` answers it, its functions and
  constants are read-only members, and a missing name raises. Take several by name with `hypot, pi :=
  import("math")` (a name the module lacks is a compile error there), one with `hypot := import("math").hypot`.
  The soft selector reads a member that may be absent: `import("math").?pii` answers `undefined` instead of
  raising. The index takes a member name computed at run time, `math["pi"]` is `math.pi`, and a key list or the
  name form reads several into an array, which unpacks under names of the script's own (see
  [language.md § Key lists](language.md#key-lists-xk1-k2)).

  ```go
  math := import("math")
  math.?pi      // 3.141592653589793
  math.?pii     // undefined
  math["pi"]    // 3.141592653589793
  root, tau := import("math")["cbrt", "pi"]
  root, tau = import("math").(cbrt, pi)
  ```
- **Grant.** `base64`, `fin`, `hex`, `json`, `math`, `path`, `rand`, `re` and `uuid` are *pure* (they only compute) and
  importable by default. `clock`, `exec`, `fs`, `io` and `os` touch the world and must be granted by the
  host (`docs/embedding.md` § The module grant); the `kavun` CLI grants every module.
- Signatures on the module pages use Kavun-facing names and argument order.
- A module function either answers the documented value or **raises** — nothing answers an error value, and
  nothing answers a `true` that means "it worked". A function whose success has no result answers `undefined`.
  Each module page's **Failures** line names the kind it raises; catch one with `defer`/`recover()` (see
  [language.md § Errors and recovery](language.md#errors-and-recovery)) or let it reach the host. Every kind is
  listed in [reference/types/error.md § Every error kind](reference/types/error.md#every-error-kind).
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

A parameter of a numeric, `date` or `time` role — of a module function, a member or a builtin — reads its argument
through the conversion of its declared type when that conversion is **exact and keeps the argument's meaning**. A
lossy or meaning-changing conversion is never implicit: the caller writes it (`x.int()`, `x.float()`, `x.decimal()`,
`t.date()`).

| Parameter | Accepts | Raises |
|---|---|---|
| `int` (a count, a width, a position, an exponent; a duration is int nanoseconds) | `int`, `byte`; a `float` or `decimal` only when whole (`2.0`); int text as `"3".int()` reads it | `invalid_value` for `2.5` or a whole number past `int`; `invalid_argument_type` for `bool`, `rune`, `date`, `time`, `bytes`, text that is not an int (`"3.0"`, `" 3"`) |
| `float` | `float` (NaN and ±Inf included), `byte`; an `int` only when exact, \|n\| ≤ 2^53; float text as `"1.5".float()` reads it | `invalid_value` for an `int` past 2^53 and for text that reads as NaN or ±Inf (`"inf"`); `invalid_argument_type` for `decimal` (write `x.float()`), `bool`, `rune`, `date`, `time`, `bytes` |
| `decimal` | `decimal`, `int`, `byte`; decimal text as `"5.25".decimal()` reads it, scale kept (`"5.250"` is scale 3) | `invalid_argument_type` for `float` (write `x.decimal()`), `bool`, `rune`, `date`, `time`, `bytes` |
| `date` | `date`; an `int` of epoch days as `(n).date()` reads it; `YYYY-MM-DD` text | `invalid_value` for epoch days outside 0001-01-01…9999-12-31; `invalid_argument_type` for a `time` (write `t.date()` or `t.date_in(zone)`), `float`, `decimal`, `byte`, `bool`, `rune`, `bytes`, text that does not parse |
| `time` | `time`; an `int`, `float` or `decimal` as unix seconds (to the nanosecond); a `date` at midnight UTC; time text as `"…".time()` reads it | `invalid_value` for a number outside the time range; `invalid_argument_type` for `byte`, `bool`, `rune`, `bytes`, text that does not parse |

Text is `string` or `runes`, read by the conversion's own parser, so a parameter accepts exactly the text the
conversion accepts; `bytes` is never text here.

Two operator positions read like an int parameter: an index, a slice bound and a slice step (`a[i]`, `a[i] = x`,
`a[i:j:k]`) read an int position with the `int` row's acceptance — a refused type or unreadable text raises the
operators' own `invalid_index_type` — and `*` on a sequence reads its count exactly as `repeat` does (`"ab" * "2"`
is `"abab"`; a refused type or unreadable text raises `invalid_binary_operator`). An operator never raises
`invalid_argument_type`: a bad value of an accepted type is `invalid_value`, as for a parameter, with a message
naming the position (`(index access) index must be a whole number, got 1.5`) rather than an argument.
The numeric fields of a components map (`time({...})`, `date({...})`, `range({...})`) and the arguments of
`range(start, stop[, step])` are `int` parameters too.

The arithmetic operators are not parameters and keep their numeric typing: `d"2026-01-01" + 1.0` and `1d / "2"`
raise, next to a `time` an `int` operand is a duration, not a timestamp (see
[reference/types/time.md § Overview](reference/types/time.md#overview)), and the conversions themselves (`int(x)`,
`x.float()`, `x.date()`) convert by design.
