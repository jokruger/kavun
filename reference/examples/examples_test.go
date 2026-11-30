package examples_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/reference"
	"github.com/jokruger/kavun/reference/examples"
	"github.com/jokruger/kavun/vm"
)

// TestClassifyLine: the example convention — `// =>` is a result check, `// Error:` a raise check, any other comment
// prose — with the comment found outside string, character and raw-string literals.
func TestClassifyLine(t *testing.T) {
	type lc = examples.LineCheck
	const (
		code   = examples.LineCode
		result = examples.LineResult
		raise  = examples.LineError
	)
	cases := []struct {
		line string
		want lc
	}{
		{`x := 1`, lc{Kind: code, Code: "x := 1"}},
		{`[1].len()   // => 1`, lc{Kind: result, Code: "[1].len()", Comment: "=> 1", Render: "1"}},
		{`[1].push([2])   // => [1, [2]] — the pair stays a pair`, lc{Kind: result, Code: "[1].push([2])", Comment: "=> [1, [2]] — the pair stays a pair", Render: "[1, [2]]"}},
		{`"a // b" + "c"   // => "a // bc"`, lc{Kind: result, Code: `"a // b" + "c"`, Comment: `=> "a // bc"`, Render: `"a // bc"`}},
		{"`//` + '/'   // => \"///\"", lc{Kind: result, Code: "`//` + '/'", Comment: `=> "///"`, Render: `"///"`}},
		{`f"{d["k"]}//"   // => "v//"`, lc{Kind: result, Code: `f"{d["k"]}//"`, Comment: `=> "v//"`, Render: `"v//"`}},
		{`x   // =>`, lc{Kind: result, Code: "x", Comment: "=>", Render: ""}},
		{`x   // =>1`, lc{Kind: code, Code: "x", Comment: "=>1"}},
		{`1 / 0   // Error: division_by_zero`, lc{Kind: raise, Code: "1 / 0", Comment: "Error: division_by_zero", ErrKind: "division_by_zero"}},
		{`[].first()   // Error: invalid_value: (first) empty sequence`, lc{Kind: raise, Code: "[].first()", Comment: "Error: invalid_value: (first) empty sequence", ErrKind: "invalid_value"}},
		{`"x".int()   // Error: conversion — the parse`, lc{Kind: raise, Code: `"x".int()`, Comment: "Error: conversion — the parse", ErrKind: "conversion"}},
		{`f(x)   // the callback runs once`, lc{Kind: code, Code: "f(x)", Comment: "the callback runs once"}},
		{`// a whole-line comment`, lc{Kind: code, Code: "", Comment: "a whole-line comment"}},
		{`x   // raises — prose, not the convention`, lc{Kind: code, Code: "x", Comment: "raises — prose, not the convention"}},
	}
	for _, c := range cases {
		if got := examples.ClassifyLine(c.line); got != c.want {
			t.Errorf("ClassifyLine(%q)\n got  %+v\n want %+v", c.line, got, c.want)
		}
	}
}

// TestAll: every example block of a reference, in order — types (root block, then members), builtins (root block,
// then functions), modules (root block, functions, constants) — with its owner and its declaration's file; text
// blocks left out, NoRun blocks kept.
func TestAll(t *testing.T) {
	ex := func(code string, line int) reference.Doc {
		return reference.Doc{{Kind: reference.BlockText, Markdown: "prose"}, {Kind: reference.BlockExample, Code: code, Line: line}}
	}
	ref := &reference.Reference{
		Types: []reference.Type{{Name: "gizmo", Pos: reference.Pos{File: "g.go", Line: 1}, Doc: ex("t", 2),
			Members: []reference.Callable{{Name: "spin", Pos: reference.Pos{File: "gm.go", Line: 5}, Doc: ex("m", 3)}}}},
		Builtins: &reference.Builtins{Pos: reference.Pos{File: "b.go"}, Doc: ex("b", 4),
			Functions: []reference.Callable{{Name: "len", Pos: reference.Pos{File: "b.go"}, Doc: reference.Doc{{Kind: reference.BlockExample, Code: "f", Line: 5, NoRun: true}}}}},
		Modules: []reference.Module{{Name: "mod", Pos: reference.Pos{File: "m.go"}, Doc: ex("mo", 6),
			Functions: []reference.Callable{{Name: "f", Pos: reference.Pos{File: "m.go"}, Doc: ex("mf", 7)}},
			Constants: []reference.Constant{{Name: "c", Pos: reference.Pos{File: "c.go"}, Doc: ex("mc", 8)}}}},
	}
	var got []string
	for _, e := range examples.All(ref) {
		got = append(got, e.String()+" "+e.Block.Code)
	}
	want := []string{
		"g.go:2 (type gizmo) t", "gm.go:3 (member gizmo.spin) m", "b.go:4 (builtins) b", "b.go:5 (builtin len) f",
		"m.go:6 (module mod) mo", "m.go:7 (fn mod.f) mf", "c.go:8 (const mod.c) mc",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// example builds an example of file x.go whose code starts on line 10.
func example(code string) examples.Example {
	return examples.Example{Owner: "member x.y", File: "x.go", Block: reference.Block{Kind: reference.BlockExample, Code: code, Line: 10}}
}

// strs renders a result's problems and checks, one per line, failing checks with their expected and actual value.
func strs(r examples.Result) string {
	var out []string
	for _, p := range r.Problems {
		out = append(out, p.String())
	}
	for _, c := range r.Checks {
		out = append(out, c.String())
	}
	return strings.Join(out, "\n")
}

// TestRun: one example's checks and problems, each at the example line it maps to.
func TestRun(t *testing.T) {
	cases := []struct {
		name, code string
		checks     int    // the number of checks evaluated
		failed     bool   // Result.Failed
		want       string // strs(result)
	}{
		{"result", "x := [1, 2]\nx.len()   // => 2 — a note", 1, false,
			"x.go:11: `x.len()` => 2"},
		{"assignment target", "x := 1\nx += 2   // => 3\ny, z := 1, 2   // => [1, 2]", 2, false,
			"x.go:11: `x += 2` => 3\nx.go:12: `y, z := 1, 2` => [1, 2]"},
		{"render as an element", `"ab"   // => "ab"`, 1, false,
			"x.go:10: `\"ab\"` => \"ab\""},
		{"render taken when the line runs", "a := [1]\na   // => [1]\na.push_in_place(2)\na   // => [1, 2]", 2, false,
			"x.go:11: `a` => [1]\nx.go:13: `a` => [1, 2]"},
		{"wrong render", "1 + 1   // => 3", 1, true,
			"x.go:10: `1 + 1`\n\texpected: 3\n\tactual:   2"},
		{"error", "1 / 0   // Error: division_by_zero: the text is prose", 1, false,
			"x.go:10: `1 / 0` raises division_by_zero"},
		{"error does not raise", "1 / 1   // Error: division_by_zero", 1, true,
			"x.go:10: `1 / 1`\n\texpected: raises division_by_zero\n\tactual:   does not raise"},
		{"error with no kind does not raise", "1 / 1   // Error:", 1, true,
			"x.go:10: `1 / 1`\n\texpected: raises \n\tactual:   does not raise"},
		{"wrong error kind", "1 / 0   // Error: conversion", 1, true,
			"x.go:10: `1 / 0`\n\texpected: raises conversion\n\tactual:   raises division_by_zero: error(\"division by zero\")"},
		{"the script goes on after an expected raise", "1 / 0   // Error: division_by_zero\n2   // => 2", 2, false,
			"x.go:10: `1 / 0` raises division_by_zero\nx.go:11: `2` => 2"},
		{"multi-line statement", "x := [\n\t1,\n\t2,\n].len()   // => 2", 1, false,
			"x.go:13: `].len()` => 2"},
		{"comment-only check line", "x := [1, 2, 3].map(func(v) { return v * 2 })\n// => [2, 4, 6]", 1, false,
			"x.go:11: `x := [1, 2, 3].map(func(v) { return v * 2 })` => [2, 4, 6]"},
		{"comment-only check line after a multi-line statement", "f := func() {\n\treturn 1 / 0\n}\nf()\n// Error: division_by_zero", 1, false,
			"x.go:14: `f()` raises division_by_zero"},
		{"compile error", "x := 1\ny := nope + x\nx   // => 1", 0, true,
			"x.go:11: does not compile: Compile Error: unresolved reference 'nope'\n\tat (main):3:6"},
		{"run error", "x := 1\ny := x / 0\nx   // => 1", 0, true,
			"x.go:11: raises division_by_zero: division by zero"},
		{"run error inside a function maps to the outermost statement", "f := func(d) {\n\treturn 1 / d\n}\nx := 2   // => 2\nf(0)\nx   // => 2", 1, true,
			"x.go:14: raises division_by_zero: division by zero\nx.go:13: `x := 2` => 2"},
		{"check comment inside a multi-line statement", "x := [\n\t1,   // => 1\n]", 0, true,
			"x.go:11: a check comment inside a multi-line statement: put it on the line that ends the statement"},
		{"check line with no statement", "// => 1\nx := 1", 0, true,
			"x.go:10: a check comment with no statement to check: put it on the statement's last line, or alone right after it"},
		{"check line after a checked statement", "x := 1   // => 1\n// => 1", 0, true,
			"x.go:11: a check comment with no statement to check: put it on the statement's last line, or alone right after it"},
		{"unbalanced brackets", "x := 1\ny := [1,\n\t2", 0, true,
			"x.go:11: the example ends inside a statement (unbalanced brackets)"},
		{"a result check on a statement that is no expression", "for i := 0; i < 1; i++ {}   // => 1", 0, true,
			"x.go:10: `for i := 0; i < 1; i++ {} // => …`: an expression or an assignment expected"},
		{"no checks", "x := 1\nx += 1", 0, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := examples.Runner{}.Run(example(c.code))
			if got := strs(r); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
			if len(r.Checks) != c.checks || r.Failed() != c.failed {
				t.Errorf("checks %d, failed %v; want %d, %v", len(r.Checks), r.Failed(), c.checks, c.failed)
			}
		})
	}
}

// TestRunCheckFields: a check's fields — Want and Got are the renders of a result check, the kinds of an error
// check, with the raised value's render beside.
func TestRunCheckFields(t *testing.T) {
	r := examples.Runner{}.Run(example("1 + 1   // => 3\n1 / 0   // Error: conversion\n1   // Error: conversion"))
	if len(r.Checks) != 3 || len(r.Problems) != 0 {
		t.Fatalf("unexpected result:\n%s", strs(r))
	}
	want := []examples.Check{
		{Kind: examples.LineResult, Code: "1 + 1", Want: "3", Got: "2"},
		{Kind: examples.LineError, Code: "1 / 0", Want: "conversion", Got: "division_by_zero", Error: `error("division by zero")`},
		{Kind: examples.LineError, Code: "1", Want: "conversion"},
	}
	for i, c := range r.Checks {
		w := want[i]
		w.Pos = c.Pos
		if c != w || c.Pos.Filename != "x.go" || c.Pos.Line != 10+i {
			t.Errorf("check %d: got %+v, want %+v at x.go:%d", i, c, w, 10+i)
		}
	}
}

// TestRunNoRun: a NoRun block is not run; its result is empty.
func TestRunNoRun(t *testing.T) {
	ex := example("nope(   // => 1")
	ex.Block.NoRun = true
	if r := (examples.Runner{}).Run(ex); len(r.Checks) != 0 || len(r.Problems) != 0 || r.Failed() {
		t.Fatalf("a norun block ran: %+v", r)
	}
}

// TestRunnerHooks: the Script hook replaces the default grant, the VM hook supplies the VM (its grant and streams),
// and the timeout bounds a run.
func TestRunnerHooks(t *testing.T) {
	world := example(`import("os")   // Error: nothing — the grant refuses before`)

	// the Script hook grants nothing: the compiler refuses the world module
	r := examples.Runner{Script: func(s *kavun.Script) { s.SetAllowedModules() }}.Run(world)
	if len(r.Problems) != 1 || !strings.Contains(r.Problems[0].Message, "does not compile") || !strings.Contains(r.Problems[0].Message, "os") {
		t.Errorf("Script hook: got\n%s", strs(r))
	}

	// the VM hook's VM grants the pure modules only: the run refuses the world module
	r = examples.Runner{VM: func() *vm.VM { return vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize) }}.Run(world)
	if len(r.Problems) != 1 || !strings.HasPrefix(r.Problems[0].String(), "x.go:10: raises module_not_allowed") {
		t.Errorf("VM hook: got\n%s", strs(r))
	}

	// the VM hook's streams are the example's
	var out bytes.Buffer
	r = examples.Runner{VM: func() *vm.VM {
		m := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
		m.AllowAllModules()
		m.SetStdout(&out)
		return m
	}}.Run(example(`import("io").print("hi")`))
	if r.Failed() || out.String() != "hi\n" {
		t.Errorf("VM hook streams: output %q, result\n%s", out.String(), strs(r))
	}

	// the timeout stops a run that does not end
	start := time.Now()
	r = examples.Runner{Timeout: 50 * time.Millisecond}.Run(example("for {}"))
	if len(r.Problems) != 1 || !strings.Contains(r.Problems[0].Message, "context deadline exceeded") || time.Since(start) > 5*time.Second {
		t.Errorf("timeout: got\n%s", strs(r))
	}

	// a Script hook that changes the bindings: the harness cannot bind its own, a problem rather than a panic
	r = examples.Runner{Script: func(s *kavun.Script) { s.SetBindings() }}.Run(example("x := 1"))
	if len(r.Problems) != 1 || !strings.HasPrefix(r.Problems[0].String(), "x.go:10: the harness cannot bind") {
		t.Errorf("SetBindings hook: got\n%s", strs(r))
	}

	// a VM hook that answers no VM: a problem rather than a panic
	r = examples.Runner{VM: func() *vm.VM { return nil }}.Run(example("x := 1"))
	if len(r.Problems) != 1 || r.Problems[0].String() != "x.go:10: the VM hook answered no VM" {
		t.Errorf("nil VM hook: got\n%s", strs(r))
	}
}
