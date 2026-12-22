package core

import (
	"math"
	"slices"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/seq"
)

// KeyMask says which written items of a key list x[k1, ?k2, …] are soft (marked '?'): bit i of Bits for item i,
// or — when Ext is set, for a list of more than 32 items with mixed softness — bit i of Ext, low bit first in each
// octet.
type KeyMask struct {
	Bits uint32
	Ext  []byte
}

// Soft reports whether written item i is soft.
func (m KeyMask) Soft(i int) bool {
	if m.Ext != nil {
		return i>>3 < len(m.Ext) && m.Ext[i>>3]&(1<<(i&7)) != 0
	}
	return i < 32 && m.Bits&(1<<i) != 0
}

// IsKeyList reports whether k, in an index slot, is a list of keys rather than one key: an array or a range. A
// list contributes its elements to the key list (x[[i, j]] is x[i, j], x[lo..hi] the keys of the range); text in
// the slot is always one key.
func IsKeyList(k Value) bool {
	return k.Type == value.Array || k.Type == value.IntRange
}

// ReadScratch is the reusable working storage of ReadMany: the found flags of a run of keys and the keys generated
// from a range. Its owner (the VM) reuses it across reads; a hook never sees it whole and cannot re-enter. The zero
// value is ready to use.
type ReadScratch struct {
	found []bool
	keys  []Value

	// missHint is the hint of a strict miss while a syntax form reads (ReadMany: the key list; ReadSubset: the
	// subset access), set for the length of that read; nil in a member's read (get, pick), whose miss keeps the
	// single read's own hint. listMissHint is the same form's hint of a miss among the keys of a LIST given as one
	// value (`ks := [0, 5]; a[ks]`, `a[0..5]`): the list is marked soft as a whole (`x[?ks]`).
	missHint     func() string
	listMissHint func() string

	// The memory budget of the read running (readMany): each run of keys charges the result's growth before it is
	// appended (readRun), per bytes per key, under the name ctx.
	vm     VM
	ctx    string
	per    int64
	growth Growth
}

// missError is the strict miss of key in a read of many keys: the single read's miss (MissError), with the hint of
// the syntax form being read when there is one — the list's (listMissHint) when key came from a list given as one
// value (list) —; a module's miss keeps its own when it has one (a name of the module: did-you-mean) and takes the
// form's otherwise (moduleMissHint), and a miss on undefined, which has no parts at all, gets none (as its single
// read gets none: '?' would hide where the undefined came from).
func (sc *ReadScratch) missError(recv, key Value, list bool) error {
	err := MissError(recv, key, false)
	h := sc.missHint
	if list && sc.listMissHint != nil {
		h = sc.listMissHint
	}
	switch {
	case h == nil || recv.Type == value.Undefined:
	case isModuleType(recv.Type):
		err = moduleMissHint(err, h)
	default:
		err = replaceHint(err, h)
	}
	return err
}

// readChunk bounds one hook call: the keys of a list are read in runs of at most this many, so a strict read
// raises at its first miss without reading (or allocating for) the rest, and the scratch stays small.
const readChunk = 1024

func (sc *ReadScratch) foundBuf(n int) []bool {
	if cap(sc.found) < n {
		sc.found = make([]bool, n)
	}
	return sc.found[:n]
}

func (sc *ReadScratch) keysBuf(n int) []Value {
	if cap(sc.keys) < n {
		sc.keys = make([]Value, n)
	}
	return sc.keys[:n]
}

// ReadMany answers the multi-read x[item1, …, itemN]: an array holding the single read x[k] of every key, in order.
// An item that is a list (IsKeyList) contributes its elements as keys — the key list is flat — and an element of a
// list that is itself a list raises. A miss of a soft key (mask, per written item; a soft list makes all its keys
// soft) answers undefined at its position; the first miss of a strict key raises the single read's miss
// (MissError). Every other error of the single read raises as it does, whatever the softness. The result length is
// checked against seq.MaxSequenceLen before anything is allocated, and charged to vm's memory budget (a result sized
// by the count of keys is a count-driven request, refused before its make; nil vm: no budget).
//
// items is only read — it may be the VM's stack. sc may be nil (a fresh scratch is used).
// PURE by contract
func ReadMany(vm VM, recv Value, items []Value, mask KeyMask, sc *ReadScratch) (Value, error) {
	if sc == nil {
		sc = &ReadScratch{}
	}
	sc.missHint, sc.listMissHint = keyListMissHint, softKeyListHint
	res, err := readManyArray(vm, keyListContext, recv, items, mask, sc)
	sc.missHint, sc.listMissHint = nil, nil
	return res, err
}

// keyListContext names the syntax forms in the errors of the key list's own checks (the length guard).
const keyListContext = "key list"

// readManyArray is ReadMany, ctx naming the form (the syntax, or a member) in the length guard's error.
func readManyArray(vm VM, ctx string, recv Value, items []Value, mask KeyMask, sc *ReadScratch) (Value, error) {
	vals, err := readMany(vm, ctx, recv, items, mask, sc, nil)
	if err != nil {
		return Undefined, err
	}
	return NewArrayValue(vals, false), nil
}

// ReadSubset answers the subset access x@(item1, …, itemN): the key list read as ReadMany reads it — the same
// flattening, the same raises, a strict miss raising the single read's miss — and the parts rebuilt in the
// receiver's own type by its Gather hook, a soft miss left out. A receiver without the hook raises not_accessible
// once its keys are read (so a key list that reads a part raises as x[k] does first).
//
// items is only read — it may be the VM's stack. sc may be nil (a fresh scratch is used).
// PURE by contract
func ReadSubset(vm VM, recv Value, items []Value, mask KeyMask, sc *ReadScratch) (Value, error) {
	if sc == nil {
		sc = &ReadScratch{}
	}
	if ValueTypes[recv.Type].Gather != nil {
		// a receiver without the hook raises not_accessible however the keys are marked
		sc.missHint, sc.listMissHint = subsetMissHint, softSubsetHint
	}
	res, err := readSubset(vm, keyListContext, recv, items, mask, sc)
	sc.missHint, sc.listMissHint = nil, nil
	return res, err
}

// readSubset is ReadSubset, ctx naming the form (the syntax, or a member) in the length guard's error. A soft miss
// is dropped as it is read, so only the kept parts are held.
func readSubset(vm VM, ctx string, recv Value, items []Value, mask KeyMask, sc *ReadScratch) (Value, error) {
	g := &gathered{drop: true}
	vals, err := readMany(vm, ctx, recv, items, mask, sc, g)
	if err != nil {
		return Undefined, err
	}
	gather := ValueTypes[recv.Type].Gather
	if gather == nil {
		return Undefined, errs.NewNoSubsetError(recv.TypeName())
	}
	return gather(vm, recv, g.keys, vals, g.kept)
}

// gathered collects, for the subset access, the flattened keys of a key list and whether each was kept (false: a
// soft miss, left out of the result). With drop, a soft miss is not collected at all — neither its key nor its
// value — so kept is all true and the values hold only the kept parts.
type gathered struct {
	keys []Value
	kept []bool
	drop bool
}

// readMany reads a key list into a fresh slice of values (a soft miss holds undefined); g, when not nil, collects
// the flattened keys and the found flags beside them. ctx names the form in the length guard's error and the budget's.
// The result is charged to vm's memory budget before it is made: allocated at once for every key, its whole size up
// front; grown as it reads, each run of keys before it is appended, against the cumulative size (Growth).
func readMany(vm VM, ctx string, recv Value, items []Value, mask KeyMask, sc *ReadScratch, g *gathered) ([]Value, error) {
	if sc == nil {
		sc = &ReadScratch{}
	}

	// the length, guarded before any allocation
	total, anyStrict := int64(0), false
	for i, it := range items {
		n := int64(1)
		switch it.Type {
		case value.Array:
			n = int64(len((*Array)(it.Ptr).Elements))
		case value.IntRange:
			n = (*IntRange)(it.Ptr).Len()
		}
		if n > seq.MaxSequenceLen-total {
			sum := total + n
			if sum < total {
				sum = math.MaxInt64 // past any limit; only the message reads it
			}
			_, err := seq.AllocLen(ctx, sum)
			return nil, err
		}
		total += n
		if n > 0 && !mask.Soft(i) {
			anyStrict = true
		}
	}

	// a strict read of many keys grows its result as it reads, so a miss early in a long list raises before the
	// whole result is allocated, and so does a subset that drops its soft misses (it may keep few of its keys);
	// otherwise the result is allocated once
	capacity := total
	if (anyStrict || g != nil && g.drop) && capacity > readChunk {
		capacity = readChunk
	}
	per := ValueSize // a value per key, and with g its key and found flag
	if g != nil {
		per += ValueSize + 1
	}
	saved := sc.vm
	sc.vm, sc.ctx, sc.per, sc.growth = vm, ctx, per, Growth{}
	defer func() { sc.vm = saved }()
	if capacity != total {
		if err := sc.growth.Grow(vm, ctx, ArrayHeaderSize+capacity*per); err != nil {
			return nil, err
		}
	} else if err := sc.growth.Grow(vm, ctx, ArrayHeaderSize+total*per); err != nil {
		return nil, err
	}
	vals := make([]Value, 0, capacity)
	if g != nil {
		g.keys = make([]Value, 0, capacity)
		g.kept = make([]bool, 0, capacity)
	}

	var err error
	for i := 0; i < len(items); {
		it := items[i]
		switch it.Type {
		case value.Array:
			vals, err = sc.readKeys(recv, (*Array)(it.Ptr).Elements, vals, mask, i, true, g)
			i++
		case value.IntRange:
			vals, err = sc.readRange(recv, (*IntRange)(it.Ptr), vals, mask.Soft(i), g)
			i++
		default:
			// a stretch of written keys: one run
			j := i + 1
			for j < len(items) && !IsKeyList(items[j]) {
				j++
			}
			vals, err = sc.readKeys(recv, items[i:j], vals, mask, i, false, g)
			i = j
		}
		if err != nil {
			return nil, err
		}
	}
	return vals, nil
}

// readRange reads the keys of a range, generated in runs of readChunk.
func (sc *ReadScratch) readRange(recv Value, r *IntRange, vals []Value, soft bool, g *gathered) ([]Value, error) {
	n := r.Len()
	mask := KeyMask{}
	if soft {
		mask.Bits = 1
	}
	for at := int64(0); at < n; {
		m := int(min(n-at, readChunk))
		keys := sc.keysBuf(m)
		for k := range keys {
			// an element offset may wrap in int64 freely: the true element lies between Start and Stop
			off := (at + int64(k)) * r.Step
			if r.Start <= r.Stop {
				keys[k] = IntValue(r.Start + off)
			} else {
				keys[k] = IntValue(r.Start - off)
			}
		}
		var err error
		if vals, err = sc.readRun(recv, keys, vals, mask, 0, true, g); err != nil {
			return nil, err
		}
		at += int64(m)
	}
	return vals, nil
}

// readKeys reads keys in runs of readChunk: a stretch of written keys (list false; the softness of keys[k] is mask
// bit base+k) or the elements of an array (list true; the softness of every key is mask bit base). An element of
// a list that is itself a list raises, after the keys before it are read.
func (sc *ReadScratch) readKeys(recv Value, keys []Value, vals []Value, mask KeyMask, base int, list bool, g *gathered) ([]Value, error) {
	listMask := KeyMask{}
	if list && mask.Soft(base) {
		listMask.Bits = 1
	}
	for len(keys) > 0 {
		n := min(len(keys), readChunk)
		nested := -1
		if list {
			for k, key := range keys[:n] {
				if IsKeyList(key) {
					nested, n = k, k
					break
				}
			}
		}
		var err error
		if list {
			vals, err = sc.readRun(recv, keys[:n], vals, listMask, 0, true, g)
		} else {
			vals, err = sc.readRun(recv, keys[:n], vals, mask, base, false, g)
		}
		if err != nil {
			return nil, err
		}
		if nested >= 0 {
			return nil, nestedKeyListError(recv, keys[nested])
		}
		keys = keys[n:]
		base += n
	}
	return vals, nil
}

// readRun reads one run of plain keys (at most readChunk) into the tail of vals: one hook call, and the found
// flags are looked at only when the hook counted a miss. The softness of keys[k] is mask bit base+k, or mask bit 0
// for all of them (uniform). g, when not nil, collects the keys and their found flags once the run passed.
func (sc *ReadScratch) readRun(recv Value, keys []Value, vals []Value, mask KeyMask, base int, uniform bool, g *gathered) ([]Value, error) {
	start := len(vals)
	if sc.vm != nil {
		if err := sc.growth.Grow(sc.vm, sc.ctx, ArrayHeaderSize+int64(start+len(keys))*sc.per); err != nil {
			return nil, err
		}
	}
	vals = slices.Grow(vals, len(keys))[:start+len(keys)]
	dst := vals[start:]
	found := sc.foundBuf(len(keys))
	missed, err := accessIndexMany(recv, keys, dst, found)
	if err != nil {
		return nil, sc.pointwiseReadError(recv, keys, mask, base, uniform, err)
	}
	if missed == 0 {
		if g != nil {
			g.keys = append(g.keys, keys...)
			for range keys {
				g.kept = append(g.kept, true)
			}
		}
		return vals, nil
	}
	for k := range dst {
		if found[k] {
			continue
		}
		soft := mask.Soft(0)
		if !uniform {
			soft = mask.Soft(base + k)
		}
		if !soft {
			return nil, sc.missError(recv, keys[k], uniform)
		}
		dst[k] = Undefined
	}
	if g != nil {
		if g.drop {
			// only the kept parts stay: compact the run in place
			n := start
			for k := range dst {
				if found[k] {
					vals[n] = dst[k]
					g.keys = append(g.keys, keys[k])
					g.kept = append(g.kept, true)
					n++
				}
			}
			return vals[:n], nil
		}
		g.keys = append(g.keys, keys...)
		g.kept = append(g.kept, found...)
	}
	return vals, nil
}

// accessIndexMany runs the type's AccessIndexMany, or the single read per key when the type has none.
// PURE by contract
func accessIndexMany(recv Value, keys []Value, vals []Value, found []bool) (int, error) {
	d := &ValueTypes[recv.Type]
	if d.AccessIndexMany != nil {
		return d.AccessIndexMany(recv, keys, vals, found)
	}
	missed := 0
	for i, k := range keys {
		r, ok, err := d.AccessIndex(recv, k)
		if err != nil {
			return missed, err
		}
		if !ok {
			r = Undefined
			missed++
		}
		vals[i], found[i] = r, ok
	}
	return missed, nil
}

// pointwiseReadError answers the error of a run whose hook raised: the first failure in key order, as the single
// reads one after the other meet it — a strict miss before the raising key raises first. Out of line: only a
// raising read comes here.
func (sc *ReadScratch) pointwiseReadError(recv Value, keys []Value, mask KeyMask, base int, uniform bool, hookErr error) error {
	for k, key := range keys {
		_, ok, err := recv.AccessIndex(key)
		if err != nil {
			return err
		}
		soft := mask.Soft(0)
		if !uniform {
			soft = mask.Soft(base + k)
		}
		if !ok && !soft {
			return sc.missError(recv, key, uniform)
		}
	}
	return hookErr
}

// nestedKeyListError is the error of a list held by a list of keys (x[[0, [1, 2]]]): lists are spliced into the key
// list at the comma level only. It is the receiver's own key-type error where it has one, else invalid_index_type.
func nestedKeyListError(recv Value, key Value) error {
	const why = ": a list of keys cannot hold a list"
	if _, _, err := recv.AccessIndex(key); err != nil {
		if e, ok := err.(*errs.Error); ok && e.Kind == errs.KindInvalidIndexType {
			c := *e
			c.Message += why
			return &c
		}
		return err
	}
	e := errs.NewInvalidIndexTypeError("index access", "a key", key.TypeName())
	e.Message += why
	return e
}

// keptCount answers how many keys of a subset access were kept.
func keptCount(kept []bool) int {
	n := 0
	for _, k := range kept {
		if k {
			n++
		}
	}
	return n
}

// keptValues answers the kept values of a subset access in a new slice, in key order.
func keptValues(vals []Value, kept []bool) []Value {
	out := make([]Value, 0, keptCount(kept))
	for i, e := range vals {
		if kept[i] {
			out = append(out, e)
		}
	}
	return out
}

// keptRunes answers the kept symbols (rune values) of a subset access, in key order.
func keptRunes(vals []Value, kept []bool) []rune {
	out := make([]rune, 0, keptCount(kept))
	for i, e := range vals {
		if kept[i] {
			out = append(out, rune(e.Data))
		}
	}
	return out
}

// keptMap answers the kept keys of a subset access of a keyed value as a new map, each key as its read took it
// (keyText); a repeated key is held once.
func keptMap(keys []Value, vals []Value, kept []bool) map[string]Value {
	out := make(map[string]Value, keptCount(kept))
	for i, e := range vals {
		if kept[i] {
			k, _ := keyText(keys[i])
			out[k] = e
		}
	}
	return out
}

// memberGet is the body of every get(key[, default]): x[key] for a plain key, x[ks] (an array) for a list of keys,
// with the default answered at a miss instead of raising — at each miss of a list. read is the default's reader, of
// the declared type (convDefault, intDefault), nil where the default is any value: the keys are read first — a refused
// key raises before the default is looked at, as a script function's parameters are checked in order —, then the
// default (undefined as it is), whether a miss happens or not, then the answer. One read of the keys.
// PURE by contract
func memberGet(vm VM, v Value, args []Value, read func(Value) (Value, error)) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	dflt := func() (Value, error) {
		if read == nil || args[1].Type == value.Undefined {
			return args[1], nil
		}
		return read(args[1])
	}
	key := args[0]
	if err := keyedRangeRefusal("get", v, key); err != nil {
		return Undefined, err
	}
	if IsKeyList(key) {
		if len(args) == 1 {
			r, err := readManyArray(vm, "get", v, args[:1], KeyMask{}, nil)
			return r, memberKeyHint("get", v, args, err)
		}
		g := &gathered{}
		vals, err := readMany(vm, "get", v, args[:1], KeyMask{Bits: 1}, nil, g)
		if err != nil {
			return Undefined, memberKeyHint("get", v, args, err)
		}
		d, err := dflt()
		if err != nil {
			return Undefined, err
		}
		for i, kept := range g.kept {
			if !kept {
				vals[i] = d
			}
		}
		return NewArrayValue(vals, false), nil
	}
	r, found, err := v.AccessIndex(key)
	if err != nil {
		return Undefined, memberKeyHint("get", v, args, err)
	}
	if len(args) == 1 {
		if !found {
			return Undefined, MissError(v, key, false)
		}
		return r, nil
	}
	d, err := dflt()
	if err != nil {
		return Undefined, err
	}
	if !found {
		return d, nil
	}
	return r, nil
}

// memberPick is the body of every pick(keys[, default]): x@(keys) — keys one key or a list of keys — with each miss
// filled by the parts of the default instead of raising. fill reads the default (args[1]) as the receiver's parts —
// pickValueFill where it is any value, the type's own reader otherwise — after the keys are read and before any miss
// is filled (a refused key raises first, as a script function's parameters are checked in order; the default is read
// whether a miss happens or not). One read of the keys.
// PURE by contract
func memberPick(vm VM, name string, v Value, args []Value, fill func(Value) ([]Value, error)) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	if err := keyedRangeRefusal(name, v, args[0]); err != nil {
		return Undefined, err
	}
	if len(args) == 1 {
		r, err := readSubset(vm, name, v, args[:1], KeyMask{}, nil)
		return r, memberKeyHint(name, v, args, err)
	}
	g := &gathered{}
	vals, err := readMany(vm, name, v, args[:1], KeyMask{Bits: 1}, nil, g)
	if err != nil {
		return Undefined, memberKeyHint(name, v, args, err)
	}
	parts, err := fill(args[1])
	if err != nil {
		return Undefined, err
	}
	missed := len(g.kept) - keptCount(g.kept)
	if missed == 0 {
		return ValueTypes[v.Type].Gather(vm, v, g.keys, vals, g.kept)
	}
	total := int64(len(g.kept)-missed) + int64(missed)*int64(len(parts))
	n, err := seq.AllocLen(name, total)
	if err != nil {
		return Undefined, err
	}
	// count-driven: a default's parts repeated per miss
	if err := Charge(vm, name, int64(n)*(2*ValueSize+1)); err != nil {
		return Undefined, err
	}
	keys, out, kept := make([]Value, 0, n), make([]Value, 0, n), make([]bool, 0, n)
	for i, k := range g.keys {
		if g.kept[i] {
			keys, out, kept = append(keys, k), append(out, vals[i]), append(kept, true)
			continue
		}
		for _, f := range parts {
			keys, out, kept = append(keys, k), append(out, f), append(kept, true)
		}
	}
	return ValueTypes[v.Type].Gather(vm, v, keys, out, kept)
}

// memberKeyHint answers err, raised while the member name (get, pick) read the keys args[0] of v, with the member's
// own spelling of a key's conversion in place of the index form's (`d[string(k)]` is not what was written): for one
// key the member form, the default kept where one was given (`convert the key: d.get(string(k), default)`,
// `convert the position: x.pick(int(s))`); for a key list the conversion alone (`convert the key: string(k)`), read
// for its first key the receiver refuses. Only a refused key type with advice (invalid_index_type with a hint) is
// rewritten; any other error is answered as it is.
//
// PURE by contract.
func memberKeyHint(name string, v Value, args []Value, err error) error {
	e, ok := err.(*errs.Error)
	if !ok || e == nil || e.Kind != errs.KindInvalidIndexType {
		return err
	}
	if !IsKeyList(args[0]) {
		// one key of a type the receiver refuses: the kind stays the index's, the message names the member's
		// parameter and its declared type, as a typed parameter's refusal does
		c := *e
		c.Message = memberKeyRefusal(name, v, args[0])
		e = &c
		err = e
	}
	if e.Hint == nil {
		return err
	}
	positional := ValueTypes[v.Type].Positional
	k := args[0]
	list := IsKeyList(k)
	switch k.Type {
	case value.Array:
		for _, x := range (*Array)(k.Ptr).Elements {
			if _, ok := memberKeyConv(positional, x); ok {
				k = x
				break
			}
		}
	case value.IntRange:
		k = IntValue(0) // a range's keys are ints
	}
	conv, ok := memberKeyConv(positional, k)
	if !ok {
		return replaceHint(err, nil)
	}
	what, recv := "key", "d"
	if positional {
		what, recv = "position", "x"
	}
	spelled := conv
	if !list {
		dflt := ""
		if len(args) == 2 {
			dflt = ", default"
		}
		spelled = recv + "." + name + "(" + conv + dflt + ")"
	}
	if k.Type == value.Enum {
		return replaceHint(err, enumKeyHint())
	}
	h := "convert the " + what + ": " + spelled
	return replaceHint(err, func() string { return h })
}

// keyedRangeRefusal answers get's / pick's (name) refusal of a range k given a keyed receiver v (a dict): a range is
// a list of int keys, which a key text never is, so the declared keys are `string | array` and a range is refused
// as a type, with the index's kind (invalid_index_type) and the parameter's message; nil otherwise.
//
// PURE by contract.
func keyedRangeRefusal(name string, v Value, k Value) error {
	if k.Type != value.IntRange || ValueTypes[v.Type].Positional {
		return nil
	}
	e := errs.NewInvalidIndexTypeError(name, "", "")
	e.Message = memberKeyRefusal(name, v, k)
	return e
}

// memberKeyRefusal is the message of get's / pick's (name) refusal of the one key k of v: `(get) argument key expects
// type int | array | range, got string` — the declared type a positional receiver's key (`int | array | range`) or a
// keyed receiver's (`string | array`), and k's static type name.
//
// PURE by contract.
func memberKeyRefusal(name string, v Value, k Value) string {
	param, declared := "keys", keyParamType+" | array"
	if name == "get" {
		param = "key"
	}
	if ValueTypes[v.Type].Positional {
		declared = "int | array | range"
	}
	return errs.NewParameterTypeError(name, param, declared, DeclaredTypeName(k)).Message
}

// memberKeyConv answers the conversion that makes k a key of a receiver — a position (int(s), int(f), int(n), where
// k holds an int exactly: readsAsInt) when positional, else a key (string(k) for a number or a bool, the element's
// name for an enum element, e.string(), which enumKeyHint asks for) — and false
// where k needs none or no conversion is a reading of it.
//
// PURE by contract.
func memberKeyConv(positional bool, k Value) (string, bool) {
	if positional {
		if !readsAsInt(k) {
			return "", false
		}
		switch k.Type {
		case value.String, value.Runes:
			return "int(s)", true
		case value.Float:
			return "int(f)", true
		}
		return "int(n)", true
	}
	switch k.Type {
	case value.Int, value.Float, value.Decimal, value.Bool:
		return "string(k)", true
	case value.Enum:
		return "e.string()", true // unwritten: memberKeyHint answers enumKeyHint for an element
	}
	return "", false
}

// pickTextFill answers memberPick's reader of the default of a text receiver's pick (string, runes), declared
// `[typ default]` (typ the receiver's type): exactly one symbol — text of one symbol, a rune, a byte (oneSymbol) —,
// filling each miss as one symbol of the result. No `?`: a text has no undefined symbol to fill a miss with, so
// undefined is refused as any other type is (textParam).
func pickTextFill(name, typ string) func(Value) ([]Value, error) {
	return func(d Value) ([]Value, error) {
		r, err := oneSymbol(name, "default", typ, "", "", d, nil)
		if err != nil {
			return nil, err
		}
		return []Value{RuneValue(r)}, nil
	}
}

// pickIntFill answers memberPick's reader of a range's `int ?default`: an int (intDefault's conversion and refusal)
// or undefined, each filling a miss as one element.
func pickIntFill(t uint8, name string) func(Value) ([]Value, error) {
	read := intDefault(t, name)
	return func(d Value) ([]Value, error) {
		if d.Type == value.Undefined {
			return []Value{d}, nil
		}
		n, err := read(d)
		if err != nil {
			return nil, err
		}
		return []Value{n}, nil
	}
}

// pickValueFill is memberPick's reader of the default of a pick whose result holds any value (array, dict): the
// default itself, filling a miss as one part.
func pickValueFill(d Value) ([]Value, error) {
	return []Value{d}, nil
}
