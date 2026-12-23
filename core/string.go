package core

import (
	"bytes"
	"encoding/gob"
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"strings"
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

const stringTypeName = value.StringName

func NewStaticStringValue(s *string) Value {
	return Value{Type: value.String, Immutable: true, Data: uint64(text.TextRuneCount(*s)), Ptr: unsafe.Pointer(s)}
}

// NewStaticStringValueCounted is NewStaticStringValue with a precomputed rune count
func NewStaticStringValueCounted(s *string, runeLen int64) Value {
	return Value{Type: value.String, Immutable: true, Data: uint64(runeLen), Ptr: unsafe.Pointer(s)}
}

func NewStringValue(s string) Value {
	return Value{Type: value.String, Immutable: true, Data: uint64(text.TextRuneCount(s)), Ptr: unsafe.Pointer(&s)}
}

// newStringValueCounted skips the rune recount where the caller already knows it (substring/slice paths).
func newStringValueCounted(s string, runeLen int64) Value {
	return Value{Type: value.String, Immutable: true, Data: uint64(runeLen), Ptr: unsafe.Pointer(&s)}
}

// stringASCIIFastPath reports the fast path: every octet is ASCII, so byte offsets are symbol offsets and
// indexing/slicing stay O(1). It deliberately does NOT compare the rune count to the byte count — an
// undecodable octet also decodes to one symbol from one octet, so that test passes for text the fast path
// would then read wrongly (it would answer rune(0xFF) where every other operation answers the escape).
func stringASCIIFastPath(_ Value, s string) bool {
	return text.IsASCIIText(s)
}

// Immutable Unicode text.
//
// ## Overview
//
// A `string` is a sequence of **symbols** (Unicode code points). The symbol is the element everywhere on the
// type: `len()` counts symbols, `s[i]` yields a `rune`, `s[i:j]` slices at symbol boundaries, and every member
// offset — `index()`, `slice()`, `splice()`, `insert()` — is symbol-based.
//
// ```go
// "héllo".len()        // => 5 — symbols, not bytes
// "héllo"[1]           // => 'é' — a rune
// "héllo"[1:3]         // => "él"
// "abc"[-1]            // => 'c' — negative indices count from the end
// "abc"[?5]            // => undefined — the soft read answers a miss with undefined
// "кавун".len()        // => 5
// "héllo"[0, 1, 4]     // => ['h', 'é', 'o'] — a key list answers an array of runes
// "héllo"[0..2]        // => ['h', 'é'] — so does a range of keys; the slice is "héllo"[0:2]
// "abc"[?[0, 5]]       // => ['a', undefined]
// "abc"[0, 5]          // Error: index_out_of_bounds
// ```
//
// Symbols are code points, **not** grapheme clusters. A flag emoji is two regional-indicator symbols; a
// combining sequence is a base symbol plus combining marks. What a reader perceives as one character can be
// several symbols:
//
// ```go
// "🇺🇦".len()          // => 2 — two regional indicators
// "e\u0301".len()     // => 2 — é written as e + U+0301 (combining acute)
// ```
//
// **Storage and cost.** A `string` is stored as compact UTF-8 with a cached symbol count and an ASCII fast
// path: indexing and slicing are O(1) on pure-ASCII strings and O(n) worst case on multibyte content. For heavy
// positional work on non-ASCII text, convert to [`runes`](kavun:type/runes) first — `runes` is the O(1)-indexing,
// materialized form of the same text.
// Members whose answer depends on the ends of the text or on the argument alone — `first`/`last`, the anchored pair
// and their `remove_` twins, the `trim` family, the pads, and `contains`/`count`/`index`/`index_last`/`replace` —
// read the text in place and never decode the whole receiver; the members that visit or rebuild every symbol decode
// it once per call.
//
// **Immutability.** A `string` is immutable by construction. It is the only sequence type with no mutating
// member at all: no `_in_place` twins, and no `slice_view`/`chunk_view` (on an immutable value sharing is
// unobservable, so `slice` *is* the view). Element assignment raises:
//
// ```go
// s := "abc"
// s[0] = 'x'           // Error: not_assignable: type string does not support assignment
// s[0, 1] = "xy"       // Error: not_assignable — the multi-write writes nothing either
// ```
//
// A `string` literal is a compile-time constant as well: its content is fixed in the source, so the compiler
// stores it once in the bytecode's static pool and every evaluation loads that one shared value. For `string`
// this is invisible — the type has no mutating member either way — but it is the same mechanism that makes
// `b"..."` and `u"..."` immutable *constants* of otherwise mutable types, and the reason all three short forms
// exist: text written down in a program is usually constant text. See [Constant literals and constructed
// literals](kavun:doc/language#constant-literals-and-constructed-literals); when you want a mutable buffer of the
// same content, construct one — `runes("abc")` or `bytes("abc")`.
//
// **`string` and `runes` are semantically interchangeable** — the same text, the same member surface, the same
// operator behavior, and they compare equal on equal content (`"ab" == u"ab"` is `true`). The difference is
// storage (UTF-8 vs. a symbol array) and mutability. Choose `string` by default; choose `runes` when you need
// in-place mutation or guaranteed O(1) indexing.
//
// Every transforming member returns a new `string`; partitioning members (`split`, `split_if`, `split_once`,
// `split_once_if`, `separate`, `separate_if`, `split_lines`, `chunk`, `cut`) return an `array` of strings.
//
// The edge members `first([d])`, `last([d])`, `min([d])` and `max([d])` answer a `rune`; an empty string has no edge
// to give, so without the optional trailing default they raise `not_found`. The default is what is answered in place
// of the edge: a `rune` (an `int` code point and a `byte` convert, as a declared `rune` takes them) or `undefined`;
// another type raises `invalid_argument_type`, whether the string is empty or not:
//
// ```go
// "abc".first()        // => 'a'
// "".first()           // Error: not_found: (first) empty sequence
// "".first('?')        // => '?'
// "".first(undefined)  // => undefined
// "banana".min()       // => 'a'
// "banana".max()       // => 'n'
// "".first("?")        // Error: invalid_argument_type — the default is a rune, not text
// "ab".first(len)      // Error: invalid_argument_type — the default is a rune, never a function
// ```
//
// A function given as the default raises at the argument, on a non-empty string too: a test is
// [`first_if`](#first_if) / [`last_if`](#last_if); to compare by a function, `s.array().min_by(fn)`.
//
// The parsing conversions (`int`, `float`, `decimal`, `bool`, `time`, `date`, `nanoseconds`) follow the uniform
// failure policy: a valid result or a catchable raise, and with the optional trailing default — a value of the
// conversion's type, or `undefined` (`"x".int(0)`, `"x".int(undefined)`; `"x".int("0")` raises
// `invalid_argument_type`) — the default when the text does not parse. A malformed `time`/`date` layout is the
// caller's error, not the data's, and raises even with a default. The re-representations `runes()`, `bytes()` and
// `array()` are total — they cannot fail — so their default, of the same rule, is never used.
//
// ## Literals
//
// ```go
// s := "hello"
// esc := "line1\nline2 \"quoted\" \u00a0"   // escape sequences
// raw := r"C:\Users\Bob \d+"                 // raw string: backslashes literal
// uni := u"кавун"                             // a runes literal — same text, runes type
// ```
//
// The free `string(x)` constructor is the conversion — the free spelling of `x.string()`. The two-argument
// `string(x, n)` is the count form: the conversion repeated `n` times, `string(x).repeat(n)`:
//
// ```go
// string()             // => ""
// string("ab", 2)      // => "abab" — the count form: string(x).repeat(n)
// string('x', 3)       // => "xxx"
// string(65, 2)        // => "6565" — the conversion first: string(65) is "65"
// ```
//
// F-strings interpolate expressions and format specs into a `string`: `f"n={n:5d}"`. See
// [f-strings](kavun:doc/f_strings) and the [format mini-language](kavun:doc/format_mini_language).
//
// ## Operators
//
// | operator | meaning |
// | --- | --- |
// | `+` | exactly `concat(x)`: concatenation of text content |
// | `-` | **not defined** — raises `invalid_binary_operator` whatever the operand (an `undefined` operand raises with its own guidance); removal is [`remove`](#remove) |
// | `*` | `repeat(n)`: the right operand is a **count**, not text — an `int`, a `byte`, or a `bool` (0 / 1); a negative count raises `invalid_value`; text, a `float`, a `decimal` (whatever their value) and any other type raise `invalid_binary_operator`. No reflected direction — `n * s` raises |
// | `==` `!=` | content equality: `string`, `runes` and `bytes` with the same text are equal, and so is a `rune` or a `byte` to its one-symbol text; text is never equal to a number or a `bool` (`s == 1` is `false` for an untyped `s` holding `"1"`; `"1" == 1` is a compile error where both types are known) |
// | `<` `<=` `>` `>=` | lexicographic by symbol |
// | `x in s` | membership — runs `contains`' value readings: text, a `rune`, a `byte`; an `int` raises (not every int is a code point: `rune(n) in s`) |
// | `s[i]` | the symbol at `i`, as a `rune`; `i` is an int position, converted per type only (an `int`, a `byte`, a `bool` as 0 / 1); text, a `float`, a `decimal` and any other type raise `invalid_index_type`; [`get`](#get) is its member twin |
// | `s[?i]` | the soft read: a position outside the string answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) |
// | `s[i:j]` | symbol-boundary slice, a `string`; each bound (and a step) is an int position like `i`, so `s[i:j]` reads them as `s.slice(i, j)` does. Strict: a bound outside `-len … len`, or bounds against the step's direction, raise `index_out_of_bounds` |
// | `s[?i:?j]` | the slice with soft bounds: a `?` bound out of range is clamped, and reversed bounds answer `""` |
// | `s@(i, j, …)` | the subset access: a new **string** of the symbols at the keys, in key order (`"hello"@(4, 0)` is `"oh"`, `s@(0..2)` is `s[0:2]`) — the key list of `s[…]`, a soft miss left out, the symbols joined as octets as `+` joins them; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) |
// | `s[i, j, …]`, `s[i,]` | an **array** of the runes at the keys (one key and a comma: an array of one), each read as `s[i]`; an `array` or a `range` key is a list of positions (`s[0..2]` is `s[0, 1]`); `?` marks a key soft, or every key of a list; `s.get([i, j])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) |
// | `s[i] = v`, `s[i, j, …] = v` | **not defined** — a string has no assignable parts: both raise `not_assignable` (the multi-write with an empty key list too); build a new string instead |
//
// Both operands must carry **text content**. The **receiver (left operand) decides the result type**; a scalar
// on the left takes the sequence's type:
//
// ```go
// "ab" + "cd"          // => "abcd"
// "ab" + u"cd"         // => "abcd" — string — the left operand decides
// u"ab" + "cd"         // => u"abcd" — runes on the left
// "ab" + bytes("cd")   // => "abcd" — the bytes decode; the decode never fails
// b'a' + "bc"          // => "abc" — scalar left takes the sequence's type
// 'é' + "bc"           // => "ébc"
// "abc" + b'\xff'      // => "abc\xff" — the octet, as + bytes([255]) adds it
// "ab" + 1             // Error: invalid_binary_operator: operators never take int — arithmetic keeps its reading
// "ab" + 1.5           // Error: invalid_binary_operator
// "ab" + true          // Error: invalid_binary_operator
// "ab" + ["cd"]        // Error: invalid_binary_operator: string + array — spread the pieces: "ab".concat(xs...)
// "ab".concat("cd", 'e')   // => "abcde" — + spelled as a member: the same operands, several at once
// ```
//
// `-` is not defined on a string — what `"banana" - "an"` removes has no one reading — so removal is spelled with
// the member:
//
// ```go
// "banana" - "na"      // Error: invalid_binary_operator: string - string — hint: - is not defined on a collection: use remove
// "banana".remove("na")    // => "ba" — every occurrence, leftmost non-overlapping
// ```
//
// `*` repeats:
//
// ```go
// "-" * 20             // => "--------------------" — the count form of repeat
// "ab" * true          // => "ab" — a bool is the count 0 / 1
// "ab" * 2.0           // Error: invalid_binary_operator: string * float — a float is no count, whole or not
// "ab" * "2"           // Error: invalid_binary_operator: string * string — nor is text: write s.repeat(int(n))
// "ab".repeat(int("2"))    // => "abab"
// 2 * "ab"             // Error: invalid_binary_operator: int * string   (no reflected direction)
// ```
//
// `in` accepts exactly the values `contains` accepts and raises on anything else — a function raises, because
// an operator operand is always a value, never a test:
//
// ```go
// 'a' in "abc"                       // => true
// "bc" in "abc"                      // => true
// b'a' in "abc"                      // => true — a byte is an octet of text
// 97 in "abc"                        // Error: invalid_argument_type — an int is no text: write rune(97) in s
// 1.5 in "abc"                       // Error: invalid_argument_type
// (func(c) { return true }) in "abc" // Error: invalid_value — the test spelling is contains_if(f)
// ```
//
// Comparisons are lexicographic by symbol, not by length:
//
// ```go
// "abc" < "abd"        // => true
// "b" > "aaaa"         // => true
// ```
//
// ## Argument dispatch
//
// Every member and operator on `string` reads its arguments the same way. An argument is accepted iff it is
// **text content encoded into the receiver's representation**:
//
// | argument | reading |
// | --- | --- |
// | `string` / `runes` | text, verbatim — a contiguous **run** |
// | `bytes` | decoded as UTF-8; **total** — an octet that is not a symbol becomes its [escape](#undecodable-octets) |
// | `rune` | itself — one symbol |
// | `byte` | its octet, as `bytes([b])` — one symbol in ASCII, its [escape](#undecodable-octets) above |
// | `int` | raises on the match members and the operators (`s.contains(97)`, `97 in s`: not every int is a code point — write `rune(n)`), and on `concat`, which is `+`; the adding members `push`, `push_first`, `insert` and `splice` store it as one symbol iff a valid code point |
// | `bool` / `float` / `decimal` | raise — a number as text is ambiguous (`65` could be `"65"` or `'A'`) |
// | `int` / `byte` / `bool` (`*` only) | a repeat **count**, as `s.repeat(n)` counts, a negative count raising `invalid_value`; text, a `float` or a `decimal` raises `invalid_binary_operator`; there is no reflected `n * s` |
// | `array` / `range` / `dict` / callables / `undefined` | raise — the text family is closed (an `undefined` operand raises through every operator, with its own guidance) |
//
// The value forms of the match members (`contains`, `count`, `index`, `index_last`, `keep`, `remove`, `separate`,
// `replace`, `split`, `split_once`, …) share one argument menu (only `trim` and `split` have a default — the
// [contextual default](#contextual-defaults), whitespace ∪ NUL; the others require their argument; the `trim` set
// takes one symbol per argument):
//
// - **`string`/`runes`/`bytes`** — a contiguous run;
// - **`rune`/`byte`** — one element (a byte is its octet: ASCII as its symbol, above it its
// [escape](#undecodable-octets)); an `int` raises — not every int is a code point, so `rune(n)` is written;
// - **variadic** — a set: any of the arguments matches. A symbol is a run of one, so a set mixes symbols and runs
// freely; runs match leftmost-longest.
// - **`array`** — raises: one argument is one thing, and a member never unpacks a collection. A set held in an
// array is spread at the call (`s.contains(xs...)`), and the message says so.
//
// The members declare this menu: a parameter that is a piece of the text (`contains`' `x`, the `trim` set, the pad
// fill, `replace`'s `old` and `new`, the separators, …) is declared `string`, which takes text, a `rune` and a `byte`
// and refuses every other type with `invalid_argument_type` naming the parameter; one that is exactly one symbol
// (the `trim` set, the pad fill, `contains_only`'s arguments, `pick`'s default) also takes text of one symbol, and
// raises `invalid_value` on text of another length. `push`, `push_first` and `insert` add elements, declared
// `rune` (a `rune`, an `int` code point, a `byte`); `splice`'s items are text or a symbol, `string | rune`.
//
// ```go
// "abc".trim("a", u"c")   // => "b" — text of one symbol is the symbol
// "abc".trim("ab")        // Error: invalid_value — one symbol per argument
// "abc".contains(97)      // Error: invalid_argument_type: (contains) argument x expects type string, got int
// "ab".push("c")          // Error: invalid_argument_type — push adds one element: a rune
// ```
//
// A function is never a value to match: `contains`, `contains_only`, `count`, `index`, `index_last`, `keep`,
// `remove`, `separate`, `trim` / `trim_start` / `trim_end`, `replace` (its `old`), `split` and `split_once` raise on
// one, naming their test form — `contains_if`, `contains_only_if`, `count_if`, `index_if`, `index_last_if`,
// `keep_if`, `remove_if`, `separate_if`, `trim_if` / `trim_start_if` / `trim_end_if`, `replace_if`, `split_if`,
// `split_once_if` — which takes exactly one test; it gets the element, or `(index, element)` when it does not
// accept one argument ([callbacks](#callbacks)). `first_if` / `last_if` answer the symbol that passes, and
// `take_while` / `drop_while` cut at the first that fails. The quantifiers `any`, `all`, `none` take only a test.
//
// ```go
// "abc".contains('x', 'b')                       // => true — element set
// "abc".count_if(func(i, c) { return i > 0 })    // => 2 — accepts two, not one: gets (index, element)
// "abcd".remove("ab", "abc")                     // => "d" — run set; at a tie the longest run wins
// "banana".remove("na", 'b')                     // => "a" — a symbol is a run of one: a set mixes them
// "abc".remove("a", func(c) { return true })     // Error: invalid_argument_type: a function is a test — remove_if
// "abc".remove(["a", "b"])                       // Error: invalid_argument_type: to pass several, spread it
// "abc".remove(["a", "b"]...)                    // => "c"
// ```
//
// The one exception is the **add side** (`concat`/`concat_first`), where operands mix freely in order, each one
// what `+` takes: `x.concat("ab", 'c')` ≡ `x + "ab" + 'c'`. An `int` is no operand there — one symbol by code
// point is `push`.
//
// Run matching is leftmost and non-overlapping: `"aaa".count("aa")` is `1`.
//
// ## Undecodable octets
//
// Text that is not valid UTF-8 is data too — a file off disk, a legacy export, a truncated frame. So **every
// conversion among `byte`, `bytes`, `string` and `runes` is total and lossless**: nothing raises, nothing is
// substituted, and the octets you started with are the octets you get back.
//
// An octet no decoder can read as a symbol becomes its own reserved rune — **U+DC80–U+DCFF, one per octet
// 0x80–0xFF** — and encoding turns that rune straight back into the octet it came from.
//
// ```go
// b := bytes([0x61, 0xFF, 0x62])  // 'a', a stray octet, 'b'
// s := b.string()                 // no raise
// s.len()                         // => 3 — the octet is one symbol
// s[1].int()                      // => 56575 — U+DCFF, the escape for 0xFF
// s.bytes() == b                  // => true
// s.runes().bytes() == b          // => true — through runes and back, unchanged
// ```
//
// Asking, and repairing:
//
// ```go
// s := bytes([0x61, 0xFF, 0x62]).string()
// s.is_utf8()                     // => false — some symbol is an escape
// "abc".is_utf8()                 // => true
// s[1].is_utf8()                  // => false — this one
// s[1].byte()                     // => byte(255) — the escape converts back to its octet
// s.replace(s[1], '?')            // => "a?b"
// s.keep_if(c => c.is_utf8())    // => "ab"
// ```
//
// **Spelling one in source.** A `string` literal holds octets, so it writes the octet: `"\xff"`. A rune literal
// and a runes literal hold symbols, so they write the escape rune: `'\udcff'`, `u"\udcff"` (or `\U0000DCFF`).
// `"\udcff"` is a parse error that names `\xff` as the spelling to use; every other surrogate (`\ud800`,
// `\udc7f`, ...) is a parse error in every literal, and `bytes`/`byte` literals take only `\xNN`. The `v` render of
// each type writes these same spellings, so it always reads back as the value it came from.
//
// ```go
// "\xff"[0] == '\udcff'          // => true
// "\xff".runes() == u"\udcff"     // => true
// "\xff".runes().format("v")      // => "u\"\\udcff\""
// ```
//
// **Why this range, and why it cannot go wrong.** Only an octet ≥ 0x80 can ever be undecodable — an ASCII octet
// is always a symbol — so 128 values suffice. Every undecodable octet decodes with width 1, so *n* bad octets
// always become *n* escapes. And U+DC80–U+DCFF are low surrogates: never Unicode scalar values, so well-formed
// text can never produce one and an escape can never be mistaken for content. (The scheme is Python's
// `surrogateescape`, PEP 383; Rust's WTF-8 answers the same problem the same way.)
//
// **A string is its octets, so building one joins octets.** Every member and operator that builds a string — `+`,
// `concat`, `concat_first`, `push`, `replace`, `pad_start`/`pad_end`, f-strings — concatenates the octets, and the result is
// read afresh: escapes whose octets meet to complete a sequence read as the one symbol they spell.
// [`runes`](kavun:type/runes) holds symbols, so the same building keeps them apart; the octets are the same either
// way.
//
// ```go
// a := bytes([0xE2, 0x82]).string() // two escapes: the first two octets of "₩"
// b := bytes([0xA9]).string()       // one escape: its last octet
// (a + b).len()                     // => 1 — the octets meet and read "₩"
// a + b == "₩"                      // => true
// a.runes().concat(b).len()         // => 3 — runes keeps the three escapes
// ```
//
// **The two places this is visible elsewhere.** A [`rune`](kavun:type/rune)'s domain is exactly what can be encoded
// — scalar values plus the 128 escapes — so `rune(0xDCFF)` exists while `rune(0xD800)` raises where it is written, and
// no conversion *out* of `rune`/`runes` can fail. And the boundary **out** of the language is not total: `json.encode`
// raises on text holding escapes, because JSON text is UTF-8 by definition. Encode the `bytes` instead (they go as
// base64), or repair the text first.
//
// ## Contextual defaults
//
// The set of `trim()`, `trim_start()` and `trim_end()` (and their `_in_place` twins) and the separators of `split()`
// default to **whitespace ∪ NUL** — for `string`, NUL plus the Unicode `White_Space` class — and the fill of
// `pad_start`/`pad_end` (and their twins) defaults to the space. Every other member of the match family
// requires its argument; a whitespace test is spelled with [`rune.is_space`](kavun:type/rune/is_space), which agrees
// with the default set except on NUL.
//
// Being the Unicode class, it includes the non-breaking space and every other Unicode space — not just ASCII
// whitespace:
//
// ```go
// "\u00a0x".trim()     // => "x" — the NBSP is whitespace
// "\x00x\x00".trim()   // => "x" — NUL is in the default set
// " a\tb ".remove_if(func(c) { return c.is_space() })   // => "ab"
// ```
//
// `bytes` projects the same set into its element domain (ASCII whitespace ∪ NUL — all the whitespace an octet can
// express); the sets agree wherever the domains overlap.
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
// "abc".count_if(func(i, c) { return i > 0 })            // => 2 — accepts two, not one
// "abc".index_if(func(c, ...rest) { return c == 'b' })  // => 1 — accepts one: the element
// "abcd".keep_if("bd".contains)                         // => "bd"
// "abc".reduce("", (s, c) => c + s)                      // => "cba"
// ```
//
// ## Destructuring
//
// A string destructures by position, one symbol per position: a plain target binds a `rune`, a rest target a string
// (see [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)). Fixed-width fields
// are cut first ([`cut`](kavun:type/string/cut), [`cut_exact`](kavun:type/string/cut_exact)), then unpacked:
//
// ```go
// first, ...rest := "hello"
// first                           // => 'h'
// rest                            // => "ello"
// y, m, d := "20261201".cut_exact(4, 2, 2)
// [y, m, d]                       // => ["2026", "12", "01"]
// ```
//
//kavun:type string

// TypeString is a string type descriptor.
var TypeString = ValueTypeDescr{
	Name:                ConstHook(stringTypeName),                                              // PURE by contract
	String:              func(v Value) string { return strconv.Quote(*(*string)(v.Ptr)) },       // PURE by contract
	Format:              stringTypeFormat,                                                       // PURE by contract
	Interface:           func(v Value) any { return *(*string)(v.Ptr) },                         // PURE by contract
	EncodeJSON:          stringTypeEncodeJSON,                                                   // PURE by contract
	EncodeBinary:        stringTypeEncodeBinary,                                                 // PURE by contract
	DecodeBinary:        stringTypeDecodeBinary,                                                 // IMPURE by contract (mutates target)
	IsTrue:              func(v Value) (bool, error) { return len(*(*string)(v.Ptr)) > 0, nil }, // PURE by contract
	IsIterable:          ConstHook(true),                                                        // PURE by contract
	Iterator:            stringTypeIterator,                                                     // PURE by contract (constructs fresh iterator)
	Len:                 func(v Value) int64 { return int64(v.Data) },                           // PURE by contract — symbols, not bytes; the count is cached at construction
	Equal:               stringTypeEqual,                                                        // PURE by contract
	BinaryOp:            stringTypeBinaryOp,                                                     // PURE by contract
	AccessIndex:         stringTypeAccessIndex,                                                  // PURE by contract
	AccessIndexMany:     stringTypeAccessIndexMany,                                              // PURE by contract
	Gather:              stringTypeGather,                                                       // PURE by contract
	Positional:          true,
	AccessNamedProperty: PropertyByLookup,                                                                                      // PURE by contract
	Contains:            stringTypeContains,                                                                                    // PURE by contract
	Slice:               stringTypeSlice,                                                                                       // PURE by contract
	SliceStep:           stringTypeSliceStep,                                                                                   // PURE by contract
	AsBool:              func(v Value) (bool, bool) { return conv.ParseBool(*(*string)(v.Ptr)) },                               // PURE by contract
	AsInt:               stringTypeAsInt,                                                                                       // PURE by contract
	AsFloat:             stringTypeAsFloat,                                                                                     // PURE by contract
	AsDecimal:           stringTypeAsDecimal,                                                                                   // PURE by contract
	AsTime:              stringTypeAsTime,                                                                                      // PURE by contract
	AsDate:              func(v Value) (civil.Date, bool) { d, err := ParseDateText(*(*string)(v.Ptr)); return d, err == nil }, // PURE by contract
	AsString:            func(v Value) (string, bool) { return *(*string)(v.Ptr), true },                                       // PURE by contract
	AsRunes:             func(v Value) ([]rune, bool) { return text.DecodeText(*(*string)(v.Ptr)), true },                      // PURE by contract
	AsBytes:             func(v Value) ([]byte, bool) { return []byte(*(*string)(v.Ptr)), true },                               // PURE by contract
	AsArray:             stringTypeAsArray,                                                                                     // PURE by contract

	Methods: stringMethods,
}

// PURE by contract
func stringTypeEncodeJSON(v Value) ([]byte, error) {
	o := (*string)(v.Ptr)
	// JSON text is UTF-8 by definition, so an octet that is not a symbol has nowhere to go here. It
	// raises rather than emitting a byte no parser can read back or silently becoming U+FFFD: the
	// conversions inside the language are total, the boundary OUT of the language is not, and a script
	// asks with is_utf8() before it encodes. bytes.json() carries arbitrary octets, as base64
	if !text.TextIsValid(*o) {
		return nil, textJSONRefusal(v.TypeName())
	}
	return jsontext.AppendQuote(nil, *o)
}

// PURE by contract
func stringTypeEncodeBinary(v Value) ([]byte, error) {
	o := (*string)(v.Ptr)
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(*o); err != nil {
		return nil, fmt.Errorf("string: %w", err)
	}
	return buf.Bytes(), nil
}

// IMPURE by contract (mutates target)
func stringTypeDecodeBinary(v *Value, data []byte) error {
	buf := bytes.NewBuffer(data)
	dec := gob.NewDecoder(buf)
	var s string
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("string: %w", err)
	}
	*v = NewStringValue(s)
	return nil
}

// PURE by contract
func stringTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	o := (*string)(v.Ptr)
	if sp.Verb == 'v' {
		return strconv.Quote(*o), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(stringTypeName, sp, fspec.AlignLeft), nil
	}
	s, err := format.FormatStringLike(stringTypeName, sp, *o, false)
	if err != nil {
		return "", err
	}
	// a precision answers a piece of the receiver (`f"{s:.1}"`): the substring rule (SubstringOf) decides whether
	// it shares; the copy is already paid by the render's charge (ChargeFormat, before this hook), so no VM
	return SubstringOf(nil, stringTypeName, *o, s)
}

// stringTypeEqual: text equals text (runes and bytes answer the string pairings themselves) and the one-symbol text
// of a rune or a byte; never a number or a bool — a number's text depends on its format, so text against a number
// is false, not a conversion.
func stringTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.String, value.Byte, value.Rune:
		t, ok := other.AsString()           // identity for String, the one-symbol text of a rune or a byte
		return ok && *(*string)(v.Ptr) == t // no text form (a high octet) equals no string
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

func stringTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		switch other.Type {
		case value.Rune:
			switch op {
			case tokens.Add:
				l := text.EncodeRuneText(rune(other.Data))
				r := *(*string)(v.Ptr)
				if err := Charge(vm, op.String(), StringFootprint(len(l)+len(r))); err != nil {
					return Undefined, err
				}
				return NewStringValue(l + r), nil
			}
		case value.Byte:
			// a scalar on the left takes the sequence's type; the byte contributes its octet, exactly as
			// bytes([b]) would — building a string joins octets
			switch op {
			case tokens.Add:
				if err := Charge(vm, op.String(), StringFootprint(1+len(*(*string)(v.Ptr)))); err != nil {
					return Undefined, err
				}
				return NewStringValue(string([]byte{byte(other.Data)}) + *(*string)(v.Ptr)), nil
			}
		}
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	switch other.Type {
	case value.String:
		l := *(*string)(v.Ptr)
		r := *(*string)(other.Ptr)
		switch op {
		case tokens.Less:
			return BoolValue(l < r), nil
		case tokens.LessEq:
			return BoolValue(l <= r), nil
		case tokens.Greater:
			return BoolValue(l > r), nil
		case tokens.GreaterEq:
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
			src := *(*string)(v.Ptr)
			total, terr := seq.RepeatTotal(op.String(), n, len(src))
			if terr != nil {
				return Undefined, terr
			}
			if err := Charge(vm, op.String(), StringFootprint(total)); err != nil {
				return Undefined, err
			}
			return NewStringValue(strings.Repeat(src, n)), nil
		}
	}

	// + is concat's operator: it takes text or a symbol (textOperandString — never an int, whose operator reading
	// stays arithmetic), and the RECEIVER — the left operand — decides the result type. + joins the octets, as
	// concat does (a string is its octets)
	if op == tokens.Add {
		s, ok, err := textOperandString(other)
		if err != nil {
			return Undefined, err
		}
		if ok {
			if err := Charge(vm, op.String(), StringFootprint(len(*(*string)(v.Ptr))+len(s))); err != nil {
				return Undefined, err
			}
			return NewStringValue(*(*string)(v.Ptr) + s), nil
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

// PURE by contract — x@(k1, …, kn): the kept symbols joined into a new string, in key order. A string is its
// octets: escapes of undecodable octets join as octets, as "+" joins them.
func stringTypeGather(vm VM, _ Value, _ []Value, vals []Value, kept []bool) (Value, error) {
	n := keptCount(kept)
	if err := Charge(vm, "subset", RunesFootprint(n)+StringFootprint(n)); err != nil { // the symbols, then the text
		return Undefined, err
	}
	return NewStringValue(text.EncodeText(keptRunes(vals, kept))), nil
}

// PURE by contract
func stringTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	s := *(*string)(v.Ptr)
	i, ok, err := readIndex(index, int64(v.Data))
	if !ok {
		return Undefined, false, err
	}
	// s[i] is the i-th SYMBOL and yields a rune — never a byte. An undecodable octet is one
	// symbol, its escape, exactly as iteration and .array() answer it
	if stringASCIIFastPath(v, s) {
		return RuneValue(rune(s[i])), true, nil
	}
	j := int64(0)
	for k := 0; k < len(s); {
		r, w := text.TextFirst(s[k:])
		if j == i {
			return RuneValue(r), true, nil
		}
		j++
		k += w
	}
	return Undefined, false, nil
}

// PURE by contract — x[k1, …, kn]: the symbols at the keys, as runes, read as stringTypeAccessIndex reads one. The
// text is decoded once for all the keys, not walked per key.
func stringTypeAccessIndexMany(v Value, keys []Value, vals []Value, found []bool) (int, error) {
	s := *(*string)(v.Ptr)
	n := int64(v.Data)
	var symbols []rune
	if !stringASCIIFastPath(v, s) {
		symbols = text.DecodeText(s)
	}
	missed := 0
	for i, k := range keys {
		j, ok, err := readIndex(k, n)
		if err != nil {
			return missed, err
		}
		switch {
		case !ok:
			vals[i], found[i] = Undefined, false
			missed++
			continue
		case symbols != nil:
			vals[i] = RuneValue(symbols[j])
		default:
			vals[i] = RuneValue(rune(s[j]))
		}
		found[i] = true
	}
	return missed, nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func stringTypeIterator(vm VM, v Value) (Value, error) {
	o := (*string)(v.Ptr)
	// the iterator holds the text decoded: a symbol each
	if err := Charge(vm, "for-in", RunesFootprint(int(v.Data))); err != nil {
		return Undefined, err
	}
	return NewRunesIteratorValue(text.DecodeText(*o)), nil
}

// PURE by contract
func stringTypeAsInt(v Value) (int64, bool) {
	o := (*string)(v.Ptr)
	i, err := strconv.ParseInt(*o, 10, 64)
	if err == nil {
		return i, true
	}
	return 0, false
}

// PURE by contract
func stringTypeAsFloat(v Value) (float64, bool) {
	o := (*string)(v.Ptr)
	return conv.ParseFloat(*o)
}

// PURE by contract
func stringTypeAsDecimal(v Value) (dec128.Dec128, bool) {
	o := (*string)(v.Ptr)
	if *o == "" { // dec128 reads the empty text as zero; empty text is no number
		return dec128.Dec128{}, false
	}
	d := dec128.FromString(*o)
	return d, !d.IsNaN()
}

// PURE by contract
func stringTypeAsTime(v Value) (time.Time, bool) {
	return parseTimeText(*(*string)(v.Ptr))
}

// PURE by contract
func stringTypeAsArray(v Value) ([]Value, bool) {
	o := (*string)(v.Ptr)
	rs := text.DecodeText(*o)
	arr := make([]Value, len(rs))
	for i, r := range rs {
		arr[i] = RuneValue(r)
	}
	return arr, true
}

// PURE by contract
// stringTypeContains is the `in` operator: every accepted operand is text content read as a run (contains(x) and
// x in s agree symbol for symbol, an undecodable octet included) — text, a rune or a byte; an int is no text (not
// every int is a code point), so it raises; a function raises. The empty run is contained everywhere.
func stringTypeContains(_ VM, v Value, e Value) (bool, error) {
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
	run, _, matchable, err := textMatchArg("in", e)
	if err != nil {
		return false, err
	}
	if len(run) == 0 {
		return true, nil
	}
	if !matchable {
		return false, nil
	}
	return text.FindRun(*(*string)(v.Ptr), run, false) >= 0, nil
}

// PURE by contract
func stringTypeSlice(vm VM, v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	str := *(*string)(v.Ptr)
	l := int(v.Data) // symbol count, not byte count

	i, j, err := ResolveSliceBounds("slice", s, e, soft, l)
	if err != nil {
		return Undefined, err
	}
	si, ei := int64(i), int64(j)
	// bounds are SYMBOL offsets: translate to byte offsets before slicing, so the result can never split a
	// multi-byte rune / be invalid UTF-8
	bs, be := runeSpanToByteSpan(v, str, si, ei)
	return substringValue(vm, "slice", str, int(bs), int(be), int(ei-si))
}

// PURE by contract
func stringTypeSliceStep(vm VM, v Value, s Value, e Value, stepVal Value, soft SliceSoft) (Value, error) {
	str := *(*string)(v.Ptr)
	l := int(v.Data) // symbol count, not byte count

	start, end, step, err := ResolveSliceStep(s, e, stepVal, soft, l)
	if err != nil {
		return Undefined, err
	}
	// stepping selects SYMBOLS — a byte-wise loop could slice a multi-byte rune apart and emit invalid UTF-8
	n := sliceStepCount(start, end, step)
	if stringASCIIFastPath(v, str) {
		if err := Charge(vm, "slice", StringFootprint(n)); err != nil {
			return Undefined, err
		}
		var b strings.Builder
		b.Grow(n)
		if step > 0 {
			for i := start; i < end; i += step {
				b.WriteByte(str[i])
			}
		} else {
			for i := start; i > end; i += step {
				b.WriteByte(str[i])
			}
		}
		return newStringValueCounted(b.String(), int64(n)), nil
	}
	// the symbols picked, then their text (the decoded receiver is the pass's own, bounded by what it holds)
	if err := Charge(vm, "slice", RunesFootprint(n)+StringFootprint(n)); err != nil {
		return Undefined, err
	}
	rs := text.DecodeText(str)
	result := make([]rune, 0, n)
	if step > 0 {
		for i := start; i < end; i += step {
			result = append(result, rs[i])
		}
	} else {
		for i := start; i > end; i += step {
			result = append(result, rs[i])
		}
	}
	return newStringValueCounted(text.EncodeText(result), int64(len(result))), nil
}
