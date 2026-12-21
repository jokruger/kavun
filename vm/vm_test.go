package vm_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jokruger/fin128/civil"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/mock"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

func primitive(v core.Value) core.Primitive {
	if v.Type > value.LastPrimitiveType {
		panic(fmt.Errorf("expected primitive type, got: %v", v.Type))
	}
	return core.Primitive{Type: v.Type, Data: v.Data}
}

func fspecParse(s string) (fspec.FormatSpec, error) {
	return fspec.Parse(s)
}

type srcfile struct {
	name string
	size int
}

func bytecode(instructions bc.Instructions, static core.Static) *vm.Bytecode {
	return &vm.Bytecode{
		FileSet:      ast.NewFileSet(),
		MainFunction: &core.CompiledFunction{FunctionProto: &core.FunctionProto{Instructions: instructions}},
		Static:       static,
	}
}

func concatInsts(instructions ...bc.Instruction) bc.Instructions {
	var concat bc.Instructions
	for _, i := range instructions {
		concat = append(concat, i)
	}
	return concat
}

func testBytecodeSerialization(t *testing.T, b *vm.Bytecode) {
	var buf bytes.Buffer
	err := b.Encode(&buf, nil)
	require.NoError(t, err)

	r := &vm.Bytecode{}
	err = r.Decode(bytes.NewReader(buf.Bytes()), nil)
	require.NoError(t, err)

	require.Equal(t, b.FileSet, r.FileSet)
	require.Equal(t, b.MainFunction, r.MainFunction)
	require.Equal(t, b.Static, r.Static)
}

func Test_builtinRemove(t *testing.T) {
	t.Parallel()
	builtinRemove, ok := vm.BuiltinFunctions["remove"]
	if !ok {
		t.Fatal("builtin remove not found")
	}
	if builtinRemove.Type == value.Undefined {
		t.Fatal("builtin remove not found")
	}
	type args struct {
		args []core.Value
	}
	tests := []struct {
		name      string
		args      args
		want      core.Value
		wantedErr string
		target    core.Value
	}{
		{name: "invalid-arg", args: args{[]core.Value{core.NewStringValue(""), core.NewStringValue("")}},
			wantedErr: "invalid_argument_type: (remove) argument obj expects type dict | record, got string"},

		{name: "no-args",
			wantedErr: "wrong_num_arguments: (remove) expected (dict | record obj, string key), got ()"},

		{name: "empty-args", args: args{[]core.Value{}},
			wantedErr: "wrong_num_arguments: (remove) expected (dict | record obj, string key), got ()"},

		{name: "3-args", args: args{[]core.Value{core.NewRecordValue(nil, false), core.NewStringValue(""), core.NewStringValue("")}},
			wantedErr: "wrong_num_arguments: (remove) expected (dict | record obj, string key), got (record, string, string)"},

		{name: "nil-record-no-key", args: args{[]core.Value{core.NewRecordValue(nil, false)}},
			wantedErr: "wrong_num_arguments: (remove) expected (dict | record obj, string key), got (record)"},

		{name: "record-missing-key",
			args: args{
				[]core.Value{
					core.NewRecordValue(map[string]core.Value{
						"key": core.NewStringValue("value"),
					}, false),
					core.NewStringValue("key1")}},
			want:   core.NewRecordValue(map[string]core.Value{"key": core.NewStringValue("value")}, false),
			target: core.NewRecordValue(map[string]core.Value{"key": core.NewStringValue("value")}, false),
		},

		{name: "record-emptied",
			args: args{
				[]core.Value{
					core.NewRecordValue(map[string]core.Value{
						"key": core.NewStringValue("value"),
					}, false),
					core.NewStringValue("key")}},
			want: core.NewRecordValue(map[string]core.Value{}, false),
			// delete() is pure now: the receiver (args[0]) is left untouched, unlike delete_in_place()
			target: core.NewRecordValue(map[string]core.Value{"key": core.NewStringValue("value")}, false),
		},

		{name: "record-multi-keys",
			args: args{
				[]core.Value{
					core.NewRecordValue(map[string]core.Value{
						"key1": core.NewStringValue("value1"),
						"key2": core.IntValue(10),
					}, false),
					core.NewStringValue("key1")}},
			want: core.NewRecordValue(map[string]core.Value{"key2": core.IntValue(10)}, false),
			// delete() is pure now: the receiver (args[0]) is left untouched, unlike delete_in_place()
			target: core.NewRecordValue(map[string]core.Value{"key1": core.NewStringValue("value1"), "key2": core.IntValue(10)}, false),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := builtinRemove.Call(mock.Vm, tt.args.args)
			if (err != nil) != (tt.wantedErr != "") {
				t.Errorf("builtinRemove() error = %s, wantedErr %s", err.Error(), tt.wantedErr)
				return
			}
			if tt.wantedErr != "" && (err == nil || err.Error() != tt.wantedErr) {
				t.Errorf("builtinRemove() error = %s, wantedErr %s", err.Error(), tt.wantedErr)
				return
			}
			if tt.want.TypeName() != got.TypeName() {
				t.Errorf("builtinRemove() got type %s, want type %s", got.TypeName(), tt.want.TypeName())
				return
			}
			if !tt.want.Equal(got) {
				t.Errorf("builtinRemove() got %s, want %s", got.String(), tt.want.String())
				return
			}
			if tt.wantedErr == "" && tt.target.Type != value.Undefined {
				if tt.target.TypeName() != tt.args.args[0].TypeName() {
					t.Errorf("builtinRemove() target got type %s, want type %s", tt.args.args[0].TypeName(), tt.target.TypeName())
					return
				}
				if !tt.target.Equal(tt.args.args[0]) {
					t.Errorf("builtinRemove() target got %s, want %s", tt.args.args[0].String(), tt.target.String())
				}
			}
		})
	}
}

// Test_builtinDeleteInPlace mirrors Test_builtinDelete's success cases but asserts the mutating behavior
// delete_in_place() preserves from what used to be delete()'s only behavior.
func Test_builtinRemoveInPlace(t *testing.T) {
	t.Parallel()
	builtinRemoveInPlace, ok := vm.BuiltinFunctions["remove_in_place"]
	if !ok {
		t.Fatal("builtin remove_in_place not found")
	}
	if builtinRemoveInPlace.Type == value.Undefined {
		t.Fatal("builtin remove_in_place not found")
	}
	type args struct {
		args []core.Value
	}
	tests := []struct {
		name      string
		args      args
		want      core.Value
		wantedErr string
		target    core.Value
	}{
		{name: "invalid-arg", args: args{[]core.Value{core.NewStringValue(""), core.NewStringValue("")}},
			wantedErr: "invalid_argument_type: (remove_in_place) argument obj expects type dict | record, got string"},

		{name: "no-args",
			wantedErr: "wrong_num_arguments: (remove_in_place) expected (dict | record obj, string key), got ()"},

		{name: "record-emptied",
			args: args{
				[]core.Value{
					core.NewRecordValue(map[string]core.Value{
						"key": core.NewStringValue("value"),
					}, false),
					core.NewStringValue("key")}},
			want:   core.NewRecordValue(map[string]core.Value{}, false),
			target: core.NewRecordValue(map[string]core.Value{}, false),
		},

		{name: "record-multi-keys",
			args: args{
				[]core.Value{
					core.NewRecordValue(map[string]core.Value{
						"key1": core.NewStringValue("value1"),
						"key2": core.IntValue(10),
					}, false),
					core.NewStringValue("key1")}},
			want:   core.NewRecordValue(map[string]core.Value{"key2": core.IntValue(10)}, false),
			target: core.NewRecordValue(map[string]core.Value{"key2": core.IntValue(10)}, false),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := builtinRemoveInPlace.Call(mock.Vm, tt.args.args)
			if (err != nil) != (tt.wantedErr != "") {
				t.Errorf("builtinRemoveInPlace() error = %v, wantedErr %s", err, tt.wantedErr)
				return
			}
			if tt.wantedErr != "" && (err == nil || err.Error() != tt.wantedErr) {
				t.Errorf("builtinRemoveInPlace() error = %s, wantedErr %s", err.Error(), tt.wantedErr)
				return
			}
			if tt.wantedErr != "" {
				return
			}
			if tt.want.TypeName() != got.TypeName() {
				t.Errorf("builtinRemoveInPlace() got type %s, want type %s", got.TypeName(), tt.want.TypeName())
				return
			}
			if !tt.want.Equal(got) {
				t.Errorf("builtinRemoveInPlace() got %s, want %s", got.String(), tt.want.String())
				return
			}
			if tt.target.Type != value.Undefined {
				if !tt.target.Equal(tt.args.args[0]) {
					t.Errorf("builtinRemoveInPlace() target got %s, want %s", tt.args.args[0].String(), tt.target.String())
				}
			}
		})
	}
}

func Test_builtinRange(t *testing.T) {
	t.Parallel()
	builtinRange, ok := vm.BuiltinFunctions["range"]
	if !ok {
		t.Fatal("builtin range not found")
	}
	if builtinRange.Type == value.Undefined {
		t.Fatal("builtin range not found")
	}
	tests := []struct {
		name      string
		args      []core.Value
		result    core.Value
		wantedErr string
	}{
		// range() is the type's zero form — the empty range
		{name: "no args", args: []core.Value{},
			result: core.NewArrayValue(nil, false),
		},

		// a record/dict first argument is the components form
		{name: "components missing start", args: []core.Value{core.NewRecordValue(nil, false)},
			wantedErr: "conversion: cannot convert record to range: component start is required"},

		{name: "single int arg", args: []core.Value{core.IntValue(1)},
			wantedErr: "conversion: cannot convert int to range: no conversion exists"},

		{name: "4 args", args: []core.Value{core.IntValue(0), core.IntValue(1), core.IntValue(1), core.IntValue(1)},
			wantedErr: "wrong_num_arguments: (range) expected () | (any x) | (int start, int stop, int step = 1), got (int, int, int, int)"},

		{name: "invalid start", args: []core.Value{core.NewStringValue(""), core.NewStringValue("")},
			wantedErr: "invalid_argument_type: (range) argument start expects type int, got string"},

		// start, stop and step are int parameters (core.IntArg): int, byte, bool; a float raises whatever its value
		{name: "whole float start", args: []core.Value{core.FloatValue(1.0), core.IntValue(3)},
			wantedErr: "invalid_argument_type: (range) argument start expects type int, got float"},

		{name: "int text stop", args: []core.Value{core.IntValue(0), core.NewStringValue("3")},
			wantedErr: "invalid_argument_type: (range) argument stop expects type int, got string"},

		{name: "bool stop", args: []core.Value{core.IntValue(0), core.BoolValue(true)},
			result: core.NewArrayValue([]core.Value{core.IntValue(0)}, false)},

		{name: "invalid stop", args: []core.Value{core.IntValue(0), core.NewStringValue("")},
			wantedErr: "invalid_argument_type: (range) argument stop expects type int, got string"},

		{name: "invalid step", args: []core.Value{core.IntValue(0), core.IntValue(0), core.NewStringValue("")},
			wantedErr: "invalid_argument_type: (range) argument step expects type int, got string"},

		{name: "zero step", args: []core.Value{core.IntValue(0), core.IntValue(0), core.IntValue(0)},
			wantedErr: "invalid_value: range step must be greater than 0, got 0"},

		{name: "negative step", args: []core.Value{core.IntValue(0), core.IntValue(0), core.IntValue(-2)},
			wantedErr: "invalid_value: range step must be greater than 0, got -2"},

		{name: "same bound", args: []core.Value{core.IntValue(0), core.IntValue(0)},
			result: core.NewArrayValue(nil, false),
		},

		{name: "positive range", args: []core.Value{core.IntValue(0), core.IntValue(5)},
			result: core.NewArrayValue([]core.Value{
				core.IntValue(0),
				core.IntValue(1),
				core.IntValue(2),
				core.IntValue(3),
				core.IntValue(4),
			}, false),
		},

		{name: "negative range", args: []core.Value{core.IntValue(0), core.IntValue(-5)},
			result: core.NewArrayValue([]core.Value{
				core.IntValue(0),
				core.IntValue(-1),
				core.IntValue(-2),
				core.IntValue(-3),
				core.IntValue(-4),
			}, false),
		},

		{name: "positive with step", args: []core.Value{core.IntValue(0), core.IntValue(5), core.IntValue(2)},
			result: core.NewArrayValue([]core.Value{
				core.IntValue(0),
				core.IntValue(2),
				core.IntValue(4),
			}, false),
		},

		{name: "negative with step", args: []core.Value{core.IntValue(0), core.IntValue(-10), core.IntValue(2)},
			result: core.NewArrayValue([]core.Value{
				core.IntValue(0),
				core.IntValue(-2),
				core.IntValue(-4),
				core.IntValue(-6),
				core.IntValue(-8),
			}, false),
		},

		{name: "large range", args: []core.Value{core.IntValue(-10), core.IntValue(10), core.IntValue(3)},
			result: core.NewArrayValue([]core.Value{
				core.IntValue(-10),
				core.IntValue(-7),
				core.IntValue(-4),
				core.IntValue(-1),
				core.IntValue(2),
				core.IntValue(5),
				core.IntValue(8),
			}, false),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := builtinRange.Call(mock.Vm, tt.args)
			if (err != nil) != (tt.wantedErr != "") {
				t.Errorf("builtinRange() error = %s, wantErr %s", err.Error(), tt.wantedErr)
				return
			}
			if (tt.wantedErr != "") && tt.wantedErr != err.Error() {
				t.Errorf("builtinRange() error = %s, wantedErr %s", err.Error(), tt.wantedErr)
				return
			}
			if tt.result.Type != value.Undefined {
				got, err = got.CallMember(mock.Vm, member.Unknown, "array", nil)
				if err != nil {
					t.Errorf("builtinRange() array error = %s", err.Error())
					return
				}
			}
			if tt.result.TypeName() != got.TypeName() {
				t.Errorf("builtinRange() got type %s, want type %s", got.TypeName(), tt.result.TypeName())
				return
			}
			if !tt.result.Equal(got) {
				t.Errorf("builtinRange() got %s, want %s", got.String(), tt.result.String())
				return
			}
		})
	}
}

func Test_builtinFormat(t *testing.T) {
	t.Parallel()
	builtinFormat, ok := vm.BuiltinFunctions["format"]
	if !ok {
		t.Fatal("builtin format not found")
	}
	if builtinFormat.Type == value.Undefined {
		t.Fatal("builtin format not found")
	}

	rec := func(m map[string]core.Value) core.Value { return core.NewRecordValue(m, false) }
	dict := func(m map[string]core.Value) core.Value { return core.NewDictValue(m, false) }
	arr := func(vs ...core.Value) core.Value { return core.NewArrayValue(vs, false) }
	S := core.NewStringValue
	I := core.IntValue

	tests := []struct {
		name      string
		args      []core.Value
		want      string
		wantedErr string
	}{
		{name: "no args",
			wantedErr: "wrong_num_arguments: (format) expected (any x) | (string template, array | dict | record args), got ()"},
		// format(x) renders any value — the 1-arg render form
		{name: "one arg", args: []core.Value{S("hi")}, want: "hi"},
		{name: "one arg int", args: []core.Value{I(5)}, want: "5"},
		{name: "non-string template",
			args:      []core.Value{I(1), arr()},
			wantedErr: "invalid_argument_type: (format) argument template expects type string, got int"},
		{name: "bad args type",
			args:      []core.Value{S("hi"), I(1)},
			wantedErr: "invalid_argument_type: (format) argument args expects type array | dict | record, got int"},

		{name: "empty template indexed args",
			args: []core.Value{S(""), arr()}, want: ""},
		{name: "literal only",
			args: []core.Value{S("hello"), arr()}, want: "hello"},
		{name: "escaped braces",
			args: []core.Value{S("a {{ b }} c"), arr()}, want: "a { b } c"},

		{name: "named record",
			args: []core.Value{S("hello {x} from {y}!"),
				rec(map[string]core.Value{"x": S("kavun"), "y": S("Kherson")})},
			want: "hello kavun from Kherson!"},
		{name: "named dict",
			args: []core.Value{S("hello {x}"),
				dict(map[string]core.Value{"x": S("world")})},
			want: "hello world"},

		{name: "indexed array",
			args: []core.Value{S("hello {0} from {1}!"),
				arr(S("kavun"), S("Kherson"))},
			want: "hello kavun from Kherson!"},
		{name: "indexed array reuse",
			args: []core.Value{S("{0}-{1}-{0}"),
				arr(S("a"), S("b"))},
			want: "a-b-a"},

		{name: "literal spec",
			args: []core.Value{S("{x:05d}"),
				rec(map[string]core.Value{"x": I(42)})},
			want: "00042"},
		{name: "ref spec named",
			args: []core.Value{S("{x:{fmt}}"),
				rec(map[string]core.Value{"x": I(42), "fmt": S("05d")})},
			want: "00042"},
		{name: "ref spec indexed",
			args: []core.Value{S("{0:{1}}"),
				arr(I(42), S("05d"))},
			want: "00042"},

		{name: "missing named key",
			args:      []core.Value{S("{x}"), rec(map[string]core.Value{})},
			wantedErr: "invalid_value: format: missing key \"x\""},
		{name: "missing index",
			args:      []core.Value{S("{2}"), arr(S("a"), S("b"))},
			wantedErr: "index_out_of_bounds: (format) 2 out of range [0, 2]"},
		{name: "mode mismatch named template, array args",
			args:      []core.Value{S("{x}"), arr(S("a"))},
			wantedErr: "invalid_value: (format) a named template takes args as a dict or a record, got array"},
		{name: "mode mismatch indexed template, record args",
			args:      []core.Value{S("{0}"), rec(map[string]core.Value{"0": S("a")})},
			wantedErr: "invalid_value: (format) an indexed template takes args as an array, got record"},
		{name: "ref spec wrong type",
			args:      []core.Value{S("{x:{fmt}}"), rec(map[string]core.Value{"x": I(1), "fmt": I(2)})},
			wantedErr: "invalid_value: (format) argument args.fmt expects type string, got int"},
		{name: "ref spec parse error",
			args:      []core.Value{S("{x:{fmt}}"), rec(map[string]core.Value{"x": I(1), "fmt": S("zzz")})},
			wantedErr: "unsupported_format_spec: (format) trailing characters \"zz\" in \"zzz\""},
		{name: "template parse error",
			args:      []core.Value{S("{0} {x}"), arr(S("a"))},
			wantedErr: "unsupported_format_spec: (format) cannot mix named and indexed placeholders at offset 4"},
		{name: "bare close brace",
			args:      []core.Value{S("a }"), arr()},
			wantedErr: "unsupported_format_spec: (format) unmatched '}' at offset 2"},
	}

	// the template parser's advice is the error's hint, apart from the message
	_, err := builtinFormat.Call(mock.Vm, []core.Value{S("a }"), arr()})
	if e := errs.AsError(err); e == nil || e.Hint == nil || e.Hint() != "write '}}' for a literal '}'" {
		t.Fatalf("bare close brace: want the hint, got %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := builtinFormat.Call(mock.Vm, tt.args)
			if tt.wantedErr != "" {
				if err == nil || err.Error() != tt.wantedErr {
					t.Fatalf("expected error %q, got err=%v val=%v", tt.wantedErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			s, ok := got.AsString()
			if !ok {
				t.Fatalf("expected string result, got %s", got.TypeName())
			}
			if s != tt.want {
				t.Fatalf("got %q, want %q", s, tt.want)
			}
		})
	}
}

// The envelope: "KVN", a length-prefixed tag, four versions, the gob stream. Decode refuses a foreign or truncated
// stream (ErrNotBytecode) and the pre-envelope format (ErrIncompatible, "recompile").
// TestRetiredBuiltinSlots pins the frozen builtin slot table: a retired slot stays empty (no builtin takes it again,
// none answers its old name), so bytecode of an earlier major can never call another function through it.
func TestRetiredBuiltinSlots(t *testing.T) {
	t.Parallel()
	retired := vm.RetiredBuiltinSlots()
	require.True(t, len(retired) == 19, "the type-test builtins: %d", len(retired))
	for slot, name := range retired {
		require.True(t, core.BuiltinFunctions[core.GlobalSlotBase+slot] == nil, "slot %d (%s) is taken again", slot, name)
		_, ok := vm.BuiltinFunctions[name]
		require.False(t, ok, "%s is a builtin again", name)
		if int(slot) < len(vm.BuiltinFunctionNames) {
			require.Equal(t, "", vm.BuiltinFunctionNames[slot])
		}
	}
	// the names list is by slot: every builtin's name sits at its own slot
	for i, name := range vm.BuiltinFunctionNames {
		if name != "" {
			require.Equal(t, core.BuiltinFunctionValue(uint64(core.GlobalSlotBase+i)), vm.BuiltinFunctions[name])
		}
	}
}

func TestBytecodeEnvelope(t *testing.T) {
	t.Parallel()
	encoded := encodeBytecode(t, nil)
	require.Equal(t, "KVN", string(encoded[:3]))
	require.Equal(t, 0, int(binary.LittleEndian.Uint16(encoded[3:]))) // unsigned: no tag
	coreV, host := envelopeVersions(encoded)
	require.Equal(t, vm.CoreVersion().String(), coreV.String())
	require.Equal(t, "0.0", host.String())

	for _, tc := range []struct {
		name string
		data []byte
		want error
		text string
	}{
		{"empty", nil, vm.ErrNotBytecode, "missing header"},
		{"foreign", append([]byte("XYZ"), encoded[3:]...), vm.ErrNotBytecode, "missing header"},
		{"magic only", encoded[:3], vm.ErrNotBytecode, "truncated header"},
		{"no versions", encoded[:9], vm.ErrNotBytecode, "truncated header"},
		{"tag too long", append([]byte("KVN\xff\x7f"), encoded[5:]...), vm.ErrNotBytecode, "tag length 32767"},
		{"legacy format", append([]byte("KVN002"), encoded[5:]...), vm.ErrIncompatible, "format KVN002 predates versioned bytecode; recompile from source"},
		{"corrupt payload", encoded[:len(encoded)-4], vm.ErrNotBytecode, ""},
	} {
		err := decodeBytecode(tc.data, nil)
		require.True(t, errors.Is(err, tc.want), "%s: %v", tc.name, err)
		require.True(t, strings.Contains(err.Error(), tc.text), "%s: %v", tc.name, err)
	}
}

// Core and host versions: accepted iff the major is equal and the file's minor is not above the engine's; a host
// version 0.0 (no extensions) is accepted by every application.
func TestBytecodeVersions(t *testing.T) {
	// not parallel: sets the host version, so it resets the registries (registry.Reset)
	registry.Reset()
	t.Cleanup(registry.Reset)
	core0 := vm.CoreVersion()
	withVersions := func(coreV, host core.Version) []byte {
		data := encodeBytecode(t, nil)
		for i, n := range []uint16{coreV.Major, coreV.Minor, host.Major, host.Minor} {
			binary.LittleEndian.PutUint16(data[5+2*i:], n)
		}
		return data
	}

	require.NoError(t, decodeBytecode(withVersions(core0, core.Version{}), nil))
	err := decodeBytecode(withVersions(core.Version{Major: core0.Major + 1}, core.Version{}), nil)
	require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)
	require.Equal(t, fmt.Sprintf("incompatible bytecode: core version %d.0 (this engine: %s); recompile from source", core0.Major+1, core0), err.Error())
	err = decodeBytecode(withVersions(core.Version{Major: core0.Major, Minor: core0.Minor + 1}, core.Version{}), nil)
	require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)
	// a file of an earlier major — 17.x, whose enum pool entries carried no element names, value type or values,
	// 16.x, whose source modules ran their body at every import, kept their state and
	// reached the world while initialising, 15.x, 14.x, whose fin module took its timing, banding rule and day-count convention as
	// text (and answered fin.conventions), 13.x, whose date and time members answered months and weekdays as ints (and
	// week_day, fin.per_year), 12.x, whose rounding modes were strings and whose enum pool entries carried no
	// registered enum by reference, 11.x, whose fin module still answered its type tests (fin.is_dated_rates, …),
	// 10.x, whose builtin slots still held the type-test builtins (is_int, …), 8.x,
	// before the regex type and static kind, 7.x, before the binding-check field, 6.x, before the parameter-check
	// field, 5.x, whose compiled function names one result by its slot, and 4.x, before the optional-parameter field
	// — is refused
	for _, old := range []core.Version{{Major: 17}, {Major: 16, Minor: 1}, {Major: 16}, {Major: 15}, {Major: 14}, {Major: 13}, {Major: 12}, {Major: 11}, {Major: 10}, {Major: 9}, {Major: 8}, {Major: 7}, {Major: 6, Minor: 1}, {Major: 6}, {Major: 5}, {Major: 4, Minor: 5}, {Major: 4}} {
		err = decodeBytecode(withVersions(old, core.Version{}), nil)
		require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)
		require.Equal(t, "incompatible bytecode: core version "+old.String()+" (this engine: 18.0); recompile from source", err.Error())
	}
	// Inspect reports what Decode refuses
	info, err := vm.Inspect(bytes.NewReader(withVersions(core.Version{Major: core0.Major + 1}, core.Version{Major: 5, Minor: 1})), nil)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%d.0", core0.Major+1), info.Core.String())
	require.Equal(t, "5.1", info.Host.String())
	require.True(t, !info.Signed && info.Verify == nil && info.PayloadErr == nil && info.Bytecode != nil)

	registry.Reset() // the decodes sealed the registries: the host version is set as if first in the process
	core.SetHostVersion(3, 2)
	require.NoError(t, decodeBytecode(withVersions(core0, core.Version{}), nil)) // 0.0: readable everywhere
	require.NoError(t, decodeBytecode(withVersions(core0, core.Version{Major: 3}), nil))
	require.NoError(t, decodeBytecode(withVersions(core0, core.Version{Major: 3, Minor: 2}), nil))
	for _, host := range []core.Version{{Major: 3, Minor: 3}, {Major: 2, Minor: 2}, {Major: 4}} {
		err := decodeBytecode(withVersions(core0, host), nil)
		require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)
		require.Equal(t, "incompatible bytecode: host version "+host.String()+" (this application: 3.2); recompile from source", err.Error())
	}
	// back to no host version
	registry.Reset()
	err = decodeBytecode(withVersions(core0, core.Version{Major: 3}), nil) // produced with extensions, read without
	require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)

	// the host version written is this process's
	registry.Reset()
	core.SetHostVersion(7, 1)
	data := encodeBytecode(t, nil)
	_, host := envelopeVersions(data)
	require.Equal(t, "7.1", host.String())
}

// With embedder types or modules registered, encoding and decoding need a host version.
func TestBytecodeHostVersionRequired(t *testing.T) {
	// not parallel: registers a module and sets the host version, so it resets the registries (registry.Reset)
	registry.Reset()
	t.Cleanup(registry.Reset)
	data := encodeBytecode(t, nil)
	require.True(t, !core.HasExtensions())
	register := func() { require.NoError(t, core.NewModule(250, "host_version_probe", true).Register()) }
	register()
	require.True(t, core.HasExtensions())

	err := bytecode(concatInsts(), core.Static{}).Encode(&bytes.Buffer{}, nil)
	require.True(t, errors.Is(err, vm.ErrHostVersionUnset), "%v", err)
	require.Equal(t, "host version unset: embedder types, modules or enums are registered; call core.SetHostVersion", err.Error())
	err = decodeBytecode(data, nil)
	require.True(t, errors.Is(err, vm.ErrHostVersionUnset), "%v", err)

	registry.Reset() // the decode sealed the registries: register again, now with a host version
	register()
	core.SetHostVersion(1, 0)
	require.NoError(t, decodeBytecode(data, nil))
	require.NoError(t, decodeBytecode(encodeBytecode(t, nil), nil))
}

// A signer tags the signed region; Decode with a signer refuses an unsigned, tampered or foreign-key blob, and
// Decode without one ignores the tag.
func TestBytecodeSigner(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{7}, vm.MinHMACKeyLen)
	signer := vm.HMACSigner(key)
	signed := encodeBytecode(t, signer)
	tagLen := int(binary.LittleEndian.Uint16(signed[3:]))
	require.Equal(t, 32, tagLen)

	require.NoError(t, decodeBytecode(signed, signer))
	require.NoError(t, decodeBytecode(signed, nil)) // no key configured: trusted as given

	err := decodeBytecode(encodeBytecode(t, nil), signer)
	require.True(t, errors.Is(err, vm.ErrUntrusted), "%v", err)
	require.Equal(t, "untrusted bytecode: unsigned, and this application requires a signature", err.Error())

	other := vm.HMACSigner(bytes.Repeat([]byte{8}, vm.MinHMACKeyLen))
	err = decodeBytecode(signed, other)
	require.True(t, errors.Is(err, vm.ErrUntrusted), "%v", err)
	require.Equal(t, "untrusted bytecode: signature does not verify: HMAC mismatch", err.Error())

	// every byte after the tag is covered: a version, the payload
	for _, at := range []int{5 + tagLen, 5 + tagLen + 6, len(signed) - 1} {
		tampered := append([]byte{}, signed...)
		tampered[at] ^= 1
		err := decodeBytecode(tampered, signer)
		require.True(t, errors.Is(err, vm.ErrUntrusted), "byte %d: %v", at, err)
	}
	// ... and so is the tag itself
	tampered := append([]byte{}, signed...)
	tampered[5] ^= 1
	require.True(t, errors.Is(decodeBytecode(tampered, signer), vm.ErrUntrusted))

	// trust is checked before compatibility: a forged version is a trust failure
	forged := append([]byte{}, signed...)
	binary.LittleEndian.PutUint16(forged[5+tagLen:], 99)
	require.True(t, errors.Is(decodeBytecode(forged, signer), vm.ErrUntrusted))
	require.True(t, errors.Is(decodeBytecode(forged, nil), vm.ErrIncompatible))

	// a short key refuses to sign and to verify
	short := vm.HMACSigner(key[:vm.MinHMACKeyLen-1])
	err = bytecode(concatInsts(), core.Static{}).Encode(&bytes.Buffer{}, short)
	require.Error(t, err)
	require.Equal(t, "failed to sign bytecode: HMAC key too short: 31 bytes (min: 32)", err.Error())
	require.True(t, errors.Is(decodeBytecode(signed, short), vm.ErrUntrusted))
}

func encodeBytecode(t *testing.T, signer vm.Signer) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, bytecode(concatInsts(), core.Static{Strings: []string{"abc"}}).Encode(&buf, signer))
	return buf.Bytes()
}

// envelopeVersions reads the core and host versions of an unsigned envelope.
func envelopeVersions(data []byte) (coreV, host core.Version) {
	u := func(i int) uint16 { return binary.LittleEndian.Uint16(data[i:]) }
	return core.Version{Major: u(5), Minor: u(7)}, core.Version{Major: u(9), Minor: u(11)}
}

func decodeBytecode(data []byte, signer vm.Signer) error {
	return (&vm.Bytecode{}).Decode(bytes.NewReader(data), signer)
}

// The canonical edges of the static primitives round-trip.
func TestBytecodePrimitiveEdges(t *testing.T) {
	t.Parallel()
	first, _ := civil.New(civil.MinYear, civil.January, 1)
	last, _ := civil.New(civil.MaxYear, civil.December, 31)
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{Primitives: []core.Primitive{
		primitive(core.RuneValue(0x10FFFF)),
		primitive(core.RuneValue(0xDCFF)), // an octet escape is a rune
		primitive(core.ByteValue(0xFF)),
		primitive(core.FloatValue(math.NaN())),
		primitive(core.DateValue(first)), // before the epoch: a negative day count
		primitive(core.DateValue(last)),
	}}))
}

func TestBytecodeEmpty(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{}))
}

func TestBytecodeConstUndefined(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Primitives: []core.Primitive{primitive(core.Undefined)},
	}))
}

func TestBytecodeConstBool(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Primitives: []core.Primitive{
			primitive(core.True),
			primitive(core.False),
		},
	}))
}

func TestBytecodeConstChar(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Primitives: []core.Primitive{
			primitive(core.RuneValue('a')),
			primitive(core.RuneValue('b')),
			primitive(core.RuneValue('c')),
		},
	}))
}

func TestBytecodeConstInt(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Primitives: []core.Primitive{
			primitive(core.IntValue(1)),
			primitive(core.IntValue(2)),
			primitive(core.IntValue(3)),
			primitive(core.IntValue(1234567890)),
		},
	}))
}

func TestBytecodeConstFloat(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Primitives: []core.Primitive{
			primitive(core.FloatValue(0.123)),
			primitive(core.FloatValue(123456.789)),
		},
	}))
}

func TestBytecodeConstString(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Strings: []string{"", "foo", "foo bar"},
	}))
}

func TestBytecodeConstFormatSpec(t *testing.T) {
	t.Parallel()
	mk := func(text string) core.FormatSpec {
		spec, err := fspecParse(text)
		require.NoError(t, err)
		var sv core.FormatSpec
		sv.Set(spec, text)
		return sv
	}
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		FormatSpecs: []core.FormatSpec{
			mk(""),
			mk("d"),
			mk(".2f"),
			mk(">5"),
			mk("0,d"),
		},
	}))
}

// A regex static entry travels as its source and is compiled again on decode; a source that no longer compiles is
// refused as not bytecode.
func TestBytecodeConstRegex(t *testing.T) {
	t.Parallel()
	mk := func(src string) *core.Regex {
		r, err := core.NewStaticRegex(src)
		require.NoError(t, err)
		return r
	}
	b := bytecode(concatInsts(), core.Static{Regexes: []*core.Regex{mk(""), mk("a+"), mk(`(?i)x(?P<y>\d+)`), mk(`say \"hi\"`)}})
	testBytecodeSerialization(t, b)

	var buf bytes.Buffer
	require.NoError(t, bytecode(concatInsts(), core.Static{Regexes: []*core.Regex{mk("(zz)")}}).Encode(&buf, nil))
	data := buf.Bytes()
	i := bytes.Index(data, []byte("(zz)"))
	require.True(t, i >= 0 && bytes.Count(data, []byte("(zz)")) == 1, "source not found once in the stream")
	tampered := slices.Clone(data)
	tampered[i+3] = '(' // "(zz(": does not compile
	err := decodeBytecode(tampered, nil)
	require.True(t, errors.Is(err, vm.ErrNotBytecode), "%v", err)
	require.True(t, strings.Contains(err.Error(), "regex:"), "%v", err)
}

func runVM(t *testing.T, instructions bc.Instructions, st core.Static) []core.Value {
	t.Helper()
	m := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	globals := make([]core.Value, vm.GlobalsSize)
	m.Reset(bytecode(instructions, st), globals)
	require.NoError(t, m.Run())
	return globals
}

func TestVM_PushOpcodes(t *testing.T) {
	t.Parallel()
	globals := runVM(t, concatInsts(
		compiler.NewPushBool(true),
		compiler.NewStoreGlobal(0),
		compiler.NewPushBool(false),
		compiler.NewStoreGlobal(1),
		compiler.NewPushByte(255),
		compiler.NewStoreGlobal(2),
		compiler.NewPushRune('A'),
		compiler.NewStoreGlobal(3),
		compiler.NewPushInt(-1),
		compiler.NewStoreGlobal(4),
		compiler.NewPushInt(math.MinInt32),
		compiler.NewStoreGlobal(5),
		compiler.NewSuspend(),
	), core.Static{})

	require.Equal(t, core.BoolValue(true), globals[0])
	require.Equal(t, core.BoolValue(false), globals[1])
	require.Equal(t, core.ByteValue(255), globals[2])
	require.Equal(t, core.RuneValue('A'), globals[3])
	require.Equal(t, core.IntValue(-1), globals[4])
	require.Equal(t, core.IntValue(math.MinInt32), globals[5])
}

func TestVM_JumpUsesInstructionIndex(t *testing.T) {
	t.Parallel()
	globals := runVM(t, concatInsts(
		compiler.NewPushInt(1),
		compiler.NewStoreGlobal(0),
		compiler.NewJump(5),
		compiler.NewPushInt(2),
		compiler.NewStoreGlobal(0),
		compiler.NewPushInt(3),
		compiler.NewStoreGlobal(0),
		compiler.NewSuspend(),
	), core.Static{})

	require.Equal(t, core.IntValue(3), globals[0])
}

// JumpDefined pops the tested value; on a value that is not undefined it pops Op1 more and jumps, on undefined it
// falls through. The read flags: ReadSoft answers a miss with undefined, ReadKeep leaves the operands below.
func TestVM_JumpDefinedAndReadFlags(t *testing.T) {
	t.Parallel()
	globals := runVM(t, concatInsts(
		compiler.NewPushInt(7),                                // 0: left below by the taken branch's drop
		compiler.NewPushInt(8),                                // 1
		compiler.NewPushInt(9),                                // 2: tested, defined
		compiler.NewJumpDefined(1, 6),                         // 3: pops 9 and 8, jumps
		compiler.NewPushInt(-1),                               // 4
		compiler.NewStoreGlobal(0),                            // 5
		compiler.NewStoreGlobal(1),                            // 6: 7
		compiler.NewPushUndefined(),                           // 7
		compiler.NewJumpDefined(0, 11),                        // 8: pops undefined, falls through
		compiler.NewPushInt(5),                                // 9
		compiler.NewStoreGlobal(2),                            // 10
		compiler.NewPushInt(1),                                // 11
		compiler.NewMakeArray(1),                              // 12: [1]
		compiler.NewPushInt(4),                                // 13
		compiler.NewAccessIndexFlags(bc.ReadSoft|bc.ReadKeep), // 14: [1], 4, undefined
		compiler.NewStoreGlobal(3),                            // 15: undefined
		compiler.NewStoreGlobal(4),                            // 16: 4
		compiler.NewStoreGlobal(5),                            // 17: [1]
		compiler.NewSuspend(),
	), core.Static{})

	require.True(t, globals[0].Type == value.Undefined, "the taken branch skipped the store")
	require.Equal(t, core.IntValue(7), globals[1])
	require.Equal(t, core.IntValue(5), globals[2])
	require.True(t, globals[3].Type == value.Undefined, "a soft miss answers undefined")
	require.Equal(t, core.IntValue(4), globals[4])
	require.Equal(t, value.Array, globals[5].Type)
}

// JumpDefined with JumpKeep (a ?? b): a value that is not undefined stays on the stack and the jump is taken; an
// undefined one is popped and the code after the jump runs in its place.
func TestVM_JumpDefinedKeep(t *testing.T) {
	t.Parallel()
	globals := runVM(t, concatInsts(
		compiler.NewPushInt(7),         // 0: below the tested value, untouched
		compiler.NewPushInt(9),         // 1: tested, defined
		compiler.NewJumpDefinedKeep(4), // 2: keeps 9, jumps
		compiler.NewPushInt(-1),        // 3
		compiler.NewStoreGlobal(0),     // 4: 9
		compiler.NewStoreGlobal(1),     // 5: 7
		compiler.NewPushUndefined(),    // 6: tested, undefined
		compiler.NewJumpDefinedKeep(9), // 7: pops undefined, falls through
		compiler.NewPushInt(5),         // 8: in its place
		compiler.NewStoreGlobal(2),     // 9: 5
		compiler.NewSuspend(),
	), core.Static{})

	require.Equal(t, core.IntValue(9), globals[0])
	require.Equal(t, core.IntValue(7), globals[1])
	require.Equal(t, core.IntValue(5), globals[2])
}

// AccessIndexN pops the receiver and its N items and pushes one array: Op3 the inline soft mask, or with
// KeyMaskStatic the static bytes index of it. AccessPropertyN replaces the receiver with the array of its names'
// selector reads. A single AccessIndex whose key is a list reads the list's keys, ReadSoft making them all soft.
func TestVM_MultiReads(t *testing.T) {
	t.Parallel()
	// arr prefixes a read with the array [10, 20]
	arr := func(ins ...bc.Instruction) bc.Instructions {
		return append(concatInsts(compiler.NewPushInt(10), compiler.NewPushInt(20), compiler.NewMakeArray(2)), ins...)
	}
	var ins bc.Instructions
	for _, part := range []bc.Instructions{
		arr(compiler.NewPushInt(1), compiler.NewPushInt(5), compiler.NewPushInt(0),
			compiler.NewAccessIndexN(3, 0b010, false), compiler.NewStoreGlobal(0)), // [20, undefined, 10]
		arr(compiler.NewPushInt(5), compiler.NewPushInt(1),
			compiler.NewAccessIndexN(2, 0, true), compiler.NewStoreGlobal(1)), // the mask 0b01 from the static pool
		arr(compiler.NewPushInt(1), compiler.NewPushInt(0), compiler.NewMakeArray(2),
			compiler.NewAccessIndex(), compiler.NewStoreGlobal(2)), // a list in the single slot: [20, 10]
		arr(compiler.NewPushInt(7), compiler.NewMakeArray(1),
			compiler.NewAccessIndexFlags(bc.ReadSoft), compiler.NewStoreGlobal(3)), // soft list: [undefined]
		arr(compiler.NewAccessPropertyN(0), compiler.NewStoreGlobal(4)), // [<len>, undefined]
		{compiler.NewSuspend()},
	} {
		ins = append(ins, part...)
	}
	globals := runVM(t, ins, core.Static{
		Bytes:   []core.Bytes{{Elements: []byte{0b01}}},
		Unpacks: [][]core.UnpackTarget{{{Name: "len"}, {Name: "zz", Soft: true}}},
	})
	require.Equal(t, "[20, undefined, 10]", globals[0].String())
	require.Equal(t, "[undefined, 20]", globals[1].String())
	require.Equal(t, "[20, 10]", globals[2].String())
	require.Equal(t, "[undefined]", globals[3].String())
	require.Equal(t, "[<bound-member:array.len/0>, undefined]", globals[4].String())

	// a strict miss raises the single read's error
	m := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	m.Reset(bytecode(arr(compiler.NewPushInt(0), compiler.NewPushInt(5),
		compiler.NewAccessIndexN(2, 0b01, false), compiler.NewPop(), compiler.NewSuspend()), core.Static{}), make([]core.Value, vm.GlobalsSize))
	err := m.Run()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "index_out_of_bounds: (index access) 5 out of range [0, 2]"), err.Error())
}

// With KeyGather, AccessIndexN is the subset access: the parts rebuilt in the receiver's type, a soft miss left out;
// a receiver without a subset raises not_accessible. Under ReadKeep (the read of x[k] ?= y) a list key reads as
// absent, so the conditional write (one key) raises its key error.
func TestVM_SubsetReads(t *testing.T) {
	t.Parallel()
	arr := func(ins ...bc.Instruction) bc.Instructions {
		return append(concatInsts(compiler.NewPushInt(10), compiler.NewPushInt(20), compiler.NewMakeArray(2)), ins...)
	}
	var ins bc.Instructions
	for _, part := range []bc.Instructions{
		arr(compiler.NewPushInt(1), compiler.NewPushInt(5), compiler.NewPushInt(0),
			compiler.NewAccessSubsetN(3, 0b010, false), compiler.NewStoreGlobal(0)), // [20, 10]
		arr(compiler.NewPushInt(5), compiler.NewPushInt(1),
			compiler.NewAccessSubsetN(2, 0, true), compiler.NewStoreGlobal(1)), // the mask 0b01 from the static pool: [20]
		{compiler.NewPushUndefined(), compiler.NewLoadStaticString(0), compiler.NewAccessSubsetN(1, 0b1, false),
			compiler.NewStoreGlobal(2)}, // undefined
		arr(compiler.NewPushInt(0), compiler.NewMakeArray(1), compiler.NewAccessIndexFlags(bc.ReadSoft|bc.ReadKeep),
			compiler.NewStoreGlobal(3), compiler.NewPop(), compiler.NewPop()), // a list under ReadKeep: absent
		{compiler.NewSuspend()},
	} {
		ins = append(ins, part...)
	}
	globals := runVM(t, ins, core.Static{
		Bytes:   []core.Bytes{{Elements: []byte{0b01}}},
		Strings: []string{"x"},
	})
	require.Equal(t, "[20, 10]", globals[0].String())
	require.Equal(t, "[20]", globals[1].String())
	require.True(t, globals[2].Type == value.Undefined, "every key soft on undefined: undefined")
	require.True(t, globals[3].Type == value.Undefined, "a list under ReadKeep reads as absent")

	// a receiver without parts raises as its single read does
	m := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	m.Reset(bytecode(concatInsts(compiler.NewPushInt(5), compiler.NewPushInt(0),
		compiler.NewAccessSubsetN(1, 0, false), compiler.NewPop(), compiler.NewSuspend()),
		core.Static{}), make([]core.Value, vm.GlobalsSize))
	err := m.Run()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "not_accessible: type int does not support indexing"), err.Error())
}

// AssignIndexN pops the value, the receiver and its N items and writes the value's positions into the parts;
// AssignPropertyN pops the value and the receiver and writes by name. A plain AssignIndex whose key is a list is the
// multi-write of its keys; with WriteOneKey (a compound write) or WriteValueOnTop (a conditional one) the list is one
// key and raises. A failing multi-write writes nothing and leaves the stack below it as it was.
func TestVM_MultiWrites(t *testing.T) {
	t.Parallel()
	// arr pushes the array [10, 20] and stores it in global 0, then loads it again
	arr := concatInsts(compiler.NewPushInt(10), compiler.NewPushInt(20), compiler.NewMakeArray(2), compiler.NewStoreGlobal(0))
	pair := func(x, y int32) bc.Instructions {
		return concatInsts(compiler.NewPushInt(x), compiler.NewPushInt(y), compiler.NewMakeArray(2))
	}
	var ins bc.Instructions
	for _, part := range []bc.Instructions{
		arr,
		{compiler.NewPushInt(7)}, // below the writes: untouched
		pair(1, 2), {compiler.NewLoadGlobal(0), compiler.NewPushInt(1), compiler.NewPushInt(0), compiler.NewAssignIndexN(2)},
		pair(5, 6), {compiler.NewLoadGlobal(0)}, pair(0, 1), {compiler.NewAssignIndex()}, // a list key: [5, 6]
		{compiler.NewMakeRecord(0), compiler.NewStoreGlobal(1)},
		pair(3, 4), {compiler.NewLoadGlobal(1), compiler.NewAssignPropertyN(0)},
		{compiler.NewStoreGlobal(2), compiler.NewSuspend()},
	} {
		ins = append(ins, part...)
	}
	globals := runVM(t, ins, core.Static{Unpacks: [][]core.UnpackTarget{{{Name: "x"}, {Name: "y"}}}})
	require.Equal(t, "[5, 6]", globals[0].String())
	require.Equal(t, `{"x": 3, "y": 4}`, globals[1].String())
	require.Equal(t, core.IntValue(7), globals[2])

	// a failing multi-write raises and writes nothing; a compound or conditional write takes one key
	for _, tc := range []struct {
		ins  bc.Instructions
		want string
	}{
		{slices.Concat(pair(1, 2), concatInsts(compiler.NewLoadGlobal(0), compiler.NewPushInt(0), compiler.NewPushInt(5), compiler.NewAssignIndexN(2))),
			"index_out_of_bounds: (index assign) 5 out of range [0, 2]"},
		{slices.Concat(pair(1, 2), concatInsts(compiler.NewLoadGlobal(0), compiler.NewPushInt(0), compiler.NewAssignIndexN(1))),
			"unpack_count: (multi-write) expected 1 value, got array of length 2"},
		{slices.Concat(concatInsts(compiler.NewPushInt(1), compiler.NewLoadGlobal(0)), pair(0, 1), concatInsts(compiler.NewAssignIndexFlags(bc.WriteOneKey))),
			"invalid_index_type: (index assign) expected int, got array"},
		{slices.Concat(concatInsts(compiler.NewLoadGlobal(0)), pair(0, 1), concatInsts(compiler.NewPushInt(1), compiler.NewAssignIndexFlags(bc.WriteValueOnTop))),
			"invalid_index_type: (index assign) expected int, got array"},
	} {
		globals := make([]core.Value, vm.GlobalsSize)
		m := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
		m.Reset(bytecode(slices.Concat(arr, tc.ins, concatInsts(compiler.NewSuspend())), core.Static{}), globals)
		err := m.Run()
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), tc.want), err.Error())
		require.Equal(t, "[10, 20]", globals[0].String(), tc.want)
	}
}

// The Unpack static pool kind round-trips through the bytecode codec.
func TestBytecodeUnpackTargets(t *testing.T) {
	t.Parallel()
	testBytecodeSerialization(t, bytecode(concatInsts(), core.Static{
		Unpacks: [][]core.UnpackTarget{
			{{Name: "a"}, {}, {Name: "b", Soft: true}},
			{{Name: "c", Soft: true}, {Kind: core.UnpackRest}},
		},
	}))
}

// Unpack pops the value and pushes one part per named target, the first target's part on top; a list of more
// targets than the VM's inline buffer holds takes the same path.
func TestVM_Unpack(t *testing.T) {
	t.Parallel()
	targets := []core.UnpackTarget{{Name: "a"}, {}, {Name: "b"}, {Name: "c", Kind: core.UnpackRest}}
	globals := runVM(t, concatInsts(
		compiler.NewPushInt(7), // below the unpack: untouched
		compiler.NewPushInt(1),
		compiler.NewPushInt(2),
		compiler.NewPushInt(3),
		compiler.NewPushInt(4),
		compiler.NewPushInt(5),
		compiler.NewMakeArray(5), // [1, 2, 3, 4, 5]
		compiler.NewUnpack(3, 0),
		compiler.NewStoreGlobal(0), // a
		compiler.NewStoreGlobal(1), // b
		compiler.NewStoreGlobal(2), // c
		compiler.NewStoreGlobal(3), // 7
		compiler.NewSuspend(),
	), core.Static{Unpacks: [][]core.UnpackTarget{targets}})
	require.Equal(t, core.IntValue(1), globals[0])
	require.Equal(t, core.IntValue(3), globals[1])
	require.Equal(t, "[4, 5]", globals[2].String())
	require.Equal(t, core.IntValue(7), globals[3])

	const n = 40
	var many []core.UnpackTarget
	insts := concatInsts()
	for i := range n {
		many = append(many, core.UnpackTarget{Name: fmt.Sprintf("v%d", i)})
		insts = append(insts, compiler.NewPushInt(int32(i)))
	}
	insts = append(insts, compiler.NewMakeArray(n), compiler.NewUnpack(n, 0))
	for i := range n {
		insts = append(insts, compiler.NewStoreGlobal(i))
	}
	insts = append(insts, compiler.NewSuspend())
	globals = runVM(t, insts, core.Static{Unpacks: [][]core.UnpackTarget{many}})
	for i := range n {
		require.Equal(t, core.IntValue(int64(i)), globals[i])
	}
}

// scriptValues compiles src with names declared, runs it on a fresh VM and answers that VM with the named globals, so a test can call
// the script's functions from the host the way a callback member does.
func scriptValues(t *testing.T, src string, names ...string) (*vm.VM, map[string]core.Value) {
	t.Helper()
	c, err := kavun.NewScript([]byte(src), names...).Compile()
	require.NoError(t, err)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	require.NoError(t, c.Run(machine))
	values := make(map[string]core.Value, len(names))
	for _, name := range names {
		v, err := c.Get(name)
		require.NoError(t, err)
		values[name] = v
	}
	return machine, values
}

func TestVM_HostCall(t *testing.T) {
	t.Parallel()
	machine, fns := scriptValues(t, `
add = func(a, b) { return a + b }
rest = func(a, ...r) { return [a, r] }
bound = "ab".has_prefix
member = func(b) { return [].get(b) }
seed := 3
global = func() { return seed }
`, "add", "rest", "bound", "member", "global")

	t.Run("fixed arity", func(t *testing.T) {
		res, err := machine.Call(fns["add"], []core.Value{core.IntValue(2), core.IntValue(3)})
		require.NoError(t, err)
		require.Equal(t, core.IntValue(5), res)
	})

	t.Run("variadic", func(t *testing.T) {
		res, err := machine.Call(fns["rest"], []core.Value{core.IntValue(1), core.IntValue(2), core.IntValue(3)})
		require.NoError(t, err)
		require.Equal(t, `[1, [2, 3]]`, res.String())

		res, err = machine.Call(fns["rest"], []core.Value{core.IntValue(1)})
		require.NoError(t, err)
		require.Equal(t, `[1, []]`, res.String())

		_, err = machine.Call(fns["rest"], nil)
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "wrong_num_arguments"), "got %v", err)
	})

	t.Run("wrong arity", func(t *testing.T) {
		_, err := machine.Call(fns["add"], []core.Value{core.IntValue(1)})
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "wrong_num_arguments"), "got %v", err)
	})

	t.Run("bound member is not a compiled function", func(t *testing.T) {
		_, err := machine.Call(fns["bound"], []core.Value{core.NewStringValue("a")})
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "compiled function"), "got %v", err)
	})

	// a script function runs against the bytecode the VM holds (its static pool and globals): a VM holding none —
	// never Reset, or Cleared since — refuses the call with a host error, whatever the function reads
	t.Run("on a VM holding no bytecode", func(t *testing.T) {
		requireNoBytecode := func(err error) {
			t.Helper()
			var e *errs.Error
			require.True(t, errors.As(err, &e), "got %v", err)
			require.Equal(t, errs.KindHost, e.Kind)
			require.True(t, strings.Contains(e.Message, "holds no bytecode"), "got %v", err)
		}
		fresh := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
		_, err := fresh.Call(fns["add"], []core.Value{core.IntValue(4), core.IntValue(5)})
		requireNoBytecode(err)
		// a member call reads its name from the static pool, a global read the globals
		_, err = fresh.Call(fns["member"], []core.Value{core.IntValue(0)})
		requireNoBytecode(err)
		_, err = fresh.Call(fns["global"], nil)
		requireNoBytecode(err)

		other, fns2 := scriptValues(t, `member = func(b) { return [7].get(b) }`, "member")
		res, err := other.Call(fns2["member"], []core.Value{core.IntValue(0)})
		require.NoError(t, err)
		require.Equal(t, core.IntValue(7), res)
		other.Clear()
		_, err = other.Call(fns2["member"], []core.Value{core.IntValue(0)})
		requireNoBytecode(err)
	})

	// a host call outside Run has a backstop of its own: a Go panic inside it — here a function of another bytecode,
	// whose code indexes a static pool this VM's bytecode does not have (unsupported, shown for the backstop only) —
	// answers the fatal internal error Run answers it with, and the VM stays usable
	t.Run("a panic inside a host call", func(t *testing.T) {
		bare, own := scriptValues(t, `n = func() { return 1 }`, "n")
		_, foreign := scriptValues(t, `f = func() { return "gamma" }`, "f")
		_, err := bare.Call(foreign["f"], nil)
		var rt *vm.RuntimeError
		require.True(t, errors.As(err, &rt), "got %v", err)
		require.Equal(t, errs.KindInternal, rt.Kind)
		require.True(t, rt.Fatal)
		require.True(t, strings.Contains(rt.Message, "panic: runtime error: index out of range"), "got %v", err)
		res, err := bare.Call(own["n"], nil)
		require.NoError(t, err)
		require.Equal(t, core.IntValue(1), res)
	})

	// last: it leaves machine aborted
	t.Run("after Abort, until the next Reset", func(t *testing.T) {
		machine.Abort()
		_, err := machine.Call(fns["add"], []core.Value{core.IntValue(1), core.IntValue(2)})
		require.Error(t, err)
		require.Equal(t, "aborted", err.Error())
	})
}

// A deferred call checks its callee's working stack (locals + operand stack) on entry, as a call does: recursion
// that each level defers a function with many locals reaches the limit through a deferred call at some depth, and
// that depth raises stack_overflow — never an overrun of the stack (a contained panic, kind internal).
func TestVM_DeferredCallStackHeadroom(t *testing.T) {
	t.Parallel()
	var locals strings.Builder
	for i := range 60 {
		fmt.Fprintf(&locals, "\tv%d := n + %d\n", i, i)
	}
	var sum strings.Builder
	for i := range 60 {
		if i > 0 {
			sum.WriteString(" + ")
		}
		fmt.Fprintf(&sum, "v%d", i)
	}
	const stackSize = 512
	viaDefer := 0
	for depth := 0; depth < stackSize; depth++ {
		src := fmt.Sprintf("wide := func(n) {\n%s\treturn %s\n}\n"+
			"f := func(n) {\n\tdefer wide(n)\n\tif n > 0 {\n\t\tf(n - 1)\n\t}\n}\nf(%d)\n", locals.String(), sum.String(), depth)
		c, err := kavun.NewScript([]byte(src)).Compile()
		require.NoError(t, err)
		err = c.Run(vm.NewVM(vm.DefaultMaxFrames, stackSize))
		if err == nil {
			continue
		}
		var rt *vm.RuntimeError
		require.True(t, errors.As(err, &rt), "depth %d: %v", depth, err)
		require.Equal(t, errs.KindStackOverflow, rt.Kind, "depth %d: %v", depth, err)
		if strings.Contains(rt.Message, "deferred call operand stack") {
			viaDefer++
			continue
		}
		break // the recursion itself reached the limit: deeper runs only repeat it
	}
	require.True(t, viaDefer > 0, "no depth reached the limit through a deferred call")
}

func TestBytecode_FormatStaticsQuotesText(t *testing.T) {
	t.Parallel()
	// the listing spells text constants as literals: an octet escape stays visible, never U+FFFD, and two
	// escapes that would spell a symbol are not joined
	b := bytecode(concatInsts(), core.Static{
		Strings: []string{"a\xffb"},
		Runes:   []core.Runes{{Elements: []rune{'a', 0xDCC3, 0xDCA9}}},
	})
	out := b.MustFormatStatics()
	require.True(t, slices.Contains(out, `[  0] "a\xffb" (string)`), "%q", out)
	require.True(t, slices.Contains(out, `[  0] u"a\udcc3\udca9" (runes)`), "%q", out)
}

// The run's context: never nil (a fresh VM has one before any Reset), cancelled by Abort, replaced by a fresh one at
// Reset, and safe to read while Abort comes from another goroutine.
func TestVM_Context(t *testing.T) {
	t.Parallel()
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	ctx := machine.Context()
	require.True(t, ctx != nil, "Context() is nil on a fresh VM")
	require.NoError(t, ctx.Err())

	machine.Abort()
	require.True(t, errors.Is(ctx.Err(), context.Canceled), "Abort did not cancel the context: %v", ctx.Err())
	require.True(t, machine.Context() == ctx, "Abort replaced the context")

	machine.Reset(bytecode(concatInsts(compiler.NewSuspend()), core.Static{}), nil)
	fresh := machine.Context()
	require.True(t, fresh != ctx, "Reset kept the aborted context")
	require.NoError(t, fresh.Err())
	require.NoError(t, machine.Run())
	require.NoError(t, machine.Context().Err())

	// Abort from another goroutine while the context is read and replaced (-race)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 100 {
			machine.Abort()
		}
	}()
	for range 100 {
		_ = machine.Context().Err()
		machine.Reset(bytecode(concatInsts(compiler.NewSuspend()), core.Static{}), nil)
	}
	wg.Wait()
}

// An Abort that lands between Reset and Run (a RunContext deadline already past) is kept: Run stops at once,
// answering no error, instead of clearing it and looping forever.
func TestVM_AbortBetweenResetAndRunIsKept(t *testing.T) {
	t.Parallel()
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	machine.Reset(bytecode(concatInsts(compiler.NewAbortCheck(), compiler.NewJump(0), compiler.NewSuspend()), core.Static{}), nil)
	machine.Abort()

	done := make(chan error, 1)
	go func() { done <- machine.Run() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		machine.Abort()
		<-done
		t.Fatal("Run cleared an abort made after Reset")
	}
}
