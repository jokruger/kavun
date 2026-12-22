package core

import (
	"fmt"
	"math"
	"unsafe"

	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/binary"
)

// FunctionProto is what every closure of one function literal shares: the code, its layout and its descriptor.
// The compiler builds one per literal (the static pool holds it); a closure only adds its captured variables
// (CompiledFunction.Free), so creating one copies nothing.
type FunctionProto struct {
	Instructions  bc.Instructions
	SourceMap     map[int]Pos
	NumLocals     int // number of local variables (including function parameters)
	MaxStack      int // estimated maximum operand-stack depth which can be reached during execution
	NumParameters int // parameter slots, the rest's included
	NamedResults  int // count of named results (`any r`, `any q, any r`); they hold the local slots right after the parameters
	VarArgs       bool
	Info          FuncInfo // name, definition location, signature (template from the parameter list), result
	// NumOptional counts the optional parameters (`?x`, `x = d`): the last NumOptional slots before the rest. A call
	// may omit them; the VM fills an omitted one with undefined and the callee's prologue applies its default. Last:
	// the call path reads the fields above on every call, this one only when a call omits an argument.
	NumOptional int
	// ParamChecks holds, per parameter slot, the index of the parameter's store check in the static pool
	// (core.Static.TypeChecks; the rest slot's checks each extra argument), -1 for an untyped parameter — and is nil
	// when no parameter is typed, so the call path of an untyped function pays one branch. The VM checks the passed
	// arguments against it before the callee's frame is pushed (an omitted one is not checked: its default is).
	ParamChecks []int
}

// CompiledFunction is a script function value: its literal's shared FunctionProto (fields promoted, so fn.NumLocals
// reads through it) and the variables this closure captured. A static pool entry has a nil Free.
type CompiledFunction struct {
	*FunctionProto
	Free []*FreeVar
	mark heldMark // the memory walk's visit mark (core/held.go)
}

// FreeVar is a variable a closure captured: the one place its value lives once captured, shared by the closures and
// the frame that declared it (whose slot holds a ValuePtr to Value). Value is the first field, so a ValuePtr to it is
// a pointer to the FreeVar: every ValuePtr the VM makes points into one. Frozen marks a variable of a source module,
// frozen when the module's initialisation ended (FreezeModule): a store into it raises.
type FreeVar struct {
	Value  Value // first: a value_ptr points at it, and so at its cell
	Frozen bool
	mark   heldMark // the memory walk's visit mark (core/held.go)
}

// NewFreeVar answers a new captured variable holding v.
func NewFreeVar(v Value) *FreeVar {
	return &FreeVar{Value: v}
}

// NewStaticCompiledFunctionValue boxes cf — a static pool entry — as a value, without allocating.
func NewStaticCompiledFunctionValue(cf *CompiledFunction) Value {
	return Value{Type: value.CompiledFunction, Immutable: true, Ptr: unsafe.Pointer(cf)}
}

// NewCompiledFunctionValue boxes a closure of proto capturing free: one allocation, the proto shared.
func NewCompiledFunctionValue(proto *FunctionProto, free []*FreeVar) Value {
	o := &CompiledFunction{FunctionProto: proto, Free: free}
	return Value{Type: value.CompiledFunction, Immutable: true, Ptr: unsafe.Pointer(o)}
}

// NumFixed answers the count of parameters before the rest: NumParameters is the slot count, which includes the
// rest slot of a variadic function, so `func(a, b = 1, ...c)` has NumParameters 3 and 2 fixed parameters.
// A VarArgs function with NumParameters 0 cannot be compiled; a forged one is out of contract (bytecode is trusted
// or refused, never partially checked).
func (o *FunctionProto) NumFixed() int {
	if o.VarArgs {
		return o.NumParameters - 1
	}
	return o.NumParameters
}

// Arity answers the count of REQUIRED parameters, the fewest arguments a call passes: the fixed parameters but the
// optional ones, never the rest slot — `func(a, b, ...c)` has arity 2, `func(a, ?b, c = 1)` arity 1.
func (o *FunctionProto) Arity() int {
	return o.NumFixed() - o.NumOptional
}

// IsVariadic reports whether the function accepts a count other than its arity: it has a rest or an optional
// parameter. The pair (Arity, IsVariadic) is what a callable answers; the exact range is the template's.
func (o *FunctionProto) IsVariadic() bool {
	return o.VarArgs || o.NumOptional > 0
}

// ArgCountError is the wrong_num_arguments error of a call that passed args to this function — direct, deferred or
// as a callback alike: the function by its display name and its template, as a native's — "(f) expected (a, b),
// got (int)", "(anonymous@q.kvn:3:6) expected (a, ...rest), got ()". A proto with no template (one built by hand)
// states its pair instead, never counting the rest slot. args is read, never kept or mutated.
func (o *FunctionProto) ArgCountError(args []Value) error {
	sig := o.Info.Sig
	if sig.Template() == "" {
		sig = SignatureOf(o.Arity(), o.IsVariadic())
	}
	return ArgCountError(sig, o.Info.DisplayName(), args)
}

// HasNamedResult reports whether the function names its results: then a bare return, the end of the body and a
// recovered raise answer them (NamedResultSlot, NamedResults).
func (o *FunctionProto) HasNamedResult() bool {
	return o.NamedResults != 0
}

// NamedResultSlot returns the local-slot index of the first named result, the one after the parameters; the others
// follow it. Caller should check HasNamedResult first.
func (o *FunctionProto) NamedResultSlot() int {
	return o.NumParameters
}

func (o *CompiledFunction) Size() int64 {
	return int64(len(o.Instructions) + len(o.Free) + len(o.SourceMap))
}

// GobEncode wraps binary encoding so gob does not reflect over fields like Free []*Value (which include unsafe.Pointer).
func (o CompiledFunction) GobEncode() ([]byte, error) {
	return o.EncodeBinary()
}

// GobDecode wraps binary decoding to mirror GobEncode.
func (o *CompiledFunction) GobDecode(data []byte) error {
	if o == nil {
		return fmt.Errorf("compiled function: nil GobDecode receiver")
	}
	return o.DecodeBinary(data)
}

// EncodeBinary writes the function for the bytecode's static pool: the proto (code, layout, descriptor) and the
// captured variables. The value codec never reaches it — Value.EncodeBinary refuses code.
func (o *CompiledFunction) EncodeBinary() ([]byte, error) {
	if o.FunctionProto == nil {
		return nil, fmt.Errorf("compiled function: no proto")
	}
	var b []byte

	t, err := o.Instructions.EncodeBinary()
	if err != nil {
		return nil, fmt.Errorf("compiled function instructions: %w", err)
	}
	b = binary.AppendUint64(b, uint64(len(t)))
	b = append(b, t...)

	b = binary.AppendUint64(b, uint64(len(o.Free)))
	for i, fv := range o.Free {
		val := Undefined
		if fv != nil {
			val = fv.Value
		}
		eb, err := val.EncodeBinary()
		if err != nil {
			return nil, fmt.Errorf("compiled function free value at index %d: %w", i, err)
		}
		b = binary.AppendBytes(b, eb)
	}

	b = binary.AppendUint64(b, uint64(len(o.SourceMap)))
	for ip, pos := range o.SourceMap {
		b = binary.AppendUint64(b, uint64(ip))
		b = binary.AppendUint64(b, uint64(pos))
	}

	b = binary.AppendUint64(b, uint64(o.NumLocals))
	b = binary.AppendUint64(b, uint64(o.MaxStack))
	b = binary.AppendUint64(b, uint64(o.NumParameters))
	b = binary.AppendUint64(b, uint64(o.NumOptional))
	b = binary.AppendUint64(b, uint64(o.NamedResults))
	// the parameter checks: their count (0: none typed), then each index + 1 (0: an untyped parameter)
	b = binary.AppendUint64(b, uint64(len(o.ParamChecks)))
	for _, ix := range o.ParamChecks {
		b = binary.AppendUint64(b, uint64(ix+1))
	}

	if o.VarArgs {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}

	// the descriptor: name, location (file, line, column), signature template (empty: the pair alone, rebuilt from
	// the layout), result
	b = binary.AppendBytes(b, []byte(o.Info.Name))
	b = binary.AppendBytes(b, []byte(o.Info.Loc.File))
	b = binary.AppendUint64(b, uint64(o.Info.Loc.Line))
	b = binary.AppendUint64(b, uint64(o.Info.Loc.Column))
	b = binary.AppendBytes(b, []byte(o.Info.Sig.Template()))
	b = binary.AppendBytes(b, []byte(o.Info.Result))

	return b, nil
}

// DecodeBinary reads what EncodeBinary wrote into a new proto. Malformed input is an error, never a panic: a
// truncated field, an instruction block longer than the data, a signature template that does not parse.
func (o *CompiledFunction) DecodeBinary(data []byte) error {
	p := &FunctionProto{}
	offset := 0

	isWidth, err := binary.ReadUint64(data, &offset, "compiled function instructions")
	if err != nil {
		return err
	}
	if isWidth > uint64(len(data)-offset) {
		return fmt.Errorf("compiled function instructions: declared length %d exceeds remaining data %d", isWidth, len(data)-offset)
	}
	var instructions bc.Instructions
	if err := instructions.DecodeBinary(data[offset : offset+int(isWidth)]); err != nil {
		return fmt.Errorf("compiled function instructions: %w", err)
	}
	p.Instructions = instructions
	offset += int(isWidth)

	freeCount, err := binary.ReadUint64(data, &offset, "compiled function free values count")
	if err != nil {
		return err
	}
	var free []*FreeVar
	if freeCount > uint64(len(data)-offset)/8 { // every free value is at least its 8-byte length
		return fmt.Errorf("compiled function free values count: %d exceeds remaining data %d", freeCount, len(data)-offset)
	}
	if freeCount > 0 {
		free = make([]*FreeVar, int(freeCount))
		for i := range free {
			eb, err := binary.ReadBytes(data, &offset, fmt.Sprintf("compiled function free value at index %d", i))
			if err != nil {
				return err
			}
			var fv Value
			if err := fv.DecodeBinary(eb); err != nil {
				return fmt.Errorf("compiled function free value at index %d: %w", i, err)
			}
			free[i] = NewFreeVar(fv)
		}
	}

	sourceMapCount, err := binary.ReadUint64(data, &offset, "compiled function source map count")
	if err != nil {
		return err
	}
	if sourceMapCount > uint64(len(data)-offset)/16 { // every entry is two 8-byte fields
		return fmt.Errorf("compiled function source map count: %d exceeds remaining data %d", sourceMapCount, len(data)-offset)
	}
	if sourceMapCount > 0 {
		p.SourceMap = make(map[int]Pos, int(sourceMapCount))
		for i := 0; i < int(sourceMapCount); i++ {
			ip, err := binary.ReadUint64(data, &offset, fmt.Sprintf("compiled function source map entry %d ip", i))
			if err != nil {
				return err
			}
			pos, err := binary.ReadUint64(data, &offset, fmt.Sprintf("compiled function source map entry %d pos", i))
			if err != nil {
				return err
			}
			if ip > math.MaxInt32 || pos > math.MaxInt32 {
				return fmt.Errorf("compiled function source map entry %d: ip %d, pos %d out of range", i, ip, pos)
			}
			p.SourceMap[int(ip)] = Pos(pos)
		}
	}

	numLocals, err := binary.ReadUint64(data, &offset, "compiled function num locals")
	if err != nil {
		return err
	}
	maxStack, err := binary.ReadUint64(data, &offset, "compiled function max stack")
	if err != nil {
		return err
	}
	numParameters, err := binary.ReadUint64(data, &offset, "compiled function num parameters")
	if err != nil {
		return err
	}
	numOptional, err := binary.ReadUint64(data, &offset, "compiled function num optional")
	if err != nil {
		return err
	}
	namedResults, err := binary.ReadUint64(data, &offset, "compiled function named results")
	if err != nil {
		return err
	}
	numChecks, err := binary.ReadUint64(data, &offset, "compiled function parameter checks count")
	if err != nil {
		return err
	}
	if numChecks > uint64(len(data)-offset)/8 { // every entry is one 8-byte field
		return fmt.Errorf("compiled function parameter checks count: %d exceeds remaining data %d", numChecks, len(data)-offset)
	}
	if numChecks > 0 {
		p.ParamChecks = make([]int, int(numChecks))
		for i := range p.ParamChecks {
			ix, err := binary.ReadUint64(data, &offset, fmt.Sprintf("compiled function parameter check %d", i))
			if err != nil {
				return err
			}
			if ix > math.MaxInt32 {
				return fmt.Errorf("compiled function parameter check %d: %d out of range", i, ix)
			}
			p.ParamChecks[i] = int(ix) - 1
		}
	}
	if offset >= len(data) {
		return fmt.Errorf("compiled function var args: expected 1 byte, got 0")
	}
	p.VarArgs = data[offset] != 0
	offset++
	// The decoder's own crash guards, not a verifier: they refuse only what it could not decode without panicking —
	// a count that turns negative as an int, a layout from which the signature of an empty template cannot be built
	// (SignatureOf panics on a negative arity). Nothing here checks that the code is valid: bytecode is trusted or
	// refused by the signer (docs/vm.md § Bytecode format).
	if numLocals > math.MaxInt32 || maxStack > math.MaxInt32 || numParameters > math.MaxInt32 || namedResults > math.MaxInt32 {
		return fmt.Errorf("compiled function layout: num locals %d, max stack %d, num parameters %d, named results %d out of range",
			numLocals, maxStack, numParameters, namedResults)
	}
	if p.VarArgs && numParameters == 0 {
		return fmt.Errorf("compiled function: variadic with no parameter slot")
	}
	p.NumLocals = int(numLocals)
	p.MaxStack = int(maxStack)
	p.NumParameters = int(numParameters)
	p.NamedResults = int(namedResults)
	if numOptional > uint64(p.NumFixed()) { // an arity below zero: a crash guard (above), not a check of the code
		return fmt.Errorf("compiled function layout: num optional %d out of range: %d fixed parameters", numOptional, p.NumFixed())
	}
	p.NumOptional = int(numOptional)

	if err := p.decodeInfo(data, &offset); err != nil {
		return err
	}
	if offset != len(data) {
		return fmt.Errorf("compiled function: %d trailing bytes", len(data)-offset)
	}

	o.FunctionProto = p
	o.Free = free
	return nil
}

// decodeInfo reads the descriptor EncodeBinary wrote after the layout. An empty template is the bare pair, rebuilt
// from the layout; a template that does not parse refuses the decode.
func (p *FunctionProto) decodeInfo(data []byte, offset *int) error {
	name, err := binary.ReadBytes(data, offset, "compiled function name")
	if err != nil {
		return err
	}
	file, err := binary.ReadBytes(data, offset, "compiled function location file")
	if err != nil {
		return err
	}
	line, err := binary.ReadUint64(data, offset, "compiled function location line")
	if err != nil {
		return err
	}
	column, err := binary.ReadUint64(data, offset, "compiled function location column")
	if err != nil {
		return err
	}
	if line > math.MaxInt32 || column > math.MaxInt32 {
		return fmt.Errorf("compiled function location: line %d, column %d out of range", line, column)
	}
	template, err := binary.ReadBytes(data, offset, "compiled function signature")
	if err != nil {
		return err
	}
	result, err := binary.ReadBytes(data, offset, "compiled function result")
	if err != nil {
		return err
	}

	var sig Signature
	if len(template) == 0 {
		sig = SignatureOf(p.Arity(), p.IsVariadic())
	} else if sig, err = ParseSignature(string(template)); err != nil {
		return fmt.Errorf("compiled function signature: %w", err)
	}
	loc := Loc{File: string(file), Line: int(line), Column: int(column)}
	p.Info = FuncInfo{Name: string(name), Loc: loc, Sig: sig, Result: string(result)}
	return nil
}

// SourcePos answers the source position of the instruction at ip (the nearest mapped one at or before it).
func (o *FunctionProto) SourcePos(ip int) Pos {
	for ip >= 0 {
		if p, ok := o.SourceMap[ip]; ok {
			return p
		}
		ip--
	}
	return NoPos
}

var TypeCompiledFunction = ValueTypeDescr{
	Name:         compiledFunctionTypeName,                                    // PURE by contract
	String:       func(v Value) string { return compiledFunctionTypeName(v) }, // PURE by contract
	Format:       callableFormat,                                              // PURE by contract
	EncodeBinary: codeEncodeBinary,                                            // PURE by contract (refuses: code, not data)
	DecodeBinary: codeDecodeBinary,                                            // IMPURE by contract (refuses: code, not data)
	IsTrue:       functionTypeIsTrue,                                          // PURE by contract
	Equal:        functionTypeEqual,                                           // PURE by contract
	IsCallable:   ConstHook(true),                                             // PURE by contract
	IsVariadic:   compiledFunctionTypeIsVariadic,                              // PURE by contract
	Arity:        compiledFunctionTypeArity,                                   // PURE by contract
	Call:         compiledFunctionTypeCall,                                    // CALLABLE-DEPENDENT by contract
	FuncInfo:     compiledFunctionTypeFuncInfo,                                // PURE by contract

	Methods: functionMethods,
}

func compiledFunctionTypeName(v Value) string {
	o := (*CompiledFunction)(v.Ptr)
	if o == nil { // a value whose decoding failed is named in the decode error
		return "<compiled-function>"
	}
	if o.IsVariadic() {
		return fmt.Sprintf("<compiled-function:%s/%d+>", o.Info.DisplayName(), o.Arity())
	}
	return fmt.Sprintf("<compiled-function:%s/%d>", o.Info.DisplayName(), o.Arity())
}

// CALLABLE-DEPENDENT: purity is a property of the specific user-defined function. The optimizer folds Call only
// when the interprocedural pass has proven the CompiledFunction pure. See docs/purity.md.
func compiledFunctionTypeCall(vm VM, v Value, args []Value) (Value, error) {
	return vm.Call(v, args)
}

// callableFormat renders the DETAIL form (kind, name and arity, e.g. <compiled-function:f/2>).
// Render is the display/debug surface, so per-value detail belongs here, while the
// script-facing type_name answers "function" uniformly: classification names types,
// render shows values. Total by design — the universal render may never fail.
func callableFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics("function", sp, fspec.AlignLeft), nil
	}
	return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
}

func compiledFunctionTypeIsVariadic(v Value) bool {
	return (*CompiledFunction)(v.Ptr).IsVariadic()
}

// compiledFunctionTypeFuncInfo answers the literal's descriptor, shared by all its closures.
func compiledFunctionTypeFuncInfo(v Value) (FuncInfo, bool) {
	return (*CompiledFunction)(v.Ptr).Info, true
}

// compiledFunctionTypeArity answers the required-parameter count, never an optional one or the rest slot (see
// FunctionProto.Arity).
func compiledFunctionTypeArity(v Value) int {
	return (*CompiledFunction)(v.Ptr).Arity()
}
