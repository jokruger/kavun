package mymod_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/vm"

	"example.com/kavunembed/gadget"
	"example.com/kavunembed/mymod"
)

// TestEmbedded runs a script over the generated code: the names bound, the type's table and the module registered.
func TestEmbedded(t *testing.T) {
	if member.Lookup("double") != gadget.MemberDouble || member.Lookup("label") != gadget.MemberLabel {
		t.Fatalf("names not bound: double %d, label %d", member.Lookup("double"), member.Lookup("label"))
	}
	src := `
m := import("mymod")
out = [g.double(), g.len(), m.double(4), m.label, g.double]
`
	s := kavun.NewScript([]byte(src), "g", "out")
	c, err := s.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Set("g", gadget.New(21)); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(defaultVM(t)); err != nil {
		t.Fatal(err)
	}
	out, err := c.Get("out")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), `[42, 21, 8, "embedded", <bound-member:gadget.double/0>]`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

// TestDoubleRefusesNonInt: a non-int argument raises invalid_argument_type, never a silent zero.
func TestDoubleRefusesNonInt(t *testing.T) {
	c, err := kavun.NewScript([]byte(`import("mymod").double("x")`)).Compile()
	if err != nil {
		t.Fatal(err)
	}
	err = c.Run(defaultVM(t))
	var re *kavun.RuntimeError
	if !errors.As(err, &re) || re.Kind != errs.KindInvalidArgumentType {
		t.Fatalf("got %v, want an %s error", err, errs.KindInvalidArgumentType)
	}
}

// TestDeclaredResults: a function declared by a function header answers its result declaration through its
// descriptor, as a builtin-function value and as a bound member of the module.
func TestDeclaredResults(t *testing.T) {
	c, err := kavun.NewScript([]byte(`m := import("mymod"); out = [m.gadget, m.abs]`), "out").Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(defaultVM(t)); err != nil {
		t.Fatal(err)
	}
	out, _ := c.Get("out")
	fns, _ := out.AsArray()
	for i, want := range []string{"gadget", "int"} {
		fi, ok := fns[i].FuncInfo()
		if !ok || fi.Result != want || fi.Sig.Template() == "" {
			t.Errorf("function %d: FuncInfo %+v, want the result %q", i, fi, want)
		}
	}
}

// TestModuleEnum: the module's own enum is named by its module — in type position as written, its elements through
// the module — and travels in bytecode by reference: a decoded script's element is the registered one.
func TestModuleEnum(t *testing.T) {
	src := `m := import("mymod")
mymod.shade s = m.reverse(m.shade.light)
out = [s, s is mymod.shade, string(s), array(m.shade).len(), m.shade("light")]`
	c, err := kavun.NewScript([]byte(src), "out").Compile()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := c.Encode(&buf, nil); err != nil {
		t.Fatal(err)
	}
	d, err := kavun.DecodeCompiled(&buf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Run(defaultVM(t)); err != nil {
		t.Fatal(err)
	}
	out, _ := d.Get("out")
	if got, want := out.String(), `[mymod.shade.dark, true, "dark", 2, mymod.shade.light]`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	xs, _ := out.AsArray()
	if e, ok := core.EnumOf(xs[0]); !ok || e != mymod.Shade {
		t.Fatalf("the decoded element is not of the registered enum: %v", xs[0])
	}
}

// defaultVM answers a VM with the default limits.
func defaultVM(t *testing.T) *vm.VM {
	t.Helper()
	m, err := vm.NewVM(vm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}
