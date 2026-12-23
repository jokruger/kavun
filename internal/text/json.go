package text

import (
	"encoding/json/jsontext"
	"strconv"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// JSON text is UTF-8, and a Kavun string is its octets — some of which may be no symbol. At the JSON boundary an
// octet that is not a symbol is written as the JSON escape of its octet escape, `\udcXX` (XX the octet, lower-case
// hex: U+DC80–U+DCFF, Python's surrogateescape, PEP 383), and that escape is read back as the octet — so every
// Kavun text round-trips exactly. Every other character is written as jsontext writes it: `\"`, `\\`, `\b`, `\f`,
// `\n`, `\r`, `\t`, `\u00XX` (lower-case) for the other control characters, everything else as it is (no HTML
// escaping, U+2028 and U+2029 raw).

// AppendJSONText appends s quoted as a JSON string, an octet that is not a symbol as `\udcXX`.
// PURE by contract.
func AppendJSONText(dst []byte, s string) []byte {
	if utf8.ValidString(s) {
		dst, _ = jsontext.AppendQuote(dst, s) // valid UTF-8: cannot fail
		return dst
	}
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			dst = appendJSONASCII(dst, c)
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			dst = appendJSONOctetEscape(dst, c)
			i++
			continue
		}
		dst = append(dst, s[i:i+w]...)
		i += w
	}
	return append(dst, '"')
}

// AppendJSONRunes appends rs quoted as a JSON string, each octet escape (U+DC80–U+DCFF) as `\udcXX` — the runes
// themselves, so adjacent escapes stay apart.
// PURE by contract.
func AppendJSONRunes(dst []byte, rs []rune) []byte {
	if RunesAreValid(rs) {
		dst, _ = jsontext.AppendQuote(dst, EncodeText(rs)) // valid UTF-8: cannot fail
		return dst
	}
	dst = append(dst, '"')
	for _, r := range rs {
		switch {
		case r < utf8.RuneSelf:
			dst = appendJSONASCII(dst, byte(r))
		case IsEscapeRune(r):
			dst = appendJSONOctetEscape(dst, EscapeRuneOctet(r))
		default:
			dst = utf8.AppendRune(dst, r)
		}
	}
	return append(dst, '"')
}

// JSONTextLen is the octets of s as a JSON string (AppendJSONText): its quotes, two octets for `\"` `\\` `\b` `\t`
// `\n` `\f` `\r`, six for another control character and for an octet that is not a symbol.
// PURE by contract.
func JSONTextLen(s string) int64 {
	n := int64(len(s)) + 2
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\' || c == '\b' || c == '\t' || c == '\n' || c == '\f' || c == '\r':
				n++
			case c < 0x20:
				n += 5
			}
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			n += 5
		}
		i += w
	}
	return n
}

const lowerHex = "0123456789abcdef"

// appendJSONASCII appends the ASCII character c as it is written inside a JSON string.
func appendJSONASCII(dst []byte, c byte) []byte {
	switch c {
	case '"', '\\':
		return append(dst, '\\', c)
	case '\b':
		return append(dst, '\\', 'b')
	case '\f':
		return append(dst, '\\', 'f')
	case '\n':
		return append(dst, '\\', 'n')
	case '\r':
		return append(dst, '\\', 'r')
	case '\t':
		return append(dst, '\\', 't')
	}
	if c < 0x20 {
		return append(dst, '\\', 'u', '0', '0', lowerHex[c>>4], lowerHex[c&0xF])
	}
	return append(dst, c)
}

// appendJSONOctetEscape appends `\udcXX`, the JSON escape of the octet escape of b (≥ 0x80).
func appendJSONOctetEscape(dst []byte, b byte) []byte {
	return append(dst, '\\', 'u', 'd', 'c', lowerHex[b>>4], lowerHex[b&0xF])
}

// AppendJSONUnquote appends the text of src, the inside of a JSON string (its quotes removed) whose escapes are
// well-formed, to dst: an escape is its character, a lone `\udc80`–`\udcff` the octet it stands for, a surrogate
// pair its character. It answers at = -1, or the offset in src of what it refuses — an octet that starts no UTF-8
// sequence (badUTF8), or the backslash of an escape that is no character (a lone surrogate other than an octet
// escape, a high surrogate followed by no low one, a malformed escape).
// PURE by contract.
func AppendJSONUnquote(dst, src []byte) (out []byte, at int, badUTF8 bool) {
	start := 0
	for i := 0; i < len(src); {
		c := src[i]
		if c >= utf8.RuneSelf {
			r, w := utf8.DecodeRune(src[i:])
			if r == utf8.RuneError && w == 1 {
				return dst, i, true
			}
			i += w
			continue
		}
		if c != '\\' {
			i++
			continue
		}
		dst = append(dst, src[start:i]...)
		r, octet, w := jsonEscape(src, i)
		switch {
		case w == 0:
			return dst, i, false
		case octet:
			dst = append(dst, byte(r))
		case r < utf8.RuneSelf:
			dst = append(dst, byte(r))
		default:
			dst = utf8.AppendRune(dst, r)
		}
		i += w
		start = i
	}
	return append(dst, src[start:]...), -1, false
}

// CheckJSONText answers at = -1 when every string in b, JSON text whose syntax is valid, holds what AppendJSONUnquote
// reads, else the offset in b of the first octet that starts no UTF-8 sequence (badUTF8) or of the backslash of the
// first escape that is no character.
// PURE by contract.
func CheckJSONText(b []byte) (at int, badUTF8 bool) {
	inString := false
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c >= utf8.RuneSelf:
			r, w := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && w == 1 {
				return i, true
			}
			i += w
		case c == '"':
			inString = !inString
			i++
		case c == '\\' && inString:
			_, _, w := jsonEscape(b, i)
			if w == 0 {
				return i, false
			}
			i += w
		default:
			i++
		}
	}
	return -1, false
}

// JSONEscapeReason is the reason of a refused escape at the start of rest (AppendJSONUnquote, CheckJSONText),
// worded as jsontext words it: the escape and what follows, up to the twelve octets of a surrogate pair —
// invalid surrogate pair `\ud800"` in string, invalid escape sequence `\q` in string.
// PURE by contract.
func JSONEscapeReason(rest []byte) string {
	what := rest[:min(len(rest), 12)]
	for len(what) > 0 && !utf8.FullRune(what) { // a sequence cut at the end
		what = what[:len(what)-1]
	}
	label := "escape sequence"
	if len(what) > 6 {
		label = "surrogate pair"
	}
	s := string(what)
	switch needEscape := false; {
	case utf8.RuneCountInString(s) == 1:
		r, _ := utf8.DecodeRuneInString(s)
		s = strconv.QuoteRune(r)
	default:
		for _, r := range s {
			if r == '`' || r == utf8.RuneError || unicode.IsSpace(r) || !unicode.IsPrint(r) {
				needEscape = true
				break
			}
		}
		if needEscape {
			s = strconv.Quote(s)
		} else {
			s = "`" + s + "`"
		}
	}
	return "invalid " + label + " " + s + " in string"
}

// jsonEscape reads the escape whose backslash is at src[i]: its character r and width w, octet when r is the
// octet a lone `\udc80`–`\udcff` stands for; w = 0 when the escape is no character.
func jsonEscape(src []byte, i int) (r rune, octet bool, w int) {
	if i+1 >= len(src) {
		return 0, false, 0
	}
	switch src[i+1] {
	case '"', '\\', '/':
		return rune(src[i+1]), false, 2
	case 'b':
		return '\b', false, 2
	case 'f':
		return '\f', false, 2
	case 'n':
		return '\n', false, 2
	case 'r':
		return '\r', false, 2
	case 't':
		return '\t', false, 2
	case 'u':
	default:
		return 0, false, 0
	}
	v1, ok := hex4(src, i+2)
	if !ok {
		return 0, false, 0
	}
	switch {
	case v1 < 0xD800 || v1 > 0xDFFF:
		return v1, false, 6
	case v1 <= 0xDBFF: // a high surrogate: a low one must follow
		if i+11 < len(src) && src[i+6] == '\\' && src[i+7] == 'u' {
			if v2, ok := hex4(src, i+8); ok && v2 >= 0xDC00 && v2 <= 0xDFFF {
				return utf16.DecodeRune(v1, v2), false, 12
			}
		}
		return 0, false, 0
	case v1 >= escapeLo && v1 <= escapeHi: // an octet escape
		return rune(EscapeRuneOctet(v1)), true, 6
	}
	return 0, false, 0 // a lone low surrogate no octet escape is
}

// hex4 reads the four hex digits at src[i:].
func hex4(src []byte, i int) (rune, bool) {
	if i+4 > len(src) {
		return 0, false
	}
	var v rune
	for _, c := range src[i : i+4] {
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c && c <= 'f':
			c = c - 'a' + 10
		case 'A' <= c && c <= 'F':
			c = c - 'A' + 10
		default:
			return 0, false
		}
		v = v<<4 | rune(c)
	}
	return v, true
}
