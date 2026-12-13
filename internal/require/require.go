package require

import (
	"bytes"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/vm"
)

// NoError asserts err is not an error.
func NoError(t *testing.T, err error, msg ...any) {
	if err != nil {
		failExpectedActual(t, "no error", err, msg...)
	}
}

// Error asserts err is an error.
func Error(t *testing.T, err error, msg ...any) {
	if err == nil {
		failExpectedActual(t, "error", err, msg...)
	}
}

// Nil asserts v is nil.
func Nil(t *testing.T, v any, msg ...any) {
	if !isNil(v) {
		failExpectedActual(t, "nil", v, msg...)
	}
}

// True asserts v is true.
func True(t *testing.T, v bool, msg ...any) {
	if !v {
		failExpectedActual(t, "true", v, msg...)
	}
}

// False asserts vis false.
func False(t *testing.T, v bool, msg ...any) {
	if v {
		failExpectedActual(t, "false", v, msg...)
	}
}

// NotNil asserts v is not nil.
func NotNil(t *testing.T, v any, msg ...any) {
	if isNil(v) {
		failExpectedActual(t, "not nil", v, msg...)
	}
}

// IsType asserts expected and actual are of the same type.
func IsType(t *testing.T, e, a any, msg ...any) {
	switch e := e.(type) {
	case core.Value:
		if a, ok := a.(core.Value); ok {
			if a.Type == e.Type {
				return
			}
			if a.Type == value.Dict || a.Type == value.Record {
				if e.Type == value.Dict || e.Type == value.Record {
					return
				}
			}
			failExpectedActual(t, "type "+e.TypeName(), "type "+a.TypeName(), msg...)
		} else {
			failExpectedActual(t, "type "+e.TypeName(), "type "+reflect.TypeOf(a).String(), msg...)
		}

	case *core.Dict:
		if _, ok := a.(*core.Dict); ok {
			return
		}
	}

	// test other types as normal
	if reflect.TypeOf(e) != reflect.TypeOf(a) {
		failExpectedActual(t, "type "+reflect.TypeOf(e).String(), "type "+reflect.TypeOf(a).String(), msg...)
	}
}

// Equal asserts expected and actual are equal.
func Equal(t *testing.T, expected, actual any, msg ...any) {
	e := expected
	a := actual

	if isNil(e) {
		Nil(t, a, "expected nil, but got not nil")
		return
	}
	NotNil(t, a, "expected not nil, but got nil")
	IsType(t, e, a, msg...)

	switch e := e.(type) {
	case int:
		if e != a.(int) {
			failExpectedActual(t, e, a, msg...)
		}

	case int64:
		if e != a.(int64) {
			failExpectedActual(t, e, a, msg...)
		}

	case float64:
		if e != a.(float64) {
			failExpectedActual(t, e, a, msg...)
		}

	case uint8:
		if e != a.(uint8) {
			failExpectedActual(t, e, a, msg...)
		}

	case string:
		if e != a.(string) {
			failExpectedActual(t, e, a, msg...)
		}

	case []byte:
		if !bytes.Equal(e, a.([]byte)) {
			failExpectedActual(t, string(e), string(a.([]byte)), msg...)
		}

	case []string:
		if !equalStringSlice(e, a.([]string)) {
			failExpectedActual(t, e, a, msg...)
		}

	case []int:
		if !equalIntSlice(e, a.([]int)) {
			failExpectedActual(t, e, a, msg...)
		}

	case bool:
		if e != a.(bool) {
			failExpectedActual(t, e, a, msg...)
		}

	case rune:
		if e != a.(rune) {
			failExpectedActual(t, e, a, msg...)
		}

	case *compiler.Symbol:
		if !equalSymbol(e, a.(*compiler.Symbol)) {
			failExpectedActual(t, e, a, msg...)
		}

	case core.Pos:
		if e != a.(core.Pos) {
			failExpectedActual(t, e, a, msg...)
		}

	case token.Token:
		if e != a.(token.Token) {
			failExpectedActual(t, e, a, msg...)
		}

	case []core.Value:
		equalObjectSlice(t, e, a.([]core.Value), msg...)

	case *core.Array:
		equalObjectSlice(t, e.Elements, a.(*core.Array).Elements, msg...)

	case *core.Bytes:
		if !bytes.Equal(e.Elements, a.(*core.Bytes).Elements) {
			failExpectedActual(t, string(e.Elements), string(a.(*core.Bytes).Elements), msg...)
		}

	case *core.Dict:
		if a, ok := a.(*core.Dict); ok {
			equalObjectDict(t, e.Elements, a.Elements, msg...)
		}

	case *core.CompiledFunction:
		switch a := a.(type) {
		case *core.CompiledFunction:
			equalCompiledFunction(t, e, a, msg...)
			return
		case core.Value:
			if a.Type == value.CompiledFunction {
				equalCompiledFunction(t, e, (*core.CompiledFunction)(a.Ptr), msg...)
			} else {
				failExpectedActual(t, "compiled function", a.TypeName(), msg...)
			}
		default:
			failExpectedActual(t, "compiled function", reflect.TypeOf(a), msg...)
		}

	case core.Value:
		if e.Type == value.CompiledFunction {
			switch a := a.(type) {
			case *core.CompiledFunction:
				equalCompiledFunction(t, (*core.CompiledFunction)(e.Ptr), a, msg...)
			case core.Value:
				if a.Type == value.CompiledFunction {
					equalCompiledFunction(t, (*core.CompiledFunction)(e.Ptr), (*core.CompiledFunction)(a.Ptr), msg...)
				} else {
					failExpectedActual(t, "compiled function", a.TypeName(), msg...)
				}
			default:
				failExpectedActual(t, "compiled function", reflect.TypeOf(a), msg...)
			}
			return
		}
		// a function has no equality (core.Value.Equal matches any two functions): compare identity
		if core.IsFunctionValue(e) && !core.SameFunction(e, a.(core.Value)) || !e.Equal(a.(core.Value)) {
			failExpectedActual(t, e.String(), a.(core.Value).String(), msg...)
		}

	case *ast.SourceFileSet:
		equalFileSet(t, e, a.(*ast.SourceFileSet), msg...)

	case *ast.SourceFile:
		Equal(t, e.Name, a.(*ast.SourceFile).Name, msg...)
		Equal(t, e.Base, a.(*ast.SourceFile).Base, msg...)
		Equal(t, e.Size, a.(*ast.SourceFile).Size, msg...)
		True(t, equalIntSlice(e.Lines, a.(*ast.SourceFile).Lines), msg...)

	case error:
		if e != a.(error) {
			failExpectedActual(t, e, a, msg...)
		}

	case time.Time:
		if !e.Equal(a.(time.Time)) {
			failExpectedActual(t, e, a, msg...)
		}

	case core.Static:
		a, ok := a.(core.Static)
		if !ok {
			failExpectedActual(t, e, a, msg...)
		}
		equalStatic(t, e, a)

	default:
		panic(fmt.Errorf("type not_implemented: %T", e))
	}
}

// Fail marks the function as having failed but continues execution.
func Fail(t *testing.T, msg ...any) {
	t.Logf("\nError trace:\n\t%s\n%s", strings.Join(errorTrace(), "\n\t"), message(msg...))
	t.Fail()
}

func failExpectedActual(t *testing.T, expected, actual any, msg ...any) {
	var addMsg string
	if len(msg) > 0 {
		addMsg = "\nMessage:  " + message(msg...)
	}

	t.Logf("\nError trace:\n\t%s\nExpected: %v\nActual:   %v%s", strings.Join(errorTrace(), "\n\t"), expected, actual, addMsg)
	t.FailNow()
}

func message(formatArgs ...any) string {
	var format string
	var args []any
	if len(formatArgs) > 0 {
		format = formatArgs[0].(string)
	}
	if len(formatArgs) > 1 {
		args = formatArgs[1:]
	}
	return fmt.Sprintf(format, args...)
}

func equalIntSlice(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalSymbol(a, b *compiler.Symbol) bool {
	return a.Name == b.Name && a.Index == b.Index && a.Scope == b.Scope
}

func equalObjectSlice(t *testing.T, expected, actual []core.Value, msg ...any) {
	Equal(t, len(expected), len(actual), msg...)
	for i := 0; i < len(expected); i++ {
		Equal(t, expected[i], actual[i], msg...)
	}
}

func equalFileSet(t *testing.T, expected, actual *ast.SourceFileSet, msg ...any) {
	Equal(t, len(expected.Files), len(actual.Files), msg...)
	for i, f := range expected.Files {
		Equal(t, f, actual.Files[i], msg...)
	}
	Equal(t, expected.Base, actual.Base)
	Equal(t, expected.LastFile, actual.LastFile)
}

func equalObjectDict(t *testing.T, expected, actual map[string]core.Value, msg ...any) {
	Equal(t, len(expected), len(actual), msg...)
	for key, expectedVal := range expected {
		actualVal := actual[key]
		Equal(t, expectedVal, actualVal, msg...)
	}
}

func equalCompiledFunction(t *testing.T, expected, actual *core.CompiledFunction, msg ...any) {
	Equal(t, vm.MustFormatInstructions(expected.Instructions, 0), vm.MustFormatInstructions(actual.Instructions, 0), msg...)
}

func isNil(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	kind := value.Kind()
	return kind >= reflect.Chan && kind <= reflect.Slice && value.IsNil()
}

func errorTrace() []string {
	var pc uintptr
	file := ""
	line := 0
	var ok bool
	name := ""

	var callers []string
	for i := 0; ; i++ {
		pc, file, line, ok = runtime.Caller(i)
		if !ok {
			break
		}

		if file == "<autogenerated>" {
			break
		}

		f := runtime.FuncForPC(pc)
		if f == nil {
			break
		}
		name = f.Name()

		if name == "testing.tRunner" {
			break
		}

		parts := strings.Split(file, "/")
		file = parts[len(parts)-1]
		if len(parts) > 1 {
			dir := parts[len(parts)-2]
			if dir != "require" ||
				file == "mock_test.go" {
				callers = append(callers, fmt.Sprintf("%s:%d", file, line))
			}
		}

		// Drop the package
		segments := strings.Split(name, ".")
		name = segments[len(segments)-1]
		if isTest(name, "Test") ||
			isTest(name, "Benchmark") ||
			isTest(name, "Example") {
			break
		}
	}
	return callers
}

func isTest(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	if len(name) == len(prefix) { // "Test" is ok
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len(prefix):])
	return !unicode.IsLower(r)
}

func equalStatic(t *testing.T, expected, actual core.Static) {
	s := expected
	other := actual

	if len(s.Primitives) != len(other.Primitives) {
		t.Logf("Primitives length mismatch: exp=%d, act=%d", len(s.Primitives), len(other.Primitives))
		t.Fail()
	}
	for i := range s.Primitives {
		if s.Primitives[i] != other.Primitives[i] {
			t.Logf("Primitive mismatch at index %d: exp=%v, act=%v", i, s.Primitives[i], other.Primitives[i])
			t.Fail()
		}
	}

	if len(s.Decimals) != len(other.Decimals) {
		t.Logf("Decimals length mismatch: exp=%d, act=%d", len(s.Decimals), len(other.Decimals))
		t.Fail()
	}
	for i := range s.Decimals {
		if !s.Decimals[i].Equal(other.Decimals[i]) {
			t.Logf("Decimal mismatch at index %d: exp=%v, act=%v", i, s.Decimals[i], other.Decimals[i])
			t.Fail()
		}
	}

	if len(s.Strings) != len(other.Strings) {
		t.Logf("Strings length mismatch: exp=%d, act=%d", len(s.Strings), len(other.Strings))
		t.Fail()
	}
	for i := range s.Strings {
		if s.Strings[i] != other.Strings[i] {
			t.Logf("String mismatch at index %d: exp=%s, act=%s", i, s.Strings[i], other.Strings[i])
			t.Fail()
		}
	}

	if len(s.Runes) != len(other.Runes) {
		t.Logf("Runes length mismatch: exp=%d, act=%d", len(s.Runes), len(other.Runes))
		t.Fail()
	}
	for i := range s.Runes {
		if len(s.Runes[i].Elements) != len(other.Runes[i].Elements) {
			t.Logf("Runes elements length mismatch at index %d: exp=%d, act=%d", i, len(s.Runes[i].Elements), len(other.Runes[i].Elements))
			t.Fail()
		}
		for j := range s.Runes[i].Elements {
			if s.Runes[i].Elements[j] != other.Runes[i].Elements[j] {
				t.Logf("Rune element mismatch at index %d, element %d: exp=%d, act=%d", i, j, s.Runes[i].Elements[j], other.Runes[i].Elements[j])
				t.Fail()
			}
		}
	}

	if len(s.FormatSpecs) != len(other.FormatSpecs) {
		t.Logf("FormatSpecs length mismatch: exp=%d, act=%d", len(s.FormatSpecs), len(other.FormatSpecs))
		t.Fail()
	}
	for i := range s.FormatSpecs {
		if !s.FormatSpecs[i].Equal(other.FormatSpecs[i]) {
			t.Logf("FormatSpec mismatch at index %d: exp=%v, act=%v", i, s.FormatSpecs[i], other.FormatSpecs[i])
			t.Fail()
		}
	}

	if len(s.Regexes) != len(other.Regexes) {
		t.Logf("Regexes length mismatch: exp=%d, act=%d", len(s.Regexes), len(other.Regexes))
		t.Fail()
	}
	for i := range min(len(s.Regexes), len(other.Regexes)) {
		if s.Regexes[i].Source() != other.Regexes[i].Source() {
			t.Logf("Regex mismatch at index %d: exp=%q, act=%q", i, s.Regexes[i].Source(), other.Regexes[i].Source())
			t.Fail()
		}
	}

	if len(s.CompiledFunctions) != len(other.CompiledFunctions) {
		t.Logf("CompiledFunctions length mismatch: exp=%d, act=%d", len(s.CompiledFunctions), len(other.CompiledFunctions))
		t.Fail()
	}
	for i := range s.CompiledFunctions {
		equalCompiledFunction(t, &s.CompiledFunctions[i], &other.CompiledFunctions[i], fmt.Sprintf("CompiledFunction mismatch at index %d", i))
	}
}
