package compiler

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/core"
)

// literalValue answers the value a scalar literal node stands for, and false for every other node (a composite
// literal included: it is built per evaluation, never a constant). The AST keeps a literal's parsed Go data; this
// is the one place it becomes a core.Value. Text, bytes and runes answer an immutable value, as their literals are
// compile-time constants.
func literalValue(e ast.Expression) (core.Value, bool) {
	switch n := e.(type) {
	case *scalar.Undefined:
		return core.Undefined, true
	case *scalar.Bool:
		if n.Value {
			return core.True, true
		}
		return core.False, true
	case *scalar.Byte:
		return core.ByteValue(n.Value), true
	case *scalar.Rune:
		return core.RuneValue(n.Value), true
	case *scalar.Int:
		return core.IntValue(n.Value), true
	case *scalar.Float:
		return core.FloatValue(n.Value), true
	case *scalar.Decimal:
		return core.NewDecimalValue(n.Value), true
	case *scalar.Date:
		return core.DateValue(n.Value), true
	case *scalar.Time:
		return core.NewTimeValue(n.Value), true
	case *scalar.UUID:
		return core.UUIDValue(n.Value), true
	case *scalar.Regex:
		if n.Compiled != nil {
			return core.RegexValue(n.Compiled), true // compiled by the parser: shared, never compiled again
		}
		r, err := core.NewStaticRegex(n.Pattern)
		if err != nil {
			return core.Undefined, false
		}
		return core.NewStaticRegexValue(r), true
	case *scalar.Range:
		return core.NewIntRangeValue(n.Start, n.Stop, n.Step), true
	case *scalar.String:
		return core.NewStringValue(n.Value), true
	case *scalar.Bytes:
		return core.NewBytesValue(n.Value, true), true
	case *scalar.Runes:
		return core.NewRunesValue(n.Value, true), true
	}
	return core.Undefined, false
}
