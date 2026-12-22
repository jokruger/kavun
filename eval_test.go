package kavun_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/require"
)

func TestEval(t *testing.T) {
	t.Parallel()
	eval := func(expr string, params map[string]any, expected any) {
		e, err := kavun.ValueOf(expected)
		require.NoError(t, err)
		ctx := context.Background()
		actual, err := kavun.Eval(ctx, expr, params)
		require.NoError(t, err)
		require.Equal(t, e, actual)
	}

	eval(`undefined`, nil, nil)
	eval(`1`, nil, int64(1))
	eval(`19 + 23`, nil, int64(42))
	eval(`"foo bar"`, nil, "foo bar")
	eval(`[1, 2, 3][1]`, nil, int64(2))

	eval(
		`5 + p`,
		map[string]any{
			"p": 7,
		},
		int64(12),
	)
	eval(
		`"seven is " + p.string()`,
		map[string]any{
			"p": 7,
		},
		"seven is 7",
	)
	eval(
		`a.string() + b`,
		map[string]any{
			"a": 7,
			"b": " is seven",
		},
		"7 is seven",
	)

	// a key is the name of an untyped binding: a typed declaration and a string that is no name are refused
	for key, want := range map[string]string{
		"int p":  `script compile: param "int p" is no name: Eval binds names only`,
		"any p":  `script compile: param "any p" is no name: Eval binds names only`,
		"my-var": `script compile: host: binding "my-var": neither a name nor a typed declaration (int limit)`,
	} {
		_, err := kavun.Eval(context.Background(), `1`, map[string]any{key: 7})
		require.True(t, err != nil && err.Error() == want, "%s: %v", key, err)
	}

	eval(
		`if a then "success" else "fail"`,
		map[string]any{
			"a": 1,
		},
		"success",
	)

	// f-strings
	eval(`f""`, nil, "")
	eval(`f"hello"`, nil, "hello")
	eval(`f"hello, {name}"`, map[string]any{"name": "world"}, "hello, world")
	eval(`f"a={x} b={y}"`, map[string]any{"x": 1, "y": 2}, "a=1 b=2")
	eval(`f"pi={pi:.2f}"`, map[string]any{"pi": 3.14159}, "pi=3.14")
	eval(`f"int={n:5d}"`, map[string]any{"n": 42}, "int=   42")
	eval(`f"{{literal}}"`, nil, "{literal}")
	eval(`f"{x+y}"`, map[string]any{"x": 1, "y": 2}, "3")
	eval(`f"{x:}{y:}"`, map[string]any{"x": 1, "y": 2}, "12")
	eval(`f"prefix"`, nil, "prefix")
	eval(`f"{n}!"`, map[string]any{"n": 42}, "42!")
	eval(`f"{a}-{b}-{c}"`, map[string]any{"a": 1, "b": 2, "c": 3}, "1-2-3")

	// f-strings with dynamic format specs (Python-style nested `{...}` in fspec)
	eval(`f"[{v:{w}.{p}f}]"`, map[string]any{"v": 3.14159, "w": 10, "p": 3}, "[     3.142]")
	eval(`f"[{v:>{w}.{p}f}]"`, map[string]any{"v": 3.14159, "w": 10, "p": 3}, "[     3.142]")
	eval(`f"[{n:{fill}{align}{w}}]"`, map[string]any{"n": 42, "fill": "*", "align": ">", "w": 10}, "[********42]")
	eval(`f"[{n:0{w}d}]"`, map[string]any{"n": 7, "w": 4}, "[0007]")
	eval(`f"[{n:{w}d}]"`, map[string]any{"n": 7, "w": 5}, "[    7]")
	eval(`f"[{n:{w*2}d}]"`, map[string]any{"n": 1, "w": 3}, "[     1]")
	// mix of static and dynamic interpolations in same f-string
	eval(`f"a={x} b={y:{w}d}"`, map[string]any{"x": 1, "y": 2, "w": 4}, "a=1 b=   2")
	// runtime spec built from a single full-text variable
	eval(`f"[{n:{spec}}]"`, map[string]any{"n": 42, "spec": "05d"}, "[00042]")
	// `{{` / `}}` escapes inside a dynamic spec collapse to literal braces in the runtime spec text
	eval(`f"[{x:{w}}]"`, map[string]any{"x": "ab", "w": 5}, "[ab   ]")
}

// TestEvalWithLimits: the option's limits are the run's; a negative field is the host error NewVM answers.
func TestEvalWithLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expr := `func() { f := func(n) { return if n == 0 then 0 else 1 + f(n - 1) }; return f(50) }()`
	got, err := kavun.Eval(ctx, expr, nil)
	require.NoError(t, err)
	fifty, err := kavun.ValueOf(int64(50))
	require.NoError(t, err)
	require.Equal(t, fifty, got)

	_, err = kavun.Eval(ctx, expr, nil, kavun.WithLimits(kavun.Limits{MaxFrames: 8}))
	var rt *kavun.RuntimeError
	require.True(t, errors.As(err, &rt), "%v", err)
	require.Equal(t, errs.KindStackOverflow, rt.Kind)

	_, err = kavun.Eval(ctx, `1`, nil, kavun.WithLimits(kavun.Limits{StackSize: -1}))
	var e *errs.Error
	require.True(t, errors.As(err, &e), "%v", err)
	require.Equal(t, errs.KindHost, e.Kind)
}
