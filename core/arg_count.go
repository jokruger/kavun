package core

import (
	"errors"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/errs"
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
	if t := sig.Template(); t != "" {
		return errs.NewWrongNumArgumentsError(name, t, got)
	}
	expected := countNoun(sig.Arity())
	if sig.IsVariadic() {
		expected = strconv.Itoa(sig.Arity()) + " or more arguments"
	}
	return errs.NewWrongNumArgumentsError(name, expected, got)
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

// countNoun spells a count with its noun: "1 argument", "0 arguments", "2 arguments".
func countNoun(n int) string {
	if n == 1 {
		return "1 argument"
	}
	return strconv.Itoa(n) + " arguments"
}
