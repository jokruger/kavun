package compiler

import (
	"fmt"

	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
)

// ComputeMaxStack returns the maximum operand-stack depth that the given bytecode instruction stream can reach during
// execution.
func ComputeMaxStack(instructions bc.Instructions) int {
	n := len(instructions)
	if n == 0 {
		return 0
	}

	type instrHeight struct {
		height  int
		visited bool
	}

	// heights[ip] = stack height on entry to the instruction at offset ip
	heights := make([]instrHeight, n)

	worklist := []int{0}
	heights[0].visited = true
	maxStack := 0

	push := func(ip, h int) {
		if ip < 0 || ip >= n {
			return
		}
		if !heights[ip].visited {
			heights[ip] = instrHeight{height: h, visited: true}
			worklist = append(worklist, ip)
		}
		// If already visited, compiler invariants guarantee the same height;
		// we don't re-enqueue (a robust check would assert equality).
	}

	for len(worklist) > 0 {
		ip := worklist[len(worklist)-1]
		worklist = worklist[:len(worklist)-1]
		cur := heights[ip].height

		ci := instructions[ip]
		e := analyzeOp(ci)

		// The peak observed at this opcode is the higher of the entry height (cur) and the post-op height (cur+e.net).
		// We don't need a separate "transient peak" term because no currently defined opcode reaches a height greater
		// than max(entry, after) — pops happen before pushes from already-on-stack values. If a future opcode does,
		// give its stackEffect a `net` that reflects its peak, or extend stackEffect.
		after := max(cur+int(e.net), 0)
		maxStack = max(maxStack, cur, after)
		next := ip + 1

		switch ci.Op.Class() {
		case bc.OpFallThrough:
			push(next, after)
		case bc.OpConditional:
			if e.branchNet {
				taken := cur + e.takenNet
				if taken < 0 {
					// The taken branch pops what the compiler left below the tested value: a negative height is a
					// compiler defect, never a program's — fail loudly, as for an unknown opcode.
					panic(fmt.Sprintf("compiler.ComputeMaxStack: stack underflow on the taken branch of %s at %d (height %d)", ci.String(), ip, cur))
				}
				push(e.target, taken)
			} else {
				push(e.target, after)
			}
			push(next, after)
		case bc.OpUnconditional:
			push(e.target, after)
		case bc.OpTerminating:
			// no successor
		}
	}

	return maxStack
}

type stackEffect struct {
	net       int  // signed stack height delta
	target    int  // branch target offset (only when cf is conditional / unconditional jump)
	branchNet bool // the taken branch of a conditional jump has its own delta, takenNet (net is the fall-through's)
	takenNet  int
}

// analyzeOp returns the stack/control-flow effect of the instruction.
func analyzeOp(ci bc.Instruction) stackEffect {
	var e stackEffect

	switch ci.Op {
	// No input, no output
	case opcodes.AbortCheck, opcodes.Suspend:
		e.net = 0

	// 1 input, 1 output
	case opcodes.UnaryBitNot, opcodes.UnaryNeg, opcodes.UnaryPlus, opcodes.UnaryNot, opcodes.Immutable, opcodes.FormatStaticSpec:
		e.net = 0

	// 1 input, 1 output
	case opcodes.IterInit, opcodes.IterNext, opcodes.IterKey, opcodes.IterValue, opcodes.IterElem:
		e.net = 0

	// 0 input, 1 output
	case opcodes.PushUndefined, opcodes.PushBool, opcodes.PushByte, opcodes.PushRune, opcodes.PushInt:
		e.net = 1

	// 0 input, 1 output
	case opcodes.LoadStaticDecimal, opcodes.LoadStaticString, opcodes.LoadStaticRunes, opcodes.LoadStaticBytes, opcodes.LoadStaticTime, opcodes.LoadStaticFormatSpec, opcodes.LoadStaticCompiledFunction, opcodes.LoadStaticPrimitive, opcodes.LoadStaticRange, opcodes.LoadStaticUUID, opcodes.LoadStaticRegex, opcodes.LoadStaticEnum:
		e.net = 1

	// 0 input, 1 output
	case opcodes.LoadLocal, opcodes.LoadLocalPtr, opcodes.LoadFree, opcodes.LoadFreePtr, opcodes.LoadGlobal:
		e.net = 1

	// 0 input, 1 output
	case opcodes.LoadBuiltinFunction, opcodes.ImportBuiltinModule:
		e.net = 1

	// 1 input, 0 output
	case opcodes.Pop, opcodes.DefineLocal, opcodes.StoreLocal, opcodes.StoreFree, opcodes.StoreGlobal:
		e.net = -1

	// 2 inputs, 1 output
	case opcodes.BinaryOp, opcodes.Equal, opcodes.NotEqual, opcodes.Contains, opcodes.FormatRuntimeSpec:
		e.net = -1

	// 2 inputs, 1 output; with ReadKeep the inputs stay: 3 on the stack
	case opcodes.AccessIndex:
		if ci.Op1&bc.ReadKeep != 0 {
			e.net = 1
		} else {
			e.net = -1
		}

	// 1 + N inputs (the receiver, N items in Op1), 1 output
	case opcodes.AccessIndexN:
		e.net = -int(ci.Op1)

	// 1 input, 1 output
	case opcodes.AccessPropertyN:
		e.net = 0

	// 3 inputs, 1 output
	case opcodes.Slice:
		e.net = -2

	// 4 inputs, 1 output
	case opcodes.SliceStep:
		e.net = -3

	// Jump unconditional, or on the passed arguments (JumpPassed): no stack effect, target in Op3
	case opcodes.Jump, opcodes.JumpPassed:
		e.net = 0
		e.target = int(ci.Op3)

	// Jump conditional, pops condition then branches; target in Op3
	case opcodes.JumpFalsy, opcodes.AndJump, opcodes.OrJump:
		e.net = -1
		e.target = int(ci.Op3)

	// Pops the tested value; the taken branch pops Op1 more, or (JumpKeep) keeps the tested value
	case opcodes.JumpDefined:
		e.net = -1
		e.target = int(ci.Op3)
		e.branchNet = true
		e.takenNet = -1 - int(ci.Op1)
		if ci.Op2&bc.JumpKeep != 0 {
			e.takenNet = 0
		}

	// Raises: no stack effect
	case opcodes.NoResults:
		e.net = 0

	// Checks (and converts) a value in place, or a named result's slot: no stack effect
	case opcodes.CheckType, opcodes.CheckResult, opcodes.EnumConvert:
		e.net = 0

	// Replaces the top with a bool
	case opcodes.TypeTest:
		e.net = 0

	// Replaces the exports' record on top with the module value
	case opcodes.MakeModule:
		e.net = 0

	// Pushes the cached module, or the module's body for the call that follows (CallFunction 0 answers the module)
	case opcodes.ImportModule:
		e.net = 1

	// Caches the module on top, which stays
	case opcodes.StoreModule:
		e.net = 0

	// Return, no or 1 output depending on 8-bit operand
	case opcodes.Return:
		if ci.Op1 != 0 {
			e.net = -1
		} else {
			e.net = 0
		}

	// N inputs, 1 output, count in Op3 (record uses 2 * num pairs)
	case opcodes.MakeArray, opcodes.MakeRecord:
		e.net = 1 - int(ci.Op3)

	// 1 input (the value), N outputs (Op1); target-list index in Op3 (Unpack)
	case opcodes.Unpack:
		e.net = int(ci.Op1) - 1

	// 1 input (the array), Op1 outputs (its elements), or one (a new array: SpreadCopy)
	case opcodes.SpreadResults:
		e.net = int(ci.Op1) - 1
		if ci.Op2&bc.SpreadCopy != 0 {
			e.net = 0
		}

	// Call function: 1 + N inputs, 1 output; a spread argument is one of the N — the VM never expands it on the
	// caller's stack
	case opcodes.CallFunction:
		e.net = -int(ci.Op2) // 1 - 1 - N

	// Call member: receiver + N inputs, 1 output; arg count in Op1, a spread argument counted as one
	case opcodes.CallMember, opcodes.CallMemberSpread:
		e.net = -int(ci.Op1)

	// 1 input, 1 output; with ReadKeep the input stays: 2 on the stack
	case opcodes.AccessProperty:
		if ci.Op1&bc.ReadKeep != 0 {
			e.net = 1
		} else {
			e.net = 0
		}

	// 2 inputs (value, receiver), 0 outputs
	case opcodes.AssignProperty:
		e.net = -2

	// 3 inputs (value, receiver, key), 0 outputs
	case opcodes.AssignIndex:
		e.net = -3

	// 2 + N inputs (value, receiver, N items in Op1), 0 outputs
	case opcodes.AssignIndexN:
		e.net = -2 - int(ci.Op1)

	// 2 inputs (value, receiver), 0 outputs
	case opcodes.AssignPropertyN:
		e.net = -2

	// Make closure: N inputs, 1 output; static function index in Op3, free-count in Op2
	case opcodes.MakeClosure:
		e.net = 1 - int(ci.Op2)

	// receiver + N inputs, 0 outputs; arg count in Op1
	case opcodes.DeferMember:
		e.net = 0 - 1 - int(ci.Op1)

	// 1 + N inputs, 0 outputs
	case opcodes.Defer:
		e.net = 0 - 1 - int(ci.Op2)

	default:
		// Unknown opcode: panic to fail loudly. A silent default would silently under-approximate the stack depth and
		// risk runtime overflows.
		panic(fmt.Sprintf("compiler.analyzeOp: unknown opcode %s", ci.String()))
	}

	return e
}
