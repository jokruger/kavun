package core

import (
	"errors"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/signature"
)

// ErrArgCount is the sentinel a table entry's body (a Methods entry, a builtin or module function, a builtin
// closure) returns when it refuses its argument count: an upper bound or a gap on its rest, which the dispatcher's
// floor check does not see. The dispatcher translates it into the wrong_num_arguments error for the entry's name
// and signature, so a body never spells its own template. It is valid only as the direct answer of such a body;
// returned from anywhere else it is a defect (TestMemberArity reaches every entry).
var ErrArgCount = errors.New("argument count refused by the callee")

// ArgCountError builds the one wrong_num_arguments error of a callable named name that refused the arguments args.
// The "got" half lists the arguments' types, never their values — "got (string, int)", "got ()" for none, and past
// argCountTypes types the count of the others ("got (int, int, int, int, int, int, int, int, …, 492 more)"); each
// type as a declaration writes it (StaticTypeName). With a template the "expected" half quotes it — "(join)
// expected ([sep]), got (string, string)"; without one (SignatureOf) it states the pair — "(f) expected 2
// arguments, got (int)", "(f) expected 2 or more arguments, got ()". A host hook with no declaration (a
// CallNamedMethod name path, a host type's Call) reports its count through it with SignatureOf. args is read,
// never kept or mutated.
func ArgCountError(sig Signature, name string, args []Value) error {
	got := argTypes(args)
	return errs.NewWrongNumArgumentsError(name, expectedArgs(sig), got)
}

// expectedArgs is the "expected" half of a count error: the template, or the pair where there is none.
func expectedArgs(sig Signature) string {
	if t := sig.Template(); t != "" {
		return t
	}
	if sig.IsVariadic() {
		return strconv.Itoa(sig.Arity()) + " or more arguments"
	}
	return countNoun(sig.Arity())
}

// argCountTypes is how many argument types a count error lists before it counts the rest.
const argCountTypes = 8

// argTypes spells the types of args as a count error lists them: "(string, int)", "()", and past argCountTypes
// types "(int, …, N more)"; an enum's element is of its enum, "(fin.timing)".
func argTypes(args []Value) string {
	var b strings.Builder
	b.WriteByte('(')
	for i, a := range args {
		if i == argCountTypes {
			b.WriteString(", …, ")
			b.WriteString(strconv.Itoa(len(args) - argCountTypes))
			b.WriteString(" more")
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		if e, ok := EnumOf(a); ok { // an element by its enum's name, as every other refusal names it
			b.WriteString(e.name)
			continue
		}
		b.WriteString(StaticTypeName(a.Type))
	}
	b.WriteByte(')')
	return b.String()
}

// countResult is a dispatcher's translation of a body's error (out of line, called only when err != nil):
// ErrArgCount becomes the entry's wrong_num_arguments error, anything else passes through.
func countResult(sig Signature, name string, args []Value, res Value, err error) (Value, error) {
	if errors.Is(err, ErrArgCount) {
		return Undefined, ArgCountError(sig, name, args)
	}
	return res, err
}

// KnownArg is what the compiler knows of a call's first argument without running it: what the hint of a count refusal
// reads (functionCountHint, reverseSortHint, freeConversionCountHint). The zero value is an argument nothing is known of.
type KnownArg struct {
	Function  bool      // it is a function whose parameter list is known: Sig
	True      bool      // it is the bool true
	TypeKnown bool      // its one type is known: Type
	Type      uint8     // meaningful with TypeKnown
	Sig       Signature // meaningful with Function
}

// StaticMemberCountError is the compiler's reading of the dispatcher's count check: the error of calling the table
// entry id of a receiver of member type m (a builtin module's function, m being the module's type) with n arguments,
// or nil when the entry accepts them, or m has no such entry. It is worded as the run-time refusal with the count for
// the types, which the compiler may not know (`(math.hypot) expected (float p, float q), got 1 argument`), and carries
// the same hint, read from first (asked only for a refusal). A native of the language is held to its whole template (TestMemberArity); an
// embedder's only to the floor the dispatcher checks — a body may accept more than its template says.
func StaticMemberCountError(m TypeMember, id member.ID, n int, first func() KnownArg) error {
	t, ok := m.IDs.first()
	if !ok {
		return nil
	}
	d := &ValueTypes[t]
	if id == member.Unknown || int(id) >= len(d.Methods) || d.Methods[id].Fn == nil {
		return nil
	}
	e := &d.Methods[id]
	if staticAccepts(e.Sig, n, t >= value.FirstUserDefinedType) {
		return nil
	}
	name := id.String()
	label := name
	if e.name != "" {
		label = e.name
	} else if tn := m.String(); strings.Contains(tn, ".") {
		label = tn + "." + name // as countName
	}
	arg, fn := first(), notAFunction
	if arg.Function {
		fn = functionArgPair(arg.Sig.Arity(), arg.Sig.IsVariadic())
	}
	h := functionCountHint(t, name, fn)
	if h == nil {
		h = reverseSortHint(t, name, n == 1 && arg.True)
	}
	return withHint(staticCountError(e.Sig, label, n), h)
}

// StaticBuiltinCountError is StaticMemberCountError for the free builtin function f. A free conversion given a default
// (`int(x, 0)`) gets the hint of the member form, but where the value's type is known to have no such member.
func StaticBuiltinCountError(f *BuiltinFunction, n int, first func() KnownArg) error {
	if staticAccepts(f.Sig, n, false) {
		return nil
	}
	var h func() string
	if n == 2 {
		t := uint8(value.Undefined) // nothing known: undefined has every conversion member
		if arg := first(); arg.TypeKnown {
			t = arg.Type
		}
		h = freeConversionCountHint(f.Name, t)
	}
	return withHint(staticCountError(f.Sig, f.QualifiedName(), n), h)
}

// staticAccepts reports whether a call with n arguments may be accepted by the callable of sig: the dispatcher's floor
// check, and — unless only the floor is certain — the count set of its template.
func staticAccepts(sig Signature, n int, floorOnly bool) bool {
	if !sig.admitsFloor(n) {
		return false
	}
	if floorOnly || !sig.IsVariadic() || sig.Template() == "" {
		return true // a fixed signature accepts one count, the floor
	}
	sh, err := signature.Parse(sig.Template())
	return err != nil || sh.Accepts(n)
}

// staticCountError is ArgCountError for a call whose arguments are not evaluated: "got" is their count.
func staticCountError(sig Signature, name string, n int) error {
	return errs.NewWrongNumArgumentsError(name, expectedArgs(sig), countNoun(n))
}

// countNoun spells a count with its noun: "1 argument", "0 arguments", "2 arguments".
func countNoun(n int) string {
	if n == 1 {
		return "1 argument"
	}
	return strconv.Itoa(n) + " arguments"
}
