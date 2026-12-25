package core

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
)

// The hints of an unknown name (errs.Error.Hint): the lookup is internal/hint's (Table.Unknown — a row of the
// foreign-name tables, the spelling fix, did-you-mean, a row through one swapped pair); the candidates and the targets come
// from the runtime registries here. Every closure captures copies — a name, a type id, a type or module name, at
// most one value — and reads the registries only when the hint is asked for.

// hasMemberOrProperty reports whether type t answers name as a member: a Methods or a Properties table entry.
func hasMemberOrProperty(t uint8, name string) bool {
	id := member.Lookup(name)
	if id == member.Unknown {
		return false
	}
	d := &ValueTypes[t]
	return (int(id) < len(d.Methods) && d.Methods[id].Fn != nil) ||
		(int(id) < len(d.Properties) && d.Properties[id].Get != nil)
}

// HintTargetOn answers the resolver of a foreign-name row's targets (hint.Row.Targets) for a receiver of type t: a
// plain name is a member of t; the qualified forms are HintTarget's.
func HintTargetOn(t uint8) func(target string) bool {
	return func(target string) bool {
		return HintTarget(target, func(name string) bool { return hasMemberOrProperty(t, name) })
	}
}

// HintTarget reports whether target, written in one of hint.Row's four forms, exists in the runtime registries:
// "builtin:name" a free builtin function, "module.name" a module's export, "type.name" a member of the builtin type
// named type (an owner that names both a module and a type, as regex does, resolves to either), and a plain name
// whatever onReceiver answers (nil: a plain name never exists — no receiver).
func HintTarget(target string, onReceiver func(name string) bool) bool {
	if name, ok := strings.CutPrefix(target, hint.BuiltinTarget); ok {
		return IsBuiltinFunction(name)
	}
	owner, name, qualified := strings.Cut(target, ".")
	if !qualified {
		return onReceiver != nil && onReceiver(target)
	}
	if def, ok := LookupModule(owner); ok && slices.Contains(def.ExportNames(), name) {
		return true
	}
	if t, ok := builtinTypeByName(owner); ok { // a name both a module and a type (regex, uuid) resolves to either
		return hasMemberOrProperty(t, name)
	}
	return false
}

// IsBuiltinFunction reports whether name is a free builtin function (the global slots of BuiltinFunctions).
func IsBuiltinFunction(name string) bool {
	for slot := uint64(GlobalSlotBase); slot < GlobalSlotBase+ModuleSlotSize; slot++ {
		if fn := BuiltinFunctions[slot]; fn != nil && fn.Module == "" && fn.Name == name {
			return true
		}
	}
	return false
}

// builtinTypeByName answers the id of the builtin type (not a module, not an embedder's) whose values are named
// name ("float", "array").
func builtinTypeByName(name string) (uint8, bool) {
	for t := 0; t < int(value.FirstUserDefinedType); t++ {
		if moduleDefs[t] == nil && ValueTypes[t].Name != nil && typeNameOf(uint8(t)) == name {
			return uint8(t), true
		}
	}
	return 0, false
}

// typeNameOf answers the name a value of type t reports, read from a zero value of t; "" when the type's Name hook
// needs a real value (it panicked).
func typeNameOf(t uint8) (name string) {
	defer func() {
		if recover() != nil {
			name = ""
		}
	}()
	return ValueTypes[t].Name(Value{Type: t})
}

// rowTypeName answers the type name the rows of table A are written with for a value of type t (hint.Row.Where): the
// name of the type itself, read from a zero value of t, so a frozen or literal-immutable value — its type name
// "immutable-array", "immutable-runes", … — is matched as its type ("array", "runes"). An embedder's type, or one
// whose Name hook needs a real value, answers the name v reports.
func rowTypeName(v Value) string {
	if v.Type < value.FirstUserDefinedType {
		if n := typeNameOf(v.Type); n != "" {
			return n
		}
	}
	return v.TypeName()
}

// unknownMemberHint is the hint of a member or a property type t (named typeName, the name the rows are written
// with: rowTypeName) does not answer — table A, the spelling fix, did-you-mean over t's members and properties, a
// row through one swapped pair. A removed type-test builtin's name (`y.is_int()`) gets the type test, the receiver
// written x. None on undefined: its only members are conversions, which raise on it, so no name is advice there.
func unknownMemberHint(t uint8, typeName, name string) func() string {
	if t == value.Undefined || !hint.Quotable(name) {
		return nil // a name no hint can quote or match (hintText) is not captured
	}
	return func() string {
		if tt, ok := hint.RemovedTypeTest(name); ok {
			return hint.Fit("use the type test on the value x: x is " + tt)
		}
		return hint.Members.Unknown(typeName, name, "", MemberNames(t), HintTargetOn(t))
	}
}

// memberMissHint is the hint of a member or a property v does not answer: unknownMemberHint, except on the builtin
// conversion regex, where a name of the regex module or another language's constructor gets regexBuiltinHint. The
// raise site captures copies only (the type, the slot, the names); every lookup runs in the closure.
func memberMissHint(v Value, name string) func() string {
	unknown := unknownMemberHint(v.Type, rowTypeName(v), name)
	if v.Type != value.BuiltinFunction || !hint.Quotable(name) {
		return unknown
	}
	slot := v.Data
	return func() string {
		if f := builtinFunctionAt(slot); f != nil && f.Module == "" && f.Name == "regex" {
			if h, ok := regexBuiltinHint(name); ok {
				return h
			}
		}
		if unknown == nil {
			return ""
		}
		return unknown()
	}
}

// regexBuiltinHint is the hint of a name read on the builtin conversion regex — a script where regex is the
// conversion, not the module: the module's names (regex.escape(s), regex.int) are reached by importing it under
// another name, a constructor (regex.compile(s)) is the literal or the member form, another language's one-shot
// call (regex.match(p, s)) is the pattern's member, and another language's escape (regex.quote(s)) is the module's
// escape. ok is false for any other name, so the miss keeps the function rows of table A.
func regexBuiltinHint(name string) (string, bool) {
	switch name {
	case "compile", "pattern", "new":
		return rowHint(hint.Names.Row(regexCompileRow)), true
	case "match", "search", "test", "fullmatch", "findall", "sub", "split":
		return rowHint(hint.Names.Row(regexCallRow)), true
	case "quote", "quote_meta":
		name = "escape"
	}
	def, ok := LookupModule("regex")
	if !ok || def.roster.Type != value.Record {
		return "", false
	}
	export, ok := (*Record)(def.roster.Ptr).Elements[name]
	if !ok {
		return "", false
	}
	use := "re." + name
	if export.IsCallable() {
		use += "(s)"
	}
	return hint.Fit(`import the module: re := import("regex"), then ` + use), true
}

// rowHint answers a row's advice, "" when the row is missing.
func rowHint(r *hint.Row) string {
	if r == nil {
		return ""
	}
	return r.Hint
}

// regexCompileRow is the row of table B whose advice a constructor written on the builtin regex gets: the advice
// names the literal and the member form, which no binding of the name regex affects.
const regexCompileRow = "B11"

// regexCallRow is the row of table B whose advice another language's one-shot call written on the builtin regex gets
// (regex.match(p, s)): the pattern's members, reached from the literal whatever the name regex holds.
const regexCallRow = "B11a"

// ModuleEnumHint is the hint of a module's enum e (`calendar.month`) read or called by its name through the module's
// value at run time — a path only a host's module value reaches: a script names a module only through a module name
// or the import in place (`import("calendar").month`), both resolved when it compiles.
func ModuleEnumHint(e *Enum) string {
	module, own, _ := strings.Cut(e.name, ".")
	return hint.Fit("read it through the import: import(\"" + module + "\")." + own)
}

// moduleMemberHint is the hint of a name module t (named moduleName) does not export, called (call: m.name(…)) or
// read (m.name) — the module's rows of table B, the spelling fix (qualified by the module), did-you-mean over its
// exports, a row through one swapped pair. A removed type-test function's name (`fin.is_dated_rates`) gets the type
// test: of the argument, written x, for a call; as a function for a read.
func moduleMemberHint(t uint8, moduleName, name string, call, index bool) func() string {
	if !hint.Quotable(name) {
		return nil // a name no hint can quote or match (hintText) is not captured
	}
	return func() string {
		if e, ok := registeredEnums[moduleName+"."+name]; ok {
			if index {
				return "" // m["month"], m.(month): a read of values, and an enum is none
			}
			return ModuleEnumHint(e)
		}
		if tt, ok := hint.RemovedModuleTypeTest(moduleName, name); ok {
			if call {
				return hint.Fit("use the type test on the argument x: x is " + tt)
			}
			return hint.Fit("use the type test: x => x is " + tt)
		}
		var exports []string
		if def := moduleDefs[t]; def != nil {
			exports = def.ExportNames()
		}
		return hint.Names.Unknown(moduleName, name, moduleName+".", exports, HintTargetOn(t))
	}
}

// dictSizeRow is the one row of table A a bare selector on a dict answers (`d.length` → `use len()`): every other
// bare selector on a dict is most often a key read.
const dictSizeRow = "A11"

// dictSelectorHint is the hint of d.name on a dict, where no member has that name — the selector of a dict reads
// members, never keys, and a bare selector (no call) is most often a key read: the key-read advice (d["x"]), except
// for the size row (`d.length`, `d.size` → `use len()`). No other row, no spelling fix and no did-you-mean: those are
// the call form's (d.name(), unknownMemberHint).
func dictSelectorHint(name string) func() string {
	name = hintText(name)
	return func() string {
		if r := hint.Members.Row(dictSizeRow); r != nil && r.Applies("dict", HintTargetOn(value.Dict)) && slices.Contains(r.Written, name) {
			return r.Hint
		}
		return keyReadHint(name)
	}
}

// keyReadHint is the advice for d.name on a dict: the selector reads members, a key is read by index — with the name
// written when it is quotable (hint.Quotable), else generically.
func keyReadHint(name string) string {
	if name != "" && hint.Quotable(name) {
		if h := hint.Fit(`a dict key is read with d[` + NewStringValue(name).String() + `]`); h != "" {
			return h
		}
	}
	return `a dict key is read with d[key]`
}

// recordFieldHint is the hint of a record field r.name not found: the soft read (`write r.?age if the field may be
// absent`). Never a did-you-mean over the record's field names: a record may come from data (json.decode), so its
// field names may be data too, and a hint never lists them.
func recordFieldHint(name string) func() string {
	name = hintText(name)
	return func() string {
		if name != "" {
			if h := hint.Fit("write r.?" + name + " if the field may be absent"); h != "" {
				return h
			}
		}
		return "write r.?field if the field may be absent"
	}
}

// hintText answers s when a hint may quote it (hint.Quotable: at most hint.MaxCandidateLen runes, one line), else
// "": what a hint closure captures of a text that may be data (a key, a field or member name read from data). A
// closure outlives its raise and the memory walk never sees it, so it holds at most what its line can quote
// (docs/conventions.md § "Writing hints").
func hintText(s string) string {
	if hint.Quotable(s) {
		return s
	}
	return ""
}

// keyMissHint is the hint of a strict key read k not held by a dict or a record (key_not_found): the soft read,
// and on a dict its get twin. text is the key (ok: a string key), the script's own spelling, named only when it
// is a string and quotable (hint.Quotable); any other key — a long or multi-line text, a non-string key — gets the
// generic form, and its text is not captured (hintText). A dict key may be user data: the hint never lists other
// keys.
func keyMissHint(t uint8, text string, ok bool) func() string {
	if !ok {
		text = ""
	}
	text = hintText(text)
	return func() string {
		key := "key"
		if text != "" {
			key = NewStringValue(text).String()
		}
		switch t {
		case value.Dict:
			if h := hint.Fit("write d[?" + key + "] or d.get(" + key + ", default)"); h != "" {
				return h
			}
			return "write d[?key] or d.get(key, default)"
		case value.Record:
			if h := hint.Fit("write r[?" + key + "] if the key may be absent"); h != "" {
				return h
			}
			return "write r[?key] if the key may be absent"
		}
		return ""
	}
}

// indexMissHint is the hint of a strict read at a position a builtin sequence (array, string, runes, bytes,
// range — each has get) does not have (index_out_of_bounds): the soft read or get with a default, the position
// written; none on any other type (an embedder's sequence may answer get differently, or not at all).
func indexMissHint(t uint8, idx int64) func() string {
	switch t {
	case value.Array, value.String, value.Runes, value.Bytes, value.IntRange:
	default:
		return nil
	}
	return func() string {
		i := strconv.FormatInt(idx, 10)
		if h := hint.Fit("write a[?" + i + "] or a.get(" + i + ", default) if the position may be absent"); h != "" {
			return h
		}
		return "write a[?i] or a.get(i, default) if the position may be absent"
	}
}

// withoutHint answers err with no hint: a read whose miss advice (r.?age, a[?5], d[?"k"]) is not the spelling of
// the place that raised it — a destructuring target, the parts of a multi-write's value.
func withoutHint(err error) error {
	if e, ok := err.(*errs.Error); ok && e != nil {
		e.Hint = nil
	}
	return err
}

// WithoutHint answers err with no hint (withoutHint): for a caller whose context makes the advice wrong — the VM,
// whose read of a compound target in a key list cannot take the key list's advice; a module text parameter that a
// number's text does not spell (encoded data, an indent), refused by TextArg.
func WithoutHint(err error) error { return withoutHint(err) }

// replaceHint answers err with the hint h in place of the one it has, when err is an *errs.Error (a copy: the error
// given is never written to), else err unchanged. A nil h answers err with no hint.
func replaceHint(err error, h func() string) error {
	e, ok := err.(*errs.Error)
	if !ok || e == nil {
		return err
	}
	c := *e
	c.Hint = h
	return &c
}

// The hints of a strict miss inside a read of many parts: the part that may be absent is marked in the form that
// was written — the key list x[k1, ?k2], the subset access x@(k1, ?k2), the name form x.(a, ?b).
func keyListMissHint() string  { return "mark the part that may be absent with ?: x[k1, ?k2]" }
func subsetMissHint() string   { return "mark the part that may be absent with ?: x@(k1, ?k2)" }
func nameListMissHint() string { return "mark the part that may be absent with ?: x.(a, ?b)" }

// The hints of a strict miss among the keys of a list given as one value (`ks := [0, 5]; a[ks]`, `a[0..5]`): the
// list is marked soft as a whole.
func softKeyListHint() string { return "mark the list soft: x[?ks]" }
func softSubsetHint() string  { return "mark the list soft: x@(?ks)" }

// NameListMissError is the strict miss of the name name in the name form x.(a, ?b) on recv: the selector's miss
// (MissError), with the name form's hint on a record, and on a module when the module's own hint has nothing to say
// (moduleMissHint) — any other receiver keeps the selector's own hint (a member name of its type, a dict's key
// read).
func NameListMissError(recv Value, name string) error {
	var err error = MissError(recv, NewStringValue(name), true)
	if isModuleType(recv.Type) { // read as a key: a module's enum gets no advice, it is no part to read
		err = newModuleNoMemberErrorOf(errs.KindInvalidSelector, recv, name, true)
	}
	switch {
	case recv.Type == value.Record:
		err = replaceHint(err, nameListMissHint)
	case isModuleType(recv.Type):
		err = moduleMissHint(err, nameListMissHint)
	}
	return err
}

// moduleMissHint answers err, a module's miss of a name inside a read of many parts, with the module's own hint
// when it answers one (did-you-mean over its exports: `m["pi", "pii"]`), else with form, the hint of the syntax
// form read (`mark the part that may be absent with ?: x[k1, ?k2]`).
func moduleMissHint(err error, form func() string) error {
	e, ok := err.(*errs.Error)
	if !ok || e == nil {
		return err
	}
	own := e.Hint
	return replaceHint(err, func() string {
		if own != nil {
			if h := own(); h != "" {
				return h
			}
		}
		return form()
	})
}

// CompoundTargetMissError is the strict miss of the READ of a compound-assignment target (`d["k"] += 1`,
// `r.b -= 1`, `a[5]++`) — key the key, selector true for a field. The read advice does not fit (a '?' cannot be
// written in a target): a dict key or a record key or field gets the conditional assignment that gives it a
// starting value (`set a starting value first: d["k"] ?= 0`), which creates the part; a position gets no hint (a
// conditional assignment does not grow a sequence: `a[5] ?= 0` raises as `a[5] = 0` does); any other miss keeps the
// read's own hint (a module's name, a member name, a dict's key read).
func CompoundTargetMissError(recv, key Value, selector bool) error {
	err := MissError(recv, key, selector)
	switch {
	case selector && recv.Type == value.Record:
		name, _ := key.AsString()
		return replaceHint(err, startValueHint("r.", name, "r.field"))
	case !selector && (recv.Type == value.Dict || recv.Type == value.Record):
		prefix := "d"
		if recv.Type == value.Record {
			prefix = "r"
		}
		generic := prefix + "[key]"
		if key.Type != value.String {
			return replaceHint(err, startValueHint("", "", generic))
		}
		text, _ := key.AsString()
		if !hint.Quotable(text) {
			return replaceHint(err, startValueHint("", "", generic))
		}
		return replaceHint(err, startValueHint(prefix+"[", NewStringValue(text).String()+"]", generic))
	case !selector && recv.IsPositional():
		return withoutHint(err)
	}
	return err
}

// startValueHint is the hint of a compound target whose part is missing: `set a starting value first: <target> ?= 0`,
// the target spelled prefix + name (a field) or prefix + quoted key + "]" — name "" or not quotable: generic.
func startValueHint(prefix, name, generic string) func() string {
	if prefix == "r." {
		name = hintText(name)
	}
	return func() string {
		const lead, tail = "set a starting value first: ", " ?= 0"
		if name != "" {
			if h := hint.Fit(lead + prefix + name + tail); h != "" {
				return h
			}
		}
		return lead + generic + tail
	}
}

// optionalNameHint is the hint of a by-name destructuring whose strict target name is not a key or a field of the
// value: mark the name optional (`mark an optional name: ?email`), the name written when it is quotable.
func optionalNameHint(name string) func() string {
	name = hintText(name)
	return func() string {
		if name != "" {
			if h := hint.Fit("mark an optional name: ?" + name); h != "" {
				return h
			}
		}
		return "mark an optional name: ?name"
	}
}

// withHint answers err with the hint h when err is an *errs.Error that has none (a copy: the hook's error is never
// written to), else err unchanged.
func withHint(err error, h func() string) error {
	e, ok := err.(*errs.Error)
	if !ok || e == nil || e.Hint != nil || h == nil {
		return err
	}
	c := *e
	c.Hint = h
	return &c
}

// OperatorHint answers err, the refusal of the operator op written in a script for the operands left and right,
// with the situational hint when the refusal has none: a function operand (the left one when both are) —
// most often a member or a function not called (`s.len + 1`); text + number — a conversion is explicit. The VM
// calls it on its operator path only: an operator a member applies to elements (sum, min) is not one the script
// wrote, so it gets no such hint.
func OperatorHint(err error, op token.Token, left, right Value) error {
	e, ok := err.(*errs.Error)
	if !ok || e == nil || e.Hint != nil || e.Kind != errs.KindInvalidBinaryOperator {
		return err
	}
	switch {
	case IsFunctionValue(left):
		return withHint(err, functionOperandHint(left))
	case IsFunctionValue(right):
		return withHint(err, functionOperandHint(right))
	case op == tokens.Add:
		return withHint(err, textNumberHint(left.Type, right.Type))
	}
	return err
}

// UnaryOperatorHint is OperatorHint for a unary operator (-f, ^f) written in a script.
func UnaryOperatorHint(err error, v Value) error {
	e, ok := err.(*errs.Error)
	if !ok || e == nil || e.Hint != nil || e.Kind != errs.KindInvalidUnaryOperator || !IsFunctionValue(v) {
		return err
	}
	return withHint(err, functionOperandHint(v))
}

// functionAnonymousHint is the hint of a function operand that has no name to call it by.
const functionAnonymousHint = "this is a function: call it to use its result"

// functionOperandHint is the hint of a function f used as an operator operand: call it. A bound member names its
// member (`len is a function: call it, x.len()` — the receiver expression is not known at run time); a named
// function its name; a function that needs arguments is written with an ellipsis (`x.contains(…)`, `f(…)`), one
// that takes none with `()`. A module function (its name is the module's, not the script's binding) and an
// anonymous one get the generic hint.
func functionOperandHint(f Value) func() string {
	// read at the raise: the closure captures the name and the call's spelling, never f (a bound member holds its
	// receiver, a closure its captured values — data the hint never quotes)
	info, ok := f.FuncInfo()
	if !ok {
		return func() string { return "" }
	}
	call := "()"
	if info.Sig.Arity() > 0 {
		call = "(…)"
	}
	name, recv := info.Name, ""
	switch f.Type {
	case value.BoundMember:
		name, recv = (*BoundMember)(f.Ptr).Name, "x."
	case value.BuiltinFunction:
		if strings.Contains(name, ".") {
			name = ""
		}
	}
	name = hintText(name)
	return func() string {
		if name == "" {
			return functionAnonymousHint
		}
		if h := hint.Fit(name + " is a function: call it, " + recv + name + call); h != "" {
			return h
		}
		return functionAnonymousHint
	}
}

// functionEqualityHint is the hint of a function f compared with == / != (or met by a member that would have to
// compare two functions): a bound member is most often a member not called (`s.is_empty == true`), so it names the
// call (functionOperandHint); any other function names the call and identity.
func functionEqualityHint(f Value) func() string {
	if f.Type == value.BoundMember {
		return functionOperandHint(f)
	}
	return func() string { return FunctionEqualityHint }
}

// FunctionEqualityHint is the hint of a function compared with == / != that is not a bound member — also the hint of
// the compile error of a function literal written as an operand of == / !=.
const FunctionEqualityHint = "a function has no equality: call it, or compare identity with f.is_same(g)"

// functionTruthHint is the hint of a function f in a boolean context: a bound member names the call
// (functionOperandHint); any other function names the call, the presence test and the absence fallback — the
// commonest intents of a function tested for truth (`if cb`, `cb && cb(x)`, `cb || default`). The spelling is
// generic: the name the script reads the function by is not known at run time, and the function's own name (its
// static path) is not that name where the test fails (a parameter, a field, a call's result), so quoting it would
// advise a spelling that reads another variable.
func functionTruthHint(f Value) func() string {
	if f.Type == value.BoundMember {
		return functionOperandHint(f)
	}
	return func() string { return FunctionTruthHint }
}

// FunctionTruthHint is the hint of a function, not a bound member, in a boolean context.
const FunctionTruthHint = "call it, test presence with cb != undefined, or write cb ?? fallback for a fallback"

// textNumberHint is the hint of text + a number or a bool (or the other way round): a conversion is explicit.
// Text on the left keeps its type (`s + string(x)`; a string also takes an f-string); a number on the left may
// mean arithmetic, so both conversions are named — the number's own one only where it reads the text (int,
// float, decimal of a string or runes; bytes has no number conversion, a bool none at all). An int beside bytes
// is most often one octet (push, or push_first when it is written first); an int after runes may be one symbol
// (push) or its digits (string).
func textNumberHint(l, r uint8) func() string {
	text := func(t uint8) bool { return t == value.String || t == value.Runes || t == value.Bytes }
	number := func(t uint8) bool {
		return t == value.Int || t == value.Float || t == value.Decimal || t == value.Bool
	}
	var h string
	switch {
	case l == value.Bytes && r == value.Int:
		h = "to add one octet, use push(x)"
	case l == value.Int && r == value.Bytes:
		h = "to add one octet in front, use push_first(x)"
	case l == value.Runes && r == value.Int:
		h = "to add one symbol, use push(x); for the digits, string(x)"
	case l == value.String && number(r):
		h = "convert explicitly: string(x), or an f-string"
	case text(l) && number(r):
		h = "convert explicitly: string(x)"
	case number(l) && text(r):
		conv := ""
		switch l {
		case value.Int:
			conv = "int"
		case value.Float:
			conv = "float"
		case value.Decimal:
			conv = "decimal"
		}
		if conv == "" || r == value.Bytes {
			h = "convert explicitly: string(x)"
		} else {
			h = "convert one side: " + conv + "(s) for a number, string(x) for text"
		}
	default:
		return nil
	}
	return func() string { return h }
}

// readsAsInt reports whether a — text, a float or a decimal — holds an int exactly: text that int() parses, a whole
// float or decimal within int's range. Read at the raise, so a hint naming int() is given only where it keeps the
// value.
//
// PURE by contract.
func readsAsInt(a Value) bool {
	switch a.Type {
	case value.String, value.Runes:
		_, ok := ValueTypes[a.Type].AsInt(a)
		return ok
	case value.Float, value.Decimal:
		_, ok := wholeInt(a)
		return ok
	}
	return false
}

// explicitHint answers the hint naming conv, the explicit conversion of a refused parameter.
//
// PURE by contract.
func explicitHint(conv string) func() string {
	h := "convert explicitly: " + conv
	return func() string { return h }
}

// cutListHint is the hint of cut's / cut_exact's (name) widths given a list of widths a: spread it into the call —
// `x.cut(xs...)` for an array of non-negative ints (a byte or a bool is one too), `x.cut(r.array()...)` for a range
// of them, which is not spread as it is; none for a list holding anything else (a negative int, a non-int), where
// the spread call would raise on an element. A sum past the receiver stays the data's own error.
//
// PURE by contract.
func cutListHint(name string, a Value) func() string {
	if a.Type == value.IntRange {
		r := (*IntRange)(a.Ptr)
		if r.Start < 0 || r.Stop < -1 {
			return nil
		}
		h := hint.Fit("spread it: x." + name + "(r.array()...)")
		return func() string { return h }
	}
	for _, e := range (*Array)(a.Ptr).Elements {
		switch e.Type {
		case value.Int:
			if int64(e.Data) < 0 {
				return nil
			}
		case value.Byte, value.Bool:
		default:
			return nil
		}
	}
	h := hint.Fit("spread it: x." + name + "(xs...)")
	return func() string { return h }
}

// octetsArrayHint is the hint of a bytes parameter given the array xs (OctetsArg): the explicit conversion bytes(xs)
// where every element is an octet the conversion takes (octetElement: an int in [0, 255], a byte, a bool), none
// otherwise — following it would raise.
//
// PURE by contract.
func octetsArrayHint(xs Value) func() string {
	for _, e := range (*Array)(xs.Ptr).Elements {
		if _, ok, _, _ := octetElement(e); !ok {
			return nil
		}
	}
	h := hint.Fit("convert explicitly: bytes(xs)")
	return func() string { return h }
}

// intParamHint is the hint of an int parameter given a (IntArg): int(s) for text, int(f) for a float, int(n) for a
// decimal — where a holds an int exactly (readsAsInt); none otherwise (a fractional number: truncate or round? the
// closure cannot know; a type whose int conversion is no reading of the argument).
//
// PURE by contract.
func intParamHint(a Value) func() string {
	if !readsAsInt(a) {
		return nil
	}
	switch a.Type {
	case value.String, value.Runes:
		return explicitHint("int(s)")
	case value.Float:
		return explicitHint("int(f)")
	}
	return explicitHint("int(n)")
}

// floatParamHint is the hint of a float parameter given a (FloatArg): float(s) for text that reads as a finite
// float; none otherwise (a decimal: float is not exact for most decimals).
//
// PURE by contract.
func floatParamHint(a Value) func() string {
	if a.Type != value.String && a.Type != value.Runes {
		return nil
	}
	f, ok := ValueTypes[a.Type].AsFloat(a)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return explicitHint("float(s)")
}

// decimalParamHint is the hint of a decimal parameter given a (DecimalArg): decimal(s) for text that reads as a
// decimal; none otherwise (a float: not exact as a decimal for most values).
//
// PURE by contract.
func decimalParamHint(a Value) func() string {
	if a.Type != value.String && a.Type != value.Runes {
		return nil
	}
	if _, ok := ValueTypes[a.Type].AsDecimal(a); !ok {
		return nil
	}
	return explicitHint("decimal(s)")
}

// dateParamHint is the hint of a date parameter given a (DateArg): date(s) for YYYY-MM-DD text, date(n) for an
// int of epoch days in 0001-01-01…9999-12-31, t.date() or t.date_in(zone) for a time; none otherwise.
//
// PURE by contract.
func dateParamHint(a Value) func() string {
	switch a.Type {
	case value.String, value.Runes:
		s, _ := a.AsString()
		if _, err := ParseDateText(s); err != nil {
			return nil
		}
		return explicitHint("date(s)")
	case value.Int:
		if _, ok := intTypeAsDate(a); !ok {
			return nil
		}
		return explicitHint("date(n)")
	case value.Time:
		return func() string { return "convert a time with t.date() or t.date_in(zone)" }
	}
	return nil
}

// timeParamHint is the hint of a time parameter given a (TimeArg): time(n) for unix seconds within the time range
// (an int, a float or a decimal), time(d) for a date (midnight UTC), time(s) for text in the canonical grammar; none
// otherwise.
//
// PURE by contract.
func timeParamHint(a Value) func() string {
	switch a.Type {
	case value.Int, value.Float, value.Decimal:
		if _, ok := ValueTypes[a.Type].AsTime(a); !ok {
			return nil
		}
		return explicitHint("time(n)")
	case value.Date:
		return explicitHint("time(d)")
	case value.String, value.Runes:
		s, _ := a.AsString()
		if _, err := ParseTimeText(s); err != nil {
			return nil
		}
		return explicitHint("time(s)")
	}
	return nil
}

// textParamHint is the hint of a text parameter given a (TextArg): string(x) for a number or a bool, whose canonical
// text the conversion writes, the element's name for an enum element (enumNameHint: e.string()); none
// for any other type.
//
// PURE by contract.
func textParamHint(a Value) func() string {
	switch a.Type {
	case value.Int, value.Float, value.Decimal, value.Bool:
		return explicitHint("string(x)")
	case value.Enum:
		return enumNameHint()
	}
	return nil
}

// codePointArgError is the refusal of an int given to a text-match parameter of a text receiver (string, runes): an
// int is no text (not every int is a code point), so the symbol it stands for is written — the hint names rune(n)
// where n is a code point.
//
// PURE by contract.
func codePointArgError(name string, n Value) error {
	e := errs.NewInvalidArgumentTypeError(name, "argument", "text content (symbols, octets, or text)", intTypeName)
	if _, ok := n.AsRune(); ok {
		e.Hint = func() string { return "convert the code point: rune(n)" }
	}
	return e
}

// keyParamType is the declared type of a key parameter of a dict or a record (contains, remove, get, the remove
// builtins, …): text — a rune or a byte is its one-symbol text, as a `string` slot takes them (keyText). An enum
// element is no key: its name is, e.string() (enumKeyHint).
const keyParamType = "string"

// keyArgError is the refusal of a key parameter param of a dict member (contains, remove, …) given k, worded as a
// typed parameter declared keyParamType refuses it: the keys are names, so a number or a bool converts by
// string(k) — the hint names it; none for any other type.
//
// PURE by contract.
func keyArgError(name, param string, k Value) error {
	e := paramTypeError(name, param, keyParamType, k)
	e.Hint = keyParamHint(k)
	return e
}

// keyParamHint is the hint of a key parameter given the key k (keyArgError, the remove builtins): string(k) for a
// number or a bool, the element's name for an enum element (enumKeyHint); none for any other type.
//
// PURE by contract.
func keyParamHint(k Value) func() string {
	switch k.Type {
	case value.Int, value.Float, value.Decimal, value.Bool:
		return func() string { return "convert the key: string(k)" }
	case value.Enum:
		return enumKeyHint()
	}
	return nil
}

// positionHint is the hint of an index position given a (indexArg): a position converts only per type, so the
// conversion is written — for text, a float or a decimal that holds an int exactly (readsAsInt). None otherwise:
// text that is no number, a fractional number (truncate, round? the closure cannot know), or a type whose int
// conversion is no position. A slice bound or step gets sliceHint instead (the slice resolvers replace this one).
//
// PURE by contract.
func positionHint(a Value) func() string {
	if !readsAsInt(a) {
		return nil
	}
	var conv string
	switch a.Type {
	case value.String, value.Runes:
		conv = "int(s)"
	case value.Float:
		conv = "int(f)"
	default:
		conv = "int(n)"
	}
	h := "convert the position: x[" + conv + "]"
	return func() string { return h }
}

// sliceHint is the hint of a slice x[lo:hi] / x[lo:hi:step] whose bound or step is refused as a position (indexArg):
// the slice written again with every part it has — each refused part converted, int(lo), int(hi), int(step) — so
// following it changes nothing but the conversions: `x["0":"2"]` → `x[int(lo):int(hi)]`, `x[0:"2"]` →
// `x[lo:int(hi)]`, `x[::"1"]` → `x[::int(step)]`. An omitted bound stays omitted. None when a refused part does not
// hold an int exactly (readsAsInt), as positionHint. s, e, step are the parts as given (undefined = omitted);
// stepped says whether the slice has a step.
//
// PURE by contract.
func sliceHint(s, e, step Value, stepped bool) func() string {
	var converted []string
	ok := true
	part := func(v Value, name string) string {
		switch v.Type {
		case value.Undefined:
			return ""
		case value.Int, value.Byte, value.Bool:
			return name
		}
		if !readsAsInt(v) {
			ok = false
		}
		converted = append(converted, name)
		return "int(" + name + ")"
	}
	text := "x[" + part(s, "lo") + ":" + part(e, "hi")
	if stepped {
		text += ":" + part(step, "step")
	}
	text += "]"
	if !ok || len(converted) == 0 {
		return nil
	}
	bounds, what := len(converted), "convert the"
	withStep := converted[bounds-1] == "step"
	if withStep {
		bounds--
	}
	switch bounds {
	case 1:
		what += " bound"
	case 2:
		what += " bounds"
	}
	if withStep {
		if bounds > 0 {
			what += " and the"
		}
		what += " step"
	}
	h := hint.Fit(what + ": " + text)
	return func() string { return h }
}

// repeatCountHint is the hint of a sequence's `*` given n — text, a float or a decimal — as its count
// (SeqRepeatOperand): the count converts only per type, so the conversion is written, where n holds an int exactly
// (readsAsInt); none otherwise.
//
// PURE by contract.
func repeatCountHint(n Value) func() string {
	if !readsAsInt(n) {
		return nil
	}
	return func() string { return "convert the count: x.repeat(int(n))" }
}

// keyHint is the hint of a dict or record (receiver type t) key read, written or tested by syntax with the key k, a
// number or a bool (keyText): the keys are text, so the conversion is written — d[string(k)], r[string(k)], or
// string(k) in d for `in`; with an enum element, its name (enumKeyHint: add .string() to the element — neither the
// receiver nor the element is written, as the raise site cannot see how the source spells them). None for any other key type: its text, where
// there is one, is no reading of a key.
//
// PURE by contract.
func keyHint(t uint8, kv Value, in bool) func() string {
	x := "d"
	if t == value.Record {
		x = "r"
	}
	k := kv.Type
	if k == value.Enum {
		return enumKeyHint()
	}
	if !isNumberKey(k) {
		return nil
	}
	h := "convert the key: " + x + "[string(k)]"
	if in {
		h = "convert the key: string(k) in " + x
	}
	return func() string { return h }
}

// enumNameHint is the hint of an enum element given where text is used — a text parameter, `+` with text, a text
// slot, `in` against text: an element becomes text only by rendering, so its name is asked for —
// `use the element's name: add .string() to the element`. The raise site sees the value, never the source around
// it, so the hint spells no expression: the element may be a variable, a loop's element or any other expression,
// and writing one fixed element would be wrong advice there.
//
// PURE by contract.
func enumNameHint() func() string {
	return enumNameSpelled("add .string() to the element")
}

// enumKeyHint is enumNameHint where the element was given as a key of a dict or a record — in every form (index
// read, write, key list, soft, subset access, `in`, a key parameter, get / pick, a dict(pairs) / record(pairs)
// entry): `key by the element's name: add .string() to the element`.
//
// PURE by contract.
func enumKeyHint() func() string {
	return enumKeySpelled("add .string() to the element")
}

// enumNameSpelled is enumNameHint with the name's spelling given — the compiler's, which writes the source
// expression (`string s = e`: e.string()).
//
// PURE by contract.
func enumNameSpelled(spelled string) func() string {
	h := hint.Fit("use the element's name: " + spelled)
	return func() string { return h }
}

// enumKeySpelled is enumKeyHint with the key's spelling given — a group_by / count_by callback's form, where the
// element is the callback's answer (`count_by(x => fn(x).string())`): the callback's shape, never an element.
//
// PURE by contract.
func enumKeySpelled(spelled string) func() string {
	h := hint.Fit("key by the element's name: " + spelled)
	return func() string { return h }
}

// isNumberKey reports whether a key of type k is a number or a bool: no key, but one whose text string(k) writes —
// the keys a key hint converts. Any other type gets no hint: its text, where there is one, is no reading of a key.
func isNumberKey(k uint8) bool {
	switch k {
	case value.Int, value.Float, value.Decimal, value.Bool:
		return true
	}
	return false
}

// entryKeyHint is the hint of an entry [k, v] read by dict(...) / record(...) (ElementsToEntries) whose key k is a
// number or a bool: the conversion written in the entry; an enum element's name (enumKeyHint:
// e.string()). None for any other key type.
//
// PURE by contract.
func entryKeyHint(kv Value) func() string {
	k := kv.Type
	if k == value.Enum {
		return enumKeyHint()
	}
	if !isNumberKey(k) {
		return nil
	}
	return func() string { return "convert the key: [string(k), v]" }
}

// groupKeyHint is the hint of group_by / count_by (name) whose callback, called in the form arity (1: the element,
// 2: index and element), answered a number or a bool (of type k) as a key: the conversion written around the
// callback in that form; an enum element's name, fn(x).string() (enumKeySpelled: the callback answers the element,
// so the callback is written, not the element). None for any other result type.
//
// PURE by contract.
func groupKeyHint(name string, arity int, k uint8) func() string {
	if k == value.Enum {
		if arity == 2 {
			return enumKeySpelled(name + "((i, x) => fn(i, x).string())")
		}
		return enumKeySpelled(name + "(x => fn(x).string())")
	}
	if !isNumberKey(k) {
		return nil
	}
	h := "convert the key: " + name + "(x => string(fn(x)))"
	if arity == 2 {
		h = "convert the key: " + name + "((i, x) => string(fn(i, x)))"
	}
	return func() string { return h }
}

// intInTextError is the refusal of an int tested with `in` against text (a string or runes): an int is no text (not
// every int is a code point), so the symbol it stands for is written — the hint names rune(n), the code point's
// symbol.
//
// PURE by contract.
func intInTextError() error {
	e := errs.NewInvalidArgumentTypeError("in", "argument", "text content (symbols, octets, or text)", intTypeName)
	e.Hint = func() string { return "convert the code point: rune(n) in s" }
	return e
}

// enumInTextError is the refusal of an enum element x tested with `in` against text (a string, runes: kind
// textArgKind; bytes: octetArgKind): an element is no text — its name is, e.string() (enumNameHint).
//
// PURE by contract.
func enumInTextError(kind string, x Value) error {
	e := errs.NewInvalidArgumentTypeError("in", "argument", kind, x.TypeName())
	e.Hint = enumNameHint()
	return e
}

// intInBytesError is the refusal of an int tested with `in` against bytes: an int is no text (contains takes none),
// so the octet it stands for is written — the hint names byte(n) where n is an octet (0…255).
//
// PURE by contract.
func intInBytesError(n Value) error {
	e := errs.NewInvalidArgumentTypeError("in", "argument", octetArgKind, intTypeName)
	if k := int64(n.Data); k >= 0 && k <= 255 {
		e.Hint = func() string { return "convert the octet: byte(n) in s" }
	}
	return e
}

// conversionDefault is the trailing default a conversion's hint shows: a literal of the target type where one is
// short, else the word default.
func conversionDefault(name string) string {
	switch name {
	case "int":
		return "0"
	case "float":
		return "0.0"
	case "decimal":
		return "0d"
	case "bool":
		return "false"
	}
	return "default"
}

// ConversionDefaultHint is the hint of a failed conversion name whose member form exists on the value: the member
// form takes a trailing default (`the member form takes a default: x.int(0)`).
func ConversionDefaultHint(name string) func() string {
	return func() string {
		return hint.Fit("the member form takes a default: x." + name + "(" + conversionDefault(name) + ")")
	}
}

// conversionMemberHint answers err, raised by the conversion member id called with no default, with
// ConversionDefaultHint when it is a conversion error without a hint.
func conversionMemberHint(err error, id member.ID) error {
	if e, ok := err.(*errs.Error); ok && e != nil && e.Kind == errs.KindConversion {
		return withHint(err, ConversionDefaultHint(id.String()))
	}
	return err
}

// freeConversionCountHint is the hint of a free conversion name called with a default (`int("x", 0)`): the default
// is the member form's — given only when the value's type is a core type that has that member (an undefined value
// has every one).
func freeConversionCountHint(name string, t uint8) func() string {
	id := member.Lookup(name)
	if id == member.Unknown || !member.IsConversion(id) || moduleDefs[t] != nil || IsExtensionType(t) || !hasMemberOrProperty(t, name) {
		return nil
	}
	return func() string {
		return hint.Fit("the default belongs to the member form: x." + name + "(" + conversionDefault(name) + ")")
	}
}

// functionCountHint is the hint of a member name refused for its argument count when its FIRST argument was a
// function (first, read at the raise): an element function — one that accepts one argument — goes to the function
// form, name_by or name_if on the receiver's type t (for an `_in_place` name base_by_in_place or base_if_in_place);
// a pair function — one that needs two — given to sort / rsort (+ `_in_place`) is a comparator, which goes to
// sort_with (comparatorHint), and gets no other hint: a _by or _if member calls a two-argument function with
// (index, element), which would answer silently wrong. None for a module, when the first argument is no function
// (a function further on is some other slot's: `x.first(1, f)`), or without such a twin.
func functionCountHint(t uint8, name string, first functionArg) func() string {
	if moduleDefs[t] != nil {
		return nil
	}
	switch first {
	case pairFunction:
		return comparatorHint(t, name)
	case elementFunction:
	default:
		return nil
	}
	return func() string {
		base, suffix := name, ""
		if b, ok := strings.CutSuffix(name, "_in_place"); ok {
			base, suffix = b, "_in_place"
		}
		byName, ifName := base+"_by"+suffix, base+"_if"+suffix
		by, ifs := hasMemberOrProperty(t, byName), hasMemberOrProperty(t, ifName)
		switch {
		case by && ifs:
			return hint.Fit("a function goes to " + byName + " or " + ifName)
		case by:
			return hint.Fit("a function goes to " + byName)
		case ifs:
			return hint.Fit("a function goes to " + ifName)
		}
		return ""
	}
}

// comparatorHint is the hint of sort, rsort, sort_in_place or rsort_in_place (name) given a function that needs two
// arguments — a comparator: sort_with (sort_with_in_place for the in-place twins) on the receiver's type t, with the
// comparator of the member's order (`a < b` ascending, `a > b` descending). None for any other name, or where t has
// no sort_with.
func comparatorHint(t uint8, name string) func() string {
	var target, cmp string
	switch name {
	case "sort":
		target, cmp = "sort_with", "a < b"
	case "rsort":
		target, cmp = "sort_with", "a > b"
	case "sort_in_place":
		target, cmp = "sort_with_in_place", "a < b"
	case "rsort_in_place":
		target, cmp = "sort_with_in_place", "a > b"
	default:
		return nil
	}
	return func() string {
		if !hasMemberOrProperty(t, target) {
			return ""
		}
		return "a comparator goes to " + target + ", as (a, b) => " + cmp
	}
}

// reverseSortHint is the hint of sort / sort_in_place, which take no argument, refused for its count when given ONE
// argument, the bool true (oneTrue: `xs.sort(true)`, a reverse flag): the descending twin rsort / rsort_in_place on
// the receiver's type t. None for any other name, argument or count (`sort(false)` asks for no descending order),
// for a module, or where t has no such twin.
func reverseSortHint(t uint8, name string, oneTrue bool) func() string {
	if !oneTrue || (name != "sort" && name != "sort_in_place") || moduleDefs[t] != nil {
		return nil
	}
	return func() string {
		if !hasMemberOrProperty(t, "r"+name) {
			return ""
		}
		return "for descending order, use r" + name
	}
}

// oneTrue reports whether the arguments are exactly one bool, true (read at the raise; the slice itself is never
// kept).
func oneTrue(args []Value) bool {
	return len(args) == 1 && args[0].Type == value.Bool && args[0].Data != 0
}

// functionArg is what a function argument is to the hints that send it to a function form, read at the raise from
// the function's pair (arity, variadic) — the slice and the function itself are never kept.
type functionArg uint8

const (
	notAFunction    functionArg = iota // no value of the type function (a host callable included)
	elementFunction                    // accepts one argument (a variadic one included): an element callback
	pairFunction                       // needs two arguments: a comparator, or an (index, element) callback
	otherFunction                      // accepts neither one nor two arguments
)

// functionArgOf answers what v is to the function-form hints (functionArg).
func functionArgOf(v Value) functionArg {
	if !IsFunctionValue(v) {
		return notAFunction
	}
	return functionArgPair(v.Arity(), v.IsVariadic())
}

// functionArgPair is functionArgOf of a function of the pair (arity, variadic).
func functionArgPair(arity int, variadic bool) functionArg {
	accepts := func(k int) bool { return k == arity || variadic && k > arity } // as CallbackForm
	switch {
	case accepts(1):
		return elementFunction
	case accepts(2):
		return pairFunction
	}
	return otherFunction
}

// firstFunction answers what the first argument is to the function-form hints (functionArgOf; read at the raise,
// the slice itself is never kept).
func firstFunction(args []Value) functionArg {
	if len(args) == 0 {
		return notAFunction
	}
	return functionArgOf(args[0])
}

// callbackShape is the argument form a callback slot calls its function with, for the hints of a slot given
// something else.
type callbackShape uint8

const (
	shapeElement     callbackShape = iota // the element, or (index, element)
	shapeEntry                            // a dict's: the key, or (key, value)
	shapeReduce                           // reduce: (acc, element), or (acc, index, element)
	shapeEntryReduce                      // a dict's reduce: (acc, key), or (acc, key, value)
	shapePair                             // sort_with: (a, b)
)

// callbackTypeError is the refusal of a callback slot given a non-function, with the hint of a function literal of
// the slot's form. pos is the declared parameter's name; the refusal is worded as a typed parameter's.
func callbackTypeError(name, pos string, got Value, s callbackShape) error {
	e := paramTypeError(name, pos, "function", got)
	example := "x => …"
	switch s {
	case shapeReduce, shapeEntryReduce:
		example = "(acc, x) => …"
	case shapePair:
		example = "(a, b) => …"
	}
	e.Hint = func() string { return "pass a function, for example " + example }
	return e
}

// callbackFormError is the refusal of a callback slot given a function of neither accepted form (expected spells
// the forms, "f/1 or f/2"), with the hint naming the arguments the callback takes. A function is of the parameter's
// type whatever its shape, so the refusal is of the value: invalid_value.
func callbackFormError(name, pos, expected string, got Value, s callbackShape) error {
	e := errs.NewInvalidValueError("(" + name + ") argument " + pos + " expects type " + expected + ", got " + got.TypeName())
	var forms string
	switch s {
	case shapeElement:
		forms = "x => …, or (i, x) => …"
	case shapeEntry:
		forms = "k => …, or (k, v) => …"
	case shapeReduce:
		forms = "(acc, x) => …, or (acc, i, x) => …"
	case shapeEntryReduce:
		forms = "(acc, k) => …, or (acc, k, v) => …"
	case shapePair:
		forms = "(a, b) => …"
	}
	e.Hint = func() string { return "write the callback as " + forms }
	return e
}

// NotCallableError is the not_callable refusal of a call of v, with the hint of a part read for a value that has
// parts (`a(1)` meant `a[1]`): an array, text, a range, a dict or a record. The call's argument is not kept, so the
// spelling is generic.
func NotCallableError(v Value) error {
	e := errs.NewNotCallableError(v.TypeName())
	switch v.Type {
	case value.Array, value.String, value.Runes, value.Bytes, value.IntRange:
		e.Hint = func() string { return "to read a part, write x[i]" }
	case value.Dict, value.Record:
		e.Hint = func() string { return "to read a part, write x[key]" }
	}
	return e
}

// notMutableError is the not_mutable refusal of the mutating member name on an immutable v, with the hint of a
// mutable copy: x.copy() on an array, runes, bytes or a dict; a record has no members, so its copy is the free
// copy(x).
func notMutableError(name string, v Value) error {
	e := errs.NewNotMutableError(name, v.TypeName())
	switch v.Type {
	case value.Array, value.Runes, value.Bytes, value.Dict:
		e.Hint = func() string { return "copy it first: x.copy()" }
	case value.Record:
		e.Hint = func() string { return "copy it first: copy(x)" }
	}
	return e
}

// FrozenArgError is the not_mutable refusal of a frozen argument v, the parameter pos of name, that the call would
// change (a rand.generator it draws from: array.shuffle's g, uuid.v4's g) — a frozen value changes nothing it holds,
// argument or receiver. No hint: what to pass instead depends on where the frozen value came from.
func FrozenArgError(name, pos string, v Value) error {
	e := errs.NewNotMutableError(name, v.TypeName())
	e.Message = "(" + name + ") argument " + pos + " is a frozen " + v.TypeName() + ": the call changes it"
	return e
}

// notResizableError is the not_resizable refusal of the member name — one that can change its receiver's length —
// on a view v (slice_view, a chunk_view chunk), whose position and length are fixed, with the hint of the
// constructor of v's type, which materializes it: x = array(x), x = bytes(x), x = runes(x).
func notResizableError(name string, v Value) error {
	e := errs.NewNotResizableError(name)
	var ctor string
	switch v.Type {
	case value.Array:
		ctor = "array"
	case value.Bytes:
		ctor = "bytes"
	case value.Runes:
		ctor = "runes"
	}
	if ctor != "" {
		e.Hint = func() string { return hint.Fit("copy it first: x = " + ctor + "(x)") }
	}
	return e
}

// endDefaultError is the refusal of a function given as the trailing default of first, last, min, max, sum or avg
// (name) on type t: a function is never their default — it raises at the argument, whatever the receiver holds.
// The hint names the function form where one runs, for an element function (one that accepts one argument, read
// at the raise — functionArgOf): first_if / last_if; min_by / max_by, or on a type without them through array();
// map(fn) before sum / avg, through array() where the type has no map. Any other function gets no hint: those forms
// call a two-argument function with (index, element), which would answer silently wrong.
func endDefaultError(t uint8, name string, got Value) error {
	e := paramTypeError(name, "default", "", got)
	e.Message = "(" + name + ") argument default expects a default value (not a function), got " + DeclaredTypeName(got) // a role, not a declared type
	if functionArgOf(got) != elementFunction {
		return e
	}
	e.Hint = func() string {
		switch name {
		case "first", "last":
			if hasMemberOrProperty(t, name+"_if") {
				return "a function is a test: use " + name + "_if"
			}
		case "min", "max":
			if hasMemberOrProperty(t, name+"_by") {
				return "a function goes to " + name + "_by"
			}
			if hasMemberOrProperty(t, "array") && hasMemberOrProperty(value.Array, name+"_by") {
				return "compare by a function with xs.array()." + name + "_by(fn)"
			}
		case "sum", "avg":
			if hasMemberOrProperty(t, "map") {
				return "map the elements first: xs.map(fn)." + name + "()"
			}
			if hasMemberOrProperty(t, "array") {
				return "map the elements first: xs.array().map(fn)." + name + "()"
			}
		}
		return ""
	}
	return e
}

// checkEndDefault refuses a function as the trailing default of first, last, min, max, sum or avg (endDefaultError);
// nil for no default or any other value — a host callable included — which is answered as-is when the receiver is
// empty.
func checkEndDefault(v Value, name string, args []Value) error {
	if len(args) == 1 && IsFunctionValue(args[0]) {
		return endDefaultError(v.Type, name, args[0])
	}
	return nil
}

// emptyDefaultHint is the hint of a member with no value to answer on an empty receiver (or, for first_if /
// last_if, with no passing element): the trailing default. A member taking a function first (min_by, first_if)
// shows it before the default.
func emptyDefaultHint(name string) func() string {
	return func() string {
		if strings.HasSuffix(name, "_by") || strings.HasSuffix(name, "_if") {
			return hint.Fit("pass a default: " + name + "(fn, default)")
		}
		return hint.Fit("pass a default: " + name + "(default)")
	}
}

// FreeMinMaxOneHint is the hint of the free min / max (name) given one value that is not a sequence: compare two or
// more values, or call the member of a collection.
func FreeMinMaxOneHint(name string) func() string {
	return func() string {
		return hint.Fit(name + " of values needs two or more: " + name + "(a, b); for a collection use xs." + name + "()")
	}
}

// FreeMinMaxEmptyHint answers err, the refusal of the free min / max (name) read as a sequence, with the hint of an
// empty sequence's not_found replaced: the free form takes no default, so the hint names the member form's. Any other
// error is answered unchanged.
func FreeMinMaxEmptyHint(err error, name string) error {
	if e, ok := err.(*errs.Error); !ok || e == nil || e.Kind != errs.KindNotFound {
		return err
	}
	return replaceHint(err, func() string { return hint.Fit("use the member form for a default: xs." + name + "(default)") })
}

// SpreadEmptyHint answers err, the refusal of a call of the free min / max whose spread left no argument at all (so
// the dispatcher's count refusal: no body ran), with the hint naming the member form, whose default answers an empty
// collection, when err has none. The caller decides the callee (by its value); name is only the hint's text.
func SpreadEmptyHint(err error, name string) error {
	return withHint(err, func() string { return hint.Fit("for a collection use xs." + name + "(default)") })
}

// locatorMissHint is the hint of a locator's miss: the trailing default, or the membership test asked first —
// x in xs for the value forms, contains_if for the test forms.
func locatorMissHint(name string) func() string {
	return func() string {
		if strings.HasSuffix(name, "_if") {
			return hint.Fit("pass a default: " + name + "(fn, default), or test first: xs.contains_if(fn)")
		}
		return hint.Fit("pass a default: " + name + "(x, default), or test first: x in xs")
	}
}

// UnpackCountHint is the hint of a destructuring whose value has more or fewer positions than its targets.
const UnpackCountHint = "mark an optional position ?y, or collect the rest with ...rest"

func unpackCountHint() string { return UnpackCountHint }

// DeclaredUnpackCountHint is UnpackCountHint for a destructuring that declares its targets by type (`any a, any b =
// xs`): the targets written declared.
const DeclaredUnpackCountHint = "mark an optional position any ?y, or collect the rest with any ...rest"

// DeclaredUnpackCountHintFor is DeclaredUnpackCountHint for targets that all declare typ (`int a, int b = xs`): the
// optional position written with it; the rest stays `any`, the type of the extra parts being unknown.
func DeclaredUnpackCountHintFor(typ string) string {
	if typ == "" || typ == "any" {
		return DeclaredUnpackCountHint
	}
	if h := hint.Fit("mark an optional position " + typ + " ?y, or collect the rest with any ...rest"); h != "" {
		return h
	}
	return DeclaredUnpackCountHint
}

// DeclaredUnpackHint gives err — a destructuring's unpack_count refusal — the hint of a list that declares its targets
// by type (DeclaredUnpackCountHintFor typ); any other error is answered as it is.
func DeclaredUnpackHint(err error, typ string) error {
	if e, ok := err.(*errs.Error); ok && e.Kind == errs.KindUnpackCount {
		h := DeclaredUnpackCountHintFor(typ)
		e.Hint = func() string { return h }
	}
	return err
}

// ModuleGrantHint is the hint of a world module imported without a grant: the host's grant call — the compiler's
// half on the Script (compile), the VM's half on the VM (vm true).
func ModuleGrantHint(name string, vm bool) func() string {
	return func() string {
		owner := "Script"
		if vm {
			owner = "VM"
		}
		if hint.Quotable(name) {
			if h := hint.Fit("grant the module: " + owner + ".SetAllowedModules(\"" + name + "\") or AllowAllModules()"); h != "" {
				return h
			}
		}
		return "grant the module: " + owner + ".SetAllowedModules(name) or AllowAllModules()"
	}
}
