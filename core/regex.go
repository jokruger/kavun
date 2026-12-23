package core

import (
	"encoding/json/jsontext"
	"fmt"
	"regexp"
	"regexp/syntax"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

// regex is a compiled regular expression (RE2 syntax, Go's regexp). It is a heap scalar: Ptr points to a Regex,
// which holds the *regexp.Regexp — safe for concurrent use, never written through, so the value is immutable — and
// the anchored form the whole-text members use, compiled on first use. Its source is its identity: two regexes are
// equal when their sources are, and the source is what its text conversions, JSON and the binary codec carry.

const regexTypeName = value.RegexName

// Regex is a regex value's body: the compiled expression and, compiled once on first use, its anchored form — the
// parsed expression between \A and \z — for is_full_match / match_full (Go's leftmost-first search can miss a
// whole-text match an alternation allows: `a|ab` on "ab" finds "a").
type Regex struct {
	re       *regexp.Regexp
	size     int64    // what the compiled program holds, estimated (regexCompileSize) when the run compiled it; 0: a constant or a host's
	mark     heldMark // the memory walk's visit mark (core/held.go)
	fullOnce sync.Once
	fullDone atomic.Bool // set once fullOnce has run: the anchored form needs no charge any more
	full     *regexp.Regexp
	fullErr  error
}

// RegexValue wraps a compiled expression. The value shares r and only reads it: a host builds r with
// regexp.Compile (Perl syntax, as regex(s) compiles) and must not call a mutating method such as Longest on it
// afterwards.
func RegexValue(r *regexp.Regexp) Value {
	return Value{Type: value.Regex, Immutable: true, Ptr: unsafe.Pointer(&Regex{re: r})}
}

// NewStaticRegex compiles a regex constant's source for the static pool (re"…", or a regex(…) the optimizer folded).
func NewStaticRegex(src string) (*Regex, error) {
	r, err := regexp.Compile(src)
	if err != nil {
		return nil, err
	}
	return &Regex{re: r}, nil
}

// StaticRegexOf wraps an expression already compiled from a regex constant's source (as regexp.Compile compiles
// it) for the static pool, compiling nothing. The entry shares r and only reads it.
func StaticRegexOf(r *regexp.Regexp) *Regex {
	return &Regex{re: r}
}

// NewStaticRegexValue answers the value of a static pool entry: it points at the entry itself, so every load of one
// literal is the same shared, immutable value, allocating nothing.
func NewStaticRegexValue(r *Regex) Value {
	return Value{Type: value.Regex, Immutable: true, Ptr: unsafe.Pointer(r)}
}

// Source answers the pattern's source, as regex(s) was given it.
func (o *Regex) Source() string {
	return o.re.String()
}

// GobEncode writes a static pool entry as its source (the compiled form has no exported fields).
func (o *Regex) GobEncode() ([]byte, error) {
	return []byte(o.re.String()), nil
}

// GobDecode compiles the source GobEncode wrote; a source that does not compile is a decode error.
func (o *Regex) GobDecode(data []byte) error {
	r, err := regexp.Compile(string(data))
	if err != nil {
		return fmt.Errorf("regex: %w", err)
	}
	o.re = r
	return nil
}

// RegexOf unwraps a regex value's compiled expression. It is shared by every copy of the value and read-only: a host
// must not call a mutating method such as Longest on it.
func RegexOf(v Value) *regexp.Regexp {
	return (*Regex)(v.Ptr).re
}

// regexFull answers the anchored form of a regex value's expression, built on first use from the parse tree (never by
// gluing text around the source: `\Qa.b` has no closing `\E` for a suffix to land after) — \A, the parsed
// expression, \z — and compiled from its rendering with the flags regexp.Compile uses. Should that compile still
// fail (the anchors add to RE2's program size), the member raises invalid_value. The first use builds a second
// program, held by the regex: charged to vm before it is built (ChargeRegexCompile; a later use charges nothing).
func regexFull(vm VM, name string, v Value) (*regexp.Regexp, error) {
	o := (*Regex)(v.Ptr)
	if !o.fullDone.Load() {
		if err := ChargeRegexCompile(vm, name, o.re.String()); err != nil {
			return nil, err
		}
	}
	o.fullOnce.Do(func() {
		defer o.fullDone.Store(true)
		tree, err := syntax.Parse(o.re.String(), syntax.Perl)
		if err != nil {
			o.fullErr = err
			return
		}
		anchored := &syntax.Regexp{Op: syntax.OpConcat, Flags: syntax.Perl, Sub: []*syntax.Regexp{
			{Op: syntax.OpBeginText, Flags: syntax.Perl}, tree, {Op: syntax.OpEndText, Flags: syntax.Perl}}}
		o.full, o.fullErr = regexp.Compile(anchored.String())
	})
	if o.fullErr != nil {
		return nil, errs.NewInvalidValueError("(" + name + ") " + o.fullErr.Error())
	}
	return o.full, nil
}

// ChargeRegexCompile charges, for the operation name, what compiling the pattern src builds — BEFORE regexp.Compile
// builds it: a pattern's program is not bounded by its text (a repeat count multiplies what it repeats, up to RE2's
// own ceiling of some hundreds of megabytes: a 10 KB pattern can build 200 MB), so the parse tree is read first and
// its program estimated (regexProgramUnits × regexUnitSize). A pattern that does not parse charges nothing: the
// compile that follows reports it. A nil vm charges nothing and parses nothing; the error is the fatal memory_limit.
func ChargeRegexCompile(vm VM, name, src string) error {
	if vm == nil {
		return nil
	}
	charge, _ := regexCompileSize(src)
	return Charge(vm, name, charge)
}

// regexCompileSize is ChargeRegexCompile's estimate of compiling src — its text and its program, with what the
// compiler builds on the way (the charge) — and of what the compiled regex then holds (held, which the memory walk
// counts: regexHeldUnitSize per unit, within about 1×…3× of Go's heap for literals, classes and repeats); 0, 0
// when it does not parse.
func regexCompileSize(src string) (charge, held int64) {
	tree, err := syntax.Parse(src, syntax.Perl)
	if err != nil {
		return 0, 0
	}
	units := regexProgramUnits(tree)
	return StringFootprint(len(src)) + units*regexUnitSize, StringFootprint(len(src)) + units*regexHeldUnitSize
}

// regexHeldUnitSize is the bytes a compiled regex holds per unit of its program (measured on Go 1.27: 22…51 bytes
// per unit for long literals and repeats, more for a short pattern's fixed part).
const regexHeldUnitSize = 64

// regexUnitSize is the bytes compiling one unit of a pattern's program builds (measured on RE2: 80…340 bytes per
// unit — the program, its instructions' tables, the compiler's work), the estimate ChargeRegexCompile multiplies.
const regexUnitSize = 256

// regexProgramUnits estimates the instructions a parsed pattern compiles to: a literal one per symbol, a class one, a
// repeat its count times what it repeats (an unbounded one, its minimum and one more), every other node one and its
// parts.
func regexProgramUnits(re *syntax.Regexp) int64 {
	switch re.Op {
	case syntax.OpLiteral:
		return int64(len(re.Rune)) + 1
	case syntax.OpRepeat:
		n := re.Max
		if n < 0 {
			n = re.Min + 1
		}
		return int64(max(n, 1))*regexProgramUnits(re.Sub[0]) + 1
	}
	n := int64(1)
	for _, sub := range re.Sub {
		n += regexProgramUnits(sub)
	}
	return n
}

// emptyRegex is regex(), the empty pattern: compiled once, shared (a regex is never written through).
var emptyRegex = regexp.MustCompile("")

// EmptyRegexValue answers regex(), the empty pattern — the type's zero value and its only falsy value.
func EmptyRegexValue() Value {
	return RegexValue(emptyRegex)
}

// A compiled regular expression: a pattern that tests, finds, replaces and splits text.
//
// ## Overview
//
// `regex` is a domain scalar for patterns. It is compiled once, where it is built, and then answers questions about
// any text — `has_match`, `is_full_match`, `match_first`, `match_full`, `match_all` — and rewrites it with `replace`
// and `split`. Its members are pure: the same pattern and the same text always answer the same result.
//
// ```go
// p := re"([a-z]+)([0-9]+)"
// type_name(p)                     // => "regex"
// p.has_match("ab12")              // => true
// p.replace("ab12 cd34", "$2$1")   // => "12ab 34cd"
// p.match_first("ab12").groups[1].text   // => "ab"
// ```
//
// Key rules, each expanded below:
//
// - A constant pattern is the literal `re"…"`, compiled by the compiler: a pattern that does not compile is a compile
// error at the literal. A pattern built at run time is `regex(text)`.
// - The syntax is RE2: matching time is linear in the length of the text, so no pattern can be made to run away on
// hostile input; in exchange there are no backreferences and no lookaround.
// - Flags are written inline, `(?i)`, `(?s)`, `(?m)`, `(?U)`.
// - A regex IS its source: `==` compares sources, `string(p)`, `format(p)` and an f-string answer the source, and it
// renders as `regex("…")` inside a container.
// - Results follow the subject: a match's text is in the subject's text type and its positions are the subject's own
// indices.
// - `regex()` is the empty pattern, the type's zero value and its only falsy value.
//
// `regex` values are immutable.
//
// ## Construction
//
// The literal `re"…"` is the spelling of a constant pattern. It is raw: nothing between the quotes is unescaped, so
// the pattern reaches RE2 exactly as written (`re"\d+"`, not `"\\d+"`). A backslash pairs with the character after
// it, so `\"` does not end the literal (RE2 reads it as `"`) and `\\` is one escaped backslash. A literal is one line
// and takes no interpolation. The compiler compiles it once: every evaluation of one literal answers the same shared
// value, and a pattern that does not compile is a parse error at the literal, with RE2's reason
// (`re"("` — `illegal regex literal: missing closing ): `(``). `re` is a literal prefix only when the quote follows
// it directly, so a variable named `re` — `re := import("regex")`, the module's usual binding — leaves the literal
// alone.
//
// ```go
// re"[0-9]+"                       // => regex("[0-9]+")
// re"say \"hi\"".has_match(`say "hi"`)   // => true
// re"C:\\".has_match(`C:\`)        // => true
// re"(?i)abc".has_match("ABC")     // => true
// ```
//
// `regex(text)` compiles text built at run time — a `string`, `runes` or `bytes`, read as text — and a pattern that
// does not compile raises `conversion`. The member form `text.regex([default])` answers its default instead. Text
// from data goes into a pattern through [`escape`](kavun:module/regex/escape), so that it matches only itself:
//
// ```go
// "[0-9]+".regex() == re"[0-9]+"   // => true
// regex("(")                       // Error: conversion
// "(".regex(undefined)             // => undefined — the default
// regex()                          // => regex("")
// regex(1)                         // Error: conversion
// re := import("regex")
// word := "a.b"
// regex("^" + re.escape(word) + "$").has_match("a.b")   // => true
// regex("^" + re.escape(word) + "$").has_match("axb")   // => false
// ```
//
// `regex(…)` compiles where it runs: build a pattern used in a loop once, before the loop (or write it as a literal).
//
// ## Operators
//
// | expression | result | meaning |
// | --- | --- | --- |
// | `p1 == p2` / `p1 != p2` | `bool` | the same source text |
// | `p == x` / `p != x` | `bool` | `false` / `true` against any non-regex, its own source string included; a compile error where both types are known |
// | `!p` | `bool` | truthiness — `true` only for `regex()`, the empty pattern |
// | `p < q`, `p + x`, `x in p`, `-p`, every other operator | raises | a pattern has no order, arithmetic or elements |
//
// ```go
// re"a+" == regex("a+")            // => true
// re"a+" == re"a{1,}"              // => false — the sources differ
// p := re"a+"
// p == "a+"                        // => false — compare string(p)
// !regex()                         // => true
// re"a" + re"b"                    // Error: invalid_binary_operator
// re"a" < re"b"                    // Error: invalid_binary_operator
// "a" in re"a"                     // Error: invalid_binary_operator
// ```
//
// ## The match value
//
// `match_first`, `match_full` and each element of `match_all` answer a frozen record:
//
// | field | value |
// | --- | --- |
// | `text` | the matched text |
// | `begin`, `end` | where it starts and where it ends (exclusive) |
// | `groups` | a frozen array of frozen `{text, begin, end}` records, one per group: `groups[0]` is the whole match, so `groups[1]` is `$1`; `undefined` for a group that took no part in the match |
// | `names` | a frozen record mapping each named group — `(?P<name>…)` or `(?<name>…)` — to its group record (`{}` when the pattern names none) |
//
// ```go
// m := re"(?P<y>[0-9]{4})-(?P<m>[0-9]{2})(x)?".match_first("on 2026-12 at")
// m.text                   // => "2026-12"
// [m.begin, m.end]         // => [3, 10]
// m.groups.len()           // => 4
// m.groups[1].text         // => "2026"
// m.groups[3]              // => undefined — (x)? took no part
// m.names.m.text           // => "12"
// ```
//
// ## Results follow the subject
//
// A subject is text: a `string`, `runes` or `bytes` (a `rune` or a `byte` reads as a `string`). Every piece a member
// answers — a match's and a group's `text`, `replace`'s result, `split`'s pieces — is of the subject's type, and every
// position is an index into the subject as that type counts it: a `string` and `runes` count symbols, `bytes` count
// octets.
//
// ```go
// p := re"b"
// p.match_first("éb").begin        // => 1 — "éb"[1] is 'b'
// p.match_first(u"éb").begin       // => 1
// p.match_first(bytes("éb")).begin // => 2 — é is two octets
// p.match_first(bytes("éb")).text  // => bytes([98])
// p.replace(u"abc", "_")           // => u"a_c"
// ```
//
// ## Unicode
//
// Matching always decodes the text as UTF-8, whatever the subject's type — `bytes` too: there is no byte mode. `.`
// matches one code point, `(?i)` folds case by Unicode's rules (`(?i)É` matches `é`), and `\pL` / `\p{Greek}` are
// Unicode classes; `\w`, `\d`, `\s` and `\b` are ASCII only (`\w` does not match `é`).
//
// An undecodable octet is one unit, as it is one symbol of a `string`: `.` and a negated class (`[^a]`) match it.
// A pattern cannot name one octet — `\xff` is U+00FF, the letter `ÿ` — and a U+FFFD in a pattern (written as itself or
// `\x{FFFD}`) matches every undecodable octet as well as a real U+FFFD. Likewise a `runes` subject is matched as the
// text its runes spell, so escape runes that together form a valid UTF-8 sequence are matched as that one symbol
// (positions still land on rune boundaries). Both are accepted costs of reading every subject as text. A pattern
// itself must be valid UTF-8.
//
// ```go
// re"(?i)É".has_match("café")      // => true
// re"\w+".match_first("aé1").text    // => "a"
// re"\pL+".match_first("aé1").text   // => "aé"
// re"a.b".has_match("a\xffb")      // => true — the octet is one unit
// re"\xff".has_match("\xff")       // => false — \xff is U+00FF
// re"\xff".has_match("ÿ")          // => true
// ```
//
// ## Conversions out
//
// `string` and `runes` answer the source, `array` a one-element array. `json.encode(p)` writes the source as a JSON
// string (`json.decode` answers it back as a string: `regex(s)` compiles it again); the binary codec carries the source
// and compiles it when decoding.
//
//kavun:type regex

// TypeRegex is the regex type descriptor.
var TypeRegex = ValueTypeDescr{
	Name:         ConstHook(regexTypeName),                                              // PURE by contract
	String:       regexTypeString,                                                       // PURE by contract
	Format:       regexTypeFormat,                                                       // PURE by contract
	EncodeJSON:   regexTypeEncodeJSON,                                                   // PURE by contract
	EncodeBinary: regexTypeEncodeBinary,                                                 // PURE by contract
	DecodeBinary: regexTypeDecodeBinary,                                                 // IMPURE by contract (mutates target)
	IsTrue:       func(v Value) (bool, error) { return RegexOf(v).String() != "", nil }, // PURE by contract: falsy iff regex() (the empty pattern)
	Equal:        regexTypeEqual,                                                        // PURE by contract
	AsString:     func(v Value) (string, bool) { return RegexOf(v).String(), true },     // PURE by contract: the source

	Methods: regexMethods,
}

// A regex renders as the expression that builds it: regex("[0-9]+").
// PURE by contract
func regexTypeString(v Value) string {
	return regexTypeName + "(" + NewStringValue(RegexOf(v).String()).String() + ")"
}

// The default render is the source; `v` the constructor form, `T` the type name.
// PURE by contract
func regexTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	switch sp.Verb {
	case 'v':
		return fspec.ApplyGenerics(regexTypeString(v), sp, fspec.AlignLeft), nil
	case 'T':
		return fspec.ApplyGenerics(regexTypeName, sp, fspec.AlignLeft), nil
	case 0:
		if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.HasPrec || sp.ZeroPad || sp.CoerceZero || sp.Bare || sp.Tail != "" {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		return fspec.ApplyGenerics(RegexOf(v).String(), sp, fspec.AlignLeft), nil
	}
	return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
}

// The source as a JSON string: a source compiled, so it is valid UTF-8.
// PURE by contract
func regexTypeEncodeJSON(v Value) ([]byte, error) {
	b, err := jsontext.AppendQuote(nil, RegexOf(v).String())
	if err != nil {
		return nil, textJSONRefusal(v.TypeName())
	}
	return b, nil
}

// The source's octets.
// PURE by contract
func regexTypeEncodeBinary(v Value) ([]byte, error) {
	return []byte(RegexOf(v).String()), nil
}

// The source compiled again; a source that does not compile is a decode error.
// IMPURE by contract (mutates target)
func regexTypeDecodeBinary(v *Value, data []byte) error {
	r, err := regexp.Compile(string(data))
	if err != nil {
		return fmt.Errorf("regex: %w", err)
	}
	*v = RegexValue(r)
	return nil
}

// Two regexes are equal when their sources are; a regex equals nothing else.
// PURE by contract
func regexTypeEqual(v Value, other Value, final bool) bool {
	if other.Type == value.Regex {
		return RegexOf(v).String() == RegexOf(other).String()
	}
	if final {
		return false
	}
	return ValueTypes[other.Type].Equal(other, v, true)
}

// textRegexMemberCharged is the text receivers' `regex([default])` conversion: the text compiled, the program
// charged to vm before it is built (ChargeRegexCompile). A pattern that does not compile answers the default as-is,
// or raises conversion with the compiler's reason.
func textRegexMemberCharged(vm VM, name, from, src string, args []Value) (Value, error) {
	if len(args) > 1 {
		return Undefined, ErrArgCount
	}
	var size int64
	if vm != nil {
		var charge int64
		charge, size = regexCompileSize(src)
		if err := Charge(vm, name, charge); err != nil {
			return Undefined, err
		}
	}
	r, err := regexp.Compile(src)
	if err == nil {
		return Value{Type: value.Regex, Immutable: true, Ptr: unsafe.Pointer(&Regex{re: r, size: size})}, nil
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return Undefined, errs.NewConversionError(from, name, err.Error())
}
