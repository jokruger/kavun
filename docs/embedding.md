# Embedding Kavun In Go

The recommended embedding API is `kavun.Script`. It wraps parsing, compilation, bindings setup, and VM execution into a
higher-level workflow that is easier to integrate and maintain in Go applications.

For lower-level control over compilation and execution, direct use of the compiler and VM is still available; this
document focuses on the Script-first approach.

## Quick Start

The primary pattern: create a script, compile once, then run multiple times.

```go
package main

import (
	"fmt"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/vm"
)

func main() {
	src := []byte(`
fib := func(x) {
    if x < 2 {
        return x
    }
    return fib(x-1) + fib(x-2)
}
out = fib(10)
`)

	// Create and configure script
	script := kavun.NewScript(src, "out")

	// Create VM (the default limits)
	machine, err := vm.NewVM(vm.Limits{})
	if err != nil {
		panic(err)
	}

	// Compile once
	compiled, err := script.Compile()
	if err != nil {
		panic(err)
	}

	// Run repeatedly with the same compiled code
	for i := 0; i < 100; i++ {
		if err := compiled.Run(machine); err != nil {
			panic(err)
		}
	}

	out, err := compiled.Get("out")
	if err != nil {
		panic(err)
	}
	fmt.Println("result:", out.String())
}
```

## Inputs and Outputs

Setup input/output bindings before compilation:

```go
script := kavun.NewScript(src, "x", "y", "out")
compiled, err := script.Compile()
```

A binding is a global of the script that the host declares: the script reads it and assigns it (`out = …`, `?=`,
`+=`, …) without declaring it. Every other variable the script declares itself, with `:=` or a type name
(`any x`) — an assignment to a name neither the host nor the script declares is a compile error (`'total' is not
declared`, hint `declare it: total := …`). A value the host reads back with `Get` is therefore a binding; a variable
the script declares with `:=` is its own. A script declares a typed variable, parameter or result of a builtin type,
a module-owned type or a type the host registered, by its registered name (`money price = cost(order)`); the name is
resolved when the script compiles, so register your types before `Compile` ([extending_types.md § Extensibility for
embedder types](extending_types.md#extensibility-for-embedder-types)); so may the host declare a binding's type
([Typed bindings](#typed-bindings)).

A binding named like a builtin function (`min`, `len`, …; a `kavun.Eval`
parameter included) is refused:
`Compile` answers a `host` error, `binding "min" is the name of a builtin function`, with the hint `choose another
name` — a host value under a builtin's name would change every script that calls it, unseen by its author. A
script may define the name itself (`min := …`), where its reader sees it.

Before each run, set input values with `compiled.Set(...)`:

```go
if err := compiled.Set("x", core.IntValue(50)); err != nil {
    panic(err)
}
if err := compiled.Set("y", core.IntValue(7)); err != nil {
    panic(err)
}
if err := compiled.Run(machine); err != nil {
    panic(err)
}
```

After execution, retrieve output values with `Get`:

```go
out, err := compiled.Get("out")
if err != nil {
    panic(err)
}
sum, ok := out.AsInt()
if !ok {
    panic("out is " + out.TypeName() + ", not an int")
}
fmt.Println(sum)
```

**A function value belongs to its bytecode.** A script function read back with `Get` runs only on a VM holding the
bytecode it was compiled into — the VM its `Compiled` ran on, called with that VM's `VM.Call`. Its code reads its
constants and globals by position in that bytecode, and nothing checks where a function came from. Passing one to
another script (`Compiled.Set`, a binding, a global) or calling it with another VM's `Call` is **not supported and
strongly discouraged**: it reads the other bytecode's constants and globals in their place — a wrong value, a wrong
global written, or a fatal `internal` error.

`VM.Call` enters a script function as a script's call does: the count is checked, omitted optional arguments get
their defaults, and a typed parameter (`func(int n)`) checks its argument — a refused one answers the
`invalid_argument_type` error (`(f) argument n expects type int, got string`) without running the function, an
accepted one is converted (the slice the host passed is never written). A typed result is checked by the function's
`return`, so what `VM.Call` answers is of the declared type.

### Typed bindings

Each binding is written as a script declares a variable, without a value:

```go
script := kavun.NewScript(src, "int limit", "string | rune sep", "string ?region", "rows", "out")
```

- A bare name (`rows`) or `any rows` is **untyped**: it holds whatever the host or the script stores.
- A typed binding (`int limit`, `string | rune sep`, a registered host type) is checked as a typed variable is —
  by the same store rule: a value of a listed type is stored as is, one a listed type widens is stored converted
  (an int set into `float rate` holds `3.0`), anything else is refused with kind `invalid_type`,
  `(limit) expects type int, got string`. The script's own stores into it are checked the same way (a constant of
  the wrong type is a compile error, as is `string s = limit`), and the script reads it as holding its type.
- A typed binding is **required**: a run whose `limit` is unset is refused before the first instruction,
  `(limit) expects type int, got undefined`. With `?` on the name (`string ?region`) it may be unset, and the
  script may assign it with `?=`.

A typed binding is checked in exactly these places: by `Compiled.Set` (a refused value is answered as the
`*errs.Error`, kind `invalid_type`, and nothing is stored; an accepted one is stored converted), at the start of every
`Run`, and on every host `VM.Call` (one made outside a run) — the last two check the value the global holds, so a host
that drives the VM itself (`vm.VM.Reset(bytecode, globals)`, a global changed between calls) gets the same guarantee.
The script's own stores into it are checked by its compiled code.
`Compiled.BindingType(name)` answers the declared type as a message writes it: `int`, `string | rune`,
`string | undefined` for `string ?region`, `any` for an untyped binding, `""` for a name that is not a binding.

`Compile` refuses, as a `host` error before anything compiles, a binding that is neither a name nor such a
declaration (`binding "my-var": neither a name nor a typed declaration (int limit)`), an unknown type name
(`binding "intt limit": unknown type 'intt'`, hint `did you mean int?`), `?` with no type, a rest (`int ...xs`), a
value (`int limit = 1`, hint `write int limit`) and a name bound twice (`binding "limit" is declared twice`).
`kavun.Eval` binds names only: each key of its parameters is the name of an untyped binding.

### Converting Go values

`kavun.ValueOf(v)` converts a Go value into a `core.Value` (`kavun.MustValueOf` panics instead of returning the
error); `kavun.Eval` runs it on every parameter. It accepts exactly these Go types, recursing into containers, and
returns an error for any other:

| Go type | Kavun value |
|---|---|
| `nil` | `undefined` |
| `bool` | `bool` |
| `byte` (`uint8`) / `[]byte` | `byte` / `bytes` |
| `rune` (`int32`) / `[]rune` | `rune` / `runes` |
| `int`, `int64` | `int` |
| `float64` | `float` |
| `string` | `string` |
| `json.Number` | `int` or `float`, by `json.decode`'s rule (below) |
| `dec128.Dec128` | `decimal` |
| `time.Time` / `civil.Date` | `time` / `date` |
| `uuid.UUID` (standard library `uuid`) | `uuid` |
| `error` | `error` (kind `user`, message = `Error()`) |
| `[]string`, `[]any`, `[]core.Value` | `array` |
| `map[string]any`, `map[string]core.Value` | `record` |
| `core.NativeFunc` | `function` |
| `core.Value` | itself |

Other integer and float widths (`int8`, `uint`, `float32`, …) and pointers are not accepted: convert them first.

**Shared, not copied.** `[]byte`, `[]rune`, `[]core.Value` and `map[string]core.Value` are wrapped as they are: the
script's value shares the host's storage, so an index or field write and every `_in_place` member write into it. A
member that shortens the value (`remove_in_place`, `keep_if_in_place`, …) compacts it in that storage, so the host's
slice keeps its old length and holds leftover elements past the script's new one (cleared to `undefined` in a
`[]core.Value`). Pass a copy (`slices.Clone`, `maps.Clone`) to keep the host's data untouched; `[]string` and `[]any`
are always copied.

**Go functions.** A bare `core.NativeFunc` becomes a closure named `anonymous` that accepts any count (arity 0,
variadic — it renders `<builtin-closure:anonymous/0+>`): its body checks what it receives. To give a Go function a
name and a parameter list, build the closure yourself with a `core.Signature`; the call is then checked against it
before the body runs, exactly like a builtin's:

```go
var clampSig = core.MustSignature("(x, lo, hi)") // parsed once; a malformed template panics here

clamp := core.NewBuiltinClosureValue("clamp", clampSig, func(_ core.VM, args []core.Value) (core.Value, error) {
    var n [3]int64 // x, lo, hi: three arguments are guaranteed, their types are not
    for i, pos := range []string{"x", "lo", "hi"} { // the parameters' names: a refusal names the parameter
        v, err := core.IntArg("clamp", pos, args[i]) // the int parameter reader: answers an error, never a silent zero
        if err != nil {
            return core.Undefined, err
        }
        n[i] = v
    }
    return core.IntValue(min(max(n[0], n[1]), n[2])), nil
})
// clamp(1) in a script raises: wrong_num_arguments: (clamp) expected (x, lo, hi), got (int)
// clamp(true, 0, 9) answers 1: a bool is the int 0 / 1
// clamp(2.0, 0, 9) raises: invalid_argument_type: (clamp) argument x expects type int, got float
```

`core.IntArg`, `core.FloatArg`, `core.DecimalArg`, `core.DateArg`, `core.TimeArg`, `core.TextArg` (text) and
`core.OctetsArg` (data: bytes or text) read a parameter of that role
exactly as Kavun's own members and modules do — per type only: the role's own type and the types that widen into
it without loss, never text or a value-dependent conversion (see [stdlib.md § The parameter decides the
role](stdlib.md#the-parameter-decides-the-role)); a host function that uses them accepts and refuses what the
builtin ones do, with the same hints.

A template is the parameter list a script author would write: names, an optional group `[, x]`, a rest `...xs`, and
readings joined by ` | ` (see [conventions.md § Arity and templates](conventions.md#arity-and-templates)).
`core.ParseSignature(template)` returns the error instead of panicking; `core.SignatureOf(arity, variadic)` builds
the bare pair when only the count is known at run time (the error then states it: `(f) expected 2 arguments, got
(int)` — a count error lists the types of the arguments passed, never their values). A `core.Signature` keeps what the call check needs — the template, the arity and whether it is variadic;
the exact count set and the readings are package `signature`'s (`signature.Parse(sig.Template())`, then
`Accepts`/`Max`/`Readings`). A body whose template names an upper bound (`"(x[, y])"`) refuses more by returning
`core.ErrArgCount`.
A closure answers its pair to callback-taking members like any function: `xs.map(clamp)` is refused (it accepts
three arguments, not one), so a script adapts it with a lambda (`xs.map(x => clamp(x, 0, 9))`).

**JSON a host decoded itself.** `encoding/json` decodes every number to `float64` by default, which silently
changes integers above 2⁵³. Decode with `UseNumber()` instead and pass the result as is: each `json.Number` becomes
the value `json.decode` would answer for the same text — `int` without a fraction or exponent, `float` otherwise —
and one that does not fit (`9223372036854775808`, `1e999`) is an error, never a rounded float. Text that is not a
JSON number (`"0x10"`, `" 1"`, `"NaN"`) is an error too.

```go
dec := json.NewDecoder(body)
dec.UseNumber()
var payload map[string]any
if err := dec.Decode(&payload); err != nil {
    return err
}
v, err := kavun.ValueOf(payload) // {"id": 9007199254740993} -> id is the int 9007199254740993, exact
```

### Encoding values

`core.Value.EncodeBinary` / `DecodeBinary` — and `encoding/gob`, which goes through them — carry **data**. A
function (builtin, member, script function) or a module value means something only inside one application and its
configuration, so the codec refuses it on encode and on decode, alone or anywhere inside a container, with a
`binary_encoding` error naming where:

```text
binary_encoding: dict value at key "f": value type function does not support binary encoding
```

Code travels only in bytecode.

An enum's element — of a script's enum (`type status = enum { … }`, [reference/types/enum.md](reference/types/enum.md)),
of a builtin one such as `rounding` or of one a host registers — is refused the same way, every enum alike: an
element's position in its enum is internal, so stored bytes never depend on it, and an enum crosses the boundary
only as text, the element's name. Its name is the data —
`core.EnumElementName(v)` answers it (and `v.Interface()` answers it as a Go `string`); `core.EnumOf(v)` answers the
enum itself (`Name()`, `Names()`, `Elements()`). The name goes back into a script as text, which the script reads
with the enum's conversion, `status(name)`.

```go
out := compiled.MustGet("out") // a script ended with out = status.shipped
if name, ok := core.EnumElementName(out); ok {
    fmt.Println(name) // shipped
}
```

## Modules and Imports

### The module grant

A builtin module either only computes (`math`, `json`, `fin`, … — *pure*) or touches the world (`clock`,
`exec`, `fs`, `io`, `os`). By default a script may import **only the pure modules** (`core.PureModuleNames()`); anything
else must be granted. The grant is checked twice — by the compiler, and again by the VM that runs the bytecode —
so bytecode compiled elsewhere under a wider grant cannot run under a narrower one. The bytecode lists every builtin module its
code can import (`Bytecode.Imports`, collected by the compiler, source modules included); the VM checks
that list once, when the bytecode first meets it (`Reset`), and nothing is checked while the script runs. The list
is part of the bytecode, so the VM's check holds only for bytecode you trust — see "Bytecode" below:

```go
script.SetAllowedModules("math", "os") // compile-time gate: exactly these
compiled, err := script.Compile()

machine, err := vm.NewVM(vm.Limits{})
if err != nil {
    return err
}
if err := machine.SetAllowedModules("math", "os"); err != nil { // run-time gate: an unknown name is a host error
    return err
}
err = compiled.Run(machine)
```

`Script.AllowAllModules()` and `VM.AllowAllModules()` grant everything (the `kavun` CLI does both). A refusal at
compile time is a compile error (`module 'os' is not allowed to import`); in the VM, `Run` answers
`module_not_allowed` (`module 'os' is not allowed`) before the first instruction — none of the script runs, so it
cannot `recover()` the refusal, and an import the script would never reach still counts. The VM keeps its grant
across `Reset`. `kavun.Eval` runs with
the default grant. The **grant is the security boundary** for what a script may do to the host: grant world
modules only to scripts you trust with them.

A source module needs the grant of every world module it imports, directly or through another source module: a
script importing a module that imports `fs` is refused at compile time without the `fs` grant, and its bytecode lists
`fs` for the VM's check. Whether a source module reaches the world is decided by its imports alone. Initialising a
module never reaches it, whatever the grant ([language.md § Modules](language.md#modules)): a world module's function
called in a module's top-level code (qualified, or through a name bound directly to it) is a compile error, and any
other reached while a module initialises raises `module_not_allowed`, recoverable, naming the module and the
function. Only the functions of world modules (an embedder module registered not pure included) make that check.

The grant governs what a script's code may import. A value the host builds or obtains in Go and hands to the VM —
`Compiled.Set`, globals, `VM.Call` arguments, a builtin's result — is the host's own grant: a world module's
function passed in this way is callable whatever the VM's grant, and nothing checks it at call time.

### Standard streams

`VM.SetStdout(w)` and `VM.SetStdin(r)` set the streams the VM hands to modules that print or read (default
`os.Stdout` / `os.Stdin`); `VM.Stdout()` / `VM.Stdin()` answer them, also through the `core.VM` interface.

### Script arguments

`VM.SetArgs(args []string)` sets what `os.args()` answers, in the shape of Python's `sys.argv`: the script's name,
then its arguments (`machine.SetArgs([]string{"rules/vat", "2026"})`). They are never read from the process: a VM
whose host sets none answers `[]`, and so does `kavun.Eval`. The slice is copied, then applied at the next `Reset`
as `SetLimits` is, and kept for the runs after it; `VM.Args()` answers the arguments in effect, also through the
`core.VM` interface. `os.args()` belongs to the world module `os`, so a script reads them only when `os` is granted
at both gates (`Script.SetAllowedModules("os")` and `VM.SetAllowedModules("os")`).

### Your own builtin module

An embedder registers its own builtin modules beside the standard ones. A builtin module is a type; an
embedder's lives in the embedder range (type ids 192–255, shared with embedder types). Declare its
functions and constants through `core.NewModule`, each under a member id (a builtin name, or one you bind with
`member.Define`), and a builtin-function slot 0–127:

```go
const myModule = uint8(200)

const (
    memberDouble member.ID = 2100 // embedder member ids start at member.FirstUserDefined (2048)
    memberLabel  member.ID = 2101
)

func init() {
    core.SetHostVersion(1, 0) // required once you register types or modules: see "Bytecode" below
    member.Define(memberDouble, "double")
    member.Define(memberLabel, "label")
    err := core.NewModule(myModule, "mymod", true). // true: pure — granted by default
        PureFn(memberDouble, 0, "(int n)", func(_ core.VM, args []core.Value) (core.Value, error) {
            n, err := core.IntArg("mymod.double", "n", args[0]) // an int parameter, as Kavun's own read it
            if err != nil {
                return core.Undefined, err
            }
            return core.IntValue(2 * n), nil
        }).
        Returns(memberDouble, "int"). // the result declaration its FuncInfo answers
        Const(memberLabel, core.NewStringValue("mine")).
        Register()
    if err != nil {
        panic(err)
    }
}
```

The same registration can be generated: with `//kavun:module mymod id=myModule pure` beside the package's
`myModule` constant, a `//kavun:fn double slot=0 pure func(int n) int` on the function and a `//kavun:const string
label` on a package-level `var` holding the value, `go run github.com/jokruger/kavun/cmd/kavun-gen ./...` writes an
`init()` into `kavun_gen.go` that makes the `NewModule` … `Register` calls above. The embedder names `double` and
`label` are declared once with `//kavun:names` on a `map[member.ID]string` literal keyed by the `member.ID`
constants (they must be constants, as above: a generated table is indexed by them); the generated file binds them
with `member.Define` in a package-level variable initializer, which Go runs before any `init()` of the package. The
generated code does not call `core.SetHostVersion`: the embedder still calls it, in an `init()` of its own (beside a
type's `SetValueType`, say) or in `main` before the first script is compiled. The same run writes the module's
`kavun_reference.json`, which `cmd/kavun-docs` renders into reference pages
([conventions.md § Declaring native functions](conventions.md#declaring-native-functions-directives-and-kavun-gen)).

`PureFn` claims a function pure (the optimizer may fold its calls), `Fn` does not. The template is the count
check: a call is checked against it before the function runs (`(mymod.double) expected (n), got ()`), so
`args[0]` above is guaranteed; a function with an optional tail bounds it itself and refuses with
`core.ErrArgCount`. Every `import` of a module answers its one immutable value (`ModuleDef.Value()`, the same for
every import), `Type(typeID, name, descr)` registers a type the module owns (a handle or
record type its functions answer, in the embedder range like the module, under its full name, `mymod.handle`), and `Descr()` lets you amend the module
type's hooks before `Register`. `kavun.ModuleNames()` lists every registered module. The standard modules are built
the same way, one package each under `stdlib/` — `stdlib/fs` is a compact example of a module with an owned type.

### Registration: once, at init

What a host registers — types (`core.SetValueType`), modules (`ModuleBuilder.Register`), enums (`core.RegisterEnum`,
`core.RegisterEnumOf`), member names (`member.Define`) and the host version (`core.SetHostVersion`) — is
process-wide, and registered once, at init: in an `init()`, or in `main` before the first compile, decode or run.
The first compile (`Script.Compile`, `Eval`, `compiler.NewCompiler`), the first decode (`kavun.DecodeCompiled`,
`vm.Bytecode.Decode`, `vm.Inspect`) and the first run (`VM.Reset`, which every run goes through) seal the
configuration. A second registration of an id or a name — the same registration repeated included — is a `host`
error, and so is every registration after the seal; `member.Define` and `core.SetHostVersion` (set once too, the
same version repeated included), which answer no error, panic instead. Nothing is unregistered. Once sealed, the
registries are only read, so scripts compile, decode and run concurrently from any goroutine.

### Enums

A host declares an enum of its own with `core.RegisterEnum(name, identifiers...)` (or `core.MustRegisterEnum`,
which panics on a refusal), in an `init()` before the first script is compiled. It is a builtin enum, as Kavun's
`rounding` is ([language.md § Builtin enums](language.md#builtin-enums)): named globally in every script, in every
type position and in the four forms of an enum's name (`level.high`, `level(s)`, `for e in level`,
`array(level)`), its elements ordered by declaration. One descriptor exists per process, so an element is the same
value in every script, every VM and every decoded program:

```go
var Level *core.Enum

func init() {
    core.SetHostVersion(1, 0) // an enum is an extension: see "Bytecode" below
    Level = core.MustRegisterEnum("level", "low", "high")
}
```

**Elements in full.** Each element has an identifier (how a script writes it, `level.low`), a name (the text it
renders as — `string(e)`, f-strings, `format`, `json.encode`, `e.string()` — and the text `level(s)` converts
from) and a value (what `e.value()` answers). `RegisterEnum` names each element by its identifier and gives it no
value; `core.RegisterEnumOf(name, elems...)` (`core.MustRegisterEnumOf`) declares each with a
`core.EnumElementDecl{Identifier, Name, Value}`:

```go
var Tier = core.MustRegisterEnumOf("tier",
    core.EnumElementDecl{Identifier: "basic", Name: "Basic", Value: core.IntValue(1)},
    core.EnumElementDecl{Identifier: "gold", Name: "Gold plan", Value: core.NewRecordValue(map[string]core.Value{
        "quota": core.IntValue(100), "code": core.NewStringValue("G"),
    }, false)},
    core.EnumElementDecl{Identifier: "trial"}, // named "trial", no value
)
```

```go norun — a script of the host above
string(tier.gold)          // "Gold plan"
tier("Gold plan")          // tier.gold — the conversion reads names, never identifiers
tier.gold.value().quota    // 100
tier.trial.value()         // undefined
```

A name is any non-empty text (`""` stands for the identifier), unique among the enum's names — declared and
defaulted together, so `{Identifier: "a", Name: "b"}` beside an element `b` is refused. Kavun's own enums always use
the identifier as the name and keep everything else in the value; a host may declare names of its own (a display
name, a code a file stores). A value is constant data: `undefined`, a bool, a number, text, a date, a time, or an
array or a record of such values; a function, a dict, a host type or an enum element is refused. The enum keeps a
**deep copy** of each value, **frozen**: the value passed stays the host's own — neither frozen nor shared — and a
later change to it changes nothing a script sees. `e.value()` answers the one frozen copy; a script that needs a
mutable one writes `copy(e.value())`. A Go host reads an element with `core.EnumElementName(v)` (its name) and
`core.EnumOf(v)` (the enum: `Identifier(i)`, `ElementName(i)`, `Value(i)`, `Identifiers()`, `Names()`,
`Elements()`).

The name must be free — no type, module-owned type, other enum, builtin function (`len`, `keys`, …) or module (`fin`,
`json`, an embedder's) has it, and it is not `type` (a module or builtin registered after the enum refuses its name
in turn); the identifiers are distinct lowercase snake_case names, not `_`. A native reads a parameter of the enum
with `core.EnumOf(v)` (the enum, by identity: `e == Level`) and `core.EnumElementName(v)`, refusing anything else
with `errs.NewParameterTypeError(fn, param, "level", core.DeclaredTypeName(v))`, and declares the parameter `level`
in its `//kavun:fn` / `//kavun:member` header. `core.LookupEnum(name)` answers a registered enum,
`core.RegisteredEnums()` all of them. An enum is registered once, at init, as everything a host registers is
([§ Registration: once, at init](#registration-once-at-init)).

The same registration can be generated: `//kavun:enum level low high`, ending the doc comment of a package-level
`var Level *core.Enum` with no value, makes `kavun-gen` write the `MustRegisterEnum` call into the package's
`kavun_gen.go` and a reference page for the type, its elements listed
([conventions.md § Declaring native functions](conventions.md#declaring-native-functions-directives-and-kavun-gen)).
`//kavun:enum level values=levelValues low high` gives the elements values: `levelValues` is a package-level
`[]core.Value` with one value per element in declaration order (`core.Undefined` for none), and the generated call is
`core.MustRegisterEnumValues("level", levelValues, "low", "high")`. An enum with names distinct from its identifiers
is registered by hand, with `RegisterEnumOf`.

An enum that belongs to a module is named by it: `mymod.shade`, one dot, the part before it a module's name (no
type's or builtin function's), neither part a builtin type's name or reserved, the part after it no function the
module exports — `Register` refuses a module exporting a function of its enum's name. The module is the embedder's
own: an enum under a builtin module (`calendar.x`, `fin.x`) is refused whatever registers first, since it would read
as the module's own. An undotted enum and another enum's module part exclude each other the same way (`mymod`
beside `mymod.shade`). Scripts write the name as it is in a type position and reach the elements
through the module (`m := import("mymod"); m.shade.dark`, [language.md § Module enums](language.md#module-enums)); a
module enum is registered before its module, so `//kavun:enum mymod.shade light dark` goes in the module's package,
where `kavun-gen` checks that the module is declared, and the module's reference page lists it under `## Enums`.
A native reads a parameter of the enum with `core.EnumArg(fn, param, Shade, v)`, which answers the element's index
and refuses anything else with the typed-parameter error, its hint writing the element when the value is the
element's name as text.

Bytecode carries a registered enum by its name and its identifiers, never its names or values: decoding resolves
the name to this process's descriptor, so a decoded program sees the names and values of this process's
registration. A blob naming an enum the process does not register, or registers with other identifiers, is refused
with `vm.ErrIncompatible` (wrapping `core.ErrUnknownEnum`). Removing an enum or changing its identifiers is a host
**major** bump; adding one, a minor; a changed name or value changes what scripts see — `tier(s)` reads the new
names, `e.value()` answers the new value — so bump as that change deserves.

### Checking your doc examples

The fenced ```` ```go ```` examples of your `//kavun:` doc comments are tests, as Kavun's own are
([conventions.md § Examples are tests](conventions.md#examples-are-tests)): `expr // => <render>` claims the
value's `format()` spelling, `stmt // Error: <kind>` claims a raise of that kind, and a block fenced
```` ```go norun ```` is not run. Package `github.com/jokruger/kavun/reference/examples` runs them from the
`kavun_reference.json` that `kavun-gen` writes. `examples.All(ref)` lists every example block of a reference (with
its owner and source file, `norun` blocks included); `examples.Runner{}.Run(ex)` runs one as a standalone script
and answers a `Result`: one `Check` per `// =>` / `// Error:` line evaluated (`OK`, `Want`, `Got`) and every
`Problem` that is not a check's verdict (a compile error, an unexpected raise, a misplaced check comment), each at
the example's file:line. `Run` answers an empty `Result` for a `norun` block.

A declared function (`//kavun:fn double slot=0 pure func(int n) int`) also has its result type checked: a `// =>`
line whose expression calls the documented function — `m.double(4)` on the module for a module function,
`x.name(…)` on a receiver of the member's type for a member — gets a second `Check`, of kind
`examples.LineResultType`, whose value must be of the declared result type (`Want` is the declaration as written,
`Got` the value's type). Your own type names resolve through the registry your packages fill when they register
their types, so the test must import them; a name the program has not registered is a `Problem`.
`Example.Callable` is the declaration a block documents (with `Example.Type` a member's type and `Example.Module`
a module function's module), nil for the doc of a type, a module or a constant. `examples.ResultHolds(callable,
value)` is the rule itself, for a test that checks your natives' results beyond their examples.

A `Runner`'s zero value runs each example as `kavun test` runs a file ([cli.md § kavun test](cli.md#kavun-test)):
every module granted, an empty standard input, the output discarded — and within a 10-second timeout, which
`kavun test` does not set (`Timeout: -1`). Its hooks run the examples the way your program runs scripts:
`Script func(*kavun.Script)` configures the script (a grant, an optimization level; it replaces the default
`AllowAllModules()`; the runner owns the source and the bindings, so the hook must not call `SetSource`,
`SetBindings` or `AddBindings`, and host values cannot be bound), `VM func() *vm.VM` answers a fresh VM per example (its grant and streams are then yours to
set), `Timeout` bounds one run. `Run` never changes the working directory: an example of a world module (`fs`,
`exec`) works in the caller's, so set a scratch one first. Run the examples from a test of a package that imports
the packages registering your types and modules (blank imports are enough):

```go
import (
    "testing"

    "github.com/jokruger/kavun/reference"
    "github.com/jokruger/kavun/reference/examples"

    _ "example.com/myapp/mymod" // registers the module whose examples run
)

func TestDocExamples(t *testing.T) {
    ref, err := reference.ReadFile(reference.FileName) // the kavun_reference.json beside this test
    if err != nil {
        t.Fatal(err)
    }
    t.Chdir(t.TempDir()) // a world-module example touches only a scratch directory
    for _, ex := range examples.All(ref) {
        if ex.Block.NoRun {
            continue
        }
        res := examples.Runner{}.Run(ex)
        for _, p := range res.Problems {
            t.Error(p) // file:line: message
        }
        for _, c := range res.Checks {
            if !c.OK {
                t.Error(c) // file:line: `code`, expected and actual
            }
        }
    }
}
```

### What the host sees of a module

A module is a namespace, not a value ([language.md § Modules](language.md#modules)), on both sides of the host
boundary. A module name (`m := import("x")`) is no binding, so `Compiled.Get` never answers a module, and a script
never passes one to a host function or returns one; it passes what a module exports as a record, `m@("a", "b")`.
A host cannot hand a module to a script either: `Compiled.Set`, the bindings `Run` checks before the first
instruction, the arguments of `VM.Call` and `kavun.ValueOf` (a module alone, or an element of the `[]core.Value` /
`map[string]core.Value` it takes as they are) refuse a module value with a `host` error (fatal, category `system`),
`(Compiled.Set) module math is no value: a script imports a module itself; pass what it exports as a record`. A
script imports the modules it needs; a host decides which it may import (the module grant, below). The values a
host builds are not searched for a module nested deeper in a container: a module placed there is unsupported, and
a script that reaches one finds it has no truth value (an `invalid_value` raise).

### Source modules

A source module — a library written in Kavun — comes from a **mount**: a prefix and a read-only `fs.FS` the host
gives the script with `MountModules(prefix, fsys)`. Nothing else is read: a script compiled with no mount imports
builtin modules only.

```go
// in memory
script.MountModules("", fstest.MapFS{
    "helpers.kvn":   {Data: []byte(`export add := func(a, b) { return a + b }`)},
    "rules/vat.kvn": {Data: []byte(`export rate := 0.2d`)},
})

// a directory on disk, contained
root, err := os.OpenRoot("scripts/lib")
if err != nil { /* … */ }
defer root.Close() // after Compile: the bytecode holds the modules' code
script.MountModules("", root.FS())

// a vendored library under a prefix, from files compiled into the host binary
//go:embed fin_rules
var finRules embed.FS
sub, _ := fs.Sub(finRules, "fin_rules")
script.MountModules("vendor/fin_rules", sub) // import("vendor/fin_rules/vat") reads vat.kvn from sub
```

**A module is named by its path from the mount root, without the extension**: `import("rules/vat")` reads
`rules/vat.kvn` from the mount at `""` (the root), or `vat.kvn` from a mount at `rules`. The name is the same from
anywhere — the main script or a module in any directory — so there are no relative names: `./x`, `../x`, an absolute
path, an empty path element (`a//b`), a `\` or `:` and the extension written out (`import("vat.kvn")`) are compile
errors at the import, with a hint where the name meant resolves (`write import("vat")`). Every element of the name
must be a directory entry under exactly that name: on a file system that finds a file whatever its case or Unicode
normalisation (macOS, Windows), `import("Rules/Vat")` does not reach `rules/vat.kvn` — it is `module 'Rules/Vat' not
found`. That path is the module's identity: one
module however many imports reach it, and the name in its messages (`module 'rules/vat' has no member 'rat'`), its
functions (`rules/vat.area`) and its trace lines (`at rules/vat.kvn:3:5 in rules/vat.area`). A module is its name,
not its file: a symbolic link inside a mount (`link.kvn -> vat.kvn`) is another name, so `import("link")` is a second
module — initialised on its own, with enums of its own, unequal to the other's.

**Mounts may nest.** A mount covers the names under its prefix — the root covers every name, `rules` covers
`rules/vat` but not `rulesets/x` — and a name is read from the covering mount with the **longest** prefix, which owns
that subtree: a name it does not hold is `module 'rules/x' not found`, even when a shorter covering mount (the root)
has a file `rules/x.kvn`. A name the owning mount holds and another covering mount holds too is a compile error at
its import (`module 'rules/vat' is ambiguous: the mounts "rules" and "" (the root) both hold rules/vat.kvn`), never
one silently shadowing the other. The same prefix mounted
twice, an invalid prefix (`.`, `/x`, `x/`, `../x`, a `\` or `:`; `""` is the root) and a nil file system are errors from
`MountModules` itself.

**A builtin module's name stays the builtin's.** A name that names a builtin module and that a covering mount holds
too — `math.kvn` at the root — makes `import("math")` a compile error (`module name 'math' is ambiguous: a builtin
module and the source module math.kvn`, hint: rename the file). A builtin module added in a later release therefore
breaks such an import loudly instead of replacing the source module, or being replaced by it. A name only a builtin
module has never depends on the mounts.

**One extension.** Module files end in `.kvn`; `SetModuleFileExt(".rules")` replaces it, so one name maps to exactly
one file (a `.kvn` file is then not a module). The extension is a `.` and one or more ASCII letters, digits, `_` or
`-`.

**Containment is the file system's.** `os.OpenRoot(dir).FS()` keeps every read inside `dir`: a symbolic link
leading out of it is refused (`module 'x' cannot be read: … path escapes from parent`). `os.DirFS(dir)` refuses
`..` and absolute names too, but follows a symbolic link out of the directory — mount an `os.Root` for a directory
someone else writes to. A mount is read while the script compiles, never later: the modules' code is compiled into
the bytecode, so a `Compiled` (and its encoded form) runs without the mounts, and the root may be closed after
`Compile`. The `Compiler` has the same two methods (`compiler.Compiler.MountModules`, `SetModuleFileExt`) for a host
that drives it directly.

A source module initialises at most once per run: the first import runs its top-level code, and every later import
— by the main script or another module — answers the same module. Every run initialises afresh (`VM.Reset`, which
`Compiled.Run` calls), so a reused `Compiled` or VM shares nothing between runs through a module; an initialisation
that raised is not kept, and the next import runs it again. A module holds nothing that changes: when its top-level
code ends, every value its scope reaches is frozen, and so is every variable its closures captured.

## Bytecode: persisting, signing, compatibility

A compiled script can be stored and run later: `compiled.Encode(w, signer)` writes its code and its bindings — names
and declared types — (not the values bound to them), and `kavun.DecodeCompiled(r, signer)` answers a `*Compiled` whose
bindings start undefined — `Set`, `Run`, `Get` as usual, a typed binding checked as before the round trip. It also reads a file `kavun build` compiled (which has no bindings).
Underneath are `(*vm.Bytecode).Encode` / `Decode`, with the same arguments (the envelope and the order of the
checks: `docs/vm.md` § Bytecode format).

**A loaded bytecode is trusted or refused — there is no verifier.** Decode does not inspect the code — it refuses
only what it cannot decode without panicking, and never panics on any input: bytecode
our compiler produced is valid by construction. Bytecode anybody else produced or changed is not held to anything:
it can import any registered module whatever the VM's grant, and malformed code can stop the run (Go stays
memory-safe and `Run` contains the failure as a fatal `internal` error — the host survives, the script does not).
There are deliberately no partial checks: a verifier that catches some forgeries would only make unsigned bytecode
look safer than it is. So:

- **Take source, not bytecode, from a party you do not trust**, and compile it under your own grant.
- **Set a key to know a blob is yours.** Without a signer, every blob is trusted as given. With one, `Encode`
  tags what it writes and `Decode` refuses a blob that is unsigned, changed by a single bit, or signed with
  another key (`vm.ErrUntrusted`). Nothing built into the engine can do this for you: the engine is open source,
  so a key compiled into it is public — the key must be your application's, and private to it.

```go
signer := vm.HMACSigner(key) // HMAC-SHA256; key: at least vm.MinHMACKeyLen (32) random bytes, kept secret
if err := compiled.Encode(w, signer); err != nil {
    return err
}

// ... later, possibly in another process of the same application
loaded, err := kavun.DecodeCompiled(r, signer)
if errors.Is(err, vm.ErrUntrusted) {
    return err // not ours, or changed since
}
if err != nil {
    return err // vm.ErrIncompatible: recompile from source; vm.ErrNotBytecode: not a compiled script
}
loaded.MustSet("x", core.IntValue(50))
err = loaded.Run(machine)
```

### Where the key lives

The signature answers one question — *did this application compile this blob?* — so it is only as good as the
key's secrecy. HMAC signs and verifies with the same key: whoever holds it can produce code your application will
run under its grant. Pick the shape by where code is compiled and where it runs:

| shape | signer | why |
| --- | --- | --- |
| compile and run in one process, nothing stored | none | the blob never leaves memory: it is your compiler's output by construction |
| a service compiles, stores, and runs later | HMAC, key only in the service | storage is outside the trust boundary; the key is not |
| built in one place, run in many (shipped apps) | asymmetric, private key at build only | a key inside a shipped binary can be extracted |
| development and tests (`kavun build --key`, [cli.md § Keys and signing](cli.md#keys-and-signing)) | HMAC, dev key | exercises the signed path; never a production key |

**The service is the only compiler — the production shape.** Clients and authors send source; the service compiles
it under its own grant, signs it, and stores it. Between compile and run the bytecode sits in a database, a cache or
object storage, or moves between replicas — places other people and systems can write to. The signature makes write
access to them worth nothing: a changed row is refused, not run. The key lives in the service's secret store (KMS,
vault), is loaded at startup, and never reaches a client, a repository or a developer machine.

```go
// saveRule compiles an author's source under the service's grant, signs it, and stores both.
func saveRule(ctx context.Context, db *sql.DB, signer vm.Signer, id string, src []byte) error {
    compiled, err := kavun.NewScript(src, "input", "decision").Compile()
    if err != nil {
        return err // the author's mistake: report it, store nothing
    }
    var code bytes.Buffer
    if err := compiled.Encode(&code, signer); err != nil {
        return err
    }
    _, err = db.ExecContext(ctx, `UPDATE rules SET source = $2, bytecode = $3 WHERE id = $1`, id, src, code.Bytes())
    return err
}

// loadRule answers a stored rule ready to run, or refuses one that was changed outside the service.
func loadRule(ctx context.Context, db *sql.DB, signer vm.Signer, id string) (*kavun.Compiled, error) {
    var src, code []byte
    err := db.QueryRowContext(ctx, `SELECT source, bytecode FROM rules WHERE id = $1`, id).Scan(&src, &code)
    if err != nil {
        return nil, err
    }
    compiled, err := kavun.DecodeCompiled(bytes.NewReader(code), signer)
    switch {
    case errors.Is(err, vm.ErrUntrusted):
        return nil, err // not compiled by this service, or changed since: alert, never run it
    case errors.Is(err, vm.ErrIncompatible):
        return kavun.NewScript(src, "input", "decision").Compile() // the engine or host moved on: recompile (and re-save)
    }
    return compiled, err
}
```

Recompiling holds the stored source to your grant, but the source is only as trustworthy as the database it came
from; if that matters, authenticate it too (an HMAC over it with the same key), or keep it where only the service
writes.

**Code built in one place and run in many.** When the runners are outside your control — a desktop or mobile app,
an on-premise install — any key they hold can be extracted, so a shared HMAC key proves nothing there. Bring an
asymmetric `vm.Signer`: the build holds the private key, the runners only the public one, so they can check that
code is yours but cannot produce any. Key custody, rotation and a key id (it can travel inside the tag) are the
signer's business:

```go
type ed25519Signer struct {
    priv ed25519.PrivateKey // nil where code only runs
    pub  ed25519.PublicKey
}

func (s ed25519Signer) Sign(data []byte) ([]byte, error) {
    if s.priv == nil {
        return nil, errors.New("this process cannot sign bytecode")
    }
    return ed25519.Sign(s.priv, data), nil
}

func (s ed25519Signer) Verify(data, tag []byte) error {
    if !ed25519.Verify(s.pub, data, tag) {
        return errors.New("signature mismatch")
    }
    return nil
}
```

### Compatibility

**Versions tell whether a trusted blob still means the same thing.** Every blob carries two: the engine's
(`vm.CoreVersion()`) and yours (`core.SetHostVersion(major, minor)`). `Decode` runs a blob iff, for each, the
major is equal and the blob's minor is not above the running one; otherwise `vm.ErrIncompatible` — recompile from
source. Your version is **mandatory once you register types, modules or enums** (`Encode` and `Decode` refuse with
`vm.ErrHostVersionUnset` until it is set), and keeping it right is your duty — a stale version is undetectable:

- bump the **minor** when you add — a type, a module, an enum, a function in a free slot, a wider default grant;
- bump the **major** when something that exists changes meaning — you move `myFunc` from slot 3 to slot 4, and
  put `otherFunc` in slot 3: old bytecode calling slot 3 would now call `otherFunc`;
- a behaviour fix bumps nothing.

A blob whose host version is `0.0` was produced with no extensions registered and references only the engine, so
every application accepts it.

## Handling errors

A run ends in one of three ways: `nil`, the context's error, or a `*kavun.RuntimeError`. Compile errors are a
separate type and come from `Script.Compile`, never from a run.

```go
type RuntimeError struct {
    Kind     string              // "division_by_zero", "conversion", "user", … or "" if the failure carried no kind
    Category errs.Category      // runtime (builtin/member/module), user (raise), requirement (require), system (VM)
    Fatal    bool                // bypassed every recover(); the VM was stopped
    Message  string              // human-readable detail, without the kind prefix
    Payload  core.Value          // the error value's payload — a string for runtime errors,
                                 // whatever the script passed for raise(x)
    Trace    []TraceFrame        // frames the error passed through (callbacks, deferred calls included), innermost first
}

func (e *RuntimeError) Hint() string // advice for the script's author, or "" — see § Hints below

type TraceFrame struct {
    Pos      ast.SourceFilePos // where in the frame's function: the raise, the outgoing call, or the defer statement
    Function string            // that function's display name; the main body is named by its file stem
    Deferred bool              // Pos is a defer statement whose deferred call is the frame above
}
```

Branch on the struct, never on the text:

```go
if err := compiled.Run(machine); err != nil {
    var re *kavun.RuntimeError
    switch {
    case errors.As(err, &re):
        if re.Fatal {
            log.Printf("script stopped: %s: %s at %s", re.Kind, re.Message, re.Trace[0].Pos)
            break
        }
        // A recoverable error simply means the script did not handle it.
        log.Printf("script failed: %s: %s", re.Kind, re.Message)
        if h := re.Hint(); h != "" {
            log.Printf("hint: %s", h) // advice for the script's author, e.g. "did you mean upper?"
        }
    default:
        // context cancellation, or a host-side problem
        log.Printf("run failed: %v", err)
    }
}
```

`re.Hint()` answers advice for the script's author — what to write instead, such as `did you mean upper?` for
`"abc".uper()` — or `""` when the error has none. [Hints](#hints) below has the whole picture.

`Error()` renders `Runtime Error: <kind>: <message>` plus one `\n\tat file:line:col in <function>` line per frame,
innermost first — for a script function called with too few arguments, `Runtime Error: wrong_num_arguments: (f)
expected (a, b), got (int)` (`Kind` `wrong_num_arguments`, `Message` the part after it). A script function is
named by its static path (`f`, `rules.check`, `math_utils.square` for a module's export), an anonymous one by where it
is defined (`anonymous@q.kvn:3:9`) — [language.md § Functions and lambdas](language.md#functions-and-lambdas); the
script's main body by its file stem (`q` for `q.kvn`, `(main)` for a `Script` or `Eval` source). The `at
file:line:col` prefix of each line is stable; a parser that reads only the position stops at the space after it.

A column is a 1-based character column: every character (a valid UTF-8 sequence, or an undecodable octet) before
the position on its line counts one, so `s := "ééé"; x := y` places `y` at `1:18`. It is counted from the source
text when the position is reported, so it is known only while the source is: a program compiled from source in this
process reports `file:line:col`, while a program decoded from bytecode (`kavun.DecodeCompiled`) keeps no source
and reports `file:line` — `TraceFrame.Pos.Column` is then `0`. Parse and compile errors (`parser.Error.Pos`,
`compiler.CompilerError`) always have the source, so their columns are character columns too.

A callback's frames (a member such as `map` calling a script function) and a deferred call's frames are listed
even though they are gone by the time the error leaves the script. The line of a deferred call is its `defer`
statement in the owning function, marked ` (deferred)` — for every error and every kind of callable, a wrong
count raised before the deferred call starts included (`defer len()`). For `h := func() { defer f(1) }` on line 2,
with `f := func(a, b) { … }`:

```text
Runtime Error: wrong_num_arguments: (f) expected (a, b), got (int)
	at q.kvn:2:15 in h (deferred)
	at q.kvn:3:2 in q
```

An error a deferred call raises in place of the one in flight carries its own trace: the frames the earlier error
was unwinding are not part of it. The sentinel comparisons keep working through `Unwrap`:

```go
errors.Is(err, errs.ErrStackOverflow)   // true for a stack overflow
errs.AsError(err)                        // the underlying *errs.Error
errs.IsCritical(err)                     // same answer as re.Fatal
```

### Parse and compile errors

An error found before the program runs has a kind too, a stable name like a runtime kind's. Every parse error
(`*parser.Error`) is `syntax` (`pe.Kind()`). A compile error (`*compiler.CompilerError`) has `Kind`, naming its
situation: where that situation is a runtime kind's, the kind is the runtime one — `undefined_variable` (a name no
scope declares, read or assigned), `unpack_count`, `invalid_type` / `invalid_value` (a constant a typed slot refuses,
`string s = 1`, `byte b = 300`; a `module` declaration whose value is no import), `module_not_found`, `module_not_allowed`, `invalid_unpack_type`, `wrong_num_arguments`,
`not_callable`, `not_assignable` (a write into a part of a module's value or of an enum element), `not_implemented`, `invalid_binary_operator`, `io` (a module file that cannot be
read), `internal` (a compiler invariant broken: a defect) — and otherwise one of these:

| kind | the compile error says |
| --- | --- |
| `duplicate_name` | a name declared twice where one declaration is allowed: one block, one parameter list, one destructuring list, one enum, one module's exports |
| `invalid_name` | a name a declaration may not take: a type name, `_`, `var`, a module's name, an empty element name |
| `unknown_type` | a type name no scope declares, or a type a module does not export |
| `unknown_member` | a name a module does not export, or an element an enum does not have |
| `invalid_type_expression` | a type expression that says what none may: a type written twice, `any` with another type, `undefined` listed, `?` inside it, an alias naming itself |
| `not_a_value` | a type name, a type alias, an enum type or a module name used where a value is needed |
| `invalid_assignment_target` | the left side is nothing an assignment can write: not rooted at a variable, no plain name in a destructuring list, a soft slot, a misplaced rest, a builtin's or a module's name, a module's variable from inside a function |
| `invalid_assignment_operator` | the operator does not apply to its target: `:=` with a selector or a key list, a compound operator in a destructuring, `?=` on a slot that always holds a value |
| `assignment_mismatch` | the number of names on the left does not match the number of values on the right |
| `missing_value` | a declaration that needs a value is written without one: a typed variable declared bare (`int x`), an element of a typed enum without a value |
| `result_count` | a `return`, or the end of a body, answers a number of values the result declaration does not take: too many, too few, or none (a bare `return`, an empty body) where it declares one |
| `forward_reference` | a parameter's default or a result's value reads a slot not set when it runs |
| `misplaced` | a statement or an expression where the language does not allow it: `break` / `continue` outside a loop, `return` outside a function or at a module's top level, `export` below the top level, `defer` of no call, a placeholder inside a range |
| `invalid_export` | an export of something a module cannot export: a value, a builtin, a module name |
| `invalid_enum` | an enum declaration the language refuses: no element, a value that is no constant |
| `impossible_comparison` | `==`, `!=` or `is` between static types whose values can never match, `<` `<=` `>` `>=` between static types with no order |
| `module_world_effect` | a module's top level calls a function with world effects |
| `module_ambiguous` | an import name two sources hold: two mounts, or a builtin module and a source module |
| `cyclic_import` | a module imports itself, directly or through others |
| `limit_exceeded` | a fixed limit of the bytecode format passed: arguments of a call, parameters, results, captured variables, names in one assignment, items of a key list, enum elements, source modules, exported names |

`errs.Kinds()` lists every kind the engine reports, each with the phases it is reported in (`errs.PhaseParse`,
`PhaseCompile`, `PhaseRun`, `PhaseLoad`) and, for a run kind, its severity and category; `errs.LookupKind(name)`
answers one. The load kinds name the refusals of `vm.Bytecode.Decode` / `kavun.DecodeCompiled`, one per sentinel:
`untrusted` (`vm.ErrUntrusted`), `incompatible` (`vm.ErrIncompatible`), `not_bytecode` (`vm.ErrNotBytecode`),
`host_version_unset` (`vm.ErrHostVersionUnset`).

Both errors span what they are about. `pe.Pos` / `pe.End` are the start of the offending token and the position
right after it (`End == Pos` at the end of the file or between tokens); `ce.Pos()` / `ce.End()` the start of the
node and the position right after it. Each is an `ast.SourceFilePos`: the byte `Offset`, the `Line` and the character
`Column`.

### Hints

An error says what happened; its **hint**, when it has one, says what to write instead — `use keep_if` for
`xs.filter(f)`, `did you mean total?` for a misspelled variable, `write for cond { … }` for a `while` loop. A hint is
advice for the author of the script: something to put in a log line, an editor or a reply to whoever wrote the
script. It is not data for a program: branch on `Kind` (the stable tag) and read `Payload`; a hint's text is for a
person to read, and nothing should parse it or branch on it.

- **Runtime errors.** `RuntimeError.Hint()` runs the error's hint when asked, each time it is called, and answers
  `""` when the error has none — or when computing it fails: it never panics and never answers an error. Nothing is
  computed for a run that does not ask.
- **Never in the text.** `Error()`, `Message` and `Payload` never contain the hint, so a host that does not call
  `Hint()` sees exactly the error it always sees.
- **Kept through recovery.** An error a script recovers and raises again (`raise(e)`, `error(e)`) keeps its hint
  for the host.
- **Not for scripts.** A script cannot read a hint: a recovered error has no hint member (`e.hint()` raises
  `invalid_method`), and the hint takes no part in equality or in the value codec.
- **Compile and parse errors** carry theirs as a field, `Hint string`, computed when the error is made:
  `*compiler.CompilerError` for an error found while compiling (an unresolved name, an assignment to a name no scope
  declares, a destructuring count, a module that is not granted), `*parser.Error` for a syntax error. `Script.Compile` answers a parse failure as a
  `parser.ErrorList`; `errors.As` with a `*parser.Error` target reaches its first error.

A complete program, reporting each failure with its hint:

```go
package main

import (
	"errors"
	"fmt"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// run compiles and runs src, and reports a failure as a log line would.
func run(src string) {
	compiled, err := kavun.NewScript([]byte(src)).Compile()
	if err != nil {
		report(err)
		return
	}
	machine, err := vm.NewVM(vm.Limits{})
	if err != nil {
		report(err)
		return
	}
	if err := compiled.Run(machine); err != nil {
		report(err)
	}
}

func report(err error) {
	var re *kavun.RuntimeError
	var ce *compiler.CompilerError
	var pe *parser.Error
	switch {
	case errors.As(err, &re):
		fmt.Printf("kind: %s\nmessage: %s\nhint: %s\n", re.Kind, re.Message, re.Hint())
	case errors.As(err, &ce):
		fmt.Printf("compile error: %v\nhint: %s\n", ce.Err, ce.Hint)
	case errors.As(err, &pe):
		fmt.Printf("parse error: %s\nhint: %s\n", pe.Msg, pe.Hint)
	default:
		fmt.Printf("error: %v\n", err)
	}
}

func main() {
	run(`x := [3, 1, 2].filter(n => n > 1)`)
	run("total := 10\nshare := totl / 2")
	run(`while x < 3 { x++ }`)
}
```

```text
kind: invalid_method
message: type array has no method filter
hint: use keep_if
compile error: unresolved reference 'totl'
hint: did you mean total?
parse error: expected ';', found x
hint: write for cond { … } (for { … } loops forever)
```

How hints are written, and the rule that a hint is given only where following it works, is in
[conventions.md § Writing hints](conventions.md#writing-hints); a host type sets the hints of its own errors as in
[extending_types.md § Hints on a host type's errors](extending_types.md#hints-on-a-host-types-errors).

### `Payload` is the structured channel

A runtime failure's payload is its message string. A script's own `raise(x)` passes `x` through untouched, so a
script can hand the host a structured rejection rather than a sentence:

```go
raise({reason: "limit_exceeded", field: "amount", max: 10000})
```

```go
if errors.As(err, &re) && re.Kind == "user" {
    if reason, found, _ := re.Payload.AccessIndex(core.NewStringValue("reason")); found {
        log.Println("rejected:", reason) // found is false when the payload has no "reason"
    }
}
```

`Message` is the payload as text — a text payload itself, anything else its render — cut at 64 KB
(`core.MaxMessageLen`) and then ending with `… (truncated)` (`core.MessageCut`): a payload sharing its parts can
render far larger than it holds, and the render stops at the cap rather than being built whole. `Payload` is never
cut. The same cap applies wherever a value is rendered into an error message (a key a read missed, for one), and
to every error's message however it was built (`errs.MaxMessageLen`, the same 64 KB): one that quotes its input —
a pattern that does not compile, text that does not parse — never carries more than the cap.

Every kind a run can answer, with its severity and category, is listed in
[reference/types/error.md § Every error kind](reference/types/error.md#every-error-kind).

### Which failures are the caller's fault

`Kind` says what failed, not whose fault it was — and it cannot: `int(x)` does not know where `x` came from.
Three kinds carry that signal:

| `Kind` | read it as |
| --- | --- |
| `requirement` | the script's own input check rejected your data; `Payload` says which field and why |
| `conversion`, `json_decoding`, `io` | the data or the world did not cooperate |
| anything else | most likely a defect in the script |

### Recoverable vs. fatal

| | reaches the script's `recover()` | means |
| --- | --- | --- |
| recoverable | yes | the script or its data is wrong, or the world refused; the script chose not to handle it |
| fatal | no | the VM could not continue: stack overflow (call frames, the operand stack, or a value nested deeper than 10 000 levels — one that holds itself included — given to an operation that walks it: render, `==`, `copy`, `json`, …), the memory budget exhausted (`memory_limit`), an internal invariant, a panicking host hook, a host setup mistake |

A panicking hook — in a custom `ValueTypeDescr`, a host builtin, anywhere — never crosses `Run`, nor a `VM.Call`
the host makes outside a run. It is contained and answered as a fatal `internal` error carrying the panic text and
the script's stack trace. Treat one as a bug
report about the host code, not as a condition to handle. See `docs/extending_types.md`.

### A script can answer instead of failing

When the host wants a decision rather than an error, the script assigns its outcome to a bound global and handles
the failure itself with a top-level `defer` (see `docs/language.md` § "Deferred calls"). The run then returns
`nil` and the host reads the outcome back:

```go
// script:
//   decision = {ok: true}
//   defer func() {
//       e := recover()
//       if e != undefined { decision = {ok: false, why: e.value()} }
//   }()
//   …rules…

if err := compiled.Run(machine); err != nil { /* a defect, not a rejection */ }
decision, _ := compiled.Get("decision")
```

### Exiting a run

`os.exit(code)` ends the run at once: no further statement runs, no deferred call, and no `recover()` sees it. It
is no failure, so `Run`, `RunContext` and `Eval` answer `*kavun.ExitError` (`vm.ExitError`) — not a
`RuntimeError`, and `Diagnose` answers `nil` for it. A host's `VM.Call` answers it too. Your process goes on: what
the code means is yours to decide (the `kavun` command exits its process with it). `os` is a world module, so a
script reaches `os.exit` only where you granted `os`.

```go
err := compiled.Run(machine)
var exit *kavun.ExitError
if errors.As(err, &exit) {
    fmt.Println("the script ended with code", exit.Code) // Error() reads "exit status 3"
}
```

### What survives a failed run

The globals hold whatever the script assigned up to the point of failure, and `Compiled.Get`/`GetAll` read them
after an error just as after a success.

### Diagnostics

For a tool that reports a program's errors — an editor, a CI step, an agent — package `diag` is one record for every
failure: `diag.Diagnostic`, with its phase (`load`, `parse`, `compile`, `run`, `test`), kind, message, hint, position
in characters, and, for a run error, its category, severity, trace and the script's own payload as JSON. The package
documentation is the schema; `diag.Write` writes records as JSON Lines, the format of `kavun check --json`,
`kavun run --json` and `kavun test --json` ([cli.md § Diagnostics](cli.md#diagnostics)).

```go
// convert any error Compile, Run or DecodeCompiled answered; nil for an error that is no program's
for _, d := range kavun.Diagnose(err) {
    fmt.Printf("%s:%d:%d: %s: %s\n", d.File, d.Line, d.Col, d.Kind, d.Message)
}

// or check a script without running it: parse and compile as written, nil when clean
script := kavun.NewScript(src, "int limit")
script.SetFileName("rules.kvn") // the file name positions report; "(main)" by default
if ds := script.Check(); ds != nil {
    _ = diag.Write(os.Stdout, ds...)
}
```

`Diagnose` converts a parse error (a `parser.ErrorList` reports its first), a compile error, a `*vm.RuntimeError`, a
load refusal (an incompatible program with the hint `recompile it from its source`) and a bare `*errs.Error` the
engine answers outside a run's trace (`Compiled.RunContext`'s `internal` error for a contained panic: a run record
with its kind, category, severity, message and hint, and no position); it answers one record today, in a slice so
that more fit later. A record without a position has no `line` (nor `col`) in JSON, and a trace frame without one
is its `function` only. `Check` uses the script's mounts, module grant and bindings, keeps no bytecode, and answers
the first error `Compile` would — the same at every optimization level; a binding declaration it refuses is a
`compile` record of kind `host`, with no position.

## Reusing a VM after a failure

`Compiled.Run` and `Compiled.RunContext` call `VM.Reset` before every run, so **the same VM is usable again after
every outcome**: success, a recoverable error, a fatal error, a stack overflow, a contained panic, an `os.exit`, and
a cancelled context. No `Clear()` is needed for correctness — see [Memory Management](#memory-management) for what it is for.

One run at a time, though: a `VM` must never be shared between goroutines (see [Concurrency](#concurrency)).

### Cancelling a run

`VM.Abort` stops a run from another goroutine; `RunContext` calls it when its context ends. Cancellation is the
one outcome that is not an error the script could have seen: `Run` answers `nil` after an `Abort`, `RunContext`
answers `ctx.Err()`, and the script's deferred calls — top-level ones included — do **not** run, nor does any
`recover()`.

The VM polls the abort at four points: a loop's back-edge, a call to a script function (deferred ones included),
each element of a callback member (`map`, `for_each`, `reduce`, …) — a member over a million elements stops
within one element — and every 4096 parts an operation walks inside a value (`==`, a deep copy, a render and its
estimate), which visits a part shared n times n times and so can run far longer than the value's size suggests. Straight-line code between two polls runs on until the next one. Nothing after the poll runs:
no callback answers a result, no statement after the member executes. A host builtin that calls a script function
through `VM.Call` gets an error back when the VM is aborted; it must return that error unchanged, like any other,
so the run can stop. The abort stays in force until the next `Reset`: a `VM.Call` made in between answers the same
error. An abort that lands between `Reset` and `Run` (a deadline already past when `RunContext` starts) is kept:
the script's straight-line code up to its first poll still runs, and the run stops there.

A native function that **blocks** is cancelled at once. The abort also cancels the run's context, `VM.Context()`
(also on the `core.VM` interface; a fresh one per `Reset`, never nil):

- `clock.sleep` returns.
- The blocking `exec` calls — `command.run`, `wait`, `output`, `combined_output` and `process.wait` — kill the
  child they wait on. Once the run is aborted, `run`, `output` and `combined_output` start nothing. A child started
  with `start`/`start_process` that the script is not waiting on when the abort lands is left running, and so is
  a grandchild the child started: `output`/`combined_output` stop reading the pipe it may still hold and return.

Each answers `core.ErrAborted`, which ends the run as the abort it is. A host builtin that blocks follows the same
rule: select on `vm.Context().Done()` and answer `core.Undefined, core.ErrAborted` (see
`docs/extending_types.md`) — only then: `core.ErrAborted` from a run that was not aborted is reported as a fatal
`internal` error. The limit is the standard input: an `io` read blocks inside the reader set with `VM.SetStdin`,
so cancellation reaches it only if that reader honours it — returns when the host cancels (a pipe the host closes
on `ctx.Done()`, say). `os.Stdin` on a terminal does not, and a `RunContext` waiting on such a read returns only
when the read does.

## Limiting a run

A VM's limits are set when it is created and may be changed between runs:

```go
machine, err := vm.NewVM(vm.Limits{
    MaxFrames: 256, // call frames; 0 = vm.DefaultMaxFrames (1024)
    StackSize: 512, // operand stack slots; 0 = vm.DefaultStackSize (2048)
    MaxMemory: 0,   // bytes the run may hold, estimated; 0 = no limit
})
if err != nil {
    return err // a negative field: a host error naming it
}

// later: checked now, applied at the next Reset (every Compiled.Run makes one)
if err := machine.SetLimits(vm.Limits{MaxFrames: 64}); err != nil {
    return err
}
```

A zero field takes its default, a negative one is refused (`NewVM` answers no VM, `SetLimits` changes nothing).
`SetLimits` never touches a run in progress: the frames and the operand stack are resized at the next `Reset`, and
only when their size changes. `machine.Limits()` answers the limits in effect, the defaults resolved. A run that
needs more frames or stack than its VM has stops with the fatal `stack_overflow`.

Time is not a field: a run's deadline is its context's — `compiled.RunContext(ctx, machine)` with
`context.WithTimeout` (see [Cancelling a run](#cancelling-a-run)). `Script` and `Compiled` carry no limits; the VM
they run on does. `Eval` takes them as an option:

```go
res, err := kavun.Eval(ctx, "f(x)", params, kavun.WithLimits(vm.Limits{MaxFrames: 64}))
```

### Memory

`MaxMemory` bounds the bytes a run **holds**, estimated: everything it can still reach — its globals (the values the
host bound included), the operand stack, captured variables, deferred calls and their arguments, an error in
flight, the modules it initialised, and what a member keeps while its callbacks run (`map`'s results so far,
`sort_by`'s keys). The estimate is built from the sizes in `core/footprint.go` (a value's Go
structure and its elements, a dict or record as Go's map lays it out): within some percent of what Go holds for
the run, never exact. A body shared by several values — an
array held a thousand times, a frozen value bound to many runs — counts once; a view (`slice_view`, `chunk_view`)
counts all of its source's storage, which it keeps alive, once however many views share it; a string counts per
reference, at least 32 octets (`core.SmallStringShare`), except one of at least 1 KB (`core.SharedStringSize`),
which counts once. A piece of a string (a slice, `trim`, `split`, `cut`, a regex match, `path.base`, a format precision `f"{s:.10}"`, …) shares its
source's octets only when it is the whole source or the source is at most 32 octets — what any string is counted
as holding; any other piece is a copy (charged), so a kept piece never holds a dropped text the estimate cannot see. The program's own constants (literals, values the optimizer folded) count
nothing. A host type counts what its `Footprint` hook
reports ([extending types](extending_types.md#reporting-what-a-value-holds)).

Every allocation charges its estimated size before it is made (`Usage.Allocated`) — a growth in place that outgrows
its body's capacity (`push_in_place`, `concat_in_place`, …) the whole new storage Go's `append` makes for it, and a
dict or record write the step of its map's layout when one is due — and the charges pace the measurement: at the run's first charge, and then each time it has charged about twice what it held at the last
measurement (at least `MaxMemory`/16 and 256 KB), the run pauses and walks what it holds. A run found holding more than
`MaxMemory`, or a request that does not fit what is left, stops with the fatal `memory_limit` (category system; no
`recover()` sees it) before the request is made. The next measurement is never further away than what still fits —
except near the limit, where it is never closer than `MaxMemory`/64 (at least 64 KB), so that a run holding almost
its limit is not walked at every small allocation: what a run holds may pass `MaxMemory` by at most that much
(about 1.5 %) before it is stopped, and a single request larger than it always reaches a measurement. The pause is proportional to what the run holds (about 70 µs per MB on
an Apple M5 Pro) and stops only that run: other VMs and the rest of the process carry on. Without a limit (the
default) no charge reaches a measurement and nothing is walked.

After a run, `machine.Usage()` answers what it used:

```go
u := machine.Usage()
u.Allocated // bytes charged during the run, with or without a limit
u.PeakHeld  // the largest measured estimate of what it held; 0 without a limit
```

`PeakHeld` is measured at the run's first charge, at every check, and — lazily — on what the run left: the first
`Usage` call after the run walks the VM's globals and the modules it initialised as they are at THAT moment, unless
nothing was charged since the last measurement. A host that never asks pays nothing for it; a host that binds a
value (`compiled.Set`) between the run and that first call sees it counted in `PeakHeld`, and one that calls
`machine.Clear()` first skips the end measurement (the run's last check stands). Read `Usage` right after `Run` for
the run's own figure. To choose a limit, run representative scripts with a generous one (say
1 GB), read `PeakHeld`, and leave a margin.

`MaxMemory` counts the run's data, not the process: Go's heap is roughly that times the collector's headroom, plus
everything else the host does. Set a process-wide ceiling beside the per-run limits — `GOMEMLIMIT`, or
`debug.SetMemoryLimit` — so the collector works harder before the process runs out.

What a run writes is not memory it holds: the `io` module prints to the writer the host gives the VM, and capping
it is the host's — a writer that refuses past a size stops the output (the module raises the writer's error as the
recoverable `io`):

```go
type cappedWriter struct {
    w    io.Writer
    left int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
    if len(p) > c.left {
        return 0, errors.New("output limit reached")
    }
    c.left -= len(p)
    return c.w.Write(p)
}

machine.SetStdout(&cappedWriter{w: &buf, left: 1 << 20})
```

Files a script writes through `fs` are bounded the same way: by the root the host mounts and its quota.

## Concurrency

`Script`, `Compiled`, and `VM` are **not thread-safe**. For parallel execution:

1. Each goroutine must use its own `Compiled` (via `Clone`)
2. Each goroutine must use its own VM
3. Protect shared resources with explicit locking

Safe pattern for parallel runs:

```go
base, err := script.Compile()
if err != nil {
    panic(err)
}

// Each goroutine clones the compiled code
clone, err := base.Clone()
if err != nil {
    panic(err)
}

// Each goroutine has isolated runtime resources
machine, err := vm.NewVM(vm.Limits{})
if err != nil {
    panic(err)
}

if err := clone.Run(machine); err != nil {
    panic(err)
}
```

For cancellable execution, use `RunContext(ctx, machine)`.

## dec128 process-global settings

Kavun's `decimal` is [dec128](https://github.com/jokruger/dec128), which has five process-global settings
(`SetDefaultScale`, `SetArithmeticRounding`, `SetLossPolicy`, `SetTrimOutput`, `SetNullValue`). Kavun never
sets them, and scripts cannot read or change them; the documented behaviour of `decimal` assumes dec128's
defaults. They are process-wide, so a host that changes them — directly or through another package — changes
what `/`, `sqrt()`, `pow()`, `json.encode` and, past the 19-place ceiling, `+ - *` return inside every script.
That is the host's decision to make. The members that take an explicit `(scale, mode)` — `round`,
`div_round`, `mul_round` and the rest of the `*_round` family — never read them.

## Time zone data

A script names zones by their IANA name (`t.in_zone("Europe/Kyiv")`, `time({…, zone: "Europe/Kyiv"})`); `"UTC"`
is always available. The host's own zone is never visible to a script: `"Local"` and `""` are not zone names,
and `clock.now()` answers in UTC. A host that wants scripts to work in "its" zone passes the zone **name** in
as a value, which keeps the dependency visible.

Zone rules come from the host's IANA tzdata, which Kavun does not bundle. Go reads it in this order: the
`ZONEINFO` environment variable (a directory or an uncompressed `zoneinfo.zip`), the system copy
(`/usr/share/zoneinfo` on Unix), `$GOROOT/lib/time/zoneinfo.zip`, and finally the embedded copy if the program
imports `time/tzdata`. The `kavun` CLI does import it, so it works on minimal container images; a library does not
make that choice for its embedder — add `import _ "time/tzdata"` to your own `main` if your hosts may lack tzdata.

Zone rules change several times a year, so the **same script can answer a different wall clock — and so a
different date — on hosts with different tzdata versions**. UTC and fixed offsets are never affected. Two
consequences for a host:

- **Know which version you run.** In a container image the version is fixed when the image is built (the OS
  `tzdata` package; `cat /usr/share/zoneinfo/+VERSION` or the first line of `/usr/share/zoneinfo/tzdata.zi` shows
  it on most systems). A Go build's embedded copy is the version of that Go release.
- **To replay a past result exactly**, keep the `zoneinfo.zip` of each tzdata version you ran with, record the
  version label next to the stored result (the zip itself carries no version), and run the replay with
  `ZONEINFO=/path/to/zoneinfo-<version>.zip`. `ZONEINFO` is process-wide: replaying several versions side by side
  in one process is not supported.

**Sentinel instants.** Data from other systems often carries `0001-01-01` ("unset", .NET's `default(DateTime)`)
or `9999-12-31` ("no end"). Both are real instants inside `time`'s range (years 1…9999) and both are
**truthy** — only `time()`, the unix epoch, is falsy. If a sentinel means "missing", map it to `undefined` before
it reaches the script, so the script's `if t` and its maybe-missing defaults see what the data means.

## Memory Management

A VM references nothing a run has dropped. Every operand-stack slot drops its reference as the run leaves it, and
every call frame drops its function, free variables and deferred calls when it is left — on a return, a recovered
raise and an abort. While a raise is in flight, the frames it has raised through keep their function and free
variables for the error's trace (their operands are dropped before any deferred call runs), until a deferred call
recovers it or the run ends — the main function's deferred calls run before that end. So the Go garbage collector
can free what a script no longer holds while the script is still running, and after a run the VM's operand stack
and call frames hold nothing.

What a VM keeps between runs is what the last run used as a whole: its bytecode (code and constants), its globals
(the `Compiled`'s bindings and variables), the source modules it initialised and its last error. The next `Reset`
(every `Compiled.Run` makes one) replaces them. To let them go sooner — an idle VM kept in a pool should not keep
the last script's data alive — call `Clear()`:

```go
if err := compiled.Run(machine); err != nil {
    panic(err)
}

// Optional: drop the VM's references to the last run's bytecode, globals and modules
machine.Clear()
```

Dropping the bytecode has a consequence for script functions. A script function runs against the bytecode of the
VM that calls it — its constants and its globals — so `VM.Call` on a VM that holds none (never `Reset`, i.e. no
`Compiled.Run` on it yet, or `Clear`ed since) runs nothing and answers a fatal `host` error (`(VM.Call) the VM
holds no bytecode: …`). Call a script function on the VM that ran its script, before any `Clear()` (see
[Inputs and Outputs](#inputs-and-outputs): a function value belongs to its bytecode).

## Advanced Patterns

### One-Shot Execution

If you prefer a simpler one-shot flow without explicit resource management:

```go
func RunOnce(src []byte) error {
    machine, err := vm.NewVM(vm.Limits{})
    if err != nil {
        return err
    }
    compiled, err := kavun.NewScript(src).Compile()
    if err != nil {
        return err
    }
    return compiled.Run(machine)
}
```

This pattern is simpler but loses the benefits of reusing compiled code and VM state across multiple executions.
