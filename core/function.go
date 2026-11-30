package core

import "github.com/jokruger/kavun/core/value"

// The `function` type has four kinds, each its own Go type and descriptor: builtin_function.go, builtin_closure.go,
// compiled_function.go and bound_member.go. They share one member table, functionMethods (function_members.go).

// A callable value: a script function, a builtin, a Go closure or a bound member.
//
// ## Overview
//
// A function is a value like any other: it is stored, passed, returned and called with `f(args)`. Four kinds of
// callable share the one type name `function` — `type_name(f)` answers `"function"` and `{:T}` renders `function`
// for each — and differ only in where the code lives, which the render shows:
//
// | kind | what it is | renders as |
// | --- | --- | --- |
// | compiled function | a function a script defines (`func(a, b) { … }`, `x => …`) | `<compiled-function:f/2>` |
// | builtin function | a free builtin (`len`) or a module function (`math.cbrt`) | `<builtin-function:len/1>`, `<builtin-function:math.cbrt/1>` |
// | builtin closure | a Go function the host passes in ([embedding.md § Converting Go values](kavun:doc/embedding#converting-go-values)) | `<builtin-closure:clamp/3>` |
// | bound member | a member function read without a call (`"ab".upper`) | `<bound-member:string.upper/0>` |
//
// ```go
// f := func(a, b) { return a + b }
// g := func(x, ...rest) { return x }
// type_name(f)          // => "function"
// f(1, 2)               // => 3
// f                     // => <compiled-function:f/2>
// g                     // => <compiled-function:g/1+>
// len                   // => <builtin-function:len/1>
// import("math").cbrt   // => <builtin-function:math.cbrt/1>
// "ab".upper            // => <bound-member:string.upper/0>
// f"{f:T}"              // => "function"
// ```
//
// The render names the function and its **pair**: the arity — the count of its fixed parameters — and a `+` when
// it is variadic (accepts more). A script function's rest parameter `...rest` is not counted, and its name is its
// static path, or `anonymous@file:line:col` (see [language.md § Functions and
// lambdas](kavun:doc/language#functions-and-lambdas)). A call with a count the function does not accept raises
// `wrong_num_arguments`, quoting its parameter list:
//
// ```go
// f := func(a, b) { return a + b }
// f(1)                  // Error: wrong_num_arguments: (f) expected (a, b), got 1 argument
// ```
//
// A function is immutable and has no content: it is not indexable, not sliceable, not iterable and has no
// length, and there is no conversion to text (`string(f)` raises `conversion`; `format(f)` renders). A member
// read as a value is described in [types.md § Member functions are
// values](kavun:doc/types#member-functions-are-values); how a member calls a callback, in [types.md § Lambda
// callbacks](kavun:doc/types#lambda-callbacks).
//
// ## Operators
//
// | operator | reading | example |
// | --- | --- | --- |
// | `==` / `!=` | the same function; a bound member: the same member bound to equal receivers | `f == f` → `true`; `"ab".upper == "ab".upper` → `true` |
// | `!` | truthiness — a function is always truthy | `!f` → `false` |
// | everything else | raises `invalid_binary_operator` / `invalid_unary_operator` | `f + 1`, `f < f`, `-f` |
//
// ```go
// f := func(a, b) { return a + b }
// f == f                // => true
// !f                    // => false
// f + 1                 // Error: invalid_binary_operator
// f[0]                  // Error: not_accessible
// string(f)             // Error: conversion
// ```
//
//kavun:type function

// IsFunctionKind reports whether t is one of the four kinds of the Kavun type `function` — the one list that
// type_name ("function") and is_function read. A host-defined callable type is not one: it keeps its own type name,
// and is_callable is its unifier.
func IsFunctionKind(t uint8) bool {
	switch t {
	case value.CompiledFunction, value.BuiltinFunction, value.BuiltinClosure, value.BoundMember:
		return true
	}
	return false
}
