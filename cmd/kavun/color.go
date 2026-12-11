package main

// This file holds the CLI's coloured error output. Colour is presentation of the kavun command only: the library's
// error text (RuntimeError.Error, CompilerError.Error, parser.Error(List).Error) stays plain, and so does ErrorText.

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// The SGR codes of the palette: the 16 basic ANSI colours, so the output follows the terminal's theme.
const (
	sgrReset    = "\x1b[0m"
	sgrBoldRed  = "\x1b[1;31m"
	sgrBoldBlue = "\x1b[1;34m"
	sgrBlue     = "\x1b[34m"
	sgrRed      = "\x1b[31m"
	sgrDim      = "\x1b[2m"
	sgrCyan     = "\x1b[36m"
)

// useColor answers whether errors are printed in colour under the -color mode: always, never, or auto — colour when
// stderr is a terminal (isTTY), NO_COLOR is unset or empty, TERM is not dumb and the system is not Windows. Any other
// mode is an error.
func useColor(mode string, isTTY bool, getenv func(string) string, goos string) (bool, error) {
	switch mode {
	case "always":
		return true, nil
	case "never":
		return false, nil
	case "auto":
		return isTTY && getenv("NO_COLOR") == "" && getenv("TERM") != "dumb" && goos != "windows", nil
	}
	return false, fmt.Errorf("invalid value %q for -color: use auto, always, never", mode)
}

// isTerminal answers whether f is a character device (a terminal); false when it cannot be stat'ed.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// segment is one part of an error's text: the text, the SGR code it is wrapped in ("" for none), and whether it is
// text the error carries (a message, a hint, a function name, a position with its file name), whose control
// characters are removed when it is printed.
type segment struct {
	text  string
	code  string
	strip bool
}

// ColorErrorText renders err as ErrorText does, with ANSI colour around its parts: removing the escape codes gives
// ErrorText's text back, except that control characters are removed from the message, the hint, the function names
// and the positions. It colours a runtime, compile or parse error (a parse list included); any other error, or one
// wrapped in a text of its own (whose Error() is not the structured error's), is answered as ErrorText answers it,
// uncoloured.
func ColorErrorText(err error, hints bool) string {
	text := err.Error()
	segs := errorSegments(err)
	if segs == nil {
		return ErrorText(err, hints)
	}
	var plain strings.Builder
	for _, s := range segs {
		plain.WriteString(s.text)
	}
	if plain.String() != text {
		return ErrorText(err, hints)
	}
	if hints {
		if h := errorHint(err); h != "" {
			segs = insertHint(segs, h)
		}
	}

	var b strings.Builder
	for _, s := range segs {
		t := s.text
		if s.strip {
			t = stripControl(t)
		}
		if s.code == "" || t == "" {
			b.WriteString(t)
			continue
		}
		b.WriteString(s.code)
		b.WriteString(t)
		b.WriteString(sgrReset)
	}
	return b.String()
}

// errorSegments answers the parts of err's text when err is (or wraps) a runtime, compile or parse error, in the
// order errorHint looks for them, or nil for any other error.
func errorSegments(err error) []segment {
	var re *vm.RuntimeError
	var ce *compiler.CompilerError
	var list parser.ErrorList
	var pe *parser.Error
	switch {
	case errors.As(err, &re):
		return runtimeSegments(re)
	case errors.As(err, &ce):
		return compileSegments(ce)
	case errors.As(err, &list):
		return parseListSegments(list)
	case errors.As(err, &pe):
		return parseSegments(*pe)
	}
	return nil
}

// runtimeSegments mirrors RuntimeError.Error: the label, the cause — its kind prefix coloured when the cause text
// starts with it (a raise() error's has none) — and one trace line per frame.
func runtimeSegments(e *vm.RuntimeError) []segment {
	cause := e.Unwrap().Error()
	segs := []segment{{text: "Runtime Error:", code: sgrBoldRed}, {text: " "}}
	if prefix := e.Kind + ": "; e.Kind != "" && strings.HasPrefix(cause, prefix) {
		segs = append(segs,
			segment{text: e.Kind + ":", code: sgrBoldRed, strip: true},
			segment{text: " "},
			segment{text: cause[len(prefix):], code: sgrRed, strip: true})
	} else {
		segs = append(segs, segment{text: cause, code: sgrRed, strip: true})
	}
	for _, f := range e.Trace {
		segs = append(segs, traceLine(f.Pos.String())...)
		segs = append(segs, segment{text: " in " + f.Function, code: sgrDim, strip: true})
		if f.Deferred {
			segs = append(segs, segment{text: " (deferred)", code: sgrDim})
		}
	}
	return segs
}

// compileSegments mirrors CompilerError.Error: the label, the message and the position line.
func compileSegments(e *compiler.CompilerError) []segment {
	segs := []segment{
		{text: "Compile Error:", code: sgrBoldRed}, {text: " "}, {text: e.Err.Error(), code: sgrRed, strip: true},
	}
	return append(segs, traceLine(e.FileSet.Position(e.Node.Pos()).String())...)
}

// parseListSegments mirrors ErrorList.Error: its first error, and the count of the others. An empty list is nil.
func parseListSegments(list parser.ErrorList) []segment {
	if len(list) == 0 || list[0] == nil {
		return nil
	}
	segs := parseSegments(*list[0])
	if len(list) > 1 {
		segs = append(segs, segment{text: " (and " + strconv.Itoa(len(list)-1) + " more errors)", code: sgrDim})
	}
	return segs
}

// parseSegments mirrors parser.Error.Error: the label, the message and, when the error has a position, its line.
func parseSegments(e parser.Error) []segment {
	segs := []segment{{text: "Parse Error:", code: sgrBoldRed}, {text: " "}, {text: e.Msg, code: sgrRed, strip: true}}
	if e.Pos.Filename != "" || e.Pos.IsValid() {
		segs = append(segs, traceLine(e.Pos.String())...)
	}
	return segs
}

// traceLine answers the start of a position line, "\n\tat <pos>".
func traceLine(pos string) []segment {
	return []segment{{text: "\n\t"}, {text: "at", code: sgrDim}, {text: " "}, {text: pos, code: sgrCyan, strip: true}}
}

// insertHint answers segs with the hint line "\n\thint: <h>" placed where ErrorText places it: before the text's
// first newline, or at its end when it has none.
func insertHint(segs []segment, h string) []segment {
	hint := []segment{
		{text: "\n\t"}, {text: "hint:", code: sgrBoldBlue}, {text: " "}, {text: h, code: sgrBlue, strip: true},
	}
	for i, s := range segs {
		j := strings.IndexByte(s.text, '\n')
		if j < 0 {
			continue
		}
		out := make([]segment, 0, len(segs)+len(hint)+1)
		out = append(out, segs[:i]...)
		if j > 0 {
			out = append(out, segment{text: s.text[:j], code: s.code, strip: s.strip})
		}
		out = append(out, hint...)
		out = append(out, segment{text: s.text[j:], code: s.code, strip: s.strip})
		return append(out, segs[i+1:]...)
	}
	return append(segs, hint...)
}

// stripControl answers s without terminal control characters: C0 except tab and newline, DEL, and C1 — as a rune,
// or as a lone undecodable octet 0x80–0x9F. Every other octet, undecodable ones included, is kept as it is.
func stripControl(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			r = rune(s[i]) // an undecodable octet: 0x80–0x9F are C1 on an 8-bit terminal
		}
		if !(r < 0x20 && r != '\t' && r != '\n') && !(r >= 0x7f && r <= 0x9f) {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}
