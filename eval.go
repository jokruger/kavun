package kavun

import (
	"context"
	"fmt"
	"strings"

	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/vm"
)

// Eval compiles and executes given expr with params, and returns an evaluated value.
// Argument `expr` must be an expression. Otherwise it will fail to compile.
// Expression must not use or define variable "__res__" as it's reserved for the internal usage.
// Each key of params is the NAME of an untyped binding (a typed declaration, `int limit`, is refused: compile a
// Script for typed bindings).
// The expression runs on a fresh VM with the default limits unless an option sets others (WithLimits); its time is
// bounded by ctx.
func Eval(ctx context.Context, expr string, params map[string]any, opts ...EvalOption) (any, error) {
	var o evalOptions
	for _, opt := range opts {
		opt(&o)
	}

	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("empty expression")
	}

	script := NewScript([]byte(fmt.Sprintf("__res__ = (%s)", expr)), "__res__")
	for pk := range params {
		if name, ts, err := compiler.ParseBinding(pk); err != nil {
			return nil, fmt.Errorf("script compile: %w", err)
		} else if name != pk || ts != nil {
			return nil, fmt.Errorf("script compile: param %q is no name: Eval binds names only", pk)
		}
		script.AddBindings(pk)
	}

	compiled, err := script.Compile()
	if err != nil {
		return nil, fmt.Errorf("script compile: %w", err)
	}
	for k, v := range params {
		nv, err := ValueOf(v)
		if err != nil {
			return nil, fmt.Errorf("convert param %q: %w", k, err)
		}
		compiled.Set(k, nv)
	}

	machine, err := vm.NewVM(o.limits)
	if err != nil {
		return nil, err
	}
	// Answered unchanged: a *RuntimeError reaches the caller with its kind, severity, payload and trace intact.
	if err := compiled.RunContext(ctx, machine); err != nil {
		return nil, err
	}
	return compiled.Get("__res__")
}

// EvalOption configures one Eval call.
type EvalOption func(*evalOptions)

type evalOptions struct {
	limits vm.Limits
}

// WithLimits runs the expression with the limits l (vm.Limits; a zero field takes its default). A negative field
// makes Eval answer the host error NewVM answers.
func WithLimits(l Limits) EvalOption {
	return func(o *evalOptions) { o.limits = l }
}
