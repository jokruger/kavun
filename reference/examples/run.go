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
	// level, an assignment mode. The runner owns the source and the bindings (the harness's own), so the hook must
	// not call SetSource, SetBindings or AddBindings, and host values cannot be bound; a binding the harness cannot
	// set is reported as a Problem. nil: s.AllowAllModules().
	Script func(s *kavun.Script)
	// VM answers a fresh VM for each example (a nil VM is reported as a Problem). nil: vm.NewVM(vm.DefaultMaxFrames,
	// vm.DefaultStackSize) with every module granted, an empty standard input and the standard output discarded.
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
// "(a raise of a non-error value)" for a raise of anything but an error) and Error the raised value's render.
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
	case c.OK:
		return head + " => " + c.Want
	case c.Kind == LineError && c.Got == "":
		return fmt.Sprintf("%s\n\texpected: raises %s\n\tactual:   does not raise", head, c.Want)
	case c.Kind == LineError:
		return fmt.Sprintf("%s\n\texpected: raises %s\n\tactual:   raises %s: %s", head, c.Want, c.Got, c.Error)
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
const (
	docGot = "__doc_got"
	docErr = "__doc_err"
	docTry = "__doc_try := func(f) r { defer func() { e := recover(); if e != undefined { r = [e] } }(); f() }"
)

// nonErrorRaise is the kind a Check reports for a raise of a value that is not an error.
const nonErrorRaise = "(a raise of a non-error value)"

// Run runs one example as one instrumented script and answers its checks and problems. A NoRun block is not run:
// its Result is empty. The script is the example with each `// =>` statement's value recorded into __doc_got and
// each `// Error:` statement run under __doc_try into __doc_err — one script line per example line (plus the
// harness line on top), so a compile or run error maps back to the example's file:line. The block keeps the
// semantics of one script: its statements are compiled and run together, in order, so variables, functions and
// `defer` behave as written; a multi-line statement is the run of lines up to the one that balances its brackets.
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
	for k, s := range stmts {
		codes := slices.Clone(s.codes)
		last := len(codes) - 1
		key := strconv.Quote(strconv.Itoa(k))
		switch s.check.Kind {
		case LineResult:
			lhs, isExpr, err := resultTarget(strings.Join(codes, "\n"))
			if err != nil {
				res.Problems = append(res.Problems, Problem{s.lines[last].pos, fmt.Sprintf("`%s // => …`: %v", s.check.Code, err)})
				continue
			}
			if isExpr {
				codes[0] = docGot + "[" + key + "] = format([(" + codes[0]
				codes[last] += ")])"
			} else {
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

	// at maps a line of the instrumented script back to the example line
	at := func(n int) gotoken.Position {
		if n >= 1 && n <= len(srcPos) {
			return srcPos[n-1]
		}
		return ex.pos(ex.Block.Line)
	}

	script := kavun.NewScript([]byte(strings.Join(src, "\n")), docGot, docErr)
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
	for _, b := range []struct {
		name string
		v    core.Value
	}{{docGot, got}, {docErr, errsGot}} {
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
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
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
