package path

import (
	"path/filepath"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
)

// Path TEXT with the host's separator — joining, splitting, cleaning.
//
// It never touches the file system (that is [`fs`](kavun:module/fs)), so it is pure and importable by default.
//
// ```go
// path := import("path")
// path.join("a", "b", "../c")     // => "a/c"
// path.split("/x/y.txt")          // => ["/x/", "y.txt"]
// ```
//
// Every parameter is text: a string, runes, bytes, or a rune or a byte as its one symbol; a number or a bool is
// refused whatever its value (write `string(x)`).
//
// Failures: `invalid_value` (`rel`, `match`), `invalid_argument_type` (a parameter that is no text),
// `wrong_num_arguments`.
//
//kavun:module path id=value.ModulePath pure

// pathArgs reads the text arguments of a fixed-count path function (one or two: the dispatcher has checked the
// count against the template), each through the text parameter reader (core.TextArg) under its declared name.
func pathArgs(name string, args []core.Value, params ...string) ([]string, error) {
	out := make([]string, len(args))
	for i, a := range args {
		s, err := core.TextArg(name, params[i], a)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

// Join the parts with the separator and clean the result; `""` for no parts.
//
//kavun:fn join slot=0 pure func(string ...parts) string
func pathJoin(vm core.VM, args []core.Value) (core.Value, error) {
	parts := make([]string, len(args)) // transient, one header per argument passed
	n := 0
	for i, a := range args {
		s, err := core.TextArg("path.join", "parts", a)
		if err != nil {
			return core.Undefined, err
		}
		parts[i] = s
		n += len(s) + 1
	}
	// the joined text: the parts and a separator between each two (Clean only shortens it); one part passed many
	// times (spread) is joined as many times
	if err := core.Charge(vm, "path.join", core.StringFootprint(n)); err != nil {
		return core.Undefined, err
	}
	return core.NewStringValue(filepath.Join(parts...)), nil
}

// Answer the last element (`"."` for `""`).
//
// A root answers the separator itself.
//
//kavun:fn base slot=1 pure func(string p) string
func pathBase(vm core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.base", args, "p")
	if err != nil {
		return core.Undefined, err
	}
	return pathPiece(vm, "path.base", filepath.Base(p[0]), p...)
}

// Answer everything but the last element, cleaned.
//
//kavun:fn dir slot=2 pure func(string p) string
func pathDir(vm core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.dir", args, "p")
	if err != nil {
		return core.Undefined, err
	}
	if err := chargePath(vm, "path.dir", len(p[0])); err != nil {
		return core.Undefined, err
	}
	return pathPiece(vm, "path.dir", filepath.Dir(p[0]), p...)
}

// Answer the extension of the last element, dot included (`""` when none).
//
//kavun:fn ext slot=3 pure func(string p) string
func pathExt(vm core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.ext", args, "p")
	if err != nil {
		return core.Undefined, err
	}
	return pathPiece(vm, "path.ext", filepath.Ext(p[0]), p...)
}

// Answer the shortest equivalent path.
//
// The result has no `.` or `..` elements and no doubled separators.
//
//kavun:fn clean slot=4 pure func(string p) string
func pathClean(vm core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.clean", args, "p")
	if err != nil {
		return core.Undefined, err
	}
	if err := chargePath(vm, "path.clean", len(p[0])); err != nil {
		return core.Undefined, err
	}
	return pathPiece(vm, "path.clean", filepath.Clean(p[0]), p...)
}

// Split `p` into directory and file, `dir` keeping its trailing separator so `dir + file == p`.
//
//kavun:fn split slot=5 pure func(string p) string dir, string file
func pathSplit(vm core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.split", args, "p")
	if err != nil {
		return core.Undefined, err
	}
	dir, file := filepath.Split(p[0])
	d, err := pathPiece(vm, "path.split", dir, p...)
	if err != nil {
		return core.Undefined, err
	}
	f, err := pathPiece(vm, "path.split", file, p...)
	if err != nil {
		return core.Undefined, err
	}
	return core.NewArrayValue([]core.Value{d, f}, false), nil
}

// Answer `target` relative to `base`; raises `invalid_value` when there is none.
//
// There is no such path when one of `base` and `target` is absolute and the other is not.
//
//kavun:fn rel slot=6 pure func(string base, string target) string
func pathRel(vm core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.rel", args, "base", "target")
	if err != nil {
		return core.Undefined, err
	}
	// at most "../" per element of base, then target
	if err := chargePath(vm, "path.rel", 3*len(p[0])/2+len(p[1])+2); err != nil {
		return core.Undefined, err
	}
	r, err := filepath.Rel(p[0], p[1])
	if err != nil {
		return modkit.RaiseGo(errs.KindInvalidValue, "path.rel", err)
	}
	return pathPiece(vm, "path.rel", r, p...)
}

// pathPiece answers r, the result of the function name — a substring of one of its arguments srcs or a string of its
// own — as a string value under core.Substring's rule: a piece that is not the whole argument is a copy (charged),
// unless the argument is small (core.SmallStringShare), so it does not keep the argument alive uncounted.
func pathPiece(vm core.VM, name string, r string, srcs ...string) (core.Value, error) {
	for _, src := range srcs {
		var err error
		if r, err = core.SubstringOf(vm, name, src, r); err != nil {
			return core.Undefined, err
		}
	}
	return core.NewStringValue(r), nil
}

// Report whether `p` is absolute.
//
//kavun:fn is_abs slot=7 pure func(string p) bool
func pathIsAbs(_ core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.is_abs", args, "p")
	if err != nil {
		return core.Undefined, err
	}
	return core.BoolValue(filepath.IsAbs(p[0])), nil
}

// Report whether `name` matches the shell `pattern` (`*`, `?`, `[...]`).
//
// A malformed pattern raises `invalid_value`.
//
//kavun:fn match slot=8 pure func(string pattern, string name) bool
func pathMatch(_ core.VM, args []core.Value) (core.Value, error) {
	p, err := pathArgs("path.match", args, "pattern", "name")
	if err != nil {
		return core.Undefined, err
	}
	ok, err := filepath.Match(p[0], p[1])
	if err != nil {
		return modkit.RaiseGo(errs.KindInvalidValue, "path.match", err)
	}
	return core.BoolValue(ok), nil
}

// chargePath charges, for name, a path result of at most n octets built anew (Clean's rewrite; Base, Ext and Split
// answer pieces of their argument, which pathPiece copies — and charges — unless a piece is the whole argument or the argument is small).
func chargePath(vm core.VM, name string, n int) error {
	return core.Charge(vm, name, core.StringFootprint(n+1))
}
