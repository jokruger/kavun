# TODO list for Kavun - these are just notes, not necessarily a roadmap or priority list

Each entry is one idea: **ID** · title — what it is. Just enough to recognise the idea; every one gets its own
design session before it is built. Sections and entries run roughly from most to least important, related
ideas side by side. IDs are permanent: a new idea takes the next free number wherever it is placed, a removed
one is never reused. Markers: **DECIDED** / **RULED** = a ruling already made (do not reopen casually),
*(agent)* = from the 2026-12-03 LLM / AI-agent author probes, *(derived)* = proposed while reorganising,
not yet reviewed.

Next free ID: **T250**

## 1. Diagnostics and hints

A model (or a newcomer) does not know Kavun; what counts is how fast a wrong attempt is corrected.

- **T007** · Multi-error reporting — every command reports the first error (the parser's first, else the
  compiler's: exact, Python's behaviour); an LSP wants the compiler to go on after an error. Needs error recovery in
  parser and compiler; `kavun.Diagnose` and `Script.Check` already answer a slice of `diag.Diagnostic`.
- **T239** · The example runner's layout messages carry advice — `reference/examples`' problems for a misplaced
  check comment, an empty check, unbalanced brackets (`kavun test`'s `invalid_check`) say what to do inside the
  message; split the advice into a hint (P-22: the message says what happened, the hint what to do).
- **T008** · Arrow body starting with a record literal *(agent)* — `() => {a: 1} == …` is a parse error today;
  decide the reading or give it a clear message.
- **T173** · Name-table rows from embedders — the foreign-name tables (`internal/hint`: `Members`, `Names`,
  `Words`) are Kavun's own; an embedder cannot add rows for its types and modules. Design a registration (rows
  checked against the embedder's registries the way the stale-row test checks Kavun's) and how its advice is tested.
- **T175** · The compound-assignment hint names one starting value — a miss on the read of a compound target
  (`d["k"] += 1`, `r.b *= 2`) always advises `?= 0` (`set a starting value first: d["k"] ?= 0`), whatever
  the operator; `*=` wants another start. The read flag carries no operator.
- **T176** · A variable named like a word of another language — `val := 1; val 2` gets the parse hint of the word
  `val` (`write x := …`), though the mistake is elsewhere: a known limit of table C's position heuristic.
- **T177** · Did-you-mean residuals — answers that are close in spelling but not what was meant: `(1).times(3)` →
  `did you mean time?`, `[1].invert()` → `insert`, `"abc".contains_any("a")` → `contains_only`. Look again when the
  roster grows; a table row (or a rule that withholds the match) may be the fix.
- **T178** · Field names for literal-shaped records — a record's field names are never suggested (a record can come
  from decoded data, whose field names are data), so `r.nmae` on `{name: 1}` gets only the `r.?nmae` advice. A way
  to tell a record built from a literal in the script from one built from data would bring did-you-mean back for the
  former.
- **T215** · A variable hiding a builtin enum — `rounding := 5` then `x.round(2, rounding.up)` raises
  `invalid_selector: type int has no property "up"` with no hint; a variable, parameter or binding named like a
  builtin enum (`rounding`, a host's) hides its forms in its scope by design. A hint naming the hidden enum (rename
  the variable) would turn a puzzling miss into a fix.
- **T194** · A declaration word from another language — `let x = 1` (also `const`, `val`, `local`, `my`) reads as a
  declaration of the unknown type `let` (compile error "unknown type 'let'", table C's `write x := …`). The writer
  most likely meant to declare a variable: give the hint `write any x = 1` (or `x := 1`) written from the source.

## 2. Loud mistakes: language rulings to design

Places where a mistaken script silently lands in another valid reading instead of raising.

- **T012** · The `_by` family beyond `array` *(agent)* — `sort_by`, `rsort_by`, `sort_with`, `min_by`, `max_by`,
  `unique_by`, `dedup_by`, `group_by`, `count_by` exist on `array` only. Open: their text (string / runes /
  bytes), range and dict twins, and what each would answer there.
- **T014** · Survey of the commonly cited problems of Python, JS, Lua, … — make sure Kavun does not have each,
  or has a stated design for it.
- **T180** · A two-argument function as an element callback reads `(index, element)` silently — `xs.map(f)` with
  `f(a, b)` calls `f(index, element)`, so a function meant for two values gets the position as its first one and
  answers something plausible (JavaScript's `[3, 1].map(Math.min)` → `[NaN, NaN]` is the classic case). Decide
  whether the pair alone may choose that reading, or whether it needs a spelling of its own.
- **T184** · A `byte` next to a `rune` has two readings — `'a' - byte(1)` answers `96` (the byte read as text,
  the code-point distance), while `'a' + byte(1)` raises (`rune + rune`); read as an offset, as an int is
  (`'a' + 1` → `'b'`), both would answer a rune. A byte has both links (one to int, one to text), so `rune ± byte`
  can be read either way. Decide which reading it takes, or refuse both and name the conversion.

## 3. Tooling and authoring loop

- **T213** · Reference pages for source modules — a builtin module has its page from its `//kavun:` directives; a
  source module's exports (names, kinds, declared types, function headers, enums, aliases) are known at compile
  time but documented nowhere. Render a page from the module's source (doc comments on exported declarations), for
  `kavun doc`, the LSP and an embedder's own library docs, so builtin and source modules read alike.
- **T214** · Derived module purity shown by tooling — a source module reaches the world exactly when it imports a
  world module, directly or through another source module (P-35); the grant enforces it, but nothing shows it.
  The reference page (T213), `kavun check` and the LSP should say so with the path: `world (via fs)`,
  `world (via rules/io_helpers → io)`.
- **T196** · NOTE, not a task: a linter warning for a `??` that can never fall back — `!a ?? b`, `(a == b) ?? c`,
  `(a || b) ?? c`: the left side is a bool, never `undefined`. Accepted by the language on purpose (a possible
  logical error, not a technical one: refusing `!a ?? b` would oblige refusing `(a == b) ?? c` too); a warning for
  `kavun check`.
- **T197** · NOTE, not a task: a linter warning for an untyped `?v` in a for-in — `for i, ?v in xs` is accepted
  (the typed form is the untyped one plus a type, and `?` on an untyped name changes nothing), so it is likely a
  typo for `int ?v`; a warning for `kavun check`.
- **T018** · Check warnings for name typos — "assigned but never read", "declared output binding never
  assigned": the typo classes explicit declaration does not catch (`=` on an undeclared name is already a compile
  error).
- **T020** · Compile-time member checks: flow-insensitive local inference — a local is "known type T" iff
  every assignment is a literal or constructor; catches `a := [1,2,3]; a.lenght()`. Module names are already
  checked (every name read through a module is resolved at compile time) and a typed variable's declared type,
  `int n = …`, is known by declaration; build the rest once inside `compiler` as the shared analysis engine for the
  checker, the hints and the LSP. Rule: diagnose only when CERTAIN, never a false positive.
- **T021** · Single-file AI reference (`docs/llms.txt`) *(agent)* — generated from `kavun_reference.json` by the
  docs tool (cannot go stale), plus a "habits from Go / Tengo / Python / JS that are wrong here" section fed by
  the SAME tables the hints use (`internal/hint`: `Members`, `Names`, `Words`) (no `try`, no `x, err :=`, no
  `nil`, no silent zeros, `[default]` member form, …).
  Examples run under the example runner. Wanted now, not after the syntax settles.
- **T022** · MCP server and skill *(agent)* — tools `check`, `run` (pure grant, deadline), `doc`, `search`, their
  errors as `diag.Diagnostic` records (the hint a field of it); the skill is the crib + habits list, generated with
  the docs. **RULED**: own command `cmd/kavun-mcp`, not a
  subcommand. Open: dependencies — standard library only (JSON-RPC 2.0 over stdio, one shared `internal/`
  package with the LSP) vs a nested module with its own `go.mod`.
- **T023** · LSP — `cmd/kavun-lsp` (**RULED**: own command), on the shared analysis engine (T020) and the
  diagnostic record (`diag.Diagnostic`); a diagnostic's hint is the natural quick-fix text.
- **T024** · `kavun fmt` — one canonical layout, not configurable; needs comments kept in the AST and a printer.
- **T025** · `inspect`-pattern example *(agent)* — `docs/examples/`: a host caching a large tool result and
  answering expressions over it, with the one-paragraph crib an agent needs in its prompt.
- **T232** · SARIF output — `--json` writes JSON Lines of `diag.Diagnostic`; a SARIF format for CI code-scanning
  tools would be a separate format with a name of its own, never a change of the record.
- **T233** · `kavun test` beyond check lines — an expected-output file per test (stdout compared with a golden,
  an update flag) and `test_*` functions (each run on its own, reported by name). Today a file is one script whose
  `// =>` / `// Error:` lines and `require` calls are the checks.
- **T234** · `kavun disasm --json` — the listing as data (code units, rows, decoded operands) for tools; the text is
  for reading and may change between releases.
- **T235** · A pager for `kavun doc` — a long page (a type with every member) scrolls past; page it on a terminal
  (`$PAGER`, `less -R`), as `git` and `man` do. Today the output is piped by hand.
- **T240** · The example runner splits statements by bracket depth per line — `reference/examples` counts
  brackets line by line, so a multi-line raw string or block comment holding brackets can be misread as a layout
  problem (unbalanced brackets, a check comment inside a statement). Open: read the statements from the
  scanner's tokens.
- **T242** · `--json` on `kavun build` and `kavun disasm` — both compile source and print a parse or compile error
  as text (`--no-hints`, `--color` as for `run`); a tool driving them gets no diagnostic record. Add `--json` as
  `run` has it (stderr, since build prints the output path and disasm the listing on stdout).
- **T027** · README: say "written in pure Go, no cgo".

## 4. Embedding API

- **T028** · Prepared-query entry point *(agent)* — `Eval` recompiles and reconverts every parameter per call
  and takes one expression. To design: bind data once (frozen) and run many expressions against it; a pooled VM;
  a few statements; the module grant stated, not inherited; a deadline; a result size cap answering
  `truncated`; how errors and hints come back; a compile cache for the rules-engine case.
- **T029** · Lazy host-data binding *(agent)* — only after measuring: a view over `map[string]any` / `[]any`
  converting a child on read (must answer the whole dict / array roster or materialise on touch). Cheaper first
  steps: T028, and decoding cached JSON straight to values with `stdlib/json`'s `Decode`.
- **T030** · Instance model for engine configuration — types, member names, modules, registered enums and the
  host version are process-global `core` state (the signer is not: it is a parameter of `Encode` / `Decode`).
  Parked until a case needs two configurations in one process that a superset plus grants can't serve. First:
  seal the registries after first use (loud late registration). If instances come: embedder range, enums and
  modules only; built-in types stay global; values never cross instances.
- **T208** · Precompiled modules — a module the host supplies already compiled, with no source, bundled into a
  script's bytecode at compile time; to the script it is a module like any other (a namespace, resolved at compile
  time). Needs a MODULE UNIT format: code, its own static pool, its INTERFACE (exports with kind, type, signature,
  enum elements, purity: what the compiler checks importers against without the source), its imports. Fact:
  instructions address the static pool by index and the VM holds one pool (`v.static`, set at `Reset`); source
  modules today compile into the importer's pool. Options: relocate into the importer's pool at compile time (rewrite
  every pool index, merge file sets; no VM change) vs units (each function knows its unit's pool, switched on a
  cross-unit call and return; measure the switch first). Run-time supply is not part of this: T209.
- **T209** · Run-time plugins — code supplied at RUN time by the host (an instance), swappable without recompiling
  the scripts that use it. Not a module: a module is a compile-time namespace, so a plugin needs its own
  representation, probably a new value type. Open: how a script declares what it expects (an interface it compiles
  against, e.g. a typed host binding) and when that is checked (bind / `Run`); the code unit and its static pool
  (T208's units); linking; an interface fingerprint; enum identity across units; the grant (the plugin's imports
  against the host's); trust per unit (`vm.Signer`); host version; the instance (T030). Also open: metadata — a
  keyword or other mechanism that tells a module, a plugin and a main script apart and configures them (today a
  file is a module only by being imported; `export` in a main script has no effect).
- **T211** · Module initialisation once per compiled program, or at compile time — a source module initialises
  once per RUN today (the first import runs its top-level code). Initialisation reads only its own code and its
  imports and has no world effects (P-35), so its count and timing are unobservable: running it once per compiled
  program (shared, frozen, across runs and VMs) or at compile time (its values in the static pool) is permitted by
  the semantics. Open: where the result lives (bytecode, `Compiled`), a failing initialisation at compile time,
  the cost of a large module value in the pool, and a concurrency audit: frozen module values would be read by
  concurrent VMs (`Compiled.Clone` shares the bytecode), so every read path of a frozen value must be free of
  writes (caches, lazily built state). Pairs with T208.
- **T212** · A host replacing a builtin module with a source one — a source module named like a builtin is a
  compile error at its import (ambiguous), never a silent swap either way. If a host ever needs to supply its own
  implementation of a builtin module (a stub, a sandboxed `fs`), that is an explicit host call naming the builtin,
  not a name match; to the script both are one kind of module.
- **T032** · Time zone source for embedders — `Script.SetTimeZoneSource(func(name) (*time.Location, error))` or
  zoneinfo bytes, to pin tzdata per script / run; today `ZONEINFO` pins it process-wide.

## 5. Resource budgets

Today: call frames and the operand stack (fatal `stack_overflow`), a wall-clock deadline / `Abort`, the memory a
run holds (`vm.Limits.MaxMemory`, estimated; fatal `memory_limit`, refused before the allocation), the nesting depth
of an operation over a value (`core.MaxNestingDepth`), and `MaxSequenceLen` as a panic guard on count arguments
(`docs/embedding.md` § Limiting a run). Output and disk are the host's: its writer, its mounted root.

- **T035** · Deterministic work budget (fuel) — a counter of work that stops a run past a host-chosen value, equal
  input → equal count (an audit and determinism property the deadline cannot give). Worked out so far: the unit is
  SOURCE-LEVEL work — a loop iteration, a call, an element a native processes (`sort`, `repeat`, `json.decode`, the
  `regex` members) — never instructions, so the count does not move when the compiler changes; an optimisation
  (a fused or vectorised opcode, a fold, an inlined call) charges what it replaces; the charge merges with the
  existing abort poll at the same points (`fuel--; if fuel < 0 { slow() }`, the abort folded into the slow path), so
  it costs about what the poll costs. Deferred: no clear embedder use case for choosing the number — time and
  memory are budgets a host simply has, a step count is not; revisit with a host that needs it. Exhaustion would be
  fatal, its own kind, like `memory_limit`.
- **T221** · Residual cost of the memory accounting with no limit set — **PENDING the user's decision**: bytes ops
  that build a new body run +4–7 % (the body grew 32 → 48 B for the walk's mark, the view backing and the `viewed`
  flag; one interface `Charge` call ≈ 2 ns), string `remove_prefix` / `trim` / `replace` +4–6 % (partly layout,
  ±3 %; partly the non-inlined substring helper and its charge). Options: (a) bytes / runes drop the mark (the
  string policy: counted per reference under 1 KB, once by address from 1 KB) and fold the view flag into the
  backing → 32 B again; (b) devirtualise the charge fast path (no interface call while no limit is set); (c) accept,
  reading "no benchmark worse than 5 %" beyond the ±3 % layout band.
- **T222** · Calibrate the regex compile charge — a regex value charges and counts an estimate of its compiled
  program that measures 5–12× what Go really allocates: safe, but a script holding many patterns reaches its limit
  early. Fit the estimate to the program's size (instructions, capture groups) with a measured table.
- **T223** · Abort polls on the paths without a VM — the `Format` / `String` hooks, the `Equal` hooks and the
  freeze walk (`markImmutableAt`) take no VM, so a long walk through them (a large shared value rendered by a host
  type's own hook, a deep freeze) does not see the abort until it returns; the run's own paths go through
  `core.Render` / `core.EqualChecked`, which poll. Decide whether these hooks take the VM or the walk drives them.
- **T224** · Host-side `Value.String()` / `Interface()` on a shared value — outside a run they have no budget and
  no abort: a DAG (`[a, a]` nested n deep) renders or converts to 2^n parts. Either document it in
  `docs/embedding.md` (convert only what the host trusts the size of) or give them a cap (`RenderCapped` exists).
- **T225** · Footprint hooks for the remaining module-owned types — `fin.year_fraction`, `exec.process`, `fs.file`
  and `rand.generator` count `core.HostValueSize` and nothing they reference (the `fin` tables and `exec.command`
  report theirs). Small bodies today; add hooks where one can hold a growing body.
- **T226** · The 32-octet floor of a string in the walk — every string counts at least `core.SmallStringShare`
  octets, because a piece of a small source may share it; short strings and dict keys therefore read 26–38 % over
  what Go holds. Safe side, accepted for now; a tighter rule needs to know which pieces really share.
- **T230** · Revisit sharing vs copying under the memory walk (substrings and views) — today a string piece
  shares its source only when it is the whole string or the source is ≤ 32 octets (`core.SmallStringShare`);
  every other piece (`s[a:b]`, `trim*`, `split*`, `cut*`, regex captures, `path` pieces, format precision) is a
  charged copy, because a Go substring keeps its whole source alive and any ratio rule compounds along a chain.
  Explicit views (`slice_view` / `chunk_view`) still share, but each view header carries its source's whole
  backing (`backing *[]T`, counted once per walk by address) and the bodies grew 32 → 48 B (mark, backing,
  `viewed`). Cost: a near-whole piece of a big string is a full copy (trim of a 1 MB string ≈ 47 µs), the
  zero-copy benefit of slicing is lost, and part of T221's residue. Look for a sharing form the walk can see:
  e.g. a string Value whose `Data` / `Ptr` slots carry a reference to its source (base + length) so a piece is
  a counted view rather than a copy; or meta-information on the types that can be views (one header layout,
  `IsView` folded into `backing`), letting the walk count the backing once while pieces share it. Constraint:
  the count must never be below what Go keeps alive, with no per-access cost when no limit is set. Same two
  slots, same design: a string Value today heap-allocates its `*string` header (`Ptr: &s`) — one allocation per
  string value; a layout with the octets in `Ptr` (`unsafe.StringData` / `unsafe.String`) would drop it, but
  `Data` already holds the rune count (O(1) `len()`) and byte length + rune count do not pack into 64 bits under
  `seq.MaxSequenceLen` (2³²). Only with a measured need. (Not for array / bytes / runes / dict: they are
  reference-typed — `_in_place` changes the length through a shared body — and the body carries the walk's
  mark / backing / view flags.)
- **T244** · `json.encode`'s memory estimate ignores escaping — the charge before the build counts a string at
  its length + 2, but a control character or an invalid octet expands six-fold (`\u0001`, `\udcff`), and the
  output buffer transiently holds up to ~3× the result (doubling, final copy). Under `MaxMemory` the run can
  briefly hold more than it was charged before the exact charge after the build refuses it; without a limit
  nothing changes. Fix when needed: an exact running charge — the escaped length of each string before it is
  written, through `core.Growth`, and the buffer's capacity rather than its length (one extra pass per string,
  measure first).
- **T039** · Expression-only compile mode — no loops, no declarations: the CEL-style "auditable, terminates"
  argument on demand; with T035, cost is bounded by the data size.
- **T040** · Audit: are the VM limits enforced (globals count, etc.), and can a script still crash the VM by
  any route.

## 6. Determinism and replay

The claim is made (`docs/cheatsheet.md`) and a probe held; missing are the scope, a test, and these.

- **T041** · State the guarantee's scope — under the pure grant the result is a function of bytecode and inputs
  across runs, machines and optimization levels (named zones also depend on tzdata). **RULED**: across Kavun
  releases only DOCUMENTED behaviour stays the same; an undocumented order must be pinned or declared
  unspecified.
- **T042** · Determinism test — harness scripts and doc examples run repeatedly, results compared as bytes; a
  second CPU architecture in CI for floats.
- **T043** · Float audit across architectures — Go may fuse `x*y + z` on arm64 and not amd64 (believed, not
  verified); natives computing compound float expressions (`math`, `avg`, …) may differ in the last bit.
- **T044** · Canonical result encoding — a documented byte form of a value, so a host can hash, sign or cache a
  result; `json.encode` with sorted keys is most of it.
- **T045** · Injectable deterministic clock — the host supplies `clock.now()` (and `since` / `until`) for replay
  and tests.
- **T046** · Record and replay of world reads — T045 generalised: record every world-module answer of a run,
  replay it to reproduce a past decision. Retention / privacy of a recording are the host's to govern — say so
  in the docs.

## 7. Members and builtins

- **T047** · Sequence additions — `window(n, step=1)`, `enumerate()` (`enumerate().dict()` = the index-keyed
  array → dict), `zip(other)` / `unzip()`, `intersperse(x)`, `cycle(n)`, `take(n)` / `drop(n)`, `pop` /
  `pop_first` (data-returning positional removals; vocabulary fixed: verb first, position as a suffix).
- **T048** · Editing members taking a list of positions — remove / insert / replace at several positions; the
  list is an array or a range, as an index list is.
- **T049** · `pad_center` — reserved name for a centring pad.
- **T050** · `split` with an n-way limit (`n > 2`) — needs its own name and shape (a trailing scalar collides
  with variadic separators; `split_once` covers split-once).
- **T051** · `parse_array` — parse text as an array literal; **the grammar is the decision** (Kavun literal vs
  JSON). `json.decode` covers the structured reading today.
- **T052** · `quote()` / `unquote()` on string / runes — the escape grammar is the decision (Go's, Kavun's
  literal syntax, JSON's).
- **T054** · Arbitrary-radix integer formatting (base 32 / 36) — a format-spec tail or an `int` member, not a
  module function.
- **T203** · Reading integer text in another base — an explicit reader on the text types (`s.parse_int(base)`-style,
  as `parse_time(layout)` reads a layout); `int(s)` stays strict decimal (no `0x` / `0o` / `0b`, no underscores),
  since a conversion reads data, never literal syntax. Pairs with T054's formatting side.
- **T055** · Numeric members — a completeness review across `int` / `float` / `decimal`. Decided: no `int.sqrt()`
  (`10.sqrt()` could mean 3 or 3.16…; `n.float().sqrt()` says which). Include a hint for `8d.cbrt()` →
  `nth_root_round(3, n, mode)`.
- **T056** · `time` / `date` predicates — `is_weekend()`, `is_weekday()` (`weekday()` answers a
  `calendar.weekday`), `is_holiday(cal)` given a holiday calendar (T150).
- **T057** · Week-based directives in time / date parse layouts (`%G %V %u %w %C`) — refused on input today.
- **T058** · `rune` members mirroring Go's `unicode` package (only `is_ascii` / `is_utf8` exist).
- **T059** · `dict.set(k, v)` — a single-entry non-mutating add (today `d.merge(dict([[k, v]]))`); declined "for
  now", partly to keep the name free for a `Set` type (T079).
- **T060** · `dict` / `record` submap readings — `d.contains(sub)`, `d.remove(sub)`, `a.is_subset_of(b)` /
  `is_superset_of` raise as deferred. Decided direction: explicit members, never `<` / `<=` (a partial order
  must not reuse the ordering operators); no dict ordering at all.
- **T061** · Function introspection — `arity()`, `is_variadic()`, `name()`, `is_pure()` (can proven purity be
  exposed soundly?). Arity is reachable today only by parsing the `format()` render.
- **T062** · `type_name()` as a member on every type (the builtin `type_name(x)` exists).
- **T063** · Builtin memoization for pure functions — only safe for a function the optimizer knows is pure.
- **T064** · `fin` day-count conventions outside the named set — `ACTFixed(n)`, a host-layered name table, a
  script-defined convention (needs the callback purity contract). Day-count parameters take the enum
  `fin.day_count` only, so a convention outside it means widening those parameters (e.g. `fin.day_count |
  fin.convention`), not just adding names.
- **T065** · Record call vs selector dispatch consistency — `r.foo` and `r.foo(...)` resolve `foo` through two
  mechanisms; check they agree in every case (missing key, non-callable value, error wording).

## 8. Syntax and operators

- **T066** · Pipe operator `x |> f(_) |> g(y, _)` — `_` marks where the piped value lands; members already chain,
  user functions still nest.
- **T068** · `?op` soft-operator family — needs ONE reading that holds for every operator before any is added
  (what would `a ?+ b` mean, given that `undefined + 1` raises?).
- **T219** · A soft call — a call modifier that turns any RECOVERABLE error the call raises into a value
  (`undefined`, or the error itself), for "did it succeed?" without wrapping the call in a function with
  `defer` / `recover()`. Open: the spelling, `undefined` vs the error value (an `undefined` answer is ambiguous
  when the call may answer `undefined`), fatal errors pass through, how it reads beside `??` and the `?` slots.
  First user: text → enum element without raising (`status(s)` has no member form to carry a default).
- **T069** · More `?` slots, same reading ("absent is acceptable here") — an optional field in a match pattern
  (with T071). Keep the prefix `?` free.
- **T070** · Go-style `switch` — multi-value cases, default; arms spelled with `then`, as the conditional value
  `if c then a else b` spells its branches.
- **T071** · Pattern-matching `match` with destructuring — T070 extended to shape: `[a, b]` vs `[a, ...rest]`,
  a record by field presence; builds on the existing destructuring; arms spelled with `then`. An enum's element
  list is closed and known when the script compiles: what an exhaustiveness check over its elements needs.
- **T245** · Loop labels — `outer: for … { … break outer }` / `continue outer` leave or continue a named outer loop
  (Go, Java, JavaScript, Rust). Both spellings are parse errors today, so the syntax is free; the hint puts the loops
  in a function and returns from it. Wait for a use case that a function or a search member (`any`, `first_if`) serves
  badly.
- **T246** · Multi-level `break` / `continue` by count — `break 2` leaves two loops (PHP, the shell); an alternative to
  T245, decide the two together. No names to declare, but the count goes silently wrong when a loop is added or
  removed around it.
- **T072** · Key-list forms left out on purpose — a keyed right-hand side for the multi-write
  (`d["a", "b"] = other` by name); the conditional multi-write `x[i, j] ?= v`; a slice as an item of a key list
  (`a[0, 2:4]`).
- **T073** · Multi-arity script functions — one function, several bodies routed by argument count (Clojure
  arities). To design: syntax, `CallbackForm` of such a callable, bytecode layout (`coreVersion` bump), the
  render of a non-contiguous count set. Pairs with T105.
- **T074** · Generators / `yield` — sugar over the iterator protocol; no new impurity category.
- **T185** · `byte * byte`, `byte / byte`, `byte % byte` raise — though a byte with a byte is modular for `+`,
  `-`, the bitwise operators and the shifts, and `byte * int` answers an int. Decide: modular `* / %` (P-20), or
  keep refusing and state why on the byte page.
- **T205** · A raw string `r"…"` cannot end in a backslash — `r"a\\"` is unterminated: a backslash before a quote
  makes it an escaped quote (read as `"`) even after another backslash. `re"…"` pairs a backslash with the next
  character (`\\` is one pair, so `re"a\\"` ends). Decide whether `r"…"` adopts that rule — breaking for text such
  as `r"a\\"b"`, which today reads as `a\"b`.

## 9. Types

- **T220** · A map keyed by any type — a dict's keys are text, rune or byte, so an int, a date or an enum
  element is a key only through its text. An element-keyed map would key by identity (no collision between two
  enums' elements, no `e.string()` at every read) and make `count_by` / `group_by` on an enum field direct.
  Open: a new type beside `dict` or wider `dict` keys, which types are keys (equality and hash per type; a
  function and NaN are not), key order, JSON and the codec.
- **T077** · Typed vectors `ints`, `floats` (and `decimals`, `times`, …) — storage backing for element-wise
  work. Constraint: element-wise / map results raise on a type mismatch, never silently downgrade to `array`.
- **T078** · Element-wise operators `.+ .- .* ./` — **DECIDED** constraint: the PLAIN operators on a sequence
  stay sequence operations (`+` concat, `-` remove, `*` repeat), on `array` and every future vector. Open:
  scalar broadcast vs pairwise, length mismatch, mixed types, precedence, whether `dict` joins. Same design:
  the reductions `/+ /- /*` (J-style).
- **T079** · `Set` type — union / intersect / diff / membership. A set of an enum's elements is the way to flags
  (no flag enums of their own). With it: dict keys that keep an enum element (today an element is refused as a
  key, hint `e.string()`, and `keys(T)` on an enum type is a compile error).
- **T206** · A key-only record literal `{a, b, c}` (keys, no values) as a set shortcut — free syntax today (a
  parse error). Other languages read it two ways (JavaScript `{a: a, b: b}`, Python a set of VALUES `a`, `b`):
  decide with T079, against the naming test. Not the enum syntax (an enum is `type t = enum { … }`).
- **T080** · Generic and typed ranges — a range over any ordered value (`rune`, `decimal`, `time`, `float`, an
  enum's elements in declaration order; `Value` start / stop / step); `range_T` as the lazy twin of the typed
  vector (T077). With the enum range: `next()` / `prev()` on an element (an element has `value()` besides the
  universal members).
- **T081** · `range` element-wise shift (`range(1, 4) + 5` as a closed form) — undecided; decide with T078.
  **DECIDED**, not to reopen: a range as an operand of array's `+` / `-` is ONE element; materialising is
  spelled `.array()`; the range itself has no add operator.
- **T082** · `big_int`, `big_float`, `big_rational`.
- **T084** · Table / dataframe type — columnar, basic joins including as-of ("match trade to most recent
  quote"); storage model, join semantics, interaction with `record` / `dict` to design.
- **T085** · Grapheme clusters — `len()` / indexing are code-point based; UAX #29 segmentation as a member
  family (`graphemes()`, `grapheme_len()`) or a view type; mind the table size.
- **T086** · Type as data + extension methods — `array.foo` (static call), `array.myfoo = f` (extend a type),
  `array.sum = f` (override, globally). Weigh against P-34: an alias, an enum type and a module name are no values.
- **T207** · Classes / objects — user-defined types with state and behaviour (fields, constructors, members),
  a mechanism of their own: a module is not a class (no module exporting a constructor function to stand in for
  one). Builds on the `type name = …` declaration and the kind / identity split of enums; room for a NEW
  distinct type, `type money = new decimal` (unlike an alias it needs run-time identity, conversions and members),
  and record shapes.
- **T216** · More on enum elements — an element has a name (`as "…"`) and one constant value (`= constant`,
  `e.value()`); what is left out: a function as a value (or a record holding one: per-element behaviour),
  a value that refers to another element or to a named constant (`= base * 2`, `= other.x`), and members beyond
  `value` (`status.pending.label()`, declared with the enum). Each would come for builtin and script enums
  together. The element's position stays internal either way (no `int(e)`, never serialised).
- **T217** · Sum types (enum variants with a payload) — an element carrying values of its own (`shape.circle(r)`),
  read by a `match` (T071). Left out of enums on purpose (an element is a name with one constant value, no
  per-instance payload); a mechanism of its own, beside
  T207.
- **T087** · Type families as declared descriptor contracts — "is this value text / numeric / ordinal /
  temporal / sequence / map / callable" is a hand-written type switch in 13+ places and an embedder type can
  never join. A family declared on `ValueTypeDescr` must be a CONTRACT (the hooks it guarantees), not only
  membership. Open: bitset vs registry, per-family contract, embedder-defined families, script visibility.

## 10. Static types and contracts

- **T247** · Arithmetic, bitwise operators and `in` between declared types that never work together — P-33 makes `==`
  and the order operators a compile error there; `x - s`, `1 - "a"`, `x * t` and `x in 5` still compile and only raise
  when they run. Same mechanism: a class table beside `core.OrderTypes`, held to the hooks by a test over every pair
  of builtin types; the hooks unchanged. The table also gives the result type, so `staticType` can type `a + b` (then
  `(x + 1) == "a"` is refused too). A probe of all 15 binary operators over 20 builtin types (2026-12-25) found no
  cell whose refusal or result type depends on the value: 412 of 6000 accepted, 216 of them not order. Not probed:
  `in` (the `Contains` hook), unary operators, the compound assignments, module-owned types.
- **T248** · Compile-time argument-count check for calls of script functions — P-37 refuses a wrong count for a
  builtin, a builtin module's function and a member of a known type; `f := func(a, b) { … }; f(1)` and a source
  module's exported function (`geo.area()`) still raise only when they run. The callee is certain only when the name
  is never assigned again, closures and code further down included, so it needs a scan of the name's whole scope
  before the first call is compiled; an exported function never changes (P-35) and may need none. The message and
  the kind are P-37's (`core.ArgCountError` beside `core.StaticMemberCountError`).
- **T189** · *(type declarations)* Host types declaring their own widenings — a host type's slot accepts only
  that type; a descriptor hook could let `money` accept `decimal` / `int`. Held to P-26: a source type is accepted
  only when every one of its values has exactly one counterpart.
- **T195** · *(type declarations)* A type named by its hook — a builtin that works through a type hook (`len`
  through `Len`, `copy_shallow` through `Copy`, `freeze_shallow`, `remove` through `Delete`, `min` / `max` through
  the member) also serves a host type implementing it, but its header names the builtin types only: no type
  expression says "a type with this hook". Find one (a hook-named type set, an interface-like name) so a host type
  can appear in a builtin's header and the probes can hold it.
- **T192** · *(type declarations)* A tuple type — an immutable fixed-size value that remembers its shape
  (`tuple(int, int)`), for a pair that is stored and passed on and still trusted. Several results are a result
  list today (`func f() int, int`), which answers a plain array; a tuple would sit on top of it and reopens
  nested type expressions.
- **T193** · *(type declarations)* Several signatures for a script function — natives may declare several
  headers chosen by argument count (`func() | func(any x) | func(int start, int stop, int step =
  1) range`), each reading its own parameters. A script function has one header (an optional parameter, `?x` or
  `x = d`, covers the plain optional case), so a function whose readings differ by count is one body testing its
  arguments. The syntax exists in the native declarations; a script form needs the routing (pairs with T073).
- **T198** · NOTE, not a task: a type list is order-sensitive — `float | int` and `int | float` store an unlisted
  type differently (a `byte` becomes a float in the first, an int in the second: the first listed type that
  accepts it). Unions are commutative in Python and TypeScript; here the order is the rule a reader states ("list
  first what you prefer"). Revisit if it surprises in practice.
- **T199** · NOTE, not a task: two notations exist for natives only — several headers joined by `|`
  (`func() | func(int stop) range`) and the optional group `[, T name]` (optional with no default: the body knows
  whether it was written). The reference shows them, a script cannot write them (T193).
- **T200** · NOTE, not a task: a widened mutable argument is a copy — a `runes` parameter given `bytes` (or a
  `bytes` one given a `string`) holds a new value, so an `_in_place` member on it does not touch the caller's
  value, while an argument of the declared type itself is the caller's value. Stated in the docs; a linter could
  flag an `_in_place` call on a parameter that may have been converted.

## 11. Standard library

- **T092** · New pure modules — `csv` (Go `encoding/csv`), `url` (parse, escape, query; likely a `url.url`
  type; escaping and unescaping in two styles as two names, each with its inverse — a path / whole-URL style and a
  component / query style, as Python's `quote` vs `quote_plus` and JS's `encodeURI` vs `encodeURIComponent`),
  `hash` (sha256 / sha512 / hmac / crc32 over `bytes`; never MD5 / SHA-1; review the algorithm list before
  shipping). Module-map rules apply.
- **T204** · HTML escaping — an escape / unescape pair for text in HTML belongs in a module, if it is ever needed.
- **T093** · `http` / `log` — world-access and host-shaped, so more likely host-registered than builtin; defer
  until an embedder asks.
- **T094** · Cron support — expressions, next event.
- **T095** · `io` input, the remainder — `io.read_bytes(n)` → `bytes`; `io.read_key()` (raw terminal mode =
  a new dependency `golang.org/x/term`, a key-name table, must read through `VM.Stdin()`).
- **T249** · `fs.file` reports the end as `io` — `read(buffer)` at end of file and `read_dir_names(n)` with no names
  left raise `io` with no default, so a read loop can end only by catching an error, and the end looks like a failed
  read (`io.read_line` answers its end as a `not_found` miss with a default). Decide each one's answer: `[]` for the
  names (P-1: a plural answer is total); for `read`, `0` (which an empty buffer also answers) or a miss.
- **T238** · `os.args()` needs the whole `os` grant — the arguments are set by the runner (`VM.SetArgs`), never
  read from the process, so reading them touches no world; yet a script reads them only where `os` (exit, env,
  chdir) is granted. Open: move `args` to a pure place, or a grant finer than a module.

## 12. Benchmarks and positioning

`github.com/jokruger/kavun-benchmark` measures scripts (recursion, loops, closures, strings, arrays), not the
agent / query use case nor the engines named as alternatives there (Expr, CEL).

- **T097** · Query suite, reported apart from the script suite — filter + project over N records, group and
  aggregate, top-N by key, log search, ragged nested reads; engines: the current seven plus Expr, CEL, a jq.
- **T098** · Cold-path metric — compile + ONE run with Go data in and a Go result out, beside the hot-loop
  numbers.
- **T099** · Callback-members task — `map` / `keep_if` / `reduce` with lambdas (the host re-entry cost).
- **T100** · Finance task — a loan schedule or NPV in exact decimals; care needed to stay fair to engines
  without a decimal type.
- **T101** · Kavun against its own earlier versions — a release-to-release regression track.
- **T102** · Feature comparison page in the docs — sandbox, determinism, resource limits, decimals; every claim
  about another engine verified against that engine.
- **T103** · Fix the benchmark README — it describes a `Kavun0` column and a `closures_iife` task the report of
  2026-12-02 does not have.

## 13. Internals: correctness and structure

- **T104** · VM stack discipline audit — a new value is written to the stack on every `sp` increment; on an
  error `sp` is updated exactly as in the success case.
- **T105** · One declaration per arity form for natives (codegen) — each form of a multi-form native (`range`,
  `date`, `splice`, `irr`, … 22 declarations) gets its own Go function and `//kavun:` directive; `kavun-gen`
  assembles the single `Signature` and emits a `switch len(args)` wrapper, so every accepted count has a body
  by construction. No dispatcher / bytecode change. Open: the docs merge rule. Pairs with T073.
- **T106** · `Hash` for `Value` and every type — cached in `.Data` for pointer-backed values; used by equality,
  `unique` / `dedup`, dict keys.
- **T165** · DEFECT: `go run ./cmd/bench` panics with `invalid_value: int overflow` in its "iter" script.
- **T170** · Abort during a long `sort_with` with a native comparator — the comparator is not polled for abort
  (a script comparator is, at its calls), so a long sort with a builtin or host comparator ignores `VM.Abort` /
  the deadline until it ends.
- **T210** · `freeze` of a function freezes nothing it reaches — `freeze(xs.push_in_place)(2)` changes `xs`,
  `freeze(g.draw_int)` draws from the live `g`, a frozen closure's captured variables stay writable
  (`Value.Freeze` / `MarkImmutableDeep` stop at a function; only a module's freeze at the end of initialisation,
  `freezeReachable`, reaches receivers and captures). Open: an independent frozen copy (receiver copied, captures
  copied into frozen `FreeVar`s), or keep it documented as is.

## 14. Performance

Measure before starting any of these (profile evidence first).

### Compiler and optimizer

- **T107** · `x = x.method(...)` → `_in_place` / `_view` rewrite — the build-up loop `x = x.push(item)` is
  O(n²) under safe-by-default copying. Sound only where `x`'s body provably has no other live alias; needs
  escape / uniqueness analysis, best-effort and soundness-gated (no deopt net). Candidates: a conservative
  static scope check; a Swift-style runtime uniqueness check; recognising only the single-local-loop idiom.
- **T108** · Reusable result envelopes — a "reuse" flag or a receiver / destination argument on value-returning
  hooks, so the compiler avoids a fresh value per binary op or temporary (loops are the use case).
- **T109** · Compile-time tail-call optimization — the VM stays a dumb loop; all decisions at compile time.
- **T110** · Inlining of small callees — where callee `MaxStack` + the caller's height fits: no frame, no call.

### VM frames and stack (enabled by precise `MaxStack`)

- **T111** · Per-frame stack allocation (own slice or bump allocator) and a tighter default stack size.
- **T112** · Drop residual stack safety branches the compiler already proves; clear only
  `NumLocals + MaxStack` slots on `Reset` / frame entry.
- **T113** · Specialised tiny-frame dispatch for leaf functions with a small `MaxStack`.
- **T114** · Spread-argument calls without the temporary stack copy — `CallFunction` / `CallMethod` push the
  spread arguments (can overflow) and then collapse the tail into the variadic array.
- **T115** · Exploit the known VM limits — preallocation and fixed-size tables where the maximum counts are
  known.
- **T116** · Unchecked instruction fetch — `unsafe` for `vm.ip` and no opcode-validity check, on the ground
  that bytecode is trusted or refused.

### Value layout and allocation

- **T119** · Pools for low-level slices (bytes, runes, arrays); `runes.trim` on the allocator's slice.
- **T120** · Map keys without new strings — iterate dict keys using the string value / envelope pointer.
- **T121** · Caches for run-time parsing (layouts, format specs, …) with a controlled size.
- **T122** · `copy()` / `freeze()` short-circuit at an already-immutable subtree — share it instead of cloning.

### Member and hook fast paths

- **T123** · Primitive fast path in equality — compare `Data` directly, no hook call.
- **T124** · Int fast path in the VM's slice logic.
- **T125** · `string.map` allocates per symbol (12 allocations for 8 symbols) — read the text in place, build
  with one builder.
- **T126** · `string` `any` / `all` / `keep` / `remove` in place — walk with `text.TextFirst`, build with a
  `strings.Builder`; extend `TestStringMembersAgreeWithRunes`.
- **T127** · Try Go's new `simd` package.
- **T128** · NOTE, not a task: callback cost = host re-entry (≈ 35 ns) + body (≈ 3.4 ns / instruction).
  Removing the re-entry trampoline frame was tried 2026-10-13 and saved nothing — do not redo without a
  different idea for the Go-side call shape. What remains is the body: the fused instructions below.
- **T227** · String slicing re-scans the receiver — every slice of a string checks the WHOLE receiver for ASCII
  (`stringASCIIFastPath`) before mapping symbol indexes to octets: ≈ 234 µs per slice of a 1 MB string, far more
  than copying the piece. Cache the answer on the value, or scan only up to the bounds.
- **T228** · Single-octet fast path for bytes `remove` / `keep` (and their twins) — one octet to match is a byte
  compare per element; today it goes the general way. Independent of the body layout (T221).
- **T229** · Root registration only under a limit — `map` (and the other natives keeping results across callbacks)
  push a walk root on every call, ≈ 6 ns, needed only when the run has a memory limit; push it conditionally.

### Fused and specialised instructions

- **T129** · Push forms — `PushFloat` for a float exact in float32; `PushShortString` / `Runes` / `Bytes`
  (≤ 7 bytes inline in the operands); the `PushEmpty*` family (string, bytes, runes, array, record, dict).
- **T130** · Constant part access — `AccessSelectorConst` (`x.name`), `AccessIndexConst` (`x[0]`), and the same
  for `StoreIndexed*`.
- **T131** · Load / store without the `ValuePtr` dereference for variables never captured by a closure.
- **T132** · Return fusions — `LoadLocalReturn`, `PushInt` / `Bool` / `Undefined` + `Return`, `ReturnConst<T>`.
- **T133** · Loop back-edge — `AbortCheckJump` / `JumpBack`: jump and poll abort in one instruction.
- **T134** · Condition fusions — `LoadLocalJumpFalsy`; `IntCmpJump` (`for i < n`: four instructions into one).
- **T135** · Counter fusions — `IncrementLocal` / `DecrementLocal` (signed delta), `IncrementLocalJumpFalsy`,
  `DefineLocalPushInt` / `DefineLocalPushConst`, `Load…IncStore` / `Load…DecStore`.
- **T136** · For-in fusions — `IterNextJumpFalsy`; the `ITER_STEP` super-op (next + key / value + exit jump:
  five instructions into one).
- **T137** · Call fusions — `LoadLocalCallMethod` / `LoadStaticStringCallMethod`, `LoadLocalPtrCallFunction`
  (captured callee), `LoadBuiltinFunctionCallFunction`, `LoadStaticCompiledFunctionCallFunction`.
- **T138** · Arithmetic with immediates — `PlusInt` / `MinusInt` (int32), `Load…BinaryOpInt` (int16).
- **T139** · `LoadLocalFormatStaticSpec` — the f-string emission sequence in one instruction.

## 15. Last in line

- **T140** · LOW PRIORITY: Kavun → Go transpiler — emit Go calling the `core` runtime, then `go build`: a
  standalone executable or a package a host compiles in (rules as a reviewable artifact). A second
  implementation of control flow, `defer` / `recover`, traces, abort, budgets, the grant — the cost is
  agreement (every harness script through both back ends). Gain only where dispatch dominates.
- **T141** · One executable without a new compiler — a prebuilt runner with the (signed) bytecode attached.
  Go's `plugin` package is believed unfit.
- **T142** · LAST: a JIT — no supported way in Go (executable memory, per-architecture trampolines, code outside
  the GC's bookkeeping; hardened environments forbid it). Speeds up integer loops and recursion, not the target
  workloads. Precondition: profile evidence that instruction dispatch dominates a real workload.
- **T231** · POSTPONED: `kavun repl` (split from the CLI subcommands) — low value for the target authors (rules, finance,
  agents), high cost: state carried across lines meets declared typed variables, compile-time module resolution
  and modules frozen after initialisation; a REPL that half-works there is worse than none. Revisit on demand.

## 16. Derived candidates (family gaps — unreviewed)

Proposed while reorganising, where an existing group has an evident gap. None discussed; delete freely.

- **T145** · *(derived, `_by` family T012)* `sum_by(key)` / `avg_by(key)` (beside `sum` / `avg`), `index_by(key)`
  → dict of ONE element per key (raises on a duplicate), `chunk_by(key)` → consecutive runs.
- **T146** · *(derived, sequence additions T047)* `scan(f, init)` — the running `reduce` (running balance),
  `rotate(n)`, `take_last(n)` / `drop_last(n)`, `pairwise()` ≡ `window(2)`.
- **T147** · *(derived, aggregates `sum` / `avg` / `min` / `max`)* `product()`, `median()`, `variance()` /
  `stddev()`, `min_max()` — exact on decimals.
- **T148** · *(derived, T051 / T052)* one `parse_value()` — "parse a Kavun literal" for any type — instead of a
  `parse_<type>` member per type; shares its grammar decision with `quote` / `unquote`.
- **T150** · *(derived, T056 / T094)* a business calendar — `is_holiday(cal)` presupposes a holiday-calendar value:
  `is_business_day(cal)`, `add_business_days(n, cal)`, `next_business_day(cal)`, business-day rolling rules;
  none exists today. Its home is the `calendar` module (its enums: month, weekday, frequency, month_step).
- **T151** · *(derived, T061)* introspection mirroring `FuncInfo` — `signature()` (the template),
  `location()`, and a `help(x)` / `x.doc()` backed by the embedded reference (`kavun doc`).
- **T152** · *(derived, `?` slots T069)* soft iteration and soft spread — `for x in ?xs` (absent = no
  iterations), `f(...?xs)`.
- **T154** · *(derived, check warnings T018)* the usual lint set — unused import, unused variable / parameter,
  unreachable code, shadowed name, constant condition, a bound member in condition position (the forgotten
  call, provable statically), `&&` / `||` mixing a comparison with a non-bool operand (`100 * (x > 0 || 0.2)`
  answers `100`: `||` answers a bool, and it meets arithmetic).
- **T157** · *(derived, T045 / T046 / T032)* one "world provider" interface — clock, random / `os.uuid_*`,
  environment, tzdata behind one host-supplied object, of which record / replay is an implementation.
- **T158** · *(derived, benchmarks T097–T100)* missing tasks — text formatting (f-strings, `format`), the
  embedding boundary alone (`ValueOf`, a Go function called from a script), memory per VM / start-up, N VMs in
  parallel.
- **T159** · *(derived, typed vectors T077)* `bools` as a bitset — masks for element-wise selection (its member
  name to be chosen under the one-argument-role rule), the natural result of an element-wise comparison.
- **T160** · *(derived, modules T092)* codecs beside `hex` / `base64` — `base32`, `base58`; `csv`'s sibling
  `jsonl` (one value per line, the log / agent-result shape).
- **T161** · *(derived, dict T059 / T060)* dict twins of the sequence families — dict has the match family
  (`contains`, `contains_only`, `count`, `keep`, `remove` and their `_if` forms, `index_if`, `any` / `all` /
  `none`). Left: `separate` / `separate_if` on entries, `map_values(f)` / `map_keys(f)`, `invert()`.
