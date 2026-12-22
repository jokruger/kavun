package main

// This file holds the CLI's coloured error output. Colour is presentation of the kavun command only: the library's
// error text (RuntimeError.Error, CompilerError.Error, parser.Error(List).Error) stays plain, and so does ErrorText.

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mattn/go-isatty"
	"github.com/muesli/termenv"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// paint names the colour of a part of an error's text.
type paint uint8

const (
	paintNone     paint = iota
	paintLabel          // "Runtime Error:", "Compile Error:", "Parse Error:", "Error:", a runtime kind
	paintMessage        // the message
	paintHintWord       // "hint:"
	paintHint           // the hint's text
	paintDim            // the trace's words: "at", " in f", " (deferred)", " (and n more errors)"
	paintPosition       // a position, file:line:col
)

// palette holds the style of each paint: the 16 basic ANSI colours (the ANSI profile), so the output follows the
// terminal's theme.
var palette = [...]termenv.Style{
	paintLabel:    termenv.ANSI.String().Bold().Foreground(termenv.ANSIRed),
	paintMessage:  termenv.ANSI.String().Foreground(termenv.ANSIRed),
	paintHintWord: termenv.ANSI.String().Bold().Foreground(termenv.ANSIBlue),
	paintHint:     termenv.ANSI.String().Foreground(termenv.ANSIBlue),
	paintDim:      termenv.ANSI.String().Faint(),
	paintPosition: termenv.ANSI.String().Foreground(termenv.ANSICyan),
}

// useColor answers whether errors are printed in colour under the --color mode: always, never, or auto — colour
// exactly when the stream is a terminal (isTTY), NO_COLOR is unset or empty and TERM is not dumb; nothing else is
// read (no CLICOLOR, CLICOLOR_FORCE or CI, no reading of TERM's name beyond dumb). Colour is always the 16 basic ANSI
// colours (palette). Any other mode is an error.
func useColor(mode string, isTTY bool, getenv func(string) string) (bool, error) {
	switch mode {
	case "always":
		return true, nil
	case "never":
		return false, nil
	case "auto":
		return isTTY && getenv("NO_COLOR") == "" && getenv("TERM") != "dumb", nil
	}
	return false, &hintedError{msg: fmt.Sprintf("invalid value %q for --color", mode), hint: "use auto, always or never"}
}

// isTerminal answers whether w is a terminal: a file whose descriptor is a terminal (a Cygwin or MSYS terminal
// included). Any other writer is none.
func isTerminal(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	return ok && (isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd()))
}

// segment is one part of an error's text: the text, its paint (paintNone for none), and whether it is text the error
// carries (a message, a hint, a function name, a position with its file name), whose control characters are removed
// when it is printed in colour.
type segment struct {
	text  string
	code  paint
	strip bool
}

// ColorErrorText renders err as ErrorText does, with ANSI colour around its parts: removing the escape codes gives
// ErrorText's text back, except that control characters are removed from the message, the hint, the function names
// and the positions. It colours a runtime, compile or parse error (a parse list included) and the CLI's own refusals
// (a compiled file refused at load, the key gate's refusal of source); any other error, or one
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
	return renderSegments(segs, true)
}

// DiagnosticText renders a parse or compile diagnostic — what kavun check reports — as the CLI prints the error it
// stands for: the label, the message, the hint line (when hints is set and there is one) and the position line, the
// text ErrorText gives the error itself; a parse error's without the count of the errors after it (a diagnostic is the
// first error only). In colour when color is set, with ColorErrorText's palette.
func DiagnosticText(d diag.Diagnostic, hints, color bool) string {
	label := "Error:"
	switch d.Phase {
	case diag.PhaseParse:
		label = "Parse Error:"
	case diag.PhaseCompile:
		label = "Compile Error:"
	}
	segs := []segment{{text: label, code: paintLabel}, {text: " "}, {text: d.Message, code: paintMessage, strip: true}}
	if d.File != "" || d.Line > 0 {
		segs = append(segs, traceLine(ast.SourceFilePos{Filename: d.File, Line: d.Line, Column: d.Col}.String())...)
	}
	if hints && d.Hint != "" {
		segs = insertHint(segs, d.Hint)
	}
	return renderSegments(segs, color)
}

// renderSegments joins segs: each part as it is, or — with color — wrapped in its paint's escape codes, the control
// characters of the error's own text removed.
func renderSegments(segs []segment, color bool) string {
	var b strings.Builder
	for _, s := range segs {
		t := s.text
		if !color {
			b.WriteString(t)
			continue
		}
		if s.strip {
			t = stripControl(t)
		}
		if s.code == paintNone || t == "" {
			b.WriteString(t)
			continue
		}
		b.WriteString(palette[s.code].Styled(t))
	}
	return b.String()
}

// errorSegments answers the parts of err's text when err is (or wraps) one of the CLI's own refusals, a runtime, compile
// or parse error, in the order errorHint looks for them, or nil for any other error.
func errorSegments(err error) []segment {
	var le *cliError
	var re *vm.RuntimeError
	var ce *compiler.CompilerError
	var list parser.ErrorList
	var pe *parser.Error
	switch {
	case errors.As(err, &le):
		return []segment{{text: "Error:", code: paintLabel}, {text: " "}, {text: le.msg, code: paintMessage, strip: true}}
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
	segs := []segment{{text: "Runtime Error:", code: paintLabel}, {text: " "}}
	if prefix := e.Kind + ": "; e.Kind != "" && strings.HasPrefix(cause, prefix) {
		segs = append(segs,
			segment{text: e.Kind + ":", code: paintLabel, strip: true},
			segment{text: " "},
			segment{text: cause[len(prefix):], code: paintMessage, strip: true})
	} else {
		segs = append(segs, segment{text: cause, code: paintMessage, strip: true})
	}
	for _, f := range e.Trace {
		segs = append(segs, traceLine(f.Pos.String())...)
		segs = append(segs, segment{text: " in " + f.Function, code: paintDim, strip: true})
		if f.Deferred {
			segs = append(segs, segment{text: " (deferred)", code: paintDim})
		}
	}
	return segs
}

// compileSegments mirrors CompilerError.Error: the label, the message and the position line.
func compileSegments(e *compiler.CompilerError) []segment {
	segs := []segment{
		{text: "Compile Error:", code: paintLabel}, {text: " "}, {text: e.Err.Error(), code: paintMessage, strip: true},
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
		more := " (and 1 more error)"
		if len(list) > 2 {
			more = " (and " + strconv.Itoa(len(list)-1) + " more errors)"
		}
		segs = append(segs, segment{text: more, code: paintDim})
	}
	return segs
}

// parseSegments mirrors parser.Error.Error: the label, the message and, when the error has a position, its line.
func parseSegments(e parser.Error) []segment {
	segs := []segment{{text: "Parse Error:", code: paintLabel}, {text: " "}, {text: e.Msg, code: paintMessage, strip: true}}
	if e.Pos.Filename != "" || e.Pos.IsValid() {
		segs = append(segs, traceLine(e.Pos.String())...)
	}
	return segs
}

// traceLine answers the start of a position line, "\n\tat <pos>".
func traceLine(pos string) []segment {
	return []segment{{text: "\n\t"}, {text: "at", code: paintDim}, {text: " "}, {text: pos, code: paintPosition, strip: true}}
}

// insertHint answers segs with the hint line "\n\thint: <h>" placed where ErrorText places it: before the text's
// first newline, or at its end when it has none.
func insertHint(segs []segment, h string) []segment {
	hint := []segment{
		{text: "\n\t"}, {text: "hint:", code: paintHintWord}, {text: " "}, {text: h, code: paintHint, strip: true},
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
