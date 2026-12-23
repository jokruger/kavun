package core

import (
	"bytes"
	"encoding/gob"
	"encoding/json/jsontext"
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
	runesTypeName          = value.RunesName
	immutableRunesTypeName = "immutable-runes"
)

// Runes is a runes value's body: its symbols.
type Runes struct {
	Elements []rune
	// backing is a view's source storage, whole — what the view keeps alive, which the memory walk counts
	// (core/held.go); nil for a body that is no view.
	backing *[]rune
	mark    heldMark // the memory walk's visit mark (core/held.go)
	// IsView reports whether Elements shares backing storage with another value. Only the _view members
	// (slice_view, chunk_view) set it; every other constructor answers an independently-owned body.
	IsView bool
	// viewed reports that a view of this body's storage was made (markViewed): the memory walk then counts the
	// storage once by address, whichever of the body and its views it reaches first (core/held.go).
	viewed bool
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
// empty receiver has no answer to give, so without one they raise `not_found`. The default is what is answered in
// place of the edge: a `rune` (an `int` code point and a `byte` convert) or `undefined`; another type raises
// `invalid_argument_type`. `min`/`max` compare by code point. There is no `sum`/`avg`.
//
// ```go
// u"abc".first()      // => 'a'
// u"bca".min()        // => 'a'
// u"".first('?')      // => '?'
// u"".first()         // Error: not_found: (first) empty sequence
// u"".first("?")      // Error: invalid_argument_type — the default is a rune, not text
// u"ab".first(len)    // Error: invalid_argument_type — the default is a rune, never a function
// ```
//
// A function given as the default raises at the argument, on a non-empty `runes` too: a test is
// [`first_if`](#first_if) / [`last_if`](#last_if); to compare by a function, `xs.array().min_by(fn)`.
//
// The casing members need symbol classes and case mappings, so they live on `runes`/`string` only — `bytes` must
// decode first.
//
// The parsing conversions (`int`, `float`, `decimal`, `bool`, `time`, `date`) **parse the text** and follow the
// uniform failure policy: `x.T()` raises on failure, `x.T(d)` answers `d`; `time` and `date` read the canonical
// grammar. Reading under a [layout](kavun:type/time#text-layouts) is `r.parse_time(layout[, default])` /
// `r.parse_date(layout[, default])`, and a malformed layout is the caller's error, which raises even with a default.
// The re-representations `string()`, `bytes()` and `array()` are total: their default — a value of the
// conversion's type or `undefined` — is never used.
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
// All positions are symbol positions, each an int position converted per type only (an `int`, a `byte`, a `bool` as
// 0 / 1); text, a `float`, a `decimal` and any other type raise `invalid_index_type`, whatever their value.
// Negative indices count from the end; three-part slices take a step. A slice is strict: a bound outside
// `-len … len`, or bounds against the step's direction, raise `index_out_of_bounds`; a `?` on a bound makes it soft
// — clamped, and reversed bounds answer the empty slice:
//
// ```go
// u"abc"[-1]          // => 'c'
// u"abc"[?3]          // => undefined — the soft read answers a miss with undefined
// u"abc"[true]        // => 'b'
// u"abc"["1"]         // Error: invalid_index_type — text is no position: write s[int(s)]
// u"abc"[1.0]         // Error: invalid_index_type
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
// s := runes("abc")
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
// | `+` | exactly `concat(x)`: concatenation; the **receiver** (left operand) decides the result type; the operand's symbols stay apart from the receiver's, escapes included |
// | `-` | **not defined** — raises `invalid_binary_operator` whatever the operand (an `undefined` operand raises with its own guidance); removal is [`remove`](#remove) |
// | `*` | `repeat(n)`: the right operand is a **count**, not content — an `int`, a `byte`, or a `bool` (0 / 1); a negative count raises `invalid_value`; text, a `float`, a `decimal` (whatever their value) and any other type raise `invalid_binary_operator`. No reflected direction — `n * u` raises |
// | `==` `!=` | content-based, symbol by symbol — equal across `string`/`runes`/`bytes` by text content, and to a `rune` or a `byte` by its one-symbol text; never equal to a number or a `bool` (`r == 5` is `false` for an untyped `r` holding `u"5"`; `u"5" == 5` is a compile error where both types are known) |
// | `<` `<=` `>` `>=` | content-based, symbol by symbol, across `string`/`runes`/`bytes` |
// | `in` | membership: `x in r` uses `contains`' value readings (element or run) — text, a `rune`, a `byte`; an `int` raises (not every int is a code point: `rune(n) in r`), and so does any other unacceptable operand — never a silent `false` |
// | `r[i]` | the symbol at position `i`, as a `rune` (an `int`, a `byte` or a `bool`, negative counting from the end; text, a `float` or a `decimal` raises `invalid_index_type`); a position outside raises `index_out_of_bounds`; [`get`](#get) is its member twin |
// | `r[?i]` | the soft read: a position outside answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) |
// | `r[i, j, …]`, `r[i,]` | the key list (one key and a comma: a key list of one): an **array** of the symbols, each read as `r[i]`; an `array` or a `range` key is a list of positions; `r.get([i, j])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) |
// | `r@(i, j, …)` | the subset access: new **runes** of the symbols at the keys, in key order — the key list of `r[…]`, a soft miss left out; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) |
// | `r[i:j]` | new **runes** from `i` up to `j`, as [`slice`](#slice) reads them; a bound outside `-len … len` raises `index_out_of_bounds`. See [language § Slices](kavun:doc/language#slices) |
// | `r[?i:?j]` | the slice with soft bounds: a `?` bound out of range is clamped, and reversed bounds answer an empty value |
// | `r[i] = x` | replaces the symbol at `i`, a position that must exist (`index_out_of_bounds`); `x` is stored as into a declared `rune`: a `rune`, or an `int` by value — a value that is no code point raises `invalid_value`, never wraps — or a byte's symbol; any other type, a `bool` included, raises `invalid_type`; a frozen value raises `not_assignable` |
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
// | `int` | **raises** — arithmetic keeps the numeric reading of `+`, `in` refuses it (not every int is a code point), and `concat` refuses it too; the element member `push` takes an int code point |
// | `bool` / `float` / `decimal` | raises — ambiguous as text |
// | `int` / `byte` / `bool` (`*` only) | a repeat **count**, as `u.repeat(n)` counts, a negative count raising `invalid_value`; text, a `float` or a `decimal` raises `invalid_binary_operator`; there is no reflected `n * u` |
// | `array` / `range` / `dict` / callables | raises — the text types accept only text content |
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
// u"ab".push(99)          // => u"abc" — one symbol by code point is the element member
// u"ab" + [1, 2]          // Error: invalid_binary_operator: immutable-runes + array
//
// u"abcabc" - "bc"        // Error: invalid_binary_operator: immutable-runes - string — hint: - is not defined on a collection: use remove
// u"abcabc".remove("bc")  // => u"aa" — every occurrence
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
// b'b' in u"abc"          // => true — a byte is an octet of text
// 98 in u"abc"            // Error: invalid_argument_type — an int is no text: write rune(98) in s
// true in u"abc"          // Error: invalid_argument_type — not text content
// ```
//
// A callable on the right of `in` raises: an operator operand is always a value — a test is spelled
// `contains_if(f)` / `any(f)`.
//
// ## Argument dispatch — the argument's type selects the reading
//
// Every member that matches or adds content reads its arguments from one menu:
//
// | argument | reading |
// | --- | --- |
// | absent | `trim` and `split` only: whitespace ∪ NUL, the [contextual default](#contextual-defaults); every other member requires its argument |
// | function | raises on the value forms (`contains`, `count`, `index`, `keep`, `remove`, `separate`, the `trim` set, `replace`'s `old`, `split`, `split_once`, …), naming the test form (`contains_if`, `count_if`, `index_if`, `keep_if`, `remove_if`, `separate_if`, `trim_if`, `replace_if`, `split_if`, `split_once_if`, …) that takes it — a test gets the element, or `(index, element)` when it does not accept one argument ([callbacks](#callbacks)) |
// | `string` / `runes` / `bytes` | a **run** — a contiguous subsequence (bytes decode totally; see [escapes](kavun:type/string#undecodable-octets)) |
// | `rune` / `byte` | one **element** (a byte is its octet's symbol: ASCII as itself, above it its escape) |
// | `int` | raises on the match side (`r.contains(97)`, `97 in r`: not every int is a code point — write `rune(n)`); the adding members `push`, `push_first`, `insert` and `splice` store it as one element iff a valid code point |
// | several arguments (match side) | a **set** — "∈ the set" instead of "== the argument"; a symbol is a run of one, so a set mixes symbols and runs freely |
// | `array` (match side) | raises — one argument is one thing, and a member never unpacks a collection: a set held in an array is spread at the call (`s.contains(xs...)`) |
// | several arguments (add side: `concat`/`concat_first`) | operands in order, each what `+` takes (never an `int`; one symbol by code point is `push`) — mixing freely is the point |
//
// The members declare this menu: a parameter that is a piece of the receiver (`contains`' `x`, the `trim` set, the
// pad fill, `replace`'s `old` and `new`, the separators, …) is declared `runes`, which takes text, a `rune` and a
// `byte` and refuses every other type with `invalid_argument_type` naming the parameter; one that is exactly one
// symbol (the `trim` set, the pad fill, `contains_only`'s arguments, `pick`'s default) also takes text of one symbol,
// and raises `invalid_value` on text of another length. `push`, `push_first` and `insert` add elements, declared
// `rune` (a `rune`, an `int` code point, a `byte`);
// `splice`'s items are text or a symbol, `runes | rune`.
//
// Run matching is leftmost and non-overlapping; in a variadic run set where one run is a prefix of another,
// the longest wins:
//
// ```go
// u"abcd".remove("ab", "abc")     // => u"d" — the longer "abc" wins at the tie
// u"abc".contains('x', "bc")      // => true — a symbol is a run of one: a set mixes them
// ```
//
// ## Undecodable octets
//
// `runes` holds the same text `string` does, so it holds undecodable octets the same way: each becomes its
// reserved escape rune (U+DC80–U+DCFF), `is_utf8()` finds them, and `.bytes()` returns the original octets.
// See [string: Undecodable octets](kavun:type/string#undecodable-octets) for the full model.
//
// ```go
// u := bytes([0x61, 0xFF, 0x62]).runes()
// u.len()                         // => 3
// u[1].int()                      // => 56575 — the escape for 0xFF
// u.is_utf8()                     // => false
// u[1].byte()                     // => byte(255)
// u.bytes() == bytes([0x61, 0xFF, 0x62])   // => true
// ```
//
// ## Contextual defaults
//
// The text types share one default set — **whitespace ∪ NUL** — projected into each type's element domain. For
// `runes` that is NUL plus the full **Unicode White_Space class** (NBSP, ideographic space, ... included). The
// default pad fill is the space `' '`.
//
// `trim()` / `trim_start()` / `trim_end()` strip the elements of the set; `split()` separates on runs of them. Every
// other match member requires its argument; a whitespace test is spelled with
// [`rune.is_space`](kavun:type/rune/is_space), which agrees with the set except on NUL.
//
// ```go
// u"   hi \t ".trim()         // => u"hi"
// u"\u00a0x\u00a0".trim()     // => u"x" — NBSP is Unicode whitespace — in the set here, content on bytes
// u"  a b \t c ".split()      // => [u"a", u"b", u"c"]
// u" a b ".remove_if(func(r) { return r.is_space() })   // => u"ab"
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
// fz.concat("d")                  // => u"abcd" — the copying form works on a frozen receiver
// ```
//
// A view ([`slice_view`](#slice_view), a [`chunk_view`](#chunk_view) chunk) is a window of fixed position and length
// onto its source. A twin that **can** change the length raises kind `not_resizable` on a view — decided by member,
// even when this call would keep the length; a text replacement can, so `replace_in_place` and
// `replace_if_in_place` raise too. A frozen view raises `not_mutable` first. `sort_in_place`, `rsort_in_place` and
// `reverse_in_place` keep the length and write through the view into its source; `runes(v)` materializes a view:
//
// ```go
// s := runes("dcba")
// v := s.slice_view(0, 3)
// v.sort_in_place()
// s                               // => u"bcda" — through the view
// v.push_in_place('e')            // Error: not_resizable: (push_in_place) a view has a fixed length
// v.replace_in_place("b", "x")    // Error: not_resizable — by member, whatever this call would do
// runes(v).push_in_place('e')     // => u"bcde" — a new runes
// ```
//
// While its views are in use the source keeps its length: a documented contract, not checked — after a length
// change of the source its views are unspecified.
//
// The unsuffixed name is always the safe, copying form. `slice` has no twin (`slice_view` already names the
// saving); `repeat` has none (its result is n × the receiver, not the receiver reused); `map`, the `split` family,
// `separate`, `take_while` / `drop_while` and `chunk` have none (their result is not the receiver's own single value —
// in place, `drop_while` is `trim_start_if_in_place`).
//
// ## Callbacks
//
// A member that takes a function — the test forms of the match members (`keep_if`, `any`, …), `map`, `flat_map`,
// `for_each`, `reduce` — calls it in the **fewest form it accepts**, read from the callable's arity and whether it
// is variadic, never from what kind of callable it is:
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
// u"abc".count_if(func(i, c) { return i > 0 })           // => 2 — accepts two, not one
// u"abc".index_if(func(c, ...rest) { return c == 'b' }) // => 1 — accepts one: the element
// u"abcd".keep_if("bd".contains)                        // => u"bd"
// ```
//
// A callback must not change the receiver of the member calling it — no element written, added, removed or
// reordered, by any path. One that does breaks the contract: the answer is unspecified, and after an `_in_place`
// twin so is the receiver's state; nothing checks it. Side effects anywhere else are the callback's own business
// ([P-31](kavun:doc/design_principles#p-31-a-callback-leaves-its-members-receiver-alone)). An `_in_place` twin
// checks its call before its first write, so a refused call changes nothing; a raise from inside the pass (a
// callback, key or comparator that raises, elements that cannot be compared) leaves the receiver in an unspecified
// state ([P-15](kavun:doc/design_principles#p-15-non-mutating-by-default-_in_place-mutates-the-body)).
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

	// _in_place are the mutating methods; every other method, including concat/splice, is pure. Higher-order
	// methods (keep/count/all/any/for_each/find/map/reduce) are gated the same way as string's.

	Methods: runesMethods,
}

// runesEncodeMatchArg: acceptance on a symbol receiver — text content as
// SYMBOLS. rune/byte/in-range int are the element class (a byte is an octet of
// text: ASCII as itself, a high octet as its escape); string/runes/bytes are
// the run class. The int reading is the adding members' (an element store); a
// text-match parameter reads through runesMatchArg, which refuses an int.
func runesEncodeMatchArg(name string, a Value) ([]rune, bool, error) {
	switch a.Type {
	case value.String, value.Runes:
		rs, _ := a.AsRunes()
		return rs, false, nil
	case value.Bytes:
		// TOTAL: an undecodable octet decodes to its escape rather than raising
		return text.DecodeOctets((*Bytes)(a.Ptr).Elements), false, nil
	}
	enc, err := runesAppendMatchArg(nil, name, a)
	return enc, err == nil, err
}

// runesAppendMatchArg is runesEncodeMatchArg's reading appending the symbols to dst, a run copied: the add side's
// items joined into one buffer (runesAddItems), and the element class of runesEncodeMatchArg itself.
//
// PURE by contract.
func runesAppendMatchArg(dst []rune, name string, a Value) ([]rune, error) {
	switch a.Type {
	case value.Rune:
		return append(dst, rune(a.Data)), nil
	case value.Byte:
		// TOTAL: an octet of text — its symbol in ASCII, its escape above, as bytes([b]) decodes
		return append(dst, text.OctetRune(byte(a.Data))), nil
	case value.Int:
		r, ok := a.AsRune()
		if !ok {
			return nil, text.ErrIntNotSymbol(name, int64(a.Data))
		}
		return append(dst, r), nil
	case value.String:
		return text.AppendDecodedText(dst, *(*string)(a.Ptr)), nil
	case value.Runes:
		return append(dst, (*Runes)(a.Ptr).Elements...), nil
	case value.Bytes:
		// TOTAL: an undecodable octet decodes to its escape rather than raising
		return text.AppendDecodedText(dst, string((*Bytes)(a.Ptr).Elements)), nil
	}
	return nil, text.ErrNotTextContent(name, a.TypeName())
}

// runesMatchArg is runesEncodeMatchArg for a text-match parameter of a text receiver (contains, count, index,
// replace, split, the trim set, the pad fill, …): a parameter converts per type only, so text, a rune and a byte
// are read and an int is refused (codePointArgError) — not every int is a code point. The adding members (push,
// insert, splice, map's results) store an element and read an int as its code point (runesEncodeMatchArg).
//
// PURE by contract.
func runesMatchArg(name string, a Value) ([]rune, bool, error) {
	if a.Type == value.Int {
		return nil, false, codePointArgError(name, a)
	}
	return runesEncodeMatchArg(name, a)
}

// PURE by contract
func runesTypeEncodeJSON(v Value) ([]byte, error) {
	o := (*Runes)(v.Ptr)
	// same boundary as string's: JSON text is UTF-8, so an escape has no representation here
	if !text.RunesAreValid(o.Elements) {
		return nil, textJSONRefusal(v.TypeName())
	}
	return jsontext.AppendQuote(nil, text.EncodeText(o.Elements))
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

// runesTypeAppend is the Append hook: concat's reading (runesConcatItems), reported as concat / concat_in_place.
// MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append).
func runesTypeAppend(vm VM, v Value, args []Value, mutate bool) (Value, error) {
	name := "concat"
	if mutate {
		name = "concat_in_place"
	}
	return runesTypeConcat(vm, v, name, args, mutate)
}

// mutate=true: IMPURE, mutates the receiver's own backing struct in place via Set (concat_in_place()) — reuses
// spare capacity or reallocates exactly like Go's append, visible to every other live alias into this body.
// Rejects an immutable receiver (not_mutable), then a view (not_resizable — a view's length is fixed, so its
// storage is never grown into the source's next elements nor detached), before reading the arguments. Not folded by the optimizer. mutate=false: PURE,
// returns a fresh, independent runes value with the items joined (concat()) — never touches the receiver's
// backing storage, works regardless of the receiver's mutability. Both accept zero arguments as a legal no-op.
// name is the member called. See docs/purity.md.
func runesTypeConcat(vm VM, v Value, name string, args []Value, mutate bool) (Value, error) {
	o := (*Runes)(v.Ptr)
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	if mutate && o.IsView {
		return Undefined, notResizableError(name, v)
	}
	items, err := runesConcatItems(vm, name, "push", args)
	if err != nil {
		return Undefined, err
	}

	if mutate {
		if _, err := seq.AllocLen(name, int64(len(o.Elements))+int64(len(items))); err != nil {
			return Undefined, err
		}
		if err := chargeGrowth(vm, name, o.Elements, len(items), 4); err != nil {
			return Undefined, err
		}
		o.Set(append(o.Elements, items...))
		return v, nil
	}

	// Pure: build a fresh, independent slice — never touch o's own backing storage (per docs/conventions.md's
	// variadic/slice argument immutability rule).
	total, err := chargeSum(vm, name, int64(len(o.Elements))+int64(len(items)), RunesFootprint)
	if err != nil {
		return Undefined, err
	}
	res := make([]rune, 0, total)
	res = append(res, o.Elements...)
	res = append(res, items...)
	return NewRunesValue(res, false), nil
}

// PURE by contract. deep is irrelevant here: elements are raw runes, not nested Values, so there's nothing a
// shallow copy could leave shared. Kept for signature parity with the shared Copy hook.
func runesTypeCopy(vm VM, v Value, _ bool) (Value, error) {
	o := (*Runes)(v.Ptr)
	if err := Charge(vm, "copy", RunesFootprint(len(o.Elements))); err != nil {
		return Undefined, err
	}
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
	case value.String, value.Byte, value.Rune: // text, or the one-symbol text of a rune or a byte — never a number
		t, ok := other.AsString()                     // identity for String, the one-symbol text for the rest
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
func runesTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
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
				if err := Charge(vm, op.String(), RunesFootprint(len(l)+len(r))); err != nil {
					return Undefined, err
				}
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
				if err := Charge(vm, op.String(), RunesFootprint(1+len((*Runes)(v.Ptr).Elements))); err != nil {
					return Undefined, err
				}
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
			if err := Charge(vm, op.String(), RunesFootprint(total)); err != nil {
				return Undefined, err
			}
			t := make([]rune, total)
			// step by the receiver's length, never by the count (see the member form)
			for i := 0; i < total; i += sl {
				copy(t[i:], src)
			}
			return NewRunesValue(t, false), nil
		}
	}

	// + is concat's operator: it takes text or a symbol (textOperandRunes — never an int, whose operator reading
	// stays arithmetic), and the RECEIVER — the left operand — decides the result type. It works on symbols, as
	// concat does: the operand's symbols stay apart from the receiver's
	if op == tokens.Add {
		run, ok, err := textOperandRunes(other)
		if err != nil {
			return Undefined, err
		}
		if ok {
			if err := Charge(vm, op.String(), RunesFootprint(len((*Runes)(v.Ptr).Elements)+len(run))); err != nil {
				return Undefined, err
			}
			return NewRunesValue(slices.Concat((*Runes)(v.Ptr).Elements, run), false), nil
		}
	}
	// `-` is not defined on a collection: removal is the member remove. The universal operator rules come first
	// (an undefined or an error operand raises through its own hook)
	if op == tokens.Sub {
		if other.Type == value.Undefined || other.Type == value.Error {
			return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
		}
		return Undefined, collectionSubRefusal(v, other)
	}

	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// PURE by contract — x@(k1, …, kn): new runes of the kept symbols, in key order
func runesTypeGather(vm VM, _ Value, _ []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", RunesFootprint(keptCount(kept))); err != nil {
		return Undefined, err
	}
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
	c, err := runesStoreValue(r)
	if err != nil {
		return err
	}
	elems[i] = c
	return nil
}

// runeSlot is the declared type of a runes element: a store into one is a store into a `rune` slot.
var runeSlot = TypeSet{Members: []TypeMember{{IDs: TypeIDsOf(value.Rune)}}}

// runesStoreValue reads the value stored into a runes element (r[i] = x, a multi-write's parts) as a declared rune
// slot stores it (TypeSet.Store): a rune as itself; an int by value — a code point stores, anything outside the
// rune domain raises invalid_value, never wraps; a byte as its symbol; any other type — a bool too: a rune slot
// takes none — invalid_type.
//
// PURE by contract.
func runesStoreValue(r Value) (rune, error) {
	if r.Type == value.Rune {
		return rune(r.Data), nil
	}
	c, err := runeSlot.Store(r, elementStoreSite)
	if err != nil {
		return 0, err
	}
	return rune(c.Data), nil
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
		c, err := runesStoreValue(vals[i])
		if err != nil {
			return err
		}
		at[i], symbols[i] = j, c
	}
	for i, j := range at {
		elems[j] = symbols[i]
	}
	return nil
}

// PURE by contract. a[i:j] always answers an independently-owned copy; sharing is slice_view's job.
func runesTypeSlice(vm VM, v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	elems := (*Runes)(v.Ptr).Elements
	si, ei, err := ResolveSliceBounds("slice", s, e, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, "slice", RunesFootprint(ei-si)); err != nil {
		return Undefined, err
	}
	out := make([]rune, ei-si)
	copy(out, elems[si:ei])
	return NewRunesValue(out, false), nil
}

// runesPieces answers the pieces cut / cut_exact name by their ends (readCutWidths), in an array: each a new,
// mutable copy of its span of elems, as the strict slice of that span answers it.
func runesPieces(vm VM, name string, elems []rune, ends []int) (Value, error) {
	// the outer array, a body per piece, and the pieces' symbols: the span the last end closes
	size := piecesOf(len(ends), RunesHeaderSize)
	if len(ends) > 0 {
		size += 4 * int64(ends[len(ends)-1])
	}
	if err := Charge(vm, name, size); err != nil {
		return Undefined, err
	}
	pieces := make([]Value, len(ends))
	at := 0
	for i, e := range ends {
		out := make([]rune, e-at)
		copy(out, elems[at:e])
		pieces[i] = NewRunesValue(out, false)
		at = e
	}
	return NewArrayValue(pieces, false), nil
}

// PURE by contract
func runesTypeSliceStep(vm VM, v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
	elems := (*Runes)(v.Ptr).Elements
	start, end, st, err := ResolveSliceStep(s, e, step, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	n := sliceStepCount(start, end, st)
	if err := Charge(vm, "slice", RunesFootprint(n)); err != nil {
		return Undefined, err
	}
	out := make([]rune, 0, n)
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
func runesTypeIterator(vm VM, v Value) (Value, error) {
	it := NewRunesIteratorValue((*Runes)(v.Ptr).Elements)
	(*RunesIterator)(it.Ptr).src = (*Runes)(v.Ptr)
	return it, nil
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
	return conv.ParseFloat(text.EncodeText(o.Elements))
}

// PURE by contract
func runesTypeAsDecimal(v Value) (dec128.Dec128, bool) {
	o := (*Runes)(v.Ptr)
	if len(o.Elements) == 0 { // dec128 reads the empty text as zero; empty text is no number
		return dec128.Dec128{}, false
	}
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
// The match members, value form: contains / contains_only / count / keep / remove (+ _in_place).
//
// On a text receiver every accepted argument is TEXT CONTENT (runesEncodeMatchArg), matched as a run of symbols —
// a single symbol is just a run of one:
//   - text content     a run; several arguments form a set of runs
// Every member takes at least one argument (the dispatcher refuses none).
//
// contains_only asks about single symbols, so every argument must be exactly one symbol — never a run. Elsewhere a
// symbol (a rune, a byte) is a run of one, so a set mixes symbols and runs freely. A function is never a value to match: it raises at the argument, naming the test form. Runs match leftmost-longest
// and never overlap.
// ---------------------------------------------------------------------------

// runesMatch is a match member's argument list after reading; exactly one reading is set (elems for
// contains_only, runs otherwise).
type runesMatch struct {
	elems []rune   // contains_only: a set of symbols
	runs  [][]rune // contains/count/keep/remove: a set of runs
}

// runesReadMatchArgs reads a value form's arguments, declared `typ x, typ ...more` (typ the receiver's type, string
// or runes: string's keep, remove, separate and contains_only read here too); test names its test form, for the
// refusal of a function. symbols is true for contains_only, which reads each argument as exactly one symbol instead
// of a run (oneSymbol: another length raises invalid_value).
func runesReadMatchArgs(name, test, typ string, args []Value, symbols bool) (runesMatch, error) {
	if symbols {
		elems := make([]rune, 0, len(args))
		for i, a := range args {
			r, err := oneSymbol(name, seq.ArgName(i, "x", "more"), typ, test, "s", a, nil)
			if err != nil {
				return runesMatch{}, err
			}
			elems = append(elems, r)
		}
		return runesMatch{elems: elems}, nil
	}
	if err := textParams(name, typ, test, "s", args, "x", "more"); err != nil {
		return runesMatch{}, err
	}
	runs, err := textRunSet(name, args)
	if err != nil {
		return runesMatch{}, err
	}
	return runesMatch{runs: runs}, nil
}

// matches reports whether symbol r matches an element-wise reading (anything but runs).
func (m *runesMatch) matches(r rune) bool {
	return slices.Contains(m.elems, r)
}

// runesKept answers the symbols keep(...) keeps: the matches, in order (keep_in_place compacts:
// runesCompactMatches); name is the member called and test its test form, for the errors.
func runesKept(vm VM, name, test string, v Value, args []Value) ([]rune, error) {
	m, err := runesReadMatchArgs(name, test, runesTypeName, args, false)
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	if err := Charge(vm, name, RunesFootprint(len(elems))); err != nil { // the result's capacity: every symbol
		return nil, err
	}
	out := make([]rune, 0, len(elems))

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

// runesRemaining answers the symbols remove(...) leaves: everything but the matches, in order
// (remove_in_place compacts: runesCompactMatches); name is the member called and test its test form, for the
// errors.
func runesRemaining(vm VM, name, test string, v Value, args []Value) ([]rune, error) {
	m, err := runesReadMatchArgs(name, test, runesTypeName, args, false)
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	if err := Charge(vm, name, RunesFootprint(len(elems))); err != nil { // the result's capacity: every symbol
		return nil, err
	}
	out := make([]rune, 0, len(elems))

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

// runesCompactMatches is the body of keep_in_place (kept true: the matches stay) and remove_in_place (kept false:
// everything but the matches stays): runesKept's / runesRemaining's answer, compacted into the receiver's own
// storage in the same pass: a write lands only where the pass has already read. A run that shares the receiver's
// storage (the receiver itself, a view of it) is copied first, so that the writes cannot change what it matches.
func runesCompactMatches(name, test string, v Value, args []Value, kept bool) error {
	m, err := runesReadMatchArgs(name, test, runesTypeName, args, false)
	if err != nil {
		return err
	}
	o := (*Runes)(v.Ptr)
	elems := o.Elements
	for j, run := range m.runs {
		if seq.Overlaps(run, elems) {
			m.runs[j] = slices.Clone(run)
		}
	}
	w := 0
	for i := 0; i < len(elems); {
		if k := seq.RunLengthAt(elems, i, m.runs); k > 0 {
			if kept {
				w += copy(elems[w:], elems[i:i+k])
			}
			i += k
		} else {
			if !kept {
				elems[w] = elems[i]
				w++
			}
			i++
		}
	}
	o.Set(elems[:w])
	return nil
}

// runesSplitByRuns answers separate's two piles over the symbols elems: the matches of the runs (keep's answer) and
// everything else (remove's), in order, in one pass. Shared by string's and runes' separate, which charge the two
// piles — each with room for every symbol — before it.
func runesSplitByRuns(elems []rune, runs [][]rune) ([]rune, []rune) {
	in, out := make([]rune, 0, len(elems)), make([]rune, 0, len(elems))
	for i := 0; i < len(elems); {
		if k := seq.RunLengthAt(elems, i, runs); k > 0 {
			in = append(in, elems[i:i+k]...)
			i += k
		} else {
			out = append(out, elems[i])
			i++
		}
	}
	return in, out
}

// ---------------------------------------------------------------------------
// The match members, test form: keep_if / remove_if (+ _in_place) / count_if / contains_if / contains_only_if /
// index_if / index_last_if / first_if / last_if / separate_if / replace_if (+ _in_place) / trim_if, trim_start_if,
// trim_end_if (+ _in_place) / split_if / split_once_if, the quantifiers any / all / none, and the pair take_while /
// drop_while. The test is f/1(symbol) or f/2(index, symbol) (readElemCallback); anything else raises as map's
// argument does. string shares the visiting helpers over its decoded symbols; the ones whose answer is a part of
// the receiver (count_if, the index_if pair, first_if / last_if, the trim_if family, take_while / drop_while,
// separate_if, replace_if, split_if, split_once_if) it walks in place.
// ---------------------------------------------------------------------------

// runesFilteredIf answers the symbols of elems whose test result is want, in order: keep_if's (want true) and
// remove_if's (want false); name is the member called, for the errors.
func runesFilteredIf(vm VM, name string, elems []rune, args []Value, want bool) ([]rune, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	if err := Charge(vm, name, RunesFootprint(len(elems))); err != nil { // the result's capacity: every symbol
		return nil, err
	}
	out := make([]rune, 0, len(elems))
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return nil, err
		}
		if hit == want {
			out = append(out, r)
		}
	}
	return out, nil
}

// runesCompactFilteredIf is the body of keep_if_in_place (want true) and remove_if_in_place (want false):
// runesFilteredIf's answer, compacted into the receiver's own storage. The test runs on every element, in order,
// before the first write, so a test that raises leaves the receiver untouched; the pass reads the elements
// captured at entry (P-31: a test that changes the receiver leaves the result unspecified, never a panic).
func runesCompactFilteredIf(vm VM, name string, v Value, args []Value, want bool) error {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return err
	}
	o := (*Runes)(v.Ptr)
	elems := o.Elements
	var buf seq.BitsBuf
	keep := seq.MakeBits(len(elems), &buf)
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return err
		}
		if hit == want {
			keep.Set(i)
		}
	}
	o.Set(elems[:seq.Compact(elems, keep)])
	return nil
}

// runesSomeIf reports whether some symbol of elems passes the test: the body of any, contains_if and (negated)
// none.
func runesSomeIf(vm VM, name string, elems []rune, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}

// runesEveryIf reports whether every symbol of elems passes the test (true when there is none): the body of all
// and contains_only_if.
func runesEveryIf(vm VM, name string, elems []rune, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

// runesCountPassing counts the symbols of elems that pass the test: the body of count_if.
func runesCountPassing(vm VM, name string, elems []rune, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	n := int64(0)
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			n++
		}
	}
	return IntValue(n), nil
}

// runesLocateIf is the body of index_if and index_last_if over the symbols elems: the position of the first /
// last symbol passing the test; a miss raises not_found unless the trailing default is given.
func runesLocateIf(vm VM, name string, elems []rune, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	idx := -1
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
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
	return locatorAnswer(name, idx, args[1:])
}

// runesFindIf is the body of first_if and last_if over the symbols elems: the first / last symbol passing the test
// (last_if walks from the end); a miss raises unless the trailing default is given.
func runesFindIf(vm VM, name string, elems []rune, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	for k := range elems {
		i := k
		if last {
			i = len(elems) - 1 - k
		}
		hit, err := cb.Test(i, RuneValue(elems[i]))
		if err != nil {
			return Undefined, err
		}
		if hit {
			return RuneValue(elems[i]), nil
		}
	}
	return noPassResult(name, args[1:])
}

// runesPassingEnds answers the bounds [lo, hi) of the symbols elems without their leading (start) and/or trailing
// (end) run of symbols that pass the test: the body of trim_if / trim_start_if / trim_end_if (+ _in_place),
// take_while and drop_while. The test gets each symbol's position in the receiver; the trailing run is read from the
// end and stops at the leading one.
func runesPassingEnds(vm VM, name string, elems []rune, args []Value, start, end bool) (int, int, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return 0, 0, err
	}
	lo, hi := 0, len(elems)
	if start {
		for lo < hi {
			hit, err := cb.Test(lo, RuneValue(elems[lo]))
			if err != nil {
				return 0, 0, err
			}
			if !hit {
				break
			}
			lo++
		}
	}
	if end {
		for hi > lo {
			hit, err := cb.Test(hi-1, RuneValue(elems[hi-1]))
			if err != nil {
				return 0, 0, err
			}
			if !hit {
				break
			}
			hi--
		}
	}
	return lo, hi, nil
}

// runesSeparatedIf answers the two piles of separate_if over the symbols elems: the symbols that pass the test, and
// the rest, each in order, one call per symbol.
func runesSeparatedIf(vm VM, name string, elems []rune, args []Value) ([]rune, []rune, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, nil, err
	}
	if err := Charge(vm, name, 2*RunesFootprint(len(elems))); err != nil { // two piles, each with room for every symbol
		return nil, nil, err
	}
	in, out := make([]rune, 0, len(elems)), make([]rune, 0, len(elems))
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return nil, nil, err
		}
		if hit {
			in = append(in, r)
		} else {
			out = append(out, r)
		}
	}
	return in, out, nil
}

// runesReplacedIf answers the receiver with every symbol that passes the test (args[0]) replaced by new (args[1]),
// read as replace reads it (runesReadReplacement): the body of replace_if and replace_if_in_place.
func runesReplacedIf(vm VM, name string, v Value, args []Value) ([]rune, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	repl, err := runesReadReplacement(name, args[1])
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	hits, n := make([]bool, len(elems)), 0
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return nil, err
		}
		hits[i] = hit
		if hit {
			n++
		}
	}
	size, err := seq.ReplaceTotal(name, len(elems)-n, n, len(repl))
	if err != nil {
		return nil, err
	}
	if err := Charge(vm, name, RunesFootprint(size)); err != nil {
		return nil, err
	}
	out := make([]rune, 0, size)
	for i, r := range elems {
		if hits[i] {
			out = append(out, repl...)
		} else {
			out = append(out, r)
		}
	}
	return out, nil
}

// runesSplitPieces answers split_if's pieces over the symbols elems: a cut at every symbol that passes the test, the
// symbol itself dropped — n passing symbols make n+1 pieces, empty ones included.
func runesSplitPieces(vm VM, name string, elems []rune, args []Value) ([]Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	// the pieces' symbols: at most the receiver's; their array and bodies grow a piece at a time
	if err := Charge(vm, name, 4*int64(len(elems))); err != nil {
		return nil, err
	}
	var g Growth
	pieces := make([]Value, 0, 4)
	start := 0
	for i, r := range elems {
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return nil, err
		}
		if hit {
			if err := g.Grow(vm, name, piecesOf(len(pieces)+1, RunesHeaderSize)); err != nil {
				return nil, err
			}
			pieces = append(pieces, runesPiece(elems[start:i]))
			start = i + 1
		}
	}
	if err := g.Grow(vm, name, piecesOf(len(pieces)+1, RunesHeaderSize)); err != nil {
		return nil, err
	}
	return append(pieces, runesPiece(elems[start:])), nil
}

// ---------------------------------------------------------------------------
// The locators: index(x[, default]) / index_last(x[, default]) — the position of the first / last match,
// counted in symbols. The argument's type selects the reading:
//   - text content     a contiguous run (string, runes or bytes)
//   - anything else    one symbol, compared with ==; a value that is not one symbol raises
// A function raises (the test form is index_if / index_last_if). A miss raises not_found unless the trailing
// default is given. Never variadic: the second slot is the default.
// ---------------------------------------------------------------------------

// runesLocate is the body of index and index_last; name is the member called and test its test form, for the
// errors.
func runesLocate(name, test string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	if err := textParam(name, "x", runesTypeName, test, "", args[0]); err != nil {
		return Undefined, err
	}
	elems := (*Runes)(v.Ptr).Elements
	needle, dflt := args[0], args[1:]

	if needle.Type == value.String || needle.Type == value.Runes || needle.Type == value.Bytes {
		run, _, err := runesMatchArg(name, needle)
		if err != nil {
			return Undefined, err
		}
		return locatorAnswer(name, seq.IndexRun(elems, run, last), dflt)
	}

	enc, isElement, err := runesMatchArg(name, needle)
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
	return locatorAnswer(name, idx, dflt)
}

// ---------------------------------------------------------------------------
// The structural members: the trim family, the anchored pair (has_/remove_ prefix/suffix), replace, and the pads.
// Every argument is text content (runesEncodeMatchArg); none of them takes a test (the test forms are above).
//   - trim*            a set of single symbols, stripped repeat-while; no argument = whitespace ∪ NUL (text.IsBlankRune);
//                      a function raises, naming the test form (trim_if, …)
//   - *_prefix/suffix  a set of runs (a symbol a run of one); the longest anchored run wins; remove_* removes it once
//   - replace(old, new) every occurrence of the run old, leftmost and non-overlapping; an empty old matches nothing
//   - pad_*(n[, fill]) n counts symbols; the fill is exactly one symbol, the space by default
// ---------------------------------------------------------------------------

// runesTrimmed answers the receiver without its leading (start) and/or trailing (end) symbols that belong to the
// set (runesTrimSpan), in a new slice.
func runesTrimmed(vm VM, name, test string, v Value, args []Value, start, end bool) ([]rune, error) {
	elems, lo, hi, err := runesTrimSpan(name, test, v, args, start, end)
	if err != nil {
		return nil, err
	}
	return runesCloned(vm, name, elems[lo:hi])
}

// runesTrimSpan answers the receiver's elements and the bounds [lo, hi) of what remains without the leading (start)
// and/or trailing (end) symbols that belong to the set: trim's (+ _start, _end) decision, shared by the pure form
// and the _in_place twin (runesKeepSpan). The name is the member called and test its test form, for the errors
// (textSymbolSet).
func runesTrimSpan(name, test string, v Value, args []Value, start, end bool) ([]rune, int, int, error) {
	set, err := textSymbolSet(name, runesTypeName, test, args)
	if err != nil {
		return nil, 0, 0, err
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
	return elems, lo, hi, nil
}

// runesSpliceInto is the write of splice_in_place, once every argument is read: elems[start:end] replaced by items
// in the receiver's own storage when the result fits its capacity — the tail moved (copy is overlap-safe), the
// items copied in — and otherwise in one new backing array grown as append grows it. When the result fits, items
// that share the receiver's storage (a runes argument that is the receiver or a view of it) are copied first, so
// that moving the tail cannot change them; a new backing array leaves the old one intact.
func runesSpliceInto(vm VM, name string, o *Runes, start, end int, items []rune) error {
	elems := o.Elements
	n := len(elems) - (end - start) + len(items)
	if err := chargeGrowth(vm, name, elems, n-len(elems), 4); err != nil {
		return err
	}
	if n > cap(elems) {
		out := slices.Grow(elems[:start], n-start)[:n]
		copy(out[start:], items)
		copy(out[start+len(items):], elems[end:])
		o.Set(out)
		return nil
	}
	if seq.Overlaps(items, elems) { // the in-place moves below would overwrite items read from the receiver
		items = slices.Clone(items)
	}
	out := elems[:n]
	copy(out[start+len(items):], elems[end:])
	copy(out[start:], items)
	o.Set(out)
	return nil
}

// runesKeepSpan installs the span elems[lo:hi] — of the receiver's storage as a twin captured it at entry — as the
// receiver's body, in the same storage: moved down to the front when lo > 0. The cut of trim, trim_if,
// remove_prefix and remove_suffix (+ _start, _end) in place.
func runesKeepSpan(o *Runes, elems []rune, lo, hi int) {
	if lo > 0 {
		copy(elems, elems[lo:hi])
	}
	o.Set(elems[:hi-lo])
}

// runesAnchoredRun answers the length of the longest run of the argument set found at the start (or, with suffix,
// the end) of the receiver, or -1 when none is. The empty run is anchored everywhere. The name is the member
// called, for the errors.
func runesAnchoredRun(name string, v Value, args []Value, suffix bool) (int, error) {
	if err := anchoredParams(name, runesTypeName, args, suffix); err != nil {
		return 0, err
	}
	runs, err := textRunSet(name, args)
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
func runesWithoutAnchored(vm VM, name string, v Value, args []Value, suffix bool) ([]rune, error) {
	best, err := runesAnchoredRun(name, v, args, suffix)
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	switch {
	case best <= 0:
		return runesCloned(vm, name, elems)
	case suffix:
		return runesCloned(vm, name, elems[:len(elems)-best])
	default:
		return runesCloned(vm, name, elems[best:])
	}
}

// runesCloned answers a new slice holding elems, charged to the run first (name: the member called).
func runesCloned(vm VM, name string, elems []rune) ([]rune, error) {
	if err := Charge(vm, name, RunesFootprint(len(elems))); err != nil {
		return nil, err
	}
	return slices.Clone(elems), nil
}

// runesClonedValue answers new runes holding elems, charged to the run first (name: the member called).
func runesClonedValue(vm VM, name string, elems []rune) (Value, error) {
	out, err := runesCloned(vm, name, elems)
	if err != nil {
		return Undefined, err
	}
	return NewRunesValue(out, false), nil
}

// runesReplaced answers the receiver with every occurrence of the run old (args[0]) replaced by new (args[1]); each
// argument is read on its own, an element being a run of one. A function as old raises, naming the test form test;
// new is read by runesReadReplacement. The name is the member called, for the errors.
func runesReplaced(vm VM, name, test string, v Value, args []Value) ([]rune, error) {
	if err := textParam(name, "old", runesTypeName, test, "", args[0]); err != nil {
		return nil, err
	}
	old, _, err := runesMatchArg(name, args[0])
	if err != nil {
		return nil, err
	}
	repl, err := runesReadReplacement(name, args[1])
	if err != nil {
		return nil, err
	}
	elems := (*Runes)(v.Ptr).Elements
	hits := 0
	if len(old) > 0 {
		for i := 0; i+len(old) <= len(elems); {
			if slices.Equal(elems[i:i+len(old)], old) {
				hits++
				i += len(old)
			} else {
				i++
			}
		}
	}
	size, err := seq.ReplaceTotal(name, len(elems)-hits*len(old), hits, len(repl))
	if err != nil {
		return nil, err
	}
	if err := Charge(vm, name, RunesFootprint(size)); err != nil {
		return nil, err
	}
	out := make([]rune, 0, size)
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

// runesReadReplacement reads the new of replace and replace_if: text content, an element being a run of one;
// anything that is not text — an array (one value), a function — is refused (textParam).
func runesReadReplacement(name string, a Value) ([]rune, error) {
	if err := textParam(name, "new", runesTypeName, "", "", a); err != nil {
		return nil, err
	}
	repl, _, err := runesMatchArg(name, a)
	return repl, err
}

// runesPadded answers the receiver filled at the front (start) or the end up to n symbols; a width at or below the
// length leaves it unchanged. The name is the member called, for the errors.
func runesPadded(vm VM, name string, v Value, args []Value, start bool) ([]rune, error) {
	if len(args) > 2 {
		return nil, ErrArgCount
	}
	n, err := IntArg(name, "n", args[0])
	if err != nil {
		return nil, err
	}
	fill := ' '
	if len(args) == 2 {
		if fill, err = oneSymbol(name, "fill", runesTypeName, "", "", args[1], func() string { return fillRunHint }); err != nil {
			return nil, err
		}
	}
	elems := (*Runes)(v.Ptr).Elements
	if n <= int64(len(elems)) {
		return runesCloned(vm, name, elems)
	}
	width, err := seq.PadWidth(name, n)
	if err != nil {
		return nil, err
	}
	// the fill and the padded result: count-driven
	if err := Charge(vm, name, RunesFootprint(2*width)); err != nil {
		return nil, err
	}
	pad := slices.Repeat([]rune{fill}, width-len(elems))
	if start {
		return slices.Concat(pad, elems), nil
	}
	return slices.Concat(elems, pad), nil
}

// ---------------------------------------------------------------------------
// split(...seps) and split_once(sep, ...more): a separator is a run (an element being a run of one) or a set of
// runs; split's no-argument form is whitespace ∪ NUL (text.IsBlankRune). Runs match leftmost-longest and never
// overlap; an empty run matches nothing. A function raises, naming the test form: split_if(pred) /
// split_once_if(pred) split at every / the first symbol that passes.
// ---------------------------------------------------------------------------

// runesPiece is one piece of split/split_once: new runes, independent of the receiver.
func runesPiece(elems []rune) Value {
	return NewRunesValue(slices.Clone(elems), false)
}

// runesReadSeparators reads the separators of split / split_once, bound to params (split's `seps`, split_once's
// `sep`, `more`): the text parameters checked in order — a function names the test form test —, then a set of runs,
// a symbol being a run of one (textRunSet).
func runesReadSeparators(name, test string, args []Value, params ...string) ([][]rune, error) {
	if err := textParams(name, runesTypeName, test, "s", args, params...); err != nil {
		return nil, err
	}
	return textRunSet(name, args)
}

// runesFindSeparator answers where split_once cuts the symbols elems: the first position where a run of the set
// matches and the length of the longest run there, or -1 on a miss. Shared by string's and runes' split_once.
func runesFindSeparator(elems []rune, runs [][]rune) (int, int) {
	for i := range elems {
		if k := seq.RunLengthAt(elems, i, runs); k > 0 {
			return i, k
		}
	}
	return -1, 0
}

// runesSplitOnceAnswer is split_once's / split_once_if's answer over the symbols elems cut at [at, at+n): always
// three parts — head, separator, tail, each new runes —, and on a miss (at < 0) the receiver whole, then undefined
// twice.
func runesSplitOnceAnswer(vm VM, name string, elems []rune, at, n int) (Value, error) {
	// the triple, a body per piece, and the receiver's symbols between them
	if err := Charge(vm, name, piecesOf(3, RunesHeaderSize)+4*int64(len(elems))); err != nil {
		return Undefined, err
	}
	if at < 0 {
		return NewArrayValue([]Value{runesPiece(elems), Undefined, Undefined}, false), nil
	}
	return NewArrayValue([]Value{runesPiece(elems[:at]), runesPiece(elems[at : at+n]), runesPiece(elems[at+n:])}, false), nil
}

// ---------------------------------------------------------------------------
// The callback members: for_each, map, flat_map, reduce. A per-element callback is f/1(symbol) or
// f/2(index, symbol); reduce's is f/2(acc, symbol) or f/3(acc, index, symbol).
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// The add and edit members: chunk, slice_view, splice, insert, concat, concat_first, push, push_first (slice is
// the Slice hook's member spelling). concat/concat_first take what + takes — text or a symbol, joined in argument
// order; splice's inserts are text content (a run, or a symbol — an int code point included); push/push_first/
// insert take exactly one symbol per argument. An array argument raises everywhere: the caller spreads it.
// ---------------------------------------------------------------------------

// runesConcatItems reads concat/concat_first's operands: each is what the + operator accepts (textConcatParams),
// joined in argument order — x.concat("ab", 'c') is x + "ab" + 'c'. push is the element verb a refusal names.
func runesConcatItems(vm VM, name, push string, args []Value) ([]rune, error) {
	if err := textConcatParams(name, runesTypeName, push, args); err != nil {
		return nil, err
	}
	return runesAddItems(vm, nil, name, args)
}

// runesAddItems reads text content in argument order (concat's operands once checked, splice's inserts): a run
// joins its symbols, a symbol — a rune, a byte, an int code point — is one.
// The symbols are appended to dst (the caller's buffer: the result itself, a twin's stack array, or nil for a fresh
// slice), grown once for them up front (runesItemsLen). Their symbols are charged first (bound: runesItemsLen — a
// spread of one shared text makes them far more than the run holds), held to seq.MaxSequenceLen; the caller charges
// the rest of its result.
func runesAddItems(vm VM, dst []rune, name string, args []Value) ([]rune, error) {
	n, err := chargeSum(vm, name, int64(runesItemsLen(args)), RunesFootprint)
	if err != nil {
		return nil, err
	}
	dst = slices.Grow(dst, n)
	for _, a := range args {
		var err error
		if dst, err = runesAppendMatchArg(dst, name, a); err != nil {
			return nil, err
		}
	}
	return dst, nil
}

// runesItemsLen answers the room runesAddItems's symbols of args take, read without decoding them: exact for
// symbols and runes runs, a text run's octet count otherwise (never fewer than its symbols).
func runesItemsLen(args []Value) int {
	n := 0
	for _, a := range args {
		switch a.Type {
		case value.Runes:
			n += len((*Runes)(a.Ptr).Elements)
		case value.String:
			n += len(*(*string)(a.Ptr))
		case value.Bytes:
			n += len((*Bytes)(a.Ptr).Elements)
		default:
			n++
		}
	}
	return n
}

// runesDeduped answers the elements with each run of equal neighbors collapsed to one.
func runesDeduped(vm VM, name string, elems []rune) ([]rune, error) {
	if err := Charge(vm, name, RunesFootprint(len(elems))); err != nil { // the result's capacity: every symbol
		return nil, err
	}
	out := make([]rune, 0, len(elems))
	for i, e := range elems {
		if i == 0 || e != elems[i-1] {
			out = append(out, e)
		}
	}
	return out, nil
}

// runesCompactDeduped is the body of dedup_in_place: runesDeduped's answer, compacted into elems, the receiver's
// own storage; it answers the new length. The element last kept equals the original previous one.
func runesCompactDeduped(elems []rune) int {
	w := 0
	for i, e := range elems {
		if i == 0 || e != elems[w-1] {
			elems[w] = e
			w++
		}
	}
	return w
}

// runesUniqueElements answers the elements without repeats, each kept at its first occurrence.
func runesUniqueElements(vm VM, name string, elems []rune) ([]rune, error) {
	// the result's capacity; seen is the pass's own, bounded by the symbols held
	if err := Charge(vm, name, RunesFootprint(len(elems))); err != nil {
		return nil, err
	}
	out := make([]rune, 0, len(elems))
	seen := make(map[rune]struct{}, len(elems))
	for _, e := range elems {
		if _, ok := seen[e]; !ok {
			seen[e] = struct{}{}
			out = append(out, e)
		}
	}
	return out, nil
}

// runesCompactUnique is the body of unique_in_place: runesUniqueElements' answer, compacted into elems, the
// receiver's own storage; it answers the new length.
func runesCompactUnique(elems []rune) int {
	w := 0
	seen := make(map[rune]struct{}, len(elems))
	for _, e := range elems {
		if _, ok := seen[e]; !ok {
			seen[e] = struct{}{}
			elems[w] = e
			w++
		}
	}
	return w
}

// runesTypeContains is the `in` operator: every accepted operand is text content encoded into the
// receiver's representation and matched as a run — text, a rune or a byte; an int is no text (not every int is a
// code point), so it raises; a function raises.
func runesTypeContains(_ VM, v Value, e Value) (bool, error) {
	if IsFunctionValue(e) {
		return false, inTestRefusal(true)
	}
	if e.Type == value.Array {
		return false, seq.ErrArrayArgument("in", textArgKind, "s.contains")
	}
	if e.Type == value.Int {
		return false, intInTextError()
	}
	if e.Type == value.Enum {
		return false, enumInTextError(textArgKind, e)
	}
	run, _, err := runesEncodeMatchArg("in", e)
	if err != nil {
		return false, err
	}
	// symbol by symbol, as contains reads it: an escape is one symbol, never the octets inside another
	return len(run) == 0 || seq.IndexRun((*Runes)(v.Ptr).Elements, run, false) >= 0, nil
}
