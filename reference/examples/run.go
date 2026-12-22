package examples

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	gotoken "go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/reference"
	"github.com/jokruger/kavun/vm"
)

// DefaultTimeout bounds the run of one example when Runner.Timeout is zero.
const DefaultTimeout = 10 * time.Second

// Runner runs examples. Its zero value runs each one as the kavun CLI would — every module granted — with an empty
// standard input and its output discarded. The hooks configure the script and the VM the way the host's own
// programs run (a module grant, an optimization level, streams). Run never changes the working directory: an
// example of a world module (fs, exec) works in the caller's, so a test sets a scratch one first (t.Chdir).
type Runner struct {
	// Script configures the example's script after its source and bindings are set: a grant, an optimization
	// level. The runner owns the source and the bindings (the harness's own), so the hook must
	// not call SetSource, SetBindings or AddBindings, and host values cannot be bound; a binding the harness cannot
	// set is reported as a Problem. nil: s.AllowAllModules().
	Script func(s *kavun.Script)
	// VM answers a fresh VM for each example (a nil VM is reported as a Problem). nil: vm.NewVM(vm.Limits{}) (the
	// default limits) with every module granted, an empty standard input and the standard output discarded.
	VM func() *vm.VM
	// Timeout bounds one example's run. 0: DefaultTimeout.
	Timeout time.Duration
}

// Result is what one example's run found: a verdict per check that was evaluated, and every problem that is not
// one — a layout problem (a check comment inside a multi-line statement, a check line with no statement to check,
// unbalanced brackets, a `// =>` statement that is neither an expression nor an assignment), a compile error, an
// unexpected raise, a check that never ran. A layout problem stops the example before it runs; after an unexpected
// raise the checks the run reached are still reported.
type Result struct {
	Checks   []Check
	Problems []Problem
}

// Failed reports whether the example has a problem or a failing check.
func (r Result) Failed() bool {
	if len(r.Problems) > 0 {
		return true
	}
	for _, c := range r.Checks {
		if !c.OK {
			return true
		}
	}
	return false
}

// Check is the verdict of one `// =>` or `// Error:` line. Pos is the check comment's line, Code the statement's
// last line without its comment. For LineResult, Want is the expected render and Got the value's render. For
// LineError, Want is the expected error kind, Got the kind raised ("" when the statement did not raise;
// "(a raise of a non-error value)" for a raise of anything but an error) and Error the raised value's render. For
// LineResultType — a `// =>` line that calls the documented declaration also gets this second verdict — Want is the
// declared result as written (`string`, `int quotient, int remainder`) and Got the value's type (for several
// results, of the array and of each element: `array [int, string]`).
type Check struct {
	Pos   gotoken.Position
	Kind  LineKind
	Code  string
	Want  string
	Got   string
	Error string
	OK    bool
}

// String renders the verdict as file:line: `code`, then the expected and the actual value for a failing check.
func (c Check) String() string {
	head := fmt.Sprintf("%s: `%s`", where(c.Pos), c.Code)
	switch {
	case c.OK && c.Kind == LineError:
		return head + " raises " + c.Want
	case c.OK && c.Kind == LineResultType:
		return head + " is of the declared result " + c.Want
	case c.OK:
		return head + " => " + c.Want
	case c.Kind == LineError && c.Got == "":
		return fmt.Sprintf("%s\n\texpected: raises %s\n\tactual:   does not raise", head, c.Want)
	case c.Kind == LineError:
		return fmt.Sprintf("%s\n\texpected: raises %s\n\tactual:   raises %s: %s", head, c.Want, c.Got, c.Error)
	case c.Kind == LineResultType:
		return fmt.Sprintf("%s\n\texpected: a value of the declared result %s\n\tactual:   %s", head, c.Want, c.Got)
	}
	return fmt.Sprintf("%s\n\texpected: %s\n\tactual:   %s", head, c.Want, c.Got)
}

// Problem is a failure of an example that is not a check's verdict, at the example line it maps to (the example's
// first code line when the failure names none).
type Problem struct {
	Pos     gotoken.Position
	Message string
}

// String renders the problem as file:line: message.
func (p Problem) String() string {
	return where(p.Pos) + ": " + p.Message
}

// line is one line of an example with its source position.
type line struct {
	text string
	pos  gotoken.Position
}

// lines answers the example's code lines with their source positions: the block's first code line is at
// Block.Line, the following ones map one to one.
func (e Example) lines() []line {
	if e.Block.Code == "" {
		return nil
	}
	var out []line
	for i, text := range strings.Split(e.Block.Code, "\n") {
		out = append(out, line{text: text, pos: e.pos(e.Block.Line + i)})
	}
	return out
}

// pos answers the position of a line of the example's file.
func (e Example) pos(n int) gotoken.Position {
	return gotoken.Position{Filename: e.File, Line: n}
}

// stmt is one statement of an example: its lines (brackets balanced), their code parts, and its check — the
// reading of its last line's comment, or of a comment-only check line right after it — with that comment's position.
type stmt struct {
	lines    []line
	codes    []string
	check    LineCheck
	checkPos gotoken.Position
}

// splitStmts groups an example's lines into statements: a line opening more brackets than it closes continues on
// the next lines until they balance. A check comment goes on the line that ends its statement, or alone on the line
// right after it (for a statement too long to share its line); one anywhere else is a problem.
func splitStmts(ex Example) ([]stmt, []Problem) {
	var out []stmt
	var problems []Problem
	var cur stmt
	depth := 0
	for _, l := range ex.lines() {
		c := ClassifyLine(l.text)
		cur.lines = append(cur.lines, l)
		cur.codes = append(cur.codes, c.Code)
		depth += bracketDepth(c.Code)
		if depth > 0 {
			if c.Kind != LineCode {
				problems = append(problems, Problem{l.pos, "a check comment inside a multi-line statement: put it on the line that ends the statement"})
			}
			continue
		}
		cur.check, cur.checkPos = c, l.pos
		if c.Kind != LineCode && strings.TrimSpace(c.Code) == "" && len(cur.lines) == 1 {
			// a comment-only check line: it checks the statement above it, which must have none of its own
			if n := len(out); n > 0 && out[n-1].check.Kind == LineCode && strings.TrimSpace(strings.Join(out[n-1].codes, "")) != "" {
				prev := &out[n-1]
				prev.check, prev.checkPos = c, l.pos
				prev.check.Code = strings.TrimSpace(prev.codes[len(prev.codes)-1])
			} else {
				problems = append(problems, Problem{l.pos, "a check comment with no statement to check: put it on the statement's last line, or alone right after it"})
			}
			cur.check.Kind = LineCode
		}
		out = append(out, cur)
		cur, depth = stmt{}, 0
	}
	if len(cur.lines) > 0 {
		problems = append(problems, Problem{cur.lines[0].pos, "the example ends inside a statement (unbalanced brackets)"})
	}
	return out, problems
}

// bracketDepth answers how many more brackets a line of code opens than it closes, read with Kavun's own scanner (so
// brackets inside string literals do not count).
func bracketDepth(code string) int {
	fset := ast.NewFileSet()
	file := fset.AddFile("(line)", -1, len(code))
	sc := parser.NewScanner(file, []byte(code), nil, 0)
	depth := 0
	for {
		tok, _, _ := sc.Scan()
		switch tok {
		case tokens.EOF:
			return depth
		case tokens.LParen, tokens.LBrack, tokens.LBrace:
			depth++
		case tokens.RParen, tokens.RBrack, tokens.RBrace:
			depth--
		}
	}
}

// The names the instrumented script uses: the renders of the `// =>` statements and the results of the `// Error:`
// statements, keyed by statement index, and the harness that catches an expected raise (answering the error
// wrapped in a one-element array, undefined when nothing raised). A render is taken when its line runs, as
// format([x]) — the spelling of x as an element, which is Value.String — so a later mutation cannot change it.
//
// A `// =>` statement that calls the documented declaration (resultCall) is recorded through __doc_keep, which keeps
// its value in __doc_val besides its render; a member's receiver passes through __doc_rcv, which keeps it in
// __doc_recv, so the result check knows whether the call was of the member's type. Both are defined (on the harness
// line) only in an example that has such a statement.
const (
	docGot  = "__doc_got"
	docErr  = "__doc_err"
	docVal  = "__doc_val"
	docRecv = "__doc_recv"
	docTry  = "__doc_try := func(f) any r { defer func() { e := recover(); if e != undefined { r = [e] } }(); f() }"
	docKeep = "; __doc_keep := func(k, x) { __doc_val[k] = x; return format([x]) }; " +
		"__doc_rcv := func(k, x) { __doc_recv[k] = x; return x }"
)

// nonErrorRaise is the kind a Check reports for a raise of a value that is not an error.
const nonErrorRaise = "(a raise of a non-error value)"

// Run runs one example as one instrumented script and answers its checks and problems. A NoRun block is not run:
// its Result is empty. The script is the example with each `// =>` statement's value recorded into __doc_got and
// each `// Error:` statement run under __doc_try into __doc_err — one script line per example line (plus the
// harness line on top), so a compile or run error maps back to the example's file:line. The block keeps the
// semantics of one script: its statements are compiled and run together, in order, so variables, functions and
// `defer` behave as written; a multi-line statement is the run of lines up to the one that balances its brackets.
//
// A `// =>` statement that calls the declaration the block documents gets a second Check, of kind LineResultType:
// its value is of the declared result type (ResultHolds).
func (r Runner) Run(ex Example) Result {
	var res Result
	if ex.Block.NoRun {
		return res
	}
	stmts, problems := splitStmts(ex)
	if len(problems) > 0 {
		res.Problems = problems
		return res
	}

	src := []string{docTry}
	srcPos := []gotoken.Position{ex.pos(ex.Block.Line)}
	typed := map[int]bool{}        // the `// =>` statements that call the documented declaration
	modules := map[string]string{} // the module names the block declares so far: name -> module
	for k, s := range stmts {
		codes := slices.Clone(s.codes)
		noteModuleName(strings.Join(codes, "\n"), modules)
		last := len(codes) - 1
		key := strconv.Quote(strconv.Itoa(k))
		switch s.check.Kind {
		case LineResult:
			lhs, isExpr, err := resultTarget(strings.Join(codes, "\n"))
			if err != nil {
				res.Problems = append(res.Problems, Problem{s.lines[last].pos, fmt.Sprintf("`%s // => …`: %v", s.check.Code, err)})
				continue
			}
			switch recv, ok := ex.resultCall(strings.Join(codes, "\n")); {
			case isExpr && ok && ex.Module != "":
				// a module is no value to record: the receiver is a module name or the import in place, known here
				joined := strings.Join(codes, "\n")
				typed[k] = receiverModule(joined[recv[0]:recv[1]], modules) == ex.Module
				codes[0] = docGot + "[" + key + "] = __doc_keep(" + key + ", (" + codes[0]
				codes[last] += "))"
			case isExpr && ok:
				typed[k] = true
				if recv[1] > 0 {
					joined := strings.Join(codes, "\n")
					joined = joined[:recv[0]] + "__doc_rcv(" + key + ", " + joined[recv[0]:recv[1]] + ")" + joined[recv[1]:]
					codes = strings.Split(joined, "\n")
				}
				codes[0] = docGot + "[" + key + "] = __doc_keep(" + key + ", (" + codes[0]
				codes[last] += "))"
			case isExpr:
				codes[0] = docGot + "[" + key + "] = format([(" + codes[0]
				codes[last] += ")])"
			default:
				codes[last] += "; " + docGot + "[" + key + "] = format([" + lhs + "])"
			}
		case LineError:
			codes[0] = docErr + "[" + key + "] = __doc_try(func() { " + codes[0]
			codes[last] += " })"
		}
		src = append(src, codes...)
		for _, l := range s.lines {
			srcPos = append(srcPos, l.pos)
		}
	}
	if len(res.Problems) > 0 {
		return res
	}
	if len(typed) > 0 {
		src[0] += docKeep // on the harness line, so every example line keeps its place
	}

	// at maps a line of the instrumented script back to the example line
	at := func(n int) gotoken.Position {
		if n >= 1 && n <= len(srcPos) {
			return srcPos[n-1]
		}
		return ex.pos(ex.Block.Line)
	}

	script := kavun.NewScript([]byte(strings.Join(src, "\n")), docGot, docErr, docVal, docRecv)
	if r.Script != nil {
		r.Script(script)
	} else {
		script.AllowAllModules()
	}
	compiled, err := script.Compile()
	if err != nil {
		res.Problems = append(res.Problems, Problem{at(mainLine(err.Error())), fmt.Sprintf("does not compile: %v", err)})
		return res
	}
	got, errsGot := core.NewDictValue(map[string]core.Value{}, false), core.NewDictValue(map[string]core.Value{}, false)
	vals, recvs := core.NewDictValue(map[string]core.Value{}, false), core.NewDictValue(map[string]core.Value{}, false)
	for _, b := range []struct {
		name string
		v    core.Value
	}{{docGot, got}, {docErr, errsGot}, {docVal, vals}, {docRecv, recvs}} {
		if err := compiled.Set(b.name, b.v); err != nil {
			res.Problems = append(res.Problems, Problem{at(0), fmt.Sprintf("the harness cannot bind %s (a Script hook must not change the bindings): %v", b.name, err)})
			return res
		}
	}
	machine := r.newVM()
	if machine == nil {
		res.Problems = append(res.Problems, Problem{at(0), "the VM hook answered no VM"})
		return res
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	runErr := compiled.RunContext(ctx, machine)
	if runErr != nil {
		var re *vm.RuntimeError
		if errors.As(runErr, &re) {
			pos := at(0)
			for _, fr := range re.Trace { // innermost first: the outermost frame of the script is the statement
				if fr.Pos.Filename == "(main)" {
					pos = at(fr.Pos.Line)
				}
			}
			res.Problems = append(res.Problems, Problem{pos, fmt.Sprintf("raises %s: %s", re.Kind, re.Message)})
		} else {
			res.Problems = append(res.Problems, Problem{at(0), runErr.Error()})
		}
	}

	gotMap := (*core.Dict)(got.Ptr).Elements
	errMap := (*core.Dict)(errsGot.Ptr).Elements
	for k, s := range stmts {
		key := strconv.Itoa(k)
		switch s.check.Kind {
		case LineResult:
			v, ok := gotMap[key]
			if !ok {
				if runErr == nil {
					res.Problems = append(res.Problems, Problem{s.checkPos, fmt.Sprintf("`%s` was never evaluated", s.check.Code)})
				}
				continue
			}
			render, _ := v.AsString()
			render = strings.TrimSuffix(strings.TrimPrefix(render, "["), "]")
			res.Checks = append(res.Checks, Check{Pos: s.checkPos, Kind: LineResult, Code: s.check.Code,
				Want: s.check.Render, Got: render, OK: render == s.check.Render})
			if !typed[k] {
				continue
			}
			if ex.Module == "" && !ex.isOwnReceiver((*core.Dict)(recvs.Ptr).Elements[key]) {
				continue // a call of a same-named member of another type, or of another module's function
			}
			val := (*core.Dict)(vals.Ptr).Elements[key]
			holds, err := ResultHolds(ex.Callable, val)
			if err != nil {
				res.Problems = append(res.Problems, Problem{s.checkPos, fmt.Sprintf("the declared result %s: %v", ex.Callable.Result, err)})
				continue
			}
			res.Checks = append(res.Checks, Check{Pos: s.checkPos, Kind: LineResultType, Code: s.check.Code,
				Want: ex.Callable.Result, Got: resultTypeText(ex.Callable, val), OK: holds})
		case LineError:
			v, ok := errMap[key]
			if !ok {
				if runErr == nil {
					res.Problems = append(res.Problems, Problem{s.checkPos, fmt.Sprintf("`%s` was never run", s.check.Code)})
				}
				continue
			}
			c := Check{Pos: s.checkPos, Kind: LineError, Code: s.check.Code, Want: s.check.ErrKind}
			raised := v.Type != value.Undefined
			if raised {
				e := (*core.Array)(v.Ptr).Elements[0]
				c.Got, c.Error = nonErrorRaise, e.String()
				if e.Type == value.Error {
					c.Got = (*core.Error)(e.Ptr).Kind
				}
			}
			c.OK = raised && c.Got == c.Want
			res.Checks = append(res.Checks, c)
		}
	}
	return res
}

// newVM answers the VM of one example: the hook's, or the default.
func (r Runner) newVM() *vm.VM {
	if r.VM != nil {
		return r.VM()
	}
	machine, err := vm.NewVM(vm.Limits{})
	if err != nil {
		return nil // reported as a Problem, as a hook's nil VM is
	}
	machine.AllowAllModules()
	machine.SetStdin(strings.NewReader("")) // an io example reads an empty input, never the terminal
	machine.SetStdout(&bytes.Buffer{})      // and prints nowhere
	return machine
}

// resultTarget reads the statement of a `// =>` line: an expression (isExpr, its value is checked), or an
// assignment or increment, whose target is checked after it runs (lhs, the target's source; several targets are
// checked as an array).
func resultTarget(code string) (lhs string, isExpr bool, err error) {
	fset := ast.NewFileSet()
	p := parser.NewParser(fset.AddFile("(stmt)", -1, len(code)), []byte(code), nil)
	file, err := p.ParseFile()
	if err != nil {
		return "", false, err
	}
	if len(file.Stmts) != 1 {
		return "", false, fmt.Errorf("one statement expected, found %d", len(file.Stmts))
	}
	switch s := file.Stmts[0].(type) {
	case *statement.Expression:
		return "", true, nil
	case *statement.IncDec:
		return s.Expr.String(), false, nil
	case *statement.Assign:
		var targets []string
		for _, e := range s.LHS {
			if t, ok := e.(*expression.UnpackTarget); ok {
				e = t.Name // ?b, ...b: the bound name is checked
			}
			targets = append(targets, e.String())
		}
		if len(targets) == 1 {
			return targets[0], false, nil
		}
		return "[" + strings.Join(targets, ", ") + "]", false, nil
	}
	return "", false, fmt.Errorf("an expression or an assignment expected")
}

// mainLine answers the line of the first "(main):L" position in an error message, or 0.
func mainLine(msg string) int {
	if m := mainPos.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

var mainPos = regexp.MustCompile(`\(main\):(\d+)`)

// where renders an example line's position as file:line.
func where(pos gotoken.Position) string {
	return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
}

// resultCall reports whether a `// =>` statement is a call the result check holds to the declaration the example
// documents — the statement is one expression, a call of the declaration's name: `x.name(…)` for a member and a
// module function, `name(…)` for a builtin — and, for a member and a module function, answers the byte offsets of the
// receiver expression in code (recv[1] is 0 for a builtin). The doc of a type, a module or the builtins block
// documents no declaration (Callable nil): nothing to check.
func (ex Example) resultCall(code string) (recv [2]int, ok bool) {
	c := ex.Callable
	if c == nil {
		return recv, false
	}
	fset := ast.NewFileSet()
	file := fset.AddFile("(stmt)", -1, len(code))
	p := parser.NewParser(file, []byte(code), nil)
	parsed, err := p.ParseFile()
	if err != nil || len(parsed.Stmts) != 1 {
		return recv, false
	}
	s, isExpr := parsed.Stmts[0].(*statement.Expression)
	if !isExpr {
		return recv, false
	}
	switch e := s.Expr.(type) {
	case *expression.MethodCall:
		if ex.Type == "" && ex.Module == "" || e.MethodName != c.Name || e.Soft {
			return recv, false
		}
		return [2]int{file.Offset(e.Object.Pos()), file.Offset(e.Object.End())}, true
	case *expression.Call:
		id, isIdent := e.Func.(*expression.Identifier)
		return recv, isIdent && ex.Type == "" && ex.Module == "" && id.Name == c.Name
	}
	return recv, false
}

// isOwnReceiver reports whether a recorded receiver makes the call one of the documented declaration: for a member, a
// value of the member's type; a builtin has none. A module function's receiver is decided from the source
// (receiverModule): a module is no value.
func (ex Example) isOwnReceiver(recv core.Value) bool {
	if ex.Type != "" {
		s, err := core.NewTypeSet(false, ex.Type)
		return err == nil && slices.ContainsFunc(s.Members, func(m core.TypeMember) bool { return m.Has(recv.Type) })
	}
	return true
}

// noteModuleName records in modules the module name a statement declares, `m := import("x")` or `module m =
// import("x")`; a statement declaring the name otherwise drops it.
func noteModuleName(code string, modules map[string]string) {
	fset := ast.NewFileSet()
	file := fset.AddFile("(stmt)", -1, len(code))
	parsed, err := parser.NewParser(file, []byte(code), nil).ParseFile()
	if err != nil || len(parsed.Stmts) != 1 {
		return
	}
	a, ok := parsed.Stmts[0].(*statement.Assign)
	if !ok || len(a.LHS) != 1 || len(a.RHS) != 1 {
		return
	}
	name := ""
	switch t := a.LHS[0].(type) {
	case *expression.Identifier:
		name = t.Name
	case *expression.UnpackTarget:
		name = t.Name.Name
	}
	if name == "" {
		return
	}
	delete(modules, name)
	if imp, ok := unparenExpr(a.RHS[0]).(*expression.Import); ok {
		modules[name] = imp.ModuleName
	}
}

// receiverModule answers the module a call's receiver, written code, reads through: the import in place, or a module
// name the block declared (modules); "" for anything else.
func receiverModule(code string, modules map[string]string) string {
	fset := ast.NewFileSet()
	file := fset.AddFile("(recv)", -1, len(code))
	parsed, err := parser.NewParser(file, []byte(code), nil).ParseFile()
	if err != nil || len(parsed.Stmts) != 1 {
		return ""
	}
	s, ok := parsed.Stmts[0].(*statement.Expression)
	if !ok {
		return ""
	}
	switch e := unparenExpr(s.Expr).(type) {
	case *expression.Import:
		return e.ModuleName
	case *expression.Identifier:
		return modules[e.Name]
	}
	return ""
}

// unparenExpr answers e without the parentheses written around it.
func unparenExpr(e ast.Expression) ast.Expression {
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			return e
		}
		e = p.Expr
	}
}

// ResultHolds reports whether v is of the result c declares — its value is of a listed type, as is (a result is
// never converted): one result is the value itself (`undefined` declares that there is none; a `?` result may be
// undefined; `any` holds every value); several are an array of as many elements, each of its result's type. An
// unknown type name is an error: the reference names a type this program has not registered. It is the rule of the
// LineResultType check, for a test that checks a native's results itself (Kavun's type probe does). A declaration
// with no Results (which reference.Read refuses) is an error.
func ResultHolds(c *reference.Callable, v core.Value) (bool, error) {
	if len(c.Results) == 0 {
		return false, fmt.Errorf("%s declares no results", c.Name)
	}
	if len(c.Results) == 1 {
		return valueHolds(c.Results[0], v)
	}
	xs, ok := v.AsArray()
	if v.Type != value.Array || !ok || len(xs) != len(c.Results) {
		return false, nil
	}
	for i, r := range c.Results {
		if ok, err := valueHolds(r, xs[i]); !ok || err != nil {
			return false, err
		}
	}
	return true, nil
}

// valueHolds reports whether v is of one declared result's type.
func valueHolds(r reference.Result, v core.Value) (bool, error) {
	if r.Type == "undefined" {
		return v.Type == value.Undefined, nil
	}
	s, err := core.NewTypeSet(r.Soft, strings.Split(r.Type, " | ")...)
	if err != nil {
		return false, err
	}
	if s.Any || s.Soft && v.Type == value.Undefined {
		return true, nil
	}
	return slices.ContainsFunc(s.Members, func(m core.TypeMember) bool { return m.Has(v.Type) }), nil
}

// resultTypeText names v's type as a declaration writes it, for a failing result check; for several results the
// array's elements too (`array [int, string]`).
func resultTypeText(c *reference.Callable, v core.Value) string {
	name := func(v core.Value) string {
		if n := core.StaticTypeName(v.Type); n != "" {
			return n
		}
		return v.TypeName()
	}
	if len(c.Results) == 1 || v.Type != value.Array {
		return name(v)
	}
	xs, _ := v.AsArray()
	names := make([]string, len(xs))
	for i, x := range xs {
		names[i] = name(x)
	}
	return name(v) + " [" + strings.Join(names, ", ") + "]"
}
