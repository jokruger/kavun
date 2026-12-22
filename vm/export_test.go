package vm

import bc "github.com/jokruger/kavun/core/bytecode"

// StaleRefs answers where the VM still references what the run has left: the stack slots at or above sp holding a
// reference (a vacated slot may keep a scalar — an int, a bool — which references nothing), and the frames at or
// above framesIndex that still hold a function, free variables, deferred calls, an in-flight error or an owner. Both
// are empty when every vacated slot and frame was cleared.
func (v *VM) StaleRefs() (slots, frames []int) {
	for i := v.sp; i < len(v.stack); i++ {
		if v.stack[i].Ptr != nil {
			slots = append(slots, i)
		}
	}
	for i := v.framesIndex; i < len(v.frames); i++ {
		f := &v.frames[i]
		if f.fn != nil || f.freeVars != nil || f.defers != nil || f.inFlightErr.Ptr != nil || f.deferredFor != nil {
			frames = append(frames, i)
		}
	}
	return slots, frames
}

// Walks answers how many times the current or last run measured what it holds (measureHeld).
func (v *VM) Walks() int {
	return v.walks
}

// Roots answers how many native roots (PushRoot) the VM still keeps.
func (v *VM) Roots() int {
	return len(v.roots)
}

// DisasmDecodes reports whether the disassembler decodes op's operands itself rather than listing all three raw.
func DisasmDecodes(op bc.Opcode) bool {
	d := disassembler{b: &Bytecode{}}
	_, _, ok := d.decodeKnown(&unitInfo{}, bc.Instruction{Op: op})
	return ok
}

// DisasmRegexLiteral is the disassembler's spelling of a static regex pattern.
var DisasmRegexLiteral = regexLiteral
