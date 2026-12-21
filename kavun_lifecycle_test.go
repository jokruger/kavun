package kavun_test

import (
	"testing"
)

func TestLifecycle(t *testing.T) {
	t.Parallel()
	t.Run("Return_LocalComputedString", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func(a, b) {
			r := a + b
			return r
		}
		out = mk("hello_", "world")
	`, nil, "hello_world")
	})

	t.Run("Return_LocalAfterReassign", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func() {
			r := "init"
			r = r + "_step1"
			r = r + "_step2"
			return r
		}
		out = mk()
	`, nil, "init_step1_step2")
	})

	t.Run("Return_ArgUnchanged", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		id := func(x) { return x }
		out = id("hello_" + "world")
	`, nil, "hello_world")
	})

	t.Run("Return_ArgThroughDeepCallChain", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		a := func(v) { return v }
		b := func(v) { return a(v) }
		c := func(v) { return b(v) }
		d := func(v) { return c(v) }
		e := func(v) { return d(v) }
		out = e("dyn_" + "string")
	`, nil, "dyn_string")
	})

	t.Run("Builtin_StringReturnsArg", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "abc" + "def"
		r := string(s)
		out = r + "_tail"
	`, nil, "abcdef_tail")
	})

	t.Run("Builtin_BytesReturnsArg", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		b := bytes("xyz" + "qwe")
		r := bytes(b)
		out = string(r)
	`, nil, "xyzqwe")
	})

	t.Run("Method_ArrayArrayReturnsSelf", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		a := [1, 2, 3]
		b := a.array()
		out = b.len()
	`, nil, int64(3))
	})

	t.Run("Method_DictDictReturnsSelf", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		d := dict({a: 1, b: 2})
		d2 := d.copy()
		out = d2.len()
	`, nil, int64(2))
	})

	t.Run("Dict_StoreComputedValue", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		d := {}
		d["k"] = "hello" + "_world"
		out = d["k"]
	`, nil, "hello_world")
	})

	t.Run("Dict_StoreComputedValue_WithPoolPressure", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		d := {}
		d["target"] = "preserve_me_" + "across_allocs"
		spam := []
		for i in range(0, 500, 1) {
			spam = spam.push(string(i) + "_x")
		}
		out = d["target"]
	`, nil, "preserve_me_across_allocs")
	})

	t.Run("Array_StoreComputedValue", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		a := [undefined, undefined, undefined]
		a[1] = "computed_" + "string"
		out = a[1]
	`, nil, "computed_string")
	})

	t.Run("Array_AppendComputed_WithPoolPressure", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		a := []
		a = a.push("first_" + "elem")
		a = a.push("second_" + "elem")
		spam := []
		for i in range(0, 500, 1) {
			spam = spam.push(string(i))
		}
		out = a[0] + "|" + a[1]
	`, nil, "first_elem|second_elem")
	})

	t.Run("Closure_CounterAcrossManyCalls", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func() {
			n := 0
			return func() { n += 1; return n }
		}
		c := mk()
		last := 0
		for i in range(0, 200, 1) { last = c() }
		out = last
	`, nil, int64(200))
	})

	t.Run("Closure_StringFreeVar_Mutation", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func() {
			s := "init"
			return {
				get: func() { return s },
				app: func(t) { s = s + t },
			}
		}
		c := mk()
		c.app("_a")
		c.app("_b")
		c.app("_c")
		out = c.get()
	`, nil, "init_a_b_c")
	})

	t.Run("Closure_NestedReturn", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func(prefix) {
			return func(suffix) {
				return prefix + "_" + suffix
			}
		}
		f := mk("hello")
		spam := []
		for i in range(0, 200, 1) { spam = spam.push(string(i)) }
		out = f("world")
	`, nil, "hello_world")
	})

	t.Run("Closure_RepeatedInvocationInForEach", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		out = ["a", "b", "c", "d", "e"].reduce("", func(acc, v) { return acc + v + "_" })
	`, nil, "a_b_c_d_e_")
	})

	t.Run("TailCall_StringAccumulator", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		loop := func(n, acc) {
			if n == 0 { return acc }
			return loop(n - 1, acc + "x")
		}
		out = loop(50, "start_")
	`, nil, "start_"+repeatString("x", 50))
	})

	t.Run("Iterator_OverFunctionResult", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func() { return ["one_" + "1", "two_" + "2", "three_" + "3"] }
		collected := []
		for x in mk() { collected = collected.push(x) }
		out = collected.len() == 3 && collected[0] == "one_1" && collected[2] == "three_3"
	`, nil, true)
	})

	t.Run("Iterator_OverMethodResult", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "a,b,c,d"
		parts := []
		for p in s.split(",") { parts = parts.push(p + "_x") }
		out = parts.len() == 4 && parts[0] == "a_x" && parts[3] == "d_x"
	`, nil, true)
	})

	t.Run("Iterator_SourceArrayStillUsableAfter", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		a := ["one_" + "1", "two_" + "2"]
		acc := ""
		for x in a { acc = acc + x + "|" }
		out = acc + a[0] + "|" + a[1]
	`, nil, "one_1|two_2|one_1|two_2")
	})

	t.Run("Chain_MethodCallsOnString", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "alpha,beta,gamma"
		out = s.split(",")[1] + "_" + s.split(",")[2]
	`, nil, "beta_gamma")
	})

	t.Run("Chain_SliceOnConcat", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := ("hello_" + "world")[0:5]
		out = s
	`, nil, "hello")
	})

	t.Run("Chain_IndexOnArrayLiteral", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		out = ["a_" + "1", "b_" + "2", "c_" + "3"][1]
	`, nil, "b_2")
	})

	t.Run("Format_DynamicOperand", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "abc" + "def"
		out = f"<{s}>"
	`, nil, "<abcdef>")
	})

	t.Run("Format_ChainedExpression", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "xy" + "zw"
		out = f"len={s.len()}"
	`, nil, "len=4")
	})

	t.Run("Defer_CapturedComputedArg", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		captured := undefined
		log := func(s) { captured = s }
		f := func() {
			s := "deferred_" + "value"
			defer log(s)
		}
		f()
		out = captured
	`, nil, "deferred_value")
	})

	t.Run("Defer_ManyDefersCapturedSeparately", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		log := []
		record := func(s) { log = log.push(s) }
		f := func() {
			for i in range(0, 5, 1) {
				defer record("v_" + string(i))
			}
		}
		f()
		out = log.len() == 5 && log[0] == "v_4" && log[4] == "v_0"
	`, nil, true)
	})

	t.Run("Recover_PayloadString", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		f := func() any res {
			defer func() {
				e := recover()
				if e != undefined {
					res = string(e) + "_caught"
				}
			}()
			raise(error("boom_" + "1"))
		}
		out = f()
	`, nil, "boom_1_caught")
	})

	t.Run("Recover_DeepUnwind", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		inner := func() { raise(error("deep_" + "boom")) }
		mid := func() { inner() }
		outer := func() any res {
			defer func() {
				e := recover()
				if e != undefined { res = string(e) }
			}()
			mid()
		}
		out = outer()
	`, nil, "deep_boom")
	})

	t.Run("Recover_AllocationAfterRecover", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		f := func() any res {
			defer func() {
				e := recover()
				if e != undefined {
					spam := []
					for i in range(0, 200, 1) { spam = spam.push(string(i)) }
					res = string(e) + "_after_spam"
				}
			}()
			raise(error("orig_" + "msg"))
		}
		out = f()
	`, nil, "orig_msg_after_spam")
	})

	t.Run("NamedResult_DeferReadsAndMutates", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		f := func() any res {
			defer func() { res = res + "_deferred" }()
			return "base_" + "value"
		}
		out = f()
	`, nil, "base_value_deferred")
	})

	t.Run("Pop_DiscardedManyCalls", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func(i) { return "v_" + string(i) }
		for i in range(0, 500, 1) { mk(i) }
		final := mk(999)
		out = final
	`, nil, "v_999")
	})

	t.Run("BinaryOp_ChainedConcat", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		out = ("a_" + "1") + ("_b_" + "2") + ("_c_" + "3")
	`, nil, "a_1_b_2_c_3")
	})

	t.Run("Equal_DynamicOperandsReleased", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "hello"
		eq := ("hel" + "lo") == s
		spam := []
		for i in range(0, 200, 1) { spam = spam.push(string(i)) }
		out = eq && s == "hello"
	`, nil, true)
	})

	t.Run("Cond_DynamicConditionReleased", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		s := "preserve_" + "me"
		for i in range(0, 50, 1) {
			if ("a" + string(i)) == "stop" { break }
		}
		out = s
	`, nil, "preserve_me")
	})

	t.Run("Split_ElementsSurvivePoolPressure", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		parts := "alpha,beta,gamma,delta,epsilon".split(",")
		spam := []
		for i in range(0, 500, 1) { spam = spam.push(string(i) + "_pad") }
		out = parts[0] + "|" + parts[4]
	`, nil, "alpha|epsilon")
	})

	t.Run("Fields_ElementsSurvivePoolPressure", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		parts := "  one two three  four  ".split()
		spam := []
		for i in range(0, 500, 1) { spam = spam.push(string(i)) }
		out = parts.len() == 4 && parts[0] == "one" && parts[3] == "four"
	`, nil, true)
	})

	t.Run("ElementRetrieval_AfterContainerOutOfScope", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		mk := func() {
			d := {}
			d["k"] = "stored_" + "value"
			return d["k"]
		}
		got := mk()
		spam := []
		for i in range(0, 200, 1) { spam = spam.push(string(i)) }
		out = got
	`, nil, "stored_value")
	})

	t.Run("Composite_StressMixedPaths", func(t *testing.T) {
		t.Parallel()
		expectRun(t, `
		state := { log: [], counter: 0 }
		make_logger := func(prefix) {
			return func(msg) {
				state.counter += 1
				state.log = state.log.push(prefix + ":" + msg)
			}
		}
		log_info := make_logger("INFO")
		log_warn := make_logger("WARN")

		work := func(n) any res {
			defer log_info(f"done_{n}")
			defer func() {
				e := recover()
				if e != undefined { res = "recovered_" + string(e) }
			}()
			if n < 0 { raise(error("neg_" + string(n))) }
			return f"ok_{n}"
		}

		results := []
		for i in range(-2, 3, 1) {
			results = results.push(work(i))
		}
		log_warn("end")

		out = results.len() == 5 &&
		      results[0] == "recovered_neg_-2" &&
		      results[1] == "recovered_neg_-1" &&
		      results[2] == "ok_0" &&
		      results[4] == "ok_2" &&
		      state.counter == 6 &&
		      state.log.len() == 6 &&
		      state.log[5] == "WARN:end"
	`, nil, true)
	})
}

func repeatString(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}
