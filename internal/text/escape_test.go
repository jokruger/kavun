package text_test

import (
	"bytes"
	"encoding/json/jsontext"
	"math/rand"
	"slices"
	"testing"

	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/internal/text"
)

// TextFirst walked from the left and TextLast walked from the right must both reproduce DecodeText exactly, on
// every kind of octet sequence: valid text, a literal U+FFFD, stray continuation and lead octets, truncated and
// overlong sequences, encoded surrogates. This is what makes the string members' symbol-at-a-time reading exact —
// a fact about the toolchain in use, not reasoning about it.
func TestTextFirstLastAgreeWithDecodeText(t *testing.T) {
	samples := []string{
		"", "a", "héllo", "�", "a�b", "😀",
		"\xff", "\x80", "\xc3", "\xe2\x82", "a\xe2\x82", "\xe2\x82\xac\xac", "\xc3\xa9\xa9",
		"\xed\xa0\x80", "\xf0\x9f\x98", "\xf0\xf0\x9f\x98\x80", "\xc0\xaf", "\xe0\x80\x80", "\xf4\x90\x80\x80",
	}
	atoms := []byte{'a', ' ', 0x00, 0x80, 0xa9, 0xac, 0xbf, 0xc3, 0xe2, 0x82, 0xed, 0xa0, 0xf0, 0x9f, 0x98, 0xff}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		b := make([]byte, rng.Intn(10))
		for j := range b {
			b[j] = atoms[rng.Intn(len(atoms))]
		}
		samples = append(samples, string(b))
	}

	for _, s := range samples {
		want := text.DecodeText(s)

		var fwd []rune
		for rest := s; len(rest) > 0; {
			r, w := text.TextFirst(rest)
			require.True(t, w > 0 && w <= len(rest), "TextFirst width %d on %q", w, rest)
			fwd = append(fwd, r)
			rest = rest[w:]
		}
		require.True(t, slices.Equal(want, fwd), "forward walk of %q: want %U, got %U", s, want, fwd)

		var bwd []rune
		for rest := s; len(rest) > 0; {
			r, w := text.TextLast(rest)
			require.True(t, w > 0 && w <= len(rest), "TextLast width %d on %q", w, rest)
			bwd = append([]rune{r}, bwd...)
			rest = rest[:len(rest)-w]
		}
		require.True(t, slices.Equal(want, bwd), "backward walk of %q: want %U, got %U", s, want, bwd)
	}

	r, w := text.TextFirst("")
	require.Equal(t, rune(0), r)
	require.Equal(t, 0, w)
	r, w = text.TextLast("")
	require.Equal(t, rune(0), r)
	require.Equal(t, 0, w)
}

// The append forms answer what their plain forms answer, after what dst already holds, and leave that untouched.
func TestAppendFormsAgree(t *testing.T) {
	samples := []string{"", "a", "héllo", "�", "a\xffb", "😀", "\xed\xa0\x80", "\xf0\x9f\x98", "abc\xc3"}
	for _, s := range samples {
		rs := text.DecodeText(s)
		got := text.AppendDecodedText([]rune{'x', 'y'}, s)
		require.True(t, slices.Equal(got, append([]rune{'x', 'y'}, rs...)), "AppendDecodedText %q: %U", s, got)
		b := text.AppendEncodedOctets([]byte("xy"), rs)
		require.True(t, string(b) == "xy"+s, "AppendEncodedOctets %q: %q", s, b)
		require.True(t, string(text.EncodeOctets(rs)) == s, "EncodeOctets %q", s)
		for _, r := range rs {
			require.True(t, string(text.AppendRuneText([]byte("x"), r)) == "x"+text.EncodeRuneText(r), "AppendRuneText %U", r)
		}
	}
	require.True(t, text.DecodeText("") != nil, "DecodeText answers an empty, non-nil slice")
}

// TestJSONText pins the JSON spelling of text: every character as jsontext writes it (byte for byte, on valid text
// with an octet escape added so the own escaper runs), an octet that is not a symbol as `\udcXX`, and the reading
// back (AppendJSONUnquote) giving the original octets; JSONTextLen is the written length.
func TestJSONText(t *testing.T) {
	var all []byte
	for c := range 0x80 {
		all = append(all, byte(c))
	}
	valid := []string{"", "a", string(all), "é<>&\u2028\u2029\ufffd😀", "\x7f\x00\x1f\"\\/"}
	for _, s := range valid {
		want, err := jsontext.AppendQuote(nil, s)
		require.NoError(t, err)
		require.True(t, bytes.Equal(want, text.AppendJSONText(nil, s)), "%q", s)
		// the own escaper: the same octets around an octet escape
		got := text.AppendJSONText(nil, s+"\xff")
		require.True(t, bytes.Equal(append(want[:len(want)-1:len(want)-1], `\udcff"`...), got), "%q: %s", s, got)
		require.True(t, bytes.Equal(got, text.AppendJSONRunes(nil, text.DecodeText(s+"\xff"))), "%q runes", s)
		require.Equal(t, int64(len(got)), text.JSONTextLen(s+"\xff"))
	}
	for _, s := range []string{"\xff", "a\x80b", "é\xff\x80ü", "\xc3", "\xe2\x82", "\xed\xa0\x80", "\xc3\xa9\xa9\n"} {
		q := text.AppendJSONText(nil, s)
		require.True(t, jsontext.Value(q).IsValid(jsontext.AllowInvalidUTF8(true)), "%q: %s", s, q)
		require.Equal(t, int64(len(q)), text.JSONTextLen(s))
		back, at, _ := text.AppendJSONUnquote(nil, q[1:len(q)-1])
		require.Equal(t, -1, at)
		require.Equal(t, s, string(back))
		at, _ = text.CheckJSONText(q)
		require.Equal(t, -1, at)
	}
	require.Equal(t, `"\udcff"`, string(text.AppendJSONText(nil, "\xff")))
	// runes keep adjacent escapes apart: the escapes of é's octets are not é
	require.Equal(t, `"\udcc3\udca9é"`, string(text.AppendJSONRunes(nil, []rune{0xDCC3, 0xDCA9, 'é'})))
	// refused: a raw octet, a lone surrogate other than an octet escape, a high surrogate without its low one
	for _, c := range []struct {
		in  string
		at  int
		bad bool
	}{{"a\xffb", 1, true}, {`x\ud800`, 1, false}, {`\udc7f`, 0, false}, {`\udc00`, 0, false}, {`\udbff\u0041`, 0, false}, {`\udbff\udc80`, -1, false}} {
		_, at, bad := text.AppendJSONUnquote(nil, []byte(c.in))
		require.Equal(t, c.at, at, c.in)
		require.Equal(t, c.bad, bad, c.in)
		at, bad = text.CheckJSONText([]byte(`["` + c.in + `"]`))
		if c.at >= 0 {
			require.Equal(t, c.at+2, at, c.in)
		} else {
			require.Equal(t, -1, at, c.in)
		}
		require.Equal(t, c.bad, bad, c.in)
	}
	require.Equal(t, "invalid surrogate pair `\\ud800\"]` in string", text.JSONEscapeReason([]byte(`\ud800"]`)))
	require.Equal(t, "invalid escape sequence `\\udc0` in string", text.JSONEscapeReason([]byte(`\udc0`)))
}
