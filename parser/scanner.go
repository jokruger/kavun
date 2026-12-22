package parser

import (
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/text"
)

// byte order mark
const bom = 0xFEFF

// ScanMode represents a scanner mode.
type ScanMode int

// List of scanner modes.
const (
	ScanComments ScanMode = 1 << iota
	DoNotInsertSemis
)

// ScannerErrorHandler is an error handler for the scanner.
type ScannerErrorHandler func(at ast.SourceFilePos, msg string)

// Scanner reads the Kavun source text.
type Scanner struct {
	file         *ast.SourceFile                              // source file handle
	src          []byte                                       // source
	ch           rune                                         // current character
	offset       int                                          // character offset
	readOffset   int                                          // reading offset (position after current character)
	lineOffset   int                                          // current line offset
	insertSemi   bool                                         // insert a semicolon before next newline
	errorHandler ScannerErrorHandler                          // error reporting; or nil
	hintHandler  func(at ast.SourceFilePos, msg, hint string) // error reporting with a hint (the parser's); or nil
	errorCount   int                                          // number of errors encountered
	mode         ScanMode
}

// ScannerBackup represents a backup of the scanner state.
type ScannerBackup struct {
	lines      int
	ch         rune
	offset     int
	readOffset int
	lineOffset int
	insertSemi bool
	errorCount int
}

// NewScanner creates a Scanner.
func NewScanner(file *ast.SourceFile, src []byte, errorHandler ScannerErrorHandler, mode ScanMode) *Scanner {
	if file.Size != len(src) {
		panic(fmt.Sprintf("file size (%d) does not match src len (%d)", file.Size, len(src)))
	}

	file.SetSource(src) // reported positions count their character columns from it

	s := &Scanner{
		file:         file,
		src:          src,
		errorHandler: errorHandler,
		ch:           ' ',
		mode:         mode,
	}

	s.next()
	if s.ch == bom {
		s.next() // ignore BOM at file beginning
	}

	return s
}

// Backup returns a backup of the scanner state.
func (s *Scanner) Backup() ScannerBackup {
	return ScannerBackup{
		lines:      len(s.file.Lines),
		ch:         s.ch,
		offset:     s.offset,
		readOffset: s.readOffset,
		lineOffset: s.lineOffset,
		insertSemi: s.insertSemi,
		errorCount: s.errorCount,
	}
}

// Restore restores the scanner state from a backup.
func (s *Scanner) Restore(b ScannerBackup) {
	s.file.Lines = s.file.Lines[:b.lines]
	s.ch = b.ch
	s.offset = b.offset
	s.readOffset = b.readOffset
	s.lineOffset = b.lineOffset
	s.insertSemi = b.insertSemi
	s.errorCount = b.errorCount
}

// ErrorCount returns the number of errors.
func (s *Scanner) ErrorCount() int {
	return s.errorCount
}

// Scan returns a token, token literal and its position.
func (s *Scanner) Scan() (tok token.Token, literal string, at pos.Pos) {
	s.skipWhitespace()

	at = s.file.FileSetPos(s.offset)

	insertSemi := false

	// determine token value
	switch ch := s.ch; {
	case isLetter(ch):
		literal = s.scanIdentifier()
		if s.ch == '\'' && literal == "b" {
			s.next() // consume '\''
			insertSemi = true
			tok = tokens.ByteChar
			literal = s.scanRune(escapeStrict)
			break
		}
		if s.ch == '"' && (literal == "u" || literal == "b" || literal == "t" || literal == "d" || literal == "r" || literal == "f" || literal == "uuid" || literal == "re") {
			s.next() // consume '"'
			insertSemi = true
			switch literal {
			case "u":
				tok = tokens.RunesString
				literal = s.scanString(escapeRunes)
			case "b":
				tok = tokens.BytesString
				literal = s.scanString(escapeStrict)
			case "t":
				tok = tokens.TimeString
				literal = s.scanString(escapeStrict)
			case "d":
				tok = tokens.DateString
				literal = s.scanString(escapeStrict)
			case "uuid":
				tok = tokens.UUIDString
				literal = s.scanString(escapeStrict)
			case "r":
				tok = tokens.RawString
				literal = s.scanRawDoubleQuoteString()
			case "re":
				tok = tokens.RegexString
				literal = s.scanRegexString()
			case "f":
				tok = tokens.FString
				literal = s.scanFString()
			}
			break
		}
		tok = token.Lookup(literal)
		switch tok {
		case tokens.Ident, tokens.Break, tokens.Continue, tokens.Return,
			tokens.Export, tokens.True, tokens.False, tokens.Undefined:
			insertSemi = true
		}
	case ('0' <= ch && ch <= '9') || (ch == '.' && '0' <= s.peek() && s.peek() <= '9'):
		insertSemi = true
		tok, literal = s.scanNumber()
	default:
		s.next() // always make progress

		switch ch {
		case -1: // EOF
			if s.insertSemi {
				s.insertSemi = false // EOF consumed
				return tokens.Semicolon, "\n", at
			}
			tok = tokens.EOF
		case '\n':
			// we only reach here if s.insertSemi was set in the first place
			if s.continuesWithSelector() {
				// newline before selector is a line continuation, not a statement break
				s.insertSemi = false
				return s.Scan()
			}
			s.insertSemi = false // newline consumed
			return tokens.Semicolon, "\n", at
		case '"':
			insertSemi = true
			tok = tokens.String
			literal = s.scanString(escapeOctets)
		case '\'':
			insertSemi = true
			tok = tokens.Char
			literal = s.scanRune(escapeRunes)
		case '`':
			insertSemi = true
			tok = tokens.String
			literal = s.scanRawString()
		case ':':
			tok = s.switch2(tokens.Colon, tokens.Define)
		case '.':
			tok = tokens.Period
			if s.ch == '.' {
				if s.peek() == '.' {
					s.next()
					s.next() // consume last '.'
					tok = tokens.Ellipsis
				} else {
					s.next() // consume second '.'
					tok = tokens.DotDot
				}
			}
		case ',':
			tok = tokens.Comma
		case '@':
			tok = tokens.At
		case '?':
			if s.ch == '?' {
				s.next()
				tok = s.switch2(tokens.Fallback, tokens.FallbackAssign)
			} else {
				tok = s.switch2(tokens.Question, tokens.QuestionAssign)
			}
		case ';':
			tok = tokens.Semicolon
			literal = ";"
		case '(':
			tok = tokens.LParen
		case ')':
			insertSemi = true
			tok = tokens.RParen
		case '[':
			tok = tokens.LBrack
		case ']':
			insertSemi = true
			tok = tokens.RBrack
		case '{':
			tok = tokens.LBrace
		case '}':
			insertSemi = true
			tok = tokens.RBrace
		case '+':
			tok = s.switch3(tokens.Add, tokens.AddAssign, '+', tokens.Inc)
			if tok == tokens.Inc {
				insertSemi = true
			}
		case '-':
			tok = s.switch3(tokens.Sub, tokens.SubAssign, '-', tokens.Dec)
			if tok == tokens.Dec {
				insertSemi = true
			}
		case '*':
			tok = s.switch2(tokens.Mul, tokens.MulAssign)
		case '/':
			if s.ch == '/' || s.ch == '*' {
				// comment
				if s.insertSemi && s.findLineEnd() {
					// reset position to the beginning of the comment
					s.ch = '/'
					s.offset = s.file.Offset(at)
					s.readOffset = s.offset + 1
					s.insertSemi = false // newline consumed
					return tokens.Semicolon, "\n", at
				}
				comment := s.scanComment()
				if s.mode&ScanComments == 0 {
					// skip comment
					s.insertSemi = false // newline consumed
					return s.Scan()
				}
				tok = tokens.Comment
				literal = comment
			} else {
				tok = s.switch2(tokens.Quo, tokens.QuoAssign)
			}
		case '%':
			tok = s.switch2(tokens.Rem, tokens.RemAssign)
		case '^':
			tok = s.switch2(tokens.Xor, tokens.XorAssign)
		case '<':
			tok = s.switch4(tokens.Less, tokens.LessEq, '<',
				tokens.Shl, tokens.ShlAssign)
		case '>':
			tok = s.switch4(tokens.Greater, tokens.GreaterEq, '>',
				tokens.Shr, tokens.ShrAssign)
		case '=':
			switch s.ch {
			case '=':
				s.next()
				tok = tokens.Equal
			case '>':
				s.next()
				tok = tokens.Arrow
			default:
				tok = tokens.Assign
			}
		case '!':
			tok = s.switch2(tokens.Not, tokens.NotEqual)
		case '&':
			if s.ch == '^' {
				s.next()
				tok = s.switch2(tokens.AndNot, tokens.AndNotAssign)
			} else {
				tok = s.switch3(tokens.And, tokens.AndAssign, '&', tokens.LAnd)
			}
		case '|':
			tok = s.switch3(tokens.Or, tokens.OrAssign, '|', tokens.LOr)
		default:
			// next reports unexpected BOMs - don't repeat
			if ch != bom {
				s.error(s.file.Offset(at),
					fmt.Sprintf("illegal character %#U", ch))
			}
			insertSemi = s.insertSemi // preserve insertSemi info
			tok = tokens.Illegal
			literal = string(ch)
		}
	}
	if s.mode&DoNotInsertSemis == 0 {
		s.insertSemi = insertSemi
	}
	return
}

// continuesWithSelector reports whether the next line continues the chain that ends this one: it starts with a '.'
// (`.name`, `.?name`, `.(a, b)`, `..hi`), but not with '...' — a line that starts with an ellipsis is a statement of
// its own (`...rest := v`).
func (s *Scanner) continuesWithSelector() bool {
	backup := s.Backup()
	defer s.Restore(backup)

	for s.ch == ' ' || s.ch == '\t' || s.ch == '\r' {
		s.next()
	}
	if s.ch != '.' {
		return false
	}
	s.next()
	if s.ch != '.' {
		return true
	}
	s.next()
	return s.ch != '.'
}

func (s *Scanner) next() {
	if s.readOffset < len(s.src) {
		s.offset = s.readOffset
		if s.ch == '\n' {
			s.lineOffset = s.offset
			s.file.AddLine(s.offset)
		}
		r, w := rune(s.src[s.readOffset]), 1
		switch {
		case r == 0:
			s.error(s.offset, "illegal character NUL")
		case r >= utf8.RuneSelf:
			// not ASCII
			r, w = utf8.DecodeRune(s.src[s.readOffset:])
			if r == utf8.RuneError && w == 1 {
				s.error(s.offset, "illegal UTF-8 encoding")
			} else if r == bom && s.offset > 0 {
				s.error(s.offset, "illegal byte order mark")
			}
		}
		s.readOffset += w
		s.ch = r
	} else {
		s.offset = len(s.src)
		if s.ch == '\n' {
			s.lineOffset = s.offset
			s.file.AddLine(s.offset)
		}
		s.ch = -1 // eof
	}
}

func (s *Scanner) peek() byte {
	if s.readOffset < len(s.src) {
		return s.src[s.readOffset]
	}
	return 0
}

func (s *Scanner) error(offset int, msg string) {
	if s.errorHandler != nil {
		s.errorHandler(s.file.Position(s.file.FileSetPos(offset)), msg)
	}
	s.errorCount++
}

// errorHint reports an error with a hint — what to write instead — to the hint handler when there is one, else as
// error does, without the hint.
func (s *Scanner) errorHint(offset int, msg, hint string) {
	if s.hintHandler == nil {
		s.error(offset, msg)
		return
	}
	s.hintHandler(s.file.Position(s.file.FileSetPos(offset)), msg, hint)
	s.errorCount++
}

func (s *Scanner) scanComment() string {
	// initial '/' already consumed; s.ch == '/' || s.ch == '*'
	offs := s.offset - 1 // position of initial '/'
	var numCR int

	if s.ch == '/' {
		//-style comment
		// (the final '\n' is not considered part of the comment)
		s.next()
		for s.ch != '\n' && s.ch >= 0 {
			if s.ch == '\r' {
				numCR++
			}
			s.next()
		}
		goto exit
	}

	/*-style comment */
	s.next()
	for s.ch >= 0 {
		ch := s.ch
		if ch == '\r' {
			numCR++
		}
		s.next()
		if ch == '*' && s.ch == '/' {
			s.next()
			goto exit
		}
	}

	s.error(offs, "comment not terminated")

exit:
	lit := s.src[offs:s.offset]

	// On Windows, a (//-comment) line may end in "\r\n".
	// Remove the final '\r' before analyzing the text for line directives (matching the compiler).
	// Remove any other '\r' afterwards (matching the pre-existing behavior of the scanner).
	if numCR > 0 && len(lit) >= 2 && lit[1] == '/' && lit[len(lit)-1] == '\r' {
		lit = lit[:len(lit)-1]
		numCR--
	}
	if numCR > 0 {
		lit = StripCR(lit, lit[1] == '*')
	}
	return string(lit)
}

func (s *Scanner) findLineEnd() bool {
	// initial '/' already consumed

	defer func(offs int) {
		// reset scanner state to where it was upon calling findLineEnd
		s.ch = '/'
		s.offset = offs
		s.readOffset = offs + 1
		s.next() // consume initial '/' again
	}(s.offset - 1)

	// read ahead until a newline, EOF, or non-comment tok is found
	for s.ch == '/' || s.ch == '*' {
		if s.ch == '/' {
			//-style comment always contains a newline
			return true
		}
		/*-style comment: look for newline */
		s.next()
		for s.ch >= 0 {
			ch := s.ch
			if ch == '\n' {
				return true
			}
			s.next()
			if ch == '*' && s.ch == '/' {
				s.next()
				break
			}
		}
		s.skipWhitespace() // s.insertSemi is set
		if s.ch < 0 || s.ch == '\n' {
			return true
		}
		if s.ch != '/' {
			// non-comment tok
			return false
		}
		s.next() // consume '/'
	}
	return false
}

func (s *Scanner) scanIdentifier() string {
	offs := s.offset
	for isLetter(s.ch) || isDigit(s.ch) {
		s.next()
	}
	return string(s.src[offs:s.offset])
}

func (s *Scanner) scanDigits(base int) {
	for s.ch == '_' || digitVal(s.ch) < base {
		s.next()
	}
}

func (s *Scanner) scanNumber() (token.Token, string) {
	offs := s.offset
	var tok token.Token = tokens.Int
	base := 10

	// Determine base
	switch {
	case s.ch == '0' && lower(s.peek()) == 'b':
		base = 2
		s.next()
		s.next()
	case s.ch == '0' && lower(s.peek()) == 'o':
		base = 8
		s.next()
		s.next()
	case s.ch == '0' && lower(s.peek()) == 'x':
		base = 16
		s.next()
		s.next()
	}

	// Scan whole number
	s.scanDigits(base)

	// Scan fractional part. A '.' followed by another '.' starts a range operator ('..'/'...'), and a '.' followed by
	// a letter or '_' starts a member access on the integer (30.seconds(), 5.len()) — neither is a decimal point, so
	// leave the '.' unconsumed for the next Scan() call. (So 1.e5 is not a float: write 1e5 or 1.0e5.)
	if s.ch == '.' && s.peek() != '.' && !isLetter(rune(s.peek())) && (base == 10 || base == 16) {
		tok = tokens.Float
		s.next()
		s.scanDigits(base)
	}

	// Scan exponent
	if s.ch == 'e' || s.ch == 'E' || s.ch == 'p' || s.ch == 'P' {
		tok = tokens.Float
		s.next()
		if s.ch == '-' || s.ch == '+' {
			s.next()
		}
		offs := s.offset
		s.scanDigits(10)
		if offs == s.offset {
			s.error(offs, "exponent has no digits")
		}
	}

	// Scan type suffix (base-10 only; f/d are valid hex digits in other bases)
	if base == 10 {
		if s.ch == 'f' {
			tok = tokens.Float
			s.next()
		} else if s.ch == 'd' {
			tok = tokens.Decimal
			s.next()
		}
	}

	return tok, string(s.src[offs:s.offset])
}

// escapeMode says which surrogate escapes a literal accepts. Every literal refuses a surrogate code point,
// except the octet escape runes U+DC80–U+DCFF (internal/text/escape.go), spelled `\udcNN` / `\U0000DCNN`.
type escapeMode int

const (
	// escapeStrict refuses every surrogate: bytes, byte, time and date literals.
	escapeStrict escapeMode = iota
	// escapeOctets refuses every surrogate, and an escape rune with a hint to write its octet: string literals.
	escapeOctets
	// escapeRunes accepts an escape rune: rune and runes literals.
	escapeRunes
	// escapeFString validates nothing: an f-string body holds literal text and expressions (whose own literals
	// may be raw), and the scanner cannot tell them apart. It only steps over `\X`, so `\"` and `\\` do not end the
	// token; the parser checks the literal text with the string rule, the sub-parser each expression.
	escapeFString
)

// octetEscapeMsg is the message refusing an escape rune spelled in a string literal, and octetEscapeHint its hint: a
// string holds octets, and the octet's own spelling is \xNN.
func octetEscapeMsg(spelled string) string {
	return spelled + " is an octet escape"
}

func octetEscapeHint(r rune) string {
	return fmt.Sprintf("write \\x%02x in a string literal", text.EscapeRuneOctet(r))
}

func (s *Scanner) scanEscape(quote rune, mode escapeMode) bool {
	offs := s.offset

	if mode == escapeFString {
		if s.ch != '\n' && s.ch >= 0 { // a newline or EOF is left for the caller to report
			s.next()
		}
		return true
	}

	var n int
	var base, max uint32
	switch s.ch {
	case 'a', 'b', 'f', 'n', 'r', 't', 'v', '\\', quote:
		s.next()
		return true
	case '0', '1', '2', '3', '4', '5', '6', '7':
		n, base, max = 3, 8, 255
	case 'x':
		s.next()
		n, base, max = 2, 16, 255
	case 'u':
		s.next()
		n, base, max = 4, 16, unicode.MaxRune
	case 'U':
		s.next()
		n, base, max = 8, 16, unicode.MaxRune
	default:
		msg := "unknown escape sequence"
		if s.ch < 0 {
			msg = "escape sequence not terminated"
		}
		s.error(offs, msg)
		return false
	}

	var x uint32
	for n > 0 {
		d := uint32(digitVal(s.ch))
		if d >= base {
			msg := fmt.Sprintf(
				"illegal character %#U in escape sequence", s.ch)
			if s.ch < 0 {
				msg = "escape sequence not terminated"
			}
			s.error(s.offset, msg)
			return false
		}
		x = x*base + d
		s.next()
		n--
	}

	if x > max {
		s.error(offs, "escape sequence is invalid Unicode code point")
		return false
	}
	if 0xD800 <= x && x < 0xE000 {
		if text.IsEscapeRune(rune(x)) {
			switch mode {
			case escapeRunes:
				return true
			case escapeOctets:
				s.errorHint(offs, octetEscapeMsg(string(s.src[offs-1:s.offset])), octetEscapeHint(rune(x)))
				return false
			}
		}
		s.error(offs, "escape sequence is invalid Unicode code point")
		return false
	}
	return true
}

func (s *Scanner) scanRune(mode escapeMode) string {
	offs := s.offset - 1 // '\'' opening already consumed

	valid := true
	n := 0
	for {
		ch := s.ch
		if ch == '\n' || ch < 0 {
			// only report error if we don't have one already
			if valid {
				s.error(offs, "rune literal not terminated")
				valid = false
			}
			break
		}
		s.next()
		if ch == '\'' {
			break
		}
		n++
		if ch == '\\' {
			if !s.scanEscape('\'', mode) {
				valid = false
			}
			// continue to read to closing quote
		}
	}

	if valid && n != 1 {
		s.error(offs, "illegal rune literal")
	}
	return string(s.src[offs:s.offset])
}

func (s *Scanner) scanString(mode escapeMode) string {
	offs := s.offset - 1 // '"' opening already consumed

	for {
		ch := s.ch
		if ch == '\n' || ch < 0 {
			s.error(offs, "string literal not terminated")
			break
		}
		s.next()
		if ch == '"' {
			break
		}
		if ch == '\\' {
			s.scanEscape('"', mode)
		}
	}
	return string(s.src[offs:s.offset])
}

// scanFString scans the body of f-string (the leading f" has already been consumed). It returns the literal including
// the surrounding quotes. The scanner does not parse braces; it only finds the matching closing '"', honoring backslash
// escapes the same way scanString does.
func (s *Scanner) scanFString() string {
	offs := s.offset - 1 // '"' opening already consumed
	for {
		ch := s.ch
		if ch == '\n' || ch < 0 {
			s.error(offs, "f-string literal not terminated")
			break
		}
		s.next()
		if ch == '"' {
			break
		}
		if ch == '\\' {
			s.scanEscape('"', escapeFString)
		}
	}
	return string(s.src[offs:s.offset])
}

func (s *Scanner) scanRawString() string {
	offs := s.offset - 1 // '`' opening already consumed

	hasCR := false
	for {
		ch := s.ch
		if ch < 0 {
			s.error(offs, "raw string literal not terminated")
			break
		}

		s.next()

		if ch == '`' {
			break
		}

		if ch == '\r' {
			hasCR = true
		}
	}

	lit := s.src[offs:s.offset]
	if hasCR {
		lit = StripCR(lit, false)
	}
	return string(lit)
}

// scanRawDoubleQuoteString reads the body of r"…" after its opening quote: raw, on one line, answered with its
// quotes. A backslash pairs only with a quote right after it, so `\"` does not end the literal.
func (s *Scanner) scanRawDoubleQuoteString() string {
	return s.scanRawLine("raw string literal not terminated", func(next rune) bool { return next == '"' })
}

// scanRegexString reads the body of re"…" after its opening quote, raw and on one line, and answers it with its
// quotes. A backslash and the character after it are read as a pair, so `\"` does not end the literal and `\\` is
// one escaped backslash (`re"a\\"` ends after it); nothing is unescaped — the pattern reaches RE2 as written, where
// `\"` matches `"`.
func (s *Scanner) scanRegexString() string {
	return s.scanRawLine("regex literal not terminated", func(next rune) bool { return next != '\n' && next >= 0 })
}

// scanRawLine reads a raw one-line literal after its opening quote, up to the closing quote, and answers it with its
// quotes. pairs says whether a backslash takes the character after it (passed as next) along, so that character —
// a quote included — never ends the literal. A newline or the end of input first is reported as notTerminated.
func (s *Scanner) scanRawLine(notTerminated string, pairs func(next rune) bool) string {
	offs := s.offset - 1 // '"' opening already consumed

	for {
		ch := s.ch
		if ch == '\n' || ch < 0 {
			s.error(offs, notTerminated)
			break
		}
		s.next()
		if ch == '"' {
			break
		}
		if ch == '\\' && pairs(s.ch) {
			s.next() // the paired character
		}
	}
	return string(s.src[offs:s.offset])
}

// StripCR removes carriage return characters.
func StripCR(b []byte, comment bool) []byte {
	c := make([]byte, len(b))
	i := 0
	for j, ch := range b {
		// In a /*-style comment, don't strip \r from *\r/ (incl. sequences of
		// \r from *\r\r...\r/) since the resulting  */ would terminate the
		// comment too early unless the \r is immediately following the opening
		// /* in which case it's ok because /*/ is not closed yet.
		if ch != '\r' || comment && i > len("/*") && c[i-1] == '*' &&
			j+1 < len(b) && b[j+1] == '/' {
			c[i] = ch
			i++
		}
	}
	return c[:i]
}

func (s *Scanner) skipWhitespace() {
	for s.ch == ' ' || s.ch == '\t' || s.ch == '\n' && !s.insertSemi ||
		s.ch == '\r' {
		s.next()
	}
}

func (s *Scanner) switch2(tok0, tok1 token.Token) token.Token {
	if s.ch == '=' {
		s.next()
		return tok1
	}
	return tok0
}

func (s *Scanner) switch3(
	tok0, tok1 token.Token,
	ch2 rune,
	tok2 token.Token,
) token.Token {
	if s.ch == '=' {
		s.next()
		return tok1
	}
	if s.ch == ch2 {
		s.next()
		return tok2
	}
	return tok0
}

func (s *Scanner) switch4(
	tok0, tok1 token.Token,
	ch2 rune,
	tok2, tok3 token.Token,
) token.Token {
	if s.ch == '=' {
		s.next()
		return tok1
	}
	if s.ch == ch2 {
		s.next()
		if s.ch == '=' {
			s.next()
			return tok3
		}
		return tok2
	}
	return tok0
}

func isLetter(ch rune) bool {
	return 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || ch == '_' ||
		ch >= utf8.RuneSelf && unicode.IsLetter(ch)
}

func isDigit(ch rune) bool {
	return '0' <= ch && ch <= '9' ||
		ch >= utf8.RuneSelf && unicode.IsDigit(ch)
}

func digitVal(ch rune) int {
	switch {
	case '0' <= ch && ch <= '9':
		return int(ch - '0')
	case 'a' <= ch && ch <= 'f':
		return int(ch - 'a' + 10)
	case 'A' <= ch && ch <= 'F':
		return int(ch - 'A' + 10)
	}
	return 16 // larger than any legal digit val
}

func lower(c byte) byte {
	return c | ('x' - 'X')
}
