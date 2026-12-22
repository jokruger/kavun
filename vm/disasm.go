package vm

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/text"
	"github.com/jokruger/kavun/signature"
)

// disasmValueLen is the longest a static value is shown in a listing's annotation, in characters; a longer one is
// cut and ends in "…".
const disasmValueLen = 40

// Disassemble writes a listing of b to w, shaped like Python's dis: one code unit after another — the main function
// first, then each static compiled function (function literals and source module bodies) in pool order — each a
// header (kind, pool index, name, definition location, parameter template; then its counts: parameters, locals,
// free variables, max stack) followed by one row per instruction:
//
//	line  >>  offset  OPCODE  operands  (annotation)
//
// The line is the source line, shown where it changes (blank when the bytecode has no positions); ">>" marks a jump
// target; the operands are the instruction fields the opcode uses (Op1, Op2, Op3 in that order, docs/vm.md); the
// annotation decodes them — a static value rendered short, an operator, a member, builtin or module name, a binding
// or parameter name where the bytecode keeps it, a type check, a jump target. It is for people: the text may change
// between releases.
//
// Text from the bytecode never reaches the listing raw: a name (function, binding, member, enum, variable) that is
// not a plain dotted identifier is quoted as a Go string literal, and any control, format or invalid-UTF-8 character
// left in a line is escaped (\n, \x1b, \u202e). A static regex is shown as its re"…" literal when that spelling
// reads back to the pattern, else as the constructor form regex("…") with the pattern quoted.
//
// Only w's error is answered; malformed bytecode is listed with its bad references marked (<bad reference>), never a
// panic: what the checks do not foresee is listed as <bad constant>, <bad instruction> or <bad function>.
func (b *Bytecode) Disassemble(w io.Writer) error {
	if b == nil {
		b = &Bytecode{}
	}
	d := disassembler{b: b, free: map[uint32]int{}, modules: map[uint32]bool{}}
	d.scan(b.MainFunction)
	for i := range b.Static.CompiledFunctions {
		d.scan(&b.Static.CompiledFunctions[i])
	}
	var sb strings.Builder
	d.unit(&sb, b.MainFunction, -1)
	for i := range b.Static.CompiledFunctions {
		sb.WriteString("\n")
		d.unit(&sb, &b.Static.CompiledFunctions[i], i)
	}
	_, err := io.WriteString(w, sb.String())
	return err
}

// disassembler is one listing's state: the bytecode and what a first pass over every unit learned.
type disassembler struct {
	b       *Bytecode
	free    map[uint32]int  // static function index → free variables its MakeClosure captures
	modules map[uint32]bool // static function indexes that are a source module's body (ImportModule)
}

// scan records what fn's instructions say about other units: the free-variable counts and the module bodies.
func (d *disassembler) scan(fn *core.CompiledFunction) {
	if fn == nil || fn.FunctionProto == nil {
		return
	}
	defer func() { _ = recover() }() // a backstop: the loop below has nothing known to panic
	for _, in := range fn.Instructions {
		switch in.Op {
		case opcodes.MakeClosure:
			d.free[in.Op3] = int(in.Op2)
		case opcodes.ImportModule:
			d.modules[in.Op3] = true
		}
	}
}

// unit writes the listing of one code unit: index -1 is the main function.
func (d *disassembler) unit(sb *strings.Builder, fn *core.CompiledFunction, index int) {
	if fn == nil || fn.FunctionProto == nil {
		if index < 0 {
			sb.WriteString("main (no code)\n")
		} else {
			fmt.Fprintf(sb, "function #%d (no code)\n", index)
		}
		return
	}
	header, u, ok := d.header(fn, index)
	if !ok {
		if index < 0 {
			header = "main <bad function>\n"
		} else {
			header = fmt.Sprintf("function #%d <bad function>\n", index)
		}
	}
	sb.WriteString(header)
	targets := map[int]bool{}
	for ip, in := range fn.Instructions {
		if isJump(in.Op) {
			targets[int(in.Op3)] = true
		}
		if in.Op == opcodes.ImportModule {
			targets[ip+importSkip] = true
		}
	}
	lastLine := -1
	for ip, in := range fn.Instructions {
		line := ""
		if l := d.line(fn, ip); l > 0 && l != lastLine { // an instruction without a position stays on its line
			if lastLine != -1 {
				sb.WriteString("\n")
			}
			lastLine = l
			line = strconv.Itoa(l)
		}
		mark := ""
		if targets[ip] {
			mark = ">>"
		}
		u.ip = ip
		sb.WriteString(d.row(&u, in, line, mark) + "\n")
	}
}

// importSkip is how far past an ImportModule the VM goes on when the module is already initialised: past the body's
// CallFunction and StoreModule (vm.go: ip += 2, then the loop's ip++).
const importSkip = 3

// row renders one instruction's row. A decoding that panics (malformed bytecode nothing foresaw) is listed as
// <bad instruction>: a backstop — every known case is checked where it is decoded.
func (d *disassembler) row(u *unitInfo, in bc.Instruction, line, mark string) (row string) {
	defer func() {
		if recover() != nil {
			row = escapeText(fmt.Sprintf("%5s %2s %5d %-29s <bad instruction>", line, mark, u.ip, in.Op.String()))
		}
	}()
	ops, note := d.decode(u, in)
	row = fmt.Sprintf("%5s %2s %5d %-29s %s", line, mark, u.ip, in.Op.String(), ops)
	if note != "" {
		if len(ops) < 8 {
			row += strings.Repeat(" ", 8-len(ops))
		}
		row += " (" + note + ")"
	}
	return escapeText(strings.TrimRight(row, " "))
}

// header renders the header of one code unit (index -1: the main function) and answers what decoding its rows
// needs; ok is false when rendering it panicked (a backstop, as in row).
func (d *disassembler) header(fn *core.CompiledFunction, index int) (header string, u unitInfo, ok bool) {
	defer func() {
		if recover() != nil {
			header, u, ok = "", unitInfo{fn: fn}, false
		}
	}()
	sb := &strings.Builder{}
	var counts []string
	if index < 0 {
		fmt.Fprintf(sb, "main %s\n", d.mainFile())
		counts = append(counts, fmt.Sprintf("globals %d", d.b.NumGlobals))
	} else {
		kind := "function"
		if d.modules[uint32(index)] {
			kind = "module"
		}
		fmt.Fprintf(sb, "%s #%d %s %s", kind, index, funcName(fn.Info.Name), fn.Info.Loc.String())
		if t := fn.Info.Sig.Template(); t != "" && kind == "function" {
			sb.WriteString(" " + t)
		}
		if fn.Info.Result != "" {
			sb.WriteString(" " + fn.Info.Result)
		}
		sb.WriteString("\n")
		params := fmt.Sprintf("params %d", fn.NumParameters)
		var extra []string
		if fn.NumOptional > 0 {
			extra = append(extra, fmt.Sprintf("%d optional", fn.NumOptional))
		}
		if fn.VarArgs {
			extra = append(extra, "rest")
		}
		if len(extra) > 0 {
			params += " (" + strings.Join(extra, ", ") + ")"
		}
		counts = append(counts, params)
		if fn.NamedResults > 0 {
			counts = append(counts, fmt.Sprintf("named results %d", fn.NamedResults))
		}
	}
	counts = append(counts, fmt.Sprintf("locals %d", fn.NumLocals))
	if index >= 0 {
		counts = append(counts, fmt.Sprintf("free %d", d.free[uint32(index)]))
	}
	counts = append(counts, fmt.Sprintf("max stack %d", fn.MaxStack))
	sb.WriteString("  " + strings.Join(counts, ", ") + "\n")
	lines := strings.Split(strings.TrimSuffix(sb.String(), "\n"), "\n")
	for i, l := range lines {
		lines[i] = escapeText(l)
	}
	return strings.Join(lines, "\n") + "\n", unitInfo{fn: fn, locals: localNames(fn, index < 0)}, true
}

// unitInfo is what decoding one unit's instructions needs besides the bytecode.
type unitInfo struct {
	fn     *core.CompiledFunction
	locals []string // known local slot names (parameters, named results); "" unknown
	ip     int      // the offset of the instruction being decoded
}

// mainFile answers the main file's name: the first file of the file set, "-" without one.
func (d *disassembler) mainFile() string {
	if fs := d.b.FileSet; fs != nil && len(fs.Files) > 0 && fs.Files[0] != nil {
		return fs.Files[0].Name
	}
	return "-"
}

// line answers the source line of fn's instruction ip, 0 when unknown.
func (d *disassembler) line(fn *core.CompiledFunction, ip int) int {
	if d.b.FileSet == nil {
		return 0
	}
	p := fn.SourcePos(ip)
	if !p.IsValid() {
		return 0
	}
	defer func() { _ = recover() }() // a position outside its file (malformed bytecode) is no line
	return d.b.FileSet.Position(p).Line
}

// maxNamedLocals bounds the parameter and named-result counts localNames believes: more is malformed bytecode (a
// function's locals are addressed by a 16-bit operand).
const maxNamedLocals = 1 << 16

// localNames answers the names of fn's local slots the bytecode keeps: its parameters (from the template) and its
// named results (from the result declaration), in slot order. The main function's locals have none.
func localNames(fn *core.CompiledFunction, main bool) []string {
	np, nr := fn.NumParameters, fn.NamedResults
	if main || np < 0 || nr < 0 || np > maxNamedLocals || nr > maxNamedLocals {
		return nil
	}
	names := make([]string, np+nr)
	if sh, err := signature.Parse(fn.Info.Sig.Template()); err == nil && len(sh.Readings) == 1 {
		r := sh.Readings[0]
		var ps []string
		for _, p := range r.Params {
			ps = append(ps, p.Name)
		}
		if r.Rest != "" {
			ps = append(ps, r.Rest)
		}
		if len(ps) == fn.NumParameters {
			copy(names, ps)
		}
	}
	if fn.NamedResults > 0 && fn.Info.Result != "" {
		if sh, err := signature.Parse("(" + fn.Info.Result + ")"); err == nil && len(sh.Readings) == 1 &&
			len(sh.Readings[0].Params) == fn.NamedResults {
			for i, p := range sh.Readings[0].Params {
				names[fn.NumParameters+i] = p.Name
			}
		}
	}
	return names
}

// isJump reports whether op's Op3 is a jump target.
func isJump(op bc.Opcode) bool {
	switch op {
	case opcodes.Jump, opcodes.JumpFalsy, opcodes.AndJump, opcodes.OrJump, opcodes.JumpDefined, opcodes.JumpPassed:
		return true
	}
	return false
}

// decode answers the operands in uses (Op1, Op2, Op3, those the opcode reads, in that order) and the annotation.
func (d *disassembler) decode(u *unitInfo, in bc.Instruction) (string, string) {
	ops, note, _ := d.decodeKnown(u, in)
	return ops, note
}

// operands spells the given operand values.
func operands(vs ...uint64) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = strconv.FormatUint(v, 10)
	}
	return strings.Join(parts, ", ")
}

// notes joins the non-empty annotation parts.
func notes(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ", ")
}

// decodeKnown is decode; ok is false for an opcode it does not know (listed with all three operands).
func (d *disassembler) decodeKnown(u *unitInfo, in bc.Instruction) (ops, note string, ok bool) {
	op1, op2, op3 := uint64(in.Op1), uint64(in.Op2), uint64(in.Op3)
	ok = true
	switch in.Op {
	case opcodes.AbortCheck, opcodes.Suspend, opcodes.Pop, opcodes.IterInit, opcodes.IterNext, opcodes.IterKey,
		opcodes.IterValue, opcodes.IterElem, opcodes.FormatRuntimeSpec, opcodes.PushUndefined:
	case opcodes.UnaryNeg:
		note = "-"
	case opcodes.UnaryNot:
		note = "!"
	case opcodes.UnaryBitNot:
		note = "^"
	case opcodes.UnaryPlus:
		note = "+"
	case opcodes.Equal:
		note = "=="
	case opcodes.NotEqual:
		note = "!="
	case opcodes.Contains:
		note = "in"
	case opcodes.Return:
		ops = operands(op1)
		if in.Op1 == 1 { // as the VM reads it
			note = "a value"
		}
	case opcodes.Jump, opcodes.JumpFalsy, opcodes.AndJump, opcodes.OrJump:
		ops, note = operands(op3), fmt.Sprintf("to %d", op3)
	case opcodes.JumpDefined:
		ops = operands(op1, op2, op3)
		keep := ""
		if in.Op2&bc.JumpKeep != 0 {
			keep = "keep"
		}
		pop := ""
		if in.Op1 != 0 {
			pop = fmt.Sprintf("pop %d more", op1)
		}
		note = notes(fmt.Sprintf("to %d", op3), keep, pop)
	case opcodes.JumpPassed:
		ops = operands(op2, op3)
		note = notes(d.local(u, in.Op2), fmt.Sprintf("to %d", op3))
	case opcodes.NoResults:
		ops = operands(op1)
		note = count(op1, "result")
		if in.Op1 == 1 {
			ops, note = operands(op1, op3), "1 result, "+d.typeCheck(op3)
		}
	case opcodes.CheckType:
		ops = operands(op1, op2, op3)
		elems := ""
		if in.Op2&bc.CheckElements != 0 {
			elems = "each element"
		}
		note = notes(d.typeCheck(op3), fmt.Sprintf("depth %d", op1), elems)
	case opcodes.CheckResult:
		ops = operands(op1, op3)
		note = notes(d.namedResult(u, in.Op1), d.typeCheck(op3))
	case opcodes.SpreadResults:
		ops = operands(op1, op2)
		note = count(op1, "result")
		if in.Op2&bc.SpreadCopy != 0 {
			note = "a new array"
		}
	case opcodes.Unpack:
		ops = operands(op1, op2, op3)
		decl := ""
		if in.Op2&bc.UnpackDeclared != 0 {
			decl = "declared"
			if t := in.Op2 >> 1; t != 0 {
				decl += " " + d.staticText(uint64(t-1)) // a type expression, shown as written
			}
		}
		note = notes(d.unpack(op3), decl)
	case opcodes.Immutable:
		ops, note = operands(op1), "shallow"
		if in.Op1 == 1 { // as the VM reads it
			note = "deep"
		}
	case opcodes.Slice, opcodes.SliceStep:
		if in.Op1 != 0 {
			ops = operands(op1)
			note = notes(flag(in.Op1&bc.SliceSoftLow != 0, "soft start"), flag(in.Op1&bc.SliceSoftHigh != 0, "soft end"))
		}
	case opcodes.AccessIndex:
		if in.Op1 != 0 {
			ops, note = operands(op1), readFlags(in.Op1)
		}
	case opcodes.AccessProperty:
		ops = operands(op1, op2, op3)
		note = notes(d.memberName(in.Op2, op3), readFlags(in.Op1))
	case opcodes.AssignIndex:
		if in.Op1 != 0 {
			ops = operands(op1)
			note = notes(flag(in.Op1&bc.WriteValueOnTop != 0, "value on top"), flag(in.Op1&bc.WriteOneKey != 0, "one key"))
		}
	case opcodes.AssignProperty:
		ops = operands(op1, op2, op3)
		note = notes(d.memberName(in.Op2, op3), flag(in.Op1&bc.WriteValueOnTop != 0, "value on top"))
	case opcodes.AccessIndexN:
		ops = operands(op1, op2, op3)
		mask := fmt.Sprintf("soft mask %#x", op3)
		if in.Op2&bc.KeyMaskStatic != 0 {
			mask = fmt.Sprintf("soft mask bytes %d", op3)
		}
		if in.Op3 == 0 && in.Op2&bc.KeyMaskStatic == 0 {
			mask = ""
		}
		note = notes(count(op1, "key"), flag(in.Op2&bc.KeyGather != 0, "subset"), mask)
	case opcodes.AccessPropertyN, opcodes.AssignPropertyN:
		ops, note = operands(op3), d.unpack(op3)
	case opcodes.AssignIndexN:
		ops, note = operands(op1), count(op1, "key")
	case opcodes.BinaryOp:
		ops, note = operands(op1), token.Token(in.Op1).String()
	case opcodes.CallFunction:
		ops = operands(op1, op2)
		note = notes(count(op2, "arg"), flag(in.Op1 != 0, "spread"))
	case opcodes.CallMember, opcodes.CallMemberSpread, opcodes.DeferMember:
		ops = operands(op1, op2, op3)
		note = notes(d.memberName(in.Op2, op3), count(op1, "arg"))
	case opcodes.Defer:
		ops, note = operands(op2), count(op2, "arg")
	case opcodes.FormatStaticSpec, opcodes.LoadStaticFormatSpec:
		ops = operands(op3)
		if int(op3) < len(d.b.Static.FormatSpecs) {
			note = shorten(strconv.Quote(d.b.Static.FormatSpecs[op3].Text))
		} else {
			note = badRef
		}
	case opcodes.ImportBuiltinModule:
		ops = operands(op3)
		note = badRef
		if op3 < 256 {
			if def := core.ModuleByType(uint8(op3)); def != nil {
				note = def.Name
			}
		}
	case opcodes.DefineLocal, opcodes.StoreLocal, opcodes.LoadLocal, opcodes.LoadLocalPtr:
		ops, note = operands(op3), d.local(u, uint16(min(op3, 0xffff)))
	case opcodes.StoreFree:
		ops = operands(op2, op3)
		if in.Op2 > 0 { // the variable's name, kept for the refusal of a store into a frozen module variable
			note = badRef
			if int(in.Op2)-1 < len(d.b.Static.Strings) {
				note = displayName(d.b.Static.Strings[in.Op2-1])
			}
		}
	case opcodes.LoadFree, opcodes.LoadFreePtr:
		ops = operands(op3)
	case opcodes.StoreGlobal, opcodes.LoadGlobal:
		ops = operands(op3)
		if int(op3) < len(d.b.Bindings) {
			note = displayName(d.b.Bindings[op3])
		}
	case opcodes.MakeClosure:
		ops = operands(op2, op3)
		note = notes(d.function(op3), fmt.Sprintf("%d free", op2))
	case opcodes.LoadStaticCompiledFunction:
		ops, note = operands(op3), d.function(op3)
	case opcodes.MakeArray:
		ops, note = operands(op3), count(op3, "element")
	case opcodes.MakeRecord:
		ops, note = operands(op3), count(op3/2, "field")
	case opcodes.PushBool:
		ops, note = operands(op1), strconv.FormatBool(in.Op1 != 0)
	case opcodes.PushByte:
		ops = operands(op1)
	case opcodes.PushRune:
		ops = operands(op3)
		if op3 <= utf8.MaxRune {
			note = text.QuoteRune(rune(op3))
		}
	case opcodes.PushInt:
		ops, note = operands(op3), strconv.FormatInt(int64(int32(in.Op3)), 10)
	case opcodes.LoadBuiltinFunction:
		ops, note = operands(op3), badRef
		if int(op3) < len(core.BuiltinFunctions) && core.BuiltinFunctions[op3] != nil {
			note = core.BuiltinFunctions[op3].QualifiedName()
		}
	case opcodes.LoadStaticDecimal, opcodes.LoadStaticString, opcodes.LoadStaticRunes, opcodes.LoadStaticBytes,
		opcodes.LoadStaticTime, opcodes.LoadStaticRange, opcodes.LoadStaticPrimitive, opcodes.LoadStaticUUID,
		opcodes.LoadStaticRegex:
		ops, note = operands(op3), d.staticValue(in.Op, op3)
	case opcodes.LoadStaticEnum:
		ops = operands(op1, op2, op3)
		note = badRef
		if int(op3) < len(d.b.Static.Enums) && d.b.Static.Enums[op3] != nil {
			e := d.b.Static.Enums[op3]
			switch {
			case in.Op1&bc.EnumType != 0:
				note = displayName(e.Name()) + " (the enum)"
			case int(op2) < e.Len():
				note = displayName(e.Name() + "." + e.Identifier(int(op2)))
			}
		}
	case opcodes.EnumConvert:
		ops, note = operands(op3), badRef
		if int(op3) < len(d.b.Static.Enums) && d.b.Static.Enums[op3] != nil {
			note = displayName(d.b.Static.Enums[op3].Name())
		}
	case opcodes.TypeTest:
		ops, note = operands(op3), badRef
		if int(op3) < len(d.b.Static.TypeChecks) {
			note = "is " + d.b.Static.TypeChecks[op3].Set.String()
		}
	case opcodes.MakeModule:
		ops, note = operands(op3), d.staticString(op3)
	case opcodes.ImportModule:
		ops = operands(op2, op3)
		note = notes(d.function(op3), fmt.Sprintf("initialised: to %d", u.ip+importSkip))
	case opcodes.StoreModule:
		ops = operands(op2)
	default:
		ops, ok = operands(op1, op2, op3), false
	}
	return ops, note, ok
}

// badRef annotates an operand naming no entry of the table it indexes.
const badRef = "<bad reference>"

// count spells n things: "1 arg", "2 args".
func count(n uint64, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return strconv.FormatUint(n, 10) + " " + thing + "s"
}

// flag answers name when set, else "".
func flag(set bool, name string) string {
	if set {
		return name
	}
	return ""
}

// readFlags spells the flags of a single read.
func readFlags(f uint8) string {
	return notes(flag(f&bc.ReadSoft != 0, "soft"), flag(f&bc.ReadKeep != 0, "keep"), flag(f&bc.ReadCompound != 0, "compound"))
}

// local answers the name of local slot i, "" when the bytecode keeps none.
func (d *disassembler) local(u *unitInfo, i uint16) string {
	if int(i) < len(u.locals) && u.locals[i] != "" {
		return displayName(u.locals[i])
	}
	return ""
}

// namedResult answers the name of the function's named result j (CheckResult's Op1): the local slot right after the
// parameters, as the VM reads it (NamedResultSlot() + j).
func (d *disassembler) namedResult(u *unitInfo, j uint8) string {
	if u.fn == nil || u.fn.FunctionProto == nil {
		return ""
	}
	slot := u.fn.NamedResultSlot() + int(j)
	if slot < 0 || slot > 0xffff {
		return ""
	}
	return d.local(u, uint16(slot))
}

// memberName answers the member a property or member instruction names: the static name (authoritative), else the
// member id's name.
func (d *disassembler) memberName(id uint16, nameIndex uint64) string {
	if int(nameIndex) < len(d.b.Static.Strings) {
		return "." + displayName(d.b.Static.Strings[nameIndex])
	}
	if name := member.ID(id).String(); name != "" {
		return "." + name
	}
	return badRef
}

// typeCheck renders static TypeChecks entry i as its declaration: `int x`, `string ?r`, the bare type when the site
// names nothing.
func (d *disassembler) typeCheck(i uint64) string {
	if int(i) >= len(d.b.Static.TypeChecks) {
		return badRef
	}
	tc := d.b.Static.TypeChecks[i]
	s := tc.Set.String()
	if tc.Site.Name != "" {
		if tc.Set.Soft {
			s += " ?" + displayName(tc.Site.Name)
		} else {
			s += " " + displayName(tc.Site.Name)
		}
	}
	return s
}

// unpack renders static Unpacks entry i.
func (d *disassembler) unpack(i uint64) string {
	if int(i) >= len(d.b.Static.Unpacks) {
		return badRef
	}
	return shorten(core.FormatUnpackTargets(d.b.Static.Unpacks[i]))
}

// staticString answers static string i quoted and shortened.
func (d *disassembler) staticString(i uint64) string {
	if int(i) >= len(d.b.Static.Strings) {
		return badRef
	}
	return shorten(strconv.Quote(d.b.Static.Strings[i]))
}

// staticText answers static string i as text the bytecode spells (a type expression), shortened; its control
// characters are escaped with the row.
func (d *disassembler) staticText(i uint64) string {
	if int(i) >= len(d.b.Static.Strings) {
		return badRef
	}
	return shorten(d.b.Static.Strings[i])
}

// function names static compiled function i: "#i name".
func (d *disassembler) function(i uint64) string {
	if int(i) >= len(d.b.Static.CompiledFunctions) {
		return badRef
	}
	fn := &d.b.Static.CompiledFunctions[i]
	if fn.FunctionProto == nil {
		return fmt.Sprintf("#%d", i)
	}
	return fmt.Sprintf("#%d %s", i, funcName(fn.Info.Name))
}

// funcName shows a function's name: "anonymous" for none, else displayName.
func funcName(name string) string {
	if name == "" {
		return "anonymous"
	}
	return displayName(name)
}

// displayName shows a name from the bytecode: as it is when it is a plain dotted identifier or module path (`f`,
// `x.a.b`, `lib/m`), else quoted as a Go string literal — a name can come from data (a record key:
// `r := {"a b": func() {}}`).
func displayName(name string) string {
	plain := name != ""
	for _, r := range name {
		if r != '_' && r != '.' && r != '/' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			plain = false
			break
		}
	}
	if plain {
		return name
	}
	return strconv.Quote(name)
}

// escapeText escapes what must not reach a listing raw: an invalid UTF-8 octet (\xNN) and every rune that is not
// printable, a space aside (control and format characters: \n, \x1b, \u202e) — the bytecode's text cannot move the
// cursor, colour the terminal or reorder the line.
func escapeText(s string) string {
	clean := true
	for _, r := range s {
		if r == utf8.RuneError || (r != ' ' && !unicode.IsPrint(r)) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r != ' ' && !unicode.IsPrint(r):
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// badConstant annotates a static pool entry that cannot be rendered.
const badConstant = "<bad constant>"

// staticValue renders entry i of the static pool a LoadStatic… opcode reads, short. An entry is untrusted: one that
// is not a value of its kind is <bad constant>; a render that panics anyway is too (a backstop).
func (d *disassembler) staticValue(op bc.Opcode, i uint64) (shown string) {
	defer func() {
		if recover() != nil {
			shown = badConstant
		}
	}()
	s := &d.b.Static
	n := int(i)
	switch op {
	case opcodes.LoadStaticDecimal:
		if n < len(s.Decimals) {
			return shorten(s.Decimals[n].String() + "d")
		}
	case opcodes.LoadStaticString:
		return d.staticString(i)
	case opcodes.LoadStaticRunes:
		if n < len(s.Runes) {
			return shorten(text.QuoteRunes(s.Runes[n].Elements)) // u"…": QuoteRunes writes the prefix
		}
	case opcodes.LoadStaticBytes:
		if n < len(s.Bytes) {
			return shorten("b" + strconv.Quote(string(s.Bytes[n].Elements)))
		}
	case opcodes.LoadStaticTime:
		if n < len(s.Times) {
			return shorten(s.Times[n].Format("2006-01-02T15:04:05.999999999Z07:00"))
		}
	case opcodes.LoadStaticRange:
		if n < len(s.Ranges) {
			r := s.Ranges[n]
			return fmt.Sprintf("range(%d, %d, %d)", r.Start, r.Stop, r.Step)
		}
	case opcodes.LoadStaticPrimitive:
		if n < len(s.Primitives) {
			p := s.Primitives[n]
			if p.Type > value.LastPrimitiveType || core.ValueTypes[p.Type].String == nil {
				return badConstant // a heap-backed type has no value without its pointer
			}
			return shorten(p.Value().String())
		}
	case opcodes.LoadStaticUUID:
		if n < len(s.UUIDs) {
			return s.UUIDs[n].String()
		}
	case opcodes.LoadStaticRegex:
		if n < len(s.Regexes) && s.Regexes[n] != nil {
			return shorten(regexLiteral(s.Regexes[n].Source()))
		}
	}
	return badRef
}

// regexLiteral spells a regex pattern as the source does: re"…", raw, when that reads back to the pattern (one line,
// printable, every quote inside escaped by a backslash and no backslash left to pair with the closing quote — the
// scanner's rule), else the constructor form regex("…") with the pattern quoted, which is unambiguous.
func regexLiteral(pattern string) string {
	raw := utf8.ValidString(pattern)
	for i := 0; raw && i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '\\':
			if i+1 == len(pattern) {
				raw = false // would pair with the closing quote
			}
			i++ // the paired character
			if i < len(pattern) && pattern[i] < 0x20 {
				raw = false
			}
		case c == '"' || c < 0x20 || c == 0x7f:
			raw = false
		}
	}
	if raw {
		for _, r := range pattern {
			if !unicode.IsPrint(r) && r != ' ' {
				raw = false
				break
			}
		}
	}
	if raw {
		return `re"` + pattern + `"`
	}
	return "regex(" + strconv.Quote(pattern) + ")"
}

// shorten cuts s to disasmValueLen characters, ending in "…" when cut.
func shorten(s string) string {
	if utf8.RuneCountInString(s) <= disasmValueLen {
		return s
	}
	n := 0
	for i := range s {
		if n == disasmValueLen-1 {
			return s[:i] + "…"
		}
		n++
	}
	return s
}
