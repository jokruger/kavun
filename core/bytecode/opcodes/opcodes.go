// Package opcodes is the enum of VM instruction opcodes: one untyped constant per instruction. It holds constants
// only — the kind (bytecode.Opcode), the descriptor table (names, classes) and every function live in core/bytecode.
//
// Adding an opcode is a minor bump of the core bytecode version (vm/bytecode.go); changing, removing or renumbering
// one is a major bump.
package opcodes

const (
	AbortCheck                 = 0  // Poll the VM abort flag; return control to the host when set; no operands
	Suspend                    = 1  // Suspend the VM, returning control to the host; no operands
	Return                     = 2  // Return from the current function; Op1 = has result (0 or 1)
	Jump                       = 3  // Jump unconditionally; Op3 = target ip
	JumpFalsy                  = 4  // Pop the condition, jump if it is falsy; Op3 = target ip
	AndJump                    = 5  // Logical AND: if the top is falsy keep it and jump, else pop it; Op3 = target ip
	OrJump                     = 6  // Logical OR: if the top is truthy keep it and jump, else pop it; Op3 = target ip
	Pop                        = 7  // Pop and discard the top of the stack; no operands
	Unpack                     = 8  // Destructure a value (stack: value) into one part per named target, the first on top; Op1 = named targets, Op3 = static Unpacks index; Op2 = bytecode.UnpackDeclared: the targets are declared by type (a count refusal's hint), the bits above it 1 + the static string index of the type they share (0: any)
	Immutable                  = 9  // Make the top of the stack immutable; Op1 = 1 deep (export), 0 shallow
	UnaryNeg                   = 10 // Unary negation (-x); no operands
	UnaryNot                   = 11 // Logical not (!x); no operands
	UnaryBitNot                = 12 // Unary bitwise not (^x); no operands
	Equal                      = 13 // Equality (x == y); no operands
	NotEqual                   = 14 // Inequality (x != y); no operands
	Contains                   = 15 // Membership (x in y); no operands
	Slice                      = 16 // Slice read x[lo:hi] (stack: recv, lo, hi); Op1 = soft bounds (bytecode.SliceSoftLow, SliceSoftHigh)
	SliceStep                  = 17 // Slice read with step x[lo:hi:step] (stack: recv, lo, hi, step); Op1 = soft bounds (bytecode.SliceSoftLow, SliceSoftHigh)
	IterInit                   = 18 // Replace the top of the stack with an iterator over it; no operands
	IterNext                   = 19 // Advance the iterator on top, replace it with whether there is an element; no operands
	IterKey                    = 20 // Replace the iterator on top with its current key; no operands
	IterValue                  = 21 // Replace the iterator on top with its current value; no operands
	IterElem                   = 22 // Replace the iterator on top with its current element — the single-variable for-in binding; no operands
	AccessIndex                = 23 // Index read x[k] (stack: recv, key); Op1 = read flags (bytecode.ReadSoft, ReadKeep, ReadCompound)
	AccessProperty             = 24 // Property read x.name; Op1 = read flags (bytecode.ReadSoft, ReadKeep, ReadCompound), Op2 = member ID, Op3 = static name index
	AssignIndex                = 25 // Index write x[k] = value (stack: value, recv, key; recv, key, value with Op1 = bytecode.WriteValueOnTop); a list key is the multi-write x[ks] = value unless Op1 has bytecode.WriteValueOnTop or WriteOneKey
	AssignProperty             = 26 // Property write x.name = value (stack: value, recv; recv, value with Op1 = bytecode.WriteValueOnTop); Op2 = member ID, Op3 = static name index
	BinaryOp                   = 27 // Binary operator; Op1 = token
	CallFunction               = 28 // Call a function f(args); Op2 = num args, Op1 = is spread (0 or 1)
	CallMember                 = 29 // Call member function x.name(args); Op1 = num args (≤ 255), Op2 = member ID, Op3 = static name index
	CallMemberSpread           = 30 // CallMember whose last argument is an array to spread; operands as CallMember
	Defer                      = 31 // Register a deferred function call; Op2 = num args (callee is an implicit extra stack item)
	DeferMember                = 32 // Register a deferred member call; Op1 = num args (≤ 255), Op2 = member ID, Op3 = static name index
	FormatRuntimeSpec          = 33 // Format a value with a spec string computed at run time (stack: value, spec); no operands
	FormatStaticSpec           = 34 // Format the value on top with a pre-parsed spec; Op3 = static FormatSpec index
	ImportBuiltinModule        = 35 // Push a builtin module; Op3 = builtin module ID
	DefineLocal                = 36 // Pop into a newly defined local variable; Op3 = local index
	StoreLocal                 = 37 // Pop into a local variable; Op3 = local index
	StoreFree                  = 38 // Pop into a free variable; Op3 = free index; Op2 = the static string index of the variable's name plus one (0: none), named by the refusal of a store into a frozen module variable
	StoreGlobal                = 39 // Pop into a global variable; Op3 = global variable index
	MakeClosure                = 40 // Make a closure from a static function and the free-variable pointers on the stack; Op3 = static function index, Op2 = num free vars
	MakeArray                  = 41 // Make an array from the elements on the stack; Op3 = num elements
	MakeRecord                 = 42 // Make a record from the key/value pairs on the stack; Op3 = 2 * num pairs
	PushUndefined              = 43 // Push undefined; no operands
	PushBool                   = 44 // Push a bool; Op1 = 0 (false) or 1 (true)
	PushByte                   = 45 // Push a byte; Op1 = byte value
	PushRune                   = 46 // Push a rune; Op3 = rune value
	PushInt                    = 47 // Push an int; Op3 = integer value (signed 32-bit)
	LoadLocal                  = 48 // Push a local variable; Op3 = local index
	LoadLocalPtr               = 49 // Push a pointer to a local variable; Op3 = local index
	LoadFree                   = 50 // Push a free variable; Op3 = free index
	LoadFreePtr                = 51 // Push a pointer to a free variable; Op3 = free index
	LoadBuiltinFunction        = 52 // Push a builtin function; Op3 = builtin function ID
	LoadGlobal                 = 53 // Push a global variable; Op3 = global variable index
	LoadStaticDecimal          = 54 // Push a static decimal; Op3 = static decimal index
	LoadStaticString           = 55 // Push a static string; Op3 = static string index
	LoadStaticRunes            = 56 // Push a static runes value; Op3 = static runes index
	LoadStaticBytes            = 57 // Push a static bytes value; Op3 = static bytes index
	LoadStaticTime             = 58 // Push a static time; Op3 = static time index
	LoadStaticFormatSpec       = 59 // Push a static FormatSpec; Op3 = static FormatSpec index
	LoadStaticRange            = 60 // Push a static int range; Op3 = static range index
	LoadStaticCompiledFunction = 61 // Push a static compiled function; Op3 = static compiled function index
	LoadStaticPrimitive        = 62 // Push a static primitive; Op3 = static primitive index
	LoadStaticUUID             = 63 // Push a static uuid; Op3 = static uuid index
	JumpDefined                = 64 // Pop the top; if it is not undefined, pop Op1 more and jump; Op3 = target ip; Op2 = bytecode.JumpKeep: a top that is not undefined stays and nothing more is popped
	AccessIndexN               = 65 // Multi-read x[k1, …, kN] into an array (stack: recv, item1 … itemN); Op1 = N, Op3 = soft mask (bit i: item i), or with Op2 = bytecode.KeyMaskStatic the static Bytes index of the mask; Op2 = bytecode.KeyGather: the subset access x@(k1, …, kN) in the receiver's type
	AccessPropertyN            = 66 // Name form x.(a, ?b) into an array (stack: recv); Op3 = static Unpacks index of the names (Name, Soft)
	AssignIndexN               = 67 // Multi-write x[k1, …, kN] = value (stack: value, recv, item1 … itemN); Op1 = N
	AssignPropertyN            = 68 // Multi-write by name x.(a, b) = value (stack: value, recv); Op3 = static Unpacks index of the names
	UnaryPlus                  = 69 // Unary plus (+x): the numeric identity, raising on a non-numeric operand; no operands
	JumpPassed                 = 70 // Jump when the call passed the argument of parameter Op2 (a default's prologue skip); Op3 = target ip
	SpreadResults              = 71 // Pop the array of a spread return (return xs...) and push its elements, the last on top; Op1 = the function's count of results, which the array must hold exactly; Op2 = bytecode.SpreadCopy (no result declared): push a new array of the elements instead
	NoResults                  = 72 // Raise: the end of the body of a function that declares Op1 unnamed results was reached
	CheckType                  = 73 // Check a value stored into a typed variable, in place, converting it or raising (no stack effect); Op1 = its depth below the top (0: the top), Op3 = static TypeChecks index; Op2 = bytecode.CheckElements: a typed rest, each element of the array checked
	CheckResult                = 74 // Check named result number Op1 — the index among the function's named results (0: the first), whose local slot is NamedResultSlot() + Op1, right after the parameters — against static TypeChecks Op3 when the function answers it, raising if refused (no stack effect)
	LoadStaticRegex            = 75 // Push a static regex; Op3 = static regex index
	LoadStaticEnum             = 76 // Push an element of a static enum; Op3 = static Enums index, Op2 = the element's position; Op1 = bytecode.EnumType: the enum's namespace value instead (the iterable of for-in, the argument of array)
	EnumConvert                = 77 // Convert the top to an element of a static enum, status(x), in place, raising conversion; Op3 = static Enums index
	TypeTest                   = 78 // Replace the top with whether its value is of a type of static TypeChecks Op3, exactly (x is T): no conversion, never raising
	MakeModule                 = 79 // Replace the record of a source module's exports on top with the module value; Op3 = static string index of the module's name
	ImportModule               = 80 // Import source module Op2: push its cached module and skip the next two instructions (its CallFunction, StoreModule) when this run has initialised it, else push its body, static CompiledFunctions Op3, for the CallFunction that follows
	StoreModule                = 81 // End source module Op2's initialisation: freeze what the module value on top reaches and cache it for the run (the top stays)
	// 82...255 are reserved for future use; adding one bumps the core bytecode version (minor), renumbering it (major)
)
