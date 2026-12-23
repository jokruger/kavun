package core

import (
	"math/bits"
	"unsafe"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/seq"
)

// The memory budget's size estimates (vm.Limits.MaxMemory): what a value of each kind costs in bytes, used by the
// charges made before every allocation (Charge, Growth) and by the measurement of what a run holds. They are
// ESTIMATES — the Go structure behind a value and its elements; a map as Go lays it out (MapFootprint), the
// allocator's size classes elsewhere ignored — so a run's figure is within some percent of what Go holds for it,
// never exact. Every one is in bytes; a count is never negative.
const (
	// ValueSize is one Value: an array element, a stack slot, a map's value.
	ValueSize = int64(unsafe.Sizeof(Value{}))

	// StringHeaderSize is the boxed Go string header a string value points at; its octets come on top.
	StringHeaderSize = int64(unsafe.Sizeof(""))

	// ArrayHeaderSize, BytesHeaderSize, RunesHeaderSize are the container bodies a value points at; the elements
	// come on top.
	ArrayHeaderSize = int64(unsafe.Sizeof(Array{}))
	BytesHeaderSize = int64(unsafe.Sizeof(Bytes{}))
	RunesHeaderSize = int64(unsafe.Sizeof(Runes{}))

	// MapHeaderSize is a dict's or a record's body with its Go map's fixed part (the runtime's map header) — an
	// empty map; MapFootprint adds the storage of its entries.
	MapHeaderSize = int64(unsafe.Sizeof(Dict{})) + mapStructSize

	// MapEntrySize is one entry added to a dict or a record, without its key's octets: the key's string header and
	// the Value in a slot, its control byte, and the spare slots Go's map keeps on average (the charge of one
	// write; MapFootprint is the size of a whole map).
	MapEntrySize = (StringHeaderSize + ValueSize + 1) * 3 / 2

	// DecimalSize is a decimal's body.
	DecimalSize = int64(unsafe.Sizeof(dec128.Dec128{}))

	// RangeSize is a range's body.
	RangeSize = int64(unsafe.Sizeof(IntRange{}))

	// FreeVarSize is one captured variable (a closure's cell).
	FreeVarSize = int64(unsafe.Sizeof(FreeVar{}))

	// BoundMemberSize is a bound member, x.name read as a value: its body.
	BoundMemberSize = int64(unsafe.Sizeof(BoundMember{}))

	// ClosureSize is a closure without its captured cells: the CompiledFunction body; each cell it references is
	// a pointer (8 bytes) in its Free slice.
	ClosureSize = int64(unsafe.Sizeof(CompiledFunction{}))
)

// StringFootprint is a string of n octets.
func StringFootprint(n int) int64 {
	return StringHeaderSize + int64(n)
}

// ArrayFootprint is an array of n elements.
func ArrayFootprint(n int) int64 {
	return ArrayHeaderSize + int64(n)*ValueSize
}

// BytesFootprint is a bytes of n octets.
func BytesFootprint(n int) int64 {
	return BytesHeaderSize + int64(n)
}

// RunesFootprint is a runes of n symbols.
func RunesFootprint(n int) int64 {
	return RunesHeaderSize + int64(n)*4
}

// Go's map layout (the swiss table of Go 1.24 and later), as MapFootprint models it: slots in groups of 8, each
// group 8 control bytes and 8 slots (a key's string header and a Value); a map of up to 8 entries is one group; a
// bigger one is a directory of tables, each a power-of-two count of slots up to 1024, kept at most 7/8 full — a
// table that would pass it doubles, a full 1024-slot table splits in two.
const (
	mapStructSize     = 48   // the runtime's map header
	mapTableSize      = 32   // one table's header
	mapGroupSlots     = 8    // slots per group
	mapMaxTableSlots  = 1024 // the most slots a table holds before it splits
	mapMaxTableFill   = mapMaxTableSlots * 7 / 8
	mapGroupSize      = 8 + mapGroupSlots*(StringHeaderSize+ValueSize)
	mapSmallAllocSize = 32 << 10 // allocations up to this come from size classes, larger ones from whole pages
)

// MapFootprint is a dict or a record of n entries whose keys hold keyOctets octets in all: its body, Go's map with
// its groups, tables and directory (see the layout above) and the keys' octets. Measured against the heap Go holds
// for maps of 1 … 1 000 000 entries, it is within a few percent where the table count is settled; near a size where
// the tables split it can be off by up to a third in either direction (the split comes with the hashes).
func MapFootprint(n, keyOctets int) int64 {
	size := MapHeaderSize + int64(keyOctets)
	switch {
	case n == 0:
	case n <= mapGroupSlots:
		size += allocSize(mapGroupSize)
	case n <= mapMaxTableFill:
		slots := int64(16)
		for slots*7/8 < int64(n) {
			slots *= 2
		}
		size += 8 + mapTableSize + allocSize(slots/mapGroupSlots*mapGroupSize)
	default:
		tables := int64(1)
		for tables*mapMaxTableFill < int64(n) {
			tables *= 2
		}
		size += allocSize(8*tables) + tables*(mapTableSize+allocSize(mapMaxTableSlots/mapGroupSlots*mapGroupSize))
	}
	return size
}

// MapGrowth is the charge of k entries written into a dict's or a record's map of n entries (key octets apart): k ×
// MapEntrySize, or — where the writes take the map past a size at which MapFootprint steps up (the group becomes a
// table, a table doubles, the tables split: the model the memory walk measures) — that step, when larger. So a map
// grown one entry at a time feeds the trigger as fast as the walk sees it grow, and a step is refused before the
// write when it cannot fit. One entry written below a step is MapEntrySize, decided without computing the model.
func MapGrowth(n, k int) int64 {
	c := int64(k) * MapEntrySize
	if k <= 0 || (k == 1 && !mapStepAt(n)) {
		return c
	}
	return max(c, MapFootprint(n+k, 0)-MapFootprint(n, 0))
}

// MapWriteCharge is the charge of k entries written into recv (an index or a selector write, a multi-write):
// MapGrowth for a dict or a record, k × MapEntrySize for any other receiver.
func MapWriteCharge(recv Value, k int) int64 {
	switch recv.Type {
	case value.Dict:
		return MapGrowth(len((*Dict)(recv.Ptr).Elements), k)
	case value.Record:
		return MapGrowth(len((*Record)(recv.Ptr).Elements), k)
	}
	return int64(k) * MapEntrySize
}

// mapStepAt reports whether a map of n+1 entries has a larger layout than one of n in MapFootprint's model: the first
// group (n 0), the first table (n mapGroupSlots), and every fill limit after — 7/8 of a table of 16 · 2^k slots up to
// mapMaxTableSlots, then mapMaxTableFill · 2^k for the split tables: n = 14 · 2^k throughout.
func mapStepAt(n int) bool {
	if n <= mapGroupSlots {
		return n == 0 || n == mapGroupSlots
	}
	q := n / 14
	return n%14 == 0 && q&(q-1) == 0
}

// allocSize is what Go's allocator takes for an allocation of n bytes: a size class (modelled as steps of an eighth
// of the power of two below, or 32 bytes for small sizes) up to 32 KB, whole 8 KB pages above.
func allocSize(n int64) int64 {
	var step int64
	switch {
	case n > mapSmallAllocSize:
		step = 8 << 10
	case n <= 512:
		step = 32
	default:
		step = 1 << (bits.Len64(uint64(n)) - 4)
	}
	return (n + step - 1) / step * step
}

// KeysFootprint is an array of n strings whose octets are shared with what they were read from (a map's keys): the
// array and each string's boxed header.
func KeysFootprint(n int) int64 {
	return ArrayFootprint(n) + int64(n)*StringHeaderSize
}

// EntriesFootprint is an array of n [key, value] entries whose keys' octets are shared with the map they were read
// from (dict.array(), array(record)): the array, and per entry a 2-element array and the key's boxed header.
func EntriesFootprint(n int) int64 {
	return ArrayFootprint(n) + int64(n)*(ArrayFootprint(2)+StringHeaderSize)
}

// ClosureFootprint is a closure capturing n variables, its cells not included (FreeVarSize each, charged where a
// cell is made).
func ClosureFootprint(n int) int64 {
	return ClosureSize + int64(n)*8
}

// Charge charges n bytes, the estimated size of what the operation name is about to make, to the run vm belongs to
// (VM.Charge) — ALWAYS BEFORE the allocation it pays for: the call every allocation of a member, builtin, module
// function or type hook makes, and the one a host native or host type makes for its own. A charge that cannot fit
// the budget is refused with the fatal memory_limit and nothing is allocated. A count-driven size (repeat, a pad
// width, a materialised range) is checked against seq.MaxSequenceLen first (the argument's recoverable
// invalid_value), then charged, then made. A result built in steps charges each growth step before it (Growth).
// A nil vm — Go code calling outside a run — charges nothing and answers nil. A non-nil error is the fatal
// memory_limit: return it unchanged, never wrap or recover it.
func Charge(vm VM, name string, n int64) error {
	if vm == nil {
		return nil
	}
	return vm.Charge(name, n)
}

// PushRoot makes the values *vs points at part of what the run vm belongs to holds, until the matching PopRoot
// (VM.PushRoot): the call a native makes — beside its charges — when it keeps values across the callbacks it makes,
// so the measurements a callback's allocations trigger see them:
//
//	out := make([]Value, 0, n)
//	PushRoot(vm, &out)
//	defer PopRoot(vm)
//
// The slice is read through the pointer at each measurement, so one that grows (append) is seen whole. A nil vm does
// nothing.
func PushRoot(vm VM, vs *[]Value) {
	if vm != nil {
		vm.PushRoot(vs)
	}
}

// PushRootFixed is PushRoot for a slice filled in place whose length does not change while it is pushed (results
// written by index into a slice made at their full length): cheaper — no pointer, nothing moved to the heap.
func PushRootFixed(vm VM, vs []Value) {
	if vm != nil {
		vm.PushRootFixed(vs)
	}
}

// PushRootValue is PushRoot for one value (a reduce's accumulator, a min_by's best key), read through v.
func PushRootValue(vm VM, v *Value) {
	if vm != nil {
		vm.PushRootValue(v)
	}
}

// PopRoot ends the innermost PushRoot / PushRootValue of vm. A nil vm does nothing.
func PopRoot(vm VM) {
	if vm != nil {
		vm.PopRoot()
	}
}

// Growth charges a result built in steps (a filter, a regex expansion, a multi-read grown chunk by chunk) so that
// every charge is checked against its CUMULATIVE size: before a step makes the result total bytes, Grow charges the
// full new size, projected a quarter past what was last charged, whenever total passes it — so one charge is the
// whole result, and a result that cannot fit is refused at the step that would pass the budget, before it is made.
// The charges add up to a few times the result (a trigger allows it); the projection may refuse a result within a
// quarter of the headroom. The zero value is ready.
type Growth struct {
	charged int64
}

// Grow charges, for the operation name, a result about to reach total bytes (see Growth).
func (g *Growth) Grow(vm VM, name string, total int64) error {
	if total <= g.charged {
		return nil
	}
	n := max(total, g.charged+g.charged/4)
	if err := Charge(vm, name, n); err != nil {
		return err
	}
	g.charged = n
	return nil
}

// RenderBudget charges the text a render makes (format(x), a format template, x.format(), an f-string's
// placeholders, json.encode) BEFORE the render builds it: a render's size is not bounded by what the run holds — an
// array holding one big string many times holds little and renders every copy, nested sharing multiplies at every
// level — so its estimate is walked first (each leaf's text estimated by its type: an int its digits, a string its
// octets and quotes, …) and charged before anything is built. A render estimated at up to renderFree octets is
// charged once, its estimate exactly; past that the walk charges the WHOLE estimate so far, projected to twice what
// it last charged, each time it passes it — so every check sees the cumulative size, and a render that cannot fit is
// refused while it is walked, before it is made (the charges then add up to two or three times the estimate). A nil
// vm charges nothing and walks nothing. The zero value with vm and name set is ready.
//
// The walk visits a shared body once per occurrence, as the render would, so over a structure sharing its parts it
// can run far longer than what the run holds suggests: it stops as soon as the estimate passes what the budget has
// left (the first check past the headroom refuses it with memory_limit), and it polls the run's abort every
// abortPollParts parts (ErrAborted) — which is what stops it without a memory limit.
type RenderBudget struct {
	vm      VM
	name    string
	total   int64 // the estimate so far, in octets
	charged int64 // the estimate the charges made so far cover
	parts   int   // parts visited since the last abort poll

	json   bool  // JSON (ChargeJSON, ChargeJSONIndent): a string alone is built too, quoted; a size limit
	lines  bool  // multiline JSON (ChargeJSONIndent): every part on its own line
	indent int64 // the octets of one level's indent of multiline JSON
}

// NewRenderBudget answers a budget charging to vm for the operation name.
func NewRenderBudget(vm VM, name string) *RenderBudget {
	return &RenderBudget{vm: vm, name: name}
}

// Add charges the estimated render of v.
func (b *RenderBudget) Add(v Value) error {
	if b.vm == nil {
		return nil
	}
	if err := b.walk(v, 0); err != nil {
		return err
	}
	return b.settle(true)
}

// AddText charges n octets of text the render copies as they are (a template's literal text, a padding width).
func (b *RenderBudget) AddText(n int) error {
	if b.vm == nil {
		return nil
	}
	b.total += int64(n)
	return b.settle(true)
}

// settle charges what the estimate passed since the last charge (see RenderBudget): up to renderFree, at the end
// of a value (final), the difference; past it, at every check, the whole estimate projected to twice the last.
func (b *RenderBudget) settle(final bool) error {
	t := StringHeaderSize + b.total
	if t <= b.charged {
		return nil
	}
	if t <= renderFree {
		if !final {
			return nil
		}
		n := t - b.charged
		b.charged = t
		return Charge(b.vm, b.name, n)
	}
	n := max(t, 2*b.charged)
	if err := Charge(b.vm, b.name, n); err != nil {
		return err
	}
	b.charged = n
	return nil
}

// ChargeRender charges, for the operation name, the estimated text of rendering v: RenderBudget for one value.
func ChargeRender(vm VM, name string, v Value) error {
	if vm == nil {
		return nil
	}
	return NewRenderBudget(vm, name).Add(v)
}

// ChargeJSON charges, for the operation name, the estimated text of v's compact JSON (EncodeJSONChecked):
// RenderBudget for v, where a string alone counts too — the encoder builds its quoted copy, while a render shares
// it. Escapes are not counted (the exact size is charged once the JSON is built).
func ChargeJSON(vm VM, name string, v Value) error {
	if vm == nil {
		return nil
	}
	b := RenderBudget{vm: vm, name: name, json: true}
	return b.Add(v)
}

// ChargeJSONIndent charges, for the operation name, the estimated text of v's multiline JSON with indent octets per
// level (EncodeJSONIndent): ChargeJSON's estimate, plus a line — a newline, depth × indent, a space after a name —
// for every part and for every container's closing bracket. With or without a vm it refuses, with invalid_value, JSON
// estimated past seq.MaxSequenceLen octets, as soon as the walk passes it — before the indent or the JSON is built (a
// nil vm walks for this check only, charging nothing, polling no abort).
func ChargeJSONIndent(vm VM, name string, v Value, indent int) error {
	b := RenderBudget{vm: vm, name: name, json: true, lines: true, indent: int64(indent)}
	if err := b.walk(v, 0); err != nil {
		return err
	}
	return b.settle(true)
}

// ChargeFormat charges, for the operation name, the estimated text of rendering v per the spec sp (a format member,
// an f-string placeholder): RenderBudget for v, then the spec's padding width and a layout's expansion (at most 5
// octets per octet of a time / date layout) — BEFORE the render builds it.
func ChargeFormat(vm VM, name string, v Value, sp fspec.FormatSpec) error {
	if vm == nil {
		return nil
	}
	b := RenderBudget{vm: vm, name: name}
	if err := b.walk(v, 0); err != nil {
		return err
	}
	b.total += int64(sp.Width) + 5*int64(len(sp.Tail))
	return b.settle(true)
}

// The estimates of a render, in octets.
const (
	renderScalar = 48       // a value of a type without its own estimate (a host value, …)
	renderFloat  = 24       // a float, a decimal: their shortest round-trip text, about
	renderTime   = 36       // a time with its zone
	renderFree   = 64 << 10 // a render estimated up to this is charged once, exactly (RenderBudget)
	renderStep   = 64 << 10 // past renderFree the walk checks every this many octets estimated
)

// renderLeaf is the estimated render of v, no container, inside a container's render (quoted where it is text).
func renderLeaf(v Value) int64 {
	switch v.Type {
	case value.Int:
		n, i := int64(1), int64(v.Data)
		if i < 0 {
			n, i = 2, -i // the sign; MinInt64 stays negative and counts its one digit less
		}
		for ; i >= 10; i /= 10 {
			n++
		}
		return n
	case value.Bool:
		return 5
	case value.Undefined:
		return 9
	case value.Byte, value.Rune:
		return 6
	case value.Float, value.Decimal:
		return renderFloat
	case value.Time:
		return renderTime
	case value.Date:
		return 18
	case value.UUID:
		return 38
	case value.String:
		return int64(len(*(*string)(v.Ptr))) + 2
	case value.Runes:
		return int64(len((*Runes)(v.Ptr).Elements)) + 3
	case value.Bytes:
		return 5*int64(len((*Bytes)(v.Ptr).Elements)) + 9
	}
	return renderScalar
}

// walk adds v's estimated render to the total — each leaf's text once, a container's punctuation, nothing per level
// on top — checking the budget each time the estimate passes a multiple of renderStep beyond renderFree, so that a
// render that cannot fit is refused while it is walked: the walk's work is bounded by the budget. The caller
// settles the end. A container nested deeper than MaxNestingDepth (or one holding itself) raises the fatal
// NestingError, as the render would.
func (b *RenderBudget) walk(v Value, depth int) error {
	if nestingTypes[v.Type] && depth >= MaxNestingDepth {
		return NestingError(b.name)
	}
	before := b.total
	if b.lines {
		line := 1 + int64(depth)*b.indent
		if depth > 0 {
			b.total += line + 1 // its line, and the space after its name
		}
		if nestingTypes[v.Type] {
			b.total += line // the closing bracket's line
		}
	}
	if b.parts++; b.parts >= abortPollParts {
		b.parts = 0
		if b.vm != nil && b.vm.Context().Err() != nil {
			return ErrAborted
		}
	}
	switch v.Type {
	case value.String:
		if depth > 0 || b.json { // a render of a string alone shares its octets; JSON builds a quoted copy
			b.total += renderLeaf(v)
		}
	case value.Array: // [e, e, …]
		elems := (*Array)(v.Ptr).Elements
		b.total += 2 + 2*int64(max(len(elems)-1, 0))
		for _, e := range elems {
			if err := b.walk(e, depth+1); err != nil {
				return err
			}
		}
	case value.Dict, value.Record: // dict({"k": e, …}), {"k": e, …}
		m, _ := v.AsDict()
		b.total += 8 + 2*int64(max(len(m)-1, 0))
		for k, e := range m {
			b.total += int64(len(k)) + 4
			if err := b.walk(e, depth+1); err != nil {
				return err
			}
		}
	case value.Error:
		b.total += 8
		if err := b.walk((*Error)(v.Ptr).Payload, depth+1); err != nil {
			return err
		}
	default:
		b.total += renderLeaf(v)
	}
	if b.lines && b.total > seq.MaxSequenceLen { // each step adds far less than int64 can hold past the limit
		return jsonSizeError(b.name)
	}
	if b.total > renderFree && b.total/renderStep != before/renderStep {
		return b.settle(false)
	}
	return nil
}
