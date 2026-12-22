package mdterm

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/parser"
)

// The styles of Kavun code's tokens.
var (
	keywordStyle  = Style{FG: Blue}
	constantStyle = Style{FG: Magenta} // true, false, undefined
	typeStyle     = Style{FG: Cyan}    // a builtin type's name
	stringStyle   = Style{FG: Green}   // every text, rune, byte, regex, time, date and uuid literal
	numberStyle   = Style{FG: Yellow}
	commentStyle  = Style{FG: BrightBlack}
	illegalStyle  = Style{FG: Red}
)

// tokenStyle answers the style of a token of Kavun code.
func tokenStyle(tok token.Token, literal string) Style {
	switch tok {
	case tokens.True, tokens.False, tokens.Undefined:
		return constantStyle
	case tokens.Comment:
		return commentStyle
	case tokens.Int, tokens.Float, tokens.Decimal:
		return numberStyle
	case tokens.String, tokens.Char, tokens.RunesString, tokens.BytesString, tokens.ByteChar, tokens.TimeString,
		tokens.RawString, tokens.FString, tokens.DateString, tokens.UUIDString, tokens.RegexString:
		return stringStyle
	case tokens.Illegal:
		return illegalStyle
	case tokens.Ident:
		if literal == "any" || value.IsBuiltinTypeName(literal) {
			return typeStyle
		}
		return Style{}
	}
	if tok.IsKeyword() {
		return keywordStyle
	}
	return Style{}
}

// highlightKavun answers the lines of Kavun code, coloured by Kavun's own scanner. Code the scanner refuses is
// coloured up to the token it refuses; the rest is left plain. It never panics: a panic of the scanner leaves the
// whole block plain.
func highlightKavun(code string) (lines []line) {
	defer func() {
		if recover() != nil {
			lines = plainLines(code)
		}
	}()
	src := []byte(code)
	fs := ast.NewFileSet()
	file := fs.AddFile("", -1, len(src))
	errAt := -1
	sc := parser.NewScanner(file, src, func(at ast.SourceFilePos, _ string) {
		if errAt < 0 || at.Offset < errAt {
			errAt = at.Offset
		}
	}, parser.ScanComments|parser.DoNotInsertSemis)

	type tokSpan struct {
		start int
		style Style
	}
	var toks []tokSpan
	stop := len(src)         // past it, the text is plain
	for range len(src) + 2 { // the scanner makes progress on every call; the bound only guards that
		tok, literal, at := sc.Scan()
		if tok == tokens.EOF {
			break
		}
		start := file.Offset(at)
		if errAt >= 0 {
			stop = min(start, errAt)
			break
		}
		toks = append(toks, tokSpan{start, tokenStyle(tok, literal)})
	}
	stop = max(0, min(stop, len(src)))

	// each token runs to the next one's start, less the spaces between them
	var spans []span
	pos := 0
	emit := func(end int, st Style) {
		if end > pos {
			spans = append(spans, span{text: string(src[pos:end]), style: st})
			pos = end
		}
	}
	for i, t := range toks {
		if t.start >= stop {
			break
		}
		end := stop
		if i+1 < len(toks) && toks[i+1].start < stop {
			end = toks[i+1].start
		}
		tokEnd := t.start + len(strings.TrimRight(string(src[t.start:end]), " \t\r\n"))
		emit(t.start, Style{})
		emit(tokEnd, t.style)
	}
	emit(len(src), Style{})
	return splitLines(spans)
}

// splitLines answers spans cut into lines at their line breaks.
func splitLines(spans []span) []line {
	lines := []line{nil}
	for _, s := range spans {
		parts := strings.Split(s.text, "\n")
		for i, p := range parts {
			if i > 0 {
				lines = append(lines, nil)
			}
			if p = strings.TrimSuffix(p, "\r"); p != "" {
				lines[len(lines)-1] = append(lines[len(lines)-1], span{text: expandTabs(p), style: s.style})
			}
		}
	}
	return lines
}

// plainLines answers code as plain lines.
func plainLines(code string) []line {
	return splitLines([]span{{text: code}})
}

// expandTabs answers s with each tab as four spaces (a terminal's tab stops would not follow the indentation).
func expandTabs(s string) string {
	return strings.ReplaceAll(s, "\t", "    ")
}
