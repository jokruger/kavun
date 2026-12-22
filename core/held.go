package core

import (
	"regexp"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/jokruger/kavun/core/value"
)

// The memory walk: what a run HOLDS, estimated in bytes with the sizes the charges use (footprint.go), measured when
// a run with a memory limit has charged enough to be due a check (vm.Limits.MaxMemory). It is synchronous — the
// run that is due pauses, nothing else does — and iterative: an explicit work stack, never the Go stack, so a value
// nested arbitrarily deep is walked like a flat one, and a value that holds itself ends at its mark.
//
// What is counted, per kind:
//   - a container body (array, dict, record, bytes, runes, error, closure, captured cell, iterator) ONCE however
//     many values share it: its header carries the walk's mark, the epoch of the walk that last visited it. The
//     epoch is unique per walk across the process (heldEpoch) and the mark is read and written atomically, so two
//     runs walking one shared frozen value at once can only count it more than once, never miss it;
//   - a view of an array, bytes or runes (slice_view, chunk_view) its source's WHOLE storage — what the view keeps
//     alive, its source dropped or not — once per walk, by the storage's address, and for an array every Value in
//     it; a source still held counts its storage again with its own body (an overestimate while both are held);
//   - a dict or record view the map with its body, as its source does (counted twice while both are held);
//   - an iterator what it iterates through that value (once, with its body) — a dict iterator its sorted keys on top;
//   - a regex its compiled program once, as estimated when the run compiled it (a constant or a host's regex, a
//     fixed size);
//   - a string per reference, its octets and header (no header to mark), at least SmallStringShare octets (a piece
//     of a small source shares its octets, Substring) — except one of at least SharedStringSize octets, counted once
//     per walk by its octets' address; a dict's or record's key the same floor;
//   - a decimal, time, uuid, range, bound member or builtin closure per reference (small, fixed);
//   - an enum element nothing (its value is static, the enum's data), a builtin function nothing;
//   - a host type what its Footprint hook reports, else HostValueSize.
//
// The static pool's strings, runes, bytes, functions, decimals, times and ranges are code, not the run's data
// (constants folded at compile time included): a value pointing into the pool is not counted.

// SharedStringSize is the size from which a string's octets are counted once per walk however many values hold
// them; a shorter one is counted per reference.
const SharedStringSize = 1024

// HostValueSize is what a value of a type without a Footprint hook counts (a host type, a module-owned type): its
// body's header, estimated; what the body references is not seen.
const HostValueSize = 64

// The walk's fixed sizes of the bodies it counts per reference.
const (
	errorSize          = int64(unsafe.Sizeof(Error{}))
	timeSize           = int64(unsafe.Sizeof(time.Time{}))
	uuidSize           = 16
	regexSize          = int64(unsafe.Sizeof(Regex{}) + unsafe.Sizeof(regexp.Regexp{}))
	builtinClosureSize = int64(unsafe.Sizeof(BuiltinClosure{}))
	sourceModuleSize   = int64(unsafe.Sizeof(SourceModule{}))
	arrayIteratorSize  = int64(unsafe.Sizeof(ArrayIterator{}))
	dictIteratorSize   = int64(unsafe.Sizeof(DictIterator{}))
	bytesIteratorSize  = int64(unsafe.Sizeof(BytesIterator{}))
	runesIteratorSize  = int64(unsafe.Sizeof(RunesIterator{}))
	rangeIteratorSize  = int64(unsafe.Sizeof(IntRangeIterator{}))
)

// heldEpoch numbers the walks of the process: each walk takes the next, so a mark left by any earlier walk — of
// this run or of another — never reads as visited.
var heldEpoch atomic.Uint64

// heldMark is the walk's visit mark in a body's header: the epoch of the walk that last visited it. Only the walk
// touches it, always through sync/atomic (a plain uint64, not atomic.Uint64, so the headers stay copyable values; the
// release targets are 64-bit, where a uint64 field is 8-byte aligned). A copy of a header carries an older walk's
// epoch, which no later walk reads as its own.
type heldMark struct {
	epoch uint64
}

// visit marks the body visited by the walk epoch and answers whether it was not yet.
func (m *heldMark) visit(epoch uint64) bool {
	if atomic.LoadUint64(&m.epoch) == epoch {
		return false
	}
	return atomic.SwapUint64(&m.epoch, epoch) != epoch
}

// span is an address range [lo, hi): a static pool slice.
type span struct {
	lo, hi uintptr
}

func spanOf[T any](s []T) span {
	if len(s) == 0 {
		return span{}
	}
	var t T
	lo := uintptr(unsafe.Pointer(unsafe.SliceData(s)))
	return span{lo, lo + uintptr(len(s))*unsafe.Sizeof(t)}
}

func (s span) has(p unsafe.Pointer) bool {
	u := uintptr(p)
	return u >= s.lo && u < s.hi
}

// stringKey is a string's octets: their address and length.
type stringKey struct {
	p *byte
	n int
}

// HeldWalker measures what a run holds: Begin, then the roots (Add, AddCell, AddClosure, AddBytes), then Held. Its
// storage is reused across walks; the zero value is ready. Not safe for concurrent use: one per run.
type HeldWalker struct {
	epoch    uint64
	total    int64
	work     []Value
	strings  map[stringKey]struct{}
	backings map[unsafe.Pointer]struct{} // the views' source storages counted by this walk
	static   [7]span                     // the static pool's strings, runes, bytes, functions, decimals, times, ranges
	visitFn  func(Value)
}

// Begin starts a walk of a run whose code is static (nil: none).
func (w *HeldWalker) Begin(static *Static) {
	w.epoch = heldEpoch.Add(1)
	w.total = 0
	w.static = [7]span{}
	if static != nil {
		w.static = [7]span{spanOf(static.Strings), spanOf(static.Runes), spanOf(static.Bytes),
			spanOf(static.CompiledFunctions), spanOf(static.Decimals), spanOf(static.Times), spanOf(static.Ranges)}
	}
	if w.visitFn == nil {
		w.visitFn = w.visit
	}
}

// AddBytes counts n bytes the run holds outside any value (a deferred call's entry).
func (w *HeldWalker) AddBytes(n int64) {
	w.total += n
}

// AddValues counts every value of vs (a root: globals, the operand stack).
func (w *HeldWalker) AddValues(vs []Value) {
	for i := range vs {
		if vs[i].Ptr != nil {
			w.Add(vs[i])
		}
	}
}

// AddCell counts a captured variable's cell and what it holds.
func (w *HeldWalker) AddCell(fv *FreeVar) {
	if fv != nil {
		w.Add(Value{Type: value.ValuePtr, Ptr: unsafe.Pointer(fv)})
	}
}

// AddClosure counts a closure and its cells.
func (w *HeldWalker) AddClosure(fn *CompiledFunction) {
	if fn != nil {
		w.Add(Value{Type: value.CompiledFunction, Ptr: unsafe.Pointer(fn)})
	}
}

// Held drains the walk and answers what it counted, in bytes. The work stack is cleared, so the walker keeps no
// reference to the run's values.
func (w *HeldWalker) Held() int64 {
	for len(w.work) > 0 {
		n := len(w.work) - 1
		v := w.work[n]
		w.work[n] = Value{}
		w.work = w.work[:n]
		w.body(v)
	}
	if cap(w.work) > 1<<16 {
		w.work = nil
	}
	if len(w.strings) > 1<<12 {
		w.strings = nil
	} else {
		clear(w.strings)
	}
	if len(w.backings) > 1<<12 {
		w.backings = nil
	} else {
		clear(w.backings)
	}
	return w.total
}

// visit is the callback a Footprint hook hands its values to: a value whose type reports through its own hook is
// queued (a chain of host values is walked from the work stack, not by recursion), any other is added.
func (w *HeldWalker) visit(v Value) {
	if v.Ptr != nil && ValueTypes[v.Type].Footprint != nil {
		w.work = append(w.work, v)
		return
	}
	w.Add(v)
}

// push queues a body not yet visited by this walk.
func (w *HeldWalker) push(m *heldMark, v Value) {
	if m.visit(w.epoch) {
		w.work = append(w.work, v)
	}
}

// Add counts v: a value of a fixed size at once, a body by queueing it (once per walk).
func (w *HeldWalker) Add(v Value) {
	if v.Ptr == nil {
		return
	}
	switch v.Type {
	case value.String:
		if w.static[0].has(v.Ptr) {
			return
		}
		s := *(*string)(v.Ptr)
		if len(s) >= SharedStringSize {
			k := stringKey{unsafe.StringData(s), len(s)}
			if _, seen := w.strings[k]; seen {
				return
			}
			if w.strings == nil {
				w.strings = make(map[stringKey]struct{})
			}
			w.strings[k] = struct{}{}
		}
		w.total += heldStringSize(len(s))
	case value.Array:
		w.push(&(*Array)(v.Ptr).mark, v)
	case value.Dict:
		w.push(&(*Dict)(v.Ptr).mark, v)
	case value.Record:
		w.push(&(*Record)(v.Ptr).mark, v)
	case value.Bytes:
		if !w.static[2].has(v.Ptr) {
			w.push(&(*Bytes)(v.Ptr).mark, v)
		}
	case value.Runes:
		if !w.static[1].has(v.Ptr) {
			w.push(&(*Runes)(v.Ptr).mark, v)
		}
	case value.Error:
		w.push(&(*Error)(v.Ptr).mark, v)
	case value.CompiledFunction:
		if !w.static[3].has(v.Ptr) {
			w.push(&(*CompiledFunction)(v.Ptr).mark, v)
		}
	case value.ValuePtr: // a captured variable's cell: every value_ptr points at a FreeVar's Value, its first field
		w.push(&(*FreeVar)(v.Ptr).mark, v)
	case value.ArrayIterator:
		w.push(&(*ArrayIterator)(v.Ptr).mark, v)
	case value.DictIterator:
		w.push(&(*DictIterator)(v.Ptr).mark, v)
	case value.BytesIterator:
		w.push(&(*BytesIterator)(v.Ptr).mark, v)
	case value.RunesIterator:
		w.push(&(*RunesIterator)(v.Ptr).mark, v)
	case value.BoundMember: // per reference; a receiver that is itself a bound member is queued (a chain: no recursion)
		w.total += BoundMemberSize
		if r := (*BoundMember)(v.Ptr).Receiver; r.Type == value.BoundMember {
			w.work = append(w.work, r)
		} else {
			w.Add(r)
		}
	case value.SourceModule:
		w.total += sourceModuleSize
		w.Add((*SourceModule)(v.Ptr).roster)
	case value.Decimal:
		if !w.static[4].has(v.Ptr) {
			w.total += DecimalSize
		}
	case value.Time:
		if !w.static[5].has(v.Ptr) {
			w.total += timeSize
		}
	case value.UUID:
		w.total += uuidSize
	case value.IntRange:
		if !w.static[6].has(v.Ptr) {
			w.total += RangeSize
		}
	case value.IntRangeIterator:
		w.total += rangeIteratorSize
	case value.Regex:
		w.push(&(*Regex)(v.Ptr).mark, v)
	case value.BuiltinClosure:
		w.total += builtinClosureSize
	case value.Enum, value.BuiltinFunction, value.FormatSpec:
		// static: the enum's data, the builtin registry, the static pool
	default:
		if fp := ValueTypes[v.Type].Footprint; fp != nil {
			w.total += fp(v, w.visitFn)
		} else {
			w.total += HostValueSize
		}
	}
}

// body counts a queued body and adds what it references.
func (w *HeldWalker) body(v Value) {
	switch v.Type {
	case value.Array:
		a := (*Array)(v.Ptr)
		if a.backing != nil {
			w.total += ArrayHeaderSize
			if w.firstBacking(unsafe.Pointer(unsafe.SliceData(*a.backing))) {
				w.total += int64(len(*a.backing)) * ValueSize
				w.AddValues(*a.backing)
			}
			break
		}
		if a.viewed && !w.firstBacking(unsafe.Pointer(unsafe.SliceData(a.Elements))) {
			w.total += ArrayHeaderSize // its storage was counted through one of its views
		} else {
			w.total += ArrayFootprint(sliceSize(len(a.Elements), cap(a.Elements), a.IsView))
		}
		w.AddValues(a.Elements)
	case value.Dict:
		w.addMap((*Dict)(v.Ptr).Elements)
	case value.Record:
		w.addMap((*Record)(v.Ptr).Elements)
	case value.Bytes:
		b := (*Bytes)(v.Ptr)
		if b.backing != nil {
			w.total += BytesHeaderSize
			if w.firstBacking(unsafe.Pointer(unsafe.SliceData(*b.backing))) {
				w.total += int64(len(*b.backing))
			}
			break
		}
		if b.viewed && !w.firstBacking(unsafe.Pointer(unsafe.SliceData(b.Elements))) {
			w.total += BytesHeaderSize // its storage was counted through one of its views
			break
		}
		w.total += BytesFootprint(sliceSize(len(b.Elements), cap(b.Elements), b.IsView))
	case value.Runes:
		r := (*Runes)(v.Ptr)
		if r.backing != nil {
			w.total += RunesHeaderSize
			if w.firstBacking(unsafe.Pointer(unsafe.SliceData(*r.backing))) {
				w.total += 4 * int64(len(*r.backing))
			}
			break
		}
		if r.viewed && !w.firstBacking(unsafe.Pointer(unsafe.SliceData(r.Elements))) {
			w.total += RunesHeaderSize // its storage was counted through one of its views
			break
		}
		w.total += RunesFootprint(sliceSize(len(r.Elements), cap(r.Elements), r.IsView))
	case value.Regex:
		o := (*Regex)(v.Ptr)
		w.total += regexSize + o.size
		if o.fullDone.Load() && o.full != nil { // the anchored form, built on first use: about the same again
			w.total += max(o.size, regexSize)
		}
	case value.Error:
		w.total += errorSize
		w.Add((*Error)(v.Ptr).Payload)
	case value.CompiledFunction:
		fn := (*CompiledFunction)(v.Ptr)
		w.total += ClosureFootprint(len(fn.Free))
		for _, fv := range fn.Free {
			w.AddCell(fv)
		}
	case value.ValuePtr:
		w.total += FreeVarSize
		w.Add((*FreeVar)(v.Ptr).Value)
	case value.ArrayIterator: // the elements through what it iterates (once, with that body), else its window
		it := (*ArrayIterator)(v.Ptr)
		w.total += arrayIteratorSize
		if it.src != nil && unsafe.SliceData(it.src.Elements) == unsafe.SliceData(it.Elements) {
			w.Add(Value{Type: value.Array, Ptr: unsafe.Pointer(it.src)})
			break
		}
		w.total += int64(cap(it.Elements)) * ValueSize // the storage it keeps alive, spare capacity included
		w.AddValues(it.Elements)
	case value.DictIterator: // its sorted keys (their octets are the map's), and the map through what it iterates
		it := (*DictIterator)(v.Ptr)
		w.total += dictIteratorSize + int64(cap(it.Keys))*StringHeaderSize
		if src := (Value{Type: it.srcType, Ptr: it.src}); it.src != nil && sameMap(src, it.Elements) {
			w.Add(src)
		} else {
			w.addMap(it.Elements)
		}
	case value.BytesIterator:
		it := (*BytesIterator)(v.Ptr)
		w.total += bytesIteratorSize
		if it.src != nil && unsafe.SliceData(it.src.Elements) == unsafe.SliceData(it.Elements) {
			w.Add(Value{Type: value.Bytes, Ptr: unsafe.Pointer(it.src)})
			break
		}
		w.total += int64(cap(it.Elements)) // the storage it keeps alive, spare capacity included
	case value.RunesIterator:
		it := (*RunesIterator)(v.Ptr)
		w.total += runesIteratorSize
		if it.src != nil && unsafe.SliceData(it.src.Elements) == unsafe.SliceData(it.Elements) {
			w.Add(Value{Type: value.Runes, Ptr: unsafe.Pointer(it.src)})
			break
		}
		w.total += 4 * int64(cap(it.Elements)) // the storage it keeps alive, spare capacity included
	default: // a bound member queued as another's receiver, a host value queued by a Footprint hook
		w.Add(v)
	}
}

// heldStringSize is what the walk counts for a string of n octets held by a value: its header and octets, at least
// SmallStringShare of them — a piece of a small source shares that source's octets (Substring), so any string may
// keep that many alive. A charge for a string being made is StringFootprint, its exact size.
func heldStringSize(n int) int64 {
	return StringHeaderSize + int64(max(n, SmallStringShare))
}

// addMap counts a dict's or a record's map and adds its values.
func (w *HeldWalker) addMap(m map[string]Value) {
	octets := 0
	for k, e := range m {
		octets += max(len(k), SmallStringShare) // a key may share a small source's octets
		if e.Ptr != nil {
			w.Add(e)
		}
	}
	w.total += MapFootprint(len(m), octets)
}

// firstBacking reports whether a view's source storage at p is not yet counted by this walk, and marks it counted.
func (w *HeldWalker) firstBacking(p unsafe.Pointer) bool {
	if _, seen := w.backings[p]; seen {
		return false
	}
	if w.backings == nil {
		w.backings = make(map[unsafe.Pointer]struct{})
	}
	w.backings[p] = struct{}{}
	return true
}

// sameMap reports whether the dict or record src still holds the map m (a body may have been given a new map since
// an iterator over its old one was made).
func sameMap(src Value, m map[string]Value) bool {
	var held map[string]Value
	switch src.Type {
	case value.Dict:
		held = (*Dict)(src.Ptr).Elements
	case value.Record:
		held = (*Record)(src.Ptr).Elements
	default:
		return false
	}
	return *(*unsafe.Pointer)(unsafe.Pointer(&held)) == *(*unsafe.Pointer)(unsafe.Pointer(&m))
}

// markViewed records on the body of v — an array, bytes or runes that is no view — that a view of its storage is
// being made: the walk then counts that storage once, by address (firstBacking), whether it reaches the body or one
// of its views first; without the mark it would count it through both. Only a mutable body is written: a frozen one
// may be read by several runs at once, and its storage is then counted by the body and by its views alike (an
// overcount, the safe side).
func markViewed(v Value) {
	if v.Immutable {
		return
	}
	switch v.Type {
	case value.Array:
		if o := (*Array)(v.Ptr); o.backing == nil && !o.viewed {
			o.viewed = true
		}
	case value.Bytes:
		if o := (*Bytes)(v.Ptr); o.backing == nil && !o.viewed {
			o.viewed = true
		}
	case value.Runes:
		if o := (*Runes)(v.Ptr); o.backing == nil && !o.viewed {
			o.viewed = true
		}
	}
}

// viewBacking answers the whole storage a view of elems shares: backing, the storage of elems' body when that body
// is itself a view, else elems up to their capacity.
func viewBacking[T any](elems []T, backing *[]T) *[]T {
	if backing != nil {
		return backing
	}
	b := elems[:cap(elems)]
	return &b
}

// sliceSize is the elements a slice body holds: its capacity, the storage Go keeps — or its length for a view, whose
// capacity reaches into its source's storage.
func sliceSize(n, c int, view bool) int {
	if view {
		return n
	}
	return c
}
