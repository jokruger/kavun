package compiler

import (
	"math"

	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
)

// maxCount is the language's one count limit (docs/vm.md § Limits): the parameters a function declares, the
// literal arguments of any call, plain or member, deferred or not, the names of a destructuring assignment and the
// results a function declares.
// It fits the narrowest operand that carries one of them (Op1), so no count can ever be silently truncated.
const maxCount = math.MaxUint8

// Count limits, checked before the instruction carrying the count is emitted.
const (
	maxParams      = maxCount       // CompiledFunction.NumParameters
	maxResults     = maxCount       // SpreadResults, NoResults: Op1 (and CompiledFunction.NamedResults)
	maxMemberArgs  = maxCount       // CallMember, CallMemberSpread, DeferMember: Op1
	maxCallArgs    = maxCount       // CallFunction, Defer: Op2
	maxUnpackNames = maxCount       // Unpack: Op1 (and the target list)
	maxKeyItems    = maxCount       // AccessIndexN, AssignIndexN: Op1; and the names of the name form x.(a, b)
	maxFreeVars    = math.MaxUint16 // MakeClosure: Op2 — an operand width, not a language count
)

func NewAbortCheck() bc.Instruction {
	return bc.Instruction{Op: opcodes.AbortCheck}
}

func NewSuspend() bc.Instruction {
	return bc.Instruction{Op: opcodes.Suspend}
}

func NewReturn(hasResult bool) bc.Instruction {
	if hasResult {
		return bc.Instruction{Op: opcodes.Return, Op1: 1}
	}
	return bc.Instruction{Op: opcodes.Return, Op1: 0}
}

func NewPop() bc.Instruction {
	return bc.Instruction{Op: opcodes.Pop}
}

func NewUnaryNeg() bc.Instruction {
	return bc.Instruction{Op: opcodes.UnaryNeg}
}

func NewUnaryPlus() bc.Instruction {
	return bc.Instruction{Op: opcodes.UnaryPlus}
}

func NewUnaryNot() bc.Instruction {
	return bc.Instruction{Op: opcodes.UnaryNot}
}

func NewUnaryBitNot() bc.Instruction {
	return bc.Instruction{Op: opcodes.UnaryBitNot}
}

func NewEqual() bc.Instruction {
	return bc.Instruction{Op: opcodes.Equal}
}

func NewNotEqual() bc.Instruction {
	return bc.Instruction{Op: opcodes.NotEqual}
}

func NewContains() bc.Instruction {
	return bc.Instruction{Op: opcodes.Contains}
}

func NewImmutable(deep bool) bc.Instruction {
	if deep {
		return bc.Instruction{Op: opcodes.Immutable, Op1: 1}
	}
	return bc.Instruction{Op: opcodes.Immutable, Op1: 0}
}

func NewAccessIndex() bc.Instruction {
	return bc.Instruction{Op: opcodes.AccessIndex}
}

// NewAccessIndexFlags is x[k] with read flags (bc.ReadSoft, bc.ReadKeep, bc.ReadCompound).
func NewAccessIndexFlags(flags uint8) bc.Instruction {
	return bc.Instruction{Op: opcodes.AccessIndex, Op1: flags}
}

// NewAccessIndexN is the multi-read x[k1, …, kN] of n written items: mask is the soft mask (bit i: item i); with
// static set, it is instead the static Bytes index of the mask (bc.KeyMaskStatic).
func NewAccessIndexN(n int, mask uint32, static bool) bc.Instruction {
	var flags uint16
	if static {
		flags = bc.KeyMaskStatic
	}
	return bc.Instruction{Op: opcodes.AccessIndexN, Op1: uint8(n), Op2: flags, Op3: mask}
}

// NewAccessPropertyN is the name form x.(a, ?b), its names (Name, Soft) the static Unpacks list at namesIndex.
func NewAccessPropertyN(namesIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.AccessPropertyN, Op3: uint32(namesIndex)}
}

// NewAccessSubsetN is the subset access x@(k1, …, kN): NewAccessIndexN with bc.KeyGather.
func NewAccessSubsetN(n int, mask uint32, static bool) bc.Instruction {
	in := NewAccessIndexN(n, mask, static)
	in.Op2 |= bc.KeyGather
	return in
}

func NewSlice() bc.Instruction {
	return bc.Instruction{Op: opcodes.Slice}
}

func NewSliceStep() bc.Instruction {
	return bc.Instruction{Op: opcodes.SliceStep}
}

// NewSliceFlags is x[lo:hi] with soft-bound flags (bc.SliceSoftLow, bc.SliceSoftHigh).
func NewSliceFlags(flags uint8) bc.Instruction {
	return bc.Instruction{Op: opcodes.Slice, Op1: flags}
}

// NewSliceStepFlags is x[lo:hi:step] with soft-bound flags (bc.SliceSoftLow, bc.SliceSoftHigh).
func NewSliceStepFlags(flags uint8) bc.Instruction {
	return bc.Instruction{Op: opcodes.SliceStep, Op1: flags}
}

func NewIterInit() bc.Instruction {
	return bc.Instruction{Op: opcodes.IterInit}
}

func NewIterNext() bc.Instruction {
	return bc.Instruction{Op: opcodes.IterNext}
}

func NewIterKey() bc.Instruction {
	return bc.Instruction{Op: opcodes.IterKey}
}

func NewIterValue() bc.Instruction {
	return bc.Instruction{Op: opcodes.IterValue}
}

func NewIterElem() bc.Instruction {
	return bc.Instruction{Op: opcodes.IterElem}
}

func NewFormatRuntimeSpec() bc.Instruction {
	return bc.Instruction{Op: opcodes.FormatRuntimeSpec}
}

func NewFormatStaticSpec(formatSpecStaticIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.FormatStaticSpec, Op3: uint32(formatSpecStaticIndex)}
}

func NewBinaryOp(tokenID token.Token) bc.Instruction {
	return bc.Instruction{Op: opcodes.BinaryOp, Op1: uint8(tokenID)}
}

func NewImportBuiltinModule(moduleStaticID int) bc.Instruction {
	return bc.Instruction{Op: opcodes.ImportBuiltinModule, Op3: uint32(moduleStaticID)}
}

func NewDefineLocal(localIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.DefineLocal, Op3: uint32(localIndex)}
}

func NewLoadLocal(localIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadLocal, Op3: uint32(localIndex)}
}

func NewStoreLocal(localIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.StoreLocal, Op3: uint32(localIndex)}
}

func NewLoadFree(freeIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadFree, Op3: uint32(freeIndex)}
}

// NewStoreFree stores the top into free variable freeIndex; name is the static string index of the variable's name
// (-1: none), which the refusal of a store into a source module's frozen variable names — carried in Op2 plus one
// when it fits (0: none).
func NewStoreFree(freeIndex, name int) bc.Instruction {
	op2 := uint16(0)
	if name >= 0 && name < math.MaxUint16 {
		op2 = uint16(name + 1)
	}
	return bc.Instruction{Op: opcodes.StoreFree, Op2: op2, Op3: uint32(freeIndex)}
}

func NewLoadLocalPtr(localIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadLocalPtr, Op3: uint32(localIndex)}
}

func NewLoadFreePtr(freeIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadFreePtr, Op3: uint32(freeIndex)}
}

func NewLoadBuiltinFunction(builtinFuncID int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadBuiltinFunction, Op3: uint32(builtinFuncID)}
}

func NewMakeClosure(staticFuncIndex int, numFreeVars int) bc.Instruction {
	return bc.Instruction{Op: opcodes.MakeClosure, Op3: uint32(staticFuncIndex), Op2: uint16(numFreeVars)}
}

func NewLoadGlobal(globalIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadGlobal, Op3: uint32(globalIndex)}
}

func NewStoreGlobal(globalIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.StoreGlobal, Op3: uint32(globalIndex)}
}

func NewMakeArray(numElements int) bc.Instruction {
	return bc.Instruction{Op: opcodes.MakeArray, Op3: uint32(numElements)}
}

func NewMakeRecord(numFields int) bc.Instruction {
	return bc.Instruction{Op: opcodes.MakeRecord, Op3: uint32(numFields)}
}

func NewCallFunction(numArgs int, isSpread bool) bc.Instruction {
	if isSpread {
		return bc.Instruction{Op: opcodes.CallFunction, Op2: uint16(numArgs), Op1: 1}
	}
	return bc.Instruction{Op: opcodes.CallFunction, Op2: uint16(numArgs), Op1: 0}
}

// NewCallMember emits x.name(args): nargs ≤ maxMemberArgs (the compiler checks), id the bound member ID or member.Unknown,
// nameIndex the static string index of the name — the name is authoritative, id only a hint.
func NewCallMember(numArgs int, id member.ID, nameIndex int, isSpread bool) bc.Instruction {
	var op bc.Opcode = opcodes.CallMember
	if isSpread {
		op = opcodes.CallMemberSpread
	}
	return bc.Instruction{Op: op, Op1: uint8(numArgs), Op2: uint16(id), Op3: uint32(nameIndex)}
}

func NewDeferMember(numArgs int, id member.ID, nameIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.DeferMember, Op1: uint8(numArgs), Op2: uint16(id), Op3: uint32(nameIndex)}
}

func NewAccessProperty(id member.ID, nameIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.AccessProperty, Op2: uint16(id), Op3: uint32(nameIndex)}
}

// NewAccessPropertyFlags is x.name with read flags (bc.ReadSoft, bc.ReadKeep, bc.ReadCompound).
func NewAccessPropertyFlags(id member.ID, nameIndex int, flags uint8) bc.Instruction {
	return bc.Instruction{Op: opcodes.AccessProperty, Op1: flags, Op2: uint16(id), Op3: uint32(nameIndex)}
}

func NewAssignProperty(id member.ID, nameIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.AssignProperty, Op2: uint16(id), Op3: uint32(nameIndex)}
}

// NewAssignPropertyFlags is x.name = value with write flags (bc.WriteValueOnTop).
func NewAssignPropertyFlags(id member.ID, nameIndex int, flags uint8) bc.Instruction {
	return bc.Instruction{Op: opcodes.AssignProperty, Op1: flags, Op2: uint16(id), Op3: uint32(nameIndex)}
}

func NewAssignIndex() bc.Instruction {
	return bc.Instruction{Op: opcodes.AssignIndex}
}

// NewAssignIndexN is the multi-write x[k1, …, kN] = value of n written items (stack: value, recv, item1 … itemN).
func NewAssignIndexN(n int) bc.Instruction {
	return bc.Instruction{Op: opcodes.AssignIndexN, Op1: uint8(n)}
}

// NewAssignPropertyN is the multi-write by name x.(a, b) = value, its names the static Unpacks list at namesIndex
// (stack: value, recv).
func NewAssignPropertyN(namesIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.AssignPropertyN, Op3: uint32(namesIndex)}
}

// NewAssignIndexFlags is x[k] = value with write flags (bc.WriteValueOnTop, bc.WriteOneKey).
func NewAssignIndexFlags(flags uint8) bc.Instruction {
	return bc.Instruction{Op: opcodes.AssignIndex, Op1: flags}
}

func NewDefer(numArgs int) bc.Instruction {
	return bc.Instruction{Op: opcodes.Defer, Op2: uint16(numArgs)}
}

func NewJump(target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.Jump, Op3: uint32(int32(target))}
}

func NewJumpFalsy(target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.JumpFalsy, Op3: uint32(int32(target))}
}

func NewAndJump(target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.AndJump, Op3: uint32(int32(target))}
}

func NewOrJump(target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.OrJump, Op3: uint32(int32(target))}
}

// NewSpreadResults replaces the array of a spread return (return xs...) on top by its k elements, raising unless it
// holds exactly k: the count of results the function declares.
func NewSpreadResults(k int) bc.Instruction {
	return bc.Instruction{Op: opcodes.SpreadResults, Op1: uint8(k)}
}

// NewSpreadCopy replaces the array of a spread return (return xs...) in a function that declares no result by a new
// array of its elements.
func NewSpreadCopy() bc.Instruction {
	return bc.Instruction{Op: opcodes.SpreadResults, Op2: bc.SpreadCopy}
}

// NewNoResults raises the error of a function declaring k unnamed results whose body ended without a return.
func NewNoResults(k int) bc.Instruction {
	return bc.Instruction{Op: opcodes.NoResults, Op1: uint8(k)}
}

// NewNoResultsTyped raises the error of a function declaring one unnamed typed result whose body ended without a
// return: the refusal of undefined by the result's static TypeChecks entry index.
func NewNoResultsTyped(index int) bc.Instruction {
	return bc.Instruction{Op: opcodes.NoResults, Op1: 1, Op3: uint32(index)}
}

// NewCheckResult checks named result j — its local slot — against the static TypeChecks entry index, when the
// function answers it (a bare return, the end of the body, a recovered raise).
func NewCheckResult(j int, index int) bc.Instruction {
	return bc.Instruction{Op: opcodes.CheckResult, Op1: uint8(j), Op3: uint32(index)}
}

// NewCheckType checks the value depth slots below the top of the stack (0: the top) against the static TypeChecks
// entry index, in place: a store into a typed variable. elements: a typed rest, each element of the array checked.
func NewCheckType(depth int, index int, elements bool) bc.Instruction {
	in := bc.Instruction{Op: opcodes.CheckType, Op1: uint8(depth), Op3: uint32(index)}
	if elements {
		in.Op2 = bc.CheckElements
	}
	return in
}

// NewJumpPassed jumps to target when the call passed the argument of parameter param: the skip over a default.
func NewJumpPassed(param int, target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.JumpPassed, Op2: uint16(param), Op3: uint32(int32(target))}
}

// NewJumpDefined pops the top and, when it is not undefined, pops drop more and jumps to target.
func NewJumpDefined(drop int, target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.JumpDefined, Op1: uint8(drop), Op3: uint32(int32(target))}
}

// NewJumpDefinedKeep jumps to target, keeping the top, when the top is not undefined, and pops it otherwise: the
// absence fallback a ?? b.
func NewJumpDefinedKeep(target int) bc.Instruction {
	return bc.Instruction{Op: opcodes.JumpDefined, Op2: bc.JumpKeep, Op3: uint32(int32(target))}
}

func NewPushUndefined() bc.Instruction {
	return bc.Instruction{Op: opcodes.PushUndefined}
}

func NewPushBool(b bool) bc.Instruction {
	if b {
		return bc.Instruction{Op: opcodes.PushBool, Op1: 1}
	}
	return bc.Instruction{Op: opcodes.PushBool, Op1: 0}
}

func NewPushByte(i byte) bc.Instruction {
	return bc.Instruction{Op: opcodes.PushByte, Op1: uint8(i)}
}

func NewPushRune(i rune) bc.Instruction {
	return bc.Instruction{Op: opcodes.PushRune, Op3: uint32(i)}
}

func NewPushInt(i int32) bc.Instruction {
	return bc.Instruction{Op: opcodes.PushInt, Op3: uint32(i)}
}

func NewLoadStaticDecimal(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticDecimal, Op3: uint32(i)}
}

func NewLoadStaticString(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticString, Op3: uint32(i)}
}

func NewLoadStaticRunes(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticRunes, Op3: uint32(i)}
}

func NewLoadStaticBytes(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticBytes, Op3: uint32(i)}
}

func NewLoadStaticTime(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticTime, Op3: uint32(i)}
}

func NewLoadStaticFormatSpec(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticFormatSpec, Op3: uint32(i)}
}

func NewLoadStaticCompiledFunction(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticCompiledFunction, Op3: uint32(i)}
}

func NewLoadStaticPrimitive(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticPrimitive, Op3: uint32(i)}
}

func NewLoadStaticRange(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticRange, Op3: uint32(i)}
}

func NewLoadStaticUUID(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticUUID, Op3: uint32(i)}
}

func NewLoadStaticRegex(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticRegex, Op3: uint32(i)}
}

// NewLoadStaticEnum pushes element pos of the static enum i.
func NewLoadStaticEnum(i int, pos int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticEnum, Op2: uint16(pos), Op3: uint32(i)}
}

// NewLoadStaticEnumType pushes the namespace value of the static enum i (bytecode.EnumType).
func NewLoadStaticEnumType(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.LoadStaticEnum, Op1: bc.EnumType, Op3: uint32(i)}
}

// NewMakeModule replaces the record of a source module's exports on top of the stack with the module value; name is
// the static string index of the module's name, back the distance from the start of the module value's code (the
// first export's load) to this instruction: where a recovered exit of the module body resumes.
func NewMakeModule(name, back int) bc.Instruction {
	return bc.Instruction{Op: opcodes.MakeModule, Op2: uint16(back), Op3: uint32(name)}
}

// NewImportModule imports source module slot of the program, whose body is static compiled function body: it pushes
// the module this run has already initialised and skips the CallFunction and StoreModule that follow it, else pushes
// the body for them — the first import in a run initialises the module.
func NewImportModule(slot, body int) bc.Instruction {
	return bc.Instruction{Op: opcodes.ImportModule, Op2: uint16(slot), Op3: uint32(body)}
}

// NewStoreModule ends the initialisation of source module slot: the module value on top (its body's answer) is frozen
// throughout and cached for the rest of the run.
func NewStoreModule(slot int) bc.Instruction {
	return bc.Instruction{Op: opcodes.StoreModule, Op2: uint16(slot)}
}

// NewTypeTest replaces the top with whether it is of a type of the static TypeChecks entry index: the type test
// `x is T`.
func NewTypeTest(index int) bc.Instruction {
	return bc.Instruction{Op: opcodes.TypeTest, Op3: uint32(index)}
}

// NewEnumConvert converts the top to an element of the static enum i, status(x).
func NewEnumConvert(i int) bc.Instruction {
	return bc.Instruction{Op: opcodes.EnumConvert, Op3: uint32(i)}
}

// NewUnpack destructures the value on top of the stack into numNamed parts, by the target list at static Unpacks
// index targetsIndex.
func NewUnpack(numNamed int, targetsIndex int) bc.Instruction {
	return bc.Instruction{Op: opcodes.Unpack, Op1: uint8(numNamed), Op3: uint32(targetsIndex)}
}

// NewUnpackDeclared is NewUnpack for a list that declares its targets by type (`int q, int r = v`): a count refusal
// carries the hint written with declared targets, of the type at static string typeIndex (-1, or an index past what
// Op2 holds: `any`).
func NewUnpackDeclared(numNamed int, targetsIndex int, typeIndex int) bc.Instruction {
	in := NewUnpack(numNamed, targetsIndex)
	in.Op2 = bc.UnpackDeclared
	if typeIndex >= 0 && typeIndex+1 <= bc.UnpackTypeMax {
		in.Op2 |= uint16(typeIndex+1) << 1
	}
	return in
}
