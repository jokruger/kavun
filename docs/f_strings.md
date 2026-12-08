# F-Strings

Kavun supports f-strings — interpolated string literals that embed expressions and format them at compile-bound,
run-evaluated boundaries.

```go
name := "world"
n := 42
s := f"hello, {name}! n={n:5d}"  // "hello, world! n=   42"
```

For a runtime alternative — when the template comes from a config file, a translation catalog, user input, or is
chosen at run time among several — use the [`format(template, args)` builtin](format_function.md). It uses the same
`{...}` placeholder syntax and the same Format Mini-Language for `:fspec`.

An f-string is closer to a small function than to a string literal. The compiler parses the body, the embedded
expressions, and each format spec once, and lowers the whole thing into byte-code that, when executed, evaluates
the expressions in the current scope and assembles the final string.

Two consequences follow:

- The template — the literal text segments and the structure of `{...}` placeholders — is part of the source code and
  cannot be built or loaded at run time. Pieces of a `:fspec` _can_ however be supplied at run time via nested
  `{expr}` placeholders inside the spec (see _Dynamic format specs_ below).
- The variables and expressions inside `{...}` are resolved when the f-string is executed, not when it is compiled.

A pure-literal f-string (no `{...}`) is folded to a plain string constant.

## Syntax

```bnf
fstring   := 'f' '"' { fpart } '"'
fpart     := text_char
           | '{{' | '}}'                       ; literal '{' / '}'
           | '{' expr [ ':' fspec ] '}'
expr      := <any Kavun expression, with each '"' written '\\"'>
fspec     := { fspec_char | '{' expr '}' }     ; Format Mini-Language with optional one-level expr interpolation
text_char := <any rune except '"', '\\', '{', '}'>
           | '\\' <escape>                    ; standard string escape
```

An f-string starts with a lower-case `f` immediately before the opening `"` (no space). The literal `f` prefix is
required; there is no implicit prefix syntax.

The body is parsed once at **compile time**: literal segments are unescaped (the same escape set as for regular `"..."`
strings), each `{...}` is split into expression text and (optional) format spec, the expression is sub-parsed, and the
spec is parsed via the [Format Mini-Language](format_mini_language.md). Any error in any of these steps is reported as a
compile error with a source position.

At run time, each `{expr[:fspec]}` interpolation evaluates the expression and calls the value type's `Format` method
with the pre-parsed spec; the resulting fragments are concatenated in left-to-right order.

An f-string body may contain zero, one, or many `{...}` interpolations, mixed freely with literal text. There is no
fixed pattern. All of the following are valid:

```go
f""                       // empty string
f"hello"                  // pure literal -> a plain string constant
f"{x}"                    // single interpolation, no surrounding text
f"prefix {x}"             // leading literal
f"{x} suffix"             // trailing literal
f"{x}{y}"                 // adjacent interpolations, no separator
f"a={x} b={y} c={z}"      // many interpolations
f"<{a}{b}>{c}"            // any sequence
```

A pure-literal f-string compiles to a single string constant — no formatting opcode, no concatenation overhead.

### Escapes

Inside an f-string body:

- In the literal text, the standard string escape sequences are honored: `\n`, `\t`, `\r`, `\\`, `\"`, `\xHH`,
  `\uHHHH`, `\UHHHHHHHH`, octal `\NNN`. They have the same semantics as in regular `"..."` strings (so an octet
  escape rune `\udcNN` is refused there too: write the octet, `\xNN`).
- Inside `{...}` the expression is written **exactly as outside the f-string, except that `"` is written `\"`** (the
  f-string itself is a `"..."` token). `\"` is the only sequence undone before the expression is parsed; every
  other backslash sequence reaches the expression's own literals untouched and means there what it means anywhere
  else. A `"` inside an embedded string literal therefore cannot be written; spell it `\x22`, or move the
  expression to a variable.
- A literal `{` is written `{{`; a literal `}` is written `}}`.
- A bare `}` is a compile error.
- An f-string cannot span multiple physical lines (matches the rule for regular `"..."` strings; multi-line f-strings
  will be added later).

Examples:

```go
f"path = \"{p}\""        // path = "..."
f"set = {{1, 2, 3}}"     // set = {1, 2, 3}
f"newline -> {x}\n"      // ends with a real newline
f"{'\n':q}"              // '\n' — the rune literal '\n', as written outside
f"{b'\xff':q}"           // b'\xff'
f"{\"a\" + \"b\"}"        // ab — "a" + "b"
f"{\"a\\nb\"}"           // a\nb — "a\\nb": a backslash and an n, as outside
```

### Format specs

After the expression, an optional `:fspec` segment selects a per-type format spec from the
[Format Mini-Language](format_mini_language.md):

```go
f"{pi:.2f}"              // 3.14
f"{n:05d}"               // 00042
f"{n:>10,}"              // "     1,234"
f"{t:#date}"             // multi-character verb
```

A spec made entirely of literal text is parsed at **compile time** and any error in it (unknown verb, malformed grammar,
etc.) is reported as a compile error with a source position:

```go
f"{x:zzz}" // Parse Error: f-string format spec "zzz": fspec: trailing characters "zz" in "zzz"
```

### Dynamic format specs

Pieces of the format spec can also come from variables. Inside the spec, `{ expr }` interpolates an expression — exactly
like in the body of the f-string itself, but limited to **one level of nesting**:

```go
w := 10
p := 3
v := 3.14159
n := 42
f"{v:{w}.{p}f}"          // "     3.142"  (width=10, precision=3)
f"{v:>{w}.{p}f}"         // "     3.142"
f"{n:0{w}d}"             // "0000000042"  (zero-padded width-w integer)

align := ">"
fill  := "*"
f"{n:{fill}{align}{w}}"  // "********42"

spec := "05d"
f"{n:{spec}}"             // "00042"      (entire spec from a single variable)
```

Rules:

- A nested `{...}` placeholder inside the spec may contain any Kavun expression. Its value is converted to a string
  with the empty format spec (the same conversion `f"{x}"` performs) and concatenated into the runtime spec text.
- Only **one level** of nesting is allowed: a `{` inside an inner placeholder is a compile error
  (`f"{x:{{w}}}"` is rejected).
- An empty placeholder `{}` inside the spec is a compile error.
- The runtime spec string is then parsed via the [Format Mini-Language](format_mini_language.md). Errors at this stage
  (e.g. `bad = "zzz"; f"{1:{bad}}"`) are reported at **run time**, since the spec text is only known then.
- The VM caches each parsed runtime spec keyed by its textual form, so loops that build the same spec on every
  iteration only pay the parsing cost once.
- The literal escape sequences `{{` / `}}` inside the spec still mean "literal `{` / literal `}`".

Specs that contain no `{...}` placeholders continue to take the fast path: they are parsed once at compile time and
embedded directly into the bytecode constant pool — there is no runtime cost difference compared to earlier versions.

### Empty format spec

Three forms are conceptually distinct, two of them are identical in practice:

| Form       | Spec text passed to fspec.Parse | Notes                            |
| ---------- | ------------------------------- | -------------------------------- |
| `f"{x}"`   | `""`                            | "no spec"                        |
| `f"{x:}"`  | `""`                            | explicit empty — same as no spec |
| `f"{x:v}"` | `"v"`                           | explicit "default verb" verb     |

`fspec.Parse("")` returns the zero `FormatSpec`. Each value type's `Format` method decides what an empty spec means for
that type — for many types it is equivalent to the type's default rendering, but the f-string machinery does **not**
rewrite empty specs to `v` or to anything else.

### What can go inside `{...}`

The expression portion is a full Kavun expression — anything you can put on the right-hand side of `=` is allowed:
identifiers, arithmetic, function calls, method chains, record literals, conditional values, indexing, etc.

```go
f"{x + y}"                              // arithmetic
f"{users[i].name}"                      // selection
f"{ dict({a: 1, b: 2}).values() :v}"    // dict literal in expression
f"{if cond then \"yes\" else \"no\"}"   // conditional value
```

### Style: keep f-strings simple

While the expression slot accepts arbitrarily complex code — conditional values, embedded string
literals with escaped quotes (`\"...\"`), record/dict literals, multi-step method chains, and so on
— **doing so is discouraged**. Dense expressions inside `{...}` are hard to read at a glance, awkward
to diff and review, and mix two parsing contexts (the f-string body and the expression) which makes
errors harder to localize.

Recommended style:

- Compute non-trivial values, conditional values, and any expression containing `\"`, `{`, `}`, or a top-level
  `:` into a named variable on a preceding line, and interpolate the variable.
- Reserve `{...}` for plain identifiers, simple field/index access, simple arithmetic, and a format
  spec.

```go
cond := true

// Discouraged — works, but dense
dense := f"{if cond then \"yes\" else \"no\"} ({ dict({a: 1, b: 2}).values() :v})"

// Preferred — flat, readable, easy to debug
label  := if cond then "yes" else "no"
values := dict({a: 1, b: 2}).values()
msg    := f"{label} ({values:v})"
```

Treat the f-string as a presentation layer, not a place to compute. The parser supports the dense
forms so generated code and one-off snippets keep working, but production code should keep f-strings
clean and simple.
