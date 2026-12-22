package kavun_test

// This file is a literal, checkable transcription of the type/operator redesigns' full
// (lhs, op, rhs) -> result reference table — see docs/types.md's "Operators across types" for the
// narrative version. One test function per matrix section, one t.Run subtest per row (or
// representative row, for the universal undefined/error wildcards), so a failure here points
// straight at the specific behavior to re-check. Every row transcribed here was cross-checked
// against the real core/*.go behavior as it was written, across both the arithmetic/rank redesign
// and the later comparison (==/!=/< > <= >=) redesign.
//
// Deliberate departure from this repo's usual flat-sequential test style (see kavun_test.go's
// CLAUDE.md convention): this test's entire job is being a checkable transcription of the matrix,
// and t.Run subtest names are what make "which row broke" legible in `go test -v` output.

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/fin128/daycount"
	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/stdlib/fin"
	"github.com/jokruger/kavun/vm"
)

func matrixOK(t *testing.T, name string, lhs core.Value, op token.Token, rhs core.Value, want core.Value) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		got, err := lhs.BinaryOp(nil, op, rhs)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})
}

func matrixErr(t *testing.T, name string, lhs core.Value, op token.Token, rhs core.Value) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		_, err := lhs.BinaryOp(nil, op, rhs)
		require.Error(t, err)
	})
}

// matrixBoth asserts a cross-type row in both directions — "lhs op rhs" and "rhs op lhs" — as two
// separate subtests. Which side's hook actually answers is deliberately never asserted anywhere in
// this file: for the mirrored numeric pairings it is unobservable by design (see
// docs/extending_types.md's "Mirrored ownership"), and everywhere else it is exactly the detail
// rule 3's delegate step exists to hide. The reversed expectation is passed explicitly, because
// `-`, `/` and `%` are where a mirror written with inverted operands — or a reflected branch that
// forgot to swap its operands — actually shows up.
func matrixBoth(t *testing.T, lname string, lhs core.Value, op token.Token, rname string, rhs core.Value, want core.Value, wantReversed core.Value) {
	t.Helper()
	matrixOK(t, lname+" "+op.String()+" "+rname+" -> "+want.TypeName(), lhs, op, rhs, want)
	matrixOK(t, rname+" "+op.String()+" "+lname+" -> "+wantReversed.TypeName(), rhs, op, lhs, wantReversed)
}

// matrixBothErr is matrixBoth for a pairing that is a vm error whichever side is written first.
func matrixBothErr(t *testing.T, lname string, lhs core.Value, op token.Token, rname string, rhs core.Value) {
	t.Helper()
	matrixErr(t, lname+" "+op.String()+" "+rname+" -> vm error", lhs, op, rhs)
	matrixErr(t, rname+" "+op.String()+" "+lname+" -> vm error", rhs, op, lhs)
}

// matrixOrder asserts all four ordering operators in both directions for a pair where lo < hi holds
// semantically. Same rationale as matrixBoth: the result is the contract, the answering hook is not
// — and an operator mapping that got inverted (Less answered as Greater) only surfaces when all
// four are checked from both sides.
func matrixOrder(t *testing.T, loName string, lo core.Value, hiName string, hi core.Value) {
	t.Helper()
	for _, c := range []struct {
		op         token.Token
		loHi, hiLo core.Value
	}{
		{tokens.Less, core.True, core.False},
		{tokens.Greater, core.False, core.True},
		{tokens.LessEq, core.True, core.False},
		{tokens.GreaterEq, core.False, core.True},
	} {
		matrixOK(t, loName+" "+c.op.String()+" "+hiName, lo, c.op, hi, c.loHi)
		matrixOK(t, hiName+" "+c.op.String()+" "+loName, hi, c.op, lo, c.hiLo)
	}
}

// matrixUndefinedErr asserts a binary cell with an undefined operand: invalid_binary_operator, the message the bare
// `<left> <op> <right>`, the hint undefined's guidance (an operator that needs the value raises).
func matrixUndefinedErr(t *testing.T, lhs core.Value, op token.Token, rhs core.Value) {
	t.Helper()
	t.Run(lhs.TypeName()+" "+op.String()+" "+rhs.TypeName()+" -> vm error (undefined has no value)", func(t *testing.T) {
		_, err := lhs.BinaryOp(nil, op, rhs)
		require.Error(t, err)
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
		require.True(t, strings.HasSuffix(err.Error(), ": "+lhs.TypeName()+" "+op.String()+" "+rhs.TypeName()), err.Error())
		require.Equal(t, "undefined has no value: test for it with == / !=, or supply a fallback with ??", hintOfErr(err))
	})
}

func matrixUnaryOK(t *testing.T, name string, op token.Token, rhs core.Value, want core.Value) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		got, err := rhs.UnaryOp(nil, op)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})
}

func matrixUnaryErr(t *testing.T, name string, op token.Token, rhs core.Value) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		_, err := rhs.UnaryOp(nil, op)
		require.Error(t, err)
	})
}

// ## Universal — undefined / error
// undefined answers questions about itself (==, !=, membership as an array's element, truthiness); every
// operator that needs its value raises — every binary operator, with undefined on either side
// or both, against every operand type of the matrix: no type matches undefined, so every pair reaches
// undefined's hook, which refuses it with one message. The error wildcard rows are tested against a
// representative sample of types (int, string, bool, array).
//
// ==/!= rows are tested via Value.Equal() directly, not BinaryOp() — opcodes.Equal/opcodes.NotEqual never
// dispatch to BinaryOp for any type, undefined/error included (confirmed by reading vm/vm.go); they run
// core.EqualOperator, which is Value.Equal for every operand but a function (TestMatrix_Function).
func TestMatrix_Universal(t *testing.T) {
	t.Parallel()
	i := core.IntValue(1)
	s := core.NewStringValue("x")
	b := core.True
	arr := core.NewArrayValue([]core.Value{core.IntValue(1)}, false)

	t.Run("undefined == undefined -> true", func(t *testing.T) {
		require.True(t, core.Undefined.Equal(core.Undefined))
	})
	for name, v := range map[string]core.Value{"int": i, "string": s, "bool": b, "array": arr} {
		t.Run("undefined == "+name+" -> false", func(t *testing.T) {
			require.False(t, core.Undefined.Equal(v))
		})
		t.Run(name+" == undefined -> false", func(t *testing.T) {
			require.False(t, v.Equal(core.Undefined))
		})
	}
	binaryOps := []token.Token{tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem, tokens.And, tokens.Or, tokens.Xor,
		tokens.AndNot, tokens.Shl, tokens.Shr, tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq}
	mathModule, ok := core.LookupModule("math")
	require.True(t, ok)
	operands := append(matrixOperands(), core.UUIDValue(uuid.MustParse("017f22e2-79b0-7cc3-98c4-dc0c0c07398f")),
		mathModule.Value(), core.Undefined)
	for _, op := range binaryOps {
		for _, v := range operands {
			matrixUndefinedErr(t, core.Undefined, op, v)
			if v.Type != core.Undefined.Type {
				matrixUndefinedErr(t, v, op, core.Undefined)
			}
		}
	}
	// membership: undefined as the element is a question about it (answers); as the container it has no
	// elements to ask about (raises)
	t.Run("undefined in [1, undefined] -> true", func(t *testing.T) {
		found, err := core.NewArrayValue([]core.Value{i, core.Undefined}, false).Contains(nil, core.Undefined)
		require.NoError(t, err)
		require.True(t, found)
	})
	t.Run("undefined in [1] -> false", func(t *testing.T) {
		found, err := arr.Contains(nil, core.Undefined)
		require.NoError(t, err)
		require.False(t, found)
	})
	t.Run("int in undefined -> vm error", func(t *testing.T) {
		_, err := core.Undefined.Contains(nil, i)
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
	})

	e := core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false)
	e2 := core.NewErrorValue(core.NewStringValue("other"), core.KindUser, errs.CategoryUser, false)
	t.Run("error == error (same payload) -> true", func(t *testing.T) {
		require.True(t, e.Equal(core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false)))
	})
	t.Run("error == error (different payload) -> false", func(t *testing.T) {
		require.False(t, e.Equal(e2))
	})
	for name, v := range map[string]core.Value{"int": i, "string": s, "bool": b, "array": arr} {
		t.Run("error == "+name+" -> false", func(t *testing.T) {
			require.False(t, e.Equal(v))
		})
		t.Run(name+" == error -> false", func(t *testing.T) {
			require.False(t, v.Equal(e))
		})
		matrixErr(t, "error + "+name+" -> vm error", e, tokens.Add, v)
		matrixErr(t, name+" + error -> vm error", v, tokens.Add, e)
	}

	// error with undefined: both refuse; the error operand outranks undefined's guidance, so the message
	// reports the pair as an error operand's refusal does
	for _, c := range []struct{ l, r core.Value }{{e, core.Undefined}, {core.Undefined, e}} {
		t.Run(c.l.TypeName()+" + "+c.r.TypeName()+" -> vm error (the error operand's refusal)", func(t *testing.T) {
			_, err := c.l.BinaryOp(nil, tokens.Add, c.r)
			require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
			require.Equal(t, c.l.TypeName()+" + "+c.r.TypeName(), err.(*errs.Error).Message)
		})
	}
}

// ## Unary
//
// `!` is deliberately NOT tested via UnaryOp() here — it never reaches that hook at all (vm.go's
// UnaryNot opcode calls IsTrue() directly for every type, confirmed by reading vm/vm.go), so its
// rows are tested against IsTrue() instead, matching how the VM actually computes it.
func TestMatrix_Unary(t *testing.T) {
	t.Parallel()
	t.Run("! undefined -> true (IsTrue is false, negated)", func(t *testing.T) {
		ut, uerr := core.Undefined.IsTrue()
		require.NoError(t, uerr)
		require.False(t, ut)
	})
	t.Run("! error -> false (IsTrue is unconditionally true, negated)", func(t *testing.T) {
		et, eerr := core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false).IsTrue()
		require.NoError(t, eerr)
		require.True(t, et)
	})

	// + is the numeric identity, answered exactly where - is
	matrixUnaryOK(t, "+ int -> int", tokens.Add, core.IntValue(-5), core.IntValue(-5))
	matrixUnaryOK(t, "+ float -> float", tokens.Add, core.FloatValue(-5), core.FloatValue(-5))
	matrixUnaryOK(t, "+ byte -> byte", tokens.Add, core.ByteValue(200), core.ByteValue(200))
	matrixUnaryOK(t, "- int -> int", tokens.Sub, core.IntValue(5), core.IntValue(-5))
	matrixUnaryOK(t, "- float -> float", tokens.Sub, core.FloatValue(5), core.FloatValue(-5))
	matrixUnaryOK(t, "- byte -> byte (ring negation)", tokens.Sub, core.ByteValue(1), core.ByteValue(255))
	matrixUnaryOK(t, "^ int -> int", tokens.Xor, core.IntValue(0), core.IntValue(^int64(0)))
	matrixUnaryOK(t, "^ byte -> byte", tokens.Xor, core.ByteValue(0), core.ByteValue(0xFF))
	matrixUnaryOK(t, "^ bool -> bool", tokens.Xor, core.True, core.False)
	matrixUnaryOK(t, "^ false -> true (the bool complement)", tokens.Xor, core.False, core.True)
	// a bool is the int 0 / 1 wherever a number is expected
	matrixUnaryOK(t, "- bool -> int", tokens.Sub, core.True, core.IntValue(-1))
	matrixUnaryOK(t, "- false -> int 0", tokens.Sub, core.False, core.IntValue(0))
	matrixUnaryOK(t, "+ bool -> int", tokens.Add, core.True, core.IntValue(1))
	matrixUnaryOK(t, "+ false -> int 0", tokens.Add, core.False, core.IntValue(0))

	// deliberately not defined
	matrixUnaryErr(t, "- rune -> vm error (position type, not a ring)", tokens.Sub, core.RuneValue('a'))
	matrixUnaryErr(t, "- string -> vm error (no implicit number parsing)", tokens.Sub, core.NewStringValue("5"))
	matrixUnaryErr(t, "+ string -> vm error (no implicit number parsing)", tokens.Add, core.NewStringValue("5"))
	matrixUnaryErr(t, "+ rune -> vm error (position type, not a number)", tokens.Add, core.RuneValue('a'))
	matrixUnaryErr(t, "+ error -> vm error", tokens.Add, core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false))
	matrixUnaryErr(t, "^ rune -> vm error (rune excluded from bitwise entirely)", tokens.Xor, core.RuneValue('a'))
	matrixUnaryErr(t, "- error -> vm error", tokens.Sub, core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false))
	matrixUnaryErr(t, "^ error -> vm error", tokens.Xor, core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false))
	// a unary operator needs the value: on undefined it raises, with undefined's guidance
	for _, op := range []token.Token{tokens.Add, tokens.Sub, tokens.Xor} {
		t.Run(op.String()+" undefined -> vm error (undefined has no value)", func(t *testing.T) {
			_, err := core.Undefined.UnaryOp(nil, op)
			require.Equal(t, errs.KindInvalidUnaryOperator, kindOfErr(err))
			require.Equal(t, op.String()+" undefined", err.(*errs.Error).Message)
			require.Equal(t, "undefined has no value: test for it with == / !=, or supply a fallback with ??", hintOfErr(err))
		})
	}
}

// ## Numeric arithmetic — int, float, decimal
//
// int/float and int/decimal are implemented on both sides for the hot path (see
// docs/extending_types.md's "Mirrored ownership"), so every cross-type row here is asserted in both
// directions via matrixBoth — the reversed rows are the only thing that would catch one half of a
// mirror drifting from the other, or being written with its operands inverted.
func TestMatrix_NumericArithmetic(t *testing.T) {
	t.Parallel()
	dec := func(i int64) core.Value { return core.NewDecimalValue(dec128.FromInt64(i)) }
	decs := func(s string) core.Value { return core.NewDecimalValue(dec128.FromString(s)) }

	// same-type
	matrixOK(t, "int + int -> int", core.IntValue(10), tokens.Add, core.IntValue(4), core.IntValue(14))
	matrixOK(t, "int - int -> int", core.IntValue(10), tokens.Sub, core.IntValue(4), core.IntValue(6))
	matrixOK(t, "int * int -> int", core.IntValue(10), tokens.Mul, core.IntValue(4), core.IntValue(40))
	matrixOK(t, "int / int -> int (truncating)", core.IntValue(10), tokens.Quo, core.IntValue(4), core.IntValue(2))
	matrixOK(t, "int % int -> int", core.IntValue(10), tokens.Rem, core.IntValue(4), core.IntValue(2))
	matrixOK(t, "float + float -> float", core.FloatValue(10), tokens.Add, core.FloatValue(4), core.FloatValue(14))
	matrixOK(t, "float - float -> float", core.FloatValue(10), tokens.Sub, core.FloatValue(4), core.FloatValue(6))
	matrixOK(t, "float * float -> float", core.FloatValue(10), tokens.Mul, core.FloatValue(4), core.FloatValue(40))
	matrixOK(t, "float / float -> float", core.FloatValue(10), tokens.Quo, core.FloatValue(4), core.FloatValue(2.5))
	matrixOK(t, "float % float -> float", core.FloatValue(10), tokens.Rem, core.FloatValue(4), core.FloatValue(2))
	matrixOK(t, "decimal + decimal -> decimal", dec(10), tokens.Add, dec(4), dec(14))
	matrixOK(t, "decimal - decimal -> decimal", dec(10), tokens.Sub, dec(4), dec(6))
	matrixOK(t, "decimal * decimal -> decimal", dec(10), tokens.Mul, dec(4), dec(40))
	matrixOK(t, "decimal / decimal -> decimal", dec(10), tokens.Quo, dec(4), decs("2.5"))
	matrixOK(t, "decimal % decimal -> decimal", dec(10), tokens.Rem, dec(4), dec(2))

	// int op float, both directions. % was found missing for float/decimal during Phase 6's final
	// sweep — core/float.go and core/decimal.go had no tokens.Rem case at all, contradicting this
	// matrix's own stated design; fixed alongside this test.
	matrixBoth(t, "int", core.IntValue(10), tokens.Add, "float", core.FloatValue(4), core.FloatValue(14), core.FloatValue(14))
	matrixBoth(t, "int", core.IntValue(10), tokens.Sub, "float", core.FloatValue(4), core.FloatValue(6), core.FloatValue(-6))
	matrixBoth(t, "int", core.IntValue(10), tokens.Mul, "float", core.FloatValue(4), core.FloatValue(40), core.FloatValue(40))
	matrixBoth(t, "int", core.IntValue(10), tokens.Quo, "float", core.FloatValue(4), core.FloatValue(2.5), core.FloatValue(0.4))
	matrixBoth(t, "int", core.IntValue(10), tokens.Rem, "float", core.FloatValue(4), core.FloatValue(2), core.FloatValue(4))

	// int op decimal, both directions
	matrixBoth(t, "int", core.IntValue(10), tokens.Add, "decimal", dec(4), dec(14), dec(14))
	matrixBoth(t, "int", core.IntValue(10), tokens.Sub, "decimal", dec(4), dec(6), dec(-6))
	matrixBoth(t, "int", core.IntValue(10), tokens.Mul, "decimal", dec(4), dec(40), dec(40))
	matrixBoth(t, "int", core.IntValue(10), tokens.Quo, "decimal", dec(4), decs("2.5"), decs("0.4"))
	matrixBoth(t, "int", core.IntValue(10), tokens.Rem, "decimal", dec(4), dec(2), dec(4))

	// float and decimal deliberately do not accept each other for arithmetic, in either direction —
	// no silent widening, no lossy bridge. Ordering between them IS defined and exact, see
	// TestMatrix_Comparisons.
	for _, op := range []token.Token{tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem} {
		matrixBothErr(t, "float", core.FloatValue(10), op, "decimal", dec(4))
	}
}

// ## Bitwise — byte and int; byte with byte stays a byte, byte with int widens to int; a shift keeps the type of the
// shifted operand (a byte shifted by an int stays a byte, modular; an int shifted by a byte stays an int)
func TestMatrix_Bitwise(t *testing.T) {
	t.Parallel()
	matrixOK(t, "byte & byte -> byte", core.ByteValue(0xF0), tokens.And, core.ByteValue(0x0F), core.ByteValue(0))
	matrixOK(t, "int & int -> int", core.IntValue(0xF0), tokens.And, core.IntValue(0x0F), core.IntValue(0))
	matrixOK(t, "byte << byte -> byte", core.ByteValue(1), tokens.Shl, core.ByteValue(4), core.ByteValue(16))
	matrixOK(t, "byte << int -> byte (the shifted operand's type)", core.ByteValue(1), tokens.Shl, core.IntValue(4), core.ByteValue(16))
	matrixOK(t, "byte << int -> byte, modular", core.ByteValue(0x81), tokens.Shl, core.IntValue(1), core.ByteValue(2))
	matrixOK(t, "byte << int past the octet -> byte 0", core.ByteValue(1), tokens.Shl, core.IntValue(64), core.ByteValue(0))
	matrixOK(t, "byte >> int -> byte", core.ByteValue(0x80), tokens.Shr, core.IntValue(7), core.ByteValue(1))
	matrixOK(t, "int << int -> int", core.IntValue(1), tokens.Shl, core.IntValue(4), core.IntValue(16))
	matrixOK(t, "int << byte -> int (a byte count widens)", core.IntValue(1), tokens.Shl, core.ByteValue(9), core.IntValue(512))
	matrixOK(t, "int >> byte -> int", core.IntValue(512), tokens.Shr, core.ByteValue(9), core.IntValue(1))
	for _, op := range []token.Token{tokens.And, tokens.Or, tokens.Xor, tokens.AndNot} {
		want := map[token.Token]int64{tokens.And: 0x01, tokens.Or: 0x1F3, tokens.Xor: 0x1F2, tokens.AndNot: 0x02}[op]
		wantRev := map[token.Token]int64{tokens.And: 0x01, tokens.Or: 0x1F3, tokens.Xor: 0x1F2, tokens.AndNot: 0x1F0}[op]
		matrixBoth(t, "byte", core.ByteValue(0x03), op, "int", core.IntValue(0x1F1), core.IntValue(want), core.IntValue(wantRev))
	}

	matrixErr(t, "rune & rune -> vm error (rune has no bitwise at all)", core.RuneValue('a'), tokens.And, core.RuneValue('a'))
	matrixErr(t, "byte << negative int -> vm error (a negative count)", core.ByteValue(1), tokens.Shl, core.IntValue(-1))
	matrixErr(t, "byte >> negative int -> vm error (a negative count)", core.ByteValue(1), tokens.Shr, core.IntValue(-1))
	matrixBothErr(t, "byte", core.ByteValue(1), tokens.And, "float", core.FloatValue(1))
}

// ## bool — the int 0 / 1 wherever a number is expected; & | ^ are boolean between two bools only
//
// A bool on either side of arithmetic (shifts included) and order widens to 0 / 1 of the other side's type, per
// the per-type rule (P-26): with int / float / decimal it is that number, with byte both sides are ints, with a rune
// it is an offset (rune's own rules), next to a time / date an offset of 1 ns / 1 day. Two bools add as ints. The
// bitwise operators are AND / OR / XOR between two bools and raise next to anything else (D-14).
func TestMatrix_Bool(t *testing.T) {
	t.Parallel()
	dec := func(i int64) core.Value { return core.NewDecimalValue(dec128.FromInt64(i)) }
	decs := func(s string) core.Value { return core.NewDecimalValue(dec128.FromString(s)) }
	T, F := core.True, core.False

	// bool op bool: arithmetic on ints, order false < true, bitwise boolean
	matrixOK(t, "bool + bool -> int", T, tokens.Add, T, core.IntValue(2))
	matrixOK(t, "bool - bool -> int", F, tokens.Sub, T, core.IntValue(-1))
	matrixOK(t, "bool * bool -> int", T, tokens.Mul, F, core.IntValue(0))
	matrixOK(t, "bool / bool -> int", T, tokens.Quo, T, core.IntValue(1))
	matrixOK(t, "bool % bool -> int", T, tokens.Rem, T, core.IntValue(0))
	matrixOK(t, "bool << bool -> int", T, tokens.Shl, T, core.IntValue(2))
	matrixOK(t, "bool >> bool -> int", T, tokens.Shr, T, core.IntValue(0))
	matrixErr(t, "bool / false -> vm error (division by zero)", T, tokens.Quo, F)
	matrixErr(t, "bool % false -> vm error (division by zero)", T, tokens.Rem, F)
	for _, c := range []struct {
		op   token.Token
		l, r core.Value
		want core.Value
	}{
		{tokens.And, T, T, T}, {tokens.And, T, F, F}, {tokens.And, F, T, F}, {tokens.And, F, F, F},
		{tokens.Or, T, T, T}, {tokens.Or, T, F, T}, {tokens.Or, F, T, T}, {tokens.Or, F, F, F},
		{tokens.Xor, T, T, F}, {tokens.Xor, T, F, T}, {tokens.Xor, F, T, T}, {tokens.Xor, F, F, F},
	} {
		matrixOK(t, c.l.String()+" "+c.op.String()+" "+c.r.String()+" -> bool", c.l, c.op, c.r, c.want)
	}
	matrixErr(t, "bool &^ bool -> vm error (no and-not on bools)", T, tokens.AndNot, F)

	// bool with int / float / decimal: the bool widens to that number, either side
	matrixBoth(t, "bool", T, tokens.Add, "int", core.IntValue(1), core.IntValue(2), core.IntValue(2))
	matrixBoth(t, "bool", T, tokens.Sub, "int", core.IntValue(5), core.IntValue(-4), core.IntValue(4))
	matrixBoth(t, "bool", T, tokens.Mul, "int", core.IntValue(7), core.IntValue(7), core.IntValue(7))
	matrixBoth(t, "bool", T, tokens.Quo, "int", core.IntValue(1), core.IntValue(1), core.IntValue(1))
	matrixBoth(t, "bool", T, tokens.Rem, "int", core.IntValue(3), core.IntValue(1), core.IntValue(0))
	matrixBoth(t, "bool", T, tokens.Shl, "int", core.IntValue(1), core.IntValue(2), core.IntValue(2))
	matrixBoth(t, "bool", T, tokens.Shr, "int", core.IntValue(0), core.IntValue(1), core.IntValue(0))
	matrixErr(t, "int / false -> vm error (division by zero)", core.IntValue(1), tokens.Quo, F)
	matrixErr(t, "false / int 0 -> vm error (division by zero)", F, tokens.Quo, core.IntValue(0))
	matrixBoth(t, "bool", T, tokens.Add, "float", core.FloatValue(1.5), core.FloatValue(2.5), core.FloatValue(2.5))
	matrixBoth(t, "bool", T, tokens.Sub, "float", core.FloatValue(0.5), core.FloatValue(0.5), core.FloatValue(-0.5))
	matrixBoth(t, "bool", T, tokens.Mul, "float", core.FloatValue(1.5), core.FloatValue(1.5), core.FloatValue(1.5))
	matrixBoth(t, "bool", T, tokens.Quo, "float", core.FloatValue(2), core.FloatValue(0.5), core.FloatValue(2))
	matrixBoth(t, "bool", T, tokens.Rem, "float", core.FloatValue(2), core.FloatValue(1), core.FloatValue(0))
	matrixErr(t, "float / false -> vm error (float division by zero)", core.FloatValue(1), tokens.Quo, F)
	matrixBoth(t, "bool", T, tokens.Add, "decimal", decs("10.25"), decs("11.25"), decs("11.25"))
	matrixBoth(t, "bool", F, tokens.Mul, "decimal", decs("10.25"), decs("0.00"), decs("0.00"))
	matrixBoth(t, "bool", T, tokens.Sub, "decimal", dec(3), dec(-2), dec(2))
	matrixBoth(t, "bool", T, tokens.Quo, "decimal", dec(2), decs("0.5"), dec(2))
	matrixBoth(t, "bool", T, tokens.Rem, "decimal", dec(2), dec(1), dec(0))
	matrixErr(t, "decimal / false -> vm error (division by zero)", dec(1), tokens.Quo, F)
	matrixBothErr(t, "bool", T, tokens.Shl, "float", core.FloatValue(1))
	matrixBothErr(t, "bool", T, tokens.Shl, "decimal", dec(1))

	// bool with byte: both are ints; a shift keeps the shifted operand's type (a bool shifted is an int)
	matrixBoth(t, "bool", T, tokens.Add, "byte", core.ByteValue(255), core.IntValue(256), core.IntValue(256))
	matrixBoth(t, "bool", T, tokens.Sub, "byte", core.ByteValue(0), core.IntValue(1), core.IntValue(-1))
	matrixBoth(t, "bool", T, tokens.Mul, "byte", core.ByteValue(200), core.IntValue(200), core.IntValue(200))
	matrixBoth(t, "bool", T, tokens.Quo, "byte", core.ByteValue(1), core.IntValue(1), core.IntValue(1))
	matrixOK(t, "byte << bool -> byte (an int count)", core.ByteValue(1), tokens.Shl, T, core.ByteValue(2))
	matrixOK(t, "bool << byte -> int (as int << byte)", T, tokens.Shl, core.ByteValue(1), core.IntValue(2))
	matrixOrder(t, "bool", T, "byte", core.ByteValue(2))

	// bool with rune: an offset, rune's own rules
	matrixBoth(t, "bool", T, tokens.Add, "rune", core.RuneValue('a'), core.RuneValue('b'), core.RuneValue('b'))
	matrixOK(t, "rune - bool -> rune", core.RuneValue('b'), tokens.Sub, T, core.RuneValue('a'))
	matrixErr(t, "bool - rune -> vm error (as int - rune)", T, tokens.Sub, core.RuneValue('a'))
	matrixBothErr(t, "bool", T, tokens.Mul, "rune", core.RuneValue('a'))

	// bool with time / date: an offset of 1 ns / 1 day
	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	tm := core.NewTimeValue(base)
	matrixBoth(t, "time", tm, tokens.Add, "bool", T, core.NewTimeValue(base.Add(1)), core.NewTimeValue(base.Add(1)))
	matrixOK(t, "time - bool -> time", tm, tokens.Sub, T, core.NewTimeValue(base.Add(-1)))
	matrixErr(t, "bool - time -> vm error (as int - time)", T, tokens.Sub, tm)
	jan1, _ := civil.New(2026, 1, 1)
	jan2, _ := civil.New(2026, 1, 2)
	dec31, _ := civil.New(2025, 12, 31)
	matrixBoth(t, "date", core.DateValue(jan1), tokens.Add, "bool", T, core.DateValue(jan2), core.DateValue(jan2))
	matrixOK(t, "date - bool -> date", core.DateValue(jan1), tokens.Sub, T, core.DateValue(dec31))
	matrixOK(t, "date + false -> date", core.DateValue(jan1), tokens.Add, F, core.DateValue(jan1))
	matrixErr(t, "bool - date -> vm error (as int - date)", T, tokens.Sub, core.DateValue(jan1))

	// & | ^ &^ with anything but two bools raise (D-14): `member & x > 0` is (member & x) > 0, which must not answer
	for _, op := range []token.Token{tokens.And, tokens.Or, tokens.Xor, tokens.AndNot} {
		matrixBothErr(t, "bool", T, op, "int", core.IntValue(1))
		matrixBothErr(t, "bool", F, op, "int", core.IntValue(3))
		matrixBothErr(t, "bool", T, op, "byte", core.ByteValue(1))
		matrixBothErr(t, "bool", T, op, "float", core.FloatValue(1))
	}
	t.Run("the refusal names the operands as written", func(t *testing.T) {
		for _, c := range []struct {
			l    core.Value
			op   token.Token
			r    core.Value
			want string
		}{
			{T, tokens.And, core.IntValue(1), "bool & int"},
			{core.IntValue(3), tokens.Or, T, "int | bool"},
			{T, tokens.Mul, core.RuneValue('a'), "bool * rune"},
			{T, tokens.And, core.ByteValue(1), "bool & byte"},
			{T, tokens.Sub, tm, "bool - time"},
			{T, tokens.Add, core.NewStringValue("x"), "bool + string"},
		} {
			_, err := c.l.BinaryOp(nil, c.op, c.r)
			require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
			require.Equal(t, c.want, err.(*errs.Error).Message)
		}
	})

	// equality compares exact values across bool / byte / int / float / decimal
	for _, c := range []struct {
		name string
		l, r core.Value
		want bool
	}{
		{"true == 1", T, core.IntValue(1), true}, {"false == 0", F, core.IntValue(0), true},
		{"true == 2", T, core.IntValue(2), false}, {"true == 1.0", T, core.FloatValue(1), true},
		{"true == 1d", T, dec(1), true}, {"true == byte(1)", T, core.ByteValue(1), true},
		{"true == 'a'", T, core.RuneValue('a'), false}, {"1.5 == 1.5d", core.FloatValue(1.5), decs("1.5"), true},
		{"0.1 == 0.1d", core.FloatValue(0.1), decs("0.1"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, c.l.Equal(c.r))
			require.Equal(t, c.want, c.r.Equal(c.l))
		})
	}
}

// ## Ordinal — byte, rune arithmetic against int and same-type
func TestMatrix_Ordinal(t *testing.T) {
	t.Parallel()
	// byte with byte is modular; byte with int widens to int, either side, every arithmetic operator (D-15)
	matrixOK(t, "byte - byte -> byte (ring subtraction, not a distance)", core.ByteValue(0), tokens.Sub, core.ByteValue(1), core.ByteValue(255))
	matrixOK(t, "byte + byte -> byte, wraps", core.ByteValue(255), tokens.Add, core.ByteValue(1), core.ByteValue(0))
	matrixBoth(t, "byte", core.ByteValue(255), tokens.Add, "int", core.IntValue(1), core.IntValue(256), core.IntValue(256))
	matrixBoth(t, "byte", core.ByteValue(10), tokens.Add, "int", core.IntValue(300), core.IntValue(310), core.IntValue(310))
	matrixBoth(t, "byte", core.ByteValue(0), tokens.Sub, "int", core.IntValue(1), core.IntValue(-1), core.IntValue(1))
	matrixBoth(t, "byte", core.ByteValue(2), tokens.Mul, "int", core.IntValue(1000), core.IntValue(2000), core.IntValue(2000))
	matrixBoth(t, "byte", core.ByteValue(7), tokens.Quo, "int", core.IntValue(2), core.IntValue(3), core.IntValue(0))
	matrixBoth(t, "byte", core.ByteValue(7), tokens.Rem, "int", core.IntValue(4), core.IntValue(3), core.IntValue(4))
	matrixErr(t, "byte / int 0 -> vm error (division by zero)", core.ByteValue(7), tokens.Quo, core.IntValue(0))
	matrixErr(t, "int / byte 0 -> vm error (division by zero)", core.IntValue(7), tokens.Quo, core.ByteValue(0))
	for _, op := range []token.Token{tokens.Mul, tokens.Quo, tokens.Rem} {
		matrixErr(t, "byte "+op.String()+" byte -> vm error (modular + - only)", core.ByteValue(6), op, core.ByteValue(2))
	}
	// byte with float / decimal widens through int
	matrixBoth(t, "byte", core.ByteValue(1), tokens.Add, "float", core.FloatValue(1.5), core.FloatValue(2.5), core.FloatValue(2.5))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Sub, "float", core.FloatValue(0.5), core.FloatValue(2.5), core.FloatValue(-2.5))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Mul, "float", core.FloatValue(0.5), core.FloatValue(1.5), core.FloatValue(1.5))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Quo, "float", core.FloatValue(2), core.FloatValue(1.5), core.FloatValue(2.0/3))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Rem, "float", core.FloatValue(2), core.FloatValue(1), core.FloatValue(2))
	decs := func(s string) core.Value { return core.NewDecimalValue(dec128.FromString(s)) }
	matrixBoth(t, "byte", core.ByteValue(1), tokens.Add, "decimal", decs("1.5"), decs("2.5"), decs("2.5"))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Sub, "decimal", decs("0.5"), decs("2.5"), decs("-2.5"))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Mul, "decimal", decs("0.5"), decs("1.5"), decs("1.5"))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Quo, "decimal", decs("2"), decs("1.5"), decs("0.6666666666666666666"))
	matrixBoth(t, "byte", core.ByteValue(3), tokens.Rem, "decimal", decs("2"), decs("1"), decs("2"))
	matrixBothErr(t, "byte", core.ByteValue(1), tokens.And, "float", core.FloatValue(1))
	matrixBothErr(t, "byte", core.ByteValue(1), tokens.Shl, "decimal", decs("1"))

	matrixOK(t, "rune + int -> rune", core.RuneValue('a'), tokens.Add, core.IntValue(1), core.RuneValue('b'))
	matrixOK(t, "int + rune -> rune", core.IntValue(1), tokens.Add, core.RuneValue('a'), core.RuneValue('b'))
	matrixOK(t, "rune - int -> rune", core.RuneValue('b'), tokens.Sub, core.IntValue(1), core.RuneValue('a'))
	matrixOK(t, "rune - rune -> int (genuine distance, unlike byte - byte)", core.RuneValue('b'), tokens.Sub, core.RuneValue('a'), core.IntValue(1))

	matrixOK(t, "byte - rune -> int (byte widens to rune via rule 2)", core.ByteValue('B'), tokens.Sub, core.RuneValue('A'), core.IntValue(1))
	matrixOK(t, "rune - byte -> int (reversed order)", core.RuneValue('B'), tokens.Sub, core.ByteValue('A'), core.IntValue(1))

	// a high byte widens to rune as text: its escape U+DC80-U+DCFF, never its Latin-1 code point
	matrixOK(t, "rune - high byte -> int (distance to the escape)", core.RuneValue(0xE9), tokens.Sub, core.ByteValue(0xE9), core.IntValue(0xE9-0xDCE9))
	matrixOK(t, "high byte - rune -> int (reversed order)", core.ByteValue(0xE9), tokens.Sub, core.RuneValue(0xE9), core.IntValue(0xDCE9-0xE9))
	matrixOK(t, "high byte - its escape rune -> 0", core.ByteValue(0xE9), tokens.Sub, core.RuneValue(0xDCE9), core.IntValue(0))
	matrixOK(t, "escape rune - its high byte -> 0", core.RuneValue(0xDCE9), tokens.Sub, core.ByteValue(0xE9), core.IntValue(0))

	matrixErr(t, "byte + rune -> vm error (widens to rune, inherits rune+rune's rejection)", core.ByteValue('A'), tokens.Add, core.RuneValue('B'))
	matrixErr(t, "rune + byte -> vm error (reversed order)", core.RuneValue('B'), tokens.Add, core.ByteValue('A'))
	matrixErr(t, "high byte + rune -> vm error", core.ByteValue(0xE9), tokens.Add, core.RuneValue(0xDCE9))
	matrixErr(t, "rune + high byte -> vm error", core.RuneValue(0xDCE9), tokens.Add, core.ByteValue(0xE9))

	// == / != are the Equal hook (never BinaryOp): a high byte equals its escape rune, not the Latin-1 symbol
	for _, c := range []struct {
		name string
		r    rune
		want bool
	}{
		{"high byte == its escape rune", 0xDCE9, true},
		{"high byte == the Latin-1 symbol", 0xE9, false},
		{"high byte == another escape", 0xDCEA, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, r := core.ByteValue(0xE9), core.RuneValue(c.r)
			require.Equal(t, c.want, b.Equal(r))
			require.Equal(t, c.want, r.Equal(b))
		})
	}
	t.Run("ASCII byte == the same rune", func(t *testing.T) {
		require.True(t, core.ByteValue('A').Equal(core.RuneValue('A')))
		require.True(t, core.RuneValue('A').Equal(core.ByteValue('A')))
	})
	t.Run("high byte == int stays numeric", func(t *testing.T) {
		require.True(t, core.ByteValue(0xE9).Equal(core.IntValue(0xE9)))
		require.True(t, core.IntValue(0xE9).Equal(core.ByteValue(0xE9)))
	})
}

// ## Text and numbers in == / != and `in` — text is never equal to a number or a bool, in either order and inside
// containers; text equals text across the family; a rune and a byte equal both their number and their one-symbol
// text (not transitive). `in` on text refuses an int (not every int is a code point); bytes reads an in-range int as
// its octet; a dict or record reads a key as text, a rune or a byte, and refuses a number or a bool.
func TestMatrix_TextEquality(t *testing.T) {
	t.Parallel()
	str := func(s string) core.Value { return core.NewStringValue(s) }
	run := func(s string) core.Value { return core.NewRunesValue([]rune(s), false) }
	byt := func(s string) core.Value { return core.NewBytesValue([]byte(s), false) }
	dec := func(s string) core.Value { return core.NewDecimalValue(dec128.FromString(s)) }
	eq := func(name string, l, r core.Value, want bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			for _, p := range [][2]core.Value{{l, r}, {r, l}} {
				require.Equal(t, want, p[0].Equal(p[1]))
				got, err := core.EqualOperator(nil, p[0], p[1], tokens.Equal)
				require.NoError(t, err)
				require.Equal(t, want, got)
			}
		})
	}
	texts := map[string]func(string) core.Value{"string": str, "runes": run, "bytes": byt}
	for tn, mk := range texts {
		for _, c := range []struct {
			name string
			n    core.Value
			txt  string
		}{
			{"int", core.IntValue(1), "1"}, {"float", core.FloatValue(1.5), "1.5"}, {"whole float", core.FloatValue(1), "1"},
			{"decimal", dec("2.5"), "2.5"}, {"true", core.True, "true"}, {"true as 1", core.True, "1"},
			{"false", core.False, "false"},
		} {
			eq(tn+" == "+c.name+" -> false", mk(c.txt), c.n, false)
		}
		for tn2, mk2 := range texts {
			eq(tn+" == "+tn2+" -> text equality", mk("ab"), mk2("ab"), true)
		}
		eq(tn+" == rune -> its one-symbol text", mk("a"), core.RuneValue('a'), true)
		eq(tn+" == byte -> its one-symbol text", mk("a"), core.ByteValue('a'), true)
	}
	eq("rune == int -> its code point", core.RuneValue('a'), core.IntValue(97), true)
	eq("byte == int -> its value", core.ByteValue(97), core.IntValue(97), true)
	eq("rune == byte", core.RuneValue('a'), core.ByteValue(97), true)
	arr := func(vs ...core.Value) core.Value { return core.NewArrayValue(vs, false) }
	eq("[1] == [\"1\"] -> false", arr(core.IntValue(1)), arr(str("1")), false)
	eq("[1] == [1.0] -> true", arr(core.IntValue(1)), arr(core.FloatValue(1)), true)
	rec := func(v core.Value) core.Value { return core.NewRecordValue(map[string]core.Value{"a": v}, false) }
	eq("{a: 1} == {a: \"1\"} -> false", rec(core.IntValue(1)), rec(str("1")), false)
	eq("{a: 1} == {a: true} -> true", rec(core.IntValue(1)), rec(core.True), true)
	dct := func(v core.Value) core.Value { return core.NewDictValue(map[string]core.Value{"a": v}, false) }
	eq("dict {a: 1} == dict {a: \"1\"} -> false", dct(core.IntValue(1)), dct(str("1")), false)

	// `in` / the Contains hook
	in := func(name string, recv, operand core.Value, want bool, wantKind string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			got, err := recv.Contains(nil, operand)
			if wantKind != "" {
				require.Equal(t, wantKind, kindOfErr(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
	in("\"1\" in [1] -> false", arr(core.IntValue(1)), str("1"), false, "")
	in("1 in [\"1\"] -> false", arr(str("1")), core.IntValue(1), false, "")
	in("true in [1] -> true", arr(core.IntValue(1)), core.True, true, "")
	in("'a' in [97] -> true", arr(core.IntValue(97)), core.RuneValue('a'), true, "")
	in("97 in \"abc\" -> vm error", str("abc"), core.IntValue(97), false, errs.KindInvalidArgumentType)
	in("98 in runes -> vm error", run("abc"), core.IntValue(98), false, errs.KindInvalidArgumentType)
	in("98 in bytes -> vm error", byt("abc"), core.IntValue(98), false, errs.KindInvalidArgumentType)
	in("true in bytes -> vm error", byt("a\x01"), core.True, false, errs.KindInvalidArgumentType)
	in("byte(98) in bytes -> true", byt("abc"), core.ByteValue(98), true, "")
	in("'a' in \"abc\" -> true", str("abc"), core.RuneValue('a'), true, "")
	in("byte(97) in \"abc\" -> true", str("abc"), core.ByteValue(97), true, "")
	in("byte(98) in runes -> true", run("abc"), core.ByteValue(98), true, "")
	d := core.NewDictValue(map[string]core.Value{"1": core.IntValue(1), "a": core.IntValue(2)}, false)
	for _, k := range []core.Value{core.IntValue(1), core.FloatValue(1), dec("1"), core.True} {
		in(k.TypeName()+" in dict -> vm error", d, k, false, errs.KindInvalidArgumentType)
	}
	in("'a' in dict -> true", d, core.RuneValue('a'), true, "")
	in("byte(97) in dict -> true", d, core.ByteValue('a'), true, "")
	in("u\"1\" in dict -> true", d, run("1"), true, "")
	t.Run("in refusals carry the hint", func(t *testing.T) {
		_, err := str("abc").Contains(nil, core.IntValue(97))
		require.Equal(t, "convert the code point: rune(n) in s", hintOfErr(err))
		_, err = byt("abc").Contains(nil, core.IntValue(98))
		require.Equal(t, "convert the octet: byte(n) in s", hintOfErr(err))
		_, err = d.Contains(nil, core.IntValue(1))
		require.Equal(t, "convert the key: string(k) in d", hintOfErr(err))
	})
}

// ## Sequence/text — concatenation, fixed rank bytes > runes > string
func TestMatrix_SequenceConcat(t *testing.T) {
	t.Parallel()
	str := func(s string) core.Value { return core.NewStringValue(s) }
	byt := func(s string) core.Value { return core.NewBytesValue([]byte(s), false) }
	run := func(s string) core.Value { return core.NewRunesValue([]rune(s), false) }

	matrixOK(t, "string + string -> string", str("a"), tokens.Add, str("b"), str("ab"))
	matrixOK(t, "bytes + bytes -> bytes", byt("a"), tokens.Add, byt("b"), byt("ab"))
	matrixOK(t, "runes + runes -> runes", run("a"), tokens.Add, run("b"), run("ab"))

	// the RECEIVER — the left operand — decides the result type (a scalar on the left
	// takes the sequence's type); acceptance mirrors the member layer minus int
	matrixOK(t, "bytes + runes -> bytes", byt("a"), tokens.Add, run("b"), byt("ab"))
	matrixOK(t, "runes + bytes -> runes", run("a"), tokens.Add, byt("b"), run("ab"))
	matrixOK(t, "bytes + string -> bytes", byt("a"), tokens.Add, str("b"), byt("ab"))
	matrixOK(t, "string + bytes -> string", str("a"), tokens.Add, byt("b"), str("ab"))
	matrixOK(t, "runes + string -> runes", run("a"), tokens.Add, str("b"), run("ab"))
	matrixOK(t, "string + runes -> string", str("a"), tokens.Add, run("b"), str("ab"))

	matrixOK(t, "byte + bytes -> bytes", core.ByteValue('a'), tokens.Add, byt("b"), byt("ab"))
	matrixOK(t, "bytes + byte -> bytes (reversed)", byt("a"), tokens.Add, core.ByteValue('b'), byt("ab"))
	matrixOK(t, "rune + runes -> runes", core.RuneValue('a'), tokens.Add, run("b"), run("ab"))
	matrixOK(t, "runes + rune -> runes (reversed)", run("a"), tokens.Add, core.RuneValue('b'), run("ab"))
	matrixOK(t, "rune + string -> string", core.RuneValue('a'), tokens.Add, str("b"), str("ab"))
	matrixOK(t, "string + rune -> string (reversed)", str("a"), tokens.Add, core.RuneValue('b'), str("ab"))
	matrixOK(t, "rune + bytes -> bytes", core.RuneValue('a'), tokens.Add, byt("b"), byt("ab"))
	matrixOK(t, "bytes + rune -> bytes (reversed)", byt("a"), tokens.Add, core.RuneValue('b'), byt("ab"))
	matrixOK(t, "byte + string -> string (ASCII)", core.ByteValue('a'), tokens.Add, str("b"), str("ab"))
	matrixOK(t, "string + byte -> string (reversed, ASCII)", str("a"), tokens.Add, core.ByteValue('b'), str("ab"))
	matrixOK(t, "byte + runes -> runes (ASCII)", core.ByteValue('a'), tokens.Add, run("b"), run("ab"))
	matrixOK(t, "runes + byte -> runes (reversed, ASCII)", run("a"), tokens.Add, core.ByteValue('b'), run("ab"))
	// a high byte is an octet of text, exactly as bytes([b]): a string takes the octet, runes its escape
	matrixOK(t, "string + high byte -> string (the octet)", str("a"), tokens.Add, core.ByteValue(200), str("a\xc8"))
	matrixOK(t, "runes + high byte -> runes (the escape)", run("a"), tokens.Add, core.ByteValue(200), core.NewRunesValue([]rune{'a', 0xDCC8}, false))
	matrixOK(t, "high byte + string -> string", core.ByteValue(200), tokens.Add, str("a"), str("\xc8a"))
	matrixOK(t, "high byte + runes -> runes", core.ByteValue(200), tokens.Add, run("a"), core.NewRunesValue([]rune{0xDCC8, 'a'}, false))
	for _, recv := range []core.Value{str("a"), run("a")} {
		viaByte, err := recv.BinaryOp(nil, tokens.Add, core.ByteValue(200))
		require.NoError(t, err)
		viaBytes, err := recv.BinaryOp(nil, tokens.Add, core.NewBytesValue([]byte{200}, false))
		require.NoError(t, err)
		require.True(t, viaByte.Equal(viaBytes), "%s + byte(200) = %s, + bytes([200]) = %s", recv.TypeName(), viaByte.String(), viaBytes.String())
	}

	// content order still respects which operand was written first, independent of the result type
	matrixOK(t, "runes + bytes content order preserved", run("cd"), tokens.Add, byt("ab"), run("cdab"))
	matrixOK(t, "bytes + runes content order preserved", byt("ab"), tokens.Add, run("cd"), byt("abcd"))
}

// ## Collections — `-` is not defined
//
// `-` raises invalid_binary_operator on array, string, runes, bytes and dict whatever the right operand — the
// message names remove, the member that states what is removed. The universal rules still come first: an
// undefined operand raises with undefined's guidance, an error operand raises. No reflected direction either.
func matrixOperands() []core.Value {
	return []core.Value{
		core.IntValue(1), core.IntValue(98), core.FloatValue(1.5), core.NewDecimalValue(dec128.FromInt64(2)), core.True,
		core.RuneValue('a'), core.ByteValue('a'), core.ByteValue(200),
		core.NewStringValue("a"), core.NewStringValue(""), core.NewRunesValue([]rune("a"), false), core.NewBytesValue([]byte("a"), false),
		core.NewArrayValue([]core.Value{core.IntValue(1)}, false), core.NewArrayValue(nil, false),
		core.NewDictValue(map[string]core.Value{"a": core.IntValue(1)}, false),
		core.NewRecordValue(map[string]core.Value{"a": core.IntValue(1)}, false),
		core.NewIntRangeValue(0, 2, 1),
		core.NewTimeValue(time.Unix(0, 0).UTC()), matrixDate(2024, 1, 1),
		core.NewBuiltinClosureValue("f", core.SignatureOf(1, false), func(core.VM, []core.Value) (core.Value, error) { return core.True, nil }),
	}
}

func matrixDate(y, m, d int) core.Value {
	v, _ := civil.New(y, civil.Month(m), d)
	return core.DateValue(v)
}

func TestMatrix_SequenceRemoval(t *testing.T) {
	t.Parallel()
	str := func(s string) core.Value { return core.NewStringValue(s) }
	byt := func(s string) core.Value { return core.NewBytesValue([]byte(s), false) }
	run := func(s string) core.Value { return core.NewRunesValue([]rune(s), false) }
	receivers := []core.Value{
		core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(2)}, false),
		core.NewArrayValue([]core.Value{core.IntValue(1)}, true),
		str("banana"), run("banana"), core.NewRunesValue([]rune("banana"), true), byt("banana"), core.NewBytesValue([]byte("banana"), true),
		core.NewDictValue(map[string]core.Value{"a": core.IntValue(1)}, false),
		core.NewDictValue(map[string]core.Value{"a": core.IntValue(1)}, true),
	}
	for _, recv := range receivers {
		for _, operand := range matrixOperands() {
			name := recv.TypeName() + " - " + operand.TypeName() + " -> vm error (no - on a collection)"
			t.Run(name, func(t *testing.T) {
				_, err := recv.BinaryOp(nil, tokens.Sub, operand)
				require.Error(t, err)
				require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
				require.True(t, strings.HasSuffix(err.Error(), ": "+recv.TypeName()+" - "+operand.TypeName()), err.Error())
				require.Equal(t, "- is not defined on a collection: use remove", hintOfErr(err))
			})
		}
		matrixUndefinedErr(t, recv, tokens.Sub, core.Undefined)
		matrixErr(t, recv.TypeName()+" - error -> vm error", recv, tokens.Sub, core.NewErrorValue(core.IntValue(5), "", errs.CategoryRuntime, false))
		// no reflected direction: a scalar has no content to remove from
		matrixErr(t, "int - "+recv.TypeName()+" -> vm error", core.IntValue(1), tokens.Sub, recv)
	}
	matrixErr(t, "rune - string -> vm error (no reflected direction for removal)", core.RuneValue('f'), tokens.Sub, str("foo"))
	matrixErr(t, "byte - bytes -> vm error (no reflected direction for removal)", core.ByteValue('a'), tokens.Sub, byt("banana"))
}

// ## Collections — array, dict, record
func TestMatrix_Collections(t *testing.T) {
	t.Parallel()
	arr := func(vs ...int64) core.Value {
		vals := make([]core.Value, len(vs))
		for i, v := range vs {
			vals[i] = core.IntValue(v)
		}
		return core.NewArrayValue(vals, false)
	}

	arrOf := func(vs ...core.Value) core.Value { return core.NewArrayValue(vs, false) }
	rng := core.NewIntRangeValue(1, 3, 1)
	matrixOK(t, "array + array -> array", arr(1, 2), tokens.Add, arr(3, 4), arr(1, 2, 3, 4))
	matrixOK(t, "array + empty array -> array", arr(1, 2), tokens.Add, arr(), arr(1, 2))
	matrixOK(t, "array + array of arrays -> array (the elements join)", arr(1), tokens.Add, arrOf(arr(2)), arrOf(core.IntValue(1), arr(2)))
	matrixOK(t, "immutable array + array -> array", core.NewArrayValue([]core.Value{core.IntValue(1)}, true), tokens.Add, arr(2), arr(1, 2))
	// member ≡ operator: + is concat narrowed to one operand — a sequence (another array) joins; ANY other
	// operand raises, naming push (the element verb); an undefined or an error operand raises first
	for _, operand := range matrixOperands() {
		if operand.Type == arr().Type {
			continue
		}
		t.Run("array + "+operand.TypeName()+" -> vm error (+ joins two arrays)", func(t *testing.T) {
			_, err := arr(1).BinaryOp(nil, tokens.Add, operand)
			require.Error(t, err)
			require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
			require.True(t, strings.HasSuffix(err.Error(), ": array + "+operand.TypeName()), err.Error())
			require.Equal(t, "+ joins two arrays; to add one element, use push", hintOfErr(err))
		})
		// no reflected direction: a left operand that is not an array has no + with one
		matrixErr(t, operand.TypeName()+" + array -> vm error (no reflected +)", operand, tokens.Add, arr(1))
	}
	matrixUndefinedErr(t, arr(1), tokens.Add, core.Undefined)
	matrixErr(t, "range + array -> vm error", rng, tokens.Add, arr(9))
	matrixErr(t, "int - array -> vm error (removal has no front member)", core.IntValue(1), tokens.Sub, arr(1))
	// `*` is repeat's operator form, and it has NO reflected direction either: `seq * n` reads as
	// "apply n to the sequence", `n * seq` has no such reading
	matrixOK(t, "array * int -> array (repeat)", arr(1, 2), tokens.Mul, core.IntValue(3), arr(1, 2, 1, 2, 1, 2))
	matrixErr(t, "int * array -> vm error (no reflected direction)", core.IntValue(1), tokens.Mul, arr(1))
	matrixErr(t, "array * array -> vm error (only a number is a count)", arr(1), tokens.Mul, arr(2))
	matrixErr(t, "range * int -> vm error (range has no repeat)", rng, tokens.Mul, core.IntValue(3))
	matrixErr(t, "error + array -> vm error (the universal contract outranks the element reading)", core.NewErrorValue(core.IntValue(5), "", errs.CategoryRuntime, false), tokens.Add, arr(1))

	d := func(m map[string]core.Value) core.Value { return core.NewDictValue(m, false) }
	r := func(m map[string]core.Value) core.Value { return core.NewRecordValue(m, false) }

	dictResult, err := d(map[string]core.Value{"a": core.IntValue(1)}).BinaryOp(nil, tokens.Add, d(map[string]core.Value{"b": core.IntValue(2)}))
	require.NoError(t, err)
	require.Equal(t, d(map[string]core.Value{"a": core.IntValue(1), "b": core.IntValue(2)}), dictResult)

	recResult, err := r(map[string]core.Value{"a": core.IntValue(1)}).BinaryOp(nil, tokens.Add, r(map[string]core.Value{"b": core.IntValue(2)}))
	require.NoError(t, err)
	require.Equal(t, r(map[string]core.Value{"a": core.IntValue(1), "b": core.IntValue(2)}), recResult)

	// record + dict / dict + record -> dict, rhs wins collisions, regardless of which side triggered reflection
	mixed1, err := r(map[string]core.Value{"a": core.IntValue(1)}).BinaryOp(nil, tokens.Add, d(map[string]core.Value{"a": core.IntValue(2)}))
	require.NoError(t, err)
	require.Equal(t, d(map[string]core.Value{"a": core.IntValue(2)}), mixed1)

	mixed2, err := d(map[string]core.Value{"a": core.IntValue(1)}).BinaryOp(nil, tokens.Add, r(map[string]core.Value{"a": core.IntValue(2)}))
	require.NoError(t, err)
	require.Equal(t, d(map[string]core.Value{"a": core.IntValue(2)}), mixed2)

	// dict - x is not defined (TestMatrix_SequenceRemoval pins every operand); removal is remove
	matrixErr(t, "dict - string -> vm error (no - on a collection)", d(map[string]core.Value{"a": core.IntValue(1)}), tokens.Sub, core.NewStringValue("a"))

	matrixErr(t, "record - string -> vm error (record has no member functions/operator removal)", r(map[string]core.Value{"a": core.IntValue(1)}), tokens.Sub, core.NewStringValue("a"))
}

// ## Domain-specific — time
//
// `time + int`/`time - int` treat the int as raw nanoseconds (time.Duration(r), and Go's
// time.Duration is nanoseconds) — not seconds, despite how that might read at a glance. See
// docs/types.md's "time" section and docs/reference/types/time.md.
func TestMatrix_Time(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2024, time.June, 1, 12, 0, 0, 0, time.UTC)
	epoch := core.NewTimeValue(baseTime)
	later := core.NewTimeValue(baseTime.Add(5 * time.Nanosecond))

	matrixOK(t, "time + int -> time (add nanoseconds)", epoch, tokens.Add, core.IntValue(5), later)
	matrixOK(t, "time - int -> time (subtract nanoseconds)", later, tokens.Sub, core.IntValue(5), epoch)
	matrixOK(t, "time - time -> int (duration in nanoseconds)", later, tokens.Sub, epoch, core.IntValue(5))
	matrixOK(t, "time < time -> bool", epoch, tokens.Less, later, core.True)
}

// ## Domain-specific — date
//
// Next to a date an int OPERAND is a number of days (the conversion reading, epoch days, is the int's
// .date() member, not an operator). A date has no common order with time or int, and no meaning
// for date+date, scaling or float days.
func TestMatrix_Date(t *testing.T) {
	t.Parallel()
	day := func(y, m, d int) core.Value {
		v, _ := civil.New(y, civil.Month(m), d)
		return core.DateValue(v)
	}
	jan31, feb1, dec31 := day(2026, 1, 31), day(2026, 2, 1), day(2025, 12, 31)

	matrixOK(t, "date + int -> date (add days)", jan31, tokens.Add, core.IntValue(1), feb1)
	matrixOK(t, "int + date -> date (add days, reflected)", core.IntValue(1), tokens.Add, jan31, feb1)
	matrixOK(t, "date - int -> date (subtract days)", jan31, tokens.Sub, core.IntValue(31), dec31)
	matrixOK(t, "date - date -> int (days between)", feb1, tokens.Sub, dec31, core.IntValue(32))
	matrixOK(t, "date - date -> int (negative when earlier)", dec31, tokens.Sub, feb1, core.IntValue(-32))
	matrixOrder(t, "date", jan31, "date", feb1)

	// out of the 0001-01-01..9999-12-31 range raises
	matrixErr(t, "date + int past 9999-12-31 -> vm error", day(9999, 12, 31), tokens.Add, core.IntValue(1))
	matrixErr(t, "date - int before 0001-01-01 -> vm error", day(1, 1, 1), tokens.Sub, core.IntValue(1))

	// the cells that must raise
	matrixErr(t, "int - date -> vm error", core.IntValue(1), tokens.Sub, jan31)
	matrixErr(t, "date + date -> vm error", jan31, tokens.Add, feb1)
	matrixBothErr(t, "date", jan31, tokens.Mul, "int", core.IntValue(2))
	matrixBothErr(t, "date", jan31, tokens.Add, "float", core.FloatValue(1.5))
	matrixBothErr(t, "date", jan31, tokens.Less, "int", core.IntValue(20484))
	matrixBothErr(t, "date", jan31, tokens.Less, "time", core.NewTimeValue(time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)))
	matrixBothErr(t, "date", jan31, tokens.Add, "time", core.NewTimeValue(time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)))
	matrixBothErr(t, "date", jan31, tokens.Add, "string", core.NewStringValue("x"))
	matrixErr(t, "date / int -> vm error", jan31, tokens.Quo, core.IntValue(2))
	matrixErr(t, "date % int -> vm error", jan31, tokens.Rem, core.IntValue(2))
}

// ## Domain-specific — uuid
//
// An identifier: == compares the 16 octets (false against any non-uuid, its own text included), ordering is the
// octet order between two uuids only, and no arithmetic, bitwise or unary operator has a meaning.
func TestMatrix_UUID(t *testing.T) {
	t.Parallel()
	u := func(s string) core.Value { return core.UUIDValue(uuid.MustParse(s)) }
	octets := uuid.MustParse("017f22e2-79b0-7cc3-98c4-dc0c0c07398f")
	lo, hi := u("017f22e2-79b0-7cc3-98c4-dc0c0c07398f"), u("017f22e2-79b1-7cc3-98c4-dc0c0c07398f")
	text := core.NewStringValue("017f22e2-79b0-7cc3-98c4-dc0c0c07398f")

	matrixOrder(t, "uuid", lo, "uuid", hi)
	matrixOrder(t, "uuid Nil", core.UUIDValue(uuid.Nil()), "uuid Max", core.UUIDValue(uuid.Max()))
	// octet order, not the order of the version-1 timestamp fields: time_low comes first
	matrixOrder(t, "uuid", u("00000000-ffff-1fff-8000-000000000000"), "uuid", u("00000001-0000-1000-8000-000000000000"))
	matrixOK(t, "uuid <= uuid (equal) -> true", lo, tokens.LessEq, u("017F22E2-79B0-7CC3-98C4-DC0C0C07398F"), core.True)
	matrixOK(t, "uuid < uuid (equal) -> false", lo, tokens.Less, u("017F22E2-79B0-7CC3-98C4-DC0C0C07398F"), core.False)

	t.Run("== / != compare the octets, never the text", func(t *testing.T) {
		require.True(t, lo.Equal(u("{017F22E2-79B0-7CC3-98C4-DC0C0C07398F}")))
		require.False(t, lo.Equal(hi))
		for _, other := range []core.Value{text, core.NewRunesValue([]rune("017f22e2-79b0-7cc3-98c4-dc0c0c07398f"), false), core.NewBytesValue(octets[:], false),
			core.IntValue(0), core.True, core.Undefined} {
			require.False(t, lo.Equal(other), other.TypeName())
			require.False(t, other.Equal(lo), other.TypeName())
		}
		require.False(t, core.UUIDValue(uuid.Nil()).Equal(core.IntValue(0)))
	})

	// the cells that must raise
	matrixErr(t, "uuid + uuid -> vm error", lo, tokens.Add, hi)
	matrixErr(t, "uuid - uuid -> vm error", hi, tokens.Sub, lo)
	for _, op := range []token.Token{tokens.Mul, tokens.Quo, tokens.Rem, tokens.And, tokens.Or, tokens.Xor, tokens.Shl, tokens.Shr, tokens.AndNot} {
		matrixErr(t, "uuid "+op.String()+" uuid -> vm error", lo, op, hi)
	}
	matrixBothErr(t, "uuid", lo, tokens.Less, "string", text)
	matrixBothErr(t, "uuid", lo, tokens.GreaterEq, "string", text)
	matrixBothErr(t, "uuid", lo, tokens.Less, "int", core.IntValue(1))
	matrixBothErr(t, "uuid", lo, tokens.Less, "time", core.NewTimeValue(time.Date(2022, 2, 22, 19, 22, 22, 0, time.UTC)))
	matrixBothErr(t, "uuid", lo, tokens.Add, "int", core.IntValue(1))
	matrixBothErr(t, "uuid", lo, tokens.Add, "string", core.NewStringValue("x"))
	matrixBothErr(t, "uuid", lo, tokens.Add, "bytes", core.NewBytesValue([]byte{1}, false))
	matrixBothErr(t, "uuid", lo, tokens.Sub, "int", core.IntValue(1))
	matrixUnaryErr(t, "-uuid -> vm error", tokens.Sub, lo)
	matrixUnaryErr(t, "+uuid -> vm error", tokens.Add, lo)
	matrixUnaryErr(t, "^uuid -> vm error", tokens.Xor, lo)
	// the universal rule: ordering with undefined raises, either side
	matrixUndefinedErr(t, lo, tokens.Less, core.Undefined)
	matrixUndefinedErr(t, core.Undefined, tokens.Less, lo)
	t.Run("x in uuid -> vm error", func(t *testing.T) {
		_, err := lo.Contains(nil, core.IntValue(1))
		require.Error(t, err)
	})
}

// ## Domain-specific — regex
//
// A pattern: == compares the sources (false against any non-regex, its own source string included), truthiness is
// derived (regex(), the empty pattern, is the one falsy value), and every other operator raises — a pattern has no
// order, no arithmetic and no elements.
func TestMatrix_Regex(t *testing.T) {
	t.Parallel()
	re := func(s string) core.Value { return core.RegexValue(regexp.MustCompile(s)) }
	a, b := re("a+"), re("b")
	src := core.NewStringValue("a+")

	t.Run("== / != compare the sources", func(t *testing.T) {
		require.True(t, a.Equal(re("a+")))
		require.False(t, a.Equal(re("a{1,}"))) // the same language, another source
		require.False(t, a.Equal(b))
		for _, op := range []token.Token{tokens.Equal, tokens.NotEqual} { // the operator's equality; != negates it
			got, err := core.EqualOperator(nil, a, re("a+"), op)
			require.NoError(t, err)
			require.True(t, got)
			got, err = core.EqualOperator(nil, a, b, op)
			require.NoError(t, err)
			require.False(t, got)
		}
		for _, other := range append(matrixOperands(), src, core.NewRunesValue([]rune("a+"), false),
			core.NewBytesValue([]byte("a+"), false), core.Undefined) {
			if core.IsFunctionValue(other) {
				continue // a function as an operand of == raises: TestMatrix_FunctionEquality
			}
			require.False(t, a.Equal(other), other.TypeName())
			require.False(t, other.Equal(a), other.TypeName())
		}
	})
	t.Run("truthiness: only regex() is falsy", func(t *testing.T) {
		for v, want := range map[string]bool{"": false, "a": true, "^": true} {
			got, err := re(v).IsTrue()
			require.NoError(t, err)
			require.Equal(t, want, got, v)
		}
		require.Equal(t, true, core.EmptyRegexValue().Equal(re("")))
	})

	// the cells that must raise
	for _, op := range []token.Token{tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem, tokens.And, tokens.Or,
		tokens.Xor, tokens.Shl, tokens.Shr, tokens.AndNot, tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq} {
		matrixErr(t, "regex "+op.String()+" regex -> vm error", a, op, b)
		for _, o := range matrixOperands() {
			matrixBothErr(t, "regex", a, op, o.TypeName(), o)
		}
		matrixBothErr(t, "regex", a, op, "string (its source)", src)
		matrixUndefinedErr(t, a, op, core.Undefined)
		matrixUndefinedErr(t, core.Undefined, op, a)
	}
	matrixUnaryErr(t, "-regex -> vm error", tokens.Sub, a)
	matrixUnaryErr(t, "+regex -> vm error", tokens.Add, a)
	matrixUnaryErr(t, "^regex -> vm error", tokens.Xor, a)
	t.Run("x in regex -> vm error", func(t *testing.T) {
		_, err := a.Contains(nil, core.NewStringValue("a"))
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
	})
	t.Run("regex in array -> the array's in", func(t *testing.T) {
		found, err := core.NewArrayValue([]core.Value{b, re("a+")}, false).Contains(nil, a)
		require.NoError(t, err)
		require.True(t, found)
	})
}

// ## Enum
//
// An element equals only itself — never its name, never an element of another enum, even one spelled alike — and
// orders by declaration against an element of its own enum. Every other cell raises: no arithmetic, no bitwise, no
// concatenation, no order across enums or against any other type, no unary operator; truthiness raises too.
func TestMatrix_Enum(t *testing.T) {
	t.Parallel()
	status := core.NewEnum("status", []string{"pending", "shipped"})
	color := core.NewEnum("color", []string{"red", "pending"})
	p, s := status.Element(0), status.Element(1)
	cp := color.Element(1)
	name := core.NewStringValue("pending")

	t.Run("== / != compare identity", func(t *testing.T) {
		require.True(t, p.Equal(status.Element(0)))
		require.False(t, p.Equal(s))
		require.False(t, p.Equal(cp))                                     // the same name, another enum
		for _, op := range []token.Token{tokens.Equal, tokens.NotEqual} { // the operator's equality; != negates it
			got, err := core.EqualOperator(nil, p, p, op)
			require.NoError(t, err)
			require.True(t, got)
			got, err = core.EqualOperator(nil, p, cp, op)
			require.NoError(t, err)
			require.False(t, got)
		}
		for _, other := range append(matrixOperands(), name, core.NewRunesValue([]rune("pending"), false),
			core.NewBytesValue([]byte("pending"), false), core.IntValue(0), core.Undefined) {
			if core.IsFunctionValue(other) {
				continue // a function as an operand of == raises: TestMatrix_FunctionEquality
			}
			require.False(t, p.Equal(other), other.TypeName())
			require.False(t, other.Equal(p), other.TypeName())
		}
	})
	t.Run("truthiness raises", func(t *testing.T) {
		_, err := p.IsTrue()
		require.Equal(t, errs.KindInvalidValue, kindOfErr(err))
		require.Equal(t, "compare it with an element: == status.pending", hintOfErr(err))
	})

	matrixOrder(t, "status.pending", p, "status.shipped", s)
	for _, op := range []token.Token{tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq} {
		matrixBothErr(t, "status", p, op, "color", cp)
	}
	// the cells that must raise
	for _, op := range []token.Token{tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem, tokens.And, tokens.Or,
		tokens.Xor, tokens.Shl, tokens.Shr, tokens.AndNot, tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq} {
		if op != tokens.Less && op != tokens.Greater && op != tokens.LessEq && op != tokens.GreaterEq {
			matrixErr(t, "status "+op.String()+" status -> vm error", p, op, s)
		}
		for _, o := range matrixOperands() {
			matrixBothErr(t, "status", p, op, o.TypeName(), o)
		}
		matrixBothErr(t, "status", p, op, "string (its name)", name)
		matrixUndefinedErr(t, p, op, core.Undefined)
		matrixUndefinedErr(t, core.Undefined, op, p)
	}
	matrixUnaryErr(t, "-status -> vm error", tokens.Sub, p)
	matrixUnaryErr(t, "+status -> vm error", tokens.Add, p)
	matrixUnaryErr(t, "^status -> vm error", tokens.Xor, p)
	t.Run("name in status (the namespace) -> vm error: an enum is no container", func(t *testing.T) {
		// a script never reaches it (`x in status` is a compile error); the namespace answers no `in` either
		_, err := status.TypeValue().Contains(nil, name)
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
		_, err = status.TypeValue().Contains(nil, p)
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
	})
	t.Run("status in dict / record / text -> vm error: an element is no key and no text", func(t *testing.T) {
		for _, recv := range []core.Value{core.NewDictValue(map[string]core.Value{"pending": core.IntValue(1)}, false),
			core.NewRecordValue(map[string]core.Value{"pending": core.IntValue(1)}, false), name,
			core.NewRunesValue([]rune("pending"), false), core.NewBytesValue([]byte("pending"), false)} {
			_, err := recv.Contains(nil, p)
			require.Equal(t, errs.KindInvalidArgumentType, kindOfErr(err), recv.TypeName())
		}
	})
	t.Run("x in status (an element) -> vm error", func(t *testing.T) {
		_, err := p.Contains(nil, name)
		require.Error(t, err)
	})
	t.Run("status in array -> the array's in", func(t *testing.T) {
		found, err := core.NewArrayValue([]core.Value{cp, s, p}, false).Contains(nil, p)
		require.NoError(t, err)
		require.True(t, found)
		found, err = core.NewArrayValue([]core.Value{cp, name}, false).Contains(nil, p)
		require.NoError(t, err)
		require.False(t, found)
	})
}

// ## Domain-specific — fin.year_fraction
//
// An exact year fraction adds to a fraction and scales by an int (both sides); ordering is exact against another
// fraction only. A result outside the type's bounds raises rather than producing a fraction that could not be rebuilt.
func TestMatrix_FinYearFraction(t *testing.T) {
	t.Parallel()
	yf := func(n1, d1, n2, d2 int32) core.Value {
		return fin.NewYearFractionValue(daycount.Fraction{N1: n1, D1: d1, N2: n2, D2: d2})
	}
	m31, m62 := yf(31, 365, 0, 0), yf(62, 365, 0, 0)

	matrixOK(t, "year_fraction + year_fraction -> year_fraction", m31, tokens.Add, m31, m62)
	matrixOK(t, "year_fraction * int -> year_fraction", m31, tokens.Mul, core.IntValue(2), m62)
	matrixOK(t, "int * year_fraction -> year_fraction (reflected)", core.IntValue(2), tokens.Mul, m31, m62)
	matrixOrder(t, "year_fraction", m31, "year_fraction", m62)

	matrixErr(t, "year_fraction + year_fraction past the denominator bound -> vm error", yf(184, 365, 182, 366), tokens.Add, yf(1, 360, 0, 0))
	matrixErr(t, "year_fraction * int overflowing int32 -> vm error", m31, tokens.Mul, core.IntValue(3000000000))
	matrixErr(t, "year_fraction - year_fraction -> vm error", m62, tokens.Sub, m31)
	matrixErr(t, "year_fraction * year_fraction -> vm error", m31, tokens.Mul, m31)
	matrixErr(t, "year_fraction / int -> vm error", m62, tokens.Quo, core.IntValue(2))
	matrixBothErr(t, "year_fraction", m31, tokens.Add, "int", core.IntValue(1))
	matrixBothErr(t, "year_fraction", m31, tokens.Add, "decimal", core.NewDecimalValue(dec128.FromInt64(1)))
	matrixBothErr(t, "year_fraction", m31, tokens.Mul, "decimal", core.NewDecimalValue(dec128.FromInt64(2)))
	matrixBothErr(t, "year_fraction", m31, tokens.Less, "int", core.IntValue(1))
	matrixBothErr(t, "year_fraction", m31, tokens.Less, "decimal", core.NewDecimalValue(dec128.FromInt64(1)))
}

// ## Comparisons — ordering
//
// Every cross-type pairing goes through matrixOrder — all four ordering operators, both directions.
// The precision rows below stay explicit, since their whole point is an asymmetric result that a
// symmetric helper would hide.
func TestMatrix_Comparisons(t *testing.T) {
	t.Parallel()
	dec := func(i int64) core.Value { return core.NewDecimalValue(dec128.FromInt64(i)) }
	str := func(s string) core.Value { return core.NewStringValue(s) }
	byt := func(s string) core.Value { return core.NewBytesValue([]byte(s), false) }
	run := func(s string) core.Value { return core.NewRunesValue([]rune(s), false) }

	// same-type
	matrixOK(t, "int < int", core.IntValue(1), tokens.Less, core.IntValue(2), core.True)
	matrixOK(t, "float < float", core.FloatValue(1), tokens.Less, core.FloatValue(2), core.True)
	matrixOK(t, "decimal < decimal", dec(1), tokens.Less, dec(2), core.True)
	matrixOK(t, "byte < byte", core.ByteValue(1), tokens.Less, core.ByteValue(2), core.True)
	matrixOK(t, "rune < rune", core.RuneValue('a'), tokens.Less, core.RuneValue('b'), core.True)
	matrixOK(t, "string < string", str("a"), tokens.Less, str("b"), core.True)
	matrixOK(t, "bytes < bytes", byt("a"), tokens.Less, byt("b"), core.True)
	matrixOK(t, "runes < runes", run("a"), tokens.Less, run("b"), core.True)
	matrixOK(t, "bool ordering: false < true", core.False, tokens.Less, core.True, core.True)

	// numeric family, cross-type. float/decimal ordering was a vm error before docs/types.md's exact
	// big.Rat resolution ("Resolved: question 1") — the round-trip check it replaced would have
	// accepted the pairing incorrectly anyway (see the doc's explanation of why it was dropped).
	// Ordering is exact now; arithmetic between the two stays a vm error, unchanged.
	matrixOrder(t, "int", core.IntValue(1), "float", core.FloatValue(2))
	matrixOrder(t, "int", core.IntValue(1), "decimal", dec(2))
	matrixOrder(t, "float", core.FloatValue(1), "decimal", dec(2))
	matrixOrder(t, "byte", core.ByteValue(1), "int", core.IntValue(2))
	matrixOrder(t, "rune", core.RuneValue('a'), "int", core.IntValue(int64('b')))
	matrixOrder(t, "byte", core.ByteValue('a'), "rune", core.RuneValue('b'))
	// a high byte orders as its escape rune U+DC80-U+DCFF, never as its Latin-1 code point
	matrixOrder(t, "rune", core.RuneValue(0x100), "high byte", core.ByteValue(0x80))  // 'Ā' < b'\x80' (U+DC80)
	matrixOrder(t, "rune", core.RuneValue(0xFF), "high byte", core.ByteValue(0xFF))   // 'ÿ' < b'\xff' (U+DCFF)
	matrixOrder(t, "high byte", core.ByteValue(0xFF), "rune", core.RuneValue(0xE000)) // U+DCFF < U+E000
	matrixOrder(t, "byte", core.ByteValue(1), "float", core.FloatValue(1.5))
	matrixOrder(t, "rune", core.RuneValue('a'), "float", core.FloatValue(float64('a')+0.5))
	matrixOrder(t, "byte", core.ByteValue(1), "decimal", dec(2))
	matrixOrder(t, "rune", core.RuneValue('a'), "decimal", dec(int64('a')+1))

	// bool against the rest of the numeric family was a real gap, caught empirically: bool had no
	// ordering relationship with anything but itself before this pass (its arithmetic is deferred
	// entirely, and ordering was never added alongside it) -- true < 5 was a vm error until this fix.
	matrixOrder(t, "bool", core.False, "int", core.IntValue(5))
	matrixOrder(t, "bool", core.False, "byte", core.ByteValue(5))
	matrixOrder(t, "bool", core.False, "rune", core.RuneValue('a'))
	matrixOrder(t, "bool", core.False, "float", core.FloatValue(0.5))
	matrixOrder(t, "bool", core.False, "decimal", dec(1))

	// sequence/text — ordering spans the whole rank chain bytes > runes > string
	matrixOrder(t, "bytes", byt("a"), "runes", run("b"))
	matrixOrder(t, "string", str("a"), "bytes", byt("b"))
	matrixOrder(t, "string", str("a"), "runes", run("b"))

	// The whole reason the round-trip check was dropped: exact comparison must not silently collapse
	// distinct values that happen to round-trip through float64 the same way. float64's literal 0.1
	// is actually very slightly larger than the exact decimal 0.1 (~0.1000000000000000055...), so an
	// exact comparison must say decimal("0.1") < float(0.1) -- not "equal" and not "close enough".
	matrixOK(t, "decimal(\"0.1\") < float(0.1) -- exact, not a round-trip-check false positive",
		core.NewDecimalValue(dec128.FromString("0.1")), tokens.Less, core.FloatValue(0.1), core.True)
	matrixOK(t, "float(0.1) > decimal(\"0.1\") -- same row, reversed",
		core.FloatValue(0.1), tokens.Greater, core.NewDecimalValue(dec128.FromString("0.1")), core.True)
	big := int64(1) << 53
	matrixOK(t, "int(2^53+1) <= float(2^53) is false -- no silent precision collapse",
		core.IntValue(big+1), tokens.LessEq, core.FloatValue(float64(big)), core.False)
	matrixOK(t, "float(2^53) < int(2^53+1) is true -- same row, reversed",
		core.FloatValue(float64(big)), tokens.Less, core.IntValue(big+1), core.True)

	arr := core.NewArrayValue([]core.Value{core.IntValue(1)}, false)
	matrixErr(t, "array < array -> vm error (no ordering pairing defined)", arr, tokens.Less, arr)
}

// ## Deliberate non-definitions — explicitly decided vm errors, not merely absent
func TestMatrix_DeliberateNonDefinitions(t *testing.T) {
	t.Parallel()
	arr := core.NewArrayValue([]core.Value{core.IntValue(1)}, false)

	matrixErr(t, "int - rune -> vm error (position type, asymmetric)", core.IntValue(1), tokens.Sub, core.RuneValue('a'))
	matrixErr(t, "rune + rune -> vm error", core.RuneValue('a'), tokens.Add, core.RuneValue('b'))
	matrixErr(t, "scalar - array -> vm error", core.IntValue(1), tokens.Sub, arr)
	matrixErr(t, "float + decimal -> vm error", core.FloatValue(1), tokens.Add, core.NewDecimalValue(dec128.FromInt64(1)))
	matrixErr(t, "array < array -> vm error", arr, tokens.Less, arr)
	matrixBothErr(t, "byte", core.ByteValue(1), tokens.And, "bool", core.True) // & | ^ take two bools or two numbers
	matrixErr(t, "rune & rune -> vm error (rune has no bitwise)", core.RuneValue('a'), tokens.And, core.RuneValue('a'))
	matrixBothErr(t, "byte", core.ByteValue(1), tokens.And, "rune", core.RuneValue('a')) // rule 2 widening doesn't extend to bitwise
	matrixBothErr(t, "high byte", core.ByteValue(0xE9), tokens.Or, "rune", core.RuneValue(0xDCE9))
	matrixUnaryErr(t, "unary - rune -> vm error", tokens.Sub, core.RuneValue('a'))
}

// ## Functions — no equality, no truth value
//
// `==` / `!=` are core.EqualOperator (what opcodes.Equal / NotEqual run): a function operand raises
// invalid_binary_operator against EVERY operand — every type of the matrix, a module, every function kind, the same
// function — on either side, except undefined, where it answers (the presence test). Inside a container a function
// is a slot (Value.Equal): it matches any function and nothing else. Every boolean context reads IsTrue, which
// raises invalid_value for a function.
func TestMatrix_Function(t *testing.T) {
	t.Parallel()
	c, err := kavun.NewScript([]byte("f = func(x) { return x }\nbm = \"ab\".upper"), "f", "bm").Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(defaultVM()))
	closure := core.NewBuiltinClosureValue("clamp", core.SignatureOf(1, false), func(core.VM, []core.Value) (core.Value, error) { return core.True, nil })
	fns := []struct {
		name, hint string
		v          core.Value
	}{
		{"compiled-function", core.FunctionEqualityHint, c.MustGet("f")},
		{"builtin-function", core.FunctionEqualityHint, vm.BuiltinFunctions["len"]},
		{"builtin-closure", core.FunctionEqualityHint, closure},
		{"bound-member", "upper is a function: call it, x.upper()", c.MustGet("bm")},
	}
	mathModule, ok := core.LookupModule("math")
	require.True(t, ok)
	operands := append(matrixOperands(), core.UUIDValue(uuid.MustParse("017f22e2-79b0-7cc3-98c4-dc0c0c07398f")), mathModule.Value())
	for _, f := range fns {
		operands = append(operands, f.v)
	}
	for _, f := range fns {
		for _, op := range []token.Token{tokens.Equal, tokens.NotEqual} {
			for _, o := range operands {
				t.Run(f.name+" "+op.String()+" "+o.TypeName()+" -> vm error", func(t *testing.T) {
					_, err := core.EqualOperator(nil, f.v, o, op)
					require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
					require.Equal(t, f.v.TypeName()+" "+op.String()+" "+o.TypeName(), err.(*errs.Error).Message)
					require.Equal(t, f.hint, hintOfErr(err)) // the left function's, when both are
				})
				if core.IsFunctionValue(o) {
					continue
				}
				t.Run(o.TypeName()+" "+op.String()+" "+f.name+" -> vm error", func(t *testing.T) {
					_, err := core.EqualOperator(nil, o, f.v, op)
					require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
					require.Equal(t, o.TypeName()+" "+op.String()+" "+f.v.TypeName(), err.(*errs.Error).Message)
					require.Equal(t, f.hint, hintOfErr(err))
				})
			}
			// the presence test answers, on either side
			t.Run(f.name+" "+op.String()+" undefined -> answers", func(t *testing.T) {
				eq, err := core.EqualOperator(nil, f.v, core.Undefined, op)
				require.NoError(t, err)
				require.False(t, eq)
				eq, err = core.EqualOperator(nil, core.Undefined, f.v, op)
				require.NoError(t, err)
				require.False(t, eq)
			})
		}
		// the slot rule: Value.Equal matches a function with every function, uncompared, and nothing else
		for _, g := range fns {
			t.Run("slot: "+f.name+" ≡ "+g.name, func(t *testing.T) {
				require.True(t, f.v.Equal(g.v))
			})
		}
		for _, o := range append(matrixOperands()[:len(matrixOperands())-1], core.Undefined, mathModule.Value()) {
			t.Run("slot: "+f.name+" ≢ "+o.TypeName(), func(t *testing.T) {
				require.False(t, f.v.Equal(o))
				require.False(t, o.Equal(f.v))
			})
		}
		// no truth value: IsTrue is every boolean context (the conditional jumps, !, && / ||, is_true, a test)
		t.Run("is_true("+f.name+") -> vm error", func(t *testing.T) {
			_, err := f.v.IsTrue()
			require.Equal(t, errs.KindInvalidValue, kindOfErr(err))
			require.Equal(t, "a function is neither true nor false in a boolean context", err.(*errs.Error).Message)
			want := "call it, test presence with cb != undefined, or write cb ?? fallback for a fallback"
			if f.name == "bound-member" {
				want = f.hint
			}
			require.Equal(t, want, hintOfErr(err))
		})
	}
	// identity is not equality: SameFunction is the Go side of f.is_same(g)
	require.True(t, core.SameFunction(fns[0].v, c.MustGet("f")))
	require.False(t, core.SameFunction(fns[0].v, fns[2].v))
}

// ## Member ≡ operator parity — the correspondence that closes the operator hand-offs: `+` is concat narrowed
// to one operand, exactly — the same results, receiver's type out, and wherever + raises, concat raises (the
// operator with invalid_binary_operator, the member with invalid_argument_type, as `*` / repeat split them). `-`
// has no member: it is not defined on a collection (TestMatrix_SequenceRemoval). (The test forms and the
// contextual defaults stay member-only: an operator operand is always a value.)
func TestMatrix_MemberOperatorParity(t *testing.T) {
	t.Parallel()
	str := func(s string) core.Value { return core.NewStringValue(s) }
	byt := func(s string) core.Value { return core.NewBytesValue([]byte(s), false) }
	run := func(s string) core.Value { return core.NewRunesValue([]rune(s), false) }
	arr := func(vs ...int64) core.Value {
		vals := make([]core.Value, len(vs))
		for i, v := range vs {
			vals[i] = core.IntValue(v)
		}
		return core.NewArrayValue(vals, false)
	}

	parity := func(name string, recv core.Value, member string, op token.Token, operand core.Value) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			viaOp, opErr := recv.BinaryOp(nil, op, operand)
			viaMember, memberErr := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, member, []core.Value{operand})
			if opErr != nil || memberErr != nil {
				require.Error(t, opErr)
				require.Error(t, memberErr)
				return
			}
			require.True(t, viaOp.Equal(viaMember),
				"member/operator divergence: %s(%s) = %s, %s %s = %s",
				member, operand.String(), viaMember.String(), op.String(), operand.String(), viaOp.String())
		})
	}

	// the add side: + ≡ concat on one operand, exactly — every right-operand type the matrix covers, on every
	// receiver that has both; a working cell answers the same value, a raising cell raises on both sides with
	// the operator's kind and the member's kind
	addParity := func(recv, operand core.Value) {
		t.Helper()
		t.Run(recv.TypeName()+" + "+operand.TypeName()+" ≡ concat", func(t *testing.T) {
			viaOp, opErr := recv.BinaryOp(nil, tokens.Add, operand)
			viaMember, memberErr := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "concat", []core.Value{operand})
			if opErr != nil || memberErr != nil {
				require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(opErr))
				require.Equal(t, errs.KindInvalidArgumentType, kindOfErr(memberErr))
				return
			}
			require.Equal(t, viaOp.Type, viaMember.Type)
			require.True(t, viaOp.Equal(viaMember), "concat(%s) = %s, + %s = %s", operand.String(), viaMember.String(), operand.String(), viaOp.String())
			// concat_first is the mirror: the operand at the front, still in the receiver's type
			viaFirst, err := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "concat_first", []core.Value{operand})
			require.NoError(t, err)
			require.Equal(t, recv.Type, viaFirst.Type)
		})
	}
	for _, recv := range []core.Value{arr(1, 2), core.NewArrayValue([]core.Value{core.IntValue(1)}, true), str("ab"), run("ab"),
		core.NewRunesValue([]rune("ab"), true), byt("ab"), core.NewBytesValue([]byte("ab"), true)} {
		for _, operand := range matrixOperands() {
			addParity(recv, operand)
		}
		// the universal operator rules come first: + raises on an undefined operand with undefined's guidance,
		// concat — a member — refuses it as an argument; an error raises on both sides
		_, err := recv.BinaryOp(nil, tokens.Add, core.Undefined)
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
		_, err = core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "concat", []core.Value{core.Undefined})
		require.Equal(t, errs.KindInvalidArgumentType, kindOfErr(err))
		errVal := core.NewErrorValue(core.IntValue(5), "", errs.CategoryRuntime, false)
		_, err = recv.BinaryOp(nil, tokens.Add, errVal)
		require.Equal(t, errs.KindInvalidBinaryOperator, kindOfErr(err))
		_, err = core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "concat", []core.Value{errVal})
		require.Equal(t, errs.KindInvalidArgumentType, kindOfErr(err))
	}
	parity("array + array ≡ concat", arr(1, 2), "concat", tokens.Add, arr(3, 4))
	parity("array + array of arrays ≡ concat", arr(1, 2), "concat", tokens.Add, core.NewArrayValue([]core.Value{arr(3)}, false))
	parity("array + int ≡ concat (both raise)", arr(1, 2), "concat", tokens.Add, core.IntValue(3))
	parity("array + range ≡ concat (both raise)", arr(9), "concat", tokens.Add, core.NewIntRangeValue(1, 3, 1))
	parity("array + string ≡ concat (both raise)", arr(1), "concat", tokens.Add, str("ab"))
	parity("string + string ≡ concat", str("ab"), "concat", tokens.Add, str("cd"))
	parity("string + bytes ≡ concat", str("ab"), "concat", tokens.Add, byt("cd"))
	parity("string + rune ≡ concat", str("ab"), "concat", tokens.Add, core.RuneValue('x'))
	parity("string + byte ≡ concat (ASCII)", str("ab"), "concat", tokens.Add, core.ByteValue('x'))
	parity("string + high byte ≡ concat (the octet)", str("ab"), "concat", tokens.Add, core.ByteValue(200))
	parity("runes + high byte ≡ concat (the escape)", run("ab"), "concat", tokens.Add, core.ByteValue(200))
	parity("runes + bytes ≡ concat", run("ab"), "concat", tokens.Add, byt("cd"))
	parity("bytes + runes ≡ concat", byt("ab"), "concat", tokens.Add, run("cd"))
	parity("bytes + rune ≡ concat (UTF-8 run)", byt("ab"), "concat", tokens.Add, core.RuneValue('є'))
	parity("bytes + int ≡ concat (both raise; push(98) is the element form)", byt("ab"), "concat", tokens.Add, core.IntValue(98))
	parity("string + int ≡ concat (both raise)", str("ab"), "concat", tokens.Add, core.IntValue(98))

	// an escape (an undecodable octet) on either side: + reads it as one symbol on string/runes and as its octet
	// on bytes, exactly as concat does
	esc := core.RuneValue(0xDCFF)
	escRun := core.NewRunesValue([]rune{0xDCFF}, false)
	for _, recv := range []core.Value{str("a\xffb"), core.NewRunesValue([]rune{'a', 0xDCFF, 'b'}, false), byt("a\xffb")} {
		for _, operand := range []core.Value{esc, escRun, str("\xff"), byt("\xff"), core.ByteValue(0xFF)} {
			parity(recv.TypeName()+" + escape "+operand.TypeName()+" ≡ concat", recv, "concat", tokens.Add, operand)
		}
		// in ≡ contains: a high byte is found as bytes([b]) is, on every text receiver
		for _, operand := range []core.Value{core.ByteValue(0xFF), core.ByteValue(0xFE)} {
			t.Run(recv.TypeName()+" in/contains high byte "+operand.String(), func(t *testing.T) {
				viaOp, err := recv.Contains(nil, operand)
				require.NoError(t, err)
				viaMember, err := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "contains", []core.Value{operand})
				require.NoError(t, err)
				viaBytes, err := recv.Contains(nil, core.NewBytesValue([]byte{byte(operand.Data)}, false))
				require.NoError(t, err)
				require.Equal(t, viaOp, viaMember.Data != 0)
				require.Equal(t, viaOp, viaBytes)
				require.Equal(t, operand.Data == 0xFF, viaOp)
			})
		}
	}
	// in ≡ contains on a function operand: a function is never a value to match, so both raise on every receiver —
	// the operator (an operand is always a value) and the member (the value form) each naming the test forms
	fn := core.NewBuiltinClosureValue("f", core.SignatureOf(1, false), func(core.VM, []core.Value) (core.Value, error) { return core.True, nil })
	dct := core.NewDictValue(map[string]core.Value{"a": core.IntValue(1)}, false)
	for _, recv := range []core.Value{arr(1, 2), str("ab"), run("ab"), byt("ab"), core.NewIntRangeValue(0, 2, 1), dct} {
		t.Run(recv.TypeName()+" in/contains function", func(t *testing.T) {
			_, opErr := recv.Contains(nil, fn)
			require.Error(t, opErr)
			require.True(t, strings.HasSuffix(opErr.Error(), "(in) an operator operand is always a value"), opErr.Error())
			require.Equal(t, "to test the elements, use contains_if(f) or any(f)", hintOfErr(opErr))
			_, memberErr := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "contains", []core.Value{fn})
			require.Error(t, memberErr)
			// the refusal names the parameter and its declared type (any on an array: a value to match)
			want := map[uint8]string{value.Array: "(contains) argument x expects a value to match, got function",
				value.IntRange: "(contains) argument x expects type int, got function", value.Dict: "(contains) argument x expects type string, got function",
				value.String: "(contains) argument x expects type string, got function", value.Runes: "(contains) argument x expects type runes, got function",
				value.Bytes: "(contains) argument x expects type bytes, got function"}[recv.Type]
			require.True(t, strings.Contains(memberErr.Error(), want), memberErr.Error())
			require.Equal(t, "a function is a test: use contains_if or any", hintOfErr(memberErr))
		})
	}
	// in ≡ contains on every type: an array operand is one element on an array and raises on every other
	// receiver with the hint to spread — the operator's message points at contains, the member's at itself
	rows := core.NewArrayValue([]core.Value{arr(1, 2), arr(3, 4)}, false)
	for _, c := range []struct {
		recv, operand core.Value
		want          bool
	}{
		{rows, arr(1, 2), true}, {rows, arr(1, 3), false}, {arr(1, 2, 3), arr(2, 3), false}, {arr(1, 2), arr(), false},
		{core.NewArrayValue([]core.Value{arr()}, false), arr(), true},
	} {
		t.Run("array in/contains array "+c.operand.String()+" in "+c.recv.String(), func(t *testing.T) {
			viaOp, err := c.recv.Contains(nil, c.operand)
			require.NoError(t, err)
			viaMember, err := core.ValueTypes[c.recv.Type].CallNamedMethod(nil, c.recv, "contains", []core.Value{c.operand})
			require.NoError(t, err)
			require.Equal(t, c.want, viaOp)
			require.Equal(t, c.want, viaMember.Data != 0)
		})
	}
	for _, c := range []struct {
		recv core.Value
		hint string
	}{
		{str("ab"), "s.contains(xs...)"}, {run("ab"), "s.contains(xs...)"}, {byt("ab"), "s.contains(xs...)"},
		{core.NewIntRangeValue(0, 3, 1), "r.contains(xs...)"}, {dct, "d.contains(xs...)"},
	} {
		t.Run(c.recv.TypeName()+" in/contains array", func(t *testing.T) {
			_, opErr := c.recv.Contains(nil, core.NewArrayValue([]core.Value{core.IntValue(1)}, false))
			require.Error(t, opErr)
			require.Equal(t, errs.KindInvalidArgumentType, kindOfErr(opErr))
			require.True(t, strings.Contains(opErr.Error(), "(in) argument expects type"), opErr.Error())
			require.True(t, strings.HasSuffix(opErr.Error(), ", got array"), opErr.Error())
			require.Equal(t, "to pass several, spread it: "+c.hint, hintOfErr(opErr))
			_, memberErr := core.ValueTypes[c.recv.Type].CallNamedMethod(nil, c.recv, "contains", []core.Value{core.NewArrayValue([]core.Value{core.IntValue(1)}, false)})
			require.Error(t, memberErr)
			require.Equal(t, errs.KindInvalidArgumentType, kindOfErr(memberErr))
			want := map[uint8]string{value.IntRange: "(contains) argument x expects type int", value.Dict: "(contains) argument x expects type string",
				value.String: "(contains) argument x expects type string", value.Runes: "(contains) argument x expects type runes",
				value.Bytes: "(contains) argument x expects type bytes"}[c.recv.Type]
			require.True(t, strings.Contains(memberErr.Error(), want), memberErr.Error())
			require.True(t, strings.HasSuffix(memberErr.Error(), ", got array"), memberErr.Error())
			require.Equal(t, "to pass several, spread it: "+c.hint, hintOfErr(memberErr))
		})
	}

	// the repeat side ≡ *
	parity("array * int ≡ repeat", arr(1, 2), "repeat", tokens.Mul, core.IntValue(3))
	parity("string * int ≡ repeat", str("ab"), "repeat", tokens.Mul, core.IntValue(3))
	parity("runes * int ≡ repeat", run("ab"), "repeat", tokens.Mul, core.IntValue(3))
	parity("bytes * int ≡ repeat", byt("ab"), "repeat", tokens.Mul, core.IntValue(3))
	parity("array * 0 ≡ repeat(0)", arr(1, 2), "repeat", tokens.Mul, core.IntValue(0))
	parity("array * negative ≡ repeat (both raise)", arr(1, 2), "repeat", tokens.Mul, core.IntValue(-1))
	parity("string * lossy float ≡ repeat (both raise)", str("ab"), "repeat", tokens.Mul, core.FloatValue(2.5))

	// `*` converts its count per type only — an int, a byte, a bool — on every sequence type, with repeat's results.
	// Text, a float and a decimal are refused whatever their value: invalid_binary_operator, the hint writing the
	// conversion; repeat's int parameter accepts exactly the same types (P-14), refusing the others with
	// invalid_argument_type. A type that is no count at all: the operator declines (invalid_binary_operator) where
	// the member raises invalid_argument_type — both raise.
	kindOf := func(err error) string {
		if e, ok := err.(*errs.Error); ok {
			return e.Kind
		}
		return ""
	}
	for _, recv := range []core.Value{arr(1, 2), str("ab"), run("ab"), byt("ab")} {
		for _, c := range []struct {
			name            string
			operand         core.Value
			opKind, memKind string // "" = both answer, and equal
		}{
			{"byte", core.ByteValue(2), "", ""},
			{"negative int", core.IntValue(-1), errs.KindInvalidValue, errs.KindInvalidValue},
			{"non-int text", str("2.0"), errs.KindInvalidBinaryOperator, errs.KindInvalidArgumentType},
			{"non-int runes", run("cd"), errs.KindInvalidBinaryOperator, errs.KindInvalidArgumentType},
			{"rune", core.RuneValue('2'), errs.KindInvalidBinaryOperator, errs.KindInvalidArgumentType},
			{"bytes", byt("2"), errs.KindInvalidBinaryOperator, errs.KindInvalidArgumentType},
			{"array", arr(2), errs.KindInvalidBinaryOperator, errs.KindInvalidArgumentType},
		} {
			name := recv.TypeName() + " * " + c.name + " ≡ repeat"
			parity(name, recv, "repeat", tokens.Mul, c.operand)
			t.Run(name+" (kinds)", func(t *testing.T) {
				viaOp, opErr := recv.BinaryOp(nil, tokens.Mul, c.operand)
				viaMember, memberErr := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "repeat", []core.Value{c.operand})
				if c.opKind == "" {
					require.NoError(t, opErr)
					require.NoError(t, memberErr)
					require.True(t, viaOp.Equal(viaMember), "%s: %s vs %s", name, viaOp.String(), viaMember.String())
					return
				}
				require.Equal(t, c.opKind, kindOf(opErr))
				require.Equal(t, c.memKind, kindOf(memberErr))
			})
		}
		// text, a float, a decimal: never a count of the operator nor of repeat's int parameter, whatever the value
		for _, c := range []struct {
			name    string
			operand core.Value
			hint    string // where int() keeps the value
		}{
			{"int text", str("2"), "convert the count: x.repeat(int(n))"}, {"int runes", run("2"), "convert the count: x.repeat(int(n))"},
			{"whole float", core.FloatValue(2), "convert the count: x.repeat(int(n))"},
			{"whole decimal", core.NewDecimalValue(dec128.FromInt64(2)), "convert the count: x.repeat(int(n))"},
			{"negative int text", str("-1"), "convert the count: x.repeat(int(n))"},
			{"lossy float", core.FloatValue(2.5), ""}, {"lossy decimal", core.NewDecimalValue(dec128.FromString("2.5")), ""},
			{"text that is no int", str("cd"), ""},
		} {
			t.Run(recv.TypeName()+" * "+c.name+" refused", func(t *testing.T) {
				_, opErr := recv.BinaryOp(nil, tokens.Mul, c.operand)
				require.Equal(t, errs.KindInvalidBinaryOperator, kindOf(opErr))
				require.Equal(t, c.hint, hintOfErr(opErr))
				_, memberErr := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "repeat", []core.Value{c.operand})
				require.Equal(t, errs.KindInvalidArgumentType, kindOf(memberErr))
			})
		}
		// a bool is the count 0 / 1 in the syntax slot and in repeat's int parameter alike
		t.Run(recv.TypeName()+" * bool", func(t *testing.T) {
			once, err := recv.BinaryOp(nil, tokens.Mul, core.True)
			require.NoError(t, err)
			require.True(t, once.Equal(recv), once.String())
			none, err := recv.BinaryOp(nil, tokens.Mul, core.False)
			require.NoError(t, err)
			require.Equal(t, int64(0), none.Len())
			for _, b := range []core.Value{core.True, core.False} {
				viaOp, _ := recv.BinaryOp(nil, tokens.Mul, b)
				viaMember, memberErr := core.ValueTypes[recv.Type].CallNamedMethod(nil, recv, "repeat", []core.Value{b})
				require.NoError(t, memberErr)
				require.True(t, viaOp.Equal(viaMember), "%s vs %s", viaOp.String(), viaMember.String())
			}
		})
	}
}

// kindOfErr answers an *errs.Error's kind, "" for any other error.
// hintOfErr answers the hint of the *errs.Error under err, or "" for none.
func hintOfErr(err error) string {
	var e *errs.Error
	if errors.As(err, &e) && e.Hint != nil {
		return e.Hint()
	}
	return ""
}

func kindOfErr(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}
