# The `kavun` command

`kavun` runs, checks, tests, compiles and inspects Kavun programs, and shows the language reference built into it.
Installing it: [installing.md](installing.md). Every example on this page was run against the binary; `kavun help`
and `kavun <command> --help` are the same text in short.

## Synopsis

```text
kavun <file>.kvn [args…]                run a script (the shortcut for kavun run <file>.kvn)
kavun <command> [flags] <operands>      a command, its options, then its operands

kavun run     [flags] <file|-> [args…]  run source or a compiled file; '-' reads stdin
kavun run     [flags] -e <code> [args…] run code given on the command line
kavun check   [flags] <file|->          parse and compile without running
kavun test    [flags] <file>…           run test files and check their // => and // Error: lines
kavun build   [flags] <file.kvn>        compile into a compiled file, signed with a key
kavun keygen  <path>                    write a new signing key
kavun inspect [flags] <file>            a compiled file's versions, signature, imports and bindings
kavun disasm  [flags] <file|->          the bytecode, instruction by instruction
kavun doc     [flags] <name>            the reference of a type, member, builtin or module
kavun doc -k  <word>…                   search the reference
kavun version | help [command] | completion <shell>
```

### Word order

The first word decides. A word ending in `.kvn` is a script, and `kavun app.kvn …` is short for
`kavun run app.kvn …`. Every other first word is a command; an unknown one is an error that suggests the command
it may be a misspelling of:

```text
$ kavun chek app.kvn
Error: unknown command "chek" for "kavun"

Did you mean this?
	check
Run 'kavun --help' for usage.
```

A file with any other name — a compiled file, a file without an extension — runs only through `kavun run`; named
first, it is an unknown command, and the hint writes the command that runs it:

```text
$ kavun app.kvc
Error: unknown command "app.kvc" for "kavun"
	hint: run it: kavun run app.kvc
Run 'kavun --help' for usage.
```

Options follow the POSIX order: a command's options come before its operands and end at the first operand, or at
`--`. Long options are written `--name` (`--json`, `--mount prefix=dir`); the short ones take their value attached
or apart (`-O2`, `-O 2`). The shortcut takes no options at all: everything after the file is the script's, so a
script with a `#!` line behaves as a program.

```sh
kavun run -O2 --mount vendor/fin=../shared/fin app.kvn x y   # options, the script, its arguments
kavun app.kvn -O2                                           # -O2 is the script's first argument
```

An option written after a command's operand is an operand too. A command that takes no more operands refuses it,
and when the word names one of its options the hint writes the command line with the options first; for `run`, as
above, the words after the program are the script's.

```text
$ kavun check app.kvn --json
Error: kavun check takes a source file or '-' (stdin), got also "--json"
	hint: options go before the file: kavun check --json app.kvn
Run 'kavun check --help' for usage.
```

### Script arguments

Everything after the script — the file, `-` or `-e <code>` — is the script's, `--` and arguments starting with `-`
included. A script reads them with `os.args()`, shaped like Python's `sys.argv`: the script as it was named, then
its arguments. Command-line code is named `-e`, stdin `-`.

```text
$ kavun args.kvn x -y --z
["args.kvn", "x", "-y", "--z"]
$ kavun run -O2 args.kvn -- a
["args.kvn", "--", "a"]
$ kavun run -e 'import("os").args()' a b
["-e", "a", "b"]
```

where `args.kvn` is `import("io").print(import("os").args())`. The arguments are set by `kavun`, never read from
its process; a host sets its own ([embedding.md § Script arguments](embedding.md#script-arguments)).

### Executable scripts

A `.kvn` file with a `#!` line runs directly; the line is ignored as source:

```go
#!/usr/bin/env kavun

io := import("io")
io.print("Hello Kavun!")
```

```sh
chmod +x hello.kvn
./hello.kvn
```

A file without the `.kvn` extension needs the `run` command in its `#!` line: `#!/usr/bin/env -S kavun run`
(`env -S` splits the words; macOS and GNU coreutils 8.30 or later have it).

### What every command shares

- **Every builtin module is granted** to the scripts `kavun` runs, checks or tests (`os`, `fs`, `exec`, `io`,
  `clock` included). A host grants modules one by one ([embedding.md § The module grant](embedding.md#the-module-grant)).
- **A script's directory is its root mount**: `import("lib/rates")` reads `lib/rates.kvn` beside the script,
  whatever the working directory. For `-e` code and stdin the root is the working directory. `--mount prefix=dir`
  (repeatable) mounts another directory under a prefix, `dir` resolved against the working directory; the longest
  covering prefix owns its subtree ([language.md § Modules](language.md#modules)).
- **Source or compiled: the content decides**, never the name. A file (or stdin) that starts with the compiled
  file's header is run as it is; anything else is source. `kavun build` writes `app.kvc` by convention, and
  `kavun run app.kvc` runs it — so would any other name.

## Exit codes

| code | meaning |
| --- | --- |
| 0 | success: the program ran to its end, the file is clean, every test passes, the entry was found |
| 1 | the program, the check or a test failed: a compiled file refused at load, a parse, compile or runtime error (fatal ones included), a failing check, a `doc` name or search that finds nothing |
| 2 | the command line is wrong: an unknown command or flag, a bad flag value, a missing operand, an input file missing or unreadable, an output file that cannot be created, an operand of the wrong kind (a directory or stdin for `test`, a compiled file for `check`, `test` or `build`, source for `inspect`, an existing file for `keygen`); bare `kavun` prints the usage and exits 2 |
| n | the script called `os.exit(n)` |

A wrong command line is reported on stderr as one `Error:` line, a `hint:` line when there is a command line that
works, and the pointer to the command's help:

```text
$ kavun nope.kvn
Error: open nope.kvn: no such file or directory
Run 'kavun --help' for usage.
```

`os.exit(n)` ends the run at once — no further statement, no deferred call, no `recover()` — and `kavun run`
exits with `n` after flushing what the script printed. The detail of a failure is in its output (the phase and the
kind of the error), not in the code.

## `kavun run`

```text
kavun run [flags] <file|-> [args…]
kavun run [flags] -e <code> [args…]
```

Runs a program: a source file, a compiled file, stdin (`-`) or code given with `-e`. A leading `#!` line of source
is ignored. With `-e`, when the last statement is an expression whose value is not `undefined`, the value is printed
as `format()` spells it (the spelling of a `// =>` line); a file or stdin prints only what the script prints.

```text
$ kavun run -e '"abc".pad_start(5)'
"  abc"
$ kavun run -e '[3, 1, 2].sort()'
[1, 2, 3]
$ echo 'import("io").print(5)' | kavun run -
5
```

| flag | meaning |
| --- | --- |
| `-O`, `--optimize <n>` | optimization level 0 (the default), 1, 2 or 3; source only (a compiled file runs as it was built) |
| `-e`, `--expr <code>` | run `code` instead of a file |
| `--mount prefix=dir` | mount a directory of source modules under a prefix (repeatable) |
| `--key <file>` | key file: only a compiled file whose signature verifies with it runs ([Keys and signing](#keys-and-signing)); default `$KAVUN_KEY_FILE` |
| `--json` | report a failure as a diagnostic record on stderr ([Diagnostics](#diagnostics)) |
| `--no-hints` | do not print the `hint:` line after an error |
| `--color <mode>` | `auto` (the default), `always` or `never` ([Colour](#colour)) |

An error is printed on stderr: the error line says what happened, the `hint:` line — when there is advice — what to
write instead, then the trace, innermost first. For this `hello.kvn`:

```go
io := import("io")
name := "kavun"

io.print(name.uper())
```

```text
$ kavun hello.kvn
Runtime Error: invalid_method: type string has no method uper
	hint: did you mean upper?
	at hello.kvn:4:15 in hello
```

Parse and compile errors take the same shape. For `bad.kvn`, which writes a loop another language's way, and
`undecl.kvn`, which assigns to a name it never declared:

```go
// bad.kvn
i := 0
while i < 3 { i++ }
```

```go
// undecl.kvn
count = 1
```

```text
$ kavun bad.kvn
Parse Error: expected ';', found i
	hint: write for cond { … } (for { … } loops forever)
	at bad.kvn:2:7
$ kavun undecl.kvn
Compile Error: 'count' is not declared
	hint: declare it: count := …
	at undecl.kvn:1:1
```

Positions are `file:line:col`, the column counted in characters (each Kavun symbol one, as an editor shows it). A
compiled file keeps no source text, so its runtime positions are `file:line`. A hint is advice for the person
reading the error, never part of the error's text ([embedding.md § Hints](embedding.md#hints)).

## `kavun check`

```text
kavun check [flags] <file|->
```

Parses the source and compiles it as it is written, with every check a compile makes, and reports the first error;
it never runs the program. Compile-time errors are the same at every optimization level, so `check` takes no `-O`.
The modules the file imports are compiled and checked too. A clean file prints nothing and exits 0; a compiled file
is refused (exit 2).

| flag | meaning |
| --- | --- |
| `--mount prefix=dir` | mount a directory of source modules under a prefix (repeatable) |
| `--json` | write the error as a diagnostic record on stdout instead of text on stderr |
| `--no-hints` | do not print the `hint:` line |
| `--color <mode>` | `auto`, `always` or `never` |

```text
$ kavun check --json bad.kvn
{"severity":"error","phase":"parse","kind":"syntax","message":"expected ';', found i","hint":"write for cond { … } (for { … } loops forever)","file":"bad.kvn","line":2,"col":7,"end_line":2,"end_col":8}
```

## `kavun test`

```text
kavun test [flags] <file>…
```

A test file is a Kavun script whose comments say what its lines answer — the form of the reference's examples
([conventions.md § Examples are tests](conventions.md#examples-are-tests)):

| line | claims |
| --- | --- |
| `expr // => <render>` | the expression's value, as `format()` spells it, is `<render>`; on an assignment, the assigned target's |
| `stmt // Error: <kind>` | the statement raises an error of that kind; the file goes on with the next line |
| any other `// …` | prose |

`require(cond, payload)` is the assertion for everything else. A file passes when every check line holds and it
runs to its end without an unexpected raise.

```go
// rules_test.kvn
vat := func(net) { return net * 0.2d }

vat(100d)               // => 20.0d
[3, 1, 2].sort()        // => [1, 2, 3]
int("x")                // Error: conversion
require(vat(0d) == 0d, "zero net, zero vat")
```

Exactly the files named run, in order: no directory is searched (a directory is refused) and no file name is
special; the shell selects them (`kavun test rules/*_test.kvn`). Each file runs as `kavun run` runs it — its
directory the root mount, every builtin module granted — with an empty standard input, its output discarded and
`os.args()` its path. A file that calls `os.exit` is reported as a problem, and the next file runs.

| flag | meaning |
| --- | --- |
| `-v`, `--verbose` | list every check, the passing ones too |
| `--mount prefix=dir` | mount a directory of source modules under a prefix (repeatable) |
| `--json` | write each failure as a diagnostic record on stdout |
| `--no-hints` | do not print the `hint:` line after an error |
| `--color <mode>` | `auto`, `always` or `never` (auto: stdout a terminal) |

The report goes to stdout and is quiet on success: each failing check, each problem (an error of the file's parse,
compile or run, a check that cannot be checked as written), then a line per file and a total. With `fail_test.kvn`:

```go
1 + 1        // => 3
2 * 3        // => 6
int("7")     // Error: conversion
```

```text
$ kavun test rules_test.kvn fail_test.kvn
ok    rules_test.kvn  (3 checks)
fail_test.kvn:1: `1 + 1`
	expected: 3
	actual:   2
fail_test.kvn:3: `int("7")`
	expected: raises conversion
	actual:   does not raise
FAIL  fail_test.kvn  (2 of 3 checks failed)
FAIL  1 of 2 files
```

With `--json`, a passing file writes nothing; a failing check is a record of phase `test`, kind `check_failed`,
with `want` and `got`:

```text
$ kavun test --json fail_test.kvn
{"severity":"error","phase":"test","kind":"check_failed","message":"expected 3, got 2","file":"fail_test.kvn","line":1,"col":14,"want":"3","got":"2"}
{"severity":"error","phase":"test","kind":"check_failed","message":"expected a raise of conversion, got no raise","file":"fail_test.kvn","line":3,"col":14,"want":"conversion"}
```

The exit code is 0 when every file passes, 1 when one does not.

## `kavun build`, `keygen`, `inspect`

```text
kavun build [flags] <file.kvn>
kavun keygen <path>
kavun inspect [flags] <file>
```

`kavun build` compiles a source file and prints the output's path. The output is `<stem>.kvc` beside the source
unless `-o` names another file; an existing output is replaced, the source itself never. The output's directory
must exist: an output that cannot be created is refused (exit 2), and no directory is created. The input must be
source — its content decides, as for `run` — and a compiled file is refused (exit 2):

```text
$ kavun build app.kvc
Error: app.kvc holds a compiled program
	hint: build the source it was built from
Run 'kavun build --help' for usage.
```

| flag | meaning |
| --- | --- |
| `-o`, `--output <file>` | the output file (default `<stem>.kvc` beside the source) |
| `-O`, `--optimize <n>` | optimization level 0, 1, 2 or 3 |
| `--key <file>` | key file signing the output; default `$KAVUN_KEY_FILE` |
| `--mount prefix=dir` | mount a directory of source modules under a prefix (repeatable) |
| `--no-hints` | do not print the `hint:` line after an error |
| `--color <mode>` | `auto`, `always` or `never` |

```sh
kavun build app.kvn                 # writes app.kvc
kavun run app.kvc
kavun build -O2 -o myapp app.kvn    # any name: the content says it is compiled
kavun run myapp
```

A compiled file carries the core version it was built for; a newer engine may refuse it as `incompatible`:
build it again from its source.

`kavun inspect` prints a compiled file's versions (its own and this engine's), whether it is signed — and, with a
key (`--key`, default `$KAVUN_KEY_FILE`), whether the signature verifies — the builtin modules it imports and its
bindings. It reports what `kavun run` would refuse instead of refusing. Source is refused (exit 2):
`app.kvn is source, not a compiled file`. Its output:

```text
$ kavun inspect --key app.key app.kvc
core version:  22.0 (this engine: 22.0)
host version:  0.0 (this process: 0.0)
signed:        yes, signature valid
imports:       io
bindings:      (none)
```

### Keys and signing

A signature says a compiled file is yours and unchanged:

```sh
kavun keygen app.key                # one line of hex, readable by you only; keep it secret
kavun build --key app.key app.kvn   # app.kvc, signed
kavun run --key app.key app.kvc     # runs only if the signature verifies
```

`kavun keygen` never overwrites a file — a replaced key would orphan everything signed with it — so an existing
path is refused (exit 2, `Error: app.key exists`). `--key` names the
same key everywhere — it signs in `build` and verifies in `run`, `inspect` and `disasm` — and
`KAVUN_KEY_FILE=app.key` sets it for every command instead. A key is never given on the command line itself.

With a key in effect, `kavun run` (the shortcut included) runs **only a compiled file whose signature verifies**:
an unsigned file, a changed one or one signed with another key is refused, and so is source — a file, stdin or
`-e` code — since source carries no signature. Exit 1:

```text
$ kavun run --key app.key app.kvn
Error: app.kvn is source, and a key is set (--key): only a compiled file whose signature verifies runs
	hint: run source without a key: leave out --key
```

Under `$KAVUN_KEY_FILE` the hint reads `unset KAVUN_KEY_FILE`. Without a key every compiled file runs as given (a
signed one too: its signature is not checked).

CLI keys are for development and tests: they exercise the signed path locally. In production the application
compiles and signs itself, with a key that never leaves it ([embedding.md § Where the key lives](embedding.md#where-the-key-lives)).

## `kavun disasm`

```text
kavun disasm [flags] <file|->
```

Prints a program's bytecode: source compiled at the `-O` level given, or a compiled file as it is (the content
decides, as for `run`; under a key a compiled file is listed only when its signature verifies). Flags: `-O`,
`--key`, `--mount`, and `--no-hints` and `--color` for the error of a source that does not compile, as for `run`.

The listing is shaped like Python's `dis`: the main function, then each function of the bytecode's pool, each a
header — name, definition, parameters, locals, free variables, max stack — and one row per instruction: the source
line where it changes, `>>` on a jump target, the offset, the opcode, the operands it uses and, in parentheses,
what they refer to. For `square := func(x) { return x * x }` then `square(4)`:

```text
main sq.kvn
  globals 2, locals 0, max stack 2
    1        0 LOAD_STATIC_COMPILED_FUNCTION 0        (#0 square)
             1 STORE_GLOBAL                  0

    2        2 LOAD_GLOBAL                   0
             3 PUSH_INT                      4        (4)
             4 CALL_FUNCTION                 0, 1     (1 arg)
             5 POP
             6 SUSPEND

function #0 square sq.kvn:1:11 (x)
  params 1, locals 1, free 0, max stack 2
    1        0 LOAD_LOCAL                    0        (x)
             1 LOAD_LOCAL                    0        (x)
             2 BINARY_OP                     13       (*)
             3 RETURN                        1        (a value)
```

The text is for reading, not for parsing: it may change between releases, with the instruction set
([vm.md](vm.md)).

## `kavun doc`

```text
kavun doc [flags] <name>
kavun doc -k <word>…
```

Shows the entry of the language reference built into this `kavun` — the same text as [reference/](reference/) —
for a name:

| name | shows |
| --- | --- |
| `string`, `fin` | a type's page with every member, a module's page with every function and constant |
| `string.pad_start`, `fin.irr` | one member, or one module function or constant: `owner.name` |
| `fin.dated_rates.at` | a member of a module's type |
| `pad_start` | every entry of that name: each type's member, the builtin function, each module's function (types first, then builtins, then modules) |
| `type/string/pad_start` | the qualified name, as the reference's links write it: `type/<type>[/<member>]`, `builtin/<name>`, `builtins`, `module/<module>[/<name>]` |

Each entry is headed by its qualified name, and a link inside an entry is shown as the name to pass to `kavun doc`.
An unknown name is an error with the names it may be a misspelling of, exit 1:

```text
$ kavun doc pad_strat
Error: no entry "pad_strat" in the reference
	hint: did you mean pad_start?
```

`kavun doc -k <word>…` searches instead: every entry whose qualified name, summary line or foreign names — the names
other languages give the operation, from the hint tables — holds every word, ignoring case; one line per entry, a
foreign name that matched in parentheses. Nothing found: exit 1.

```text
$ kavun doc -k filter
type/array/keep_if (filter) — Keep only the elements that pass the test; see `remove_if`.
type/bytes/keep_if (filter) — Keep only the octets that pass the test; see `remove_if`.
type/dict/keep_if (filter) — Keep only the entries that pass the test; see `remove_if`.
type/runes/keep_if (filter) — Keep only the symbols that pass the test; see `remove_if`.
type/string/keep_if (filter) — Keep only the symbols that pass the test; see `remove_if`.
```

On a terminal with colour on (`--color`, auto meaning stdout a terminal — [Colour](#colour)) an entry is rendered
and wrapped to the terminal's width (80 columns when it is unknown): headings, emphasis, lists, block quotes, tables
drawn with box lines (a table too wide for the terminal is written as a list, one item per row), and code blocks
coloured by Kavun's own scanner — keywords, literals, comments — a code line wider than the terminal continued on a
line marked `↪`. The rendering uses the terminal's 16 basic colours and no background, so it follows the terminal's
theme, dark or light, and nothing is asked of the terminal. Piped, with colour off or with `--markdown`
it is written as Markdown (`kavun doc --markdown type/array/keep_if > keep_if.md`). There is no pager: pipe the
output into one (`kavun doc string | less -R`, with `--color always` to keep the rendering).

## Other commands

`kavun version` prints the version; `kavun help [command]` and `kavun <command> --help` (`-h`) print the help;
`kavun completion bash|zsh|fish|powershell` writes a shell completion script (`kavun completion <shell> --help`
says how to install it).

## Colour

Errors (and `kavun doc`'s rendering) use colour under `--color`:

- `auto`, the default: colour exactly when the stream written to is a terminal — stderr for errors of `run` and
  `check`, stdout for `test` and `doc` — `NO_COLOR` is unset or empty, and `TERM` is not `dumb`;
- `always`: colour whatever the stream and the environment (`NO_COLOR` included);
- `never`: plain text.

Removing the colour codes gives the plain text back, except that control characters are removed from the message,
the hint and the positions in colour output. Errors and `kavun doc` use the 16 basic ANSI colours.

## Diagnostics

With `--json`, a failure is written as a **diagnostic record**: one JSON object per line (JSON Lines), each
self-contained, with no header and no version field. `check` and `test` write records to stdout (`kavun` is its
only writer there); `run` writes them to stderr, since the script owns stdout. A command-line error (exit 2) is
still plain text.

```text
$ kavun run --json hello.kvn
{"severity":"error","phase":"run","kind":"invalid_method","message":"type string has no method uper","hint":"did you mean upper?","file":"hello.kvn","line":4,"col":15,"category":"runtime","fatal":false,"trace":[{"function":"hello","file":"hello.kvn","line":4,"col":15}]}
```

| field | present | meaning |
| --- | --- | --- |
| `severity` | always | `error` (`warning` is reserved; none is emitted) |
| `phase` | always | `load` (a compiled file refused before it runs), `parse`, `compile`, `run` or `test` |
| `kind` | always | a stable name of the situation: every parse error `syntax`; a compile error a kind per situation, shared with the runtime kinds where the situation is theirs (`undefined_variable`, `invalid_type`, …); a run error its runtime kind; a load refusal `untrusted`, `incompatible`, `not_bytecode` or `host_version_unset`; a test `check_failed` or `invalid_check` |
| `message` | always | what happened, without the kind and without advice |
| `hint` | when there is advice | what to write or do instead; never part of `message` |
| `file` | always | the file of the position as the program names it (`(-e)`, `(stdin)` for code and stdin); for a load refusal the file named on the command line |
| `line` | when there is a position | 1-based line |
| `col` | when known | 1-based character column; a compiled file keeps no source text, so its run positions have none |
| `end_line`, `end_col` | parse and compile | the position right after the span (exclusive): the offending token, the node |
| `category` | run, always | `runtime`, `user` (the script's `raise` / `error(...)`), `requirement` (`require`) or `system` |
| `fatal` | run, always | true when the error bypassed every `recover()` and stopped the VM |
| `trace` | run, when it has frames | the frames the error passed through, innermost first |
| `payload` | run, the script's own errors | the payload of a `raise`, `error(...)` or `require` as JSON, by `json.encode`'s rules; omitted when it does not encode |
| `want`, `got` | test, a failing check | the expected and the actual render (or kind); `got` omitted when a `// Error:` line raises nothing |

A trace frame is `{function, file, line, col, deferred}`: `function` always (the file stem for a script's main body,
`anonymous@file:line:col` for an anonymous function), the position fields when the frame has a position, `deferred`
true when the frame is a `defer` statement that ran the frame above it.

For `req.kvn`:

```go
f := func(x) {
	require(x >= 0, {reason: "negative", x: x})
}
f(-1)
```

```text
$ kavun run --json req.kvn
{"severity":"error","phase":"run","kind":"requirement","message":"{\"reason\": \"negative\", \"x\": -1}","file":"req.kvn","line":2,"col":9,"category":"requirement","fatal":false,"trace":[{"function":"f","file":"req.kvn","line":2,"col":9},{"function":"req","file":"req.kvn","line":4,"col":2}],"payload":{"reason":"negative","x":-1}}
```

The record changes by additions only — a new optional field, phase or kind; a consumer ignores what it does not
know. Anything else would be a new format with a name of its own. The Go type and the full schema are package
[`diag`](../diag/diag.go); a host converts its own errors with `kavun.Diagnose` and checks a script with
`Script.Check` ([embedding.md § Diagnostics](embedding.md#diagnostics)). The error kinds and their severities:
[language.md § Errors, severity, and category](language.md#errors-severity-and-category).
