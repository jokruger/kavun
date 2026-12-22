# Examples

A short tour of Kavun through small, realistic snippets focused on the language itself — its expression-oriented style,
member chaining, lambdas, f-strings, decimals, records, closures, modules, and error values. Standard-library use is
kept to a minimum (`io` for output) so the language features stand on their own. For full reference material see the
[Language Reference](language.md) and the [Type Reference](types.md).

All snippets are self-contained and runnable with `kavun script.kvn` ([the `kavun` command](cli.md)). Each example below also exists as a standalone
file in [`docs/examples/`](examples/).

## Expression-oriented data pipelines

Transformation-heavy code reads as a single expression instead of a loop with mutable state. Member functions on
collections chain naturally; a newline before `.` is treated as line continuation, so pipelines stay readable.

```go
io := import("io")

orders := [
  {customer: "Ada",   total: 120, paid: true},
  {customer: "Linus", total:  75, paid: false},
  {customer: "Grace", total: 210, paid: true},
  {customer: "Ken",   total:  95, paid: true},
]

paid_total := orders
  .keep_if(o => o.paid)
  .map(o => o.total)
  .sum()

vips := orders
  .keep_if(o => o.total >= 100)
  .map(o => o.customer)
  .sort()

io.print(f"paid total: {paid_total}")
io.print(f"vips: {vips}")
```

## F-strings and the format mini-language

F-strings interpolate any expression and accept a rich format spec parsed at compile time. The format spec itself can
contain interpolated expressions (nested `{...}`), so widths and precisions can be computed.

```go
io := import("io")

name  := "Kavun"
qty   := 7
price := 1234.5
width := 12

io.print(f"hello, {name.upper()}!")
io.print(f"qty   = {qty:05d}")                  // qty   = 00007
io.print(f"price = {price:>{width},.2f}")       // width comes from a variable
io.print(f"row   = {name:<10}{qty:>5d}{price:>10,.2f}")
```

## Exact decimal arithmetic for money

`decimal` is a first-class numeric type with its own literal syntax (`1.23d`) and exact arithmetic. Mixed expressions
promote to decimal when any operand is decimal, so a price calculation never silently loses pennies.
Intermediates stay exact; the one rounding happens where an amount is pinned to cents, and the rounding mode is an
element of the builtin enum `rounding` — when the business rule comes from configuration, `rounding(name)` converts
its name and refuses one that names no mode.

```go
io := import("io")

cart := [
  {sku: "A", price: 19.99d, qty: 3},
  {sku: "B", price:  4.50d, qty: 2},
  {sku: "C", price: 12.34d, qty: 1},
]

subtotal := cart
  .map(line => line.price * line.qty)
  .reduce(0d, (acc, x) => acc + x)

tax_rate := 0.07d
rule     := rounding("half_even")                // the tax rule; in practice its name is read from configuration
tax      := subtotal.mul_round(tax_rate, 2, rule)  // one rounding, at the boundary, to cents
total    := subtotal + tax

io.print(f"subtotal: {subtotal}")
io.print(f"tax     : {tax}")
io.print(f"total   : {total}")
```

## Records, dicts, and grouped aggregation

Records (`{key: value}`) are structures with identifier keys and dot access. Dicts (`dict()`) are dynamic maps with
arbitrary keys and index access. Combining `reduce` with a dict turns group-by aggregation into a single expression.

```go
io := import("io")

events := [
  {user: "ada",   weight: 1},
  {user: "ada",   weight: 2},
  {user: "linus", weight: 1},
  {user: "ada",   weight: 1},
  {user: "linus", weight: 5},
  {user: "grace", weight: 3},
]

by_user := events.reduce({}, (acc, e) => {
  acc[e.user] ?= 0                 // a user seen for the first time starts at 0
  acc[e.user] += e.weight
  return acc
})

// Iterating `for k, v in dict` exposes both key and value in one statement.
// Convert dict entries to an array of records, then chain pure transforms.
ranked := []
for u, score in by_user {
  ranked.push_in_place({user: u, score: score})
}

// Sort descending by score: encode as a sortable string, sort, reverse, unpack.
sorted := ranked
  .map(r => f"{r.score:010d}|{r.user}")
  .sort()
  .reverse()

for rank, row in sorted {
  score, user := row.split("|")     // exactly two parts: a row with more or fewer raises
  io.print(f"{rank + 1}. {user:<8} {int(score):>3d}")
}
```

## Safe access to partial data

A read of a missing field raises (`key_not_found`). Against partial data, mark each read that may miss with `?` —
`r.?name`, `d[?key]` and a destructuring target `?name` answer `undefined` on a miss — and fill in a default with
the conditional assignment `?=`. The name form `r.(a, ?b)` reads several fields into an array, each with its own
mark; the subset access `r@("a", ?"b")` answers them as a record instead, without the missing ones.

```go
io := import("io")

response := {
  user: {
    name: "Grace",
    address: {city: "Kherson"},
  },
}

// Direct chain — every step is defined.
io.print(response.user.address.city)        // Kherson

// A missing field raises; a soft read `.?` marks each step that may be absent and answers undefined there.
zip := response.?account.?billing.?zip
io.print(zip)                               // undefined

// `?=` fills in a value only where there is none.
zip ?= "00000"
io.print(f"zip: {zip}")                     // zip: 00000

// Destructuring takes the parts by name; `?name` binds undefined where the field is absent.
name, ?email := response.user
io.print(f"{name} {email}")                 // Grace undefined

// Several fields at once, under names of our own: the name form reads them into an array, which unpacks.
who, phone := response.user.(name, ?phone)
io.print(f"{who} {phone}")                  // Grace undefined

// The subset access keeps the record shape: only the fields that are there, a soft miss left out.
contact := response.user@("name", ?"phone")
io.print(contact)                           // {"name": "Grace"}

// Defaults for a record of options: each field is set only when missing.
opts := {port: 9090}
opts.port ?= 8080
opts.host ?= "localhost"
io.print(f"{opts.host}:{opts.port}")        // localhost:9090
```

## Closures and first-class functions

Functions are values and capture surrounding variables by reference. Returning a record of closures is an idiomatic way
to model a small object with private state.

```go
io := import("io")

make_counter := func(start) {
  n := start
  return {
    next:  func()  { n += 1; return n },
    reset: func(v) { n = v },
    value: func()  { return n },
  }
}

c := make_counter(10)
c.next()
c.next()
io.print(c.value())   // 12
c.reset(0)
io.print(c.next())    // 1

// Functions are values — pass them around.
apply := (fn, xs) => xs.map(fn)
io.print(apply(x => x * x, [1, 2, 3, 4]))   // [1, 4, 9, 16]
```

## Modules with explicit exports

A `.kvn` file becomes a module by marking names with `export`. A module initialises once per run and holds nothing
that changes: when its top-level code ends, everything it holds is frozen, so importers never affect each other. An
import names the module by its path from the script's directory without the extension (the CLI mounts that
directory), so `kavun docs/examples/modules.kvn` runs from any working directory.

```go
// geometry.kvn
export pi := 3.14159265358979d
export area := r => pi * r * r
export circ := r => 2 * pi * r
```

```go
// main.kvn
io := import("io")
geo := import("geometry")

radii := [1, 2, 5, 10]
table := radii.map(r => ({r: r, area: geo.area(r), circ: geo.circ(r)}))

for row in table {
  io.print(f"r={row.r:>3d}  area={row.area:>10.3f}  circ={row.circ:>10.3f}")
}
```

A name can be read straight from the import:

```go
// double.kvn
export double := func(x) { return x * 2 }
```

```go
double := import("double").double
double(21)   // 42
```

## Errors as values

`error(payload)` returns a first-class error value. A function may return either a normal result or an error, and the
caller branches with the type test `r is error`. The payload can be any value — including a record with structured
details.

```go
io := import("io")

parse_port := func(s) {
  // s.int() raises on a bad parse; the explicit member default is the maybe-missing spelling
  n := s.int(undefined)
  if n is undefined          { return error({code: "bad_format",   input: s}) }
  if n < 1 || n > 65535      { return error({code: "out_of_range", value: n}) }
  return n
}

inputs := ["8080", "70000", "abc", "443"]

for raw in inputs {
  r := parse_port(raw)
  if r is error {
    info := r.value()
    io.print(f"reject {raw}: {info.code}")
  } else {
    io.print(f"accept {raw} -> {r}")
  }
}
```

## Defer, recover, and named results

For Go-style cleanup and recoverable runtime errors, Kavun supports an optional named return value and `defer` /
`recover()` bound to function frames. A deferred function can read or modify the named result and call `recover()` to
catch a raised error (whether produced by the VM or via the `raise` builtin). Fatal errors (stack overflow, an
internal invariant, `raise(x, true)`) are not recoverable.

```go
safe_div := func(a, b) any result {
    defer func() {
        e := recover()
        if e != undefined {
            // e.is_runtime() is true, e.kind() is "division_by_zero"
            result = error({op: "safe_div", reason: e.kind()})
        }
    }()
    result = a / b
}
```

Full example: [`docs/examples/defer_recover.kvn`](examples/defer_recover.kvn).

## The shape of a decisioning script

`require` up front, happy path after — and, when the host wants a decision back rather than an error, one
top-level `defer` that turns a failure into that decision. `defer` works in a script's own body, so no function
wrapper is needed.

```go
decision := undefined
stage := "inputs"

defer func() {
    e := recover()
    if e != undefined {
        decision = {ok: false, stage: stage, kind: e.kind(), why: e.value()}
    }
}()

require(input is record, {field: "input", reason: "not a record"})
require(input.currency == "EUR", {field: "currency", reason: "unsupported", got: input.currency})

stage = "scoring"
decision = {ok: true, total: input.amount * 1.015d}
```

A failed `require` answers kind `"requirement"` with the payload untouched, so the rejection reaches the handler —
and the host — as structure rather than as a sentence. The handler must be registered before the code it guards,
and every variable it reads must be declared above it.

Full example: [`docs/examples/script_outcome.kvn`](examples/script_outcome.kvn).

## Variadic parameters, spread, and membership

Variadic parameters collect extra arguments into an array; the same `...` syntax spreads an array back into a call site.
Membership checks (`in`, `not in`) work uniformly on strings, arrays, records, dicts, and ranges.

```go
io := import("io")

stats := func(label, ...xs) {
  return {
    label: label,
    n:     len(xs),
    min:   xs.min(),
    max:   xs.max(),
    avg:   xs.avg(),
  }
}

samples := [3, 1, 4, 1, 5, 9, 2, 6, 5, 3, 5]
io.print(stats("primes", 2, 3, 5, 7, 11))
io.print(stats("samples", samples...))

// Membership and slicing as expressions.
allowed := ["GET", "POST", "PUT"]
method  := "DELETE"
io.print(method in allowed)              // false
io.print("err" in "alert: error 42")     // true
io.print(samples[::-1])                  // reversed copy
io.print(samples[1:8:2])                 // strided slice
```

## Init-scoped `if` and block-local `:=`

Both `if` and `for` accept an init statement. Inside that init, `:=` declares a variable confined to the block, while
plain `=` modifies the surrounding scope. This makes "compute, then test" patterns local without polluting the outer
namespace.

```go
io := import("io")

classify := func(s) {
  // `n` is local to this if/else chain.
  // s.int() raises on a bad parse; the explicit `undefined` default makes it a probe.
  if n := s.int(undefined); n is undefined {
    return f"{s}: not a number"
  } else if n == 0 {
    return f"{s}: zero"
  } else if n % 2 == 0 {
    return f"{s}: even ({n})"
  } else {
    return f"{s}: odd ({n})"
  }
}

for s in ["7", "12", "0", "abc", "-3"] {
  io.print(classify(s))
}

// `n` is not visible here — it lived only inside the if/else.
io.print(type_name is undefined)   // false; outer scope intact
```

## Typed declarations

A variable, a parameter or a result may declare a type; it then only ever holds a value of that type, and every
store into it is checked — a `byte` widens to an `int`, an `int` to a `decimal`, while text given to a number is
refused at the store. `?` on a name lets the slot have no value (`undefined`), a parameter's default is what it holds
then, and `??` gives a typed variable its value from a part that may be missing. An untyped name (`x := …`) is
never checked. This one is in [`docs/examples/typed.kvn`](examples/typed.kvn).

```go
io := import("io")

// a typed parameter is a contract with the caller: a byte widens to an int, text is refused at the call;
// `?` lets the caller have no value, the default is what the parameter holds then
fee := func(decimal amount, int ?tier = 1) decimal {
  rate := if tier >= 3 then 0.005d else if tier == 2 then 0.01d else 0.015d
  return (amount * rate).round(2, rounding.half_even)
}

// several results, named and typed: the end of the body answers [count, total]
summarize := func(array lines) int count = 0, decimal total = 0 {
  for decimal line in lines {
    count++
    total += line
  }
}

orders := [
  {id: "A-1", amount: 120.50d, tier: 2},
  {id: "B-7", amount: 980d,    tier: 3},
  {id: "C-3", amount: 45d},                // no tier: the soft read answers undefined
]

decimal ?largest
array fees = []
for order in orders {
  decimal f = fee(order.amount, order.?tier)   // undefined: the parameter takes its default
  int tier = order.?tier ?? 1                  // a typed variable takes the fallback for a missing part
  fees.push_in_place(f)
  largest = if largest == undefined || order.amount > largest then order.amount else largest
  io.print(f"{order.id}  tier {tier}  fee {f:>6}")
}

int n, decimal sum = summarize(fees)
io.print(f"{n} fees, total {sum}, largest order {largest}")

// a store the slot refuses raises at the store, catchable like any error
try := func(f) any result { defer func() { e := recover(); if e != undefined { result = e } }(); result = f() }
io.print(try(func() { return fee("12.50") }))
io.print(try(func() { int count = 1; count += 0.5; return count }))
```

It prints:

```text
A-1  tier 2  fee   1.20
B-7  tier 3  fee   4.90
C-3  tier 1  fee   0.68
3 fees, total 6.78, largest order 980
(fee) argument amount expects type decimal, got string
(count) expects type int, got float
```

## A loan schedule with `fin`

The `fin` module answers exact decimals at a stated rounding. Each result is rounded once, on its own — so a
schedule takes one rounded series (here the balance) and derives the other columns from it, which makes every row
reconcile to the cent. This one is in [`docs/examples/loan.kvn`](examples/loan.kvn).

```go
// A loan schedule with the fin module: every amount is an exact decimal at a stated rounding.
io := import("io")
fin := import("fin")

principal := 25000
rate      := 0.004d         // 0.4% a month (4.8% a year, nominal)
months    := 12
round     := rounding.half_even

payment := -fin.payment(rate, months, principal, 0, fin.timing.arrears, 2, round)  // fin's sign: money paid back is negative
io.print(f"monthly payment: {payment}")

// Each fin result is computed exactly and rounded once, so independently rounded columns can disagree by a cent.
// A schedule therefore takes ONE rounded series — the balance — and derives the rest from it: the principal repaid
// is the drop in the balance, the interest is what the payment leaves over. Every row then reconciles exactly.
previous := principal
total_interest := 0d
for period in 1..(months + 1) {
  balance  := fin.balance(rate, period, months, principal, 0, fin.timing.arrears, 2, round)
  repaid   := previous - balance
  interest := payment - repaid
  total_interest += interest
  if period <= 3 || period == months {
    io.print(f"{period:>3}  interest {interest:>8}  principal {repaid:>8}  balance {balance:>9}")
  }
  previous = balance
}
io.print(f"total interest: {total_interest}")   // = 12 × payment − principal, to the cent

// the inverse question: what rate does this payment imply?
io.print(f"implied rate: {fin.rate(months, -payment, principal, 0, fin.timing.arrears, 6, round)}")
```
