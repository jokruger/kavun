# TODO list for Kavun - these are just notes, not necessarily a roadmap or priority list

## AI-friendliness / authoring feedback

  Use case added 2026-12-03: **LLM / AI-agent authors** — an agent writes short expressions and scripts (a
  sandboxed `inspect(id, expr)` query over a cached tool result is the model case), and Kavun as an internal
  tool. A model does not know Kavun from training, so what counts is the loop: what it is given in context
  (a compact reference, a skill, an MCP server, `kavun doc` on a shell) and how fast a wrong attempt is
  corrected (hints, `kavun check`, the LSP). Probed 2026-12-03 with agent-style queries; the entries marked
  (agent) below come from that.

  - **PRIORITY (agent): hints for foreign names — the first stage of "Did you mean …?" below.** A curated table
    of names other languages use, each pointing at the Kavun spelling, consulted where an unknown member,
    builtin or module function is reported: `filter` → `keep`, `println` / `io.println` → `io.print`,
    `length` / `size` → `len()`, `starts_with` / `startsWith` → `has_prefix`, `to_upper` → `upper`,
    `includes` → `contains`, `find` → `index` / `keep(...).first()`, … (to be collected from Python, JS, Go,
    Rust, Tengo habits; every row pinned by a test). No edit distance needed for this stage; the member tables
    and `kavun_reference.json` already hold the rosters for the next one. Also a hint on a strict-read miss
    (`"node" not found in record` → "write `x.?node` when the field may be absent") and on a placeholder lambda
    that reached an operator. Decided 2026-12-03: the hint is its own part of the error, never text
    appended to the message (messages stay stable, a JSON diagnostic carries it as a field), showing it is
    configurable (a CLI flag, a `Script` / host option), and it is computed LAZILY, at the engine boundary —
    only when the host processes the error (prints it, serialises it, asks for it), never at the raise: an
    error a script recovers must not pay for a hint nobody reads. Mechanism to design: a function assigned
    where the error is built and called on demand (the user's sketch; costs a closure per raise and keeps what
    it captures alive), or plain facts stored in the error (kind + subject: type id, the name asked for) with
    one resolver at the boundary (no closure, the error stays data; needs the facts to be enough — a record's
    field list is run-time state). Compile errors are not on a hot path and may compute theirs eagerly.
  - **(agent) One "foreign habits" table, two outputs — and the agent reference now, not later.** The table
    above feeds the hints AND the "habits from Go / Tengo / Python / JS that are wrong here" section of the
    single-file agent reference (`docs/llms.txt`, entry below); the rest of that file is generated from
    `kavun_reference.json` by the docs tool, so it cannot go stale and does not have to wait for the syntax
    to settle. Its examples run under the same example runner as the reference's.
  - **(agent) CLI subcommands** — decided 2026-12-03: subcommands, not more flags (more are coming: the
    compiled-binary idea among them); a bare `kavun file.kvn` keeps running the file. Today the CLI is flags
    only — no check, no doc, no way to run an expression without a file. Wanted: `kavun run` (a file, an
    expression given on the command line, or stdin), `kavun check` (entry below; `--json`), `kavun doc <name>`
    (`kavun doc array.keep`, `kavun doc io`, a search form — the reference embedded in the binary, so an agent
    with a shell looks a member up instead of guessing), and `--json` for a RUN's error too (kind, category,
    position, trace, hint). The compiler stops at the first error today (two unresolved names report one —
    probed), so multi-error reporting belongs with `check`.
  - **(agent) A mistake corpus** — a test table of typical wrong scripts, each with the error kind and the hint
    it must produce: the regression suite of the hints and of the rules above. First rows are the 2026-12-03
    probes (`filter`, `io.println`, `_.phase == "Running"`, `s.is_empty` without its call, `sort(key)`,
    `max(key)`, a strict-read miss on a ragged record, `() => {a: 1} == …` — an arrow body that starts with a
    record literal is a parse error today).
  - **(agent) Keyed members on the sequences** — `sort`, `min`, `max`, `unique` / `dedup` take no key today
    (`pods.sort(x => x.restarts)` → `(sort) expected (), got 1 argument`; `pods.max(x => x.restarts)` reads the
    function as the default and raises `record > record`), and there is no grouping. Wanted: order / pick /
    deduplicate by a key function, `group_by(key)` → dict of arrays, `count_by(key)` → dict of counts. Spelling
    to decide: a `_by` family (`sort_by`, `min_by`, `max_by`, `unique_by`, `group_by`, `count_by`; one rule —
    "`_by` takes a key function") versus a second form of the existing name (`sort([key])` is unambiguous by
    count, `max(key)` is NOT: it collides with `max([default])`, and a function is a legal default). Also to
    settle there: descending order, several keys (a key answering an array?), the `_in_place` twins, and which
    of them `string` / `runes` / `bytes` get (`TestSequenceMemberParity`).
  - **(agent) An `inspect`-pattern example** — `docs/examples/`: a host that caches a large tool result and
    answers expressions over it, with the one-paragraph crib an agent needs in its prompt.
  - **DECIDED 2026-12-03, to design (agent): one argument role per member name — split the function reading
    from the value readings; the plain name takes values, the predicate form is `_if`.** Reverses
    `docs/types.md` § "One name, one operation — the argument's type selects the reading" for the function
    reading. The trouble with the type-selected reading is that a MISTAKEN argument
    lands in another valid reading instead of raising, and that `x.keep(y)` cannot be read without knowing what
    `y` holds. Probed that day:
    - `pods.keep(_.phase == "Running")` → `[]`: the placeholder covers `_.phase` only, the comparison answers
      `false`, and `keep(false)` is a legal value reading.
    - `[1, f, 5].remove(f)` calls `f` as a predicate while `[1, f] - f` removes the element `f` — the one place
      the operator and its member disagree (a function held as an element cannot be matched by a member at all).
    - `contains(pred)` ≡ `any(pred)` and `any(2)` ≡ `contains(2)`: two names, the same two readings.
    - Element versus run is type-selected too and bites only on nested arrays: with `y := [1]`,
      `[[1], [2], 1].remove(y)` → `[[1], [2]]` (the run `[1]`, i.e. the element `1`), and
      `[[1], [2]].contains(y)` → `false`. On `string` / `runes` / `bytes` the two readings cannot disagree
      (`"banana".remove("a") == "banana".remove('a')`).
    Members concerned: `keep`, `remove` (+ `_in_place`), `count`, `contains`, `index`, `index_last`, `any`, `all`
    on array / string / runes / bytes / range / dict. The ruling: the plain name takes values and is exactly its
    operator (`remove` ≡ `-`, `contains` ≡ `in`); the predicate form is `_if` (`keep_if`, `remove_if`,
    `count_if`, `index_if`; `any` / `all` predicate-only, their value reading being `contains`) — next to `_by`
    for a key function, so a function argument's role is always in the name. The wrong kind of argument raises
    and names the other spelling (and `filter` hints at `keep_if`). Rejected: the predicate on the plain name
    with a `_val` twin (`s.contains_val("x")` on text; the operator would map to the suffixed name). Open for
    the design: `index_last_if`, the `_in_place` twins, the no-argument blank-set reading, and whether element
    / run / set stay type-selected with the nested-array case handled on its own (they cannot disagree on
    text, so separate names there would be pure cost).
  - **DECIDED 2026-12-03, to design (agent): a function has no equality.** `==` compares CONTENT everywhere else
    (`1 == "1"`, `[1] == [1]`); a function has no content to compare, so today its `==` silently answers a
    different question, identity: two functions with the same source are unequal (`f == g` → `false`), and a
    function against any other value is `false` without a word — which is how `_.phase == "Running"` (the
    placeholder covers `_.phase` only) reaches `keep` as `false`. The rule, Go's: a function is a value to
    hold, pass and call, and `==` / `!=` with a function operand RAISES, whatever the other side; `undefined`
    is the one thing it may be compared with ("is there one?", the universal operator rule — verify it runs
    before the type's hook). Consequences, all loud: `[f] == [f]`, `unique` / `dedup` / `contains` / `remove`
    over function elements raise; a value member handed a function raises BY THIS RULE and names its `_if`
    form (the split above needs no check of its own); a function literal written straight into `==` is the
    same error reported at compile time. Identity, when a script does need it (handler lists), is asked by
    name — a member such as `f.is_same(g)`, which also takes over the bound-member reading (`"ab".upper ==
    "ab".upper`, decided in the callable-descriptor design, so this reverses that cell). Second rule, same
    root, DECIDED 2026-12-03 as well — a function has no truth value; presence is asked explicitly
    (`cb != undefined`, as Go's `cb != nil`). TRUTHINESS — a function is always truthy today and `f && g` answers `g`, so
    `keep_if(_.a && _.b)` would silently test only `_.b`. Truthiness being derived (`x != T()`), a type with
    no `!=` and no `T()` has none: `if f`, `!f`, `f && g`, `f ? a : b` would raise, and "do I have a callback"
    is `cb != undefined` / `is_function(cb)`. The stronger case, probed 2026-12-03: a FORGOTTEN CALL. A
    member without its `()` is a bound member, so `"abc".is_empty ? "EMPTY" : "no"` → `"EMPTY"`,
    `!s.is_empty` → `false`, and `["", "a"].keep(_.is_empty)` keeps both — silently, in a language where every
    zero-argument operation is a call. Rejected: keeping the truth value and refusing only what
    is provable at compile time (it misses the function a callback answers at run time). The raise carries
    the hint ("did you mean `s.is_empty()`?" for a bound member, `cb != undefined` otherwise).
  - **(agent) A prepared-query entry point — needs its own design session.** `Eval` per call: wraps the text,
    compiles, converts EVERY parameter Go → Kavun (`ValueOf`), allocates a VM, runs, converts back; and it takes
    one expression only. In the `inspect` pattern the data is the same across calls and the expression differs,
    so the reconversion is the waste (a host can avoid it by hand with `Script` / `Compiled.Set`); a compile
    cache matters for the rules-engine case instead. To design: bind data once (frozen) and run many
    expressions against it; a pooled VM; a few statements, not only one expression; the module grant stated,
    not inherited; a deadline; a result size cap answering `truncated`; how errors and hints come back.
  - **(agent) Lazy host-data binding — an idea, to design separately, and only after measuring.** `ValueOf`
    walks a Go structure eagerly (320 records × 40 fields ≈ 13k values built for an expression that reads two
    fields each). A view over `map[string]any` / `[]any` would convert a child on read, but it must answer the
    whole dict / array roster or materialise on touch. Likely cheaper first steps: the prepared query above
    (conversion paid once per payload), and decoding cached JSON straight to values with `stdlib/json`'s
    `Decode` instead of through `map[string]any`.

  - **Strict assignment stays opt-in — ruled 2026-12-03.** `=` to an unresolved name declares it
    (`-strict-assign` / `Script.SetAssignmentMode(compiler.AssignmentModeStrict)` remain the opt-in). The
    user's reasons: a mistyped name is a whole class of mistakes of which assignment is one instance, so a
    strict default does not solve it; and manual scope control is like manual memory management — useful,
    unnecessary in most scripts. The typo itself (`totl = total + i` runs, `total` unchanged; a misspelled
    host output binding is never read by the host) is better caught as a CHECK than as a language rule —
    idea for `kavun check` below: "assigned but never read" and "declared output binding never assigned"
    warnings, which cover the class without touching `=`.
  - **"Did you mean …?" hints**, behind a flag (verbose diagnostics on/off — CLI flag + `Script` option),
    for unknown methods, module members and unresolved identifiers: edit distance against the receiver's
    member roster / the module's exports / the visible symbols. The member rosters it needs exist (the
    generated `Methods` tables, `kavun_reference.json`).
  - **`kavun fmt`** — one canonical source layout (gofmt-style, not configurable), so diffs carry only
    semantic changes. Needs the parser to keep comments in the AST, and a printer.
  - **Compile-time member checks, no type system needed.** Rule throughout: diagnose only when CERTAIN;
    "unknown" stays silent at compile time and the runtime still raises (never a false positive). Tiers:
    - **A. Binding provenance** — a symbol bound by `:= import("io")` and never reassigned anywhere in the
      file (closures included — visible at compile time) has a known export set: builtin modules' exports
      already exist at compile time (`core.LookupModule(name)` and the module type's member table); user modules too when
      `export` is a literal `{...}`. Catches `io.printf`, `math.pii` as compile errors.
    - **B. Flow-insensitive local inference** — a local is "known type T" iff every assignment to it is a
      literal or a constructor (`[...]`, `"..."`, `int(x)`, …), else "unknown". Catches
      `a := [1,2,3]; a.lenght()`.
    - **C. Optional type annotations** — the only route to completeness; see "optional static types" below.
    Build A+B once inside `compiler` as a reusable analysis: it is exactly what an LSP needs (completion,
    hover, go-to-definition, diagnostics), so the checker, the hints and the LSP share one engine.
  - **`kavun check` + machine-readable diagnostics** — parse, resolve, compile and run the static checks
    WITHOUT executing; non-zero exit on any problem; `--json` emits one record per diagnostic, e.g.
    `{"severity","kind","message","file","line","col","end_col","hint"}`. Go-side twin `Script.Check()`
    returning the same structs, so a host can validate a script on save, before it ever runs. Consumers: AI
    agents (validate without side effects), hosts, CI, and the LSP (its diagnostics ARE this struct — design
    it once). Worth pairing with multi-error reporting (the compiler is believed to stop at the first error
    — verify), which needs error recovery in parser and compiler.
  - **LSP** — on top of the shared analysis engine and the diagnostic struct above.
  - **(agent) MCP server and skill.** The MCP server gives an agent `check`, `run` (pure grant, deadline),
    `doc` and `search` as tools; the skill is the crib + the habits list + "use `kavun check` / `kavun doc`",
    generated with the docs. Placement ruled 2026-12-03: the MCP server and the LSP are their OWN commands
    (`cmd/kavun-mcp`, `cmd/kavun-lsp`, beside `kavun-gen` / `kavun-docs`), not subcommands of `kavun`. To
    settle in design: dependencies — `go.mod` holds three, all the author's own, and a command package in
    the main module still puts a library it uses into that `go.mod`; so either standard library only (both
    protocols are JSON-RPC 2.0 over stdio — one small shared `internal/` package could serve the two;
    verify against the current specs), or a nested module with its own `go.mod` for the command that needs
    a library.
  - **A single-file AI reference** (e.g. `docs/llms.txt`; generated — see the "foreign habits" entry above) — the
    cheatsheet compressed, plus a "habits from Go/Tengo/Python that are wrong here" list (no `try`, no
    `x, err :=`, no `nil`, no silent zero values, no `_safe` twins, `[default]` member form vs free form,
    `undefined` vs raising, …). Every example in it executable and verified, like the rest of `docs/`.

## Benchmarks / positioning

  Noted 2026-12-03 from a read of `github.com/jokruger/kavun-benchmark` (report of 2026-12-02: Kavun first at
  CPU geomean 1.12×, memory 1.04×; nine tasks — recursion, loops, closures, string building / search, array
  indexing; compile cost excluded on purpose). What it does not measure is the agent / query use case, nor the
  engines an outside article named as the alternatives there (Expr, CEL).

  - **A query suite, reported apart from the script suite** — agreed. Filter + project over N records, group
    and aggregate, top-N by key, search over log lines, ragged nested reads. Engines: the current seven plus
    Expr, CEL and a jq implementation (the baseline the pattern is named after). Apart, because the expression
    engines cannot run `fib` or a loop and would only collect missing-task penalties in the script suite.
  - **A cold-path metric** — agreed. Compile + ONE run, with Go data in and a Go result out; reported beside
    the hot-loop numbers, not instead of them. An agent's expression is new every time, so compile cost and
    data conversion are part of what it pays.
  - **A callback-members task** — `map` / `keep_if` / `reduce` with lambdas: the host re-entry cost noted under
    Optimizations, which no current task touches.
  - **A finance task** — a loan schedule or NPV in exact decimals. The other engines have no decimal type; the
    comparison needs care to stay fair (float there is a different result, a bound decimal library a different
    question).
  - **Kavun against its own earlier versions** — a release-to-release regression track.
  - **A feature comparison page in the docs** — sandbox, determinism, resource limits, decimals, next to the
    numbers. Every claim about another engine verified against that engine, not recalled.
  - **The benchmark README is stale against its report** — it describes a `Kavun0` column and a
    `closures_iife` task; the report of 2026-12-02 has neither.

## Resource budgets

  Noted 2026-12-03. What bounds a run today: call depth (1024 frames) and the operand stack (2048), both fatal
  `stack_overflow`; time, by a `RunContext` deadline / `VM.Abort` polled at loop back-edges, calls and callback
  elements (wall-clock, so not reproducible, and one long native call is not interrupted); one count-driven
  allocation, by `MaxSequenceLen` = 2^32 elements — a panic guard, not a budget. NOTHING bounds total memory
  (`docs/vm.md`: a grown sequence "is bounded only by memory"), and Go running out of memory is not a panic:
  it ends the process, past `VM.Run`'s backstop. A host running untrusted or agent-written scripts needs more
  (docs must stay honest about this until it exists).

  - **A per-run sequence ceiling** — `MaxSequenceLen` as a setting of the run instead of a constant. The
    cheapest step; stays a recoverable `invalid_value`, being driven by an argument the script chose.
  - **A memory budget** — allocation counted against a per-run limit. The arena is the one place values are
    handed out, so it is the natural accounting point; what a native allocates outside it (Go strings, slices
    grown by append) needs its own charge.
  - **A step budget (fuel)** — a deterministic work counter. Ruled 2026-12-03: charged at the EXISTING poll
    points (loop back-edges, script-function calls, callback elements), not per instruction — coarse, and
    near-free on the hot loop; plus a per-element charge inside the sequence members and other natives whose
    work grows with their input (`sort`, `repeat`, `json.decode`, `re`), so one native call cannot hide
    unbounded work. Reproducible where a deadline is not: same script, same data, same count.
  - **Budget exhaustion is FATAL, with its own kind** — ruled 2026-12-03. Like `stack_overflow`, the existing
    resource limit: the host gets a typed error, no `recover()` sees it, the script cannot catch it and go on
    consuming. Adds a kind to the fatal set (`errs`, `TestErrorKindSeverityAndCategory`, the docs' "and nothing
    else").
  - **One `Limits` struct** — frames, stack, steps, memory, sequence length, result size, in one documented
    place instead of `vm.NewVM`'s two positional arguments; see "Instance model for engine configuration".
  - **A usage report after a run** — steps, allocation, peak stack. A host can meter or log; equal input
    giving an equal step count is an audit property and a determinism test.
  - **An expression-only compile mode** — no loops, no declarations: the CEL-style "auditable, terminates"
    argument on demand. With the step budget, cost is bounded by the size of the data.

## Determinism

  Noted 2026-12-03. The claim is already made (`docs/cheatsheet.md`: "same input, same bytecode, same output,
  every time") and a probe held: dict / record rendering, `keys()`, `for k, v in d` and `json.encode` are in
  sorted key order and byte-identical across runs; `rand` is pure behind an explicit seed; the world modules
  sit behind the grant; named zones depend on the host's tzdata and the docs say so. What is missing is the
  scope stated precisely, a test that enforces it, and the items below.

  - **TO DO, decided 2026-12-03: `sort` must be stable.** Array `sort` calls `slices.SortFunc`, which Go
    documents as not guaranteed stable, so elements that compare equal but are distinct (`1` and `1.0`; two
    records under the coming `sort_by`) come out in an order that is Go's algorithm's — repeatable on one Go
    release, free to change with the toolchain. Stable sort for `sort` / `sort_in_place` on every type that
    has it; `sort_by` stable by definition, stated on its page.
  - **State the guarantee's scope** — under the pure grant the result is a function of bytecode and inputs,
    across runs, machines and optimization levels; named-zone results additionally depend on tzdata. ACROSS
    KAVUN RELEASES, ruled 2026-12-03: only documented behaviour stays the same — byte-identical results for the
    same bytecode are not promised (which is why an order nothing documents, like the sort above, has to be
    either pinned or declared unspecified).
  - **A determinism test** — the harness scripts and the doc examples run repeatedly, results compared as
    bytes; a second CPU architecture in CI for floats. `KAVUN_TEST_OPT` already covers the optimization levels.
  - **Float audit across architectures** — believed, not verified: Go may fuse `x*y + z` into one instruction
    on arm64 and not on amd64, which can move the last bit of a float. VM arithmetic runs one operation per
    instruction and should be immune; a native that computes a compound float expression (`math`, `avg`, …)
    may not be. Audit, and force the intermediate rounding where it matters.
  - **A canonical result encoding** — a documented byte form of a value, so a host can hash, sign or cache a
    result. `json.encode` with sorted keys is most of it; number rendering and the non-JSON types need stating.
  - **Record and replay of world reads** — the "inject a deterministic clock" entry (under random ideas)
    generalised: record every world-module answer of a run, replay it later to reproduce a past decision. A
    recording holds whatever the script read, so its retention and privacy are the host's to govern — say so
    in the docs when it exists.
  - **Deterministic diagnostics** — error text is output too: hints and "did you mean" candidates in a fixed
    order.

## Last in line: a Go back end, a JIT

  Recorded 2026-12-03 as ideas, both ranked after everything above.

  - **LOW PRIORITY: a Kavun → Go transpiler (Kavun → Go → binary).** Emit Go source that calls the `core`
    runtime for values and members, then `go build`: a standalone executable, or a Go package a host compiles
    in at build time (rules as a reviewable, diffable artifact; no compiler running in production). It is a
    second implementation of control flow, operators, calls, `defer` / `recover`, error traces, abort polling,
    budgets and the module grant — members and natives are shared through `core` — so the cost is agreement:
    every harness script would run through both back ends (a switch like `KAVUN_TEST_OPT`). Values stay
    dynamically typed, so the gain is where dispatch dominates, not in members or decimal arithmetic. Needs
    the Go toolchain on the build machine. Noted beside it, not requested: a prebuilt runner with the bytecode
    attached gives "one executable" with no new compiler; Go's `plugin` package is believed unfit (cgo, few
    platforms, exact toolchain match) — signed bytecode is the loadable form that exists.
  - **LAST: a JIT.** Go has no supported way to generate and run machine code: executable memory through
    system calls, assembly trampolines per architecture, generated code outside the garbage collector's and
    the stack's bookkeeping (believed feasible without cgo — wazero does it for amd64 / arm64 — but a large,
    specialised codebase), platform limits on writable-then-executable memory, and hardened environments that
    forbid it outright. It speeds up tight integer loops and recursion, which are not the target workloads:
    in rules, queries and decimal work the time goes to members, allocation and decimal arithmetic. Precondition
    before any design: profile evidence that instruction dispatch dominates a real workload. The nearer path
    stays in pure Go — specialised / fused instructions, caching of member lookups, the entries under
    Optimizations.

## random ideas

- **Instance model for engine configuration** — not designed, not started; noted 2026-10-14 during the bytecode
  trust/compatibility design. Today an engine configuration is process-global `core` state: the `ValueTypes`
  table, `BuiltinFunctions`, module registration (`NewModule(...).Register()`), and, once that design lands, the
  host version and signer. Review whether configurations can become INSTANCES — several in one process, each
  with its own modules, types, host version and signer — so one host can serve several applications or tenants
  with different extension sets. It is a significant redesign (every `ValueTypes[v.Type]` lookup becomes
  instance-relative, values would carry or imply their instance, bytecode would bind to one); the benefits are
  isolation per configuration and testability of registrations without global reset.

- enums, need a way to define enums - builtin, as well as in script, ctors from string and from identifier (compiler level), rounding strategies became enums, etc

- use json/v2
- try use new simd package

- editing members taking a list of positions (remove / insert / replace at several positions) — the list is
  an array or a range, as an index list is

- range of runes, range of decimals, range of times, etc + array of decimals, array of times, array of ints, etc => range_T is lazy version of vec_T / array_T / Ts

- analyze what are the most commonly mentioned problems in Python, JS, Lua, etc - ensure Kavun doesn't have them, or has a clear design for them

- functions contracts - a guarantees on inputs/outputs (types, checks, etc)

- compiler-enforced `_in_place` function contract: a user-defined Kavun function may mutate an argument's shared
  body only if its own name is `_in_place`-suffixed — the naming policy is already documented as a hard
  requirement (docs/conventions.md, "Mutating vs Non-mutating Functions"), but nothing checks it today. Needs a
  sound alias-tracing static analysis: track every local alias of each parameter within a function body;
  propagate the check interprocedurally across calls to other user-defined functions (handling forward
  references and recursion without unbounded fixpoint blowup); treat any call through a runtime-supplied
  callback parameter as unprovable/mutating by default; decide how far to trace through branches/loops/early
  returns without either missing a real mutation or rejecting ordinary safe functions so often that the default
  becomes unusable. Once designed, wire it into a host-configurable compile-time check mirroring
  `Script.SetAssignmentMode`, defaulting to on, with an unprovable function being a compile error (a false "safe"
  verdict is worse than none).

- **`range` element-wise arithmetic** — still undecided. What IS decided and must not be reopened casually:
  a range as an OPERAND of array's `+`/`-` is ONE ELEMENT, never a run — only an `array` spreads into an
  array, and materializing is spelled `.array()` at the call site, on the same ground that removed `map`/
  `filter` from the type (a silent materialization answers an `array` today and an `ints` tomorrow).
  `range + array` is answered by the ARRAY, which prepends the range as one element — the range itself has
  no add operator, and `range + int` / `range + range` still raise. Membership `x in range` is a closed
  form. When `ints` lands, `array + ints` needs no new rule: one element, like every other non-array.
  The open question is only
  element-wise SHIFT arithmetic (`range(1,4) + 5` as a shifted range — expressible as a closed form on
  start/stop/step, so laziness survives) — decide it together with the vector/broadcasting backlog below,
  since both concern arithmetic across many elements at once.

- **`bool` arithmetic scope** — deliberately deferred out of the type/operator redesign, not
  rejected. `bool` currently has no arithmetic at all, including with itself (`true + 1`,
  `true + true` are both errors) — that redesign only gave it same-type ordering (`false < true`)
  and unary `^` (logical negation); the comparison redesign (see `## Operators` → "Comparison" in
  `docs/reference/types/bool.md`, and "Truthiness and equality" in `docs/language.md`) later extended `bool`'s ordering (and `==`/`!=`) across the rest of the numeric
  family too (`true < 2`, `true == 1`), but arithmetic is still untouched and still deliberately
  undecided. Whether `bool` should widen into `int` the way `byte` eventually might, or stay
  arithmetic-free permanently, is real future design work, not decided either way yet.

- **`dict`/`record` containment check** — not decided, not started. `dict`/`record` support
  structural `==`/`!=` across each other (see `## Operators` in `docs/reference/types/dict.md`) but
  deliberately have no ordering (`< > <= >=`) at all — a dict has no natural total order the way a
  `string`/`array` does, and Python 3 removing dict ordering (Python 2 had one; it was considered a
  mistake) is real precedent against inventing one here. The one ordering-*shaped* question that
  would have principled meaning is subset/superset ("does every key/value in `a` also appear in
  `b`?"), the same relationship Python's `set`/`frozenset` expose via `<`/`<=`. That's a genuinely
  different, *partial* order, though (two dicts can be simply incomparable), unlike every other use
  of `<` in Kavun — so if this ever gets built, it should be an explicit method
  (`a.is_subset_of(b)`, `a.is_superset_of(b)`), not an operator overload, to avoid giving `<` two
  different kinds of meaning depending on operand type.

- Pipe operator `x |> f(_) |> g(y, _)` — `_` marks where the piped value lands.
- piping and flow (`x |> f1(_) |> f2(y, _) ...`)
  - builtin type member functions allow write nice calc pipes, but user defined functions still will require nesting
  - idea is to be able describe a pipe where prev call result is passed as an argument to next call in pipe
  - ideally when describing next function we should be able define the argument to which the prev result is passed, and define other args

- big_float, big_int and big_rational types

- enumerate() → array[(index, value)] (or dict-like pairs)
- builtin `enumerate()` → array of `(index, value)`.
 
- zip(other) → array[array] of len 2; unzip ???
- builtin `zip(other)` / `unzip()`.

- builtin `window(n, step=1)` → sliding-window array of arrays.
- window(n, step=1) → array[array]

- member functions for `int`/`float`/`decimal`, the remaining half: `pow()` everywhere, `sqrt()` on
  `int`/`decimal`-completeness review, rounding on `float` — `abs`/`sign`/`is_zero`/`is_nan`/`is_inf` landed
  with the member-surface redesign; the `math` module's positive shape is the same deferred task.

- sequence additions still unbuilt (the rest landed with the member-surface redesign): `window(n, step)`,
  `enumerate()`, `sort_by(fn)`, `intersperse(x)`, `cycle(n)`, `take(n)`/`drop(n)`, `pop`/`pop_first` (the
  data-returning positional removals — the vocabulary is fixed: verb first, position as a suffix), `shuffle()`.
  `enumerate().dict()` is also the principled respelling of the old index-keyed array→dict decomposition.

- `pad_center` — reserved name if a centring pad ever lands (it sorts with `pad_start`/`pad_end`).

- arbitrary-radix integer formatting (base 32/36 etc.) — genuinely lost with `text.format_int(i, base)`; the
  format verbs cover bases 2/8/10/16 only. If it returns, the natural home is a format-spec tail or an
  `int` member, not a module function.

- member functions for `bytes`: `hex()`, `base64()`.

- `.or(fallback)` member (identity on a present value, the fallback on `undefined`) and/or a STRICT
  coalescing operator (`??`, or an `||` variant that tests only for absence, not falsiness). Both liked,
  neither required today: `undefined` carries every conversion member with a mandatory default
  (`d[?"missing"].int(0)` → `0`), which is the typed terminal for a soft read or a propagated chain, and
  `get(k, default)` covers a read with a fallback. `.or()` would add the untyped terminal; the operator half belongs
  to the operator layer if taken.

- `parse_array` — parse text as an array LITERAL (`"[1,2]".parse_array()` -> `[1,2]`). Deliberately deferred:
  useful but not critical. The plain conversions are construction (`"ab".array()` yields the symbols, `"123".int()`
  the number), so a literal parse would be the language's one `parse_`-prefixed member — and **the grammar is the
  decision**: Kavun literal syntax vs JSON (and which reading `{a: 1}` gets). `json.decode` covers the structured
  reading today.

- member functions for `string`/`runes`: `quote()`/`unquote()` — string escaping/unescaping. `text.quote`/
  `text.unquote` (Go's `strconv.Quote`/`Unquote` verbatim) were deleted with the `text` module rather than moved;
  if this comes back as a member pair, the **escape grammar is the decision** (Go's? Kavun's own literal syntax?
  JSON's?) — `json.encode` and `format()` cover most display/interop uses today.
  
- member functions for `time`: `is_leap_year()`, `is_weekend()`, `is_weekday()`, `is_holiday(calendar)`.
  
- member functions for `rune`: methods mirroring Go's `unicode` package.
- rune - implement methods from <https://pkg.go.dev/unicode>

- new type `Set` type with set operations (union/intersect/diff/membership). (Note: `dict.set(k, v)` was
  separately declined partly to keep this name free.)

- `dict.set(k, v)` — a single-entry non-mutating add member, declined "for now" during the redesign. The two
  recorded costs that would justify reopening: an immutable dict has no one-entry add without building a map,
  and the non-mutating spelling today is `d.merge(dict([[k, v]]))`.

- `split` with an n-way limit (`n > 2`) — the `limit` argument was removed (a trailing scalar collides with
  variadic separators); `partition` covers the split-once use; an n-way form would need its own name and shape.

- `fin` day-count conventions outside the named set: `ACTFixed(n)` (a custom year length), a host-layered name table
  (fin128 `NameTable`), and a script-defined convention (a custom `YearFractioner`, which would need the root
  callback's purity contract). Only `xnpv`, `xirr` and `dated_rates.accrue[_parts]` need them — every function taking
  a fraction already accepts a stated `fin.year_fraction(n, d)`. Adding any of them is non-breaking.

- Time zone source for embedders: `Script.SetTimeZoneSource(func(name) (*time.Location, error))` (or zoneinfo.zip
  bytes through `time.LoadLocationFromTZData`), so a host can pin tzdata per script/run for exact replay of
  stored results. Today `ZONEINFO` pins it process-wide (docs/embedding.md § Time zone data).

- No-allocation `time` layout (unix ns in `Data`, a shared `*time.Location` in `Ptr`): it would end the per-value
  allocation, but its range is 1678–2262, so the year-9999 / year-0001 sentinels common in C#/SQL Server data would
  raise. Only worth it with a measured need and an answer for the sentinels.

- Week-based directives in time/date parse layouts (`%G %V %u %w %C`): refused on input today; add when asked.

- `dict`/`record` submap readings — `d.contains(sub)` / `d.remove(sub)` / subset-superset predicates
  (`is_subset_of`) currently raise as deferred; one design pass should decide them together.

- Builtin `regex` type (replacing the module-owned `re.pattern`): a literal form, a static pool slot (stored as
  its source, compiled again on decode), so a literal pattern is compiled once per program load like any other
  constant. Today `re.pattern("literal")` cannot fold (the optimizer turns only scalars back into literals, and
  the pool has no kind for it), so a pattern built inside a loop is compiled again on every pass and scripts
  hoist it by hand.

- `??` nullish-coalescing operator — `x ?? default`, substitutes only when `x` is `undefined` (unlike a
      truthy-based fallback, which would wrongly override an explicit `0`/`""`/`false`). New; no existing
      operator covers this today.

- `?op` — a soft-operator family. `?` reads as "absent is acceptable": a soft read slot (`x[?k]`, `x.?name`,
      `a, ?b := v`) and the conditional assignment `x ?= y`. Idea: other operators could take the prefix too.
      Needs one reading that holds for all of them before any is added — e.g. what `a ?+ b` would mean, given
      that plain operators already propagate `undefined` (`undefined + 1` is `undefined`).

- More `?` slots, same reading ("absent is acceptable here"): an optional parameter `func(a, ?b)`, an optional
      field in a match pattern (`[a, ?b]`), `?int` in a type hint. Keep the prefix `?` free for them.

- go style switch with multi-value cases, default, etc
- Pattern-matching `switch`/`match` with destructuring — extends the `TODO.md` "go style switch with
      multi-value cases, default" item to also match on shape: `[a, b]` vs `[a, ...rest]`, or a record by
      field presence. Builds directly on the destructuring-assignment syntax that already exists.

- Left out of the key-list forms on purpose, each needing its own design: a keyed right-hand side for the
  multi-write (`d["a", "b"] = other` copying by name, where `v` is unpacked by position today and a keyed value
  raises); the conditional multi-write `x[i, j] ?= v` (which parts it writes when some are present); a slice as an
  item of a key list (`a[0, 2:4]` — written `a[0, 2..4]` today).

- **Grapheme clusters** — `len()`/indexing/slicing are code-point based, which is the right default but not
  what a user sees: a flag emoji is two symbols, a combining sequence several. Now that undecodable octets
  have a representation (the U+DC80–U+DCFF escapes), the remaining "what is one character" gap is grapheme
  segmentation. Would need UAX #29 data; decide whether it is a member family (`graphemes()`, `grapheme_len()`)
  or a separate view type before taking on the table size.

- **Elementwise operators `.+` `.-` `.*` `./`** — the dotted family, applying the operation to each element
  rather than to the sequence as a whole: `[1,2,3] .+ 1` → `[2,3,4]`, `[1,2] .* [10,20]` → `[10,40]`,
  `[1,2,3] ./ 2` → the element-wise quotient. What is already DECIDED and constrains this design: the PLAIN
  operators on a sequence are sequence operations and stay that way — `+` is append/concat, `-` is remove,
  `*` is repeat (`[1,2] * 3` → `[1,2,1,2,1,2]`) — so element-wise arithmetic must never be spelled with a
  bare operator, on `array` or on any future typed vector. That is what makes `ints`/`floats` tractable: an
  `ints` will concatenate under `+` and repeat under `*` exactly like an `array`, and scale under `.*`.
  Open: the operand shapes (scalar broadcast vs equal-length pairwise vs length mismatch — raise, surely),
  whether a mixed-type pair is allowed, precedence relative to the plain forms, whether `dict` participates,
  and the reduction spellings (`/+`, `/-`, … below) that share the same design.
- vector types: bytes, ints, floats
- typed vectors, J core operators
- vector/array operations like /+, /-, /\*, etc - elementwise operations for vectors
- Typed/vector arrays (`ints`, `floats`, `bytes` vectors) as the storage backing for elementwise ops.
      Design note carried over from the R comparison: if these land, elementwise/map
      operations on a typed vector should raise on a type mismatch rather than silently downgrade to a
      heterogeneous `array` — R's `sapply` vs `purrr::map_dbl` is the cautionary example either way.
      Cross-reference: the type/operator sub-system review near the top of this file should be designed with
      these elementwise/broadcast semantics in mind (or done first) — an order-independent numeric rule is what
      makes broadcasting tractable, per that entry's own reasoning.

- Generator/`yield` sugar over the iterator protocol — a user-defined function that `yield`s values,
      desugaring to the existing iterator interface. New, but low-risk: `docs/purity.md` already carves out
      "localized state" as a purity exception for iterators, so this doesn't introduce a new impurity category.

- Function introspection: `arity()`, `is_variadic()`, `name()`, `is_pure()` (the last with a real feasibility
  question: can proven-purity be exposed soundly at runtime?). Recorded cost that raises this item's priority:
  the redesign removed today's only way to read arity — `type_name(f)` answers plain `"function"` and the
  `<compiled-function:f/2>` detail form moved to `format()` — so arity is currently reachable only by parsing a
  render string. Tolerable because callback-taking members dispatch on callback arity themselves, but real.

- Builtin memoization for pure functions. Already in `TODO.md` — pairs naturally with the purity contract
      (only safe to auto-memoize a function the optimizer already knows is pure).

- Lightweight table/dataframe type with basic joins (including as-of join for time-series).
  inspired by kdb+'s columnar tables and R's dplyr, and a real workload shape for the finance use case
  ("match trade to most recent quote"). Needs its own design pass (storage model, join semantics, interaction with
  existing `record`/`dict`) before scoping

- Allow the host to inject a deterministic clock for `clock.now()` (now the only non-injectable world read — the
      `clock` module's `now`/`since`/`until`) during replay/testing, so a script that
      reads wall-clock time can still be re-run byte-for-byte identically in an audit/test context. New.

- New stdlib modules — recommendations, none decided; each gets its own design row under the module-map rules
  (short well-known name, pure or world-access never both, no function duplicating a type member, module-owned
  types carry the module prefix, no `<type>s` names) when it is actually wanted:
  - `csv` (pure): parse/format rows; Go `encoding/csv` is enough, no dependency.
  - `url` (pure): parse, escape/unescape, query encode/decode; Go `net/url`. Likely owns a `url.url` type.
  - `hash` (pure): sha256/sha512/hmac/crc32 over `bytes`; no MD5/SHA-1 ever. The first module whose point is a
    security guarantee — review which algorithms are exposed before shipping.
  - `http` / `log`: world-access and host-shaped (an embedder usually wants to supply the client/logger), so more
    likely host-registered modules than builtin ones; defer until an embedder asks.

- User/file-module import-result caching: today every `import(...)` call site independently re-executes the
  module's own init code — no result is cached or shared, so two `import("mod")` calls anywhere in a script get
  two independent values, never the same one. Adding caching (so repeated imports of the same module share one
  result) is real, unbuilt functionality — safe to build now specifically because `export`'s codegen already
  does a deep, in-place immutability flip (not just a shallow one) before an export is ever handed back, so a
  cached, shared result can't let one importer's mutation attempt corrupt another's view of "their own" module.
  Builtin (stdlib) modules already work this way (one process-wide shared `Value` per module); this would extend
  the same sharing model to user-authored modules.

- Record's member-call/selector-access dispatch consistency: `record_val.foo` (no call, selector access) and
  `record_val.foo(...)` (call) both currently resolve `foo` by looking it up as a record key, but through two
  separate mechanisms (the `Access` hook for the no-call form, `MethodCall`'s field-lookup-and-invoke for the
  call form) that were never explicitly checked against each other for consistency. Worth a dedicated look at
  whether these two paths agree in every case (e.g. missing key, non-callable stored value, `Access` vs.
  `MethodCall` error wording) or whether they've quietly diverged.

- ensure we write some new value to stack each time we increment it

- validate changes to stack pointer when we got error in vm (sp must always be updated same as in success case)

- now primitives are easy to distinguish, so we can have fast path in equal for instance (no call to hook, just compare data)

- type as data + extension methods:
  - array.foo => call array static method
  - array.sum = foo => override array type method (globally)
  - array.myfoo = foo => extend array type with new method (globally)

- add to desc "written in pre Go, no CGo"

- compiler - find a way to analyze expressions and generate a code which does not require new variables on each binary op and can reuse existing.
  - we may need to change interface of hooks so instead of returning value thay will have a receiver as argument, so compiler can decide if new var is needed

- builtins are stored as a map, but max num of builtin functions is 256, so we can use array!
- check if vm limits are enforced (globals, etc)
- knowing vm limits (max nums / sizes), what can be optimized? (i.e. we could potentially use some preallocs, etc)?
- inspect all panics - return errors
- can we de-dupe constants in same time we emit them?

- add Hash function for Value (and all types). For ptr based values hash can be cached in .Data, use it in comparison

- refactor member functions - in many cases we can have generic implementation used from concrete types

- make sure you cannot crash VM from script: limit num of allocs, total size of containers and mem used, catch panics
- for arrays, bytes, runes, strings - store data=leng and ptr=underlying data (&[0] / StringData, etc) to avoid allocation of header struct
- use store underlying array/dict pinter in Value.Ptr instead of using wrapper struct
- try use unsafe.StringData / unsafe.String to store and rebuild strings?
- do atomic load check for "abort" flag every X cycles, not every cycle
- for int/float/string/etc args, fast path for specific types, only then call .AsX()
- string - make it unicode indexed (slice, index and member function work with unicode by iterating! - note on performance in docs)
- runes.trim - custom implementation that uses runes slice from allocator

- migrate to crypto/rand — note: this solves unpredictability (e.g. token generation), the *opposite* of what
      a reproducible finance/decisioning script usually wants (a fixed seed, `rand.generator(seed)`) — two
      different needs, served by two different APIs.
- optimization for "modify and assign" pattern (reuse variable, pass argument to inform type logic)
- array.sort(lambda(a, b) => bool)
- Arrays: `sort_by`
- generic range (just like int range but use Value for start/stop/step) - to be used for time, float, etc ranges as well
- in VM slice logic, use fast path for Int
- type() member function for all types, returning type name as string

- array.intersperse(x)
- array.cycle(n)
- array.take(n)`/`drop(n)

- implement hashing for each data type, optimize "dedupe / unique / equal" using hash
- compile time tail call optimization - runtime vm should not be smart, just a stupid loop over switch cases, all decisions should be made at compile time

- coalesce(...) return first non-null arg

- **Type families as declared descriptor contracts** — not designed, not started. Code asks "is this value in
  family X" in many places and answers each time with a hand-written type switch (13 counted on 2026-10-10:
  `case value.String, value.Runes, value.Bytes`, `value.Int, value.Float, value.Decimal`, …, plus
  `textOperandString`/`textOperandOctets` in `core/tools.go`), so the checks drift apart and an embedder type
  can never join one. Example: the format spec (the `format` member, the `format()` spec reference) is text —
  `string`, `runes` or `bytes` — and that rule is spelled out in place at each call site today. Idea: a family is
  declared on `ValueTypeDescr` and the checks ask the descriptor. Candidate families: text (string, runes,
  bytes), numeric (int, float, decimal), ordinal (byte, rune), temporal (time, date), sequence (array, string,
  runes, bytes, range), map (dict), callable (the three function types). The catch: membership alone is not
  enough, because every check is followed by reading the value in a concrete-type switch — an embedder type
  that declared itself "text" would pass the check and fall into the default arm. So each family is a contract:
  the hooks it guarantees answer correctly (text → lossless content as string/octets; numeric → `AsInt`/
  `AsDecimal` with defined exactness; …). The same gap explains why `AsString` was unfit as a spec check: it
  conflates "is text" with "renders as text". Open: bitset on the descriptor vs registry, the per-family
  contract, whether embedders may define new families or only join builtin ones, script visibility.

## Optimizations

- **Where a callback's cost goes.** A callback member's per-element cost is the host re-entry (≈ 35 ns, which
  `BenchmarkReentry` measures) plus the callback's body (≈ 3.4 ns per instruction) — `BenchmarkCallback` measures
  both, in `benchmarks/dispatch_benchmark_test.go`; a member is now on par with the hand-written `for` loop. The
  re-entry's trampoline frame was removed experimentally on 2026-10-13 (a host-entered flag on the callee frame,
  a prepare-once handle on `core.VM`): it saved nothing measurable (34.0 → 35.1 ns), and the boxed handle cost one
  allocation per member call, so it was reverted. Do not redo it without a different idea for the Go-side call
  shape. (If it is redone: a recovery that pops a host-entered frame must end the nested run, but a recovery in
  `Run`'s own frames must not — keying the exit on the frame count gets this wrong.) What remains is the body —
  the instruction-level items below.

- **`string.map` allocates per symbol.** `s.map(c => c)` over 8 symbols makes 12 allocations, nearly all its own
  text handling (decoding the receiver, building each result), not the callbacks — measured by
  `BenchmarkCallback/str_map8`. Reading the text in place, as the search members do, and building the result
  with one builder would remove most of them.

- `string`'s `any`/`all` could walk the symbols with `text.TextFirst`, and `keep`/`remove` build with a
  `strings.Builder`, instead of decoding the receiver to `[]rune` per call — the way the structural and search
  members already read the text in place (2026-10). Deferred when those went in; the differential test in
  `core/string_test.go` (`TestStringMembersAgreeWithRunes`) is the harness to extend.

- `copy()`'s deep-clone traversal could short-circuit at an already-immutable subtree — an immutable `Value` can
  never be mutated through any live alias, so cloning it during a deep `copy()`/`freeze()` is wasted work; the
  traversal could return the immutable node as-is (sharing it) instead of recursively cloning underneath it.
  Low-risk, purely an implementation detail — doesn't change `copy()`'s observable behavior (an immutable node
  still can't be mutated either way, cloned or shared), just avoids the allocation.

- PushFloat - use when float in script can be encoded as float32 exactly

- PushShortString / PushShortRunes / PushShortBytes. Any string literal of length ≤ 7 bytes (ASCII identifiers like "id", "name", "ok", "err", single-char separators, empty string) fits entirely in the operand. Store len in Op1 (values 0..7), 7 bytes in Op2+Op3. VM materialises a Value around an inline byte array — needs a small pool or per-frame scratch, or you accept one allocation but skip static-table indexing + the NewStaticStringValue pointer chase.

- PushEmpty* family - PushEmptyString, PushEmptyBytes, PushEmptyRunes, PushEmptyArray, PushEmptyRecord, PushEmptyDict — one-instruction, no static, no allocation if you keep singleton empty-immutable values around. MakeArray 0 / MakeRecord 0 are common in generated init code.

- AccessSelectorConst - cases like "x.name", "x.id", etc - only one selector used, it is a static string, so we can encode selector id as operand! Similar for StoreIndexedLocal/Free/Global

- AccessIndexConst - cases like "x[0]", "x[1]", etc - only one index used, it is a static int which fits in operand!  Similar for StoreIndexed*

- Separate instruction to load local/free/global without de-referencing ValuePtr - compiler should know that variable was never captured by closure, so no need to check and dereference ValuePtr - use separate instruction for this case. Same for Store.

- LoadLocalReturn - combine LoadLocal + Return into one instruction (very frequent pattern)

- AbortCheckJump — every for/for-in compiles as ... ABORT_CHECK; JUMP preCond. Merge them: Op3 = target IP, and the abort check is done inline. Removes one dispatch per loop iteration.

- JumpBack — a dedicated “loop back-edge” op that both jumps and polls abort. Frees the compiler from needing a separate AbortCheck.

- LoadLocalJumpFalsy — the AST-level if x { ... } and for x < n { ... } shapes end up as LOAD_LOCAL x; JUMP_FALSY end. Fuse: Op2 = local idx (as byte width is enough for most), Op3 = target IP. One instruction, no stack round-trip.

- IntBinaryOpJumpFalsy (or IntCmpJump) — the loop condition pattern. for i < n becomes LOAD_LOCAL i; LOAD_LOCAL n; BINARY_OP Less; JUMP_FALSY end. A fused INT_LT_LOCAL_LOCAL_JUMP_FALSY (Op1 = op token, Op2 = local1, Op3 = target IP; second local packed into unused bits) reduces the hottest four instructions of every counting loop into ONE.

- IterNextJumpFalsy — every for-in is LOAD_LOCAL :it; ITER_NEXT; JUMP_FALSY end. Fold to a single ITER_NEXT_JUMP_FALSY: Op2 = local idx of iterator, Op3 = target IP. Halves the per-iteration dispatch cost of every for-in.

- IncrementLocal / DecrementLocal — i++, i--, i += 1. Encode Op2 = local idx, Op3 = signed 32-bit delta. Skips two loads, a binop, and a store.

- IncrementLocalJumpFalsy
 
- DefineLocalPushInt / DefineLocalPushConst — very common in loop init (for i := 0).

- LoadLocalCallMethod / LoadStaticStringCallMethod — chain of method calls. x.method(...) starts with LOAD_LOCAL x; CALL_METHOD "m", nargs. Fuse the local-load.

- LoadLocalPtrCallFunction for closure calls where the callee is a captured free variable.

- LoadBuiltinFunctionCallFunction — for direct builtin calls like len(x), append(a, b). Combined dispatch: fetch the builtin ID from Op3, arg count from Op2, do the call in one step. Skips the type-check branch in CallFunction entirely (we know it’s builtin at compile time).

- LoadStaticCompiledFunctionCallFunction — direct top-level function call. Even bigger win: skip the callable-type dispatch and the switch val.Type, jump straight into the CompiledFunction call path.

- LoadLocalReturn — return x. Extremely common. Combined instruction dodges the extra LoadLocal and any ValuePtr dereference bookkeeping.

- PushIntReturn / PushBoolReturn / PushUndefinedReturn — small constants as return values.

- ReturnConst<T> — even better, return true, return false, return 0, return nil become one instruction.

- Iterator hot-loop mega-op
    - The full for-in prelude looks like: LOAD_LOCAL :it; ITER_NEXT; JUMP_FALSY end; LOAD_LOCAL :it; ITER_VALUE; DEFINE_LOCAL v; ...body. You could introduce a ITER_STEP super-op:
    - Op1 = which parts to extract (key|value|both)
    - Op2 = iterator local index
    - Op3 = target IP (jump on exhausted)
    - Body starts with the key/value already on the stack (or already stored into predefined local slots via extra bits).
    - That fuses five instructions of every for-in iteration into one.

- LoadLocalFormatStaticSpec: f-string emission sequence is typically LOAD_LOCAL x; LOAD_STATIC_FORMAT_SPEC i; FORMAT_STATIC_SPEC. Fuse to LoadLocalFormatStaticSpec: Op2 = local idx, Op3 = spec idx.

- PlusInt, MinusInt for int32
- Load[Static/Local/Global/etc]BinaryOpInt for int16
- Load[]IncStore, and Load[]DecStore

- static analyzer:
  - check all opcodes are valid
  - check all jumps are valid (address is within bytecode)
- No need to check if opcode is valid in VM - it is already checked by static analyzer
- Use unsafe for vm.ip so no bounds check on each opcode fetch

- composite opcodes - some common structures/patterns (loops, calls, assign-inc, etc) are implemented as multiple opcodes - we can implement them as single opcode

- add "reuse" flag to hooks which return value

- hooks which return value - accept flag indication that current value can be reused (so we can avoid some allocation) - in future compiler can detect when it can use this!

- `x = x.method(...)` → `x.method_in_place(...)`/`method_view(...)` rewrite (the reuse-flag idea above, applied
  to every safe-default/`_in_place`/`_view` twin pair — `append`/`append_in_place`, `remove`/`remove_in_place`,
  `splice`/`splice_in_place`, `slice`/`slice_view`, `chunk`/`chunk_view`, and the rest of the derived twin
  set). The rewrite is sound by construction now that every twin returns the receiver. Not just a nice-to-have: without it,
  the single most common loop idiom for building up a container —
  ```
  x := []
  for item in source {
      x = x.append(item)
  }
  ```
  pays a full copy every iteration under the new safe-by-default semantics, even though in this exact shape `x`
  never has any other live alias between iterations — nothing could observe the difference if the compiler used
  `append_in_place` instead. That's an O(n²) loop where the old always-shared model was O(n), so this matters for
  reaching performance parity with reference-style languages (Python/JS/Ruby), not just other copying designs.
  Only sound at a call site where the compiler can prove `x`'s body has no other live alias at that point (no
  other variable bound to it, no closure capture, never passed to a function that might retain it or returned) —
  Kavun's ambient container-sharing model (every value shares its body on assignment/argument-passing by design)
  means this is a real risk even without any `ref()`-like construct: `y := x; x = x.delete("k")` must never
  affect `y`, but a naive in-place rewrite would silently mutate `y`'s shared body too. Must be a **best-effort,
  soundness-gated** pass, scoped like the existing `O0`-`O3` optimizer levels (more passes/deeper analysis
  catches more cases, never a completeness claim) — never at the cost of `docs/purity.md`'s "never change
  observable behavior" bar; Kavun's VM is a single-tier bytecode interpreter with no guard/deopt fallback the way
  a JIT would have, so an unsound rewrite has no runtime safety net if the proof turns out wrong. Needs actual
  escape/uniqueness analysis, not just AST pattern-matching on the `x = x.foo(...)` shape — meaningfully beyond
  what `compiler/optimizer.go`'s current O0-O3 passes do (constant folding, copy/constant propagation, DCE; no
  alias tracking yet). Candidate approaches to pick from when this is designed: a purely static, conservative
  scope check (the rewrite only fires when, since `x`'s last rebind in the same scope, no other name was
  assigned from `x`, `x` wasn't passed as a call argument or returned, and `x` wasn't captured by a closure —
  declines instantly otherwise, no interprocedural analysis attempted); a Swift-style *runtime* uniqueness check
  (`isKnownUniquelyReferenced`-equivalent) immediately ahead of the mutating call, falling back to a copy only
  when it fails — catches more cases than the static approach but needs a uniqueness signal on `Ptr`-backed
  values that doesn't exist today; or a Clojure-style explicit `transient`/`persistent!`-shaped scoping construct
  (arguably already *is* what the `_in_place`/`_view` twins themselves are, which argues for scoping this to
  "recognize and rewrite the single-local-loop idiom specifically" rather than solving aliasing in general).

- use pool for low level slices (bytes, runes, arrays)

## Other

- find a way to reuse value envelopes: receiver ptr instead of return value, mark as tmp, on assign copy if tmp, etc - primary usecase = loops
- how to use string value or envelope ptr in map keys, so we can use them when iterating over keys (instead of creating new strings)
- builtin cron support (expressions, next event, etc)
- shell we rename fmt to io ?
- input functions - console input, key, etc
  - `io.read_line([default])` and `io.read([n])` exist (2026-10-12; `n` counts symbols). Also open: `io.read_bytes(n)`
    → `bytes` for binary input. Still open: `io.read_key()` — one key press
    without Enter needs raw terminal mode (`golang.org/x/term`, a new dependency, plus restoring the mode on every
    exit path) and a key-name table for non-printing keys (arrows, F-keys, Esc sequences); it must read through
    `VM.Stdin()` like the rest, so it cannot assume the reader is a terminal.
- use caches for runtime parsing, etc (use cache package with controlled cache size)

- optional static types - does not allow reassign to other types, fail function calls, etc

- builtin logging

!!! check vm.go, "case opcode.CallFunction" and "case opcode.CallMethod"
it looks like we first put spread args to the stack (and can overflow) but then
immediately reshape it to collapse the tail args into variadic (a single array arg).
It should be possible to avoid temp copying to stack !

- Performance optimizations enabled by precise MaxStack
- Now that each `CompiledFunction` knows its exact peak operand-stack height, several optimizations become possible:
1. **Per-frame stack allocation** — currently the VM has one giant shared `stack []Value`. With MaxStack known per function, each frame could carry its own slice (or use a bump allocator), improving cache locality and enabling parallel call stacks for goroutine-style features.
2. **Tighter default stack size** — the default `stackSize` heuristic could shrink for small scripts. Programs that statically never recurse can use exactly `sum(MaxStack)` for the call chain.
3. **Drop residual safety branches** — any leftover defensive stack checks in hot paths (e.g., the OpCall guard itself can become a debug-only assert in release builds, since the compiler proves the invariant).
4. **Smarter inlining** — small callees whose MaxStack + caller's current height fits without growth become candidates for bytecode-level inlining (no new frame, no OpCall overhead).
5. **Disassembler/profiler surface** — expose MaxStack and NumLocals in disassembly so users can spot deep-evaluation hotspots.
6. **Stack pre-touching / zeroing only the needed range** — `Reset()` and frame entry only need to clear `NumLocals+MaxStack` slots, not the whole stack.
7. **Specialized tiny-frame VMs** — for leaf functions with MaxStack ≤ a small N (say 4), a register-style fast dispatch could be generated.

---

- type can register member functions as map instead of a generic call hook, so compiler can route to specific impl instead of runtime switch by method name!

- **One declaration per arity form for natives (codegen)** — an internal improvement, not a language feature;
  noted 2026-11-26 (was potential problem 12). A member, builtin or module function with several forms
  (`range` `() | (x) | (start, stop[, step])`, `fin.tiered_charges` 0/1/3, `date`, `time`, `format`,
  `splice`, `irr`, … — 22 declarations, 16 names today) is one body that switches on `len(args)`; the dispatcher
  checks only the floor, so the upper bound and the gaps are refused by the body's own `ErrArgCount`, and a
  forgotten one is caught by `TestMemberArity`, not by construction. Direction: each form gets its own Go
  function with its own `//kavun:` directive (same name); `kavun-gen` gathers the directives of one name,
  assembles the single `Signature` (the union of the forms — its template, render, `CallbackForm` and
  `TestMemberArity` unchanged) and emits one wrapper per name, `switch len(args)` over the form bodies, registered
  as the entry's `Func`. Every accepted count then has its implementation and every refused one none, by
  construction. Notes:
  - generated switch, not a central count-indexed dispatcher: `Method`/`BuiltinFunction`, the VM fast tracks,
    the slot tables and bytecode stay as they are — no `coreVersion` bump;
  - the generator refuses forms of one name that disagree on slot, purity, kind or owner, and forms whose counts
    overlap (`(a[, b])` beside `(a, b)`);
  - one directive per FORM, not per count: `(start, stop[, step])` stays one body covering 2 and 3, called only
    with those;
  - docs need a merge rule: which form carries the page summary (e.g. the lowest-count one), and whether each
    form renders its own sub-block on the reference page;
  - afterwards a body's `ErrArgCount` remains only for a variadic rest's bound or gap;
  - the forms are already readable: `signature.Parse(template).Readings` (package `signature`, public) gives each
    reading's parameter names and their optional depth, so the generator can check a form's directive against the
    union, and the reference already carries the readings per entry.
  Pairs with multi-arity script functions (next entry): same model, separate task.

- **Multi-arity script functions** — a language feature; noted 2026-11-26 (the script half of former potential
  problem 12). One script function with several bodies, one per count form, the call routed by its argument
  count (Clojure `defn` arities, Racket `case-lambda`), so a script gets what the natives get from the codegen
  entry above: no count switch in a body, a gap refused by construction. To design: syntax; the callback form of
  a multi-arity callable (`core.CallbackForm` assumes one arity + a variadic flag); the bytecode layout (several
  bodies per `CompiledFunction` — a frozen-table change, `coreVersion` bump); the render of a non-contiguous count
  set (`/N`, `/N+` today); bound members and `ArgCountError` naming the forms. Do it as a pair with the codegen
  entry, as a separate task. A form's readings are `signature.Reading` values (parameter names, optional depth),
  the same model the natives' templates parse into.

- **Formalize the result-type language** — not designed, not started; noted 2026-11-28 (callable-descriptor
  design). The declared native results (the `-> T` of a `//kavun:` directive) already form an informal type
  language: a type name (`int`, `string`), a module type (`fin.year_fraction`), `value`, `undefined`, `[T]`, the
  union `A | B`, the named positions `[a, b]`. Formalize it once — grammar, parser, the meaning of each form —
  together with optional type hints for script parameters and results, then fill `FuncInfo.Result` (`""` =
  unknown, every callable today) for natives and scripts alike. Notes: the hints are documentation and tooling
  data first (render, reference, a future LSP); whether a hint is ever checked at run time is a separate ruling;
  a script function's `Result` travels in the bytecode descriptor, which already has the slot.
