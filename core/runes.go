package core

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/conv"
	"github.com/jokruger/kavun/internal/format"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
)

const (
	runesTypeName          = "runes"
	immutableRunesTypeName = "immutable-runes"
)

// Runes is a runes value's body: its symbols.
type Runes struct {
	Elements []rune
	// IsView reports whether Elements shares backing storage with another value. Only the _view members
	// (slice_view, chunk_view) set it; every other constructor answers an independently-owned body.
	IsView bool
}

// Set replaces the elements — how every _in_place member writes its result back.
func (o *Runes) Set(elements []rune) {
	o.Elements = elements
}

func NewStaticRunesValue(r *Runes) Value {
	return Value{Type: value.Runes, Immutable: true, Ptr: unsafe.Pointer(r)}
}

func NewRunesValue(r []rune, immutable bool) Value {
	o := &Runes{}
	o.Set(r)
	return Value{Type: value.Runes, Immutable: immutable, Ptr: unsafe.Pointer(o)}
}

// Unicode text as a materialized symbol array — the mutable, O(1)-indexing sibling of `string`.
//
// ## Overview
//
// `runes` and `string` hold the same thing: Unicode text, a sequence of **runes** (code points). They are
// semantically interchangeable — the same members, the same operators, the same results. They differ in
// representation and mutability:
//
// | type | representation | mutability | indexing |
// | --- | --- | --- | --- |
// | `string` | compact UTF-8 | immutable | O(n) by symbol |
// | `runes` | one machine word per symbol | **mutable** | **O(1)** by symbol |
// | `bytes` | raw octets, no symbol interpretation | mutable | O(1) by octet — see [bytes](kavun:type/bytes) |
//
// Choose `runes` for heavy positional work (indexing/slicing in loops) or for in-place mutation; choose
// `string` everywhere else. The element is the [`rune`](kavun:type/rune); every offset a member answers or
// accepts is a **symbol position**, never an octet position.
//
// Symbols are **code points, not grapheme clusters**. A combining sequence counts as several symbols — what a
// reader sees as one character may occupy several positions:
//
// ```go
// u"héllo".len()      // => 5
// u"e\u0301".len()    // => 2 — e + combining acute: two code points, one on-screen glyph
// ```
//
// The edge members `first([d])`, `last([d])`, `min([d])` and `max([d])` take the optional trailing default; an
// empty receiver has no answer to give, so without one they raise `invalid_value`. `min`/`max` compare by code point.
// There is no `sum`/`avg`.
//
// ```go
// u"abc".first()      // => 'a'
// u"bca".min()        // => 'a'
// u"".first('?')      // => '?'
// u"".first()         // Error: invalid_value: (first) empty sequence
// ```
//
// The casing members need symbol classes and case mappings, so they live on `runes`/`string` only — `bytes` must
// decode first.
//
// The parsing conversions (`int`, `float`, `decimal`, `bool`, `time`, `date`) **parse the text** and follow the
// uniform failure policy: `x.T()` raises on failure, `x.T(d)` answers `d`; `time` and `date` read the canonical
// grammar. Reading under a [layout](kavun:type/time#text-layouts) is `r.parse_time(layout[, default])` /
// `r.parse_date(layout[, default])`, and a malformed layout is the caller's error, which raises even with a default.
// The re-representations `string()`, `bytes()` and `array()` are total: they take the default for interface
// uniformity and never use it.
//
// There is no `.byte()` or `.rune()` on `runes`: text parses into the numeric domain only — write
// `u"65".int().byte()`.
//
// ## Literals and construction
//
// The literal form is `u"..."`, with the same escape sequences as `string` literals (`\n`, `\t`, `\u00a0`,
// `\U0001F680`, ...):
//
// ```go
// u"привіт"           // Cyrillic
// u"🚀"               // any code point
// ```
//
// Those escapes write octets, exactly as in a `string` literal, and each run of octets is read as one text: the
// octets of a symbol read as that symbol, an octet that is not one as its [escape](kavun:type/string#undecodable-octets).
// One more escape is accepted here and in a `rune` literal only: `\udcNN` (or `\U0000DCNN`), NN = `80`–`ff`, the
// octet escape rune itself — inserted between the runs, never joined with the octets around it. The `v` render
// writes every escape rune in that spelling, so a `runes` value always reads back from its render:
//
// ```go
// u"\xc3\xa9".len()           // => 1 — the octets of "é" read as the one symbol
// u"\xff"                     // => u"\udcff" — an octet that is not a symbol: its escape
// u"\udcc3\udca9".len()       // => 2 — two escapes, never joined into "é"
// u"\xc3\udca9".len()         // => 2 — the run before an escape is read alone
// ```
//
// **`runes` is a mutable sequence — but a literal is an immutable constant.** The *type* is writable; `u"..."`
// is a compile-time constant of that type. Its content is fixed in the source, so the compiler stores it once
// in the bytecode's static pool and every evaluation loads that one shared value — a value that could be
// written into would stop being a constant, since `l[0] = 'X'` would rewrite the program's own literal for
// every later evaluation. Hence `immutable-runes`, and hence a raise on assignment. It also fits how the type
// is used: `runes` is most often constant text, which is what the short `u"..."` form is for; when you want a
// mutable buffer you construct one:
//
// ```go
// type_name(u"ab")    // => "immutable-runes"
// l := u"abc"
// l[0] = 'X'          // Error: not_assignable: type immutable-runes does not support assignment ...
//
// a := runes(u"abc")  // a constructor always builds a new, writable body
// a[0] = 'X'
// a                   // => u"Xbc" — the literal is untouched
// a = u"abc".copy()  // the same thing, spelled as a copy
// ```
//
// `runes(x)` is the conversion constructor — the free spelling of `x.runes()`, one meaning, two forms. It
// takes anything with a text reading; a numeric argument converts to its **text**, never a buffer size. The
// two-argument `runes(x, n)` is the count form — `runes(x).repeat(n)`:
//
// ```go
// runes("héllo")                  // => u"héllo" — mutable
// runes(42)                       // => u"42" — the number's text — NOT a 42-symbol buffer
// runes("ab", 2)                  // => u"abab" — the count form: runes(x).repeat(n)
// runes('x', 3)                   // => u"xxx"
// (42).runes()                    // => u"42"
// true.runes()                    // => u"true"
// bytes([104, 105]).runes()       // => u"hi" — UTF-8 decode
// bytes([255]).runes()            // => u"\udcff" — the octet's escape — never raises, never loses it
// ```
//
// Decoding is total: `bytes` → `runes` never raises — an octet that is not part of valid UTF-8 rides through as its
// escape rune (U+DC80–U+DCFF). Encoding is total: anything text-ish becomes `runes` unconditionally.
//
// ## Indexing and slicing
//
// All positions are symbol positions, each an int position read as an int parameter reads it (`int`, `byte`, whole
// `float`/`decimal`, int text; a fractional number raises `invalid_value`, another type `invalid_index_type`).
// Negative indices count from the end; three-part slices take a step. A slice is strict: a bound outside
// `-len … len`, or bounds against the step's direction, raise `index_out_of_bounds`; a `?` on a bound makes it soft
// — clamped, and reversed bounds answer the empty slice:
//
// ```go
// u"abc"[-1]          // => 'c'
// u"abc"[?3]          // => undefined — the soft read answers a miss with undefined
// u"abc"["1"]         // => 'b'
// u"abc"[1.5]         // Error: invalid_value
// u"abcdef"[1:5:2]    // => u"bd"
// u"abc"[::-1]        // => u"cba"
// u"abc"[1:9]         // Error: index_out_of_bounds
// u"abc"[1:?9]        // => u"bc"
// u"abc"[2:?1]        // => u""
// ```
//
// A key list `s[i, j, …]` answers an **array** of the runes at the keys, each read as `s[i]`; an `array` or a
// `range` key is a list of positions (`s[0..2]` is `s[0, 1]`, the slice is `s[0:2]`), and `?` marks a key soft, or
// every key of a list. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2):
//
// ```go
// u"abc"[2, 0]        // => ['c', 'a']
// u"abc"[0..2]        // => ['a', 'b']
// u"abc"[?[1, 9]]     // => ['b', undefined]
// u"abc"[0, 9]        // Error: index_out_of_bounds
// ```
//
// Element writes (`s[i] = 'x'`) mutate the shared body and are visible through every alias; on a frozen or
// literal value they raise. A multi-write `s[i, j] = v` writes the positions of `v` (exactly one per key), each a
// rune, every key and value checked before the first write
// ([language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v)):
//
// ```go
// s = runes("abc")
// s[2, 0] = "xz"
// s                       // => u"zbx"
// s[0..2] = u"é!"
// s                       // => u"é!x"
// ```
//
// ## Operators
//
// | operator | meaning |
// | --- | --- |
// | `+` | concatenation; the **receiver** (left operand) decides the result type; the operand's symbols stay apart from the receiver's, escapes included |
// | `-` | removes **every** occurrence of the right operand (leftmost, non-overlapping), symbol by symbol as `remove` does; acceptance equals `+`'s |
// | `*` | `repeat(n)`: the right operand is a **count**, not content — the count is read exactly as `repeat` reads it (an `int`, a `byte`, a whole `float`/`decimal`, int text; a fractional or negative count raises `invalid_value`), any other operand type, or text that does not read as an int, raises `invalid_binary_operator`. No reflected direction — `n * u` raises |
// | `==` `!=` `<` `<=` `>` `>=` | content-based, symbol by symbol — compares across `string`/`runes`/`bytes` by text content |
// | `in` | membership: `x in r` uses `contains`' value readings (element or run); raises on an unacceptable operand — never a silent `false` |
// | `r[i]` | the symbol at position `i`, as a `rune` (an int position, negative counting from the end); a position outside raises `index_out_of_bounds`; [`get`](#get) is its member twin |
// | `r[?i]` | the soft read: a position outside answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) |
// | `r[i, j, …]`, `r[i,]` | the key list (one key and a comma: a key list of one): an **array** of the symbols, each read as `r[i]`; an `array` or a `range` key is a list of positions; `r.get([i, j])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) |
// | `r@(i, j, …)` | the subset access: new **runes** of the symbols at the keys, in key order — the key list of `r[…]`, a soft miss left out; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) |
// | `r[i:j]` | new **runes** from `i` up to `j`, as [`slice`](#slice) reads them; a bound outside `-len … len` raises `index_out_of_bounds`. See [language § Slices](kavun:doc/language#slices) |
// | `r[?i:?j]` | the slice with soft bounds: a `?` bound out of range is clamped, and reversed bounds answer an empty value |
// | `r[i] = x` | replaces the symbol at `i`, a position that must exist (`index_out_of_bounds`); `x` must read as one symbol (`invalid_index_type`); a frozen value raises `not_assignable` |
// | `r[i, j, …] = x` | the multi-write: `x` must have positions, one per key, each written as `r[i] = x` writes it, all or nothing. See [language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v) |
//
// Operand acceptance — every accepted operand is text content, decoded into symbols:
//
// | right operand | reading |
// | --- | --- |
// | `runes` / `string` | its text, verbatim |
// | `bytes` | UTF-8 decode; **total** — an octet that is not a symbol becomes its [escape](kavun:type/string#undecodable-octets) |
// | `rune` | one symbol |
// | `byte` | one symbol: ASCII as itself, a higher octet as its [escape](kavun:type/string#undecodable-octets) — as `bytes([b])` decodes |
// | `int` | **raises** — arithmetic keeps the numeric reading of `+`/`-`; the member forms (`push`, `append`) take an int |
// | `bool` / `float` / `decimal` | raises — ambiguous as text |
// | `int` / `byte` / whole `float` or `decimal` / int text (`*` only) | a repeat **count**, read as `u.repeat(n)` reads it, with its results and its `invalid_value` for a bad count (text that does not read as an int raises `invalid_binary_operator`); there is no reflected `n * u` |
// | `array` / `range` / `dict` / callables | raises — the text types accept only text content. `u"ab" + [1, 2]` → `[u"ab", 1, 2]` is not an exception to that: `runes` declines and the array answers `+` by prepending it (see [array](kavun:type/array)) |
//
// ```go
// u"ab" + "cd"            // => u"abcd" — runes receiver → runes
// u"ab" + bytes("cd")     // => u"abcd" — decodes
// u"ab" + bytes([255])    // => u"ab\udcff" — the octet is carried through as its escape
// "ab" + u"cd"            // => "abcd" — string receiver → string
// 'a' + u"bc"             // => u"abc" — a scalar on the left takes the sequence's type
// u"ab" + 'é'             // => u"abé"
// u"ab" + b'A'            // => u"abA" — ASCII byte
// u"ab" + b'\xff'         // => u"ab\udcff" — a high octet: its escape, as + bytes([255]) adds it
// u"ab" + 99              // Error: invalid_binary_operator: immutable-runes + int
// u"ab" + [1, 2]          // => [u"ab", 1, 2] — runes declines; the array prepends it as one element
// u"ab" - [1, 2]          // Error: invalid_binary_operator: immutable-runes - array
//
// u"abcabc" - "bc"        // => u"aa" — every occurrence
// u"banana" - 'a'         // => u"bnn"
// u"aaa" - "aa"           // => u"a" — leftmost, non-overlapping
// u"abc" - "zz"           // => u"abc" — a miss is a no-op
// u"abcb" - bytes("b")    // => u"ac"
//
// u"ab" * 3               // => u"ababab" — the count form of repeat
// 3 * u"ab"               // Error: invalid_binary_operator: int * immutable-runes   (no reflected direction)
//
// u"ab" == "ab"           // => true
// u"ab" == bytes("ab")    // => true
// u"ab" < "b"             // => true
//
// 'b' in u"abc"           // => true — element
// "bc" in u"abc"          // => true — run
// 98 in u"abc"            // => true — 98 is 'b'; a valid code point reads as one symbol
// 999999999 in u"abc"     // Error: invalid_value — not a code point — never a silent false
// true in u"abc"          // Error: invalid_argument_type — not text content
// ```
//
// A callable on the right of `in` raises: an operator operand is always a value — the predicate reading is
// spelled `contains(f)` / `any(f)`.
//
// ## Argument dispatch — the argument's type selects the reading
//
// Every member that matches or adds content reads its arguments from one menu:
//
// | argument | reading |
// | --- | --- |
// | absent | the **blank set** (below) |
// | function | predicate — it gets the element, or `(index, element)` when it does not accept one argument ([callbacks](#callbacks)) |
// | `string` / `runes` / `bytes` | a **run** — a contiguous subsequence (bytes decode totally; see [escapes](kavun:type/string#undecodable-octets)) |
// | `rune` / `byte` / `int` | one **element** (a byte is its octet's symbol: ASCII as itself, above it its escape; int must be a valid code point — members only, operators refuse int) |
// | several arguments (match side) | a **set** — "∈ the set" instead of "== the argument"; the set is homogeneous: all elements or all runs, mixing raises |
// | several arguments (add side: `append`/`prepend`) | operands in order — mixing freely is the point |
//
// Run matching is leftmost and non-overlapping; in a variadic run set where one run is a prefix of another,
// the longest wins:
//
// ```go
// u"abcd".remove("ab", "abc")     // => u"d" — the longer "abc" wins at the tie
// u"abc".contains('x', "bc")      // Error: invalid_argument_type — mixed element + run set
// ```
//
// ## Undecodable octets
//
// `runes` holds the same text `string` does, so it holds undecodable octets the same way: each becomes its
// reserved escape rune (U+DC80–U+DCFF), `is_utf8()` finds them, and `.bytes()` returns the original octets.
// See [string: Undecodable octets](kavun:type/string#undecodable-octets) for the full model.
//
// ```go
// u = bytes([0x61, 0xFF, 0x62]).runes()
// u.len()                         // => 3
// u[1].int()                      // => 56575 — the escape for 0xFF
// u.is_utf8()                     // => false
// u[1].byte()                     // => byte(255)
// u.bytes() == bytes([0x61, 0xFF, 0x62])   // => true
// ```
//
// ## The blank set
//
// The text types share one notion of insignificant content — **NUL ∪ whitespace** — projected into each
// type's element domain. For `runes` that is NUL plus the full **Unicode White_Space class** (NBSP, ideographic
// space, ... included). The default pad fill is the canonical member of the same set: the space `' '`.
//
// The no-argument form of a member reads through this set:
//
// - `trim()` / `trim_start()` / `trim_end()` strip blank elements; `split()` separates on runs of them.
// - The queries — `contains()`, `any()`, `count()`, `index()`, `index_last()`, `all()` — ask about
// **significant** (non-blank) elements.
// - `keep()` keeps the significant elements; `remove()` removes the blank ones — two actions, same answer.
//
// ```go
// u"   hi \t ".trim()         // => u"hi"
// u"\u00a0x\u00a0".trim()     // => u"x" — NBSP is Unicode whitespace — blank here, content on bytes
// u"  a b \t c ".split()      // => [u"a", u"b", u"c"]
// u"a b".contains()           // => true — has a significant symbol
// u"  ".contains()            // => false
// u" a b ".count()            // => 2 — significant symbols
// u"a b".all()                // => false — the space is blank
// u"  ab".index()             // => 2 — first significant symbol
// u" a b ".remove()           // => u"ab"
// u"42".pad_start(5)          // => u"   42" — default fill = the space
// ```
//
// ## In-place twins
//
// `runes` is a mutable-body type, so every eligible transform has an `_in_place` twin that mutates the shared
// body (visible through every alias), **returns the receiver** (so mutators chain, and
// `y = x.m(args)` / `x.m_in_place(args)` leave the same content in `x`), and raises kind `not_mutable` on a
// frozen receiver:
//
// ```go
// t := u"  hi  ".copy()
// alias := t
// t.trim_in_place()               // => u"hi" — returns the receiver
// // alias is now u"hi" too
//
// fz := u"abc".freeze()
// fz.push_in_place('x')           // Error: not_mutable: (push_in_place) type immutable-runes is immutable
// fz.append("d")                  // => u"abcd" — the copying form works on a frozen receiver
// ```
//
// The unsuffixed name is always the safe, copying form. `slice` has no twin (`slice_view` already names the
// saving); `repeat` has none (its result is n × the receiver, not the receiver reused); `map`/`split`/
// `partition`/`chunk` have none (their result is not the receiver's own single value).
//
// ## Callbacks
//
// A member that takes a function — the predicate reading of the match members, `map`, `flat_map`, `for_each`, `reduce`
// — calls it in the **fewest form it accepts**, read from the callable's arity and whether it is variadic, never from
// what kind of callable it is:
//
// - a per-element callback gets the element when it accepts one argument, else `(index, element)`; anything else
// raises;
// - a `reduce` callback gets `(acc, element)` when it accepts two arguments, else `(acc, index, element)`; anything
// else raises.
//
// So `func(x, ...rest)` and `func(...args)` get the element, and a builtin or a bound member is a callback like any
// other (`min` and `"abc".contains` accept one argument). A lambda is the one way to call a callable in another form —
// choose the form, reorder, fix or drop arguments:
//
// ```go
// u"abc".count(func(i, c) { return i > 0 })              // => 2 — accepts two, not one
// u"abc".index(func(c, ...rest) { return c == 'b' })    // => 1 — accepts one: the element
// u"abcd".keep("bd".contains)                           // => u"bd"
// ```
//
// ## Destructuring
//
// Runes destructure by position: a plain target binds a `rune`, a rest target runes (see [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)):
//
// ```go
// a, ...rest := u"abc"
// a                               // => 'a'
// rest                            // => u"bc"
// ```
//
//kavun:type runes

var TypeRunes = ValueTypeDescr{
	Name:                MutabilityNameHook(runesTypeName, immutableRunesTypeName),                     // PURE by contract
	String:              func(v Value) string { return text.QuoteRunes((*Runes)(v.Ptr).Elements) },     // PURE by contract
	Format:              runesTypeFormat,                                                               // PURE by contract
	Interface:           func(v Value) any { return (*Runes)(v.Ptr).Elements },                         // PURE by contract
	EncodeJSON:          runesTypeEncodeJSON,                                                           // PURE by contract
	EncodeBinary:        runesTypeEncodeBinary,                                                         // PURE by contract
	DecodeBinary:        runesTypeDecodeBinary,                                                         // IMPURE by contract (mutates target)
	IsTrue:              func(v Value) (bool, error) { return len((*Runes)(v.Ptr).Elements) > 0, nil }, // PURE by contract
	IsIterable:          ConstHook(true),                                                               // PURE by contract
	Iterator:            runesTypeIterator,                                                             // PURE by contract (constructs fresh iterator)
	Copy:                runesTypeCopy,                                                                 // PURE by contract
	Len:                 func(v Value) int64 { return int64(len((*Runes)(v.Ptr).Elements)) },           // PURE by contract
	Equal:               runesTypeEqual,                                                                // PURE by contract
	BinaryOp:            runesTypeBinaryOp,                                                             // PURE by contract
	AccessIndex:         runesTypeAccessIndex,                                                          // PURE by contract
	Gather:              runesTypeGather,                                                               // PURE by contract
	Positional:          true,
	AccessNamedProperty: PropertyByLookup,         // PURE by contract
	AssignIndex:         runesTypeAssignIndex,     // IMPURE by contract
	AssignIndexMany:     runesTypeAssignIndexMany, // IMPURE by contract
	Append:              runesTypeAppend,          // MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append)
	Contains:            runesTypeContains,        // PURE by contract
	Slice:               runesTypeSlice,           // PURE by contract
	SliceStep:           runesTypeSliceStep,       // PURE by contract
	AsBool:              runesTypeAsBool,          // PURE by contract
	AsInt:               runesTypeAsInt,           // PURE by contract
	AsFloat:             runesTypeAsFloat,         // PURE by contract
	AsDecimal:           runesTypeAsDecimal,       // PURE by contract
	AsTime:              runesTypeAsTime,          // PURE by contract
	AsDate: func(v Value) (civil.Date, bool) {
		d, err := ParseDateText(text.EncodeText((*Runes)(v.Ptr).Elements))
		return d, err == nil
	}, // PURE by contract
	AsString: func(v Value) (string, bool) { return text.EncodeText((*Runes)(v.Ptr).Elements), true }, // PURE by contract
	AsRunes:  func(v Value) ([]rune, bool) { return (*Runes)(v.Ptr).Elements, true },                  // PURE by contract
	AsBytes:  runesTypeAsBytes,                                                                        // PURE by contract
	AsArray:  runesTypeAsArray,                                                                        // PURE by contract

	// _in_place are the mutating methods; every other method, including append/splice, is pure. Higher-order
	// methods (keep/count/all/any/for_each/find/map/reduce) are gated the same way as string's.

	Methods: runesMethods,
}

// runesEncodeMatchArg: acceptance on a symbol receiver — text content as
// SYMBOLS. rune/byte/in-range int are the element class (a byte is an octet of
// text: ASCII as itself, a high octet as its escape); string/runes/bytes are
// the run class.
func runesEncodeMatchArg(name string, a Value) ([]rune, bool, error) {
	switch a.Type {
	case value.Rune:
		return []rune{rune(a.Data)}, true, nil
	case value.Byte:
		// TOTAL: an octet of text — its symbol in ASCII, its escape above, as bytes([b]) decodes
		return []rune{text.OctetRune(byte(a.Data))}, true, nil
	case value.Int:
		r, ok := a.AsRune()
		if !ok {
			return nil, false, text.ErrIntNotSymbol(name, int64(a.Data))
		}
		return []rune{r}, true, nil
	case value.String, value.Runes:
		rs, _ := a.AsRunes()
		return rs, false, nil
	case value.Bytes:
		// TOTAL: an undecodable octet decodes to its escape rather than raising
		return text.DecodeOctets((*Bytes)(a.Ptr).Elements), false, nil
	}
	return nil, false, text.ErrNotTextContent(name, a.TypeName())
}

// PURE by contract
func runesTypeEncodeJSON(v Value) ([]byte, error) {
	o := (*Runes)(v.Ptr)
	// same boundary as string's: JSON text is UTF-8, so an escape has no representation here
	if !text.RunesAreValid(o.Elements) {
		return nil, errs.NewConversionError(v.TypeName(), "json", "the text holds octets that are not symbols — encode it as bytes, or repair it (is_utf8() finds them)")
	}
	var b []byte
	b = text.AppendJSONString(b, text.EncodeText(o.Elements))
	return b, nil
}

// PURE by contract. The codec stores the runes themselves, not their text: as text, adjacent escapes whose octets
// spell a symbol would come back as that symbol (U+DCC3 U+DCA9 → é), and a runes value keeps them apart.
func runesTypeEncodeBinary(v Value) ([]byte, error) {
	o := (*Runes)(v.Ptr)
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(o.Elements); err != nil {
		return nil, fmt.Errorf("runes: %w", err)
	}
	return buf.Bytes(), nil
}

// IMPURE by contract (mutates target). A rune outside the domain (a valid rune or an escape) is refused: the data
// may come from anywhere, and no runes value can hold one.
func runesTypeDecodeBinary(v *Value, data []byte) error {
	buf := bytes.NewBuffer(data)
	dec := gob.NewDecoder(buf)
	var rs []rune
	if err := dec.Decode(&rs); err != nil {
		return fmt.Errorf("runes: %w", err)
	}
	for i, r := range rs {
		if !text.RuneInDomain(r) {
			return fmt.Errorf("runes: element %d is %#x, not a rune", i, r)
		}
	}
	*v = NewRunesValue(rs, v.Immutable)
	return nil
}

// PURE by contract
func runesTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return text.QuoteRunes((*Runes)(v.Ptr).Elements), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
	}
	o := (*Runes)(v.Ptr)
	return format.FormatStringLike("runes", sp, text.EncodeText(o.Elements), false)
}

// mutate=true: IMPURE, mutates the receiver's own backing struct in place via Set (append_in_place()) — reuses
// spare capacity or reallocates exactly like Go's append, visible to every other live alias into this body.
// Rejects an immutable receiver. Not folded by the optimizer. mutate=false: PURE, returns a fresh, independent
// runes value with the items appended (append()) — never touches the receiver's backing storage, works
// regardless of the receiver's mutability. Both accept zero item arguments as a legal no-op. See docs/purity.md.
func runesTypeAppend(v Value, args []Value, mutate bool) (Value, error) {
	o := (*Runes)(v.Ptr)
	name := "append"
	if mutate {
		name = "append_in_place"
	}
	if mutate && v.Immutable {
		return Undefined, errs.NewNotMutableError(name, v.TypeName())
	}
	items, err := runesAddItems(name, args)
	if err != nil {
		return Undefined, err
	}

	if mutate {
		o.Set(append(o.Elements, items...))
		return v, nil
	}

	// Pure: build a fresh, independent slice — never touch o's own backing storage (per docs/conventions.md's
	// variadic/slice argument immutability rule).
	res := make([]rune, 0, len(o.Elements)+len(items))
	res = append(res, o.Elements...)
	res = append(res, items...)
	return NewRunesValue(res, false), nil
}

// PURE by contract. deep is irrelevant here: elements are raw runes, not nested Values, so there's nothing a
// shallow copy could leave shared. Kept for signature parity with the shared Copy hook.
func runesTypeCopy(v Value, _ bool) (Value, error) {
	o := (*Runes)(v.Ptr)
	rs := make([]rune, len(o.Elements))
	copy(rs, o.Elements)
	return NewRunesValue(rs, false), nil
}

func runesTypeEqual(v Value, other Value, final bool) bool {
	o := (*Runes)(v.Ptr)
	switch other.Type {
	case value.Runes:
		t := (*Runes)(other.Ptr).Elements
		return slices.Equal(o.Elements, t)
	case value.String, value.Bool, value.Byte, value.Rune, value.Int, value.Decimal, value.Float:
		t, ok := other.AsString()                     // identity for String, canonical text form for the rest
		return ok && text.EncodeText(o.Elements) == t // no text form (a high octet) equals no text
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
func runesTypeBinaryOp(v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		switch other.Type {
		case value.String:
			switch op {
			case tokens.Less:
				l := *(*string)(other.Ptr)
				r := text.EncodeText((*Runes)(v.Ptr).Elements)
				return BoolValue(l < r), nil
			case tokens.LessEq:
				l := *(*string)(other.Ptr)
				r := text.EncodeText((*Runes)(v.Ptr).Elements)
				return BoolValue(l <= r), nil
			case tokens.Greater:
				l := *(*string)(other.Ptr)
				r := text.EncodeText((*Runes)(v.Ptr).Elements)
				return BoolValue(l > r), nil
			case tokens.GreaterEq:
				l := *(*string)(other.Ptr)
				r := text.EncodeText((*Runes)(v.Ptr).Elements)
				return BoolValue(l >= r), nil
			}

		case value.Rune:
			switch op {
			case tokens.Add:
				l := []rune{rune(other.Data)}
				r := (*Runes)(v.Ptr).Elements
				t := make([]rune, len(l)+len(r))
				copy(t, l)
				copy(t[len(l):], r)
				return NewRunesValue(t, false), nil
			}

		case value.Byte:
			// a scalar on the left takes the sequence's type; the byte is an octet of text — its symbol in
			// ASCII, its escape above — exactly as bytes([b]) would be
			switch op {
			case tokens.Add:
				return NewRunesValue(append([]rune{text.OctetRune(byte(other.Data))}, (*Runes)(v.Ptr).Elements...), false), nil
			}
		}

		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	switch other.Type {
	case value.Runes:
		switch op {
		case tokens.Less:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := text.EncodeText((*Runes)(other.Ptr).Elements)
			return BoolValue(l < r), nil
		case tokens.LessEq:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := text.EncodeText((*Runes)(other.Ptr).Elements)
			return BoolValue(l <= r), nil
		case tokens.Greater:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := text.EncodeText((*Runes)(other.Ptr).Elements)
			return BoolValue(l > r), nil
		case tokens.GreaterEq:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := text.EncodeText((*Runes)(other.Ptr).Elements)
			return BoolValue(l >= r), nil
		}

	case value.String:
		switch op {
		case tokens.Less:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := *(*string)(other.Ptr)
			return BoolValue(l < r), nil
		case tokens.LessEq:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := *(*string)(other.Ptr)
			return BoolValue(l <= r), nil
		case tokens.Greater:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := *(*string)(other.Ptr)
			return BoolValue(l > r), nil
		case tokens.GreaterEq:
			l := text.EncodeText((*Runes)(v.Ptr).Elements)
			r := *(*string)(other.Ptr)
			return BoolValue(l >= r), nil
		}

	}

	// `*` is repeat's operator form: the right operand is a COUNT, not text content — a sequence times a
	// number is that sequence n times over. There is no reflected direction: `seq * n` reads as "apply n to
	// the sequence", `n * seq` has no such reading
	if op == tokens.Mul {
		n, isCount, err := SeqRepeatOperand(v, other)
		if err != nil {
			return Undefined, err
		}
		if isCount {
			src := (*Runes)(v.Ptr).Elements
			sl := len(src)
			total, terr := seq.RepeatTotal(op.String(), n, sl)
			if terr != nil {
				return Undefined, terr
			}
			t := make([]rune, total)
			// step by the receiver's length, never by the count (see the member form)
			for i := 0; i < total; i += sl {
				copy(t[i:], src)
			}
			return NewRunesValue(t, false), nil
		}
	}

	// + and - take text content, and the RECEIVER — the left operand — decides the result type; acceptance
	// mirrors the member layer minus int, whose operator reading stays arithmetic. Both work on symbols, as
	// append and remove do: + keeps the operand's symbols apart from the receiver's, `-` removes every
	// occurrence of the run, leftmost non-overlapping; the empty run removes nothing
	if op == tokens.Add || op == tokens.Sub {
		run, ok, err := textOperandRunes(other)
		if err != nil {
			return Undefined, err
		}
		if ok {
			l := (*Runes)(v.Ptr).Elements
			if op == tokens.Add {
				return NewRunesValue(slices.Concat(l, run), false), nil
			}
			return NewRunesValue(seq.RemoveRun(l, run), false), nil
		}
	}

	return ValueTypes[other.Type].BinaryOp(other, v, op, true)
}

// PURE by contract — x@(k1, …, kn): new runes of the kept symbols, in key order
func runesTypeGather(_ Value, _ []Value, vals []Value, kept []bool) (Value, error) {
	return NewRunesValue(keptRunes(vals, kept), false), nil
}

// PURE by contract
func runesTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	elems := (*Runes)(v.Ptr).Elements
	i, ok, err := readIndex(index, int64(len(elems)))
	if !ok {
		return Undefined, false, err
	}
	return RuneValue(elems[i]), true, nil
}

// IMPURE by contract: writes into the receiver. Not folded by the optimizer. See docs/purity.md.
func runesTypeAssignIndex(v Value, index Value, r Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	elems := (*Runes)(v.Ptr).Elements
	i, err := resolveIndex("index assign", index, len(elems))
	if err != nil {
		return err
	}
	c, ok := r.AsRune()
	if !ok {
		return errs.NewInvalidIndexTypeError("index assign value", runeTypeName, r.TypeName())
	}
	elems[i] = c
	return nil
}

// IMPURE by contract — x[k1, …, kn] = v: every index and every value (a rune, as the single write reads it) checked
// before the first write, so a failing multi-write leaves the runes as they were; a repeated index is written in
// order.
func runesTypeAssignIndexMany(v Value, keys []Value, vals []Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	elems := (*Runes)(v.Ptr).Elements
	at := make([]int, len(keys))
	symbols := make([]rune, len(keys))
	for i, k := range keys {
		j, err := resolveIndex("index assign", k, len(elems))
		if err != nil {
			return err
		}
		c, ok := vals[i].AsRune()
		if !ok {
			return errs.NewInvalidIndexTypeError("index assign value", runeTypeName, vals[i].TypeName())
		}
		at[i], symbols[i] = j, c
	}
	for i, j := range at {
		elems[j] = symbols[i]
	}
	return nil
}

// PURE by contract. a[i:j] always answers an independently-owned copy; sharing is slice_view's job.
func runesTypeSlice(v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	elems := (*Runes)(v.Ptr).Elements
	si, ei, err := ResolveSliceBounds("slice", s, e, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	out := make([]rune, ei-si)
	copy(out, elems[si:ei])
	return NewRunesValue(out, false), nil
}

// runesPieces answers the pieces cut / cut_exact name by their ends (readCutWidths), in an array: each a new,
// mutable copy of its span of elems, as the strict slice of that span answers it.
func runesPieces(elems []rune, ends []int) Value {
	pieces := make([]Value, len(ends))
	at := 0
	for i, e := range ends {
		out := make([]rune, e-at)
		copy(out, elems[at:e])
		pieces[i] = NewRunesValue(out, false)
		at = e
	}
	return NewArrayValue(pieces, false)
}

// PURE by contract
func runesTypeSliceStep(v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
	elems := (*Runes)(v.Ptr).Elements
	start, end, st, err := ResolveSliceStep(s, e, step, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	out := make([]rune, 0)
	if st > 0 {
		for i := start; i < end; i += st {
			out = append(out, elems[i])
		}
	} else {
		for i := start; i > end; i += st {
			out = append(out, elems[i])
		}
	}
	return NewRunesValue(out, false), nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func runesTypeIterator(v Value) (Value, error) {
	return NewRunesIteratorValue((*Runes)(v.Ptr).Elements), nil
}

// PURE by contract
func runesTypeAsInt(v Value) (int64, bool) {
	o := (*Runes)(v.Ptr)
	i, err := strconv.ParseInt(text.EncodeText(o.Elements), 10, 64)
	if err == nil {
		return i, true
	}
	return 0, false
}

// PURE by contract
func runesTypeAsFloat(v Value) (float64, bool) {
	o := (*Runes)(v.Ptr)
	f, err := strconv.ParseFloat(text.EncodeText(o.Elements), 64)
	if err == nil {
		return f, true
	}
	return 0, false
}

// PURE by contract
func runesTypeAsDecimal(v Value) (dec128.Dec128, bool) {
	o := (*Runes)(v.Ptr)
	d := dec128.FromString(text.EncodeText(o.Elements))
	return d, !d.IsNaN()
}

// PURE by contract
func runesTypeAsBool(v Value) (bool, bool) {
	o := (*Runes)(v.Ptr)
	return conv.ParseBool(text.EncodeText(o.Elements))
}

// PURE by contract
func runesTypeAsBytes(v Value) ([]byte, bool) {
	o := (*Runes)(v.Ptr)
	return text.EncodeOctets(o.Elements), true
}

// PURE by contract
func runesTypeAsTime(v Value) (time.Time, bool) {
	return parseTimeText(text.EncodeText((*Runes)(v.Ptr).Elements))
}

// PURE by contract
func runesTypeAsArray(v Value) ([]Value, bool) {
	o := (*Runes)(v.Ptr)
	arr := make([]Value, len(o.Elements))
	for i, r := range o.Elements {
		arr[i] = RuneValue(r)
	}
	return arr, true
}

// PURE by contract
// ---------------------------------------------------------------------------
// The match members: contains / count / keep / remove / any / all.
//
// On a text receiver every accepted argument is TEXT CONTENT (runesEncodeMatchArg), matched as a run of symbols —
// a single symbol is just a run of one:
//   - no argument      the significant symbols (not text.IsBlankRune)
//   - a function       a predicate, f/1(symbol) or f/2(index, symbol)
//   - text content     a run; several arguments form a set of runs
//
// any/all ask about single symbols, so they take symbols, a predicate, or nothing — never a run. A set may not mix
// symbol-typed arguments (rune/byte/int) with text-typed ones (string/runes/bytes), and a function among several
// arguments raises. Runs match leftmost-longest and never overlap.
// ---------------------------------------------------------------------------

// runesMatch is a match member's argument list after reading; exactly one reading is set.
type runesMatch struct {
	significant bool          // no argument
	pred        *ElemCallback // a predicate
	elems       []rune        // any/all: a set of symbols
	runs        [][]rune      // contains/count/keep/remove: a set of runs
}

// runesReadMatchArgs reads a match member's arguments. symbols is true for any/all, which read each argument as
// exactly one symbol instead of a run.
func runesReadMatchArgs(vm VM, name string, args []Value, symbols bool) (runesMatch, error) {
	if len(args) == 0 {
		return runesMatch{significant: true}, nil
	}

	if args[0].IsCallable() {
		if len(args) > 1 {
			return runesMatch{}, seq.ErrPredicateAmongMany(name)
		}
		cb, err := newElemCallback(vm, name, args[0])
		if err != nil {
			return runesMatch{}, err
		}
		return runesMatch{pred: cb}, nil
	}

	runs := make([][]rune, 0, len(args))
	sawSymbol, sawText := false, false
	for _, a := range args {
		if a.IsCallable() {
			return runesMatch{}, seq.ErrFunctionInSet(name)
		}
		run, isSymbol, err := runesEncodeMatchArg(name, a)
		if err != nil {
			return runesMatch{}, err
		}
		if isSymbol {
			sawSymbol = true
		} else {
			sawText = true
		}
		runs = append(runs, run)
	}
	if sawSymbol && sawText {
		return runesMatch{}, seq.ErrMixedSet(name)
	}

	if !symbols {
		return runesMatch{runs: runs}, nil
	}
	if sawText {
		return runesMatch{}, errs.NewInvalidArgumentTypeError(name, "argument", "a value, a function, or nothing (the contiguous-run query is contains's)", "sequence")
	}
	elems := make([]rune, 0, len(runs))
	for _, r := range runs {
		if len(r) != 1 {
			return runesMatch{}, seq.ErrNotOneElement(name)
		}
		elems = append(elems, r[0])
	}
	return runesMatch{elems: elems}, nil
}

// matches reports whether symbol r at index i matches an element-wise reading (anything but runs).
func (m *runesMatch) matches(i int, r rune) (bool, error) {
	switch {
	case m.significant:
		return !text.IsBlankRune(r), nil
	case m.pred != nil:
		res, err := m.pred.Call(i, RuneValue(r))
		if err != nil {
			return false, err
		}
		return res.IsTrue()
	}
	return slices.Contains(m.elems, r), nil
}

// runesKept answers the symbols keep(...) keeps: the matches, in order. Shared by keep and keep_in_place; name is
// the member called, for the errors.
func runesKept(vm VM, name string, v Value, args []Value) ([]rune, error) {
	m, err := runesReadMatchArgs(vm, name, args, false)
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	out := make([]rune, 0, len(elems))

	if m.runs != nil {
		for i := 0; i < len(elems); {
			if k := seq.RunLengthAt(elems, i, m.runs); k > 0 {
				out = append(out, elems[i:i+k]...)
				i += k
			} else {
				i++
			}
		}
		return out, nil
	}

	for i, r := range elems {
		hit, err := m.matches(i, r)
		if err != nil {
			return nil, err
		}
		if hit {
			out = append(out, r)
		}
	}
	return out, nil
}

// runesRemaining answers the symbols remove(...) leaves: everything but the matches, in order. With no argument
// remove drops the BLANK symbols — so it keeps the significant ones, landing on keep()'s answer by the opposite
// action. Shared by remove and remove_in_place; name is the member called, for the errors.
func runesRemaining(vm VM, name string, v Value, args []Value) ([]rune, error) {
	m, err := runesReadMatchArgs(vm, name, args, false)
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	out := make([]rune, 0, len(elems))

	if m.significant {
		for _, r := range elems {
			if !text.IsBlankRune(r) {
				out = append(out, r)
			}
		}
		return out, nil
	}

	if m.runs != nil {
		for i := 0; i < len(elems); {
			if k := seq.RunLengthAt(elems, i, m.runs); k > 0 {
				i += k
			} else {
				out = append(out, elems[i])
				i++
			}
		}
		return out, nil
	}

	for i, r := range elems {
		hit, err := m.matches(i, r)
		if err != nil {
			return nil, err
		}
		if !hit {
			out = append(out, r)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// The locators: index([x[, default]]) / index_last([x[, default]]) — the position of the first / last match,
// counted in symbols. The argument's type selects the reading:
//   - no argument      the first / last significant symbol (not text.IsBlankRune)
//   - a function       a predicate, f/1(symbol) or f/2(index, symbol)
//   - text content     a contiguous run (string, runes or bytes)
//   - anything else    one symbol, compared with ==; a value that is not one symbol raises
// A miss answers undefined, or the trailing default. Never variadic: the second slot is the default.
// ---------------------------------------------------------------------------

// runesLocate is the body of index and index_last; name is the member called, for the errors.
func runesLocate(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	elems := (*Runes)(v.Ptr).Elements

	if len(args) == 0 {
		idx := -1
		for i, e := range elems {
			if !text.IsBlankRune(e) {
				idx = i
				if !last {
					break
				}
			}
		}
		return locatorAnswer(idx, nil)
	}

	needle, dflt := args[0], args[1:]

	if needle.IsCallable() {
		cb, err := newElemCallback(vm, name, needle)
		if err != nil {
			return Undefined, err
		}
		idx := -1
		for i, e := range elems {
			res, err := cb.Call(i, RuneValue(e))
			if err != nil {
				return Undefined, err
			}
			hit, err := res.IsTrue()
			if err != nil {
				return Undefined, err
			}
			if hit {
				idx = i
				if !last {
					break
				}
			}
		}
		return locatorAnswer(idx, dflt)
	}

	if needle.Type == value.String || needle.Type == value.Runes || needle.Type == value.Bytes {
		run, ok := needle.AsRunes()
		if !ok {
			return Undefined, errs.NewInvalidArgumentTypeError(name, "first", "text content", needle.TypeName())
		}
		return locatorAnswer(seq.IndexRun(elems, run, last), dflt)
	}

	enc, isElement, err := runesEncodeMatchArg(name, needle)
	if err != nil {
		return Undefined, err
	}
	if !isElement || len(enc) != 1 {
		return Undefined, seq.ErrNotOneElement(name)
	}
	idx := -1
	for i, e := range elems {
		if RuneValue(e).Equal(needle) {
			idx = i
			if !last {
				break
			}
		}
	}
	return locatorAnswer(idx, dflt)
}

// ---------------------------------------------------------------------------
// The structural members: the trim family, the anchored pair (has_/remove_ prefix/suffix), replace, and the pads.
// Every argument is text content (runesEncodeMatchArg); none of them takes a predicate.
//   - trim*            a set of single symbols, stripped repeat-while; no argument = the blank set (text.IsBlankRune)
//   - *_prefix/suffix  a homogeneous set of runs; the longest anchored run wins; remove_* removes it once
//   - replace(old, new) every occurrence of the run old, leftmost and non-overlapping; an empty old matches nothing
//   - pad_*(n[, fill]) n counts symbols; the fill is exactly one symbol, the space by default
// ---------------------------------------------------------------------------

// runesReadElementSet reads a set of single symbols (the trim family's set, the pads' fill): each argument must be
// one symbol. A text-typed argument or a function raises with refuse, the member's own statement of what it
// takes.
func runesReadElementSet(name string, args []Value, refuse string) ([]rune, error) {
	set := make([]rune, 0, len(args))
	for _, a := range args {
		if a.IsCallable() {
			return nil, errs.NewInvalidArgumentTypeError(name, "argument", refuse, a.TypeName())
		}
		enc, isElement, err := runesEncodeMatchArg(name, a)
		if err != nil {
			return nil, err
		}
		if !isElement {
			return nil, errs.NewInvalidArgumentTypeError(name, "argument", refuse, a.TypeName())
		}
		if len(enc) != 1 {
			return nil, seq.ErrNotOneElement(name)
		}
		set = append(set, enc[0])
	}
	return set, nil
}

// runesReadRunSet reads a homogeneous set of runs (the anchored pair, split, partition): an element-typed argument
// is a run of its encoding, but one call may not mix element-typed and text-typed arguments. A function raises
// with onFunction, the member's own statement of what it takes.
func runesReadRunSet(name string, args []Value, onFunction string) ([][]rune, error) {
	runs := make([][]rune, 0, len(args))
	sawElement, sawText := false, false
	for _, a := range args {
		if a.IsCallable() {
			return nil, errs.NewInvalidArgumentTypeError(name, "argument", onFunction, a.TypeName())
		}
		run, isElement, err := runesEncodeMatchArg(name, a)
		if err != nil {
			return nil, err
		}
		if isElement {
			sawElement = true
		} else {
			sawText = true
		}
		runs = append(runs, run)
	}
	if sawElement && sawText {
		return nil, seq.ErrMixedSet(name)
	}
	return runs, nil
}

// runesTrimmed answers the receiver without its leading (start) and/or trailing (end) symbols that belong to the
// set. The name is the member called, for the errors.
func runesTrimmed(name string, v Value, args []Value, start, end bool) ([]rune, error) {
	set, err := runesReadElementSet(name, args, "a set of elements (the anchored run form is remove_prefix/remove_suffix; no predicate reading)")
	if err != nil {
		return nil, err
	}
	inSet := func(e rune) bool {
		if len(args) == 0 {
			return text.IsBlankRune(e)
		}
		return slices.Contains(set, e)
	}
	elems := (*Runes)(v.Ptr).Elements
	lo, hi := 0, len(elems)
	if start {
		for lo < hi && inSet(elems[lo]) {
			lo++
		}
	}
	if end {
		for hi > lo && inSet(elems[hi-1]) {
			hi--
		}
	}
	return slices.Clone(elems[lo:hi]), nil
}

// runesAnchoredRun answers the length of the longest run of the argument set found at the start (or, with suffix,
// the end) of the receiver, or -1 when none is. The empty run is anchored everywhere. The name is the member
// called, for the errors.
func runesAnchoredRun(name string, v Value, args []Value, suffix bool) (int, error) {
	runs, err := runesReadRunSet(name, args, "an element or a run (no predicate reading — \"the first element satisfies f\" is index(f) == 0)")
	if err != nil {
		return 0, err
	}
	elems := (*Runes)(v.Ptr).Elements
	best := -1
	for _, r := range runs {
		if len(r) > len(elems) || len(r) <= best {
			continue
		}
		at := elems[:len(r)]
		if suffix {
			at = elems[len(elems)-len(r):]
		}
		if slices.Equal(at, r) {
			best = len(r)
		}
	}
	return best, nil
}

// runesWithoutAnchored answers the receiver without its longest matching prefix (or suffix) — removed once;
// unchanged when nothing matches. The name is the member called, for the errors.
func runesWithoutAnchored(name string, v Value, args []Value, suffix bool) ([]rune, error) {
	best, err := runesAnchoredRun(name, v, args, suffix)
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	switch {
	case best <= 0:
		return slices.Clone(elems), nil
	case suffix:
		return slices.Clone(elems[:len(elems)-best]), nil
	default:
		return slices.Clone(elems[best:]), nil
	}
}

// runesReplaced answers the receiver with every occurrence of the run old (args[0]) replaced by new (args[1]); each
// argument is read on its own, an element being a run of one. The name is the member called, for the errors.
func runesReplaced(name string, v Value, args []Value) ([]rune, error) {
	if args[0].IsCallable() || args[1].IsCallable() {
		return nil, errs.NewInvalidArgumentTypeError(name, "argument", "an element or a run (replace is never a predicate)", "function")
	}
	old, _, err := runesEncodeMatchArg(name, args[0])
	if err != nil {
		return nil, err
	}
	repl, _, err := runesEncodeMatchArg(name, args[1])
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	out := make([]rune, 0, len(elems))
	for i := 0; i < len(elems); {
		if len(old) > 0 && i+len(old) <= len(elems) && slices.Equal(elems[i:i+len(old)], old) {
			out = append(out, repl...)
			i += len(old)
		} else {
			out = append(out, elems[i])
			i++
		}
	}
	return out, nil
}

// runesPadded answers the receiver filled at the front (start) or the end up to n symbols; a width at or below the
// length leaves it unchanged. The name is the member called, for the errors.
func runesPadded(name string, v Value, args []Value, start bool) ([]rune, error) {
	if len(args) > 2 {
		return nil, ErrArgCount
	}
	n, err := IntArg(name, "first", args[0])
	if err != nil {
		return nil, err
	}
	fill := ' '
	if len(args) == 2 {
		set, err := runesReadElementSet(name, args[1:], "one fill element (a run fill hides a truncation rule; build the run and append it instead)")
		if err != nil {
			return nil, err
		}
		fill = set[0]
	}
	elems := (*Runes)(v.Ptr).Elements
	if n <= int64(len(elems)) {
		return slices.Clone(elems), nil
	}
	width, err := seq.PadWidth(name, n)
	if err != nil {
		return nil, err
	}
	pad := slices.Repeat([]rune{fill}, width-len(elems))
	if start {
		return slices.Concat(pad, elems), nil
	}
	return slices.Concat(elems, pad), nil
}

// --------------------------------------------------------------------------- split(...seps) and partition(...seps): a
// separator is a run (an element being a run of one), a homogeneous set of runs, a predicate on single symbols, or — no
// argument — the blank set (text.IsBlankRune). Runs match leftmost-longest and never overlap; an empty run matches
// nothing. ---------------------------------------------------------------------------

// runesPiece is one piece of split/partition: new runes, independent of the receiver.
func runesPiece(elems []rune) Value {
	return NewRunesValue(slices.Clone(elems), false)
}

// ---------------------------------------------------------------------------
// The callback members: for_each, map, flat_map, reduce. A per-element callback is f/1(symbol) or
// f/2(index, symbol); reduce's is f/2(acc, symbol) or f/3(acc, index, symbol).
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// The add and edit members: chunk, slice_view, splice, insert, prepend, push, push_first (append is the Append
// hook, runesTypeAppend; slice is the Slice hook's member spelling). The add side reads text content:
// append/prepend/splice's inserts are runs (an element being a run of one), push/push_first/insert take exactly
// one symbol per argument.
// ---------------------------------------------------------------------------

// runesAddItems reads the add side's operands (append, prepend, splice's inserts): every argument is text content,
// concatenated in argument order — mixing elements and runs is fine here (x.append("ab", 'c') is x + "ab" + 'c').
func runesAddItems(name string, args []Value) ([]rune, error) {
	items := make([]rune, 0, len(args))
	for _, a := range args {
		enc, _, err := runesEncodeMatchArg(name, a)
		if err != nil {
			return nil, err
		}
		items = append(items, enc...)
	}
	return items, nil
}

// runesPushItems reads push/push_first/insert's elements: each argument must be exactly one symbol — a text
// argument raises even at length 1, which is the member's purpose (append/prepend take runs).
func runesPushItems(name string, args []Value) ([]rune, error) {
	return runesReadElementSet(name, args, "one element (a sequence argument never reads as an element here; append/prepend take runs)")
}

// runesDeduped answers the elements with each run of equal neighbors collapsed to one.
func runesDeduped(elems []rune) []rune {
	out := make([]rune, 0, len(elems))
	for i, e := range elems {
		if i == 0 || e != elems[i-1] {
			out = append(out, e)
		}
	}
	return out
}

// runesUniqueElements answers the elements without repeats, each kept at its first occurrence.
func runesUniqueElements(elems []rune) []rune {
	out := make([]rune, 0, len(elems))
	seen := make(map[rune]struct{}, len(elems))
	for _, e := range elems {
		if _, ok := seen[e]; !ok {
			seen[e] = struct{}{}
			out = append(out, e)
		}
	}
	return out
}

// runesTypeContains is the `in` operator: every accepted operand is text content encoded into the
// receiver's representation and matched as a run (the member's own acceptance); a callable raises.
func runesTypeContains(v Value, e Value) (bool, error) {
	if e.IsCallable() {
		return false, errs.NewInvalidValueError("(in) an operator operand is always a value — the predicate reading is contains(f)/any(f)")
	}
	run, _, err := runesEncodeMatchArg("in", e)
	if err != nil {
		return false, err
	}
	// symbol by symbol, as contains reads it: an escape is one symbol, never the octets inside another
	return len(run) == 0 || seq.IndexRun((*Runes)(v.Ptr).Elements, run, false) >= 0, nil
}
