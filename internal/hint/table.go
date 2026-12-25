package hint

import (
	"fmt"
	"slices"
	"strings"
)

// Anywhere in a Row's Where makes the row apply wherever its table is consulted: every receiver type (table A), or
// every parse error (table C).
const Anywhere = "*"

// Identifier in a Row's Where makes the row apply to an unresolved identifier (table B). It is not a valid module
// or type name, so it never collides with one.
const Identifier = "(identifier)"

// Import in a Row's Where makes the row apply to the name of an import that finds no module (table B): a builtin
// module's former name, or one that no longer exists. Like Identifier, it is not a valid module or type name.
const Import = "(import)"

// BuiltinTarget prefixes a Row target that names a builtin function ("builtin:type_name").
const BuiltinTarget = "builtin:"

// Row is one entry of a foreign-name table: a name written where Kavun has another spelling, and the hint that
// names it.
type Row struct {
	// ID names the row as the design's tables number it ("A1", "B14", "C3"), for tests and reports.
	ID string

	// Where says where the row applies: type names (table A: the receiver's type), module names, Identifier or
	// Import (table B), or Anywhere.
	Where []string

	// Written is the names the row answers, as the author wrote them.
	Written []string

	// Targets is what the hint tells the author to use, each written qualified so it can be resolved: a plain name
	// is a member of the receiver, "module.name" a module export, "type.name" a member of that type, and
	// "builtin:name" a builtin function. A row applies only where every target exists (the resolver the caller
	// passes decides); empty for a row that explains rather than names, which applies wherever its Where does.
	Targets []string

	// Hint is the text answered, as written.
	Hint string

	// Position is where a word of table C gives its hint (WordAtStatement, WordAtFunction, WordAtError); zero in
	// tables A and B.
	Position Position
}

// Position says where in the source a word of table C (Words) gives its row's hint at a parse error.
type Position uint8

const (
	// NoPosition is a row of table A or B.
	NoPosition Position = iota

	// WordAtStatement: the innermost statement in which the parse error occurs begins with the word, used as no
	// Kavun statement uses an identifier — the token after it is not `:=`, `=`, `.`, `[`, `,` or a binary or
	// assignment operator, and a `(` after it is a parenthesized group followed by `{` (`while (i < 3) {`). A word
	// the parser fails on where a new statement would begin (`} catch (e) {`) counts as well.
	WordAtStatement

	// WordAtFunction: as WordAtStatement, and also at an expression start (an operand) when the parser fails on the
	// token right after it — an identifier followed by `(`, `:`, `=>` or `{` (`lambda x: x`), or a `{` right after
	// a call of the word (`function(x) { … }`).
	WordAtFunction

	// WordAtError: only when the parser fails ON the word itself (`if a and b`).
	WordAtError
)

// Word answers the position class and the hint of a word of table C, or NoPosition and "" for any other name.
func Word(name string) (Position, string) {
	if r, ok := wordIndex[name]; ok {
		return r.Position, r.Hint
	}
	return NoPosition, ""
}

// Table is one foreign-name table; the first row that matches wins.
type Table []Row

// Row answers the row of t with the ID id, or nil.
func (t Table) Row(id string) *Row {
	for i := range t {
		if t[i].ID == id {
			return &t[i]
		}
	}
	return nil
}

// Lookup answers the hint of the first row that applies at where (a type name, a module name, Identifier, Import) to the
// name written, or "". has reports whether a target exists at where; a row with a target has does not know is
// skipped (nil has: every target exists).
func (t Table) Lookup(where, written string, has func(target string) bool) string {
	for i := range t {
		r := &t[i]
		if r.applies(where, has) && slices.Contains(r.Written, written) {
			return r.Hint
		}
	}
	return ""
}

// Applies reports whether the row applies at where: Where names it (or is Anywhere) and every target exists by has
// (nil has: every target exists).
func (r *Row) Applies(where string, has func(target string) bool) bool {
	return r.applies(where, has)
}

func (r *Row) applies(where string, has func(target string) bool) bool {
	if !slices.Contains(r.Where, Anywhere) && !slices.Contains(r.Where, where) {
		return false
	}
	return has == nil || !slices.ContainsFunc(r.Targets, func(target string) bool { return !has(target) })
}

// Unknown answers the hint for name, which is unknown at where (a type name, a module name, Identifier, Import) —
// the lookup of an unknown member, property, module member, identifier or imported module, first match wins (and an answer that would
// break the hint style, Fit, is "" — the end of the chain):
//
//  1. a row of t that applies at where (Lookup);
//  2. the spelling fix: SnakeCase(name) splits name into words (it differs from name lower-cased — a name that
//     only differs in case is did-you-mean's) and is one of own → "use " + qualifier + the fixed name (qualifier
//     is "io." for a module member, "" elsewhere), spelled as the table's rows spell it (fixSpelling: `use
//     is_empty()` wherever a row writes it so);
//  3. did-you-mean over own (DidYouMean);
//  4. when no own name is close, a written name of a row that applies at where which name is ONE swapped adjacent
//     pair away from answers its row's hint (NearRow: `lenght` → `length` → `use len()`) — unless name is itself
//     the written name of a row whose targets are missing here (`select` on a range is no misspelling of a row).
//
// own is the receiver's own names (a type's members, a module's exports, the identifiers in scope), read from the
// runtime registries by the caller; has resolves a row's targets as Lookup's does. "" when nothing applies.
func (t Table) Unknown(where, name, qualifier string, own []string, has func(target string) bool) string {
	return Fit(t.unknown(where, name, qualifier, own, has))
}

func (t Table) unknown(where, name, qualifier string, own []string, has func(target string) bool) string {
	if h := t.Lookup(where, name, has); h != "" {
		return h
	}
	if fixed := SnakeCase(name); fixed != strings.ToLower(name) && slices.Contains(own, fixed) {
		return t.fixSpelling(qualifier + fixed)
	}
	if h := DidYouMean(name, own); h != "" {
		return h
	}
	if t.written(where, name) {
		return "" // a foreign name whose row does not apply here is no misspelling of another row's name
	}
	return t.NearRow(where, name, has)
}

// fixSpelling answers the spelling fix's hint for target (qualified): "use " + target, with the call parentheses
// when a row of t writes that very target with them (`use is_empty()`, the convention for a member that takes no
// argument) — so the fix and a row answer the same text for the same target, whichever path a receiver takes.
func (t Table) fixSpelling(target string) string {
	called := "use " + target + "()"
	for i := range t {
		if t[i].Hint == called {
			return called
		}
	}
	return "use " + target
}

// written reports whether a row whose Where covers where (its targets aside) lists name.
func (t Table) written(where, name string) bool {
	for i := range t {
		if t[i].applies(where, nil) && slices.Contains(t[i].Written, name) {
			return true
		}
	}
	return false
}

// NearRow answers the hint of the first row that applies at where with a written name name is exactly one swapped
// adjacent pair away from (`lenght` → `length`, `fliter` → `filter`), or "". No other edit qualifies — not a
// missing letter, not a substitution, not a difference in case: a row is reached through a typo only where the
// typo cannot be mistaken for another word.
func (t Table) NearRow(where, name string, has func(target string) bool) string {
	for i := range t {
		r := &t[i]
		if !r.applies(where, has) {
			continue
		}
		for _, w := range r.Written {
			if swappedPair(name, w) {
				return r.Hint
			}
		}
	}
	return ""
}

// Check reports the first malformed row of t, or nil: a row with no ID (or one another row has), no Where or no
// Written, an empty name, a malformed target, a hint that fails CheckStyle, or the same written name twice in one
// place.
func (t Table) Check() error {
	seen := map[[2]string]int{}
	ids := map[string]bool{}
	for i, r := range t {
		if r.ID == "" || ids[r.ID] {
			return fmt.Errorf("row %d: no id, or a repeated id %q", i, r.ID)
		}
		ids[r.ID] = true
		if len(r.Where) == 0 || len(r.Written) == 0 {
			return fmt.Errorf("row %s: no where or no written name", r.ID)
		}
		if err := CheckStyle(r.Hint); err != nil {
			return fmt.Errorf("row %s: %w", r.ID, err)
		}
		for _, target := range r.Targets {
			if !wellFormedTarget(target) {
				return fmt.Errorf("row %s: malformed target %q", r.ID, target)
			}
		}
		for _, w := range r.Where {
			for _, name := range r.Written {
				if w == "" || name == "" {
					return fmt.Errorf("row %s: an empty name", r.ID)
				}
				if j, ok := seen[[2]string{w, name}]; ok {
					return fmt.Errorf("row %s: %s at %s is row %s's already", r.ID, name, w, t[j].ID)
				}
				seen[[2]string{w, name}] = i
			}
		}
	}
	return nil
}

// wellFormedTarget reports whether target is one of Row.Targets' four forms.
func wellFormedTarget(target string) bool {
	if name, ok := strings.CutPrefix(target, BuiltinTarget); ok {
		return name != "" && !strings.ContainsAny(name, ".:")
	}
	if strings.Contains(target, ":") {
		return false
	}
	owner, name, qualified := strings.Cut(target, ".")
	if !qualified {
		return target != ""
	}
	return owner != "" && name != "" && !strings.Contains(name, ".")
}

// The receiver families the rows of table A are written for. A row lists a family's types and applies on each
// one that has all its targets — so a family row applies on range only where range has the target.
var (
	seqTypes    = []string{"array", "string", "runes", "bytes", "range"} // seq: the sequences
	collTypes   = append(slices.Clone(seqTypes), "dict")                 // coll: the sequences and dict
	textTypes   = []string{"string", "runes", "bytes"}                   // text
	slicedTypes = []string{"array", "string", "runes", "bytes"}          // the sequences x[lo:hi] slices (not range)
)

// Members is table A: unknown member or property names, Where the receiver's type names. Names is table B: unknown
// module members (Where the module name), unresolved identifiers (Where Identifier) and imports that find no module
// (Where Import: the builtin modules' former names). Words is table C: a word
// from another language at a parse error (Where Anywhere), each row with its Position class. Each row is checked against the runtime registries by the
// stale-row test (kavun_test.go TestHintTables).
var (
	Members = Table{
		{ID: "A1", Where: collTypes, Written: []string{"filter", "select", "where"}, Targets: []string{"keep_if"}, Hint: "use keep_if"},
		{ID: "A2", Where: collTypes, Written: []string{"reject", "exclude"}, Targets: []string{"remove_if"}, Hint: "use remove_if"},
		{ID: "A3", Where: collTypes, Written: []string{"some", "exists"}, Targets: []string{"any"}, Hint: "use any"},
		{ID: "A4", Where: collTypes, Written: []string{"every"}, Targets: []string{"all"}, Hint: "use all"},
		{ID: "A5", Where: seqTypes, Written: []string{"find", "detect"}, Targets: []string{"first_if", "index"}, Hint: "use first_if (a test) or index (a value)"},
		{ID: "A6", Where: seqTypes, Written: []string{"find_index", "findIndex", "position"}, Targets: []string{"index_if"}, Hint: "use index_if"},
		{ID: "A7", Where: seqTypes, Written: []string{"index_of", "indexOf"}, Targets: []string{"index"}, Hint: "use index"},
		{ID: "A8", Where: seqTypes, Written: []string{"last_index_of", "lastIndexOf", "rindex", "rfind"}, Targets: []string{"index_last"}, Hint: "use index_last"},
		{ID: "A9", Where: collTypes, Written: []string{"includes", "include", "has"}, Targets: []string{"contains"}, Hint: "use contains"},
		{ID: "A10", Where: []string{"dict"}, Written: []string{"has_key", "hasKey", "containsKey", "contains_key"}, Targets: []string{"contains"}, Hint: "use contains"},
		{ID: "A11", Where: collTypes, Written: []string{"length", "size", "Count"}, Targets: []string{"len"}, Hint: "use len()"},
		{ID: "A12", Where: seqTypes, Written: []string{"append", "add", "extend", "push_back", "addAll", "add_all"}, Targets: []string{"push", "concat"}, Hint: "use push (elements) or concat (sequences)"},
		{ID: "A13", Where: seqTypes, Written: []string{"prepend", "unshift", "push_front"}, Targets: []string{"push_first", "concat_first"}, Hint: "use push_first (elements) or concat_first (sequences)"},
		{ID: "A14", Where: textTypes, Written: []string{"partition"}, Targets: []string{"separate_if", "split_once"}, Hint: "use separate_if (two piles) or split_once (head, separator, tail)"},
		{ID: "A14a", Where: []string{"array"}, Written: []string{"partition"}, Targets: []string{"separate_if"}, Hint: "use separate_if"},
		{ID: "A15", Where: []string{"array"}, Written: []string{"tally"}, Targets: []string{"count_by"}, Hint: "use count_by(x => string(x))"},
		{ID: "A16", Where: seqTypes, Written: []string{"sort_desc", "sort_descending", "sortDesc"}, Targets: []string{"rsort"}, Hint: "use rsort"},
		{ID: "A17", Where: []string{"array"}, Written: []string{"sort_by_desc", "sort_desc_by", "sortByDescending", "sortByDesc"}, Targets: []string{"rsort_by"}, Hint: "use rsort_by"},
		{ID: "A18", Where: []string{"array"}, Written: []string{"order_by", "orderBy", "sorted"}, Targets: []string{"sort_by", "sort"}, Hint: "use sort_by (or sort)"},
		{ID: "A19", Where: []string{"array"}, Written: []string{"group", "groupBy"}, Targets: []string{"group_by"}, Hint: "use group_by"},
		{ID: "A20", Where: []string{"array"}, Written: []string{"fold", "inject", "aggregate", "foldl"}, Targets: []string{"reduce"}, Hint: "use reduce(init, fn)"},
		{ID: "A21", Where: collTypes, Written: []string{"each", "forEach"}, Targets: []string{"for_each"}, Hint: "use for_each"},
		{ID: "A22", Where: seqTypes, Written: []string{"collect"}, Targets: []string{"map"}, Hint: "use map"},
		{ID: "A23", Where: []string{"array"}, Written: []string{"uniq", "distinct"}, Targets: []string{"unique"}, Hint: "use unique"},
		{ID: "A24", Where: seqTypes, Written: []string{"empty", "isEmpty", "is_blank"}, Targets: []string{"is_empty"}, Hint: "use is_empty()"},
		{ID: "A25", Where: textTypes, Written: []string{"startsWith", "starts_with", "startswith", "hasPrefix"}, Targets: []string{"has_prefix"}, Hint: "use has_prefix"},
		{ID: "A26", Where: textTypes, Written: []string{"endsWith", "ends_with", "endswith", "hasSuffix"}, Targets: []string{"has_suffix"}, Hint: "use has_suffix"},
		{ID: "A27", Where: textTypes, Written: []string{"strip"}, Targets: []string{"trim"}, Hint: "use trim"},
		{ID: "A28", Where: textTypes, Written: []string{"lstrip", "trimStart", "trim_left", "trimLeft", "ltrim"}, Targets: []string{"trim_start"}, Hint: "use trim_start"},
		{ID: "A29", Where: textTypes, Written: []string{"rstrip", "trimEnd", "trim_right", "trimRight", "rtrim"}, Targets: []string{"trim_end"}, Hint: "use trim_end"},
		{ID: "A30", Where: []string{"string", "runes"}, Written: []string{"toUpperCase", "to_upper", "upcase", "toUpper"}, Targets: []string{"upper"}, Hint: "use upper"},
		{ID: "A31", Where: []string{"string", "runes"}, Written: []string{"toLowerCase", "to_lower", "downcase", "toLower"}, Targets: []string{"lower"}, Hint: "use lower"},
		{ID: "A32", Where: slicedTypes, Written: []string{"substring", "substr", "sub"}, Targets: []string{"slice"}, Hint: "use slice(start, end) or s[start:end]"},
		{ID: "A32r", Where: []string{"range"}, Written: []string{"substring", "substr", "sub"}, Targets: []string{"slice"}, Hint: "use slice(start, end)"},
		{ID: "A33", Where: textTypes, Written: []string{"lines", "splitlines"}, Targets: []string{"split_lines"}, Hint: "use split_lines"},
		{ID: "A34", Where: textTypes, Written: []string{"replace_all", "replaceAll", "gsub"}, Targets: []string{"replace"}, Hint: "use replace (it replaces every occurrence)"},
		{ID: "A35", Where: slicedTypes, Written: []string{"take", "limit"}, Targets: []string{"slice"}, Hint: "use slice(0, n) or xs[:n]"},
		{ID: "A35r", Where: []string{"range"}, Written: []string{"take", "limit"}, Targets: []string{"slice"}, Hint: "use slice(0, n)"},
		{ID: "A36", Where: slicedTypes, Written: []string{"drop", "skip"}, Targets: []string{"slice"}, Hint: "use slice(n) or xs[n:]"},
		{ID: "A36r", Where: []string{"range"}, Written: []string{"drop", "skip"}, Targets: []string{"slice"}, Hint: "use slice(n)"},
		{ID: "A37", Where: seqTypes, Written: []string{"pop", "shift", "remove_at", "removeAt", "delete_at"}, Targets: []string{"splice", "first", "last"}, Hint: "use splice(start, count), or first() / last() to read"},
		{ID: "A38", Where: []string{"array"}, Written: []string{"flat", "flatten_all"}, Targets: []string{"flatten"}, Hint: "use flatten"},
		{ID: "A39", Where: []string{"array", "range"}, Written: []string{"average", "mean"}, Targets: []string{"avg"}, Hint: "use avg"},
		{ID: "A40", Where: collTypes, Written: []string{"clone", "dup", "deep_copy", "deepcopy"}, Targets: []string{"copy"}, Hint: "use copy"},
		{ID: "A41", Where: []string{"dict"}, Written: []string{"items", "entries", "pairs"}, Targets: []string{"array"}, Hint: "use array() (the entries as [key, value] pairs)"},
		{ID: "A42", Where: []string{"dict"}, Written: []string{"update", "assign"}, Targets: []string{"merge"}, Hint: "use merge"},
		{ID: "A43", Where: []string{"dict"}, Written: []string{"delete", "del", "remove_key"}, Targets: []string{"remove"}, Hint: "use remove"},
		{ID: "A44", Where: []string{Anywhere}, Written: []string{"toString", "to_string", "to_s", "str"}, Targets: []string{"string"}, Hint: "use string()"},
		{ID: "A45", Where: []string{Anywhere}, Written: []string{"toInt", "to_int", "to_i", "parseInt"}, Targets: []string{"int"}, Hint: "use int()"},
		{ID: "A46", Where: []string{Anywhere}, Written: []string{"toFloat", "to_float", "to_f", "parseFloat"}, Targets: []string{"float"}, Hint: "use float()"},
		{ID: "A47", Where: []string{"array", "string", "runes", "bytes", "dict", "range", "int", "float", "decimal", "bool", "rune", "byte", "date", "time"}, Written: []string{"type", "typeof", "class", "kind_of"}, Targets: []string{BuiltinTarget + "type_name"}, Hint: "use the builtin type_name(x)"},
		{ID: "A48", Where: textTypes, Written: []string{"sprintf", "printf"}, Targets: []string{"format"}, Hint: "use an f-string, or format(spec)"},
		{ID: "A49", Where: []string{"float", "decimal"}, Written: []string{"floor", "ceil", "trunc"}, Targets: []string{"round_floor", "round_ceiling", "round_down"}, Hint: "use round_floor(0) / round_ceiling(0) / round_down(0)"},
		{ID: "A50", Where: []string{"error"}, Written: []string{"message", "msg", "text"}, Targets: []string{"string", "kind"}, Hint: "use string() (the kind is kind())"},
		{ID: "A51", Where: []string{"int"}, Written: []string{"floor", "ceil", "trunc", "round"}, Hint: "an int is already whole: no rounding is needed"},
		{ID: "A52", Where: []string{"regex"}, Written: []string{"match"}, Targets: []string{"has_match", "match_first"}, Hint: "use has_match (a bool) or match_first (the match)"},
		{ID: "A53", Where: []string{"regex"}, Written: []string{"test", "search"}, Targets: []string{"has_match"}, Hint: "use has_match"},
		{ID: "A54", Where: []string{"regex"}, Written: []string{"find"}, Targets: []string{"match_first", "match_all"}, Hint: "use match_first (the first match) or match_all (every match)"},
		{ID: "A55", Where: []string{"regex"}, Written: []string{"fullmatch"}, Targets: []string{"is_full_match", "match_full"}, Hint: "use is_full_match (a bool) or match_full (the match)"},
		{ID: "A56", Where: []string{"regex"}, Written: []string{"findall", "scan"}, Targets: []string{"match_all"}, Hint: "use match_all"},
		{ID: "A57", Where: []string{"regex"}, Written: []string{"sub"}, Targets: []string{"replace"}, Hint: "use replace (it replaces every match)"},
		{ID: "A59", Where: []string{"date", "time"}, Written: []string{"week_day", "day_of_week", "dayofweek", "isoweekday"}, Targets: []string{"weekday"}, Hint: "use weekday(), a calendar.weekday"},
		{ID: "A59a", Where: []string{"date", "time"}, Written: []string{"week_day_name", "day_name"}, Targets: []string{"weekday_name"}, Hint: "use weekday_name()"},
		{ID: "A58", Where: textTypes, Written: []string{"match", "matches", "search"}, Targets: []string{"regex.match_first"}, Hint: `use the pattern: re"…".match_first(s)`},
	}

	Names = Table{
		{ID: "B1", Where: []string{"io"}, Written: []string{"println", "puts", "log", "echo"}, Targets: []string{"io.print"}, Hint: "use io.print"},
		{ID: "B1a", Where: []string{"io"}, Written: []string{"printf"}, Targets: []string{"io.print"}, Hint: "use io.print with an f-string"},
		{ID: "B2", Where: []string{"io"}, Written: []string{"readline", "readLine", "input", "gets"}, Targets: []string{"io.read_line"}, Hint: "use io.read_line"},
		{ID: "B3", Where: []string{"json"}, Written: []string{"parse", "loads", "load", "unmarshal", "from_json"}, Targets: []string{"json.decode"}, Hint: "use json.decode"},
		{ID: "B4", Where: []string{"json"}, Written: []string{"stringify", "dumps", "dump", "marshal", "to_json"}, Targets: []string{"json.encode"}, Hint: "use json.encode"},
		{ID: "B4a", Where: []string{"json"}, Written: []string{"indent"}, Targets: []string{"json.encode", "json.decode"}, Hint: "decode it and encode it with an indent: json.encode(json.decode(s), 2)"},
		{ID: "B5", Where: []string{"math"}, Written: []string{"abs"}, Targets: []string{"float.abs", "int.abs"}, Hint: "use the member x.abs()"},
		{ID: "B5a", Where: []string{"math"}, Written: []string{"sqrt"}, Targets: []string{"float.sqrt", "int.float"}, Hint: "use the float member x.sqrt() (an int: x.float().sqrt())"},
		{ID: "B5b", Where: []string{"math"}, Written: []string{"pow"}, Targets: []string{"float.pow", "int.pow", "int.float"}, Hint: "use the member x.pow(y) (a fractional power of an int: x.float().pow(y))"},
		{ID: "B5f", Where: []string{"math"}, Written: []string{"exp2", "pow10"}, Targets: []string{"float.pow"}, Hint: "use the float member: 2.0.pow(x), 10.0.pow(x)"},
		{ID: "B5g", Where: []string{"math"}, Written: []string{"nextafter", "next_after"}, Targets: []string{"float.next_up", "float.next_down"}, Hint: "use the float members x.next_up() / x.next_down()"},
		{ID: "B5h", Where: []string{"math"}, Written: []string{"cbrt"}, Targets: []string{"float.cbrt", "int.float"}, Hint: "use the float member x.cbrt() (an int: x.float().cbrt())"},
		{ID: "B5c", Where: []string{"math"}, Written: []string{"round"}, Targets: []string{"float.round"}, Hint: "use the float member x.round(n, mode) (an int is already whole)"},
		{ID: "B5d", Where: []string{"math"}, Written: []string{"log"}, Targets: []string{"float.ln", "float.log2", "float.log10", "int.float"}, Hint: "use the float members x.ln(), x.log2(), x.log10() (an int: x.float().ln())"},
		{ID: "B5e", Where: []string{"math"}, Written: []string{"exp"}, Targets: []string{"float.exp", "int.float"}, Hint: "use the float member x.exp() (an int: x.float().exp())"},
		{ID: "B6", Where: []string{"math"}, Written: []string{"floor", "ceil"}, Targets: []string{"float.round_floor", "float.round_ceiling"}, Hint: "use the float members x.round_floor(0) / x.round_ceiling(0) (an int is already whole)"},
		{ID: "B7", Where: []string{"math"}, Written: []string{"min", "max"}, Targets: []string{BuiltinTarget + "min", BuiltinTarget + "max"}, Hint: "use the builtins min(a, b) / max(a, b)"},
		{ID: "B9", Where: []string{"os"}, Written: []string{"getenv", "env"}, Targets: []string{"os.get_env"}, Hint: "use os.get_env"},
		{ID: "B10", Where: []string{"clock"}, Written: []string{"time", "timestamp"}, Targets: []string{"clock.now"}, Hint: "use clock.now()"},
		{ID: "B10a", Where: []string{"fin"}, Written: []string{"per_year"}, Targets: []string{"calendar.per_year"}, Hint: `use import("calendar").per_year(import("calendar").frequency(name))`},
		{ID: "B10b", Where: []string{"fin"}, Written: []string{"conventions"}, Targets: []string{BuiltinTarget + "array", "fin.day_count_name"}, Hint: `use array(import("fin").day_count).map(import("fin").day_count_name).sort()`},
		{ID: "B11", Where: []string{"regex"}, Written: []string{"compile", "pattern", "new"}, Targets: []string{"string.regex"}, Hint: `use re"…" for a constant pattern, s.regex() for one built from text`},
		{ID: "B11a", Where: []string{"regex"}, Written: []string{"match", "search", "test", "fullmatch", "findall", "sub", "split"}, Targets: []string{"regex.has_match", "regex.match_first"}, Hint: `call the pattern's member: re"…".has_match(s), .match_first(s), …`},
		{ID: "B11b", Where: []string{"regex"}, Written: []string{"quote", "quote_meta"}, Targets: []string{"regex.escape"}, Hint: "use the regex module's escape(s)"},
		{ID: "B12", Where: []string{Identifier}, Written: []string{"nil", "null", "None", "NULL"}, Hint: "use undefined"},
		{ID: "B13", Where: []string{Identifier}, Written: []string{"True", "False", "TRUE", "FALSE"}, Hint: "use true / false"},
		{ID: "B14", Where: []string{Identifier}, Written: []string{"println", "print", "puts", "echo", "console"}, Targets: []string{"io.print"}, Hint: `import("io") and use io.print`},
		{ID: "B14a", Where: []string{Identifier}, Written: []string{"printf"}, Targets: []string{"io.print"}, Hint: `import("io") and use io.print with an f-string`},
		{ID: "B15", Where: []string{Identifier}, Written: []string{"str", "String", "toString"}, Targets: []string{BuiltinTarget + "string"}, Hint: "use string(x)"},
		{ID: "B16", Where: []string{Identifier}, Written: []string{"typeof", "type"}, Targets: []string{BuiltinTarget + "type_name"}, Hint: "use type_name(x), or the type test x is int"},
		{ID: "B17", Where: []string{Identifier}, Written: []string{"parseInt", "atoi", "Number"}, Targets: []string{BuiltinTarget + "int"}, Hint: "use int(x)"},
		{ID: "B18", Where: []string{Identifier}, Written: []string{"parseFloat", "atof"}, Targets: []string{BuiltinTarget + "float"}, Hint: "use float(x)"},
		{ID: "B19", Where: []string{Identifier}, Written: []string{"append"}, Targets: []string{"array.push", "array.concat"}, Hint: "use the member: xs.push(x) or xs.concat(ys)"},
		{ID: "B20", Where: []string{Identifier}, Written: []string{"panic", "throw", "fail"}, Targets: []string{BuiltinTarget + "raise"}, Hint: "use raise(x)"},
		{ID: "B21", Where: []string{Identifier}, Written: []string{"assert", "check", "ensure"}, Targets: []string{BuiltinTarget + "require"}, Hint: "use require(cond, payload)"},
		{ID: "B22", Where: []string{Identifier}, Written: []string{"sleep"}, Targets: []string{"clock.sleep"}, Hint: `import("clock") and use clock.sleep`},
		{ID: "B23", Where: []string{Identifier}, Written: []string{"exit", "quit"}, Targets: []string{"os.exit"}, Hint: `import("os") and use os.exit`},
		{ID: "B24", Where: []string{Identifier}, Written: []string{"self", "this"}, Hint: "a record's functions take the record explicitly: there is no self"},
		{ID: "B25", Where: []string{Identifier}, Written: []string{"list", "List", "Array"}, Targets: []string{BuiltinTarget + "array"}, Hint: "use array(x) or a literal [ … ]"},
		{ID: "B26", Where: []string{Identifier}, Written: []string{"map", "Map", "hash", "HashMap", "object"}, Targets: []string{BuiltinTarget + "dict"}, Hint: "use dict(x), or a record literal { … }"},
		{ID: "B27", Where: []string{Identifier}, Written: []string{"isinstance", "is_a"}, Targets: []string{BuiltinTarget + "type_name"}, Hint: "use the type test x is int (x is int | float, …) or type_name(x)"},
		{ID: "B28", Where: []string{Identifier}, Written: []string{"try", "catch"}, Targets: []string{BuiltinTarget + "recover"}, Hint: "a failure raises: handle it with defer and recover()"},
		{ID: "B29", Where: []string{Import}, Written: []string{"fmt"}, Targets: []string{"io.print"}, Hint: `use import("io"): println is io.print, sprintf an f-string`},
		{ID: "B30", Where: []string{Import}, Written: []string{"times"}, Targets: []string{"clock.now"}, Hint: `use import("clock")`},
		{ID: "B31", Where: []string{Import}, Written: []string{"regexp"}, Targets: []string{"regex.escape"}, Hint: `use import("regex")`},
		{ID: "B31a", Where: []string{Import}, Written: []string{"re"}, Targets: []string{"regex.escape", "string.regex"}, Hint: `use import("regex"); patterns are re"…" or s.regex()`},
		{ID: "B32", Where: []string{Import}, Written: []string{"text"}, Targets: []string{"string.split", "string.replace", "string.regex"}, Hint: `use the string members (s.split, s.replace, …), and re"…" or s.regex() for patterns`},
		{ID: "B33", Where: []string{Import}, Written: []string{"enum"}, Targets: []string{"array.map", "array.keep_if", "dict.keep_if"}, Hint: "use the array and dict members (xs.map, xs.keep_if, …)"},
		{ID: "B34", Where: []string{Identifier}, Written: []string{"RegExp", "Regex", "Pattern"}, Targets: []string{"string.regex"}, Hint: `use re"…" for a constant, s.regex() for text`},
	}

	Words = Table{
		{ID: "C1", Where: []string{Anywhere}, Written: []string{"while", "loop", "until"}, Hint: "write for cond { … } (for { … } loops forever)", Position: WordAtStatement},
		{ID: "C2", Where: []string{Anywhere}, Written: []string{"function", "def", "fn", "fun", "lambda", "sub"}, Hint: "write func(x) { … } or x => …", Position: WordAtFunction},
		{ID: "C3", Where: []string{Anywhere}, Written: []string{"let", "const", "val", "local", "my"}, Hint: "write x := …", Position: WordAtStatement},
		{ID: "C4", Where: []string{Anywhere}, Written: []string{"and", "or"}, Hint: "write && / || (a fallback for an absent value is ??)", Position: WordAtError},
		{ID: "C5", Where: []string{Anywhere}, Written: []string{"elif", "elsif", "elseif"}, Hint: "write else if", Position: WordAtError},
		{ID: "C6", Where: []string{Anywhere}, Written: []string{"try", "catch", "except", "finally", "rescue"}, Hint: "a failure raises: handle it with defer and recover()", Position: WordAtStatement},
		{ID: "C7", Where: []string{Anywhere}, Written: []string{"throw"}, Hint: "write raise(x)", Position: WordAtStatement},
		{ID: "C8", Where: []string{Anywhere}, Written: []string{"class", "struct", "interface", "type"}, Hint: "there are no classes: use a record { … } with function fields", Position: WordAtStatement},
		{ID: "C9", Where: []string{Anywhere}, Written: []string{"switch", "match", "case", "when"}, Hint: "write if … else if …", Position: WordAtStatement},
		{ID: "C10", Where: []string{Anywhere}, Written: []string{"then", "end"}, Hint: "blocks are written with { … }", Position: WordAtError},
		{ID: "C10b", Where: []string{Anywhere}, Written: []string{"begin"}, Hint: "blocks are written with { … }", Position: WordAtStatement},
		{ID: "C10c", Where: []string{Anywhere}, Written: []string{"do"}, Hint: "there is no do: write for { … } and break out of it", Position: WordAtStatement},
		{ID: "C11", Where: []string{Anywhere}, Written: []string{"foreach", "each"}, Hint: "write for x in xs { … }", Position: WordAtStatement},
		{ID: "C12", Where: []string{Anywhere}, Written: []string{"yield", "await", "async"}, Hint: "not in the language: a function answers one value", Position: WordAtStatement},
		{ID: "C13", Where: []string{Anywhere}, Written: []string{"from", "using", "include"}, Hint: `write m := import("name")`, Position: WordAtStatement},
		{ID: "C14", Where: []string{Anywhere}, Written: []string{"null", "nil", "None"}, Hint: "use undefined", Position: WordAtStatement},
		{ID: "C15", Where: []string{Anywhere}, Written: []string{"isnt"}, Hint: "write != for a value, !(x is T) for a type", Position: WordAtError},
	}
)

// wordIndex is table C by word, for Word.
var wordIndex = func() map[string]*Row {
	m := map[string]*Row{}
	for i := range Words {
		for _, w := range Words[i].Written {
			if _, ok := m[w]; !ok {
				m[w] = &Words[i]
			}
		}
	}
	return m
}()
