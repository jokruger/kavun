package examples

import "strings"

// LineKind is what a line of an example claims (ClassifyLine).
type LineKind int

const (
	// LineCode is a line with no check: no comment, or a prose comment.
	LineCode LineKind = iota
	// LineResult is `expr // => <render>`: the expression's format() render is Render.
	LineResult
	// LineError is `stmt // Error: <kind>…`: the statement raises an error of kind ErrKind.
	LineError
	// LineResultType is the result-type check of a LineResult line that calls the declaration its example documents:
	// the value is of the declared result type. A kind of Check only — ClassifyLine never answers it.
	LineResultType
)

// String names the kind: "code", "result", "error" or "result type".
func (k LineKind) String() string {
	switch k {
	case LineResult:
		return "result"
	case LineError:
		return "error"
	case LineResultType:
		return "result type"
	}
	return "code"
}

// LineCheck is the reading of one example line.
type LineCheck struct {
	Kind    LineKind
	Code    string // the line without its trailing comment, right-trimmed
	Comment string // the comment text after `//`, trimmed; "" when there is none
	Render  string // LineResult: the expected render (a " — " note removed)
	ErrKind string // LineError: the expected error kind
}

// resultMarker and errorMarker open the two checked comments.
const (
	resultMarker = "=>"
	errorMarker  = "Error:"
	noteSep      = " — "
)

// ClassifyLine reads one example line: its code, its trailing `//` comment (found outside string and character
// literals) and what the comment claims.
func ClassifyLine(line string) LineCheck {
	at := commentStart(line)
	if at < 0 {
		return LineCheck{Kind: LineCode, Code: strings.TrimRight(line, " \t")}
	}
	c := LineCheck{Code: strings.TrimRight(line[:at], " \t"), Comment: strings.TrimSpace(line[at+2:])}
	switch {
	case strings.HasPrefix(c.Comment, resultMarker+" "), c.Comment == resultMarker:
		c.Kind = LineResult
		c.Render = strings.TrimSpace(strings.TrimPrefix(c.Comment, resultMarker))
		if i := strings.Index(c.Render, noteSep); i >= 0 {
			c.Render = strings.TrimSpace(c.Render[:i])
		}
	case strings.HasPrefix(c.Comment, errorMarker):
		c.Kind = LineError
		rest := strings.TrimSpace(strings.TrimPrefix(c.Comment, errorMarker))
		end := strings.IndexAny(rest, ": \t")
		if end < 0 {
			end = len(rest)
		}
		c.ErrKind = rest[:end]
	default:
		c.Kind = LineCode
	}
	return c
}

// commentStart answers the byte offset of the `//` that opens the line's trailing comment, or -1. It skips string
// literals ("…", u"…", b"…", f"…" — the expressions inside an f-string's braces included), raw strings (`…`) and
// character literals ('…').
func commentStart(line string) int {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '/':
			if i+1 < len(line) && line[i+1] == '/' {
				return i
			}
		case '"', '\'':
			i = skipQuoted(line, i)
		case '`':
			if j := strings.IndexByte(line[i+1:], '`'); j >= 0 {
				i += j + 1
			} else {
				return -1
			}
		case 'f':
			if i+1 < len(line) && line[i+1] == '"' && (i == 0 || !isIdentByte(line[i-1])) {
				i = skipFString(line, i+1)
			}
		}
	}
	return -1
}

// skipQuoted answers the index of the quote closing the literal opened at line[open] (backslash escapes honoured),
// or the last index when the line ends first.
func skipQuoted(line string, open int) int {
	q := line[open]
	for i := open + 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case q:
			return i
		}
	}
	return len(line) - 1
}

// skipFString answers the index of the quote closing the f-string opened at line[open]: inside its `{…}`
// replacement fields, nested string literals are skipped whole.
func skipFString(line string, open int) int {
	depth := 0
	for i := open + 1; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && depth == 0:
			i++
		case c == '{':
			depth++
		case c == '}' && depth > 0:
			depth--
		case c == '"' && depth == 0:
			return i
		case (c == '"' || c == '\'') && depth > 0:
			i = skipQuoted(line, i)
		}
	}
	return len(line) - 1
}

func isIdentByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
