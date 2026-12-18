// Package builtinenum is the registration path of a builtin module's enums (`fin.timing`): Kavun's own, declared in
// the module's package (stdlib/<module>) rather than in core, and registered as core registers its own (rounding,
// calendar.month) — no extension, no host version, carried in bytecode by reference. The package is internal to
// github.com/jokruger/kavun, so an embedder cannot reach it: an embedder's enum goes through core.RegisterEnum, which
// refuses a name under a builtin module.
//
// It imports nothing of Kavun's, so core can import it: core sets the hooks at its initialization (core/enum.go),
// before any package that imports core initializes, and a module's generated kavun_gen.go calls them from its init.
package builtinenum

// Register registers the builtin enum named name with the elements names, in declaration order, and answers its
// descriptor, a *core.Enum (the generated code asserts it); it panics on a refusal. Set by core.
var Register func(name string, names ...string) any

// SetConvertHint makes hint the advice of a conversion of text to the builtin enum named name that names no element
// (`fin.day_count("ACT/360")`): hint answers the advice for the text s, "" for none, so a reader of the module's own
// for such text can be named. Set by core; call it at init.
var SetConvertHint func(name string, hint func(s string) string)
