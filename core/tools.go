package core

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
	"github.com/jokruger/kavun/internal/timetext"
)

// MutabilityNameHook answers a container's type name by its mutability: name for a mutable value, immutableName
// for an immutable one ("array" / "immutable-array").
func MutabilityNameHook(name, immutableName string) func(Value) string {
	return func(v Value) string {
		if v.Immutable {
			return immutableName
		}
		return name
	}
}

// readCutWidths reads the widths of cut / cut_exact against a receiver of length positions and answers where each
// piece ends: one end per width, in order, then — for cut (exact false) — length itself, the piece that holds what
// remains. Each argument is one width, an int parameter (IntArg); a member never unpacks a collection (P-11), so an
// array or a range of widths raises invalid_argument_type with the hint to spread it (cutListHint). A negative width
// raises invalid_value; a width past what remains raises index_out_of_bounds, as a strict slice bound does; for
// cut_exact, positions left over after the last width raise invalid_value.
func readCutWidths(name string, args []Value, length int, exact bool) ([]int, error) {
	ends := make([]int, 0, len(args)+1)
	at := 0
	for _, a := range args {
		w, err := IntArg(name, "widths", a)
		if err != nil {
			if a.Type == value.Array || a.Type == value.IntRange {
				e := paramTypeError(name, "widths", "int", a)
				e.Hint = cutListHint(name, a)
				return nil, e
			}
			return nil, err
		}
		switch {
		case w < 0:
			return nil, errs.NewInvalidValueError(fmt.Sprintf("(%s) width %d at position %d is negative", name, w, at))
		case w > int64(length-at):
			return nil, errs.NewSliceBoundError(name, fmt.Sprintf("width %d at position %d out of range: %d remain of length %d", w, at, length-at, length))
		}
		at += int(w)
		ends = append(ends, at)
	}
	if !exact {
		return append(ends, length), nil
	}
	if at != length {
		return nil, errs.NewInvalidValueError(fmt.Sprintf("(%s) the widths cover %d of %d positions: %d left over", name, at, length, length-at))
	}
	return ends, nil
}

// readChunkSize reads chunk's / chunk_view's single argument (the dispatcher guarantees it): an int-valued size of
// at least 1.
func readChunkSize(name string, args []Value) (int64, error) {
	size, err := IntArg(name, "n", args[0])
	if err != nil {
		return 0, err
	}
	if size < 1 {
		return 0, errs.NewInvalidValueError("chunk size must be positive")
	}
	return size, nil
}

// readSliceArgs reads the member form's optional (start[, end]) as the two bounds the Slice hook takes — undefined
// standing for an omitted bound, exactly like the operator's a[i:] / a[:j] / a[:]. A given bound is an int
// parameter (IntArg), answered as an int.
func readSliceArgs(name string, args []Value) (Value, Value, error) {
	if len(args) > 2 {
		return Undefined, Undefined, ErrArgCount
	}
	s, e := Undefined, Undefined
	if len(args) > 0 && args[0].Type != value.Undefined {
		i, err := IntArg(name, "start", args[0])
		if err != nil {
			return Undefined, Undefined, err
		}
		s = IntValue(i)
	}
	if len(args) > 1 && args[1].Type != value.Undefined {
		i, err := IntArg(name, "end", args[1])
		if err != nil {
			return Undefined, Undefined, err
		}
		e = IntValue(i)
	}
	return s, e, nil
}

// SliceSoft marks the soft bounds of a slice, x[?lo:?hi]: a soft bound out of range is clamped instead of raising,
// and bounds against the step's direction answer the empty slice when either is soft (seq.ResolveSlice). Its bits
// are the Op1 bits of the Slice and SliceStep instructions (bytecode.SliceSoftLow, bytecode.SliceSoftHigh).
type SliceSoft uint8

const (
	SliceSoftLow  SliceSoft = 1 << iota // the start bound is soft, x[?lo:hi]
	SliceSoftHigh                       // the end bound is soft, x[lo:?hi]
)

// ResolveSliceBounds parses a (start, end) bound pair — undefined meaning omitted, a given bound an int position
// (indexArg) — and resolves it against the length by the slice rule (seq.ResolveSlice): negative bounds count from
// the end, a strict bound out of range or strict bounds against the direction raise index_out_of_bounds, a soft
// bound clamps. The answer is the first position and the exclusive stop, start <= end. name is the operation, for
// the errors ("slice" for the Slice hook). Every Slice hook — an embedder's too — resolves its bounds through it, so
// the rule and its errors are the same on every type.
func ResolveSliceBounds(name string, s, e Value, soft SliceSoft, length int) (int, int, error) {
	si, ei, err := readSliceBounds(name, s, e)
	if err != nil {
		return 0, 0, replaceHint(err, sliceHint(s, e, Undefined, false))
	}
	si, ei, err = seq.ResolveSlice(name, si, s.Type != value.Undefined, soft&SliceSoftLow != 0, ei, e.Type != value.Undefined, soft&SliceSoftHigh != 0, 0, int64(length))
	if err != nil {
		return 0, 0, err
	}
	return int(si), int(ei), nil
}

// readSliceBounds reads a (start, end) bound pair as int positions (indexArg); an undefined bound is omitted and
// reads as 0 (the caller passes the omission on to the resolver). A refused bound's error has no hint: the caller
// gives it the slice's (sliceHint), which writes every part of the slice.
func readSliceBounds(name string, s, e Value) (int64, int64, error) {
	var si, ei int64
	var err error
	if s.Type != value.Undefined {
		if si, err = indexArg(name, "start", s); err != nil {
			return 0, 0, err
		}
	}
	if e.Type != value.Undefined {
		if ei, err = indexArg(name, "end", e); err != nil {
			return 0, 0, err
		}
	}
	return si, ei, nil
}

// readSliceStep reads the step of a stepped slice a[s:e:step]: an int position (indexArg), never zero. A refused
// step's error has no hint: the caller gives it the slice's (sliceHint).
func readSliceStep(stepVal Value) (int64, error) {
	step, err := indexArg("slice step", "step", stepVal)
	if err != nil {
		return 0, err
	}
	if step == 0 {
		return 0, errs.NewSliceStepZeroError()
	}
	return step, nil
}

// ResolveSliceStep parses a stepped slice a[s:e:step] and resolves it against the length by the slice rule
// (seq.ResolveSlice); the bounds and the step are int positions (indexArg), the step non-zero. The answer is the
// first position, the exclusive stop (-1 past position 0 for a negative step), and the step: the positions are
// start, start+step, … while before the stop. Every SliceStep hook resolves its bounds through it. The answered step
// is capped to ±max(length, 1): a larger one selects at most the first position all the same, and the cap keeps a
// hook's `i += step` loop from overflowing.
func ResolveSliceStep(s, e, stepVal Value, soft SliceSoft, length int) (int, int, int, error) {
	step, err := readSliceStep(stepVal)
	if err != nil {
		return 0, 0, 0, replaceHint(err, sliceHint(s, e, stepVal, true))
	}
	si, ei, err := readSliceBounds("slice", s, e)
	if err != nil {
		return 0, 0, 0, replaceHint(err, sliceHint(s, e, stepVal, true))
	}
	si, ei, err = seq.ResolveSlice("slice", si, s.Type != value.Undefined, soft&SliceSoftLow != 0, ei, e.Type != value.Undefined, soft&SliceSoftHigh != 0, step, int64(length))
	if err != nil {
		return 0, 0, 0, err
	}
	limit := max(int64(length), 1)
	step = min(max(step, -limit), limit)
	return int(si), int(ei), int(step), nil
}

// resolveIndex parses an element index — an int position (indexArg), negative counting from the end — and checks it
// against the length. name is the operation, for the errors ("index access", "index assign"); an index out of range
// is reported as written, never normalised.
func resolveIndex(name string, index Value, length int) (int, error) {
	written, err := indexArg(name, "index", index)
	if err != nil {
		return 0, err
	}
	i, ok := seq.NormalizeIndex(written, int64(length))
	if !ok {
		return 0, errs.NewIndexOutOfBoundsError(name, int(written), length)
	}
	return int(i), nil
}

// readEditPos reads a positional edit's slot (insert's position): an int parameter (IntArg), negative counting from
// the end, and out of [0, length] raises. The dispatcher
// guarantees the slot (the template's first parameter).
func readEditPos(name string, args []Value, length int) (int, error) {
	i, err := IntArg(name, "i", args[0])
	if err != nil {
		return 0, err
	}
	orig := i
	if i < 0 {
		i += int64(length)
	}
	if i < 0 || i > int64(length) {
		return 0, errs.NewIndexOutOfBoundsError(name, int(orig), length)
	}
	return int(i), nil
}

// readSpliceRange reads splice's (start[, count]) against the length and answers the edited span [start, end).
// start counts from the end when negative and must land in [0, length]; count must be non-negative and is clamped
// to what remains; both default to "the rest". name is the calling member, so each twin reports itself.
func readSpliceRange(name string, args []Value, length int) (int, int, error) {
	start := 0
	if len(args) > 0 {
		arg, err := IntArg(name, "start", args[0])
		if err != nil {
			return 0, 0, err
		}
		start = int(arg)
		if start < 0 {
			start += length
		}
		if start < 0 || start > length {
			return 0, 0, errs.NewIndexOutOfBoundsError(name+", start index", int(arg), length)
		}
	}
	count := length - start
	if len(args) > 1 {
		arg, err := IntArg(name, "delete_count", args[1])
		if err != nil {
			return 0, 0, err
		}
		if arg < 0 {
			return 0, 0, errs.NewInvalidValueError("(" + name + ") delete count must be non-negative")
		}
		if arg < int64(count) {
			count = int(arg)
		}
	}
	return start, start + count, nil
}

// readElemCallback reads the single callback argument of a per-element member (map, flat_map, for_each): one
// function called with the element (f/1) or, when it does not accept one argument, the (index, element) pair
// (f/2) — the fewest form wins (CallbackForm). param is the declared parameter's name (fn, pred), which a refusal
// names. The dispatcher guarantees the one argument.
func readElemCallback(vm VM, name, param string, args []Value) (*ElemCallback, error) {
	fn := args[0]
	if !fn.IsCallable() {
		return nil, callbackTypeError(name, param, fn, shapeElement)
	}
	return newElemCallback(vm, name, param, fn, shapeElement)
}

// callbackCheck is readElemCallback's check of the test pred (args[0]) of the member name alone, for a member that
// checks its parameters in order before it reads its trailing default (withDefault's earlier).
func callbackCheck(vm VM, name string, args []Value) error {
	_, err := readElemCallback(vm, name, "pred", args)
	return err
}

// textLayoutArgs reads parse_time's / parse_date's parameters on a text receiver, declared
// `string layout[, T ?default]` (T the type parsed, time or date): the layout through TextArg — text, a rune or a
// byte, as its string —, then the default (convDefault). It answers the arguments with the layout as a string and
// the default read: a new slice, args is never mutated.
func textLayoutArgs(name, t string, args []Value) ([]Value, error) {
	if len(args) > 2 {
		return nil, ErrArgCount // the default is the last parameter
	}
	layout, err := TextArg(name, "layout", args[0])
	if err != nil {
		return nil, err
	}
	args, err = withDefault(args, 1, convDefault(name, t), nil)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(args)
	out[0] = NewStringValue(layout)
	return out, nil
}

// readEntryCallback is readElemCallback for a dict's per-entry members: the callback gets the key, or (key, value)
// when it does not accept one argument — the same forms, named for a dict in the refusals' hints.
func readEntryCallback(vm VM, name, param string, args []Value) (*ElemCallback, error) {
	fn := args[0]
	if !fn.IsCallable() {
		return nil, callbackTypeError(name, param, fn, shapeEntry)
	}
	return newElemCallback(vm, name, param, fn, shapeEntry)
}

// readElemCallbacks reads the functions of sort_by / rsort_by, every argument one element callback (CallbackForm
// (1, 2): the element, else (index, element)); a non-function or a function of neither form raises at its own
// position (fn, then more), before the receiver is read. The dispatcher guarantees at least one.
func readElemCallbacks(vm VM, name string, args []Value) ([]*ElemCallback, error) {
	cbs := make([]*ElemCallback, len(args))
	for i, fn := range args {
		pos := seq.ArgName(i, "fn", "more")
		if !fn.IsCallable() {
			return nil, callbackTypeError(name, pos, fn, shapeElement)
		}
		arity, ok := CallbackForm(fn, 1, 2)
		if !ok {
			return nil, callbackFormError(name, pos, "f/1 or f/2", fn, shapeElement)
		}
		cbs[i] = &ElemCallback{vm: vm, fn: fn, arity: arity}
	}
	return cbs, nil
}

// readReduceArgs reads reduce(acc, f): the initial accumulator and a function called with (acc, element) (f/2)
// when it accepts two arguments, else with (acc, index, element) (f/3) when it accepts three (CallbackForm). The
// dispatcher guarantees the two arguments.
func readReduceArgs(vm VM, args []Value) (Value, *ReduceCallback, error) {
	return readReduceArgsOf(vm, args, shapeReduce)
}

// readEntryReduceArgs is readReduceArgs for a dict's reduce: (acc, key), else (acc, key, value) — the same forms,
// named for a dict in the refusals' hints.
func readEntryReduceArgs(vm VM, args []Value) (Value, *ReduceCallback, error) {
	return readReduceArgsOf(vm, args, shapeEntryReduce)
}

// readReduceArgsOf is readReduceArgs with the shape the refusals' hints name.
func readReduceArgsOf(vm VM, args []Value, s callbackShape) (Value, *ReduceCallback, error) {
	acc, fn := args[0], args[1]
	if !fn.IsCallable() {
		return Undefined, nil, callbackTypeError("reduce", "fn", fn, s)
	}
	arity, ok := CallbackForm(fn, 2, 3)
	if !ok {
		return Undefined, nil, callbackFormError("reduce", "fn", "f/2 or f/3", fn, s)
	}
	return acc, &ReduceCallback{vm: vm, fn: fn, arity: arity}, nil
}

// ReduceCallback is a reduce callback read once per member call by readReduceArgs. Like ElemCallback it reuses
// one argument buffer for every call. The buffer holds the accumulator while a call runs — the only time anything
// is allocated during a reduce — so a reduce with a callback that does not copy it onto the stack (argsOnStack)
// makes the buffer a root (PushRootFixed): the accumulator is part of what the run holds without a root of its own.
type ReduceCallback struct {
	vm    VM
	fn    Value
	arity int      // 2 or 3
	buf   [3]Value // the callee never retains or mutates its arguments
}

// Call calls the callback for the element e at index i: f/2 receives (acc, element), f/3 (acc, index, element).
func (c *ReduceCallback) Call(acc Value, i int, e Value) (Value, error) {
	c.buf[0] = acc
	if c.arity == 3 {
		c.buf[1] = IntValue(int64(i))
		c.buf[2] = e
		return c.fn.Call(c.vm, c.buf[:3])
	}
	c.buf[1] = e
	return c.fn.Call(c.vm, c.buf[:2])
}

// argsOnStack reports whether the callback is a script function without a rest, whose arguments the VM copies onto
// the run's operand stack before it charges anything — where the memory walk sees the accumulator while the call
// runs. Any other callable (a builtin, a bound member, a host closure, a script function whose rest array is charged
// before the arguments are pushed) reads them from buf, which the reduce then registers as a root (PushRootFixed).
func (c *ReduceCallback) argsOnStack() bool {
	return c.fn.Type == value.CompiledFunction && !(*CompiledFunction)(c.fn.Ptr).VarArgs
}

// CallEntry is Call for a map, whose element is its key: f/2 receives (acc, key), f/3 (acc, key, value).
func (c *ReduceCallback) CallEntry(acc Value, k Value, val Value) (Value, error) {
	c.buf[0] = acc
	c.buf[1] = k
	if c.arity == 3 {
		c.buf[2] = val
		return c.fn.Call(c.vm, c.buf[:3])
	}
	return c.fn.Call(c.vm, c.buf[:2])
}

// mergeMaps merges two maps of string to Value by copying all entries from both maps into a new map, charged to vm
// for the operation name before it is made (the map is sized for both: its estimate is both, keys shared). If a key
// exists in both maps, the value from the second map overwrites the value from the first map. The result is always
// a new map, never one of the operands: the value built on it is independent of both.
func mergeMaps(vm VM, name string, a, b map[string]Value) (map[string]Value, error) {
	if err := Charge(vm, name, MapFootprint(len(a)+len(b), 0)); err != nil {
		return nil, err
	}
	result := make(map[string]Value, len(a)+len(b))
	maps.Copy(result, a)
	maps.Copy(result, b)
	return result, nil
}

// CallbackForm picks the argument count a callback fn is called with: the FEWEST k in fewest..most that fn
// accepts by its pair (arity N, variadic), where accepts(k) is k == N, or variadic and k > N. ok is false when it
// accepts none of them. The pair alone decides — never the body, never the callable's kind — so a script function,
// a builtin and a bound member with the same pair are called the same way: an element callback (1, 2) takes
// func(x), func(x, ...a), func(...a), min, int or s.contains as f/1 and only func(i, x) as f/2. A lambda is the one
// way to call a callable in another form (choose it, reorder, fix or drop arguments).
func CallbackForm(fn Value, fewest, most int) (k int, ok bool) {
	arity, variadic := fn.Arity(), fn.IsVariadic()
	for k := fewest; k <= most; k++ {
		if k == arity || (variadic && k > arity) {
			return k, true
		}
	}
	return 0, false
}

// ElemCallback is a per-element callback read once per member call (readElemCallback, newElemCallback): f/1
// receives the element, f/2 the (index, element) pair. It reuses one argument buffer for every call, which is
// sound because a callee never retains or mutates its arguments (docs/conventions.md).
type ElemCallback struct {
	vm    VM
	fn    Value
	arity int      // 1 or 2
	buf   [2]Value // the argument buffer
}

// newElemCallback validates a per-element callback argument fn, already known to be callable: it is called with
// the element (f/1) when it accepts one argument, else with the (index, element) pair (f/2) when it accepts two,
// and refused otherwise (CallbackForm).
func newElemCallback(vm VM, name, param string, fn Value, s callbackShape) (*ElemCallback, error) {
	arity, ok := CallbackForm(fn, 1, 2)
	if !ok {
		return nil, callbackFormError(name, param, "f/1 or f/2", fn, s)
	}
	return &ElemCallback{vm: vm, fn: fn, arity: arity}, nil
}

// Call calls the callback for the element e at index i: f/1 receives the element, f/2 (index, element).
func (c *ElemCallback) Call(i int, e Value) (Value, error) {
	if c.arity == 2 {
		c.buf[0] = IntValue(int64(i))
		c.buf[1] = e
		return c.fn.Call(c.vm, c.buf[:2])
	}
	c.buf[0] = e
	return c.fn.Call(c.vm, c.buf[:1])
}

// CallEntry is Call for a map, whose element is its key: f/1 receives the key, f/2 (key, value).
func (c *ElemCallback) CallEntry(k Value, val Value) (Value, error) {
	c.buf[0] = k
	if c.arity == 2 {
		c.buf[1] = val
		return c.fn.Call(c.vm, c.buf[:2])
	}
	return c.fn.Call(c.vm, c.buf[:1])
}

// Test is Call for a test (the _if family and the quantifiers): the callback's answer read as a truth value.
func (c *ElemCallback) Test(i int, e Value) (bool, error) {
	res, err := c.Call(i, e)
	if err != nil {
		return false, err
	}
	return res.IsTrue()
}

// TestEntry is Test for a map: CallEntry's answer read as a truth value.
func (c *ElemCallback) TestEntry(k Value, val Value) (bool, error) {
	res, err := c.CallEntry(k, val)
	if err != nil {
		return false, err
	}
	return res.IsTrue()
}

// What one argument of a match member is on a receiver that is not an array — the expected type of
// refuseArrayArgs's refusal.
const (
	textArgKind  = "text content (symbols, octets, or text)" // string, runes: the in operator
	octetArgKind = "text content (octets, symbols, or text)" // bytes: the in operator
	rangeArgKind = "int (the element type)"                  // range
	keyArgKind   = "a key (text, rune or byte)"              // dict
)

// refuseArrayArgs is the refusal of an array argument on a receiver whose argument is one thing an array is not
// (text, a range, a dict): a member never unpacks a collection, so the first array among args raises with the
// hint to spread it (seq.ErrArrayArgument). recv names the receiver in the suggested call ("s" → s.contains(xs...));
// "" for a slot that takes exactly one value (index's x, replace's old and new), where there is nothing to spread
// into. name is the member called; expected one of the kinds above — or, for a member declared by a function
// header, the declared type (`string`, `int`), with params the declared parameters the arguments bind
// (seq.ArgName): the refusal is then worded as a typed parameter's and names the parameter.
func refuseArrayArgs(name, expected, recv string, args []Value, params ...string) error {
	for i, a := range args {
		if a.Type == value.Array {
			spread := ""
			if recv != "" {
				spread = recv + "." + name
			}
			if len(params) == 0 {
				return seq.ErrArrayArgument(name, expected, spread)
			}
			e := paramTypeError(name, seq.ArgName(i, params...), expected, a)
			e.Hint = errs.AsError(seq.ErrArrayArgument(name, expected, spread)).Hint
			return e
		}
	}
	return nil
}

// matchValueKind is what an element argument of an array's value form is: any value but a function, which is a
// test and goes to the _if form (functionAsValueError).
const matchValueKind = "a value to match"

// functionAsValueError is the refusal of a function given to a value form's parameter param — a function is a test,
// never a value to match — with the hint naming the test form test. expected is the parameter's declared type
// (`string` on a dict, `int` on a range), or matchValueKind where the declared type is `any` (an array's element).
func functionAsValueError(name, param, expected, test string, a Value) *errs.Error {
	e := paramTypeError(name, param, expected, a)
	if expected == matchValueKind { // a role, not a declared type
		e.Message = fmt.Sprintf("(%s) argument %s expects %s, got %s", name, param, expected, DeclaredTypeName(a))
	}
	e.Hint = func() string { return "a function is a test: use " + test }
	return e
}

// operatorRefusal is the invalid_binary_operator of an operator a type declines for this operand (`array - int`);
// hint names the member that does the job (`- is not defined on a collection: use remove`).
func operatorRefusal(op token.Token, left, right Value, hint string) error {
	e := errs.NewInvalidBinaryOperatorError(op.String(), left.TypeName(), right.TypeName())
	e.Hint = func() string { return hint }
	return e
}

// undefinedOperandHint is the hint of every operator refused for an undefined operand: undefined answers questions
// about itself (==, !=, ??, membership as the element, truthiness), and an operator that needs its value raises —
// the way out is to test for it or to replace it (x ?? v).
const undefinedOperandHint = "undefined has no value: test for it with == / !=, or supply a fallback with ??"

// undefinedOperandRefusal is the invalid_binary_operator of an operator with an undefined operand (left and right
// as written). An error operand outranks it: the pair is then refused as an error operand is, without the hint.
func undefinedOperandRefusal(op token.Token, left, right Value) error {
	if left.Type == value.Error || right.Type == value.Error {
		return errs.NewInvalidBinaryOperatorError(op.String(), left.TypeName(), right.TypeName())
	}
	return operatorRefusal(op, left, right, undefinedOperandHint)
}

// undefinedUnaryRefusal is the invalid_unary_operator of a unary operator on undefined, with the same hint.
func undefinedUnaryRefusal(op token.Token, v Value) error {
	e := errs.NewInvalidUnaryOperatorError(op.String(), v.TypeName())
	e.Hint = func() string { return undefinedOperandHint }
	return e
}

// collectionSubRefusal is `-` on a collection (array, string, runes, bytes, dict): the operator is not defined —
// removal is the member remove, whose readings one operand cannot state. The caller applies the universal
// operator rules first (an undefined or an error operand raises through its own hook).
func collectionSubRefusal(v, other Value) error {
	return operatorRefusal(tokens.Sub, v, other, "- is not defined on a collection: use remove")
}

// inTestRefusal is the `in` operator given a function operand: an operator operand is always a value, never a
// test; with tests (the receiver has contains_if and any) the hint names them — a record has no members, so it
// gets none.
func inTestRefusal(tests bool) error {
	e := errs.NewInvalidValueError("(in) an operator operand is always a value")
	if tests {
		e.Hint = func() string { return "to test the elements, use contains_if(f) or any(f)" }
	}
	return e
}

// submapDeferred is the refusal of a dict or record operand where a dict or a record reads keys (`in`, contains):
// the submap reading is not implemented. The hint spells the entry test, which reads every receiver and operand
// this refusal meets (a record operand through dict(m), a record receiver through `in` and r[k]) and tests the
// key's presence before its value, so an entry holding undefined is not matched by a missing key.
func submapDeferred(name string) error {
	e := errs.NewNotImplementedError("(" + name + ") the submap reading is deferred")
	e.Hint = func() string { return "test each entry: dict(m).all((k, v) => k in d && d[k] == v)" }
	return e
}

// mapAnsweredUndefined and mapAnsweredSequence are the refusals of a text map (string, runes, bytes) whose
// callback answered no element: map is 1:1 (the message says so), and the hint names flat_map, which drops or
// concatenates.
func mapAnsweredUndefined(name string) error {
	e := errs.NewInvalidValueError("(" + name + ") the callback answered undefined (map is 1:1)")
	e.Hint = func() string { return "to drop an element, use flat_map" }
	return e
}

func mapAnsweredSequence(name string) error {
	e := errs.NewInvalidValueError("(" + name + ") the callback answered a sequence (map is 1:1)")
	e.Hint = func() string { return "to concatenate the sequences, use flat_map" }
	return e
}

// textJSONRefusal is the refusal of text (string, runes) holding octets that are not symbols at the JSON boundary:
// JSON text is UTF-8, so an octet escape has nowhere to go (json_encoding).
func textJSONRefusal(typeName string) error {
	e := errs.NewJSONEncodingError("(" + typeName + ") text holding octets that are not symbols has no JSON form")
	e.Hint = func() string { return "encode its octets as bytes: json.encode(s.bytes())" }
	return e
}

// fillRunHint is the hint of a run given as the fill of pad_start / pad_end (oneSymbol, oneOctet).
const fillRunHint = "a run fill hides a truncation rule: build the run and concat it"

// anchoredFunctionHint is the hint of a function given to an anchored member (has_prefix, remove_suffix, …): the
// element at the member's own end, tested by a call.
func anchoredFunctionHint(suffix bool) string {
	if suffix {
		return "to test the last element, write f(xs.last())"
	}
	return "to test the first element, write f(xs.first())"
}

// pushTextHint is the hint of a sequence given to text's push / push_first / insert (and their _in_place twins,
// name being the member called): the member that adds text there. "" for any other name.
func pushTextHint(name string) string {
	base, twin := strings.CutSuffix(name, "_in_place")
	suffix := ""
	if twin {
		suffix = "_in_place"
	}
	switch base {
	case "push":
		return "a sequence never reads as one element here: to add text, use concat" + suffix
	case "push_first":
		return "a sequence never reads as one element here: to add text, use concat_first" + suffix
	case "insert":
		return "a sequence never reads as one element here: to insert text, use splice" + suffix + "(i, 0, text)"
	}
	return ""
}

// isTextValue reports whether a is what a text parameter (declared `string`, `runes` or `bytes`) takes: text — a string,
// runes, bytes — or a symbol — a rune, a byte (docs/language.md § typed variables: each converts to the other).
func isTextValue(a Value) bool {
	switch a.Type {
	case value.String, value.Runes, value.Bytes, value.Rune, value.Byte:
		return true
	}
	return false
}

// textParam is the type check of the text parameter param of name, declared typ (`string`, or `runes` on a runes
// receiver, whose pieces it reads): nil for text (isTextValue), else the refusal worded as the declared slot's
// (paramTypeError), with the hint that follows the value: a function names the test form test (none when ""), an
// array the call that spreads it on the receiver recv (`s` → s.contains(xs...); "" for a slot that takes one value:
// pass one value), an int that is a code point its rune (`rune(n)`) — on bytes (typ `bytes`), an int that is an
// octet its byte (`byte(n)`), an enum element its name (`e.string()`: enumNameHint). Nothing is built
// unless a is refused.
func textParam(name, param, typ, test, recv string, a Value) error {
	if isTextValue(a) {
		return nil
	}
	e := paramTypeError(name, param, typ, a)
	switch {
	case a.Type == value.Array:
		spread := ""
		if recv != "" {
			spread = recv + "." + name
		}
		e.Hint = errs.AsError(seq.ErrArrayArgument(name, typ, spread)).Hint
	case a.Type == value.Int && typ == bytesTypeName:
		if n := int64(a.Data); n >= 0 && n <= 255 {
			e.Hint = func() string { return "convert the octet: byte(n)" }
		}
	case a.Type == value.Int:
		if _, ok := a.AsRune(); ok {
			e.Hint = func() string { return "convert the code point: rune(n)" }
		}
	case IsFunctionValue(a) && test != "":
		e.Hint = func() string { return "a function is a test: use " + test }
	case a.Type == value.Enum:
		e.Hint = enumNameHint()
	}
	return e
}

// textParams is textParam over args, the arguments that bind params in order (a rest binding every argument past
// the named ones: seq.ArgName); the first refusal wins, as a script function's parameters are checked in order.
func textParams(name, typ, test, recv string, args []Value, params ...string) error {
	for i, a := range args {
		if err := textParam(name, seq.ArgName(i, params...), typ, test, recv, a); err != nil {
			return err
		}
	}
	return nil
}

// textSymbols answers the symbols of a, an argument textParam accepted: a rune itself, a byte its octet's symbol
// (text.OctetRune), text decoded — runes as they are, a string or bytes symbol by symbol, an undecodable octet its
// escape. On every text receiver alike: runes whose escapes would spell a symbol as text stay that many symbols, as
// the match members read them (textMatchArg), so string and runes answer one way.
func textSymbols(a Value) []rune {
	switch a.Type {
	case value.Rune:
		return []rune{rune(a.Data)}
	case value.Byte:
		return []rune{text.OctetRune(byte(a.Data))}
	case value.Runes:
		return (*Runes)(a.Ptr).Elements
	case value.Bytes:
		return text.DecodeOctets((*Bytes)(a.Ptr).Elements)
	}
	rs, _ := a.AsRunes()
	return rs
}

// oneSymbol reads the text parameter param of name, declared typ, that takes exactly one symbol (a pad's fill, a
// trim set's member, contains_only's set, pick's default): the type checked by textParam (test and recv as there),
// then the value — text of one symbol, a rune, a byte —; text of another length raises invalid_value, with hint where
// it is not nil.
func oneSymbol(name, param, typ, test, recv string, a Value, hint func() string) (rune, error) {
	if err := textParam(name, param, typ, test, recv, a); err != nil {
		return 0, err
	}
	rs := textSymbols(a)
	if len(rs) != 1 {
		e := errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s expects one symbol, got %s of %d symbols", name, param, DeclaredTypeName(a), len(rs)))
		e.Hint = hint
		return 0, e
	}
	return rs[0], nil
}

// oneSymbolHint is the hint of a text of several symbols where every argument is one symbol (the trim set).
func oneSymbolHint() string { return "one argument is one symbol: write the symbol as 'x'" }

// textSymbolSet reads the trim family's set on a text receiver (string, runes: typ), declared `typ ...set`: every
// argument one symbol (oneSymbol; a function names the test form test, a longer text gets the hint to write one
// symbol per argument).
func textSymbolSet(name, typ, test string, args []Value) ([]rune, error) {
	set := make([]rune, 0, len(args))
	for i, a := range args {
		r, err := oneSymbol(name, seq.ArgName(i, "set"), typ, test, "s", a, oneSymbolHint)
		if err != nil {
			return nil, err
		}
		set = append(set, r)
	}
	return set, nil
}

// anchoredParams is the parameter check of the anchored members on a text receiver (has_prefix, has_suffix,
// remove_prefix, remove_suffix, + _in_place), declared `typ x, typ ...more`: textParams, except that a function —
// there is no test form — gets the hint to test the element at the member's own end (anchoredFunctionHint).
func anchoredParams(name, typ string, args []Value, suffix bool) error {
	for i, a := range args {
		param := seq.ArgName(i, "x", "more")
		if IsFunctionValue(a) {
			e := paramTypeError(name, param, typ, a)
			e.Hint = func() string { return anchoredFunctionHint(suffix) }
			return e
		}
		if err := textParam(name, param, typ, "", "s", a); err != nil {
			return err
		}
	}
	return nil
}

// textRunSet reads a set of runs from arguments textParams accepted (the match members, split, split_once, the
// anchored pair on runes): a symbol (a rune, a byte) is a run of one, a text its symbols, so one set may mix them.
func textRunSet(name string, args []Value) ([][]rune, error) {
	runs := make([][]rune, 0, len(args))
	for _, a := range args {
		run, _, err := runesMatchArg(name, a)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// textConcatParams is the parameter check of concat / concat_first (+ _in_place) on a text receiver (string, runes:
// typ), declared `typ ...xs`: an argument is what the + operator accepts — text or a symbol (isTextValue); a refused
// one is worded as the declared slot's, an array with the hint to spread it, an int — a number to +, never text —
// with the hint to write the symbol as a rune or add it by code point with push (the element verb of the member
// called), an enum element with its name (e.string(): enumNameHint).
func textConcatParams(name, typ, push string, args []Value) error {
	for i, a := range args {
		if isTextValue(a) {
			continue
		}
		e := paramTypeError(name, seq.ArgName(i, "xs"), typ, a)
		switch a.Type {
		case value.Array:
			e.Hint = errs.AsError(seq.ErrArrayArgument(name, typ, "s."+name)).Hint
		case value.Int:
			e.Hint = errs.AsError(seq.ErrConcatInt(name, typ, push)).Hint
		case value.Enum:
			e.Hint = enumNameHint()
		}
		return e
	}
	return nil
}

// codePointRangeError is the refusal of an int given to the parameter param of name that reads it as one symbol (a
// rune slot: push's, insert's, splice's items) where it is no code point: invalid_value, naming the parameter.
func codePointRangeError(name, param string, n Value) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s reads an int as one symbol and it must be a valid code point, got %d", name, param, int64(n.Data)))
}

// runeItems reads the items of push, push_first and insert (+ _in_place) on a text receiver, declared
// `rune ...items`: each argument exactly one symbol, as a declared rune slot stores it — a rune; an int that is a
// code point (else invalid_value); a byte as text (its octet's symbol). Any other type is refused, worded as the
// slot's: a piece of text with the hint naming the member that adds text (pushTextHint), an array with the call that
// spreads it — s.name(xs...), or with call (`(i, xs...)`, insert's) the whole parameter list. A bool is no symbol: a
// rune slot takes none. The symbols are appended to dst (the caller's buffer: the result itself, or a twin's stack
// array; nil for a fresh slice), so reading them allocates nothing of its own.
func runeItems(dst []rune, name string, args []Value, call string) ([]rune, error) {
	for i, a := range args {
		switch a.Type {
		case value.Rune:
			dst = append(dst, rune(a.Data))
			continue
		case value.Byte:
			dst = append(dst, text.OctetRune(byte(a.Data)))
			continue
		case value.Int:
			r, ok := a.AsRune()
			if !ok {
				return nil, codePointRangeError(name, seq.ArgName(i, "items"), a)
			}
			dst = append(dst, r)
			continue
		}
		e := paramTypeError(name, seq.ArgName(i, "items"), "rune", a)
		switch a.Type {
		case value.Array:
			if call == "" {
				e.Hint = errs.AsError(seq.ErrArrayArgument(name, "rune", "s."+name)).Hint
			} else {
				e.Hint = errs.AsError(seq.ErrArrayArgumentCall(name, "rune", "s", call)).Hint
			}
		case value.String, value.Runes, value.Bytes:
			if h := pushTextHint(name); h != "" {
				e.Hint = func() string { return h }
			}
		}
		return nil, e
	}
	return dst, nil
}

// textItems is the parameter check of splice's (+ _in_place) items on a text receiver, declared
// `typ | rune ...items`: text or a symbol — a rune, a byte, an int that is a code point (else invalid_value); any
// other type is refused, worded as the slot's, an array with the hint to spread it into the call.
func textItems(name, typ string, args []Value) error {
	for i, a := range args {
		if isTextValue(a) {
			continue
		}
		if a.Type == value.Int {
			if _, ok := a.AsRune(); !ok {
				return codePointRangeError(name, seq.ArgName(i, "items"), a)
			}
			continue
		}
		e := paramTypeError(name, seq.ArgName(i, "items"), typ+" | rune", a)
		if a.Type == value.Array {
			e.Hint = errs.AsError(seq.ErrArrayArgumentCall(name, typ, "s", "(start, n, xs...)")).Hint
		}
		return e
	}
	return nil
}

// endDefault is withDefault's reader of the `typ ?default` of the member name on type t (first, last, min, max, …
// of a text: a rune): convDefault's, a function refused with the hint of an end member's function default
// (endDefaultError) where it has one.
func endDefault(t uint8, name, typ string) func(Value) (Value, error) {
	read := convDefault(name, typ)
	return func(a Value) (Value, error) {
		d, err := read(a)
		if err != nil {
			if e := errs.AsError(err); e != nil && IsFunctionValue(a) {
				e.Hint = errs.AsError(endDefaultError(t, name, a)).Hint
			}
			return Undefined, err
		}
		return d, nil
	}
}

// withDefault reads the trailing default of a member declared `[, T ?default]` at position at of args, when given:
// undefined as it is, any other value through read — the declared type's reader, which refuses another type
// (invalid_argument_type naming `default`) and answers an accepted value converted. The parameters are read in order,
// as a script function's are checked at the call: earlier (nil when the default is the only parameter) checks the
// parameters before the default — a refusal of one of them wins —, then the default is read, whether a miss happens
// or not, before the member does its work. The answer is the arguments with the read default in place: a new slice,
// args is never mutated.
func withDefault(args []Value, at int, read func(Value) (Value, error), earlier func() error) ([]Value, error) {
	if len(args) > at+1 {
		return nil, ErrArgCount // the default is the last parameter
	}
	if earlier != nil {
		if err := earlier(); err != nil {
			return nil, err
		}
	}
	if len(args) <= at || args[at].Type == value.Undefined {
		return args, nil
	}
	d, err := read(args[at])
	if err != nil {
		return nil, err
	}
	out := slices.Clone(args)
	out[at] = d
	return out, nil
}

// componentsError is the one refusal of a components input — a record or a dict (from, its type name) converted to
// a time, a date or a range (to: time(r), date(r), range(r) and the dict's time() / date() / range()): the map is the
// conversion's input, so an unknown key, a missing required one and a part of the wrong type raise kind conversion,
// worded as bytes(xs) / dict(pairs) word an element they cannot read (`cannot convert record to time: r.month is
// float, not an int`).
func componentsError(from, to, detail string) *errs.Error {
	return errs.NewConversionError(from, to, detail)
}

// componentPart names the part key of a components input of type from as a script reads it: `r.key` for a record,
// `d["key"]` for a dict.
func componentPart(from, key string) string {
	if from == recordTypeName {
		return "r." + key
	}
	return "d[" + strconv.Quote(key) + "]"
}

// componentInt reads the int part key of a components input (componentsError): an int, a byte or a bool, as an int
// parameter reads them (IntArg); another type raises conversion, with IntArg's hint where following it keeps the
// value (int(f) of a whole float, int(s) of int text).
func componentInt(from, to, key string, v Value) (int64, error) {
	if key == "month" {
		if e, ok := EnumOf(v); ok && e == CalendarMonth && v.Data != enumTypeOrdinal {
			return int64(v.Data) + 1, nil // the month itself: its one counterpart (P-26), d.month() as answered
		}
	}
	n, err := IntArg(to, key, v)
	if err != nil {
		e := componentsError(from, to, fmt.Sprintf("%s is %s, not an int", componentPart(from, key), DeclaredTypeName(v)))
		if ae := errs.AsError(err); ae != nil {
			e.Hint = ae.Hint
		}
		return 0, e
	}
	return n, nil
}

// componentYear reads the year of a components input of type from converted to (date, time): an int, 1970 when
// absent; a year outside 1…9999 is no year of a date or a time, so the conversion refuses it (conversion), where a
// month or a day the calendar refuses is the calendar's check (invalid_value).
func componentYear(from, to string, m map[string]Value) (int, error) {
	v, ok := m["year"]
	if !ok {
		return 1970, nil
	}
	n, err := componentInt(from, to, "year", v)
	if err != nil {
		return 0, err
	}
	if n < timetext.MinYear || n > timetext.MaxYear {
		return 0, componentsError(from, to, fmt.Sprintf("%s %d out of range %d..%d", componentPart(from, "year"), n, timetext.MinYear, timetext.MaxYear))
	}
	return int(n), nil
}

// WithDefault is withDefault for the natives outside core — the builtin modules' functions and the members of their
// owned types — so a trailing default is read one way everywhere.
func WithDefault(args []Value, at int, read func(Value) (Value, error), earlier func() error) ([]Value, error) {
	return withDefault(args, at, read, earlier)
}

// ConvDefault is convDefault for the natives outside core: the reader of a default declared `[t ?default]`, t a
// type name core's registry knows (a builtin or a module-owned type).
func ConvDefault(name, t string) func(Value) (Value, error) {
	return convDefault(name, t)
}

// intDefault is withDefault's reader of an `int ?default` of the member name: an int (a byte, a bool converted), with
// the hint of a function given to an end member (endDefaultError) where it has one.
func intDefault(t uint8, name string) func(Value) (Value, error) {
	return func(a Value) (Value, error) {
		n, err := IntArg(name, "default", a)
		if err != nil {
			if e := errs.AsError(err); e != nil && IsFunctionValue(a) {
				e.Hint = errs.AsError(endDefaultError(t, name, a)).Hint
			}
			return Undefined, err
		}
		return IntValue(n), nil
	}
}

// convDefault is withDefault's reader of the default of the member name declared `[t ?default]` (a conversion to t,
// a text's first answering a rune, …): a t, stored as a declared slot stores it — an accepted type converted (an int
// to a float, a rune to a string), any other refused (invalid_argument_type naming `default`).
func convDefault(name, t string) func(Value) (Value, error) {
	return func(a Value) (Value, error) {
		ts, err := NewTypeSet(false, t)
		if err != nil {
			return Undefined, err
		}
		return ts.Store(a, StoreSite{Form: StoreArgument, Func: name, Name: "default"})
	}
}

// textDefault is withDefault's reader of a `string ?default` of the member name: text (runes, bytes, a rune, a byte
// converted to a string).
func textDefault(name string) func(Value) (Value, error) {
	return func(a Value) (Value, error) {
		s, err := TextArg(name, "default", a)
		if err != nil {
			return Undefined, err
		}
		return NewStringValue(s), nil
	}
}

// locatorAnswer is the uniform answer of the locators (index / index_last / index_if / index_last_if): a position
// answers itself; a miss (idx < 0) raises not_found unless the caller supplied the trailing default, which is
// answered as-is — never an in-band sentinel like -1, which negative indexing would silently accept. name is the
// member called, for the error.
// PURE by contract.
func locatorAnswer(name string, idx int, dflt []Value) (Value, error) {
	if idx >= 0 {
		return IntValue(int64(idx)), nil
	}
	return locatorMiss(name, dflt)
}

// locatorMiss is a locator's miss: the trailing default when given, else not_found with the hint naming the default
// and the membership test.
// PURE by contract.
func locatorMiss(name string, dflt []Value) (Value, error) {
	if len(dflt) == 1 {
		return dflt[0], nil
	}
	detail := "the value is not found"
	if strings.HasSuffix(name, "_if") {
		detail = "no element passes the test"
	}
	e := errs.NewNotFoundError(name, detail)
	e.Hint = locatorMissHint(name)
	return Undefined, e
}

// emptySeqResult is the one answer for "this member has no value to give, because the sequence is empty":
// first/last/min/max/sum/avg. It raises not_found, like every other selection whose data holds no answer, unless the
// caller supplied the member form's trailing default — the same opt-out the conversions use (`"bad".int(0)`).
// PURE by contract.
func emptySeqResult(name string, args []Value) (Value, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	e := errs.NewNotFoundError(name, "empty sequence")
	e.Hint = emptyDefaultHint(name)
	return Undefined, e
}

// noPassResult is the one answer of first_if / last_if when no element passes the test (an empty receiver
// included): it raises like first() / last() on an empty sequence — the same kind, not_found — unless the
// caller supplied the trailing default, which is answered as-is.
// PURE by contract.
func noPassResult(name string, dflt []Value) (Value, error) {
	if len(dflt) == 1 {
		return dflt[0], nil
	}
	e := errs.NewNotFoundError(name, "no element passes the test")
	e.Hint = emptyDefaultHint(name)
	return Undefined, e
}

// SeqRepeatOperand reads the right operand of a sequence v's `*` as a repeat count, so `x * n` is `x.repeat(n)`. The
// count converts per type only: an int, a byte and a bool (0 / 1, as in every syntax slot that takes an int) are
// counts, held to repeat's contract — non-negative — with the same results. Text, a float and a decimal are refused
// whatever their value (not every text reads as an int, not every float is whole): invalid_binary_operator, its hint
// writing the conversion. Any other operand type is not a count, so the operator is not a `*` of this receiver at
// all: the caller declines (a `false` second result) into its ordinary invalid-operator path, which delegates to the
// operand's reflected hook (an embedder type may answer it) and otherwise raises invalid_binary_operator.
// PURE by contract.
func SeqRepeatOperand(v, other Value) (int, bool, error) {
	var n int64
	switch other.Type {
	case value.Int, value.Byte, value.Bool: // a bool is the count 0 / 1
		n = int64(other.Data)
	case value.String, value.Runes, value.Float, value.Decimal:
		e := errs.NewInvalidBinaryOperatorError("*", v.TypeName(), other.TypeName())
		e.Hint = repeatCountHint(other)
		return 0, true, e
	default:
		return 0, false, nil
	}
	if n < 0 {
		// operand validation must be catchable by recover()
		return 0, true, errs.NewInvalidValueError(fmt.Sprintf("(*) repeat count must be non-negative, got %d", n))
	}
	return int(n), true, nil
}

// parseRepeatCount validates and extracts the count argument for a `repeat` method.
// Its one int argument is guaranteed by the dispatcher; a negative count raises.
func parseRepeatCount(name string, args []Value) (int, error) {
	n, err := IntArg(name, "n", args[0])
	if err != nil {
		return 0, err
	}
	if n < 0 {
		// argument validation must be catchable by recover()
		return 0, errs.NewInvalidValueError(fmt.Sprintf("(%s) repeat count must be non-negative, got %d", name, n))
	}
	return int(n), nil
}

// MapToSortedEntries materializes a map's conversion elements — its entries — as [[k, v], ...] in canonical
// key-sorted order, so the two directions of the sequence<->map boundary round-trip up to that ordering. The
// entries are charged to vm for the operation name before they are made (EntriesFootprint); the sorted key list is
// a transient buffer bounded by the map, never held.
func MapToSortedEntries(vm VM, name string, m map[string]Value) ([]Value, error) {
	if err := Charge(vm, name, EntriesFootprint(len(m))); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	entries := make([]Value, len(keys))
	for i, k := range keys {
		entries[i] = NewArrayValue([]Value{NewStringValue(k), m[k]}, false)
	}
	return entries, nil
}

// ElementsToRunes converts an element container's content to symbols for the conversion name (string, runes): each
// element is converted as the scalar conversion rune(e) converts it — a rune as itself; an int by value, a code
// point stored and anything outside the rune domain raising conversion naming the element and the range, never
// wrapped (the conversion refuses, so the kind is the conversion's — as rune(n)'s); any other
// element through its own rune conversion (a byte's symbol). A bool has none (a rune is a unit of text, not a
// number), so it fails the conversion as rune(true) does. All-or-nothing: an element with no rune conversion fails
// the whole conversion (a conversion error), with no partial result and no substituted placeholder.
//
// PURE by contract.
func ElementsToRunes(name string, elems []Value) ([]rune, error) {
	rs := make([]rune, len(elems))
	for i, e := range elems {
		switch e.Type {
		case value.Int:
			n, _ := e.AsInt()
			if !text.IntInRuneDomain(n) {
				return nil, elementRangeConvError(arrayTypeName, name, i, runeRangeDetail(n))
			}
			rs[i] = rune(n)
			continue
		}
		r, ok := e.AsRune()
		if !ok {
			return nil, errs.NewConversionError(arrayTypeName, name, "")
		}
		rs[i] = r
	}
	return rs, nil
}

// ElementsToBytes is ElementsToRunes' octet twin (bytesStoreValue's reading, octetElement): an int, or a bool as
// 0 / 1, stores in [0, 255] and raises conversion naming the element and the range outside it; an element with no
// octet fails the whole conversion (a conversion error naming the element).
//
// PURE by contract.
func ElementsToBytes(name string, elems []Value) ([]byte, error) {
	bs := make([]byte, len(elems))
	for i, e := range elems {
		b, ok, n, outside := octetElement(e)
		if outside {
			return nil, elementRangeConvError(arrayTypeName, name, i, byteRangeDetail(n))
		}
		if !ok {
			return nil, errs.NewConversionError(arrayTypeName, name, fmt.Sprintf("element %d is %s, not an octet", i, e.TypeName()))
		}
		bs[i] = b
	}
	return bs, nil
}

// octetElement reads one element of an array read as octets — by the conversion bytes(xs); OctetsArg reads no
// array, it only asks here whether bytes(xs) would answer, for its hint — as a store into a bytes element reads it
// (bytesStoreValue): an int, or a bool as 0 / 1, in [0, 255] — outside it outside is true and n the int, never
// wrapped; any other element through its own byte conversion (a byte, an ASCII rune or an escape) — ok false when
// it has none (text, a float, …).
//
// PURE by contract.
func octetElement(e Value) (b byte, ok bool, n int64, outside bool) {
	switch e.Type {
	case value.Int, value.Bool:
		n, _ = e.AsInt()
		if n < 0 || n > 255 {
			return 0, false, n, true
		}
		return byte(n), true, n, false
	}
	b, ok = e.AsByte()
	return b, ok, 0, false
}

// elementRangeConvError is the refusal of the list conversion to (bytes, runes, string) of a from (array, range)
// whose element i is an int with no counterpart in to's element type (detail, byteRangeDetail / runeRangeDetail):
// conversion, naming the element and the range — the conversion refuses, so the kind is the conversion's, as
// byte(300)'s is; a store into an element slot raises invalid_value instead (byteRangeError).
//
// PURE by contract.
func elementRangeConvError(from, to string, i int, detail string) error {
	return errs.NewConversionError(from, to, fmt.Sprintf("element %d: %s", i, detail))
}

// byteRangeError is the refusal of an int n outside [0, 255] stored into a bytes element or read as one octet by
// the operation name (index assign, bytes, push, insert, index, in): invalid_value naming the range — an element
// store checks, never wraps.
//
// PURE by contract.
func byteRangeError(name string, n int64) error {
	return errs.NewInvalidValueError("(" + name + ") " + byteRangeDetail(n))
}

// byteRangeDetail is the one wording of an int outside [0, 255] where a byte is stored: the element stores' and
// the declared byte slot's (TypeSet.Store).
func byteRangeDetail(n int64) string {
	return fmt.Sprintf("byte value out of range [0, 255]: %d", n)
}

// runeRangeError is byteRangeError's runes twin: n outside the rune domain (not a code point).
//
// PURE by contract.
func runeRangeError(name string, n int64) error {
	return errs.NewInvalidValueError("(" + name + ") " + runeRangeDetail(n))
}

// runeRangeDetail is byteRangeDetail's runes twin: n outside the rune domain.
func runeRangeDetail(n int64) string {
	return fmt.Sprintf("rune value out of range (not a code point): %d", n)
}

// elementsConvResult answers an array's element-list conversion name (string, runes, bytes, dict, record) given the
// reading's error (ElementsToRunes / ElementsToBytes / ElementsToEntries) and its result: an element that does not
// convert answers the trailing
// default when one is given — a value out of range included — and raises otherwise (a conversion error).
//
// PURE by contract.
func elementsConvResult(args []Value, err error, res func() Value) (Value, error) {
	if len(args) > 1 {
		return Undefined, ErrArgCount
	}
	if err == nil {
		return res(), nil
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return Undefined, err
}

// ElementsToEntries reads a sequence as the map of the conversion name (dict, record): each element must be EXACTLY
// a 2-element array (an entry) — any other element fails, including a 2-element text sequence, so a misread never
// silently becomes a map. The key is read as a key written in syntax is (keyText): text, or a rune or a byte as its
// one-symbol text; a number, a bool and every other type fail — a number's text depends on its format, so the
// conversion is written, [string(k), v] (the hint of a number or a bool key). Later entries overwrite earlier ones,
// the same last-wins rule as merging maps. A failure is a conversion error naming the element.
//
// PURE by contract.
func ElementsToEntries(name string, elems []Value) (map[string]Value, error) {
	m := make(map[string]Value, len(elems))
	for i, e := range elems {
		if e.Type != value.Array {
			return nil, errs.NewConversionError(arrayTypeName, name, fmt.Sprintf("element %d is %s, not a [key, value] entry", i, e.TypeName()))
		}
		entry := (*Array)(e.Ptr).Elements
		if len(entry) != 2 {
			return nil, errs.NewConversionError(arrayTypeName, name, fmt.Sprintf("element %d has %d elements, not a [key, value] entry", i, len(entry)))
		}
		k, ok := keyText(entry[0])
		if !ok {
			err := errs.NewConversionError(arrayTypeName, name, fmt.Sprintf("the key of entry %d is %s, not text", i, entry[0].TypeName()))
			err.Hint = entryKeyHint(entry[0])
			return nil, err
		}
		m[k] = entry[1]
	}
	return m, nil
}

// ConvMember implements the uniform conversion-member shape x.T([default]): zero or one argument; a failed
// conversion answers the default when one is supplied and raises otherwise. Every conversion member carries the
// slot — including identities and total conversions, where it can never fire — so generic code never has to
// special-case the receiver's type. ConvMember answers the default as it is given: a member declared
// `[T ?default]` reads it first (withDefault with convDefault — a T or undefined, an accepted type converted),
// and only the conversions not yet declared so (the module-owned types') pass it unchecked. A second argument is
// refused with ErrArgCount, for the dispatcher to report.
func ConvMember(name string, from string, args []Value, ok bool, res Value) (Value, error) {
	if len(args) > 1 {
		return Undefined, ErrArgCount
	}
	if ok {
		return res, nil
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return Undefined, errs.NewConversionError(from, name, "")
}

// convMemberDetail is ConvMember for a conversion that names why it refuses: detail is "" when the conversion
// answers res, else the reason, kept in the conversion error's message (P-22) — the default, when given, answers it.
func convMemberDetail(name string, from string, args []Value, detail string, res Value) (Value, error) {
	if len(args) > 1 {
		return Undefined, ErrArgCount
	}
	if detail == "" {
		return res, nil
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return Undefined, errs.NewConversionError(from, name, detail)
}

// timeRangeDetail is the reason a timestamp converted to t has no time: its year, outside 1…9999.
func timeRangeDetail(t time.Time) string {
	return fmt.Sprintf("year %d out of range %d..%d", t.UTC().Year(), timetext.MinYear, timetext.MaxYear)
}

// joinElementsToStringCharged stringifies each element via AsString (the same coercion used by the `+` operator) and
// joins them with `sep`. A container element raises rather than passing through its element-wise text conversion — a
// nested collection has no canonical text, and joining one silently was the data-loss class this rule removes.
// Charged to vm for the operation name (joinElementParts): the texts read from the elements while they are read, then
// the result before it is built — the one charging path of every join. Its length is checked
// against seq.MaxSequenceLen first (a recoverable invalid_value): an array holding one text many times holds little,
// its join is every copy.
func joinElementsToStringCharged(vm VM, name string, elems []Value, sep string) (string, error) {
	if len(elems) == 0 {
		return "", nil
	}
	var g Growth
	parts, total, read, err := joinElementParts(vm, name, &g, elems)
	if err != nil {
		return "", err
	}
	if len(elems) > 1 {
		total += int64(len(elems)-1) * int64(len(sep))
	}
	if _, err := seq.AllocLen(name, total); err != nil {
		return "", err
	}
	if err := g.Grow(vm, name, read+StringFootprint(int(total))); err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(int(total))
	for i, p := range parts {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteString(p)
	}
	return b.String(), nil
}

// joinElementsToRunesCharged is the runes join: the same acceptance as joinElementsToStringCharged, assembled as
// symbols — every element and the separator keep their own symbols across the seams (a runes element its elements,
// text decoded on its own), as runes + does. Charged the same way: the result's symbols are counted, checked against
// seq.MaxSequenceLen and charged before it is built.
func joinElementsToRunesCharged(vm VM, name string, elems []Value, sep []rune) ([]rune, error) {
	if len(elems) == 0 {
		return []rune{}, nil
	}
	var g Growth
	parts, _, read, err := joinElementParts(vm, name, &g, elems)
	if err != nil {
		return nil, err
	}
	count := int64(len(elems)-1) * int64(len(sep))
	for i, p := range parts {
		if elems[i].Type == value.Runes {
			count += int64(len((*Runes)(elems[i].Ptr).Elements))
		} else {
			count += int64(text.TextRuneCount(p))
		}
	}
	n, err := seq.AllocLen(name, count)
	if err != nil {
		return nil, err
	}
	if err := g.Grow(vm, name, read+RunesFootprint(n)); err != nil {
		return nil, err
	}
	out := make([]rune, 0, n)
	for i, p := range parts {
		if i > 0 {
			out = append(out, sep...)
		}
		if elems[i].Type == value.Runes {
			out = append(out, (*Runes)(elems[i].Ptr).Elements...)
		} else {
			out = text.AppendDecodedText(out, p)
		}
	}
	return out, nil
}

// textEncodedLen answers the octets text.EncodeText(rs) is made of — an escape one, every other symbol its UTF-8
// length (an invalid one U+FFFD's) —, the size a string built from symbols is charged before it is made.
func textEncodedLen(rs []rune) int {
	n := 0
	for _, r := range rs {
		switch l := utf8.RuneLen(r); {
		case text.IsEscapeRune(r):
			n++
		case l < 0:
			n += utf8.RuneLen(utf8.RuneError)
		default:
			n += l
		}
	}
	return n
}

// joinElementParts reads every element of a join as its text (AsString), an enum element as its name (as f-strings,
// format and io.print render it); a nested collection and a value with no text form raise. It answers the parts,
// their total octet length and the bytes charged (through g, for the operation name) for the texts it made: a
// runes or a bytes element is read into a new string, charged before it is made — an element held many times is
// read many times.
func joinElementParts(vm VM, name string, g *Growth, elems []Value) ([]string, int64, int64, error) {
	read := int64(len(elems)) * StringHeaderSize // the parts
	if err := g.Grow(vm, name, read); err != nil {
		return nil, 0, 0, err
	}
	parts := make([]string, len(elems))
	var total int64
	var renders *RenderBudget // the errors' payloads, rendered
	for i, e := range elems {
		switch e.Type {
		case value.Array, value.Dict, value.Record, value.IntRange:
			return nil, 0, 0, errs.NewConversionError(e.TypeName(), "string", "a nested collection is not renderable in join")
		case value.Error:
			if renders == nil {
				renders = NewRenderBudget(vm, name)
			}
			if err := renders.Add((*Error)(e.Ptr).Payload); err != nil {
				return nil, 0, 0, err
			}
		case value.String, value.Enum: // the text it holds
		case value.Runes: // at most 4 octets a symbol
			read += int64(4 * len((*Runes)(e.Ptr).Elements))
		case value.Bytes:
			read += int64(len((*Bytes)(e.Ptr).Elements))
		default: // a scalar's text: a few octets
			read += joinScalarText
		}
		if err := g.Grow(vm, name, read); err != nil {
			return nil, 0, 0, err
		}
		s, ok := e.AsString()
		if !ok {
			s, ok = EnumElementName(e)
		}
		if !ok {
			return nil, 0, 0, errs.NewConversionError(e.TypeName(), "string", "")
		}
		parts[i] = s
		total += int64(len(s))
	}
	return parts, total, read, nil
}

// joinScalarText is the estimate of the text a scalar element of a join is read into (a number, a time, a uuid).
const joinScalarText = 32

// PURE by contract
func defaultFormat(v Value, _ fspec.FormatSpec) (string, error) {
	return "", errs.NewNoFormattingError(v.TypeName())
}

// PURE by contract
func defaultUnaryOp(vm VM, v Value, op token.Token) (Value, error) {
	return Undefined, errs.NewInvalidUnaryOperatorError(op.String(), v.TypeName())
}

// PURE by contract.
func defaultEqual(v Value, other Value, final bool) bool {
	// default to in-memory value equality
	if final {
		return v == other
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
func defaultBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}
	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// CallMemberByLookup is the last step of every name path for x.name(args): the name may still be in the type's
// Methods table under an id the call site did not carry (bytecode compiled before the name was bound, a Go caller
// passing member.Unknown); otherwise the member does not exist. Every name switch ends in it, and it is the default
// CallNamedMethod, so the registry is consulted only on a miss — never on the id path or a name-switch hit.
// METHOD-DEPENDENT by contract: purity varies per member (see docs/purity.md)
func CallMemberByLookup(vm VM, v Value, name string, args []Value) (Value, error) {
	d := &ValueTypes[v.Type]
	if id := member.Lookup(name); id != member.Unknown && int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		return d.Methods[id].Call(vm, v, id, args)
	}
	err := errs.NewInvalidMethodError(name, v.TypeName())
	err.Hint = memberMissHint(v, name)
	return Undefined, err
}

// groupingRefusal is the refusal of ',' grouping with a base-2/8/16 verb (int, byte): the hint names the grouping
// those verbs take.
func groupingRefusal() error {
	e := errs.NewUnsupportedFormatSpecMsg("',' grouping is only supported with decimal verb 'd'")
	e.Hint = func() string { return "use '_' grouping for base-2/8/16" }
	return e
}

// FormatWithSpec is the body of every format([spec]) member, which calls it from a one-line wrapper: it parses the
// spec and renders through the receiver type's own Format hook. id names the member for errors; a second argument
// is refused with ErrArgCount, for the dispatcher to report.
// PURE by contract
func FormatWithSpec(vm VM, v Value, id member.ID, args []Value) (Value, error) {
	name := id.String()
	if len(args) > 1 {
		return Undefined, ErrArgCount
	}
	f := ""
	if len(args) == 1 {
		// the spec is a text parameter (TextArg): string, runes, bytes, rune or byte — not anything that merely
		// renders (format(5) raises)
		var err error
		if f, err = TextArg(name, "spec", args[0]); err != nil {
			return Undefined, err
		}
	}
	sp, err := fspec.Parse(f)
	if err != nil {
		return Undefined, errs.FromFormatSpecError(name, err)
	}
	if err := ChargeFormat(vm, name, v, sp); err != nil {
		return Undefined, err
	}
	s, err := ValueTypes[v.Type].Format(v, sp)
	if err != nil {
		return Undefined, err
	}
	return NewStringValue(s), nil
}

// PropertyByLookup is the last step of every name path for x.name — the mirror of Value.AccessProperty for a
// name the access site carried no id for: the type's Properties[id].Get, else a bound member for Methods[id].
// false is the miss (MissError spells it). It is the default AccessNamedProperty: a type whose selector reads only
// its members needs no hook of its own.
// PURE by contract
func PropertyByLookup(vm VM, v Value, name string) (Value, bool, error) {
	d := &ValueTypes[v.Type]
	id := member.Lookup(name)
	if id == member.Unknown {
		return Undefined, false, nil
	}
	if int(id) < len(d.Properties) && d.Properties[id].Get != nil {
		r, err := d.Properties[id].Get(vm, v, id)
		return r, true, err
	}
	if int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		if err := Charge(vm, name, BoundMemberSize); err != nil {
			return Undefined, true, err
		}
		return NewBoundMemberValue(v, id, name), true, nil
	}
	return Undefined, false, nil
}

// AssignPropertyByLookup is the last step of every name path for x.name = r: the type's Properties[id].Set for a
// name the access site carried no id for. false is the miss; each type keeps its own miss error.
func AssignPropertyByLookup(vm VM, v Value, name string, r Value) (bool, error) {
	d := &ValueTypes[v.Type]
	if id := member.Lookup(name); id != member.Unknown && int(id) < len(d.Properties) && d.Properties[id].Set != nil {
		return true, d.Properties[id].Set(vm, v, id, r)
	}
	return false, nil
}

// MUTATE-DEPENDENT by contract (see ValueTypeDescr.Delete)
func defaultDelete(vm VM, v Value, _ Value, _ bool) (Value, error) {
	return Undefined, errs.NewNotDeletableError(v.TypeName())
}

// IMPURE by contract (mutates target)
func defaultAssignNamedProperty(vm VM, v Value, name string, r Value) error {
	if ok, err := AssignPropertyByLookup(vm, v, name, r); ok {
		return err
	}
	return errs.NewNotAssignableError(v.TypeName())
}

// PURE by contract — a type with no parts: x[k] is an error, not a miss
func defaultAccessIndex(v Value, _ Value) (Value, bool, error) {
	return Undefined, false, errs.NewNotAccessibleError(v.TypeName())
}

// readIndex reads the position of a sequence's single read x[k]: an int position (indexArg), negative counting from
// the end. false is the miss — a position outside the sequence; the error is a key that is no position.
func readIndex(index Value, length int64) (int64, bool, error) {
	written, err := indexArg("index access", "index", index)
	if err != nil {
		return 0, false, err
	}
	i, ok := seq.NormalizeIndex(written, length)
	return i, ok, nil
}

// MissError is the error of a strict single read that found nothing: x[k] (selector false) or x.name (selector
// true, k the name as a string) answered by its hook as a miss. It is the one builder of a miss error — a hook
// answers the miss as an outcome and never builds it; the VM, the unpack and every Go caller that wants the strict
// read call it. The error follows the receiver: a position outside a positional type (ValueTypeDescr.Positional)
// is index_out_of_bounds, a key or field not held is key_not_found, a name a module does not export or a type does
// not answer is invalid_selector. A dict or record key is spelled as the lookup read it — its text.
func MissError(v Value, k Value, selector bool) error {
	if selector {
		name, _ := k.AsString()
		switch {
		case v.Type == value.Record:
			e := errs.NewKeyNotFoundError("field access", RenderCapped(k, MaxMessageLen), v.TypeName())
			e.Hint = recordFieldHint(name)
			return e
		case isModuleType(v.Type):
			return newModuleNoMemberErrorOf(errs.KindInvalidSelector, v, name, false)
		case v.Type == value.Dict:
			e := errs.NewInvalidSelectorError(v.TypeName(), name) // a dict's selector reads members, never keys
			e.Hint = dictSelectorHint(name)
			return e
		}
		e := errs.NewInvalidSelectorError(v.TypeName(), RenderCapped(k, MaxMessageLen))
		e.Hint = memberMissHint(v, name)
		return e
	}
	if v.IsPositional() {
		if written, err := indexArg("index access", "index", k); err == nil {
			e := errs.NewIndexOutOfBoundsError("index access", int(written), int(v.Len()))
			e.Hint = indexMissHint(v.Type, written)
			return e
		}
		// a key that is no position (an embedder's sequence may take other keys too): a key not held
	}
	switch {
	case v.Type == value.Dict, v.Type == value.Record:
		written := k.Type == value.String // the hint names a string key only: any other spelling is generic
		text, ok := k.AsString()
		if ok {
			k = NewStringValue(text)
		}
		e := errs.NewKeyNotFoundError("key access", RenderCapped(k, MaxMessageLen), v.TypeName())
		e.Hint = keyMissHint(v.Type, text, ok && written)
		return e
	case isModuleType(v.Type):
		name, _ := k.AsString()
		return newModuleNoMemberErrorOf(errs.KindInvalidSelector, v, name, true) // m["name"] misses as m.name
	}
	return errs.NewKeyNotFoundError("index access", RenderCapped(k, MaxMessageLen), v.TypeName())
}

// MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append) — this type supports neither form.
func defaultAppend(vm VM, v Value, _ []Value, _ bool) (Value, error) {
	return Undefined, errs.NewNotAppendableError(v.TypeName())
}

// PURE by contract
func defaultSlice(vm VM, v Value, _, _ Value, _ SliceSoft) (Value, error) {
	return Undefined, errs.NewNotSliceableError(v.TypeName())
}

// PURE by contract
func defaultSliceStep(vm VM, v Value, _, _, _ Value, _ SliceSoft) (Value, error) {
	return Undefined, errs.NewNotSliceableError(v.TypeName())
}

func defaultCall(_ VM, v Value, _ []Value) (Value, error) {
	return Undefined, NotCallableError(v)
}

// PURE by contract
func defaultAsRunes(v Value) ([]rune, bool) {
	s, ok := v.AsString()
	if !ok {
		return nil, false
	}
	return text.DecodeText(s), true
}

// ---------------------------------------------------------------------------
// The casing family: one word segmenter, five renderings. Symbol-class
// operations, so they live on string/runes only — never on bytes.
// ---------------------------------------------------------------------------

// The case renderings come in two policies: the identifier renderings (snake/kebab/camel/pascal) NORMALISE the
// interior — an identifier has a canonical case — while the label rendering (title_case) PRESERVES it, uppercasing
// only each word's first symbol ("ATM fee" → "ATM Fee" as a title, "atm_fee" as an identifier).

// ---------------------------------------------------------------------------
// Operator-layer text operands. The receiver — the LEFT operand — decides the
// result type; acceptance mirrors the member layer with one deliberate cut:
// an int is never text in operator position, so the arithmetic readings stay
// unambiguous. ok=false means the operand is not text content at all (the
// caller answers with its invalid-operator error). Every text operand is total:
// a byte is an octet of text, exactly as the one-element bytes([b]) is.
// ---------------------------------------------------------------------------

// textOperandString reads an operand as SYMBOL content (string/runes receivers).
func textOperandString(a Value) (string, bool, error) {
	switch a.Type {
	case value.String:
		return *(*string)(a.Ptr), true, nil
	case value.Runes:
		return text.EncodeText((*Runes)(a.Ptr).Elements), true, nil
	case value.Bytes:
		// TOTAL: an undecodable octet is carried through as itself; a string holds octets
		return string((*Bytes)(a.Ptr).Elements), true, nil
	case value.Rune:
		return text.EncodeRuneText(rune(a.Data)), true, nil
	case value.Byte:
		// TOTAL: the octet itself — the one-octet text holding it, as bytes([b]) contributes it
		return string([]byte{byte(a.Data)}), true, nil
	}
	return "", false, nil
}

// textOperandRunes reads an operand as a run of SYMBOLS — the reading of the member that the operator spells
// (concat): a runes operand keeps its own symbols, text decodes on its own, never fused with the receiver.
// Acceptance and refusals are textOperandString's.
func textOperandRunes(a Value) ([]rune, bool, error) {
	switch a.Type {
	case value.String:
		return text.DecodeText(*(*string)(a.Ptr)), true, nil
	case value.Runes:
		return (*Runes)(a.Ptr).Elements, true, nil
	case value.Bytes:
		return text.DecodeOctets((*Bytes)(a.Ptr).Elements), true, nil
	case value.Rune:
		return []rune{rune(a.Data)}, true, nil
	case value.Byte:
		// TOTAL: the octet read as text — its symbol in ASCII, its escape above — as bytes([b]) decodes
		return []rune{text.OctetRune(byte(a.Data))}, true, nil
	}
	return nil, false, nil
}

// mapContainsKey is the `in` operator on a map receiver (of type t): the KEY axis — a key is read as d[k] reads it
// (keyText: text, a rune or a byte); a submap operand raises as deferred, a function raises, any other type raises
// — never a silent false.
//
// PURE by contract.
func mapContainsKey(t uint8, m map[string]Value, e Value, tests bool) (bool, error) {
	if IsFunctionValue(e) {
		return false, inTestRefusal(tests)
	}
	if e.Type == value.Dict || e.Type == value.Record {
		return false, submapDeferred("in")
	}
	s, ok := keyText(e)
	if !ok {
		err := errs.NewInvalidArgumentTypeError("in", "operand", keyArgKind, e.TypeName())
		err.Hint = keyHint(t, e, true)
		return false, err
	}
	_, hit := m[s]
	return hit, nil
}

// keyText reads a key of a keyed value (dict, record) — the one reader of every key, written in syntax (d[k],
// d[k] = x, k in d, a key list, a subset access), passed to a key parameter (`string`: contains, remove, get, …)
// or answered for one (a group_by / count_by key, a dict(pairs) entry's): text (string, runes, bytes) as its text,
// a rune or a byte as its one-symbol text. A number, a bool, an enum element and every other type are no key
// (false): the keys are text, a number's text depends on its format, so a key converts only per type, and an
// element becomes text only by rendering — its name is e.string() (the refusals' hint, enumKeyHint).
//
// PURE by contract.
func keyText(k Value) (string, bool) {
	switch k.Type {
	case value.String:
		return *(*string)(k.Ptr), true
	case value.Runes, value.Bytes, value.Rune, value.Byte:
		return k.AsString()
	}
	return "", false
}

// keyTypeError is the refusal of a key that is no key of the keyed value recv (keyText) — invalid_index_type,
// name the operation ("key access", "key assign"), with the hint of a number or a bool key.
//
// PURE by contract.
func keyTypeError(name string, recv Value, k Value) error {
	e := errs.NewInvalidIndexTypeError(name, "string", k.TypeName())
	e.Hint = keyHint(recv.Type, k, false)
	return e
}

// roundingMode is one of the seven rounding modes, the elements of the enum rounding (core/rounding.go), keyed by
// their names. The names are Python's `decimal` module's, lowercased and without the ROUND_ prefix, because that is
// the reference a reader brings: `down` is toward zero and `up` away from it, while `floor` / `ceiling` are the
// directions toward −∞ / +∞. The round_<mode>(n) twins spell the same names as suffixes. decimal rounds with dec128
// (roundingMode.dec128); float rounds its shortest decimal text with roundsUp — one table, two engines, the same
// seven readings.
type roundingMode uint8

const (
	roundCeiling roundingMode = iota
	roundFloor
	roundDown
	roundUp
	roundHalfDown
	roundHalfUp
	roundHalfEven
)

var roundingModes = map[string]roundingMode{
	"ceiling":   roundCeiling,
	"floor":     roundFloor,
	"down":      roundDown,
	"up":        roundUp,
	"half_down": roundHalfDown,
	"half_up":   roundHalfUp,
	"half_even": roundHalfEven,
}

// dec128 answers the dec128 mode with the same reading. dec128's ROUND_NAN has no name on purpose: refusing a loss
// is rescale(n)'s job, and it is meaningless for the division-shaped operations, which lose digits by nature.
func (m roundingMode) dec128() dec128.RoundingMode {
	switch m {
	case roundCeiling:
		return dec128.ROUND_UP
	case roundFloor:
		return dec128.ROUND_DOWN
	case roundDown:
		return dec128.ROUND_TOWARD_ZERO
	case roundUp:
		return dec128.ROUND_AWAY_FROM_ZERO
	case roundHalfDown:
		return dec128.ROUND_HALF_TOWARD_ZERO
	case roundHalfUp:
		return dec128.ROUND_HALF_AWAY_FROM_ZERO
	default:
		return dec128.ROUND_BANK
	}
}

// roundsUp is the rounding decision on a magnitude that lost digits: whether its last kept unit goes up by one.
// negative is the value's sign, odd whether the last kept digit is odd, half how the dropped part compares with
// half a unit (-1 below, 0 exactly, +1 above). The caller has already established that something was dropped.
func (m roundingMode) roundsUp(negative, odd bool, half int) bool {
	switch m {
	case roundCeiling:
		return !negative // toward +∞
	case roundFloor:
		return negative // toward −∞
	case roundDown:
		return false // toward zero
	case roundUp:
		return true // away from zero
	case roundHalfDown:
		return half > 0
	case roundHalfUp:
		return half >= 0
	default: // half_even
		return half > 0 || (half == 0 && odd)
	}
}

// RenderFormat is format() for a value whose render is its String hook: the generic spec over the render, and
// {:T} the type name. PURE by contract.
func RenderFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
	}
	return fspec.ApplyGenerics(ValueTypes[v.Type].String(v), sp, fspec.AlignLeft), nil
}

// SamePtrEqual is identity equality for a handle type: the same type and the same Ptr. PURE by contract.
func SamePtrEqual(v Value, other Value, final bool) bool {
	if other.Type == v.Type {
		return other.Ptr == v.Ptr
	}
	if final {
		return false
	}
	return ValueTypes[other.Type].Equal(other, v, true)
}

// --- durations. An int counts nanoseconds when its member says so: int and float build one (30.seconds()), an int
// reads one in a unit (d.in_hours()), a string parses one ("1h30m".nanoseconds()). Each member is its own function
// handing its unit to these helpers.

const (
	day  = 24 * time.Hour
	week = 7 * day
)

// durationFromInt is n units in nanoseconds; int is checked, so a duration past its range raises.
func durationFromInt(id member.ID, n int64, unit time.Duration) (Value, error) {
	ns, ok := IntMulChecked(n, int64(unit))
	if !ok {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("(%s) the duration overflows int", id.String()))
	}
	return IntValue(ns), nil
}

// durationFromFloat is f units rounded to the nearest nanosecond; NaN, ±Inf and a result past int's range raise.
func durationFromFloat(id member.ID, f float64, unit time.Duration) (Value, error) {
	ns := math.Round(f * float64(unit))
	if math.IsNaN(ns) {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("(%s) the duration is not a number", id.String()))
	}
	if ns < math.MinInt64 || ns >= math.MaxInt64 {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("(%s) the duration overflows int", id.String()))
	}
	return IntValue(int64(ns)), nil
}

// durationIn reads a duration of ns nanoseconds in a unit, as a float.
func durationIn(id member.ID, ns int64, unit time.Duration) (Value, error) {
	return FloatValue(float64(ns) / float64(unit)), nil
}
