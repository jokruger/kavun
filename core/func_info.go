package core

import "strconv"

// FuncInfo is the one descriptor every callable answers (Value.FuncInfo): its name, where it is defined, what it
// accepts and what it answers. An empty slot means unknown — no name is an anonymous function, a zero Loc a native
// one, an empty Result no result declaration (a native declared without a function header) — never a sentinel string.
//
// Dispatch reads only Sig's pair (Arity, IsVariadic): the name, the template and the result are read on the error
// and display paths, so carrying them adds no work to a successful call.
type FuncInfo struct {
	Name   string    // the function's name; "" = anonymous
	Loc    Loc       // where the function is defined; the zero Loc for a native function
	Sig    Signature // template + arity + variadic; a callable with no template answers SignatureOf(arity, variadic)
	Result string    // the result declaration as written ("any q, any r", a native's "int"); "" = none declared
}

// DisplayName answers the name a function is shown by — in a wrong-count error, in its render: Name, or for an
// anonymous function one generated from its definition location, "anonymous@q.kvn:12:5", or "anonymous" alone when
// it has no location. The generated name is produced here, on display, and never stored.
func (fi FuncInfo) DisplayName() string {
	if fi.Name != "" {
		return fi.Name
	}
	if !fi.Loc.IsValid() {
		return "anonymous"
	}
	return "anonymous@" + fi.Loc.String()
}

// Loc is a resolved source location: the file as trace lines spell it, and the 1-based line and character column
// (a valid UTF-8 sequence or an undecodable octet counts one). The compiler resolves it from the file set, with the
// source at hand, when it builds a function, so a function's location reads without one, also once decoded from
// bytecode. The zero Loc is no location (a native function).
type Loc struct {
	File   string
	Line   int
	Column int
}

// IsValid reports whether l names a location (a line), not the zero Loc.
func (l Loc) IsValid() bool {
	return l.Line > 0
}

// String spells l as a trace line does: "q.kvn:12:5"; without a file "12:5"; the zero Loc "-".
func (l Loc) String() string {
	if !l.IsValid() {
		if l.File != "" {
			return l.File
		}
		return "-"
	}
	s := strconv.Itoa(l.Line)
	if l.Column != 0 {
		s += ":" + strconv.Itoa(l.Column)
	}
	if l.File != "" {
		s = l.File + ":" + s
	}
	return s
}

// defaultFuncInfo is the FuncInfo hook of a type that declares none: a non-callable answers false; a callable (an
// embedder type whose IsCallable is true) answers its pair with no name and no template, so a host callable is
// described without code of its own.
// PURE by contract
func defaultFuncInfo(v Value) (FuncInfo, bool) {
	if !v.IsCallable() {
		return FuncInfo{}, false
	}
	return FuncInfo{Sig: SignatureOf(v.Arity(), v.IsVariadic())}, true
}
