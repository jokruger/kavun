package bytecode

import (
	"fmt"
	"strings"
)

// Op1 flags of the single reads (AccessIndex, AccessProperty).
const (
	ReadSoft     uint8 = 1 << iota // a miss answers undefined instead of raising: the soft slot x[?k], x.?name
	ReadKeep                       // the operands (the receiver, and AccessIndex's key) stay on the stack below the result: the read of a conditional assignment's target
	ReadCompound                   // the read of a compound assignment's target (x[k] += v, x.f++): a strict miss gets that target's hint (core.CompoundTargetMissError), not the read's
)

// KeyMaskStatic is the Op2 flag of AccessIndexN whose soft mask does not fit Op3 (more than 32 items with mixed
// softness): Op3 is then the static Bytes index of the mask, bit i (low bit first in each octet) for item i.
const KeyMaskStatic uint16 = 1

// KeyGather is the Op2 flag of AccessIndexN that makes it the subset access x@(k1, ?k2, …): the parts are rebuilt
// in the receiver's own type (core.ReadSubset), a soft miss left out, instead of answered as an array.
const KeyGather uint16 = 2

// JumpKeep is the Op2 flag of JumpDefined that keeps the tested value when it is not undefined: the jump leaves it on
// the stack (and pops nothing more — Op1 is 0), and only an undefined one is popped. It is the absence fallback
// a ?? b: <a> JUMP_DEFINED(keep, end) <b> end:.
const JumpKeep uint16 = 1

// SpreadCopy is the Op2 flag of SpreadResults in a function that declares no result: return xs... answers a new array
// of the elements, whatever their count, instead of pushing one per declared result.
const SpreadCopy uint16 = 1

// UnpackDeclared is the Op2 flag of Unpack for a list that declares its targets by type (`any a, any b = xs`): a
// count refusal gets the hint written with declared targets (core.DeclaredUnpackCountHintFor). The bits above it
// hold 1 + the static string index of the type the targets share (`int a, int b = xs`: "int"); 0: `any`.
const UnpackDeclared uint16 = 1

// UnpackTypeMax is the largest 1 + static string index Unpack's Op2 holds above UnpackDeclared.
const UnpackTypeMax = 1<<15 - 1

// EnumType is the Op1 flag of LoadStaticEnum that pushes the enum's namespace value (core.Enum.TypeValue) instead of
// an element: what the compiled forms `x in status` and `for name, e in status` read.
const EnumType uint8 = 1

// CheckElements is the Op2 flag of CheckType for a typed rest target (`int ...tail = xs`): the value is the rest's
// array, and each element is checked, the array holding the stored values.
const CheckElements uint16 = 1

// Op1 flags of the slices (Slice, SliceStep): the soft bounds of x[?lo:?hi], clamped instead of raising. The same
// bits as core.SliceSoft, which the VM hands to the Slice hook.
const (
	SliceSoftLow  uint8 = 1 << iota // the start bound is soft
	SliceSoftHigh                   // the end bound is soft
)

// Op1 flags of the single writes (AssignIndex, AssignProperty).
const (
	// WriteValueOnTop: the value is above the target's operands (receiver[, key], value) instead of below them — the
	// conditional assignment, which evaluates its value after its target. A list key is then one key (the write
	// raises as for any key of the wrong type), never the multi-write.
	WriteValueOnTop uint8 = 1 << iota
	// WriteOneKey: the key is one key, never a list of keys — the write of a compound assignment (x[k] += v, x[k]++),
	// whose list key raises as any key of the wrong type does instead of taking the multi-write.
	WriteOneKey
)

type Instruction struct {
	Op  Opcode
	Op1 uint8
	Op2 uint16
	Op3 uint32
}

func (i Instruction) String() string {
	return fmt.Sprintf("%s(%d, %d, %d)", i.Op.String(), i.Op1, i.Op2, i.Op3)
}

func (i Instruction) EncodeBinary() ([]byte, error) {
	var b [8]byte
	b[0] = byte(i.Op)
	b[1] = i.Op1
	b[2] = byte(i.Op2 >> 8)
	b[3] = byte(i.Op2)
	b[4] = byte(i.Op3 >> 24)
	b[5] = byte(i.Op3 >> 16)
	b[6] = byte(i.Op3 >> 8)
	b[7] = byte(i.Op3)
	return b[:], nil
}

func (i *Instruction) DecodeBinary(data []byte) error {
	if len(data) < 8 {
		return fmt.Errorf("binary decoding failed: expected at least 8 bytes for instruction, got %d", len(data))
	}
	i.Op = Opcode(data[0])
	i.Op1 = data[1]
	i.Op2 = uint16(data[2])<<8 | uint16(data[3])
	i.Op3 = uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
	return nil
}

func (i Instruction) GobEncode() ([]byte, error) {
	return i.EncodeBinary()
}

func (i *Instruction) GobDecode(data []byte) error {
	return i.DecodeBinary(data)
}

type Instructions []Instruction

func (is Instructions) String() string {
	var sb strings.Builder
	for i, inst := range is {
		fmt.Fprintf(&sb, "%04d: %s\n", i, inst.String())
	}
	return sb.String()
}

func (is Instructions) Equal(other Instructions) bool {
	if len(is) != len(other) {
		return false
	}
	for i := range is {
		if is[i] != other[i] {
			return false
		}
	}
	return true
}

func (is Instructions) EncodeBinary() ([]byte, error) {
	var b []byte
	for _, inst := range is {
		eb, err := inst.EncodeBinary()
		if err != nil {
			return nil, fmt.Errorf("failed to encode instruction: %w", err)
		}
		b = append(b, eb...)
	}
	return b, nil
}

func (is *Instructions) DecodeBinary(data []byte) error {
	if len(data)%8 != 0 {
		return fmt.Errorf("binary decoding failed: expected data length to be a multiple of 8, got %d", len(data))
	}
	count := len(data) / 8
	*is = make(Instructions, count)
	for i := 0; i < count; i++ {
		offset := i * 8
		if err := (*is)[i].DecodeBinary(data[offset : offset+8]); err != nil {
			return fmt.Errorf("failed to decode instruction at index %d: %w", i, err)
		}
	}
	return nil
}

func (is Instructions) GobEncode() ([]byte, error) {
	return is.EncodeBinary()
}

func (is *Instructions) GobDecode(data []byte) error {
	return is.DecodeBinary(data)
}
