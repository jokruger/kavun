package kavungen

import (
	"fmt"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/ast"
	ktoken "github.com/jokruger/kavun/core/token"
	ktokens "github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	kparser "github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/reference"
	"github.com/jokruger/kavun/signature"
)

// directivePrefix starts every line the generator reads. A line with a space after `//`, or another tool's
// directive (`//go:`, `//nolint:`), is not ours.
const directivePrefix = "//kavun:"

// Kind is a directive's kind, the word after `//kavun:`.
type Kind string

// The directive kinds; see the package documentation for what each one declares.
const (
	KindType     Kind = "type"
	KindMember   Kind = "member"
	KindBuiltins Kind = "builtins"
	KindBuiltin  Kind = "builtin"
	KindModule   Kind = "module"
	KindFn       Kind = "fn"
	KindConst    Kind = "const"
	KindNames    Kind = "names"
	KindEnum     Kind = "enum"
)

// attachedToFunc reports whether a kind must sit directly above the Go function it declares (in that function's doc
// comment); every other kind is free-standing.
func (k Kind) attachedToFunc() bool {
	return k == KindMember || k == KindBuiltin || k == KindFn
}

// attachedToVar reports whether a kind must sit directly above the package-level Go variable it declares (in that
// variable's doc comment).
func (k Kind) attachedToVar() bool {
	return k == KindConst || k == KindNames || k == KindEnum
}

// isPageRoot reports whether a kind's doc block heads a generated page, the only place a `#` or `##` heading may
// appear (an entry's heading is a generated `###`; its body uses `###` and deeper, nesting under it).
func (k Kind) isPageRoot() bool {
	return k == KindType || k == KindModule || k == KindBuiltins || k == KindEnum
}

// needsSummary reports whether a kind's doc block must open with a summary sentence.
func (k Kind) needsSummary() bool {
	return k != KindBuiltins && k != KindNames
}

// Directive is one parsed `//kavun:` line together with the doc block of its comment group.
type Directive struct {
	Kind Kind
	Pos  token.Position // the directive line

	Name     string          // type, member, builtin, module, fn or const name
	Pure     bool            // member, builtin, module, fn
	Template string          // member, builtin, fn: the signature template verbatim (the header's parameter lists)
	Sig      signature.Shape // parsed from Template
	// Result is what a member, builtin or fn answers — its header's result declaration as written (`string`,
	// `int quotient, int remainder`) — and a const's type expression as written (`float`).
	Result string
	// Results is a member's, builtin's or fn's result declaration, one entry per result; nil for the other kinds.
	Results []reference.Result
	// TypeNames are the type names a member's, builtin's or fn's header, or a const's type, writes (but `any` and
	// `undefined`), each once: they must name types the run or a loaded reference declares (checkTypeNames).
	TypeNames []string
	Slot      int    // builtin, fn
	GoFunc    string // the Go function to call: the attached body
	GoVar     string // const: the Go variable holding the value; names: the Go variable holding the map; enum: the *core.Enum variable the generated code sets
	// ModuleID is a module's type id, the Go expression of its id= field: an identifier of the package
	// ("myModule") or a core/value constant ("value.ModuleMath").
	ModuleID string
	// Names is what a //kavun:names declares: one member name per key of its map literal, in source order.
	Names []NameDecl
	// Elements is what a //kavun:enum declares: its element names, in declaration order.
	Elements []string
	// Values is a //kavun:enum's values= field: the package-level Go variable holding the elements' values, a
	// []core.Value with one value per element in declaration order; "" when the elements hold none.
	Values string

	Doc Doc

	// Sections lists a page root's headings outside fenced blocks, with their positions: a `##` heading equal to the
	// one kavun-docs adds (Members, Functions) is refused where the page gets that list, and a heading whose slug is
	// an entry's name everywhere; a link names a heading by its slug.
	Sections []Section
}

// NameDecl is one entry of a //kavun:names map literal: an embedder member name and the Go constant of its id.
type NameDecl struct {
	Key  string // the constant (member.ID) of the package keying the entry: "MemberDouble"
	Name string // the member name: "double"
	Pos  token.Position
}

// Section is one heading of a page root's doc block.
type Section struct {
	Title string // the heading's text, without its `#` markers
	Level int    // the number of `#`: 2 for `##`
	Pos   token.Position
}

// Doc is the doc block of a directive: the comment lines of its group other than directive lines, with the `// `
// prefix stripped.
type Doc struct {
	Summary    string           // the first paragraph, its lines joined with single spaces
	SummaryPos []token.Position // the position of each source line of the summary
	SummaryAt  []int            // the byte offset in Summary where each of those lines starts
	Body       []string         // the lines after the summary (markdown, kept verbatim; leading/trailing blank lines dropped)
	// BodyPos holds the source position of each line of Body (the examples' file:line, see Examples).
	BodyPos []token.Position
}

var (
	namePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	// typeNamePattern admits a module-owned type's prefixed name, "fs.file" (CLAUDE.md "Module-owned types").
	typeNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*)?$`)
	// moduleIDPattern is a module's id=: a Go identifier, or an exported constant of core/value qualified by it.
	moduleIDPattern = regexp.MustCompile(`^(value\.\p{Lu}[\p{L}\p{Nd}_]*|[\p{L}_][\p{L}\p{Nd}_]*)$`)
)

// parseDirective parses the text after `//kavun:`. The doc block, position and attached function are the caller's.
func parseDirective(text string) (Directive, error) {
	kindText, rest, _ := strings.Cut(text, " ")
	rest = strings.TrimSpace(rest)
	d := Directive{Kind: Kind(kindText)}

	switch d.Kind {
	case KindType:
		// //kavun:type <name>
		if !isSingleWord(rest) || !typeNamePattern.MatchString(rest) {
			return d, fmt.Errorf("malformed directive: want `//kavun:type <name>` (a name, or module.name for a module-owned type)")
		}
		d.Name = rest

	case KindBuiltins:
		// //kavun:builtins
		if rest != "" {
			return d, fmt.Errorf("malformed directive: `//kavun:builtins` takes no fields")
		}

	case KindNames:
		// //kavun:names
		if rest != "" {
			return d, fmt.Errorf("malformed directive: `//kavun:names` takes no fields")
		}

	case KindModule:
		// //kavun:module <name> id=<go ident> pure|impure
		fields := strings.Fields(rest)
		if len(fields) != 3 || !namePattern.MatchString(fields[0]) {
			return d, fmt.Errorf("malformed directive: want `//kavun:module <name> id=<go ident> pure|impure`")
		}
		d.Name = fields[0]
		id, ok := strings.CutPrefix(fields[1], "id=")
		if !ok {
			return d, fmt.Errorf("malformed directive: want `//kavun:module <name> id=<go ident> pure|impure` (id= names the module's type id: an identifier of the package, or value.<Ident>)")
		}
		if !moduleIDPattern.MatchString(id) {
			return d, fmt.Errorf("malformed directive: id=%s is not a Go identifier of the package or value.<Ident>", id)
		}
		d.ModuleID = id
		pure, err := parsePurity(fields[2])
		if err != nil {
			return d, err
		}
		d.Pure = pure

	case KindMember:
		// //kavun:member <name> pure|impure func(<params>) <result>
		name, purity, tail, ok := cutWord2(rest)
		if !ok {
			return d, fmt.Errorf("malformed directive: want `//kavun:member <name> pure|impure func(<params>) <result>`")
		}
		if err := d.setCommon(name, purity, tail); err != nil {
			return d, err
		}

	case KindBuiltin, KindFn:
		// //kavun:builtin <name> slot=<n> pure|impure func(<params>) <result>   (fn: the same)
		name, slotText, tail, ok := cutWord2(rest)
		purity, tail, ok2 := strings.Cut(tail, " ")
		if !ok || !ok2 || !strings.HasPrefix(slotText, "slot=") {
			return d, fmt.Errorf("malformed directive: want `//kavun:%s <name> slot=<n> pure|impure func(<params>) <result>`", d.Kind)
		}
		slot, err := strconv.Atoi(strings.TrimPrefix(slotText, "slot="))
		if err != nil || slot < 0 {
			return d, fmt.Errorf("malformed directive: slot %q is not a non-negative number", strings.TrimPrefix(slotText, "slot="))
		}
		d.Slot = slot
		if err := d.setCommon(name, purity, strings.TrimSpace(tail)); err != nil {
			return d, err
		}

	case KindConst:
		// //kavun:const <type> <name>
		if err := d.setConst(rest); err != nil {
			return d, err
		}

	case KindEnum:
		// //kavun:enum <name> <element> <element> …
		if err := d.setEnum(rest); err != nil {
			return d, err
		}

	case "":
		return d, fmt.Errorf("malformed directive: missing kind after `//kavun:`")
	default:
		return d, fmt.Errorf("unknown directive kind %q", kindText)
	}
	return d, nil
}

// setConst fills and checks a const directive's name and type from decl, the declaration as written: a typed name
// as a declaration writes a typed variable, `float pi`, parsed by the compiler's parser (parser.ParseTypedName). The
// type follows a header's rules (checkTypeExpr: `undefined` refused, `any` never combined; its names checked once the
// run's types are known, checkTypeNames), and is written in the spelling the parser renders it in.
func (d *Directive) setConst(decl string) error {
	const want = "want `//kavun:const <type> <name>`, as a typed variable is declared (`//kavun:const float pi`)"
	if name, typ, ok := strings.Cut(decl, " -> "); ok {
		// the old spelling: the swapped one is advised only when it is accepted, in the parser's rendering
		if te, id, err := kparser.ParseTypedName(strings.TrimSpace(typ) + " " + strings.TrimSpace(name)); err == nil {
			fix := te.String() + " " + id.Name
			if (&Directive{Kind: KindConst}).setConst(fix) == nil {
				return fmt.Errorf("malformed directive: //kavun:const %q: %s: write `//kavun:const %s`", decl, want, fix)
			}
		}
		return fmt.Errorf("malformed directive: //kavun:const %q: %s", decl, want)
	}
	te, id, err := kparser.ParseTypedName(decl)
	if err != nil {
		return fmt.Errorf("malformed directive: //kavun:const %q: %s: %s", decl, want, parseMessage(err))
	}
	if !namePattern.MatchString(id.Name) {
		return fmt.Errorf("malformed directive: %q is not a name ([a-z_][a-z0-9_]*)", id.Name)
	}
	d.Name = id.Name
	if slices.ContainsFunc(te.Names, func(n ast.TypeName) bool { return n.Name == "undefined" }) {
		return fmt.Errorf("malformed directive: //kavun:const %s %q: a constant holds a value: `undefined` is no constant's type", d.Name, decl)
	}
	if err := checkTypeExpr(te, false); err != nil {
		return fmt.Errorf("malformed directive: //kavun:const %s %q: %v", d.Name, decl, err)
	}
	if spelled := te.String() + " " + id.Name; decl != spelled {
		return fmt.Errorf("malformed directive: //kavun:const %s %q: the parser reads it as %s: write it in that spelling", d.Name, decl, spelled)
	}
	d.Result = te.String()
	d.TypeNames = appendTypeNames(nil, te)
	return nil
}

// setEnum fills and checks an enum's name and elements from decl, `<name> [values=<GoVar>] <element> <element> …`: a
// name and element names ([a-z_][a-z0-9_]*, no keyword, `_` never), at least one element, each once. A dotted name,
// `module.name`, is a module's enum: each part is such a name, and the module must be one the run or a loaded
// reference declares (checkEnumNames). values= names the package-level Go variable holding the elements' values (a
// []core.Value, one per element in declaration order), which the generated registration passes.
func (d *Directive) setEnum(decl string) error {
	const want = "want `//kavun:enum <name> [values=<GoVar>] <element> <element> …` (the element names in declaration order)"
	fields := strings.Fields(decl)
	if len(fields) == 0 {
		return fmt.Errorf("malformed directive: %s", want)
	}
	name := fields[0]
	if !typeNamePattern.MatchString(name) {
		return fmt.Errorf("malformed directive: %s", want)
	}
	for _, part := range strings.Split(name, ".") {
		switch {
		case isKeyword(part):
			return fmt.Errorf("malformed directive: //kavun:enum %s: %q is a keyword: an enum takes a name of its own", name, part)
		case value.IsBuiltinTypeName(part):
			return fmt.Errorf("malformed directive: //kavun:enum %s: %q is a builtin type's name: an enum takes a name of its own", name, part)
		case reservedEnumNames[part]:
			return fmt.Errorf("malformed directive: //kavun:enum %s: %q is reserved: an enum takes a name of its own", name, part)
		}
	}
	d.Name = fields[0]
	fields = fields[1:]
	if len(fields) > 0 && strings.Contains(fields[0], "=") {
		key, v, _ := strings.Cut(fields[0], "=")
		if key != "values" || !token.IsIdentifier(v) || v == "_" {
			return fmt.Errorf("malformed directive: //kavun:enum %s: %q: %s", d.Name, fields[0], want)
		}
		d.Values = v
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return fmt.Errorf("malformed directive: //kavun:enum %s declares no element: %s", d.Name, want)
	}
	seen := map[string]bool{}
	for _, e := range fields {
		if strings.Contains(e, "=") {
			return fmt.Errorf("malformed directive: //kavun:enum %s: %q: %s", d.Name, e, want)
		}
		switch {
		case e == "_" || !namePattern.MatchString(e) || isKeyword(e):
			return fmt.Errorf("malformed directive: //kavun:enum %s: %q is no element name ([a-z_][a-z0-9_]*, no keyword, not _)", d.Name, e)
		case seen[e]:
			return fmt.Errorf("malformed directive: //kavun:enum %s: element %q is declared twice", d.Name, e)
		}
		seen[e] = true
		d.Elements = append(d.Elements, e)
	}
	return nil
}

// reservedEnumNames are the snake_case names core's type registry reserves although they name no type (core's
// reservedTypeNames: `any`, `var`), and `type`, the statement's word: a registration would refuse them at init.
var reservedEnumNames = map[string]bool{"any": true, "var": true, "type": true}

// isKeyword reports whether word is a keyword of the language: no name a script writes.
func isKeyword(word string) bool {
	return ktoken.Lookup(word) != ktokens.Ident
}

// keyPattern matches a `key=value` word, which no function-declaring directive takes.
var keyPattern = regexp.MustCompile(`(^| )[a-z_]+=`)

// setCommon fills and checks the name, purity, template and result every function-declaring kind carries; spec is
// the declaration, a function header `func(<params>) <result>` (setHeader). A declaration that is no header — the
// template-and-result form `(n[, fill]) -> array` included — is refused, naming the header to write.
func (d *Directive) setCommon(name, purity, spec string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("malformed directive: %q is not a name ([a-z_][a-z0-9_]*)", name)
	}
	d.Name = name
	pure, err := parsePurity(purity)
	if err != nil {
		return err
	}
	d.Pure = pure
	if !isHeaderForm(spec) {
		return fmt.Errorf("malformed directive: //kavun:%s %s %q: the declaration is a function header, every parameter typed and the result after it: `func(<params>) <result>` (`func(int n[, string | rune fill]) array`, `func() undefined`)", d.Kind, d.Name, spec)
	}
	if m := keyPattern.FindString(spec); m != "" {
		return fmt.Errorf("malformed directive: unknown key %q (the declaration is the only field)", strings.TrimSpace(m))
	}
	return d.setHeader(spec)
}

func parsePurity(word string) (bool, error) {
	switch word {
	case "pure":
		return true, nil
	case "impure":
		return false, nil
	}
	return false, fmt.Errorf("malformed directive: want `pure` or `impure`, got %q", word)
}

// cutWord2 splits off the first two space-separated words; tail is the rest, trimmed.
func cutWord2(s string) (w1, w2, tail string, ok bool) {
	w1, rest, ok1 := strings.Cut(s, " ")
	w2, tail, ok2 := strings.Cut(rest, " ")
	return w1, w2, strings.TrimSpace(tail), ok1 && ok2 && w1 != "" && w2 != ""
}

func isSingleWord(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t")
}
