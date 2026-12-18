package value

import "iter"

// The builtin type names: the one static name each builtin type is declared under — what a type position writes,
// what type_name answers for a value of the type. They live here, beside the ids, so a reader that must not link the
// runtime (the generator checking the type names of a native declaration) reads the same table core's type-name
// registry is built from.
const (
	UndefinedName = "undefined"
	BoolName      = "bool"
	ByteName      = "byte"
	RuneName      = "rune"
	IntName       = "int"
	FloatName     = "float"
	DecimalName   = "decimal"
	DateName      = "date"
	TimeName      = "time"
	UUIDName      = "uuid"
	RegexName     = "regex"
	StringName    = "string"
	RunesName     = "runes"
	BytesName     = "bytes"
	ArrayName     = "array"
	DictName      = "dict"
	RecordName    = "record"
	IntRangeName  = "range"
	ErrorName     = "error"
	FunctionName  = "function" // the four callable kinds
	ModuleName    = "module"   // every module type
	EnumName      = "enum"     // every script enum's elements: a native's declaration writes it, a script never does
)

// builtinTypeNames maps each builtin type name to its ids: one id for most, the four callable kinds for `function`,
// the source modules' kind for `module` (a builtin module type joins it as it registers).
var builtinTypeNames = map[string][]uint8{
	UndefinedName: {Undefined},
	BoolName:      {Bool},
	IntName:       {Int},
	FloatName:     {Float},
	DecimalName:   {Decimal},
	ByteName:      {Byte},
	RuneName:      {Rune},
	StringName:    {String},
	RunesName:     {Runes},
	BytesName:     {Bytes},
	ArrayName:     {Array},
	DictName:      {Dict},
	RecordName:    {Record},
	IntRangeName:  {IntRange},
	DateName:      {Date},
	TimeName:      {Time},
	UUIDName:      {UUID},
	RegexName:     {Regex},
	ErrorName:     {Error},
	FunctionName:  {CompiledFunction, BuiltinFunction, BuiltinClosure, BoundMember},
	ModuleName:    {SourceModule},
	EnumName:      {Enum},
}

// IsBuiltinTypeName reports whether name is a builtin type's name (`module` included).
func IsBuiltinTypeName(name string) bool {
	_, ok := builtinTypeNames[name]
	return ok
}

// BuiltinTypeNames yields every builtin type name with a copy of its ids, in no particular order.
func BuiltinTypeNames() iter.Seq2[string, []uint8] {
	return func(yield func(string, []uint8) bool) {
		for name, ids := range builtinTypeNames {
			if !yield(name, append([]uint8(nil), ids...)) {
				return
			}
		}
	}
}

// builtinModuleNames are the builtin modules' names by module id — the frozen pairs of the module namespace (112–143),
// beside the ids so that a check that must not wait for a module's registration (an embedder's enum named under a
// builtin module, refused whatever registers first) reads them. Pinned against the registered modules by core's
// tests.
var builtinModuleNames = map[string]uint8{
	"base64": ModuleBase64, "clock": ModuleClock, "exec": ModuleExec, "fin": ModuleFin, "fs": ModuleFs,
	"hex": ModuleHex, "io": ModuleIo, "json": ModuleJson, "math": ModuleMath, "os": ModuleOs, "path": ModulePath,
	"rand": ModuleRand, "uuid": ModuleUuid, "regex": ModuleRegex, "calendar": ModuleCalendar,
}

// IsBuiltinModuleName reports whether name is a builtin module's name.
func IsBuiltinModuleName(name string) bool {
	_, ok := builtinModuleNames[name]
	return ok
}

// BuiltinModuleID answers the module id of the builtin module named name.
func BuiltinModuleID(name string) (uint8, bool) {
	id, ok := builtinModuleNames[name]
	return id, ok
}
