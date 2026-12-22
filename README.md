[![Stand With Ukraine](https://raw.githubusercontent.com/vshymanskyy/StandWithUkraine/main/banner-direct-single.svg)](https://stand-with-ukraine.pp.ua)

# Kavun

![Kavun Logo](kavun-small.png)

Kavun (кавун, watermelon) is a lightweight, fast, embeddable scripting language for Go, built for code that has to
be right: business rules, financial calculations, game logic, and scripts written by AI agents. **Types are
optional**: leave them out where simplicity matters, or declare them on variables, parameters and results where
you want a contract. A declared contract is checked at compile time where possible and at run time otherwise.
**Nothing fails silently**: every operation answers a valid value or raises a catchable error. There is no silent
`undefined`, `NaN`, wrap-around or text-to-number guessing, and every error comes with a hint that says what to
write instead. Scripts run on a deterministic bytecode VM written in pure Go. A module grant sandboxes them, so
embedding Kavun in Go services and tools is straightforward.

**Use cases:** business rules and decisioning, financial calculations, game logic, internal tooling, and sandboxed
scripts and queries written by AI agents.

## Key Features

- **Optional types**: untyped `x := e` for quick scripts, typed `int x = e` and
  `func(decimal total, int qty = 1) decimal { … }` where a contract matters. Every store into a typed slot, and every
  argument and result, is checked: at compile time where the value is known (`int n = "5"` is a compile error),
  at run time otherwise.
- **Type aliases, enums and the type test**: `type number = int | float | decimal` names a type expression,
  `type level = enum { low as "Low" = 1, high as "High" = 2 }` declares a closed set of elements (equal only to
  themselves, ordered by declaration, each with a name that is its text only when asked, `string(e)`, and an
  optional constant value, `e.value()`), and `x is int | undefined` tests a value's exact type.
- **Source modules**: a `.kvn` file exports names (`export rate := 0.2d`, `export type shape = …`) and is imported
  by its path, `rules := import("rules/vat")`. A module is a namespace checked at compile time, initialises once
  per run, holds nothing that changes, and has no world effects while it initialises; the host mounts the sources
  (`MountModules(prefix, fsys)`), so nothing outside them is reachable.
- **One failure mode, with advice**: no silent zero, `undefined` or `NaN`, and overflow raises instead of
  wrapping. Each error has a kind, a message, a trace, and a hint (`hint: convert explicitly: decimal(s)`). That
  makes failures easy to fix for people and for AI agents alike.
- **Strict reads, explicit absence**: a missing key, field or index raises. Mark the slot that may be absent with
  `?` (`cfg[?"host"] ?? "localhost"`, `r.?a.?b`). Read several parts at once with `xs[0, 2]`, `r.(a, b)` and
  `d@("a", "b")`.
- **Exact numbers and dates**: `decimal` is a first-class type for money. `date` (civil days, `d"2026-01-31"`)
  sits next to a strict, zone-aware `time`. The `fin` module covers loan payments, NPV/IRR, depreciation and rate
  conversion as exact decimals at a stated rounding (backed by [fin128](https://github.com/jokruger/fin128)).
- **Conversion decided per type**: implicit only where nothing is lost (`1 + 1.5`, `true + 1`). Text never
  equals a number (`1 == "1"` is `false`), and a float is never an index.
- **One reading per expression**: `if c then a else b` replaces the ternary, `??` gives a fallback for
  `undefined`, and `&&` / `||` answer a bool. An ambiguous form such as `a < b < c` is a parse error whose hint
  writes the explicit one.
- **Functions**: arrow lambdas (`x => x * 2`), optional parameters (`?x`, `x = d`), several results
  (`q, r := divmod(17, 5)`), placeholder partials (`add(1, _, 3)`), and `defer` / `recover` / `require` for
  cleanup and input checks.
- **Expressive collections**: fluent chaining with consistently named members (`keep_if`, `sort_by`,
  `group_by`, `split_once`, …). Collections are non-mutating by default, and `_in_place` and `freeze()` are the
  explicit opt-ins. Destructuring has exact counts and rest parts (`first, ...rest := xs`).
- **Text done properly**: f-strings and runtime templates with one format-spec language (`f"n={n:5d}"`).
  Conversions among `string`, `runes`, `bytes`, `rune` and `byte` are lossless; `uuid` and `regex` (RE2,
  `re"[0-9]+"`) are builtin types.
- **Deterministic and sandboxed**: single-threaded with no goroutines exposed. Pure modules (`math`, `json`,
  `regex`, `fin`, …) are importable by default, while world modules (`os`, `fs`, `exec`, `io`, `clock`) need an
  explicit grant from the host. The host bounds every run: call depth, operand stack, the memory it holds
  (estimated, refused before an allocation that would pass it) and a deadline.
- **Built to embed and extend**: a small Go API (`Script`, `Compiled`, `Eval`), host types and modules declared
  with typed function headers, and a reference generated from the source. An AST optimizer does purity-driven
  constant folding (see the [purity contract](docs/purity.md)).

## Quick Start

Install the cli with Go's toolchain:

```bash
go install github.com/jokruger/kavun/cmd/kavun@latest
```

Or download a prebuilt binary from the [latest release](https://github.com/jokruger/kavun/releases/latest); each
archive carries `LICENSE`, `NOTICE` and `THIRD_PARTY_NOTICES`, the licences of the libraries linked into the binary.

Then you can run Kavun scripts with the `kavun` command or using hashbang:

```go
#!/usr/bin/env kavun

io := import("io")

result := [1, 2, 3, 4, 5, 6]
  .keep_if(x => x % 2 == 0)
  .map(x => x * x)
  .reduce(0, (sum, x) => sum + x)

io.print(f"sum of even squares: {result}")
```

Types are optional: declare them where a contract matters, and leave them out where they would only add noise.
In `order.kvn`:

```go
io := import("io")

// typed where a contract matters
discount := func(decimal total, string tier = "basic") decimal {
  rate := if tier == "gold" then 0.10d else 0.02d
  return total * rate
}

// untyped where simplicity matters
order := {total: 120.00d, tier: "gold"}
coupon := order[?"coupon"] ?? "none"

io.print(f"discount: {discount(order.total, order.tier)}, coupon: {coupon}")
discount("120", "gold")
```

```text
discount: 12.0000, coupon: none
Runtime Error: invalid_argument_type: (discount) argument total expects type decimal, got string
	hint: convert explicitly: decimal(s)
	at order.kvn:14:9 in order
```

When a script fails, the error line says what happened and a `hint:` line says what to write instead (`--no-hints`
turns it off; on a terminal the error is in colour, which `--color never` or `NO_COLOR` turns off) — for
`high := scores.filter(s => s > 5)` in `app.kvn`:

```text
Runtime Error: invalid_method: type array has no method filter
	hint: use keep_if
	at app.kvn:2:16 in app
```

See more [examples](docs/examples.md), or the [cheat sheet](docs/cheatsheet.md) for a one-page syntax reference.

## Benchmark Results

Full benchmark results are available in the
[Kavun Benchmarks report](https://github.com/jokruger/kavun-benchmark/blob/main/results/REPORT.md).
A summary is shown below:

| Rank | Engine | CPU geomean | Avg rank | Worst ratio | Wins | Mem geomean | Tasks run | Missing |
|------|--------|-------------|----------|-------------|------|-------------|-----------|---------|
| 1 | kavun | 1.12× | 1.56 | 1.65× | 5 | 1.04× | 9 | 0 |
| 2 | golua | 1.29× | 3.00 | 1.71× | 1 | 73.75× | 9 | 0 |
| 3 | gopherlua | 1.33× | 2.78 | 2.68× | 2 | 52.79× | 9 | 0 |
| 4 | starlark | 1.83× | 4.11 | 3.51× | 1 | 50.97× | 9 | 0 |
| 5 | tengo | 3.02× | 4.44 | 37.34× | 0 | 380.26× | 9 | 0 |
| 6 | goja | 4.00× | 6.11 | 9.59× | 0 | 91.44× | 9 | 0 |
| 7 | risor | 5.51× | 6.00 | 152.06× | 0 | 1001.67× | 9 | 0 |

## Documentation

- [Installing](docs/installing.md) - Instructions for installing the Kavun CLI.
- [The `kavun` command](docs/cli.md) - Running, checking, testing, compiling and signing scripts; the reference
  from the command line; exit codes and JSON diagnostics.
- [Embedding](docs/embedding.md) - Guide to embedding the Kavun runtime in Go applications.
- [Language Reference](docs/language.md) - Syntax, expressions, statements, functions, modules, built-ins, and diagnostics.
- [Cheat Sheet](docs/cheatsheet.md) - One-page quick reference for syntax and key language features.
- [Type Reference](docs/types.md) - The type families and the language-wide rules: argument roles, conversions,
  member/operator correspondence, callbacks, mutability, truthiness.
- [Reference](docs/reference/builtins.md) - Generated from the source: one page per [type](docs/reference/types/array.md)
  (`docs/reference/types/`), per [module](docs/reference/modules.md), the [builtin functions](docs/reference/builtins.md)
  and the [function matrix](docs/reference/function_matrix.md).
- [Standard Library](docs/stdlib.md) - General notes on the builtin modules: the module type, the grant, the failure policy. The per-module reference is [docs/reference/modules.md](docs/reference/modules.md).
- [Examples](docs/examples.md) - Short, runnable snippets showcasing key language features.
- [Virtual Machine](docs/vm.md) - Virtual machine specifics and limitations.
- [Coding Conventions](docs/conventions.md) - Guidelines for code style and contributions, and how a native function
  is declared (`//kavun:` directives, `go generate ./...`).
- [Design Principles](docs/design_principles.md) - Why the language is shaped as it is: the rules a new member, type or
  operator is checked against.
- [Extending Types](docs/extending_types.md) - Adding a host type: operators, members, callables.

## Contributing

Before contributing, please review [`docs/conventions.md`](docs/conventions.md) for project layout, coding standards and
repository contracts.

1. Fork the repository and clone your fork locally.
2. Make your changes in a focused branch.
3. Run `go generate ./...` after changing a native function's doc comment or directive, then the test suite.
4. Add or update tests (end-to-end cases in `kavun_test.go`) for any change that affects language or runtime
   behavior.
5. Open a pull request describing the motivation for the change and any new or changed semantics.

## License

This project is licensed under the MIT License. See the `LICENSE` file for details.

### Acknowledgements

This project is based on script language Tengo by Daniel Kang. A special thanks to Tengo's creator and contributors.

See the `NOTICE` file for the full third-party license texts, and `LICENSE` for this project's.