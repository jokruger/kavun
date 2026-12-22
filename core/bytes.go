package core

import (
	"bytes"
	"encoding/base64"
	"encoding/gob"
	"fmt"
	"slices"
	"strings"
	"unsafe"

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
	bytesTypeName          = value.BytesName
	immutableBytesTypeName = "immutable-bytes"
)

// Bytes is a bytes value's body: its octets.
type Bytes struct {
	Elements []byte
	// backing is a view's source storage, whole — what the view keeps alive, which the memory walk counts
	// (core/held.go); nil for a body that is no view.
	backing *[]byte
	mark    heldMark // the memory walk's visit mark (core/held.go)
	// IsView reports whether Elements shares backing storage with another value. Only the _view members
	// (slice_view, chunk_view) set it; every other constructor answers an independently-owned body.
	IsView bool
	// viewed reports that a view of this body's storage was made (markViewed): the memory walk then counts the
	// storage once by address, whichever of the body and its views it reaches first (core/held.go).
	viewed bool
}

// Set replaces the elements — how every _in_place member writes its result back.
func (o *Bytes) Set(elements []byte) {
	o.Elements = elements
}

func NewStaticBytesValue(b *Bytes) Value {
	return Value{Type: value.Bytes, Immutable: true, Ptr: unsafe.Pointer(b)}
}

func NewBytesValue(b []byte, immutable bool) Value {
	o := &Bytes{}
	o.Set(b)
	return Value{Type: value.Bytes, Immutable: immutable, Ptr: unsafe.Pointer(o)}
}

// Raw octets — binary data that can also be treated as ASCII-range text.
//
// ## Overview
//
// `bytes` is the low-level member of the text family: a mutable sequence of **octets** with no symbol
// interpretation. The element is the [`byte`](kavun:type/byte).
//
// | type | representation | mutability | indexing |
// | --- | --- | --- | --- |
// | `bytes` | raw octets, no symbol interpretation | **mutable** | O(1) by octet |
// | `string` | Unicode text in compact UTF-8 | immutable | O(n) by symbol — see [string](kavun:type/string) |
// | `runes` | Unicode text as a symbol array | mutable | O(1) by symbol — see [runes](kavun:type/runes) |
//
// The line between `bytes` and the symbol types is **encoding**. Members that need symbol classes — `upper`,
// `lower`, `case_fold`, the casing family — do not exist on `bytes`: interpreting an octet as a cased letter
// means assuming an encoding.
//
// ```go
// bytes("héllo").len()                // => 6 — octets — é is two
// bytes("héllo").upper()              // Error: invalid_method: type bytes has no method upper
// bytes("héllo").string().upper()     // => "HÉLLO" — decode, then the symbol work
// ```
//
// The edge members `first([d])`, `last([d])`, `min([d])` and `max([d])` take the optional trailing default; an
// empty receiver has no answer to give, so without one they raise `not_found`. No `sum`/`avg` — see the
// exclusions.
//
// ```go
// bytes("bca").first()        // => byte(98)
// bytes("bca").min()          // => byte(97)
// bytes("").first(b'?')       // => byte(63)
// bytes("").first()           // Error: not_found: (first) empty sequence
// bytes("ab").first(len)      // Error: invalid_argument_type — the default is a value, never a function
// ```
//
// A function given as the default raises at the argument, on a non-empty `bytes` too: a test is
// [`first_if`](#first_if) / [`last_if`](#last_if); to compare by a function, `xs.array().min_by(fn)`.
//
// Decoding is total too: `bytes` → `string`/`runes` never raises — an octet that is not part of valid UTF-8 rides
// through as its escape rune (U+DC80–U+DCFF) and converts back to the same octet.
//
// There is no `.int()`/`.float()`/`.decimal()`/`.bool()`/`.time()` on `bytes` — octets are not text until
// decoded. Parse through the decode: `bytes("42").string().int()` → `42`. There are no `.dict()`/`.record()`
// conversions either (octets are never key/value entries), and no `.byte()` (`bytes([65])` is a sequence;
// its element is `b[0]`).
//
// ## Literals and construction
//
// The literal form is `b"..."`, with the same escapes as `string` literals plus raw octet escapes:
//
// ```go
// b"ab"               // => bytes([97, 98])
// b"\x00\xff"         // => bytes([0, 255])
// ```
//
// **`bytes` is a mutable sequence — but a literal is an immutable constant.**:
// the *type* is writable, and `b"..."` is a compile-time constant of that type. Its content
// is fixed in the source, so the compiler stores it once in the bytecode's static pool and every evaluation
// loads that one shared value; `bytes` is most often constant text or a fixed byte pattern — a magic prefix,
// a separator, a key — which is what the short `b"..."` form is for. When you want a buffer, you construct one:
//
// ```go
// type_name(b"ab")            // => "immutable-bytes"
// l := b"abc"
// l[0] = b'X'                 // Error: not_assignable: type immutable-bytes does not support assignment ...
//
// m := bytes(b"abc")          // a constructor always builds a new, writable body
// m[0] = b'X'
// m                           // => bytes([88, 98, 99]) — the literal is untouched
// m = b"abc".copy()           // the same thing, spelled as a copy
// m = bytes("abc")            // or build it from a string
// ```
//
// `bytes(...)` is both the conversion (one argument) and the count constructor (two arguments): `bytes(x, n)` is
// `bytes(x)` repeated `n` times, so `bytes(b'\x00', n)` is the preallocation spelling:
//
// ```go
// bytes("héllo")          // => bytes([104, 195, 169, 108, 108, 111]) — UTF-8 octets of the text
// bytes([104, 105])       // => bytes([104, 105]) — an array of in-range ints or bytes, element-wise
// bytes([b'h', b'i'])     // => bytes([104, 105])
// bytes([300])            // Error: conversion — not an octet: the conversion refuses it, as byte(300)
// bytes(b'\x07')          // => bytes([7]) — a byte is one octet — any octet
// bytes('8')              // => bytes([56]) — a rune contributes its UTF-8 octets — not the digit 8
// bytes(5)                // Error: conversion: cannot convert int to bytes: no conversion exists
// bytes("ab", 2)          // => bytes([97, 98, 97, 98]) — the count form: bytes(x).repeat(n)
// bytes(b'\x00', 3)       // => bytes([0, 0, 0]) — the preallocation: n explicit fill octets
// ```
//
// Encoding is total — every text-ish value has UTF-8 octets — so `string`/`runes` → `bytes` never fails.
// Non-text scalars have no direct octet reading: `(3).bytes()` does not exist — go through the text,
// `(3).string().bytes()`.
//
// ## Indexing and slicing
//
// All positions are octet positions, each an int position converted per type only (an `int`, a `byte`, a `bool` as
// 0 / 1); text, a `float`, a `decimal` and any other type raise `invalid_index_type`, whatever their value.
// Negative indices count from the end. A slice is strict: a bound outside `-len … len`, or bounds against the step's
// direction, raise `index_out_of_bounds`; a `?` on a bound makes it soft — clamped, and reversed bounds answer the
// empty slice. Slicing can split a multi-octet symbol — `bytes` does not know or care:
//
// ```go
// bytes("héllo")[1]           // => byte(195) — the first octet of é
// bytes("abc")[1:]            // => bytes([98, 99])
// bytes("abc")[1.0:]          // Error: invalid_index_type — a float is no position, whole or not
// bytes("abc")[1:9]           // Error: index_out_of_bounds
// bytes("abc")[:?9]           // => bytes([97, 98, 99])
// bytes("abc")[true]          // => byte(98) — a bool is the position 0 / 1
// bytes("abc")['1']           // Error: invalid_index_type
// bytes("abc")[-1]            // => byte(99)
// bytes("abc")[?3]            // => undefined — the soft read answers a miss with undefined
// bytes("héllo").slice(0, 3)  // => bytes([104, 195, 169])
// ```
//
// A key list `m[i, j, …]` answers an **array** of the bytes at the keys, each read as `m[i]`; an `array` or a
// `range` key is a list of positions (`m[0..2]` is `m[0, 1]`, the slice is `m[0:2]`), and `?` marks a key soft, or
// every key of a list. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2):
//
// ```go
// bytes("abc")[0, 2]          // => [byte(97), byte(99)]
// bytes("abc")[1..3]          // => [byte(98), byte(99)]
// bytes("abc")[?[0, 9]]       // => [byte(97), undefined]
// bytes("abc")[0, 9]          // Error: index_out_of_bounds
// ```
//
// Element writes (`m[i] = b'x'`) mutate the shared body and are visible through every alias; on a frozen or
// literal value they raise. A multi-write `m[i, j] = v` writes the positions of `v` (exactly one per key), each read as
// `m[i] = x` reads a byte, every key and value checked before the first write
// ([language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v)):
//
// ```go
// m := bytes("abc")
// m[0, 2] = "zx"
// m                       // => bytes([122, 98, 120])
// m[0, 1] = [65, 256]     // Error: invalid_value — 256 is out of the byte range
// m                       // => bytes([122, 98, 120]) — untouched
// ```
//
// ## Operators
//
// | operator | meaning |
// | --- | --- |
// | `+` | exactly `concat(x)`: concatenation; the **receiver** (left operand) decides the result type |
// | `-` | **not defined** — raises `invalid_binary_operator` whatever the operand (an `undefined` operand raises with its own guidance); removal is [`remove`](#remove) |
// | `*` | `repeat(n)`: the right operand is a **count**, not content — an `int`, a `byte`, or a `bool` (0 / 1); a negative count raises `invalid_value`; text, a `float`, a `decimal` (whatever their value) and any other type raise `invalid_binary_operator`. No reflected direction — `n * b` raises |
// | `==` `!=` | content-based, octet by octet — equal across `string`/`runes`/`bytes` by text content, and to a `rune` or a `byte` by its one-symbol text; never equal to a number or a `bool` (`b == 5` is `false` for an untyped `b` holding `bytes("5")`; `bytes("5") == 5` is a compile error where both types are known) |
// | `<` `<=` `>` `>=` | content-based, octet by octet, across `string`/`runes`/`bytes` |
// | `in` | membership: `x in b` is `contains(x)` narrowed to one operand — text or a symbol, matched as the run of its octets (a `rune` its UTF-8 octets); an `int` and a `bool` are no text and raise (`byte(n) in b` tests the octet n), as any other unacceptable operand does — never a silent `false` |
// | `b[i]` | the octet at position `i`, as a `byte` (an `int`, a `byte` or a `bool`, negative counting from the end; text, a `float` or a `decimal` raises `invalid_index_type`); a position outside raises `index_out_of_bounds`; [`get`](#get) is its member twin |
// | `b[?i]` | the soft read: a position outside answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) |
// | `b[i, j, …]`, `b[i,]` | the key list (one key and a comma: a key list of one): an **array** of the octets, each read as `b[i]`; an `array` or a `range` key is a list of positions; `b.get([i, j])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) |
// | `b@(i, j, …)` | the subset access: new **bytes** of the octets at the keys, in key order — the key list of `b[…]`, a soft miss left out; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) |
// | `b[i:j]` | new **bytes** from `i` up to `j`, as [`slice`](#slice) reads them; a bound outside `-len … len` raises `index_out_of_bounds`. See [language § Slices](kavun:doc/language#slices) |
// | `b[?i:?j]` | the slice with soft bounds: a `?` bound out of range is clamped, and reversed bounds answer an empty value |
// | `b[i] = x` | replaces the octet at `i`, a position that must exist (`index_out_of_bounds`); `x` is stored as into a declared `byte`: a `byte`, an `int` or a `bool` (0 / 1) by value — out of `[0, 255]` raises `invalid_value`, never wraps — or an ASCII rune or an octet escape (another rune raises `invalid_value`); any other type raises `invalid_type`; a frozen value raises `not_assignable` |
// | `b[i, j, …] = x` | the multi-write: `x` must have positions, one per key, each written as `b[i] = x` writes it, all or nothing. See [language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v) |
//
// Operand acceptance — every accepted operand is text content, encoded into octets. Encoding is total, so
// `bytes` accepts every text-ish operand unconditionally:
//
// | right operand | reading |
// | --- | --- |
// | `bytes` | its octets, verbatim |
// | `string` / `runes` | its UTF-8 octets |
// | `rune` | its 1–4 UTF-8 octets |
// | `byte` | that octet |
// | `int` | **raises** — arithmetic keeps the numeric reading of `+`, and `concat` refuses it too; the element member `push` takes an in-range int |
// | `bool` / `float` / `decimal` | raises — ambiguous as text |
// | `int` / `byte` / `bool` (`*` only) | a repeat **count**, as `b.repeat(n)` counts, a negative count raising `invalid_value`; text, a `float` or a `decimal` raises `invalid_binary_operator`; there is no reflected `n * b` |
// | `array` / `range` / `dict` / callables | raises — the text types accept only text content |
//
// ```go
// bytes("ab") + "cd"          // => bytes([97, 98, 99, 100]) — bytes receiver → bytes
// bytes("ab") + u"cd"         // => bytes([97, 98, 99, 100])
// bytes("ab") + 'é'           // => bytes([97, 98, 195, 169]) — a rune contributes its UTF-8 octets
// bytes("ab") + b'\xff'       // => bytes([97, 98, 255]) — any octet — no ASCII limit on this side
// bytes("ab") + 98            // Error: invalid_binary_operator: bytes + int
// bytes("ab").push(98)        // => bytes([97, 98, 98]) — one octet by value is the element member
// bytes("ab") + [1]           // Error: invalid_binary_operator: bytes + array
// "ab" + bytes("cd")          // => "abcd" — string receiver → decodes the bytes
// "ab" + bytes([255])         // => "ab\xff" — the octet is carried through as its escape
// b'a' + bytes("bc")          // => bytes([97, 98, 99]) — a scalar on the left takes the sequence's type
//
// bytes("abcabc") - "bc"      // Error: invalid_binary_operator: bytes - string — hint: - is not defined on a collection: use remove
// bytes("abcabc").remove("bc")    // => bytes([97, 97]) — every occurrence
//
// bytes("ab") * 3             // => bytes([97, 98, 97, 98, 97, 98]) — the count form of repeat
// b"ab" * 2                   // => bytes([97, 98, 97, 98]) — a literal answers a new, mutable value
// 3 * bytes("ab")             // Error: invalid_binary_operator: int * bytes   (no reflected direction)
// bytes("ab") * b'\x02'       // => bytes([97, 98, 97, 98]) — the operand is a count: an int, a byte, a bool
// bytes("ab") * "2"           // Error: invalid_binary_operator: bytes * string — text is no count
// bytes("ab") * 'c'           // Error: invalid_binary_operator: bytes * rune   (the operand is a count, not content)
//
// bytes("ab") == "ab"         // => true
// bytes("ab") == u"ab"        // => true
// bytes("ab") < bytes("b")    // => true
//
// b'a' in bytes("ab")         // => true — element
// "bc" in bytes("abc")        // => true — run of octets
// 'é' in bytes("héllo")       // => true — the rune's 2-octet run
// 97 in bytes("abc")          // Error: invalid_argument_type — an int is no text — hint: convert the octet: byte(n) in s
// byte(97) in bytes("abc")    // => true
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
// | absent | `trim` and `split` only: ASCII whitespace ∪ NUL, the [contextual default](#contextual-defaults); every other member requires its argument |
// | function | raises on the value forms (`contains`, `count`, `index`, `keep`, `remove`, `separate`, the `trim` set, `replace`'s `old`, `split`, `split_once`, …), naming the test form (`contains_if`, `count_if`, `index_if`, `keep_if`, `remove_if`, `separate_if`, `trim_if`, `replace_if`, `split_if`, `split_once_if`, …) that takes it — a test gets the octet, or `(index, octet)` when it does not accept one argument ([callbacks](#callbacks)) |
// | `string` / `runes` / `bytes` | a **run** — a contiguous octet subsequence (text contributes its UTF-8 octets) |
// | `byte` / `rune` | a run of its octets: a byte one octet, a rune its 1–4 UTF-8 octets (an escape its one octet) — so a byte, and a rune of one octet, is a run of one |
// | `int` / `bool` | raises on the match side and in `concat` / `+` — no text (`byte(n)` is the octet); one **element** in the element slots: `push`, `insert`, `splice`'s items (an `int` in `0`–`255`, a `bool` as `0` / `1`) |
// | several arguments (match side) | a **set** — "∈ the set"; octets and pieces mix freely |
// | `array` (match side) | raises — one argument is one thing, and a member never unpacks a collection: a set held in an array is spread at the call (`s.contains(xs...)`) |
// | several arguments (add side: `concat`/`concat_first`) | operands in order, each what `+` takes (never an `int`; one octet by value is `push`) — mixing freely is the point |
//
// A multi-octet rune is still fine wherever a **run** is accepted (`concat`, `contains`, `replace`, ...) — it
// reads as its 1–4 octets; only the strictly one-octet slots (`push`, `insert` items, the `trim` set,
// `contains_only`'s arguments, pad fills, `pick`'s default, `map` results) refuse it.
//
// Run matching is leftmost and non-overlapping; in a variadic run set, the longest wins at a tie.
//
// ## Decoding is total
//
// `bytes` has nothing to validate as bytes — every octet is a valid octet; [`is_utf8()`](#is_utf8) asks
// whether they are well-formed UTF-8, that is, whether decoding them gives real symbols only. Decoding *out* of
// it never fails either: an octet that is not a symbol becomes its reserved escape in the text, and converting
// back returns the same octet.
//
// ```go
// b := bytes([0x61, 0xFF, 0x62])
// b.string().bytes() == b         // => true
// b.runes().bytes() == b          // => true
// b.is_ascii()                    // => false
// b.is_utf8()                     // => false — 0xFF decodes to an escape, not a symbol
// ```
//
// See [string: Undecodable octets](kavun:type/string#undecodable-octets) for the model, and note the one boundary that
// is **not** total: `json.encode` on text holding escapes raises, while `json.encode(b)` on the bytes
// themselves is always fine (base64).
//
// ## Contextual defaults
//
// The text types share one default set — **whitespace ∪ NUL** — projected into each type's element domain. For
// `bytes` that is NUL plus **ASCII whitespace**: the fixed octet set
// `{0x00, ' ', '\t', '\n', '\r', '\v', '\f'}` — all the whitespace a single octet can express. Deciding
// anything wider would require decoding, which octets never get: an NBSP's octets (`0xC2 0xA0`) are
// **content** here, not in the set. The default pad fill is the space octet.
//
// `trim()` / `trim_start()` / `trim_end()` strip the octets of the set; `split()` separates on runs of them. Every other
// match member requires its argument; a whitespace test is spelled with [`byte.is_space`](kavun:type/byte/is_space),
// which agrees with the set except on NUL.
//
// ```go
// bytes("  hi \t ").trim()            // => bytes([104, 105])
// bytes([0, 104, 0]).trim()           // => bytes([104]) — NUL is in the set
// bytes("\u00a0x\u00a0").trim()       // => bytes([194, 160, 120, 194, 160]) — NBSP octets are content
// bytes("  a b \t c ").split()        // => [bytes([97]), bytes([98]), bytes([99])]
// bytes(" a b ").remove_if(func(b) { return b.is_space() })   // => bytes([97, 98])
// bytes("42").pad_start(5)            // => bytes([32, 32, 32, 52, 50]) — default fill = the space octet
// ```
//
// ## In-place twins
//
// `bytes` is a mutable-body type, so every eligible transform has an `_in_place` twin that mutates the shared
// body (visible through every alias), **returns the receiver**, and raises kind `not_mutable` on a frozen
// receiver:
//
// ```go
// t := bytes("  hi  ")
// alias := t
// t.trim_in_place()               // => bytes([104, 105]) — returns the receiver
// // alias is now bytes([104, 105]) too
//
// fz := bytes("abc").freeze()
// fz.push_in_place(b'x')          // Error: not_mutable: (push_in_place) type immutable-bytes is immutable
// fz.concat(b'd')                 // => bytes([97, 98, 99, 100]) — the copying form works on a frozen receiver
// ```
//
// A view ([`slice_view`](#slice_view), a [`chunk_view`](#chunk_view) chunk) is a window of fixed position and length
// onto its source. A twin that **can** change the length raises kind `not_resizable` on a view — decided by member,
// even when this call would keep the length; a text replacement can, so `replace_in_place` and
// `replace_if_in_place` raise too. A frozen view raises `not_mutable` first. `sort_in_place`, `rsort_in_place` and
// `reverse_in_place` keep the length and write through the view into its source; `bytes(v)` materializes a view:
//
// ```go
// s := bytes("dcba")
// v := s.slice_view(0, 3)
// v.sort_in_place()
// s                               // => bytes([98, 99, 100, 97]) — through the view
// v.push_in_place(b'e')           // Error: not_resizable: (push_in_place) a view has a fixed length
// v.replace_in_place("b", "x")    // Error: not_resizable — by member, whatever this call would do
// bytes(v).push_in_place(b'e')    // => bytes([98, 99, 100, 101]) — a new bytes
// ```
//
// While its views are in use the source keeps its length: a documented contract, not checked — after a length
// change of the source its views are unspecified.
//
// The unsuffixed name is always the safe, copying form. `slice` has no twin (`slice_view` names the saving);
// `repeat` has none (its result is n × the receiver); `map`, the `split` family, `separate`, `take_while` /
// `drop_while` and `chunk` have none (in place, `drop_while` is `trim_start_if_in_place`).
//
// ## Exclusions
//
// - **`upper` / `lower` / `case_fold` / `title_case` and the identifier casings** — symbol classes and case
// mappings assume an encoding, which octets never get; decode first: `.string().upper()`.
// - **`sum` / `avg`** — elements are octets, not numbers; the checksum spelling is
// `b.reduce(0, func(acc, x) { return acc + x.int() })`.
// - **`join`** — the collection-as-receiver render lives on `array`/`range`; spell it
// `b.array().join(",")` if you want an octet listing.
// - **Scalar conversions (`.int()`, `.float()`, `.decimal()`, `.bool()`, `.time()`)** — octets are not text
// until decoded; `string` is the gateway: `.string().int()`.
// - **`.dict()` / `.record()`** — octets are never key/value entries.
// - **`.byte()`** — wrapping/unwrapping is not conversion; the element access is `b[0]`.
// - **`fields`** — no-arg `split()` *is* the whitespace splitter.
// - **`copy_shallow` / `freeze_shallow`** — elements are scalars; there is no second level to stop at.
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
// bytes("abc").count_if(func(i, c) { return i > 0 })            // => 2 — accepts two, not one
// bytes("abc").index_if(func(c, ...rest) { return c == 'b' })  // => 1 — accepts one: the element
// bytes("abcd").keep_if("bd".contains)                         // => bytes([98, 100])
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
// Bytes destructure by position: a plain target binds a `byte`, a rest target bytes (see [language.md §
// Destructuring assignment](kavun:doc/language#destructuring-assignment)). A fixed binary layout is cut into its
// fields first — [`cut`](kavun:type/bytes/cut) keeps the payload as the last piece:
//
// ```go
// k, v, ...payload := b"KV\x02data"
// k                               // => byte(75)
// payload                         // => bytes([2, 100, 97, 116, 97])
// data := b"KV\x02data"
// magic, ver, body := data.cut(2, 1)
// magic                           // => bytes([75, 86])
// ver                             // => bytes([2])
// body                            // => bytes([100, 97, 116, 97])
// ```
//
//kavun:type bytes

var TypeBytes = ValueTypeDescr{
	Name:                MutabilityNameHook(bytesTypeName, immutableBytesTypeName),                     // PURE by contract
	String:              bytesTypeString,                                                               // PURE by contract
	Format:              bytesTypeFormat,                                                               // PURE by contract
	Interface:           func(v Value) any { return (*Bytes)(v.Ptr).Elements },                         // PURE by contract
	EncodeJSON:          bytesTypeEncodeJSON,                                                           // PURE by contract
	EncodeBinary:        bytesTypeEncodeBinary,                                                         // PURE by contract
	DecodeBinary:        bytesTypeDecodeBinary,                                                         // IMPURE by contract (mutates target)
	IsTrue:              func(v Value) (bool, error) { return len((*Bytes)(v.Ptr).Elements) > 0, nil }, // PURE by contract
	IsIterable:          ConstHook(true),                                                               // PURE by contract
	Iterator:            bytesTypeIterator,                                                             // PURE by contract (constructs fresh iterator)
	Equal:               bytesTypeEqual,                                                                // PURE by contract
	BinaryOp:            bytesTypeBinaryOp,                                                             // PURE by contract
	Copy:                bytesTypeCopy,                                                                 // PURE by contract
	Len:                 func(v Value) int64 { return int64(len((*Bytes)(v.Ptr).Elements)) },           // PURE by contract
	AccessIndex:         bytesTypeAccessIndex,                                                          // PURE by contract
	Gather:              bytesTypeGather,                                                               // PURE by contract
	Positional:          true,
	AccessNamedProperty: PropertyByLookup,                                                                       // PURE by contract
	AssignIndex:         bytesTypeAssignIndex,                                                                   // IMPURE by contract
	AssignIndexMany:     bytesTypeAssignIndexMany,                                                               // IMPURE by contract
	Append:              bytesTypeAppend,                                                                        // MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append)
	Contains:            bytesTypeContains,                                                                      // PURE by contract
	Slice:               bytesTypeSlice,                                                                         // PURE by contract
	SliceStep:           bytesTypeSliceStep,                                                                     // PURE by contract
	AsBool:              func(v Value) (bool, bool) { return conv.ParseBool(string((*Bytes)(v.Ptr).Elements)) }, // PURE by contract
	AsString:            func(v Value) (string, bool) { return string((*Bytes)(v.Ptr).Elements), true },         // PURE by contract
	AsBytes:             func(v Value) ([]byte, bool) { return (*Bytes)(v.Ptr).Elements, true },                 // PURE by contract
	AsArray:             bytesTypeAsArray,                                                                       // PURE by contract

	// _in_place are the mutating methods; every other method, including concat/splice, is pure. Higher-order
	// methods (keep/count/all/any/for_each/find/map/reduce) are gated the same way as string's.

	Methods: bytesMethods,
}

func bytesTypeEncodeJSON(v Value) ([]byte, error) {
	o := (*Bytes)(v.Ptr)
	b := make([]byte, 0, 2+base64.StdEncoding.EncodedLen(len(o.Elements)))
	b = append(b, '"')
	encodedLen := base64.StdEncoding.EncodedLen(len(o.Elements))
	dst := make([]byte, encodedLen)
	base64.StdEncoding.Encode(dst, o.Elements)
	b = append(b, dst...)
	b = append(b, '"')
	return b, nil
}

func bytesTypeEncodeBinary(v Value) ([]byte, error) {
	o := (*Bytes)(v.Ptr)
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(o.Elements); err != nil {
		return nil, fmt.Errorf("bytes: %w", err)
	}
	return buf.Bytes(), nil
}

func bytesTypeDecodeBinary(v *Value, data []byte) error {
	buf := bytes.NewBuffer(data)
	dec := gob.NewDecoder(buf)
	var value []byte
	if err := dec.Decode(&value); err != nil {
		return fmt.Errorf("bytes: %w", err)
	}
	if value == nil {
		value = []byte{}
	}
	*v = NewBytesValue(value, v.Immutable)
	return nil
}

func bytesTypeString(v Value) string {
	o := (*Bytes)(v.Ptr)
	es := make([]string, len(o.Elements))
	for i, b := range o.Elements {
		es[i] = fmt.Sprintf("%d", b)
	}
	return fmt.Sprintf("bytes([%s])", strings.Join(es, ", "))
}

func bytesTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return bytesTypeString(v), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
	}
	o := (*Bytes)(v.Ptr)
	return format.FormatStringLike(bytesTypeName, sp, string(o.Elements), true)
}

// bytesTypeAppend is the Append hook: concat's reading (bytesTypeConcat), reported as concat / concat_in_place.
// MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append).
func bytesTypeAppend(vm VM, v Value, args []Value, mutate bool) (Value, error) {
	name := "concat"
	if mutate {
		name = "concat_in_place"
	}
	return bytesTypeConcat(vm, v, name, args, mutate)
}

// mutate=true: IMPURE, mutates the receiver's own backing struct in place via Set (concat_in_place()) — reuses
// spare capacity or reallocates exactly like Go's append, visible to every other live alias into this body.
// Rejects an immutable receiver (not_mutable), then a view (not_resizable — a view's length is fixed, so its
// storage is never grown into the source's next elements nor detached), before reading the arguments. Not folded by the optimizer. mutate=false: PURE,
// returns a fresh, independent bytes value with the items joined (concat()) — never touches the receiver's
// backing storage, works regardless of the receiver's mutability. Both accept zero arguments as a legal no-op.
// name is the member called. See docs/purity.md.
func bytesTypeConcat(vm VM, v Value, name string, args []Value, mutate bool) (Value, error) {
	o := (*Bytes)(v.Ptr)
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	if mutate && o.IsView {
		return Undefined, notResizableError(name, v)
	}
	if err := textConcatParams(name, bytesTypeName, "push", args); err != nil {
		return Undefined, err
	}
	bound := bytesItemsBound(args) // the items are encoded straight into the result: no buffer of their own

	if mutate {
		if _, err := seq.AllocLen(name, int64(len(o.Elements))+bound); err != nil {
			return Undefined, err
		}
		if err := chargeGrowth(vm, name, o.Elements, int(bound), 1); err != nil {
			return Undefined, err
		}
		// grown once for the bound (what chargeGrowth charged), past the receiver's length: a refused item leaves
		// the receiver as it was, and an argument sharing its storage reads its elements, which are not written
		res, err := bytesAppendItems(slices.Grow(o.Elements, int(bound)), name, args)
		if err != nil {
			return Undefined, err
		}
		o.Set(res)
		return v, nil
	}

	// Pure: build a fresh, independent slice — never touch o's own backing storage (per docs/conventions.md's
	// variadic/slice argument immutability rule).
	total, err := chargeSum(vm, name, int64(len(o.Elements))+bound, BytesFootprint)
	if err != nil {
		return Undefined, err
	}
	res := make([]byte, 0, total)
	res = append(res, o.Elements...)
	if res, err = bytesAppendItems(res, name, args); err != nil {
		return Undefined, err
	}
	return NewBytesValue(res, false), nil
}

func bytesTypeEqual(v Value, other Value, final bool) bool {
	o := (*Bytes)(v.Ptr)
	switch other.Type {
	case value.Bytes, value.String, value.Runes:
		t, _ := other.AsBytes() // always exact for Bytes/String/Runes
		return bytes.Equal(o.Elements, t)
	case value.Byte, value.Rune: // the one-symbol text of a rune or a byte — never a number or a bool
		s, ok := other.AsString()
		return ok && bytes.Equal(o.Elements, []byte(s)) // no text form (a high octet) equals no text
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
func bytesTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	o := (*Bytes)(v.Ptr)

	if reflected {
		switch other.Type {
		case value.Byte:
			switch op {
			case tokens.Add:
				l := []byte{byte(other.Data)}
				if err := Charge(vm, op.String(), BytesFootprint(len(l)+len(o.Elements))); err != nil {
					return Undefined, err
				}
				t := make([]byte, len(l)+len(o.Elements))
				copy(t, l)
				copy(t[len(l):], o.Elements)
				return NewBytesValue(t, false), nil
			}

		case value.Rune:
			switch op {
			case tokens.Add:
				l := []byte(text.EncodeRuneText(rune(other.Data)))
				if err := Charge(vm, op.String(), BytesFootprint(len(l)+len(o.Elements))); err != nil {
					return Undefined, err
				}
				t := make([]byte, len(l)+len(o.Elements))
				copy(t, l)
				copy(t[len(l):], o.Elements)
				return NewBytesValue(t, false), nil
			}

		case value.String, value.Runes:
			// no reflected Add: the RECEIVER — the left operand — decides the result
			// type, so "ab" + bytes("cd") is string's own cell and answers a string
			l, _ := other.AsBytes() // always succeeds for String/Runes
			switch op {
			case tokens.Less:
				return BoolValue(bytes.Compare(l, o.Elements) < 0), nil
			case tokens.LessEq:
				return BoolValue(bytes.Compare(l, o.Elements) <= 0), nil
			case tokens.Greater:
				return BoolValue(bytes.Compare(l, o.Elements) > 0), nil
			case tokens.GreaterEq:
				return BoolValue(bytes.Compare(l, o.Elements) >= 0), nil
			}
		}

		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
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
			src := o.Elements
			sl := len(src)
			total, terr := seq.RepeatTotal(op.String(), n, sl)
			if terr != nil {
				return Undefined, terr
			}
			if err := Charge(vm, op.String(), BytesFootprint(total)); err != nil {
				return Undefined, err
			}
			t := make([]byte, total)
			// step by the receiver's length, never by the count (see the member form)
			for i := 0; i < total; i += sl {
				copy(t[i:], src)
			}
			return NewBytesValue(t, false), nil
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

	// + is concat's operator: it takes text or a symbol (never an int, whose operator reading stays arithmetic),
	// each contributing its octets; the RECEIVER — the left operand — decides the result type
	switch other.Type {
	case value.Byte:
		switch op {
		case tokens.Add:
			r := []byte{byte(other.Data)}
			if err := Charge(vm, op.String(), BytesFootprint(len(o.Elements)+len(r))); err != nil {
				return Undefined, err
			}
			t := make([]byte, len(o.Elements)+len(r))
			copy(t, o.Elements)
			copy(t[len(o.Elements):], r)
			return NewBytesValue(t, false), nil
		}

	case value.Rune:
		r := []byte(text.EncodeRuneText(rune(other.Data)))
		switch op {
		case tokens.Add:
			if err := Charge(vm, op.String(), BytesFootprint(len(o.Elements)+len(r))); err != nil {
				return Undefined, err
			}
			t := make([]byte, len(o.Elements)+len(r))
			copy(t, o.Elements)
			copy(t[len(o.Elements):], r)
			return NewBytesValue(t, false), nil
		}

	case value.String:
		r, _ := other.AsBytes() // always succeeds for String
		switch op {
		case tokens.Add:
			if err := Charge(vm, op.String(), BytesFootprint(len(o.Elements)+len(r))); err != nil {
				return Undefined, err
			}
			t := make([]byte, len(o.Elements)+len(r))
			copy(t, o.Elements)
			copy(t[len(o.Elements):], r)
			return NewBytesValue(t, false), nil
		case tokens.Less:
			return BoolValue(bytes.Compare(o.Elements, r) < 0), nil
		case tokens.LessEq:
			return BoolValue(bytes.Compare(o.Elements, r) <= 0), nil
		case tokens.Greater:
			return BoolValue(bytes.Compare(o.Elements, r) > 0), nil
		case tokens.GreaterEq:
			return BoolValue(bytes.Compare(o.Elements, r) >= 0), nil
		}

	case value.Bytes:
		r := (*Bytes)(other.Ptr).Elements
		switch op {
		case tokens.Add:
			if err := Charge(vm, op.String(), BytesFootprint(len(o.Elements)+len(r))); err != nil {
				return Undefined, err
			}
			t := make([]byte, len(o.Elements)+len(r))
			copy(t, o.Elements)
			copy(t[len(o.Elements):], r)
			return NewBytesValue(t, false), nil
		case tokens.Less:
			return BoolValue(bytes.Compare(o.Elements, r) < 0), nil
		case tokens.LessEq:
			return BoolValue(bytes.Compare(o.Elements, r) <= 0), nil
		case tokens.Greater:
			return BoolValue(bytes.Compare(o.Elements, r) > 0), nil
		case tokens.GreaterEq:
			return BoolValue(bytes.Compare(o.Elements, r) >= 0), nil
		}

	case value.Runes:
		r, _ := other.AsBytes() // always succeeds for Runes
		switch op {
		case tokens.Add:
			if err := Charge(vm, op.String(), BytesFootprint(len(o.Elements)+len(r))); err != nil {
				return Undefined, err
			}
			t := make([]byte, len(o.Elements)+len(r))
			copy(t, o.Elements)
			copy(t[len(o.Elements):], r)
			return NewBytesValue(t, false), nil
		case tokens.Less:
			return BoolValue(bytes.Compare(o.Elements, r) < 0), nil
		case tokens.LessEq:
			return BoolValue(bytes.Compare(o.Elements, r) <= 0), nil
		case tokens.Greater:
			return BoolValue(bytes.Compare(o.Elements, r) > 0), nil
		case tokens.GreaterEq:
			return BoolValue(bytes.Compare(o.Elements, r) >= 0), nil
		}
	}

	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// deep is irrelevant here: elements are raw bytes, not nested Values, so there's nothing a shallow copy could
// leave shared. Kept for signature parity with the shared Copy hook.
func bytesTypeCopy(vm VM, v Value, _ bool) (Value, error) {
	o := (*Bytes)(v.Ptr)
	if err := Charge(vm, "copy", BytesFootprint(len(o.Elements))); err != nil {
		return Undefined, err
	}
	t := make([]byte, len(o.Elements))
	copy(t, o.Elements)
	return NewBytesValue(t, false), nil
}

// PURE by contract — x@(k1, …, kn): new bytes of the kept octets, in key order
func bytesTypeGather(vm VM, _ Value, _ []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", BytesFootprint(keptCount(kept))); err != nil {
		return Undefined, err
	}
	out := make([]byte, 0, keptCount(kept))
	for i, e := range vals {
		if kept[i] {
			out = append(out, byte(e.Data))
		}
	}
	return NewBytesValue(out, false), nil
}

// PURE by contract
func bytesTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	elems := (*Bytes)(v.Ptr).Elements
	i, ok, err := readIndex(index, int64(len(elems)))
	if !ok {
		return Undefined, false, err
	}
	return ByteValue(elems[i]), true, nil
}

// IMPURE by contract: writes into the receiver. Not folded by the optimizer. See docs/purity.md.
func bytesTypeAssignIndex(v Value, index Value, r Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	elems := (*Bytes)(v.Ptr).Elements
	i, err := resolveIndex("index assign", index, len(elems))
	if err != nil {
		return err
	}
	c, err := bytesStoreValue(r)
	if err != nil {
		return err
	}
	elems[i] = c
	return nil
}

// byteSlot is the declared type of a bytes element: a store into one is a store into a `byte` slot.
var byteSlot = TypeSet{Members: []TypeMember{{IDs: TypeIDsOf(value.Byte)}}}

// elementStoreSite names an element store (x[i] = v, a multi-write's parts) for the refusal of its value: worded as
// a typed variable's store, `(index assign) expects type byte, got string`.
var elementStoreSite = StoreSite{Form: StoreVariable, Name: "index assign"}

// bytesStoreValue reads the value stored into a bytes element (b[i] = x, a multi-write's parts) as a declared byte
// slot stores it (TypeSet.Store): a byte as itself; an int in [0, 255], a bool as 0 / 1, an ASCII rune or an octet
// escape converted; an int out of range or another rune raises invalid_value, never wraps; any other type
// invalid_type.
//
// PURE by contract.
func bytesStoreValue(r Value) (byte, error) {
	if r.Type == value.Byte {
		return byte(r.Data), nil
	}
	c, err := byteSlot.Store(r, elementStoreSite)
	if err != nil {
		return 0, err
	}
	return byte(c.Data), nil
}

// IMPURE by contract — x[k1, …, kn] = v: every index and every value (an octet, as the single write reads it)
// checked before the first write, so a failing multi-write leaves the bytes as they were; a repeated index is
// written in order.
func bytesTypeAssignIndexMany(v Value, keys []Value, vals []Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	elems := (*Bytes)(v.Ptr).Elements
	at := make([]int, len(keys))
	octets := make([]byte, len(keys))
	for i, k := range keys {
		j, err := resolveIndex("index assign", k, len(elems))
		if err != nil {
			return err
		}
		c, err := bytesStoreValue(vals[i])
		if err != nil {
			return err
		}
		at[i], octets[i] = j, c
	}
	for i, j := range at {
		elems[j] = octets[i]
	}
	return nil
}

// PURE by contract. a[i:j] always answers an independently-owned copy; sharing is slice_view's job.
func bytesTypeSlice(vm VM, v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	elems := (*Bytes)(v.Ptr).Elements
	si, ei, err := ResolveSliceBounds("slice", s, e, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, "slice", BytesFootprint(ei-si)); err != nil {
		return Undefined, err
	}
	out := make([]byte, ei-si)
	copy(out, elems[si:ei])
	return NewBytesValue(out, false), nil
}

// bytesPieces answers the pieces cut / cut_exact name by their ends (readCutWidths), in an array: each a new,
// mutable copy of its span of elems, as the strict slice of that span answers it.
func bytesPieces(vm VM, name string, elems []byte, ends []int) (Value, error) {
	// the outer array, a body per piece, and the pieces' octets: the span the last end closes
	size := piecesOf(len(ends), BytesHeaderSize)
	if len(ends) > 0 {
		size += int64(ends[len(ends)-1])
	}
	if err := Charge(vm, name, size); err != nil {
		return Undefined, err
	}
	pieces := make([]Value, len(ends))
	at := 0
	for i, e := range ends {
		out := make([]byte, e-at)
		copy(out, elems[at:e])
		pieces[i] = NewBytesValue(out, false)
		at = e
	}
	return NewArrayValue(pieces, false), nil
}

// PURE by contract
func bytesTypeSliceStep(vm VM, v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
	elems := (*Bytes)(v.Ptr).Elements
	start, end, st, err := ResolveSliceStep(s, e, step, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	n := sliceStepCount(start, end, st)
	if err := Charge(vm, "slice", BytesFootprint(n)); err != nil {
		return Undefined, err
	}
	out := make([]byte, 0, n)
	if st > 0 {
		for i := start; i < end; i += st {
			out = append(out, elems[i])
		}
	} else {
		for i := start; i > end; i += st {
			out = append(out, elems[i])
		}
	}
	return NewBytesValue(out, false), nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func bytesTypeIterator(vm VM, v Value) (Value, error) {
	it := NewBytesIteratorValue((*Bytes)(v.Ptr).Elements)
	(*BytesIterator)(it.Ptr).src = (*Bytes)(v.Ptr)
	return it, nil
}

func bytesTypeAsArray(v Value) ([]Value, bool) {
	o := (*Bytes)(v.Ptr)
	arr := make([]Value, len(o.Elements))
	for i, b := range o.Elements {
		arr[i] = ByteValue(b)
	}
	return arr, true
}

// bytesEncodeMatchArg is the add side's reading on a bytes receiver (splice's items once checked, map's and
// flat_map's results): text content as OCTETS. byte/rune/in-range int/bool are the element class (a rune
// contributes its UTF-8 octets, 1-4 of them; a bool is the octet 0 / 1, as a byte slot stores it);
// string/runes/bytes are the run class; everything else has no reading here and raises. Range failures name the
// range, not the type. A parameter that reads a piece of the receiver is declared `bytes` and reads through
// textParam and bytesOctets instead, which take no int and no bool.
//
// PURE by contract.
func bytesEncodeMatchArg(name string, a Value) ([]byte, bool, error) {
	switch a.Type {
	case value.String, value.Runes:
		b, _ := a.AsBytes()
		return b, false, nil
	case value.Bytes:
		return (*Bytes)(a.Ptr).Elements, false, nil
	}
	enc, err := bytesAppendMatchArg(nil, name, a)
	return enc, err == nil, err
}

// bytesAppendMatchArg is bytesEncodeMatchArg's reading appending the octets to dst, a run copied: the add side's
// items joined into one buffer (bytesAddItems), and the element class of bytesEncodeMatchArg itself.
//
// PURE by contract.
func bytesAppendMatchArg(dst []byte, name string, a Value) ([]byte, error) {
	switch a.Type {
	case value.Byte:
		return append(dst, byte(a.Data)), nil
	case value.Bool:
		i, _ := boolTypeAsInt(a)
		return append(dst, byte(i)), nil
	case value.Int:
		i := int64(a.Data)
		if i < 0 || i > 255 {
			return nil, byteRangeError(name, i)
		}
		return append(dst, byte(i)), nil
	case value.Rune:
		// a rune contributes its encoding; an escape's encoding is its octet
		return text.AppendRuneText(dst, rune(a.Data)), nil
	case value.String:
		return append(dst, *(*string)(a.Ptr)...), nil
	case value.Runes:
		return text.AppendEncodedOctets(dst, (*Runes)(a.Ptr).Elements), nil
	case value.Bytes:
		return append(dst, (*Bytes)(a.Ptr).Elements...), nil
	}
	return nil, errs.NewInvalidArgumentTypeError(name, "argument", "text content (octets, symbols, or text)", a.TypeName())
}

// ---------------------------------------------------------------------------
// The match members, value form: contains / contains_only / count / keep / remove (+ _in_place).
//
// Every argument is declared `bytes`: text or a symbol (textParam), read as its octets (bytesOctets) and matched as
// a run of octets — a byte is a run of one, a rune the run of its UTF-8 octets:
//   - text content     a run; several arguments form a set of runs, octets and pieces mixed freely
// Every member takes at least one argument (the dispatcher refuses none).
//
// contains_only asks about single octets, so every argument must be exactly one octet — never a run (oneOctet:
// another length raises invalid_value). A function is never a value to match: it raises at the argument, naming
// the test form. Runs match leftmost-longest and never overlap.
// ---------------------------------------------------------------------------

// bytesMatch is a match member's argument list after reading; exactly one reading is set (elems for
// contains_only, runs otherwise).
type bytesMatch struct {
	elems []byte   // contains_only: a set of octets
	runs  [][]byte // contains/count/keep/remove: a set of runs
}

// bytesReadMatchArgs reads a value form's arguments, declared `bytes x, bytes ...more`; test names its test form,
// for the refusal of a function. octets is true for contains_only, which reads each argument as exactly one octet
// instead of a run (oneOctet: another length raises invalid_value).
func bytesReadMatchArgs(name, test string, args []Value, octets bool) (bytesMatch, error) {
	if octets {
		elems := make([]byte, 0, len(args))
		for i, a := range args {
			b, err := oneOctet(name, seq.ArgName(i, "x", "more"), test, "s", a, nil)
			if err != nil {
				return bytesMatch{}, err
			}
			elems = append(elems, b)
		}
		return bytesMatch{elems: elems}, nil
	}
	if err := textParams(name, bytesTypeName, test, "s", args, "x", "more"); err != nil {
		return bytesMatch{}, err
	}
	return bytesMatch{runs: bytesRunSet(args)}, nil
}

// matches reports whether octet r matches an element-wise reading (anything but runs).
func (m *bytesMatch) matches(r byte) bool {
	return slices.Contains(m.elems, r)
}

// bytesKept answers the octets keep(...) keeps: the matches, in order (keep_in_place compacts:
// bytesCompactMatches); name is the member called and test its test form, for the errors.
func bytesKept(vm VM, name, test string, v Value, args []Value) ([]byte, error) {
	m, err := bytesReadMatchArgs(name, test, args, false)
	if err != nil {
		return nil, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	if err := Charge(vm, name, BytesFootprint(len(elems))); err != nil { // the result's capacity: every octet
		return nil, err
	}
	out := make([]byte, 0, len(elems))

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

// bytesRemaining answers the octets remove(...) leaves: everything but the matches, in order
// (remove_in_place compacts: bytesCompactMatches); name is the member called and test its test form, for the
// errors.
func bytesRemaining(vm VM, name, test string, v Value, args []Value) ([]byte, error) {
	m, err := bytesReadMatchArgs(name, test, args, false)
	if err != nil {
		return nil, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	if err := Charge(vm, name, BytesFootprint(len(elems))); err != nil { // the result's capacity: every octet
		return nil, err
	}
	out := make([]byte, 0, len(elems))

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

// bytesCompactMatches is the body of keep_in_place (kept true: the matches stay) and remove_in_place (kept false:
// everything but the matches stays): bytesKept's / bytesRemaining's answer, compacted into the receiver's own
// storage in the same pass: a write lands only where the pass has already read. A run that shares the receiver's
// storage (the receiver itself, a view of it) is copied first, so that the writes cannot change what it matches.
func bytesCompactMatches(name, test string, v Value, args []Value, kept bool) error {
	m, err := bytesReadMatchArgs(name, test, args, false)
	if err != nil {
		return err
	}
	o := (*Bytes)(v.Ptr)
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

// bytesSeparated answers separate's two piles: the matches of the arguments (keep's answer) and everything else
// (remove's), in order, in one pass. name is the member called, for the errors.
func bytesSeparated(vm VM, name string, v Value, args []Value) (Value, error) {
	m, err := bytesReadMatchArgs(name, "separate_if", args, false)
	if err != nil {
		return Undefined, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	if err := Charge(vm, name, 2*BytesFootprint(len(elems))+ArrayFootprint(2)); err != nil { // two piles, the pair
		return Undefined, err
	}
	in, out := make([]byte, 0, len(elems)), make([]byte, 0, len(elems))
	for i := 0; i < len(elems); {
		if k := seq.RunLengthAt(elems, i, m.runs); k > 0 {
			in = append(in, elems[i:i+k]...)
			i += k
		} else {
			out = append(out, elems[i])
			i++
		}
	}
	return NewArrayValue([]Value{NewBytesValue(in, false), NewBytesValue(out, false)}, false), nil
}

// ---------------------------------------------------------------------------
// The match members, test form: keep_if / remove_if (+ _in_place) / count_if / contains_if / contains_only_if /
// index_if / index_last_if / first_if / last_if / separate_if / replace_if (+ _in_place) / trim_if, trim_start_if,
// trim_end_if (+ _in_place) / split_if / split_once_if, the quantifiers any / all / none, and the pair take_while /
// drop_while. The test is f/1(octet) or f/2(index, octet) (readElemCallback); anything else raises as map's
// argument does.
// ---------------------------------------------------------------------------

// bytesFilteredIf answers the octets whose test result is want, in order: keep_if's (want true) and remove_if's
// (want false) (their _in_place twins compact: bytesCompactFilteredIf); name is the member called, for the
// errors.
func bytesFilteredIf(vm VM, name string, v Value, args []Value, want bool) ([]byte, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	if err := Charge(vm, name, BytesFootprint(len(elems))); err != nil { // the result's capacity: every octet
		return nil, err
	}
	out := make([]byte, 0, len(elems))
	for i, r := range elems {
		hit, err := cb.Test(i, ByteValue(r))
		if err != nil {
			return nil, err
		}
		if hit == want {
			out = append(out, r)
		}
	}
	return out, nil
}

// bytesCompactFilteredIf is the body of keep_if_in_place (want true) and remove_if_in_place (want false):
// bytesFilteredIf's answer, compacted into the receiver's own storage. The test runs on every element, in order,
// before the first write, so a test that raises leaves the receiver untouched; the pass reads the elements
// captured at entry (P-31: a test that changes the receiver leaves the result unspecified, never a panic).
func bytesCompactFilteredIf(vm VM, name string, v Value, args []Value, want bool) error {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return err
	}
	o := (*Bytes)(v.Ptr)
	elems := o.Elements
	var buf seq.BitsBuf
	keep := seq.MakeBits(len(elems), &buf)
	for i, r := range elems {
		hit, err := cb.Test(i, ByteValue(r))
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

// bytesSomeIf reports whether some octet passes the test: the body of any, contains_if and (negated) none.
func bytesSomeIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	for i, r := range (*Bytes)(v.Ptr).Elements {
		hit, err := cb.Test(i, ByteValue(r))
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}

// bytesEveryIf reports whether every octet passes the test (true on empty bytes): the body of all and
// contains_only_if.
func bytesEveryIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	for i, r := range (*Bytes)(v.Ptr).Elements {
		hit, err := cb.Test(i, ByteValue(r))
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

// bytesLocateIf is the body of index_if and index_last_if: the position of the first / last octet passing the
// test; a miss raises not_found unless the trailing default is given.
func bytesLocateIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	idx := -1
	for i, r := range (*Bytes)(v.Ptr).Elements {
		hit, err := cb.Test(i, ByteValue(r))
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

// bytesFindIf is the body of first_if and last_if: the first / last octet passing the test (last_if walks from the
// end); a miss raises unless the trailing default is given.
func bytesFindIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	for k := range elems {
		i := k
		if last {
			i = len(elems) - 1 - k
		}
		hit, err := cb.Test(i, ByteValue(elems[i]))
		if err != nil {
			return Undefined, err
		}
		if hit {
			return ByteValue(elems[i]), nil
		}
	}
	return noPassResult(name, args[1:])
}

// bytesPassingEnds answers the bounds [lo, hi) of the receiver without its leading (start) and/or trailing (end) run
// of octets that pass the test: the body of trim_if / trim_start_if / trim_end_if (+ _in_place), take_while and
// drop_while. The test gets each octet's position in the receiver; the trailing run is read from the end and stops
// at the leading one.
func bytesPassingEnds(vm VM, name string, v Value, args []Value, start, end bool) ([]byte, int, int, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, 0, 0, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	lo, hi := 0, len(elems)
	if start {
		for lo < hi {
			hit, err := cb.Test(lo, ByteValue(elems[lo]))
			if err != nil {
				return nil, 0, 0, err
			}
			if !hit {
				break
			}
			lo++
		}
	}
	if end {
		for hi > lo {
			hit, err := cb.Test(hi-1, ByteValue(elems[hi-1]))
			if err != nil {
				return nil, 0, 0, err
			}
			if !hit {
				break
			}
			hi--
		}
	}
	return elems, lo, hi, nil
}

// bytesSeparatedIf answers the two piles of separate_if: the octets that pass the test and the rest, each in order,
// one call per octet.
func bytesSeparatedIf(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	if err := Charge(vm, name, 2*BytesFootprint(len(elems))+ArrayFootprint(2)); err != nil { // two piles, the pair
		return Undefined, err
	}
	in, out := make([]byte, 0, len(elems)), make([]byte, 0, len(elems))
	for i, r := range elems {
		hit, err := cb.Test(i, ByteValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			in = append(in, r)
		} else {
			out = append(out, r)
		}
	}
	return NewArrayValue([]Value{NewBytesValue(in, false), NewBytesValue(out, false)}, false), nil
}

// bytesReplacedIf answers the receiver with every octet that passes the test (args[0]) replaced by new (args[1]),
// read as replace reads it (bytesReadReplacement): the body of replace_if and replace_if_in_place.
func bytesReplacedIf(vm VM, name string, v Value, args []Value) ([]byte, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	repl, err := bytesReadReplacement(name, args[1])
	if err != nil {
		return nil, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	hits, n := make([]bool, len(elems)), 0
	for i, r := range elems {
		hit, err := cb.Test(i, ByteValue(r))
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
	if err := Charge(vm, name, BytesFootprint(size)); err != nil {
		return nil, err
	}
	out := make([]byte, 0, size)
	for i, r := range elems {
		if hits[i] {
			out = append(out, repl...)
		} else {
			out = append(out, r)
		}
	}
	return out, nil
}

// bytesSplitPieces answers split_if's pieces: a cut at every octet that passes the test, the octet itself dropped —
// n passing octets make n+1 pieces, empty ones included.
func bytesSplitPieces(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	// the pieces' octets: at most the receiver's; their array and bodies grow a piece at a time
	if err := Charge(vm, name, int64(len(elems))); err != nil {
		return Undefined, err
	}
	var g Growth
	pieces := make([]Value, 0, 4)
	start := 0
	for i, r := range elems {
		hit, err := cb.Test(i, ByteValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			if err := g.Grow(vm, name, piecesOf(len(pieces)+1, BytesHeaderSize)); err != nil {
				return Undefined, err
			}
			pieces = append(pieces, bytesPiece(elems[start:i]))
			start = i + 1
		}
	}
	if err := g.Grow(vm, name, piecesOf(len(pieces)+1, BytesHeaderSize)); err != nil {
		return Undefined, err
	}
	pieces = append(pieces, bytesPiece(elems[start:]))
	return NewArrayValue(pieces, false), nil
}

// ---------------------------------------------------------------------------
// The locators: index(x[, default]) / index_last(x[, default]) — the position of the first / last match,
// counted in octets. x is declared `bytes`: text or a symbol, read as its octets and found as a contiguous run (a
// byte a run of one, a rune the run of its UTF-8 octets). A function raises (the test form is index_if /
// index_last_if). A miss raises not_found unless the trailing default is given. Never variadic: the second slot is
// the default.
// ---------------------------------------------------------------------------

// bytesLocate is the body of index and index_last, its parameters read (withDefault, textParam); name is the
// member called, for the errors.
func bytesLocate(name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	elems := (*Bytes)(v.Ptr).Elements
	return locatorAnswer(name, bytesIndexRun(elems, bytesOctets(args[0]), last), args[1:])
}

// bytesIndexRun is seq.IndexRun on octets, through the standard library's searcher.
func bytesIndexRun(elems, run []byte, last bool) int {
	if len(run) == 0 || len(run) > len(elems) {
		return -1
	}
	if last {
		return bytes.LastIndex(elems, run)
	}
	return bytes.Index(elems, run)
}

// ---------------------------------------------------------------------------
// The structural members: the trim family, the anchored pair (has_/remove_ prefix/suffix), replace, and the pads.
// Every argument is declared `bytes` (textParam), read as its octets (bytesOctets); none of them takes a test (the
// test forms are above).
//   - trim*            a set of single octets, stripped repeat-while; no argument = ASCII whitespace ∪ NUL (text.IsBlankByte);
//                      a function raises, naming the test form (trim_if, …)
//   - *_prefix/suffix  a set of runs (an octet a run of one); the longest anchored run wins; remove_* removes it once
//   - replace(old, new) every occurrence of the run old, leftmost and non-overlapping; an empty old matches nothing
//   - pad_*(n[, fill]) n counts octets; the fill is exactly one octet, the space by default
// ---------------------------------------------------------------------------

// bytesOctets answers the octets of a, an argument textParam accepted for a `bytes` parameter, as a declared bytes
// slot converts it: a byte its octet, a rune its UTF-8 octets (an escape its one octet), text its octets.
func bytesOctets(a Value) []byte {
	switch a.Type {
	case value.Byte:
		return []byte{byte(a.Data)}
	case value.Rune:
		return []byte(text.EncodeRuneText(rune(a.Data)))
	case value.Bytes:
		return (*Bytes)(a.Ptr).Elements
	}
	b, _ := a.AsBytes()
	return b
}

// bytesRunSet answers the runs of arguments textParams accepted (the match members, split, split_once, the anchored
// pair): each argument its octets (bytesOctets), so one set may mix octets and pieces.
func bytesRunSet(args []Value) [][]byte {
	runs := make([][]byte, len(args))
	for i, a := range args {
		runs[i] = bytesOctets(a)
	}
	return runs
}

// oneOctet reads the parameter param of name, declared `bytes`, that takes exactly one octet (the trim set's member,
// contains_only's set, a pad's fill, pick's default): the type checked by textParam (test and recv as there), then
// the value — its octets (bytesOctets) one —; another length raises invalid_value, with hint where it is not nil.
func oneOctet(name, param, test, recv string, a Value, hint func() string) (byte, error) {
	if err := textParam(name, param, bytesTypeName, test, recv, a); err != nil {
		return 0, err
	}
	bs := bytesOctets(a)
	if len(bs) != 1 {
		e := errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s expects one octet, got %s of %d octets", name, param, DeclaredTypeName(a), len(bs)))
		e.Hint = hint
		return 0, e
	}
	return bs[0], nil
}

// oneOctetHint is the hint of a text of several octets where every argument is one octet (the trim set).
func oneOctetHint() string { return "one argument is one octet: write the octet as b'x'" }

// bytesOctetSet reads the trim family's set on bytes, declared `bytes ...set`: every argument one octet (oneOctet;
// a function names the test form test, a longer text gets the hint to write one octet per argument).
func bytesOctetSet(name, test string, args []Value) ([]byte, error) {
	set := make([]byte, 0, len(args))
	for i, a := range args {
		b, err := oneOctet(name, seq.ArgName(i, "set"), test, "s", a, oneOctetHint)
		if err != nil {
			return nil, err
		}
		set = append(set, b)
	}
	return set, nil
}

// bytesTrimmed answers the receiver without its leading (start) and/or trailing (end) octets that belong to the
// set (bytesTrimSpan), in a new slice.
func bytesTrimmed(vm VM, name, test string, v Value, args []Value, start, end bool) ([]byte, error) {
	elems, lo, hi, err := bytesTrimSpan(name, test, v, args, start, end)
	if err != nil {
		return nil, err
	}
	return bytesCloned(vm, name, elems[lo:hi])
}

// bytesTrimSpan answers the receiver's elements and the bounds [lo, hi) of what remains without the leading (start)
// and/or trailing (end) octets that belong to the set: trim's (+ _start, _end) decision, shared by the pure form
// and the _in_place twin (bytesKeepSpan). The name is the member called and test its test form, for the errors
// (bytesOctetSet).
func bytesTrimSpan(name, test string, v Value, args []Value, start, end bool) ([]byte, int, int, error) {
	set, err := bytesOctetSet(name, test, args)
	if err != nil {
		return nil, 0, 0, err
	}
	inSet := func(e byte) bool {
		if len(args) == 0 {
			return text.IsBlankByte(e)
		}
		return slices.Contains(set, e)
	}
	elems := (*Bytes)(v.Ptr).Elements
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

// bytesSpliceInto is the write of splice_in_place, once every argument is read: elems[start:end] replaced by items
// in the receiver's own storage when the result fits its capacity — the tail moved (copy is overlap-safe), the
// items copied in — and otherwise in one new backing array grown as append grows it. When the result fits, items
// that share the receiver's storage (a bytes argument that is the receiver or a view of it) are copied first, so
// that moving the tail cannot change them; a new backing array leaves the old one intact.
func bytesSpliceInto(vm VM, name string, o *Bytes, start, end int, items []byte) error {
	elems := o.Elements
	n := len(elems) - (end - start) + len(items)
	if err := chargeGrowth(vm, name, elems, n-len(elems), 1); err != nil {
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

// bytesKeepSpan installs the span elems[lo:hi] — of the receiver's storage as a twin captured it at entry — as the
// receiver's body, in the same storage: moved down to the front when lo > 0. The cut of trim, trim_if,
// remove_prefix and remove_suffix (+ _start, _end) in place.
func bytesKeepSpan(o *Bytes, elems []byte, lo, hi int) {
	if lo > 0 {
		copy(elems, elems[lo:hi])
	}
	o.Set(elems[:hi-lo])
}

// bytesAnchoredRun answers the length of the longest run of the argument set found at the start (or, with suffix,
// the end) of the receiver, or -1 when none is. The empty run is anchored everywhere. The name is the member
// called, for the errors.
func bytesAnchoredRun(name string, v Value, args []Value, suffix bool) (int, error) {
	if err := anchoredParams(name, bytesTypeName, args, suffix); err != nil {
		return 0, err
	}
	runs := bytesRunSet(args)
	elems := (*Bytes)(v.Ptr).Elements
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

// bytesWithoutAnchored answers the receiver without its longest matching prefix (or suffix) — removed once;
// unchanged when nothing matches. The name is the member called, for the errors.
func bytesWithoutAnchored(vm VM, name string, v Value, args []Value, suffix bool) ([]byte, error) {
	best, err := bytesAnchoredRun(name, v, args, suffix)
	if err != nil {
		return nil, err
	}
	elems := (*Bytes)(v.Ptr).Elements
	switch {
	case best <= 0:
		return bytesCloned(vm, name, elems)
	case suffix:
		return bytesCloned(vm, name, elems[:len(elems)-best])
	default:
		return bytesCloned(vm, name, elems[best:])
	}
}

// bytesCloned answers a new slice holding elems, charged to the run first (name: the member called).
func bytesCloned(vm VM, name string, elems []byte) ([]byte, error) {
	if err := Charge(vm, name, BytesFootprint(len(elems))); err != nil {
		return nil, err
	}
	return slices.Clone(elems), nil
}

// bytesReplaced answers the receiver with every occurrence of the run old (args[0]) replaced by new (args[1]); each
// argument is read on its own, an octet being a run of one. A function as old raises, naming the test form test;
// new is read by bytesReadReplacement. The name is the member called, for the errors.
func bytesReplaced(vm VM, name, test string, v Value, args []Value) ([]byte, error) {
	if err := textParam(name, "old", bytesTypeName, test, "", args[0]); err != nil {
		return nil, err
	}
	old := bytesOctets(args[0])
	repl, err := bytesReadReplacement(name, args[1])
	if err != nil {
		return nil, err
	}
	elems := (*Bytes)(v.Ptr).Elements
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
	if err := Charge(vm, name, BytesFootprint(size)); err != nil {
		return nil, err
	}
	out := make([]byte, 0, size)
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

// bytesReadReplacement reads the new of replace and replace_if, declared `bytes new`: text or a symbol as its
// octets; anything else — an array (one value), a function — is refused (textParam).
func bytesReadReplacement(name string, a Value) ([]byte, error) {
	if err := textParam(name, "new", bytesTypeName, "", "", a); err != nil {
		return nil, err
	}
	return bytesOctets(a), nil
}

// bytesPadded answers the receiver filled at the front (start) or the end up to n octets; a width at or below the
// length leaves it unchanged. The name is the member called, for the errors.
func bytesPadded(vm VM, name string, v Value, args []Value, start bool) ([]byte, error) {
	if len(args) > 2 {
		return nil, ErrArgCount
	}
	n, err := IntArg(name, "n", args[0])
	if err != nil {
		return nil, err
	}
	fill := byte(' ')
	if len(args) == 2 {
		if fill, err = oneOctet(name, "fill", "", "", args[1], func() string { return fillRunHint }); err != nil {
			return nil, err
		}
	}
	elems := (*Bytes)(v.Ptr).Elements
	if n <= int64(len(elems)) {
		return bytesCloned(vm, name, elems)
	}
	width, err := seq.PadWidth(name, n)
	if err != nil {
		return nil, err
	}
	// the fill and the padded result: count-driven
	if err := Charge(vm, name, BytesFootprint(2*width)); err != nil {
		return nil, err
	}
	pad := slices.Repeat([]byte{fill}, width-len(elems))
	if start {
		return slices.Concat(pad, elems), nil
	}
	return slices.Concat(elems, pad), nil
}

// ---------------------------------------------------------------------------
// split(...seps) and split_once(sep, ...more): a separator is a run (an octet being a run of one) or a set of runs;
// split's no-argument form is ASCII whitespace ∪ NUL (text.IsBlankByte). Runs match leftmost-longest and never
// overlap; an empty run matches nothing. A function raises, naming the test form: split_if(pred) /
// split_once_if(pred) split at every / the first octet that passes.
// ---------------------------------------------------------------------------

// bytesPiece is one piece of split/split_once: new bytes, independent of the receiver.
func bytesPiece(elems []byte) Value {
	return NewBytesValue(slices.Clone(elems), false)
}

// bytesReadSeparators reads the separators of split / split_once, bound to params (split's `seps`, split_once's
// `sep`, `more`): the bytes parameters checked in order — a function names the test form test —, then a set of
// runs, an octet being a run of one (bytesRunSet).
func bytesReadSeparators(name, test string, args []Value, params ...string) ([][]byte, error) {
	if err := textParams(name, bytesTypeName, test, "s", args, params...); err != nil {
		return nil, err
	}
	return bytesRunSet(args), nil
}

// bytesSplitOnceAnswer is split_once's / split_once_if's answer over the octets elems cut at [at, at+n): always
// three parts — head, separator, tail, each new bytes —, and on a miss (at < 0) the receiver whole, then undefined
// twice.
func bytesSplitOnceAnswer(vm VM, name string, elems []byte, at, n int) (Value, error) {
	// the triple, a body per piece, and the receiver's octets between them
	if err := Charge(vm, name, piecesOf(3, BytesHeaderSize)+int64(len(elems))); err != nil {
		return Undefined, err
	}
	if at < 0 {
		return NewArrayValue([]Value{bytesPiece(elems), Undefined, Undefined}, false), nil
	}
	return NewArrayValue([]Value{bytesPiece(elems[:at]), bytesPiece(elems[at : at+n]), bytesPiece(elems[at+n:])}, false), nil
}

// ---------------------------------------------------------------------------
// The callback members: for_each, map, flat_map, reduce. A per-element callback is f/1(octet) or
// f/2(index, octet); reduce's is f/2(acc, octet) or f/3(acc, index, octet).
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// The add and edit members: chunk, slice_view, splice, insert, concat, concat_first, push, push_first (slice is
// the Slice hook's member spelling). concat/concat_first take what + takes — text or a symbol, joined in argument
// order (`bytes ...xs`); splice's inserts are `bytes | byte` (a run, or one octet — an int octet and a bool
// included); push/push_first/insert take exactly one octet per argument (`byte ...items`). An array argument raises
// everywhere: the caller spreads it.
// ---------------------------------------------------------------------------

// bytesAddItems reads text content in argument order (concat's operands once checked, splice's inserts once
// checked by bytesItems): a run joins its octets, an element — a byte, a rune (its UTF-8 octets), an int octet, a
// bool's 0 / 1 — is its octets. They are appended to dst (the caller's buffer: the result itself, a twin's stack
// array, or nil for a fresh slice). When dst has no room for their bound (bytesItemsBound — a spread of one shared
// text makes them far more than the run holds), the bound is held to seq.MaxSequenceLen, charged and grown once up
// front; a caller that sized dst for the bound has charged it already. The caller charges the rest of its result.
func bytesAddItems(vm VM, dst []byte, name string, args []Value) ([]byte, error) {
	if bound := bytesItemsBound(args); bound > int64(cap(dst)-len(dst)) {
		n, err := chargeSum(vm, name, bound, BytesFootprint)
		if err != nil {
			return nil, err
		}
		dst = slices.Grow(dst, n)
	}
	return bytesAppendItems(dst, name, args)
}

// bytesAppendItems is bytesAddItems' encoding alone: the items appended to dst, which the caller has sized for
// their bound (bytesItemsBound) and charged.
func bytesAppendItems(dst []byte, name string, args []Value) ([]byte, error) {
	for _, a := range args {
		var err error
		if dst, err = bytesAppendMatchArg(dst, name, a); err != nil {
			return nil, err
		}
	}
	return dst, nil
}

// bytesItemsBound answers an upper bound of the octets bytesAppendItems appends for args, read without encoding
// them: exact for octets, bytes and string runs, four per symbol of a rune or a runes run (UTF-8's widest), one for
// an int or a bool octet — so a buffer grown for it is never grown again.
func bytesItemsBound(args []Value) int64 {
	n := int64(0)
	for _, a := range args {
		switch a.Type {
		case value.Bytes:
			n += int64(len((*Bytes)(a.Ptr).Elements))
		case value.String:
			n += int64(len(*(*string)(a.Ptr)))
		case value.Runes:
			n += 4 * int64(len((*Runes)(a.Ptr).Elements))
		case value.Rune:
			n += 4
		default:
			n++
		}
	}
	return n
}

// octetRangeError is the refusal of an int given to the parameter param of name that stores it as one octet (a
// byte slot: push's, insert's, splice's items) outside [0, 255]: invalid_value naming the parameter, worded as the
// declared byte slot's store.
func octetRangeError(name, param string, n int64) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s %s", name, param, byteRangeDetail(n)))
}

// byteItems reads the items of push, push_first and insert (+ _in_place) on bytes, declared `byte ...items`: each
// argument exactly one octet, as a declared byte slot stores it — a byte; an int in [0, 255] or a bool (0 / 1) (an
// int outside it raises invalid_value); a rune that is ASCII or an octet escape (another rune raises invalid_value:
// its octets are several). Any other type is refused, worded as the slot's: a piece of text with the hint naming
// the member that adds text (pushTextHint), an array with the call that spreads it — s.name(xs...), or with call
// (`(i, xs...)`, insert's) the whole parameter list. The octets are appended to dst (the caller's buffer: the
// result itself, or a twin's stack array), so reading them allocates nothing of its own.
func byteItems(dst []byte, name string, args []Value, call string) ([]byte, error) {
	for i, a := range args {
		param := seq.ArgName(i, "items")
		switch a.Type {
		case value.Byte:
			dst = append(dst, byte(a.Data))
			continue
		case value.Int, value.Bool:
			n := int64(a.Data)
			if n < 0 || n > 255 {
				return nil, octetRangeError(name, param, n)
			}
			dst = append(dst, byte(n))
			continue
		case value.Rune:
			b, ok := a.AsByte()
			if !ok {
				return nil, errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s %s", name, param, runeOctetDetail(a)))
			}
			dst = append(dst, b)
			continue
		}
		e := paramTypeError(name, param, byteTypeName, a)
		switch a.Type {
		case value.Array:
			if call == "" {
				e.Hint = errs.AsError(seq.ErrArrayArgument(name, byteTypeName, "s."+name)).Hint
			} else {
				e.Hint = errs.AsError(seq.ErrArrayArgumentCall(name, byteTypeName, "s", call)).Hint
			}
		case value.String, value.Runes, value.Bytes:
			if h := pushTextHint(name); h != "" {
				e.Hint = func() string { return h }
			}
		}
		return nil, e
	}
	return dst, nil
}

// bytesItems is the parameter check of splice's (+ _in_place) items on bytes, declared `bytes | byte ...items`: text
// or a symbol (isTextValue: a rune its UTF-8 octets), or one octet — an int in [0, 255] (else invalid_value), a bool
// (0 / 1); any other type is refused, worded as the slot's, an array with the hint to spread it into the call.
func bytesItems(name string, args []Value) error {
	for i, a := range args {
		if isTextValue(a) || a.Type == value.Bool {
			continue
		}
		if a.Type == value.Int {
			if n := int64(a.Data); n < 0 || n > 255 {
				return octetRangeError(name, seq.ArgName(i, "items"), n)
			}
			continue
		}
		e := paramTypeError(name, seq.ArgName(i, "items"), bytesTypeName+" | "+byteTypeName, a)
		if a.Type == value.Array {
			e.Hint = errs.AsError(seq.ErrArrayArgumentCall(name, bytesTypeName, "s", "(start, n, xs...)")).Hint
		}
		return e
	}
	return nil
}

// pickOctetFill is memberPick's reader of bytes' `bytes default`: exactly one octet (oneOctet), filling a miss as
// one byte.
func pickOctetFill(name string) func(Value) ([]Value, error) {
	return func(d Value) ([]Value, error) {
		b, err := oneOctet(name, "default", "", "", d, nil)
		if err != nil {
			return nil, err
		}
		return []Value{ByteValue(b)}, nil
	}
}

// bytesDeduped answers the elements with each run of equal neighbors collapsed to one.
func bytesDeduped(vm VM, name string, elems []byte) ([]byte, error) {
	if err := Charge(vm, name, BytesFootprint(len(elems))); err != nil { // the result's capacity: every octet
		return nil, err
	}
	out := make([]byte, 0, len(elems))
	for i, e := range elems {
		if i == 0 || e != elems[i-1] {
			out = append(out, e)
		}
	}
	return out, nil
}

// bytesCompactDeduped is the body of dedup_in_place: bytesDeduped's answer, compacted into elems, the receiver's
// own storage; it answers the new length. The element last kept equals the original previous one.
func bytesCompactDeduped(elems []byte) int {
	w := 0
	for i, e := range elems {
		if i == 0 || e != elems[w-1] {
			elems[w] = e
			w++
		}
	}
	return w
}

// bytesUniqueElements answers the elements without repeats, each kept at its first occurrence.
func bytesUniqueElements(vm VM, name string, elems []byte) ([]byte, error) {
	if err := Charge(vm, name, BytesFootprint(len(elems))); err != nil { // the result's capacity: every octet
		return nil, err
	}
	out := make([]byte, 0, len(elems))
	var seen [256]bool
	for _, e := range elems {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out, nil
}

// bytesCompactUnique is the body of unique_in_place: bytesUniqueElements' answer, compacted into elems, the
// receiver's own storage; it answers the new length.
func bytesCompactUnique(elems []byte) int {
	w := 0
	var seen [256]bool
	for _, e := range elems {
		if !seen[e] {
			seen[e] = true
			elems[w] = e
			w++
		}
	}
	return w
}

// bytesTypeContains is the `in` operator: contains narrowed to one operand — text or a symbol, as its OCTETS,
// matched as a run; an int and a bool are no text (an int names the octet's spelling, byte(n), where it is one);
// a function raises.
func bytesTypeContains(_ VM, v Value, e Value) (bool, error) {
	if IsFunctionValue(e) {
		return false, inTestRefusal(true)
	}
	if e.Type == value.Array {
		return false, seq.ErrArrayArgument("in", octetArgKind, "s.contains")
	}
	if e.Type == value.Int {
		return false, intInBytesError(e)
	}
	if e.Type == value.Enum {
		return false, enumInTextError(octetArgKind, e)
	}
	if !isTextValue(e) {
		return false, errs.NewInvalidArgumentTypeError("in", "argument", octetArgKind, e.TypeName())
	}
	return bytes.Contains((*Bytes)(v.Ptr).Elements, bytesOctets(e)), nil
}
