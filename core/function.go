package core

import (
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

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
// h := func(x, y = 0) { return x + y }
// type_name(f)          // => "function"
// f(1, 2)               // => 3
// f                     // => <compiled-function:f/2>
// g                     // => <compiled-function:g/1+>
// h                     // => <compiled-function:h/1+>
// len                   // => <builtin-function:len/1>
// import("math").cbrt   // => <builtin-function:math.cbrt/1>
// "ab".upper            // => <bound-member:string.upper/0>
// f"{f:T}"              // => "function"
// ```
//
// The render names the function and its **pair**: the arity — the count of its required parameters — and a `+`
// when it is variadic (accepts more). A script function's optional parameters (`?y`, `y = 0`) and its rest
// parameter `...rest` are not counted, and its name is its static path, or `anonymous@file:line:col` (see
// [language.md § Functions and lambdas](kavun:doc/language#functions-and-lambdas)). A call with a count the function
// does not accept raises `wrong_num_arguments`, quoting its parameter list as written and listing the types of the
// arguments it was given — never their values:
//
// ```go
// f := func(a, b) { return a + b }
// f(1)                  // Error: wrong_num_arguments: (f) expected (a, b), got (int)
// ```
//
// A function is immutable and has no content: it is not indexable, not sliceable, not iterable and has no
// length, and there is no conversion to text (`string(f)` raises `conversion`; `format(f)` renders). A member
// read as a value is described in [types.md § Member functions are
// values](kavun:doc/types#member-functions-are-values); how a member calls a callback, in [types.md § Lambda
// callbacks](kavun:doc/types#lambda-callbacks).
//
// ## Equality and truth
//
// A function is not data: `==` asks whether two values hold the same data, so a function has no equality and no
// truth value. A misspelled or unfinished call (`s.is_empty == true`, `if s.is_empty then 1 else 2`) would otherwise
// compare or test silently; instead it raises, and the hint names the call.
//
// - As an operand of `==` / `!=` a function raises `invalid_binary_operator`, whatever the other side — except
// `undefined`: `f == undefined` is `false` and `f != undefined` is `true`, the presence test. A function literal
// written as an operand of `==` / `!=` is a compile error. Identity is [`is_same`](#is_same).
// - Inside a container's equality (array, record, dict, and an error's payload) a function is a slot: a function
// matches any function, uncompared, and no other value — two records with the same data fields and function fields
// are equal, and so are `error(f)` and `error(g)`. A search (`contains`, `in`, `index`, `count`, …) never matches a
// function element against a value; `unique` and `dedup` raise on any function element.
// - In a boolean context (`if f`, `if f then a else b`, `!f`, an operand of `&&` / `||` that is read, `is_true(f)`, a
// test callback answering a function) a function raises `invalid_value`. Presence is `cb != undefined` or
// `cb is function`; a default is `cb ?= default_fn`.
//
// ```go
// f := func(x) { return x }
// g := func(x) { return x }
// f == g                // Error: invalid_binary_operator
// f == f                // Error: invalid_binary_operator
// "ab".upper == "AB"    // Error: invalid_binary_operator
// f == undefined        // => false
// f != undefined        // => true
// f.is_same(f)          // => true
// [1, f] == [1, g]      // => true
// {x: 1, area: f} == {x: 1, area: 3}  // => false
// error(f) == error(g)  // => true
// !f                    // Error: invalid_value
// ```
//
// ## Operators
//
// | operator | reading | example |
// | --- | --- | --- |
// | `==` / `!=` | raises `invalid_binary_operator` — a function has no equality — except beside `undefined`, the presence test | `f == g` raises; `f == undefined` → `false`; `f != undefined` → `true` |
// | `!` (and an operand of `&&` / `\|\|` that is read) | raises `invalid_value` — a function has no truth value | `!f` raises |
// | everything else | raises `invalid_binary_operator` / `invalid_unary_operator` | `f + 1`, `f < f`, `-f` |
//
// ```go
// f := func(a, b) { return a + b }
// f != undefined        // => true
// f + 1                 // Error: invalid_binary_operator
// f[0]                  // Error: not_accessible
// string(f)             // Error: conversion
// ```
//
//kavun:type function

// functionTypes marks the type ids of the four kinds of the Kavun type `function` — the one list that type_name
// ("function") and the rules below read; the type name `function` (core/value/names.go), which the type test
// `x is function` reads, lists the same four. A host-defined callable type is not one: it keeps its own type name, its
// own Equal and IsTrue hooks, and is_callable is its unifier.
var functionTypes = [256]bool{
	value.CompiledFunction: true,
	value.BuiltinFunction:  true,
	value.BuiltinClosure:   true,
	value.BoundMember:      true,
}

// IsFunctionKind reports whether t is one of the four kinds of the Kavun type `function`.
func IsFunctionKind(t uint8) bool { return functionTypes[t] }

// IsFunctionValue reports whether v is a value of the Kavun type `function` (one of its four kinds).
func IsFunctionValue(v Value) bool { return functionTypes[v.Type] }

// A function is not data (docs/design_principles.md): `==` asks whether two values hold the same data, so a function
// has no equality and no truth value. "A function" is a value of the Kavun type `function` — its four kinds; a value
// of a host type keeps its type's own Equal and IsTrue hooks even when the type is callable. The rules live here,
// each in one place:
//
//   - Value.Equal (the equality every member and container compares with) holds the SLOT rule: a function equals
//     every function and nothing else, uncompared — so a container of functions compares its data only, and a
//     search never matches a function element against a value;
//   - EqualOperator (the `==` / `!=` the VM runs) refuses a function operand, except beside `undefined`;
//   - Value.IsTrue (every boolean context: conditions, `!`, `&&` / `||`, is_true, a callback's test result) refuses a
//     function;
//   - SameFunction is identity, the Go side of f.is_same(g).

// functionSlotEqual is Value.Equal when one side is a function: two functions match uncompared, a function and a
// non-function do not.
func functionSlotEqual(l, r Value) bool {
	return functionTypes[l.Type] && functionTypes[r.Type]
}

// EqualOperator answers l == r as the operator op (`==` or `!=`, for the error) written in a script: a function
// operand raises invalid_binary_operator — whatever the other side, a function included — except beside undefined,
// where it answers false (a presence test: `f == undefined`, `f != undefined`); any other pair is the values'
// equality — two containers compared part by part, raising the fatal NestingError past MaxNestingDepth
// (EqualChecked), polling vm's abort as they go (nil: none). The VM's Equal / NotEqual run it, so an optimizer fold
// raises at the same place.
func EqualOperator(vm VM, l, r Value, op token.Token) (bool, error) {
	if functionTypes[l.Type] || functionTypes[r.Type] {
		return false, functionOperandEqual(l, r, op)
	}
	if l == r {
		return true, nil
	}
	if nestingTypes[l.Type] {
		return equalAt(vm, op.String(), l, r, 0)
	}
	return ValueTypes[l.Type].Equal(l, r, false), nil
}

// functionOperandEqual is the error of EqualOperator when one operand is a function (kept apart so the common path
// inlines): nil beside undefined (the presence test answers false), else the refusal.
func functionOperandEqual(l, r Value, op token.Token) error {
	if l.Type == value.Undefined || r.Type == value.Undefined {
		return nil
	}
	f := l
	if !functionTypes[l.Type] {
		f = r
	}
	e := errs.NewInvalidBinaryOperatorError(op.String(), l.TypeName(), r.TypeName())
	e.Hint = functionEqualityHint(f)
	return e
}

// FunctionEqualityError is the refusal of a member that compares its elements or keys directly (unique, dedup, and
// the _by keys) when one is a function: kind invalid_value, with the hint of a function operand of `==`. what names
// the thing compared ("element", "key").
func FunctionEqualityError(name, what string, f Value) error {
	e := errs.NewInvalidValueError("(" + name + ") a function " + what + " cannot be compared: a function has no equality")
	e.Hint = functionEqualityHint(f)
	return e
}

// functionTruthError is the refusal of a function in a boolean context, the shape of NaN's.
func functionTruthError(f Value) error {
	e := errs.NewInvalidValueError("a function is neither true nor false in a boolean context")
	e.Hint = functionTruthHint(f)
	return e
}

// functionTypeIsTrue is the IsTrue hook of the four kinds: a function has no truth value.
// PURE by contract
func functionTypeIsTrue(v Value) (bool, error) {
	return false, functionTruthError(v)
}

// functionTypeEqual is the Equal hook of the four kinds: the slot rule (see functionSlotEqual) — Value.Equal
// answers it before any hook, so this is only met through a direct hook call.
// PURE by contract
func functionTypeEqual(v Value, other Value, _ bool) bool {
	return functionTypes[other.Type]
}

// SameFunction reports whether a and b are the same function — identity, the Go side of f.is_same(g): the same
// script closure, the same builtin, the same host closure; two bound members are the same when they bind the same
// member to the same receiver — a function receiver by identity, any other by equality (`"ab".upper` is
// `"ab".upper`). A function is never the same as a non-function. Past MaxNestingDepth (bound members of bound
// members, or receivers nested that deep) it answers false; is_same raises there (sameFunctionAt).
func SameFunction(a, b Value) bool {
	same, _ := sameFunctionAt(a, b, 0)
	return same
}

// sameFunctionAt is SameFunction at nesting level depth, the fatal NestingError past MaxNestingDepth.
func sameFunctionAt(a, b Value, depth int) (bool, error) {
	if a.Type == value.BoundMember && b.Type == value.BoundMember {
		l, r := (*BoundMember)(a.Ptr), (*BoundMember)(b.Ptr)
		if l.ID != r.ID || l.Name != r.Name {
			return false, nil
		}
		if depth >= MaxNestingDepth {
			return false, NestingError("is_same")
		}
		if functionTypes[l.Receiver.Type] || functionTypes[r.Receiver.Type] {
			return sameFunctionAt(l.Receiver, r.Receiver, depth+1)
		}
		return equalAt(nil, "is_same", l.Receiver, r.Receiver, depth+1)
	}
	return a == b, nil
}
