# Design Principles

The rules that shape Kavun — why a member has its name and its arguments, why an operator exists on one type and
not another. Read them before adding or changing a member, type, builtin or operator; [conventions.md](conventions.md)
says how to write one, [types.md](types.md) and the [type pages](reference/types/array.md) what each rule produces.
Each principle is a **Rule**, the **Check** an author applies, **Why** (the mistake it prevents), a few examples run
against the binary (`// raises kind` marks a raise), and what it is **Pinned by** ("docs and review" where no test can
hold it). A principle may carry a documented **Exception** — only where following it would cost real value, stated
under the principle (what deviates, and why it is worth it) and pinned like the rule. A change that breaks a principle
without such a reason changes the principle first, argued against every place it holds.

## P-1 One failure mode

**Rule.** An operation produces a valid value or raises a catchable error; it never answers a guessed zero,
`false`, empty value, `NaN` or error value instead. **Misuse** — the call is malformed whatever the data (wrong
count, type or role, a frozen receiver, an invalid argument value) — always raises, and no default excuses it. A
**miss** — the call is well-formed but the data holds no answer — happens only to a **selection**, a call that
answers one part of the receiver or one value derived from it (an element, a position, a key, the min, a parsed
value); transformations, predicates, counts and plural answers are total. A miss is a lookup that finds nothing —
in the receiver, in a table, or in a searched range given as an argument; a calculation whose arguments admit no
answer is `invalid_value`. A miss raises (`not_found`; a positional
or key read `index_out_of_bounds` / `key_not_found`, a conversion `conversion`) unless the member form's trailing
`[default]` is given, answered instead — a value of the answer's type or `undefined` (another type raises
`invalid_argument_type`; P-29); the free form takes no default. `undefined` answers only a `?` slot (P-3) and
the absent parts of a structured answer, which stay loud through P-21.

**Check.** Can this call, on bad input, answer something a script could mistake for a result? Is the failure misuse
(it always raises) or a selection's miss (it raises, and a default may answer instead)?

**Why.** A silent fallback travels: `"12x".int()` answering `0`, or a locator answering `undefined`, becomes an
amount, a total, a decision, and the fault surfaces far from its cause. A raise stops at the cause; a default states
the fallback at the call site, where a reader sees it.

```go
"12x".int(-1)           // -1 — the member form's default; int("12x", -1) does not compile (P-37)
[1, 2].index(5)         // raises not_found — a selection's miss; [1, 2].index(5, -1) is -1
[1, 2].remove(5)        // [1, 2] — a transformation is total
"abc".split_once("=")   // ["abc", undefined, undefined] — a structured answer marks its absent parts
```

**Exception.** `decimal.error_details() error ?details` answers an `error` value: the error is the member's subject,
not its failure — a host-supplied NaN carries why it exists, and reading that reason is the member's answer
(`undefined` for any other value).

**Pinned by.** `TestEmptySequenceAggregatesRaise`, `TestLocatorMissRaises`, `TestConstructorFallback_NoFallback_Raises`,
`TestJSONFailuresRaise`, `TestModuleFailuresRaise`, `TestModuleStatementLikeAnswerUndefined`.

## P-2 Two severities, chosen by kind

**Rule.** An error is *recoverable* — the script or its data is wrong, the world refused, a declared limit was hit —
and reaches `recover()`; or it is *fatal* — the VM cannot continue (`stack_overflow`, `memory_limit`, `internal`, `host`) — and
bypasses every `recover()`. `stack_overflow` is the stack an operation needs: a call chain past the frames or the
operand stack, or an operation walking a value nested past `core.MaxNestingDepth` (10 000 levels; a value that holds
itself is infinitely deep). The kind decides, never the site that raises it: one kind, one severity, one category.

**Check.** Does the kind exist? If not, which severity and category hold for every site that will ever raise it?

**Why.** A script that recovers from a kind must rely on it always being recoverable; a host must rely on a fatal
error never being swallowed by a script's `recover()`.

```go
try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
try(func() { return 1 / 0 }).kind()      // "division_by_zero" — recoverable
f := func(n) { return 1 + f(n + 1) }
try(func() { return f(0) })              // the run stops: stack_overflow is fatal, recover() never sees it
```

**Pinned by.** `TestErrorKindSeverityAndCategory`, `TestRecover/FatalErrorBypassesRecover`,
`TestDeclaredLimitsAreRecoverable`.

## P-3 Reading a part is strict; `?` marks the slot that may be absent

**Rule.** A read of a part that is not there — a position out of range, a key or field not held, a name not
answered, any part of `undefined` — raises. `x[?k]`, `x.?name`, a `?` slice bound and a `?name` destructuring target
mark the one slot that may be absent: it answers `undefined` (a bound clamps). The `?` is syntax of the slot, never a
value, and it excuses only the miss — not a key of the wrong type, not a receiver without parts.

**Check.** Does the new reading form raise on a miss, and does its soft form excuse the miss and nothing else?

**Why.** A miss answered silently as `undefined` is P-1's silent fallback; marking the slot puts "this may be absent"
at the one place it holds, so a typo in another step still raises.

```go
r := {a: 1}
r.b                  // raises key_not_found
r.?b                 // undefined
[1, 2][0:?9]         // [1, 2] — a soft bound clamps
```

**Pinned by.** `TestSingleReadMiss`, `TestSoftRead`, `TestSliceBounds`, `TestUnpack`.

## P-4 Operations are member functions, named in one style

**Rule.** An operation of a builtin type is a member function, even with no argument (`len()`, not `len`). Names are
`snake_case`, short and concrete; a boolean answer starts with `is_`, `has_` or `can_`; a conversion is named by its
target type, with no `to_` prefix.

**Check.** Is it called with parentheses? Does a boolean member read as a question? Does the name restate the receiver?

**Why.** One mental model — `name(...)` always evaluates now — and a member can later take an optional argument
without a change of style; `to_` restates what the receiver already says.

```go
[1, 2].len()         // 2
"ab".has_prefix("a") // true
"ab".upper()         // "AB"
"ab".to_upper()      // raises invalid_method
```

**Pinned by.** Docs and review ([conventions.md § Kavun Language Conventions](conventions.md#kavun-language-conventions)).

## P-5 One name, one template

**Rule.** A member name shared by several types has the same signature template on each: every conversion is
`x.T([default])`, every locator `index(x[, default])`. A type may lack a member; it never gives a shared name a
narrower or different template.

**Check.** Does the name exist on another type? Then copy its template — or choose another name.

**Why.** Code holding a value of unknown type calls the member without a type check; a second template under the same
name is a second operation hiding behind it.

```go
"12".int(0)          // 12
(1.5).int(0)         // 1
[1, 2].index(2)      // 1
"ab".index('b')      // 1
```

**Exception.** `regex`'s `split(string | runes | bytes s, int count = -1)` and
`replace(string | runes | bytes s, string repl)` share their names with the text members (`"a,b".split(",")`, `"ab".replace("a", "c")`) but not their shape or meaning: a pattern
is an operation, not a sequence — its members take the subject text as their argument and the pattern is the
separator or the match, so the receiver's role and the first argument's are swapped. The names are the regular
expression vocabulary of every language that has one; a reader holding a pattern knows it is not text.

**Pinned by.** `TestMemberTemplateParity` (the same parameter names and accepted counts), `TestFreeConversionParity`;
that the parameters mean the same and are typed alike, by review (P-28).

## P-6 One argument role per name

**Rule.** What a name's argument is never depends on the argument's type. A function argument gets a suffix exactly
when it replaces a criterion the plain name has — `_if` replaces "equals this value", `_by` "the element itself", `_with` the
ordering; a function that is the operation's own subject keeps the plain name (`map`, `reduce`, `any`, `take_while`).
A function is never the default of `first`, `last`, `min`, `max`, `sum`, `avg`. Every other trailing default
follows [P-29](#p-29-a-trailing-default-is-the-results-type-or-undefined): a value of the answer's type, or
`undefined`.

**Check.** Does the call make sense with the function taken away? If yes (`keep(3)`, `sort()`), the function form
takes a suffix; if no (`map()`), the name is plain.

**Why.** If the argument's type chose the reading, `xs.contains(f)` could be a test or a search for `f`, and a reader
could not tell which; `[3, 1].max(x => -x)` taken as a default would answer `3` with no sign the key was ignored.

```go
[1, 2, 3].count_if(x => x > 1)   // 2
[1, 2, 3].count(x => x > 1)      // raises invalid_argument_type; hint: a function is a test: use count_if
[3, 1].max(x => -x)              // raises invalid_argument_type; hint: a function goes to max_by
[3, 1].max_by(x => -x)           // 1
```

**Pinned by.** `TestMatchTestForms`, `TestTestFormEdges`, `TestOrderFamily`, `TestEndDefaultIsNeverAFunction`.

## P-7 A member name exists because a rule generates it

**Rule.** A member name follows from the language's own rules (P-6, P-8, P-13). A name from other languages is
admitted only when it has one reading across the languages that use it, no other meaning in Kavun, and no member
already spells the operation — or it is half of a pair whose other half has no spelling. Otherwise it is neither a
member nor an alias: calling it raises `invalid_method`, and the hint names the member to use (P-22). The decided
names: [conventions.md § Names from other languages](conventions.md#names-from-other-languages).

**Check.** Do the languages that use the name agree on what it does? Does a Kavun member already spell it?

**Why.** An alias picks one tradition and misleads the others: `filter` keeps in JavaScript and Python while "filter
out" drops; `find` is the element in JavaScript and an index in Python's `str.find`.

```go
[1, 2].filter(x => x > 1)       // raises invalid_method; hint: use keep_if
[1, 2].keep_if(x => x > 1)      // [2]
[1].append(3)                   // raises invalid_method; hint: use push (elements) or concat (sequences)
[3, 1, 2].rsort()               // [3, 2, 1]
```

**Pinned by.** `TestKeepReplacesFilter`, `TestMistakeCorpus` (the hints), `TestHintTables` (a row names no member
that exists, and every target it names does); the rest docs and review.

## P-8 A negated twin only where the negation has its own word

**Rule.** A member has a negated twin only where the negation is a word of its own: `keep` / `remove`, `any` /
`none`. Where `!` reads naturally there is none: `!x.contains(v)`, `!x.all(f)`, `!x.is_empty()`.

**Check.** Does `!x.m(…)` read naturally, close to the word it negates?

**Why.** Every twin doubles a family (value form, `_if` form, `_in_place`); a twin that only spells `!` adds names
without meaning, while one with its own word replaces a reading `!` makes awkward ("not any").

```go
[1, 2, 3].remove(1, 3)      // [2]
[1].none(x => x > 1)        // true
![1].contains(2)            // true
```

**Pinned by.** Docs and review.

## P-9 A callback takes the forms `for` takes

**Rule.** Every element callback is called in the fewest form it accepts, and the forms are the ones `for` takes:
`(element)`, else `(index, element)`; on a dict `(key)`, else `(key, value)`. A `reduce` callback takes
`(acc, element)`, else `(acc, index, element)`; a `sort_with` comparator two elements; `fin.root` / `fin.brackets`
`x`. No member defines a form of its own, and the result never depends on the form
([types.md § Lambda callbacks](types.md#lambda-callbacks)).

**Check.** Does the new callback member use one of these forms, chosen by the callable's arity alone?

**Why.** One rule to learn, the one a loop already taught; a builtin or a bound member works as a callback like a
lambda, and a lambda is the one adapter.

```go
["a", "b"].map(func(i, x) { return string(i) + x })   // ["0a", "1b"]
["1", "2"].map(int)                                    // [1, 2]
dict({a: 1, b: 2}).keep_if((k, v) => v > 1)            // dict({"b": 2})
dict({a: 1, b: 2}).any(k => k == "b")                  // true — one argument: the key
```

**Pinned by.** `TestCallbackForm`, `TestForInSoloYieldsElement`.

## P-10 A contextual default is a value a reader can state

**Rule.** An argument has a default only when a reader states what the call does without the docs, and no other
language gives the call another meaning. The default is a value — a set, a fill — never a test. Today: `trim()` /
`trim_start()` / `trim_end()` (text: whitespace ∪ NUL; array: `undefined`), `split()` (whitespace), the pad fill
(the space; array: `undefined`) — [types.md § Contextual defaults](types.md#contextual-defaults).

**Check.** Would every reader say the same thing about the call with the argument left out?

**Why.** `trim()` reads the same everywhere; `count()` reads as the length in other languages, so any other default
for it would be a guess each reader makes differently.

```go
"  ab  ".trim()                         // "ab"
[undefined, 0, 1, undefined].trim()     // [0, 1] — zeros are data
[1, 2].count()                          // compile error (P-37): count needs its argument
[1, 0, 2].count_if(is_true)             // 2
```

**Pinned by.** `TestContextualDefaults`, `TestIsSpace`.

## P-11 One argument is one thing; a member never unpacks a collection

**Rule.** One argument is one thing to look for; several things are several arguments, read as a set. A member never
unpacks a collection it is given — the caller spreads it (`xs...`). On an array every argument is an element, an
array included; on text, a range or a dict an array argument raises with the hint to spread it.

**Check.** Could an argument be read either as one value or as a group of values? Then it is one value.

**Why.** If an array argument were a group, `rows.contains(row)` would look for the row's cells and a row could not be
looked for at all; spreading at the call puts "these several" where a reader sees it.

```go
[[1], [2]].contains([1])        // true — an array is one element
xs := [1, 3]
[1, 2, 3].remove(xs...)         // [2]
"abc".contains(["a"])           // raises invalid_argument_type; hint: to pass several, spread it: s.contains(xs...)
```

**Exception.** Free `min(x)` / `max(x)` read a single argument as a sequence (`x.min()`); several arguments are
compared. Why: `min(x)` answering `x` is useless, and the sequence reading makes `rows.map(min)` work (Python's
`min(iterable)` / `min(a, b)` reads the same). The call as written decides: a call that spreads (`min(xs...)`,
`min(x, xs...)`) always compares values.

**Pinned by.** `TestArgumentRoles`, `TestInOperatorReadings`; the exception by `TestFreeMinMaxSequenceReading`.

## P-12 The verb fixes element or sequence

**Rule.** Whether an argument is one element or a sequence of them is fixed by the verb, never by the argument's
type. The sequence verbs are `concat`, `concat_first`, `+`, `has_prefix`, `has_suffix`, `remove_prefix`,
`remove_suffix`; every other member takes elements (`push`, `push_first`, `insert`, `splice`'s items, `replace`, the
pad fill, the `trim` set, the match family).

**Check.** Name what the verb adds, looks for or replaces: one element, or a run of them?

**Why.** One name for both roles lets the argument's type decide, and then adding an array as one row silently joins
its cells; `push` adds elements and `concat` joins sequences, as in JavaScript and Ruby.

```go
[1].push([2, 3])                // [1, [2, 3]]
[1].concat([2, 3])              // [1, 2, 3]
[1].concat(2)                   // raises invalid_argument_type — one element is push
[1, 2, 3].has_prefix(1)         // raises invalid_argument_type; hint: to match one element, wrap it: [x]
```

**Pinned by.** `TestArgumentRoles`, `TestConcatAllOrNothing`, `TestMatrix_SequenceConcat`.

## P-13 The order of qualifiers in a name

**Rule.** A name is the operation and its variant (`trim_start`, `index_last`, `rsort`), then the argument-role
suffix (`_if`, `_by`, `_with`), then `_in_place`. Every qualifier is a suffix; none is a prefix.

**Check.** Read the name left to right: what is done, at which end or in which direction, by what argument, to which
receiver.

**Why.** One order makes every name derivable from its parts: an author who knows `trim_start` and `_if` writes
`trim_start_if_in_place` without looking it up.

```go
"  ab".trim_start_if(c => c.is_space())     // "ab"
[1, 2, 1].index_last_if(x => x == 1)        // 2
[3, 1, 2].rsort_by_in_place(x => x)         // [3, 2, 1]
```

**Pinned by.** Docs and review.

## P-14 Members and operators correspond

**Rule.** An operator is its member narrowed to one value operand, after the universal rules (P-21; an `error`
operand raises): `+` is `concat` (on a dict, `merge`), `in` is `contains`, `*` is `repeat`. An operator exists on a
type only where a reader can say what it does: `-` is not defined on `array`, `string`, `runes`, `bytes` or `dict`
([types.md](types.md#members-and-operators-correspond)).

**Check.** Can a reader say what `x op y` does on this type without the docs? Does the member accept every operand the
operator accepts, with the same result?

**Why.** An operator is read at a glance; one whose meaning has to be looked up (`"banana" - "an"`: one occurrence,
every occurrence, set difference?) is worse than the member that states it.

```go
[1, 2] + [3]                // [1, 2, 3]
[1, 2] + 3                  // raises invalid_binary_operator; hint: + joins two arrays; to add one element, use push
"banana" - "an"             // raises invalid_binary_operator; hint: - is not defined on a collection: use remove
"banana".remove("an")       // "ba"
```

**Pinned by.** `TestMatrix_MemberOperatorParity`, `TestMatrix_SequenceRemoval`, `TestDictSubParity`,
`TestInOperatorReadings`.

## P-15 Non-mutating by default; `_in_place` mutates the body

**Rule.** Every member leaves its receiver unchanged and answers a new value. A mutating twin is named with
`_in_place`, mutates the receiver's body through its pointer (visible through every alias), returns the receiver, and
raises `not_mutable` on a frozen receiver. A member that only makes a new header (freezing, a view) is not
`_in_place`. A twin checks its call — the receiver's mutability, its view, every argument — before the first write,
so a refused call changes nothing; a raise from inside the pass (a callback, key or comparator that raises or answers
what it may not, elements that cannot be compared) leaves the receiver in an unspecified state. The non-mutating
member is all-or-nothing, and so is every mutation the language spells as syntax (an assignment, a multi-write, a
destructuring).

**Check.** Does the member change the receiver's body? Then it is the `_in_place` twin of a pure member, never a plain
name. Is the twin cheaper than `x = x.m(…)` — fewer allocations, less copying? If not, it has no reason to exist. Does
it read and check every argument before its first write?

**Why.** The non-mutating member is the one to write: `xs = xs.sort()` is as short as `xs.sort_in_place()`, reads
better, and cannot surprise an alias. A twin gives nothing `x = x.m(…)` cannot do — it exists for **performance**,
working in the receiver's own storage instead of building a new value, so it is held to being cheaper, and the
contracts that keep it cheap (P-31, P-32) are the price of choosing it. Being all-or-nothing through a pass that
calls back into the script would need the whole decision held aside before the first write — a buffer or a second
pass the twin exists to avoid — so only the call is guaranteed: a bad call, the common mistake, stays harmless, and a
script that recovers from a raise mid-pass rebuilds the value or uses the non-mutating member, which keeps the
receiver as it was. The suffix itself is required because a caller
trusts what a call does to a shared container by reading its name, and the optimizer folds every member it may treat
as pure: an unsuffixed mutating member would be folded away. The twin is spelled as a name, not a call syntax, because
twins are a selected set with their own contracts (P-31, P-32): a modifier applicable to every member would promise a
twin that does not exist.

```go
x := [2, 1]
x.sort()                    // [1, 2] — x is still [2, 1]
x.sort_in_place()           // [1, 2] — x is now [1, 2]
x.freeze().push_in_place(3) // raises not_mutable
```

**Pinned by.** `TestInPlaceTwinErrors`, `TestNotMutableKind`, `TestOptimizer_MethodCallPurityGate`.

## P-16 The receiver decides the result type

**Rule.** In a mixed text operation the receiver — the left operand of an operator — decides the result type.

**Check.** Is the result's type read off the receiver, whatever the argument's type?

**Why.** One rule, readable at the call; no ranking of text types for a reader to remember (numbers rank by
P-26: the richer type wins).

```go
"ab" + u"cd"                // "abcd" — a string
u"ab" + "cd"                // u"abcd" — runes
```

**Pinned by.** `TestMatrix_SequenceConcat`.

## P-17 A constructor constructs

**Rule.** `T(x)` on an `x` that already is a `T` answers a new, independent, mutable shallow copy; `x.copy()` is the
deep spelling. Only the `_view` constructors share, and only a member's trailing default is answered as it is.

**Check.** Can a conversion's result ever alias its argument?

**Why.** `array(a)` that sometimes answered `a` itself would make every write through the result a possible write
into the caller's data.

```go
x := [1, 2]
y := array(x)
y.push_in_place(3)          // [1, 2, 3]
x                           // [1, 2]
```

**Pinned by.** `TestConstructorSameTypeConstructs`, `TestSameTypeConversionConstructs`.

## P-18 Literals come in two kinds

**Rule.** `"..."`, `u"..."`, `b"..."` and the scalar literals are compile-time constants — one shared, immutable
value. `[...]` and `{...}` hold expressions, so they are built per evaluation and are mutable.

**Check.** Is the literal's content fixed in the source? Then it is a constant.

**Why.** Text written in a program is constant text; a container literal is built from values known only at run time.
A writable copy is constructed when one is wanted: `bytes(b"ab")`.

```go
b"ab".push_in_place('c')            // raises not_mutable
bytes(b"ab").push_in_place('c')     // bytes([97, 98, 99])
```

**Pinned by.** `TestMemberFunctionAppendInPlace` (a text literal's `_in_place` raises `not_mutable`); the rest docs
and review.

## P-19 Text conversions are total

**Rule.** Every conversion among `byte`, `bytes`, `string` and `runes` is total and lossless: an octet no decoder
reads as a symbol becomes its own escape rune (U+DC80–U+DCFF) and encodes back to that octet. Nothing raises and
nothing becomes U+FFFD — at the JSON boundary too: `json.encode` writes an escape as the JSON escape `\udcXX` and
`json.decode` reads that escape back as the octet.

**Check.** Does the new text path go through the codec, and does a round trip give back the octets it started with?

**Why.** Text that is not valid UTF-8 is data too — a file, an export, a frame — and a script must be able to read,
hold and write it back unchanged.

```go
bytes([0x61, 0xff]).string().bytes() == bytes([0x61, 0xff])   // true
bytes([0x61, 0xff]).string().is_utf8()                         // false
```

**Pinned by.** `TestUndecodableText`, `TestStringMembersAgreeWithRunes`.

## P-20 Arithmetic raises rather than wrapping

**Rule.** `int` overflow, a rune out of range, a float result of NaN or ±Inf raise. `byte` with `byte` is the one
modular arithmetic (`+`, `-`), and says so; next to any other number a byte widens (P-26), and a store into a `bytes`
element checks the range instead of wrapping.

**Check.** Can the new arithmetic path produce a value that is not the mathematical result?

**Why.** A wrapped amount is a wrong amount that looks right.

```go
9223372036854775807 + 1    // raises invalid_value
byte(255) + byte(1)        // byte(0) — byte with byte is modular
1 + byte(255)              // 256 — next to an int the byte widens
```

**Pinned by.** `TestArith/IntOverflowRaises`, `TestArith/RuneOverflowRaises`, `TestMathResultCheck`.

## P-21 `undefined` answers questions about itself; an operator that needs its value raises

**Rule.** `undefined` is absence, not a value: it answers `==`, `!=`, truthiness and `?=`, and every operator that
needs its value raises — arithmetic, bitwise, concatenation and order on either side, unary `+` / `-` / `^`, the
compound assignments and `++` / `--`. `undefined in xs` answers on an array only. A
member built on an operator (`sum`, `min`, `sort`, the `_by` orderings) follows it wherever it applies the operator
(P-25): on a one-element receiver it applies none and answers that element.

**Check.** Do we know the answer without knowing the value?

**Why.** A propagated `undefined` fails later, far from its cause: `r.?age < 18` and `r.?age >= 18` would both be
falsy, and a total would come out `undefined` three calls later. Raising names the absent operand where it met the
operation; the script states what absence means with a test or a default.

```go
undefined in [1, undefined]      // true
undefined + 1                    // raises invalid_binary_operator
[undefined].sum()                // undefined — one element, no operator runs
dict({a: 1}).get("b", 0) + 1     // 1 — a default states what absence means
```

**Pinned by.** `TestMatrix_Universal`, `TestMatrix_Unary`, `TestUndefinedOperand`, `TestOrderFamily`,
`TestMemberRaisesFromItsCalls`.

## P-22 The message says what happened; the hint says what to do

**Rule.** An error's message states the fact: who refused, what was expected, what was given. What to write instead
is the error's hint, read by the host (`RuntimeError.Hint()`, the CLI's `hint:` line), never by a script, which
branches on the kind and reads the payload. A hint is given only where following it works, and it never lists names
that can be data — a dict's keys, a record's fields ([conventions.md § Writing hints](conventions.md#writing-hints)).
A check or hint tied to a builtin applies to what the name resolves to (compile time: the builtin-scope symbol; run
time: the callee value), never to its spelling.

**Check.** Would the sentence change if a better alternative were added to the language? Then it is advice, and it
belongs in the hint. Does the advised spelling run on every receiver the hint fires on?

**Why.** Kept apart, the message stays the record of what happened and the hint can grow, be tested and be turned off
on its own. Wrong advice sends the author further from the fix than none, and a name echoed from data can carry what
the script was handling into a log.

```go
try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
e := try(func() { return "abc".uper() })
e.value()                     // "type string has no method uper" — the message: no advice in it
e.hint()                      // raises invalid_method — a script cannot read the hint
```

**Pinned by.** `TestMistakeCorpus` (every hint, exact; the near misses that must have none), `TestHintAdvice`,
`TestSituationalHintAdvice`, `TestHintTables`, `TestErrorHint`, `TestErrorTextHint`, `TestCheckStyle`; the
resolved-name rule by `TestFreeMinMaxSequenceReading` (a script `min` gets no builtin reading or hint).

## P-23 A function has no equality and no truth value

**Rule.** A function (any value of the type `function`) is not data: as a direct operand of `==` / `!=` it raises
unless the other side is `undefined` (the presence test), in a boolean context it raises `invalid_value`, and a
function literal or placeholder expression written as an `==` / `!=` operand is a compile error. Inside a container's
equality a function slot matches a function slot, uncompared; identity is `f.is_same(g)`
([types.md § Callables](types.md#callables)).

**Check.** Could the operation compare two functions, or ask one whether it is true?

**Why.** A misspelled or unfinished call that silently compares or tests as true — `s.is_empty == true`,
`if s.is_empty { … }` — costs more than comparing functions gains; two records are compared on their fields and
state, never their member functions.

```go
f := func(x) { return x * 2 }
f == f                              // raises invalid_binary_operator
f.is_same(f)                        // true
{a: 1, h: f} == {a: 1, h: len}      // true — function slots match, uncompared
```

**Pinned by.** `TestFunctionEquality`, `TestFunctionIsSame`, `TestFunctionElementSearches`, `TestFunctionTruth`,
`TestMatrix_Function`.

## P-24 A selection that can miss has one reading, its default last

**Rule.** A selection that can miss (P-1) has exactly one reading, with `[default]` as its last parameter — no
variadic rest, no other optional parameter, no second reading. Where that does not fit, the miss is answered by a
test asked first (`x in xs`, `os.has_env`, `fin.brackets`), the operation is made total, or the name is split by a
naming rule. Every miss raise carries a hint naming the default (or the test) to write.

**Check.** Can the member miss? Then does its template end in `[default]`, with nothing else optional or variadic?

**Why.** A default is a value of the answer's type (P-29) — often the same type as a second value to look for or an
option would be — so only the argument count could tell them apart: in `xs.index(a, b)`, `b` would be a second needle under one reading and a fallback under the other, and the
reader could not tell which.

```go
[1, 2].index(9, -1)                              // -1
9 in [1, 2]                                      // false — the test asked first
import("fin").root(x => x - 20, 10, rounding.half_even) // raises not_found; hint: test first: fin.brackets(f)
"ab".index_if(c => c > 'x')                      // raises not_found; hint: pass a default: index_if(fn, default), …
```

**Exception.** `fin.dated_rates` / `fin.dated_charges` `.at(on[, fallback])` take a `decimal` `fallback`, not a
`[decimal ?default]`: the fallback takes no `undefined`, because `at` always answers a rate (an amount), which feeds
decimal calculations (P-29's bullet).

**Pinned by.** `TestLocatorMissRaises`, `TestEmptySequenceAggregatesRaise`, `TestMemberTemplateParity`,
`TestMistakeCorpus` (every miss hint), `TestSituationalHintAdvice` (each hint followed); the one-reading shape by
docs and review.

## P-25 A member raises from the calls it makes

**Rule.** A member that applies an operator or a function to its elements raises only from the calls it makes. A
per-element function — a key (`min_by`, `sort_by`, `group_by`, …), a test, a mapping — runs on every element; the
operator (`sum`'s `+`, the orderings' `<`) and a comparator (`sort_with`) run between elements. So a one-element
receiver answers its element whatever it is, and the same element raises once there is a second to apply the
operator to. A member that always applies its operator raises on one element too (`avg` divides by the count).

**Check.** Which calls does the member make on this receiver? Does the error come from one of them?

**Why.** Whether a value accepts an operator is known only by applying it: a host type may order some of its values
and refuse others, and `sum` is not number-only (`["a", "b"].sum()` is `"ab"`). A check before the call would be a
guess at what the operator answers, and a guess that refuses a valid call is worse than none. Nothing is lost by not
guessing: the answer is the element itself, and the next operator applied to it raises where it does (P-21).

```go
[{a: 1}].min()            // {"a": 1} — nothing to compare it with
[{a: 1}, {a: 2}].min()    // raises invalid_binary_operator: record < record
[undefined].sum()         // undefined
[undefined].avg()         // raises invalid_binary_operator: undefined / int — avg always divides
[7].min_by(x => 1 / 0)    // raises division_by_zero — the key runs on the one element
```

**Pinned by.** `TestMemberRaisesFromItsCalls`, `TestUndefinedOperand`, `TestOrderFamily`.

## P-26 Implicit conversion is decided per type

**Rule.** An operator, a syntax form or a declared slot converts a value implicitly only when every value of the
source type has exactly one counterpart in the target type, or when the target names the range it checks: the one
list is the widening table of [types.md § Implicit conversion](types.md#implicit-conversion-the-widening-table), and
nothing outside it converts implicitly. The named range checks are part of it: `int` → `byte` (0…255), `int` →
`rune` (the rune range) and `rune` → `byte` (an ASCII rune or an octet escape) hold on every declared slot — a typed
variable, parameter or result, a native's parameter, a store into a `bytes` / `runes` element — and a value outside
raises, never wraps; a `float` slot (typed variable, parameter, result) refuses an int past 2^53. `int` → `float` is
the one named lossy conversion (float is approximate by nature): an operator rounds an int past 2^53
(`0.5 + 9007199254740993` is `9007199254740992.0`), a declared `float` slot raises instead. Never `bool` → `rune`: a
rune is a unit of text. Never between text and a number (not every text parses; a number's text depends on the
format), never `float` → `int`. Never from an enum's element to text, although every element has exactly one
name: widening feeds `==` too, so `s == "pending"` would be true and an element would no longer be equal only to
itself, and the table has no per-operator rows to admit it for `+` alone — the text is asked for (`string(e)`,
f-strings, `format`). Comparison across number types compares exact values.

Widening and conversion agree: where a type widens to `T`, the explicit conversion `T(x)` / `x.T()` accepts it too
and gives the value the `T` slot stores (pinned by `TestWideningMatchesConversion`); an explicit conversion without
a widening exists only where its context gives it a meaning (parsing text, a rune's code point `int('A')`), stated on
its type's page. The explicit spellings are the type-named conversions and the parse members; the explicit
`float(n)` / `n.float()` of an int past 2^53 rounds — it is the way to ask for the rounding a `float` slot refuses.

The kind of a refusal follows who refuses. A conversion raises `conversion` whenever its input has no counterpart in
`T`, a value out of range included (`byte(300)`, `bytes([300])`, `[-1].string()`, a components record with no
`range`); a slot or a parameter raises `invalid_type` (`invalid_argument_type` for an argument) for a type it does
not accept and `invalid_value` for a value of an accepted type out of range (`byte b = 300`). Calendar validity —
month 13, day 32, a clock a DST gap skips, a `zone_offset` or a clock part out of range — is the calendar's own
check: a components record and the calendar builders raise `invalid_value` (`date({month: 13})`); text that names no
valid date fails to parse, `conversion` (`date("2024-13-01")`). A year outside 1…9999 and a zone that does not exist
have no counterpart at all, so a conversion refuses them with `conversion` (`time(253402300800)`,
`date({year: 10000})`, `time({zone: "Mars/Base"})`, text naming an instant outside it in UTC); time arithmetic or a
zone change whose result leaves the range raises `invalid_value`, and so does an elapsed time or a nanosecond reading
an `int` cannot hold — arithmetic raises rather than wraps or saturates (P-20).

The rule holds wherever the argument's type is known — every operator and syntax form (deduced) and every declared
slot, a script's or a native's; one table says what each type accepts
([types.md § Implicit conversion](types.md#implicit-conversion-the-widening-table)). An undeclared slot converts
nothing:

| declared as | conversion | where |
| --- | --- | --- |
| any (undeclared) | none; the body converts by value if that is its job | an untyped variable, parameter or result; `int(x)`, `date(s)`, `bool(x)` |
| T (the type is known) | per-type widening only | every operator and syntax form (deduced); every typed variable, parameter and result, a script's and a native's (declared) |

There is no stricter mode: the widening is the strictest contract a declaration has.

**Check.** Does every value of the source type convert, one way, with nothing lost?

**Why.** `1 + 1.5` and `(a > 0) * 10` mean the same in every language that allows them; a conversion that works
for some values (`xs["1"]`, `"2" * "3"`, `1 == "1"`) hides a data error until the value that does not convert
arrives. Accepted costs, stated: `total + is_valid` answers; a bool from `&&` / `||` meets arithmetic
(`100 * (x > 0 || 0.2)` → `100`, never `20`: `||` answers a bool, the fallback is `??`); an operator rounds an int
past 2^53 met with a float; `f += 1` / `f++` turn an
untyped bool variable into an int (a variable declared `bool` refuses the int); `[true].sum()` is a `bool` while `[true, true].sum()` is `2`; `t + flag` adds 1 ns;
`[1, true].unique()` → `[1]` (a bool equals its number, as in Python); equality through a rune or byte is not
transitive.

**Exception.** The boolean context: a context expecting only a `bool` (`if`, the condition of `if … then … else`,
`!`, the operands of `&&` / `||`, a test's result) reads any value by its truthiness, `x != T()` — the one reading every type has, where a
conversion would refuse most values.

```go
1 + 1.5                           // 2.5 — int → float, the named exception
(3 > 0) * 10.25d                  // 10.25d — bool → decimal
true + true                       // 2
1 + byte(255)                     // 256 — byte → int; byte(255) + byte(1) stays modular
1.5 + 1d                          // raises invalid_binary_operator — neither holds the other exactly
1.5 == 1.5d                       // true — comparison compares exact values
0.1 == 0.1d                       // false
bs := bytes([255]); bs[0] += 1    // raises — the element store checks the range; bs[0] += byte(1) wraps
n := 1; n == "1"                  // false — text never equals a number; "1" in [1] is false (1 == "1": P-33)
xs["1"]; "ab" * 2.0; d[1]         // raise — no text or float position or count, no number key
```

**Pinned by.** `TestMatrix_Bool`, `TestMatrix_Ordinal`, `TestMatrix_NumericArithmetic`, `TestMatrix_Comparisons`,
`TestMatrix_TextEquality`, `TestBoolean`, `TestByte`, `TestBytes`, `TestEquality`, `TestDictKeyRule`,
`TestRepeatOperator`; the table against the conversions and their kinds: `TestWideningMatchesConversion`; the
slots: `TestTypeSetStoreCells`, `TestTypeSetStoreRanges`.

## P-27 An expression has one reading

**Rule.** Syntax a reader could take two ways is refused, not resolved by a rule in the documentation.
`a < b < c` reads as `a < b && b < c` in mathematics and as `(a < b) < c` by evaluation order; a chained comparison
is a compile error whose hint writes the intended form — the type test `x is T` is a comparison here (`x is int ==
true`), and an operator right after it takes parentheses (`x is int & y > 0`: its type ends at its last name). An unparenthesized `!` operand of a comparison is refused
the same way: `!x > 0` reads `!(x > 0)` in Python and R, `(!x) > 0` in C and JavaScript; so is `??` next to `&&`,
`||`, a comparison or `..` (`a ?? b || c`: `(a ?? b) || c` or `a ?? (b || c)`), an arithmetic or bitwise operation as
a range bound or step (`1 + 1..4`: `(1 + 1)..4` or `1 + (1..4)`; `1..n+1`: `1..(n+1)` or `(1..n)+1`), and a
conditional value inside another
expression, as a condition or directly in a `then` branch (`1 + if c then a else b * 2`: is `* 2` in the `else`
branch?). A
statement too: `x = 1`
could assign an outer `x` or declare a new one, decided by context not visible at the line — so a variable is
declared only by `:=` or a type name, and `=` on a name no scope declares is a compile error whose hint writes the
declaration.

**Check.** Could a reader who has not read the documentation take it another way?

**Why.** A rule that picks one reading helps only the reader who has read it; every other reader gets a silently
wrong answer — `x > 0 & y > 0` parses `x > (0 & y) > 0` and answers. Refusing costs one pair of parentheses, and
the hint writes them.

```go
a < b < c          // parse error; hint: compare each pair: a < b && b < c
x > 0 & y > 0      // parse error (x > (0 & y) > 0); hint: parenthesize each comparison: (x > 0) & (y > 0)
!x > 0             // parse error; hint: write !(x > 0), or (!x) > 0 to compare the negation
!x is int          // parse error; hint: write !(x is int)
x is int == true   // parse error; hint: parenthesize: (x is int) == true
a ?? b || c        // parse error; hint: parenthesize: (a ?? b) || c
1..n+1             // parse error; hint: parenthesize: 1..(n+1)
0..d.?n ?? 10      // parse error; hint: parenthesize: 0..(d.?n ?? 10)
3 in 0..5          // 3 in (0..5) — '..' binds tighter than the comparisons, one reading
1 + if c then a else b   // parse error; hint: parenthesize: (if c then a else b)
flags & 4 == 0     // (flags & 4) == 0 — one comparison, one reading
totl = total + 1   // compile error: 'totl' is not declared; hint: declare it: totl := …, or did you mean total?
```

**Pinned by.** `TestParseComparisonChain`, `TestParseFallback`, `TestParseRange` and `TestParseConditional` (the
refusals, positions and hints), `TestParsePrecedence` (the forms that parse), `TestChainHintsCompile` (every spelling a hint writes compiles),
`TestCompilerDeclaration` (`=`, `?=`, the compound operators and `++` / `--` on an undeclared name, in
every scope), `TestMistakeCorpus` (the `chain/`, `not/`, `fallback/`, `range/`, `conditional/` and `declare/` rows),
`TestSituationalHintAdvice` (every spelling a hint writes runs).

## P-28 A declaration is the real contract

**Rule.** A native function — a member, a builtin, a module function — declares, per parameter and result, the types
that make sense for that call: `any` only where every value does (an array's element, `reduce`'s accumulator), `?`
only where `undefined` is meant, a callback `function`, a count or a position `int`, a text parameter `string` (it
takes runes, bytes, a rune and a byte; a one-symbol restriction is a value check, `invalid_value`). A body that
accepts more is narrowed to its declaration; the result is flat and real, several results a named list. A member name
shared by several types keeps one meaning, the same parameter names, readings and depths on each, and a parameter
that means an element, a key or a piece of the receiver takes the receiver's type: any value on an array, an `int`
on a range, a key (`string`) on a dict. A text has three roles: a **piece** of it — matched, searched, replaced,
joined — is `string` on a string and `runes` on runes; a **stored element** is a `rune` (an `int` code point
accepted, text refused even of length 1: `push` adds symbols, `concat` joins text — `splice`'s items, which may be
either, are `string | rune`); **one symbol that is matched or used as a fill** (each argument of the `trim`
family and of `contains_only`, the pad fill, `pick`'s default) is a one-symbol `string` / `runes`, another length `invalid_value`.
An array or a record whose parts must be of declared types (`exec`'s argv, `fin`'s cash flows, a
solver record) is declared `array` / `record | dict`; a part of another type is a restriction within it, a value
check: `invalid_value` naming the part (`argument cf[2] expects type decimal, got string`). `bytes` has the same
three roles over octets: a piece is `bytes`, a stored element a `byte` (an `int` in 0–255 and a
`bool` accepted, as a declared `byte` takes them; `splice`'s items `bytes | byte`), one octet matched or used as a
fill a one-octet `bytes`. A symbol given to a piece is the run of its octets, so the arguments of a match member
(`contains`, `count`, `keep`, `remove`, `separate`, …) may mix symbols and pieces on every text type. A shared member's argument may differ by type where the type's specifics require it, with the
same meaning: `decimal.pow(int exponent)` takes an integer exponent where `float.pow(float exponent)` takes a float —
an exact power needs an integer one. A builtin that works through a type hook (`len`, `copy_shallow`,
`freeze_shallow`, `remove`, `min` / `max`) also serves a host type implementing that hook; its header names the
builtin types only.

**Check.** For each parameter: is every value its type accepts a meaningful argument, and is every meaningful argument
accepted? Does the same name on another type read the same parameters, or differ only where that type's specifics
require it?

**Why.** The declaration is what a reader, the reference and the count errors show; a body that accepts more than it
says — an int code point where text is meant, any value where a position is — makes the declaration a guess, and a
shared name whose parameters differ by type is a second operation hiding behind it.

```go
"ab".contains('a')         // true — a rune is text: a string parameter takes it
"ab".contains(97)          // raises invalid_argument_type: (contains) argument x expects type string, got int
b"ab".contains(97)         // raises invalid_argument_type — an int is no text on bytes either: byte(97)
b"ab".push(99)             // b"abc" — a stored element is a byte: an int in 0–255 is one
[1, 2].contains(2)         // true — an array's element is any value
(0..5).contains("1")       // raises invalid_argument_type: (contains) argument x expects type int, got string
"7".pad_start(3, "0")      // "007" — the fill is one symbol: text of one symbol is that symbol
"7".pad_start(3, "ab")     // raises invalid_value — a one-symbol restriction is a value check
"ab".push(99)              // "abc" — a stored element is a rune: an int code point is one
"ab".push("c")             // raises invalid_argument_type — push adds symbols; concat joins text
```

**Exception.** Each with its reason in the table of the test that would otherwise refuse it (`kavun_test.go`):
`nativeProbeExceptions`, the table the native probes read, unless the bullet names another:

- an array's value forms (`contains`, `count`, `keep`, `remove`, `separate`, `index`, the arguments of the `trim`
  family, `replace`'s `old`, …) refuse a function although their element parameter is `any`: a function is a test,
  which the `_if` form takes (P-6);
- `join`'s separator on an array or a range is declared `string | runes | bytes`, but a rune separator answers runes
  and a byte bytes: the result follows the separator, so the body takes them as themselves;
- `get` / `pick`, the member twins of the index, refuse a key of the wrong type with the index's kind,
  `invalid_index_type`;
- a dict or record anywhere in a dict's key set, a range in a range's set: the reserved submap and piece readings
  (`not_implemented`);
- the free `min` and `max` of two or more values take `any` and compare them with `<` / `>`: a pair that does not
  order raises the operator's `invalid_binary_operator` — whether two values order depends on both, which no type
  says;
- the free `copy` and `freeze` take `any` but refuse `undefined` (`invalid_argument_type`): absence has no identity
  to copy or freeze;
- `regex.split` and `regex.replace` keep the text members' names with another shape — the subject text is
  their argument (P-5's exception; in `TestMemberTemplateParity`'s exception table);
- `fs.file.read(bytes buffer)` fills its buffer in place, so it takes a mutable `bytes` only: text, which a `bytes`
  slot converts to a new value nobody would see, and an array, which `bytes(xs)` would convert to one, raise
  `invalid_value`, a frozen `bytes` `not_mutable` (a world effect: listed in `probeWorldEffects`, the probes do not
  call it).

**Pinned by.** Review: the validator of a change to a declaration and a periodic cold read, with the brief of
[conventions.md § Reviewing declarations against the principles](conventions.md#reviewing-declarations-against-the-principles).
That each body keeps its declaration: the native probes (`TestNativeTypeProbe`, `TestNativeDefaultProbe`, the result
probe of `TestDocExamples`); the shared names and counts: `TestMemberTemplateParity`.

## P-29 A trailing default is the result's type, or `undefined`

**Rule.** A member's trailing `default` — the value answered when there is no answer — is a value of the result's
type, or `undefined` to tell "not found": declared `[T ?default]`, the result `T ?name`
(`index(any x[, int ?default]) int ?index`); where the result is any value (an array's element) the default is
`any`. A conversion is one: `x.T([T ?default]) T ?value` answers exactly a `T`; the relaxed side of a conversion is
its input (the free `T(x)` takes `any`). The body reads the default before the operation runs, after the
parameters before it (in order, as a script function's are checked), through the declared type's reader, so another
type raises `invalid_argument_type` naming `default` whether a miss happens or not, and an accepted type is
answered converted. Declared so on every builtin type, every module-owned type and every builtin module's function
(`os.get_env(key[, string ?default]) string ?value`).

**Check.** Is the default of the type the member answers, or `undefined`? Would a caller be surprised to get it back
in place of an answer?

**Why.** The default is answered in place of a result: a value of another type travels as if it were one —
`xs.index(v, "none")` puts text where every caller expects a position — and the fault surfaces later, away from the
call that passed it.

```go
[1, 2].index(9, -1)        // -1
[1, 2].index(9, "none")    // raises invalid_argument_type: (index) argument default expects type int, got string
"".first('?')              // '?'
"".first("?")              // raises invalid_argument_type — the answer is a rune, so is the default
"12x".int(undefined)       // undefined — undefined tells "not found"
[].first("none")           // "none" — an array's element is any value
```

**Exception.**

- the trailing default of `first` / `last` / `min` / `max` / `sum` / `avg` on an array is `any` (the answer is an
  element) but refuses a function, naming the test or `_by` form (P-6): a function there is a key or a test written
  in the wrong place, never a default meant (in `nativeProbeExceptions`);
- `pick` — the default fills each miss of a key list: it is an element of the result, not the result (an array's
  `any`, a range's `int`, a string's or a runes' one symbol, a bytes' one octet, declared `[string default]` /
  `[runes default]` / `[bytes default]` without `?`: a text has no undefined symbol);
- a range's, a string's, a runes' and a bytes' `get` — one key answers an element, a key list an array of them: the
  default is the element's type either way (`int | array ?value`, `rune | array ?value`, `byte | array ?value`);
- `fin.dated_rates.at` / `fin.dated_charges.at(date on[, decimal fallback]) decimal` — the fallback is not a default
  in this sense, as `index`'s is: it is a fallback rate (an amount), because `at` is always expected to answer one,
  which feeds decimal calculations; so it is a `decimal` and takes no `undefined` (P-24's exception, the same
  reason).

**Pinned by.** Review (as P-28). That each body reads its default as declared: the native probes, which give every
default every probe value; the conversions: `TestFreeConversionParity`; the misses: `TestLocatorMissRaises`,
`TestEmptySequenceAggregatesRaise`.

## P-30 A declared slot only ever holds a value of its type

**Rule.** A variable, a parameter or a result either declares a type or declares none. Undeclared, it holds any
value and converts nothing. Declared, it only ever holds a value of its type: every store into it — a declaration,
`=`, a compound assignment, `++` / `--`, a for-in step, a destructuring, a multi-write, an argument, a default, a
`return`, the end of the body — goes through one check, which accepts the value as is, accepts it converted by the
widening table (P-26), or refuses it. There is one mode: no marker makes a declaration stricter or looser, and
nothing is deduced — a type is there only where it is written. `undefined` is no value of a type: a declared slot
refuses it unless its name is marked `?` (`int ?x`) — except `any`, which holds every value, `undefined`
included (so on a native's `any ?x` the `?` marks only that the argument may be omitted) — and `?` is never a type (`int | undefined` is refused, `?int`
does not parse). A typed variable is declared with a value (`int x` alone is a compile error). The compiler refuses a
store that would certainly fail; every other store is checked when it runs, and the refusal is at the store — an
argument's at the call, a result's at the `return`. A native function declares the same contract with the same
header, and its body is held to it (P-28). A host binding declared with a type (`kavun.NewScript(src, "int limit")`)
is such a variable: the host's `Set` and the start of every run are stores into it, so an unset `limit` refuses the
run (`int ?limit` may be unset).

**Check.** Can the slot be observed holding a value its declaration does not name? Does any store path skip the
check, or any marker change what the check accepts?

**Why.** A declaration a reader cannot rely on is worse than none: it tells the reader what the slot holds, so a
store that slips past it (a compound assignment, a destructuring, a default, a closure) makes the code lie where it
is most trusted. One check for every store, with no modes, is a rule the reader can state; `?` on the name keeps
absence visible at the declaration instead of hidden in a type.

```go
int n = 5;      n += 1.5        // raises invalid_type: (n) expects type int, got float
byte b = 255;   b += 1          // raises invalid_value: 256 is out of range; b += byte(1) wraps
float f = 3                     // 3.0 — converted by the widening table
d := {}
int x = d.?k                    // raises invalid_type: the key is missing — write int ?x, or d.?k ?? 0
pad := func(string s, int width) string { return s.pad_start(width) }
pad("7", "3")                   // raises invalid_argument_type: (pad) argument width expects type int, got string
int k                           // compile error: a typed variable is declared with a value
int | undefined u = 1           // compile error; hint: write int ?u
```

**Pinned by.** `TestTypedVariables` (every store path, the compile-time refusals), `TestTypedFunctions` (parameters,
defaults, results, every call path), `TestOptionalParameters`, `TestSeveralResults`, `TestTypeSetStoreCells`,
`TestTypeSetStoreSeveral`, `TestTypeSetStoreAbsence`, `TestTypeSetStoreMessages` (the one check), the native probes
(P-28), `TestMistakeCorpus` (the declaration hints), `TestTypedBindings` (the host's bindings).

## P-31 A callback leaves its member's receiver alone

**Rule.** A function passed to a member — a test, a key, a comparator, a `map` or `reduce` function — must not change
that member's receiver: no element written, added, removed or reordered, by any path (the receiver's own members, an
index assignment, an alias, a view). A callback that does breaks the contract: the member's answer is unspecified,
and after an `_in_place` twin so is the receiver's state. Nothing checks it. Changing anything else is the callback's
own business — a counter, a log, a cache, another container, the *contents* of an element. The same holds for a `for`
loop and the container it iterates: a body that changes its LENGTH (adds or removes elements or keys, by any path)
gets unspecified elements for the rest of the loop; a write that keeps the length is seen as it is when the loop
reaches it. To change the length, iterate a copy (`for x in array(xs)`, `for k, v in dict(d)`) or apply the changes
after the loop.

**Check.** Does the new callback member state this contract on its type's page (the Callbacks section)? Does its body
stay free of a check or a copy whose only purpose is to catch a violation?

**Why.** A callback that changes the receiver it is handed is a mistake, never a technique, and catching it costs
every correct call: the `_in_place` twins exist for performance (P-15), and an exact check needs a copy of the
receiver or a counter bumped by every write in every script. The contract asks nothing a correct program needs —
side effects elsewhere stay legitimate — and a receiver left in an unspecified state is the stated cost of breaking
it.

```go
seen := []
ys := [3, 1, 2]
ys.sort_by(x => -x)                                        // [3, 2, 1] — the key reads, never writes ys
ys.keep_if(x => { seen.push_in_place(x); return x > 1 })   // [3, 2] — a side effect elsewhere is fine
ys.sort_by_in_place(x => { ys.push_in_place(0); return x }) // breaks the contract: ys is unspecified afterwards
zs := [3, 1, 2]
for i, x in zs { zs[i] = x * 10 }                          // zs is [30, 10, 20] — writes keep the length
for x in array(zs) { if x > 15 { zs.remove_in_place(x) } } // zs is [10] — the loop walks a copy
```

**Pinned by.** Docs and review.

## P-32 A view is a fixed window onto its source

**Rule.** A view (`slice_view`, each chunk of `chunk_view`) shares its source's storage and has a fixed position and
length. A write that keeps the length goes through it into the source — an element assignment, and every `_in_place`
twin that keeps the length (`sort_in_place`, `reverse_in_place`, …). A twin that **can** change its receiver's length
raises `not_resizable` on a view, always — decided by member, not by what the call would do — after the frozen check
(`not_mutable` first) and before the types and values of its arguments are read (the dispatcher checks the
argument count before either). The source keeps its length while its views are in use: a
documented contract, not checked — after a length change of the source its views are unspecified. A view is
materialized with its type's constructor `T(v)` (or `v.slice()`, `v.copy()`). The `dict` ↔ `record` views
(`record_view`, `dict_view`) share the map, which has no position or length to fix: every change is seen both ways.

**Check.** Does a new `_in_place` twin on `array`, `bytes` or `runes` refuse a view when it can change the length,
and write into the existing storage (never install a new slice) when it cannot? Is it classified in the walk test?
Does a new dict twin change the map itself rather than install a new one?

**Why.** A view is a performance tool, as a twin is (P-15, P-31): it reads and writes part of a sequence without a
copy. A view that grew would overwrite its source's next element (they share one backing array) or silently detach
from it — both answer something plausible and wrong. Refusing by member keeps the answer independent of the data: a
script that works on one input does not raise on the next. Checking the source's side would need every write to
every sequence to ask whether views of it exist, a cost every correct program pays; so it is the one documented
contract, and the materializing constructor is the way out of both.

```go
src := [3, 1, 2, 0]
v := src.slice_view(0, 3)
v.sort_in_place()       // [1, 2, 3] — src is [1, 2, 3, 0]
v.push_in_place(4)      // raises not_resizable
v.pad_end_in_place(0)   // raises not_resizable — by member, whatever this call would do
array(v).push_in_place(4) // [1, 2, 3, 4] — a new array; src keeps its length
freeze(src).slice_view(0, 3).push_in_place(4) // raises not_mutable
```

**Pinned by.** `TestViewFixedWindow` (every twin of `array`, `bytes`, `runes` classified from the runtime tables, on a
`slice_view` and a `chunk_view` chunk), `TestDictRecordViewsStayAttached`, the `not_resizable` rows of
`TestMistakeCorpus` / `TestSituationalHintAdvice`; the source's side by docs and review.

## P-33 A comparison the declared types already decide is a compile error

**Rule.** At run time `==` between values of types that are never equal answers `false` (`!=` `true`) — a value
is simply not equal to an unrelated one. At compile time, `==` / `!=` between two operands whose types the compiler
knows — a literal or a range `a..b`, a typed variable, parameter, named result or rest, an enum element or conversion, the declared
result of a builtin called by its name or of a native member called on an operand of one known type (`d.month()` on
a `date d`), `!x` / a comparison / `&&` / `||` (a `bool`), a conditional value whose branches it knows — and which
can never hold equal values is a compile error. "Can never be equal" is the run-time
relation read by type, nothing invented: the numbers (`bool`, `byte`, `rune`, `int`, `float`, `decimal`) together,
the text (`string`, `runes`, `bytes`) together and with `rune` / `byte`, `dict` with `record`, every other type with
itself only, an enum's element with the same enum's (identity, not name). A slot declared without `?` never holds
`undefined`, so comparing it with `undefined` is refused too. Where either type is unknown or `any` — an untyped
`x := …`, an element, a call of a script function, a member called on an operand of unknown type — run time decides, as before; a function keeps its
own rule (P-23), a host type is not checked, and a module is never an operand at all (a namespace, not a value). The check reads the source as written: the same at
every optimization level, wherever the comparison is written.

`<` `<=` `>` `>=` read the same knowledge: between two operands whose known types have no order they could only raise,
so they are a compile error. "No order" is the run-time relation as well — the numbers together, `string` / `runes` /
`bytes` together, `date`, `time`, `uuid` and an enum (by identity) with themselves, nothing else. `undefined` has no
order, so a `?` declaration is ordered as its type is: `int ?x; x < 1` compiles and raises when `x` holds nothing.

The type test `x is T` reads the same knowledge. It asks for the value's exact type, so it is always false when no
type the operand's declaration lists is a type `T` lists — an enum by identity, a `?` declaration also listing
`undefined` — and such a test is a compile error too. A test that is always true is allowed: it is redundant, never
wrong. A test of a union asks which of its types the value has at run time (`int | string id; if id is int { … }`);
the compiler narrows nothing by it. An undeclared operand is tested at run time.

**Check.** Can the compiler prove, from the declarations alone, that this comparison answers one constant or always
raises — or this type test always `false`? Does the static relation still agree with what every `Equal` and `BinaryOp`
hook answers, for a new type or a changed hook?

**Why.** A comparison that can never be true is a mistake the declarations already show: `s == "pending"` on an
enum (the element is `status.pending`), an `int` id compared with its text, a presence test on a slot that always
holds a value. Answering `false` hides it until the branch that never runs is missed; refusing it is free where the
types are declared, and costs nothing where they are not — an undeclared value keeps run-time equality, which never
raises for unrelated types. The relation is the run-time one, so a script that compiles answers what it always did.

```go
int x = 10
x == "hello"                        // compile error: '==' compares int with string: a value of one is never equal to a value of the other
x == 10.0                           // true — int and float can be equal
x == undefined                      // compile error: an int slot always holds a value; int ?y; y == undefined is true
type status = enum { pending, shipped }
status s = status.pending
s == "pending"                      // compile error; hint: compare with the element: s == status.pending
x < "11"                            // compile error; hint: compare the numbers: x < int("11")
y := 10
y == "hello"                        // false — y is untyped: run time decides
y < "11"                            // raises invalid_binary_operator — run time decides
x is string                         // compile error: 'is' tests int for string: a value of int is never a value of string
x is int                            // true — always, and allowed
y is string                         // false — y is untyped: run time decides
```

**Pinned by.** `TestEqualityDeclaredTypes` (the refusals, the hint followed, what stays a run-time answer, every
level), `TestEqualTypesMatchesRuntime` (the relation against the `Equal` hooks over samples of every builtin type
pair, enums by identity), `TestOrderDeclaredTypes` and `TestOrderTypesMatchesRuntime` (the same two for the order
operators, against the `BinaryOp` hooks), `TestTypeTest` (the type test's refusals and what stays a run-time answer, every level).

## P-34 A type name or a module name is never a value

**Rule.** Three kinds of name stand for something the compiler resolves, not for a value a script holds: a type
alias (`type number = …`), an enum type (`type status = enum { … }`, also a builtin or a module's enum) and a module
name (`m := import("x")`). Each is used only in the forms written for it — an alias in type positions; an enum type
in type positions and in its namespace forms (`status.pending`, `status(s)`, `for e in status`,
`array(status)`); a module name in reads of literal names (`m.x`,
`m.(a, b)`, `a, b := m`, `m@("a", "b")`). Anything else written with the name — passing, storing, returning,
comparing, rendering, iterating it, a name computed at run time, a soft read — is a compile error, decided on the
source as written. Where a value is wanted, a form answers one explicitly: `m@("a", "b")` a record of the exports,
`array(status)` an array of the elements; any other mapping is a declared value (`e.value()`) or a dict keyed by
the elements' names.

**Check.** Can the new form be resolved from the source alone? Does a new use of such a name answer a value only
through a form that builds one, never the name itself?

**Why.** What is static stays checkable: every name read through a module or an enum is known when the script
compiles, so a misspelling is a compile error with a did-you-mean, and a reader (or a model writing the script) sees
where each name comes from. A namespace that could be passed around would make every read a run-time lookup, its
misses run-time errors and its interface depend on data; a module's names are code, not data — dispatch by a name
from data is an explicit table.

```go
type number = int | float
x := number(2)                      // compile error: 'number' is a type alias: … and is no value
type status = enum { a, b }
y := status                         // compile error: 'status' is an enum type: … and is no value
array(status)                       // [status.a, status.b] — the value form
m := import("math")
f(m)                                // compile error: module 'm' used outside a read
m.pii                               // compile error: module 'math' has no member 'pii'; hint: did you mean pi?
m@("pi")                            // {"pi": 3.141592653589793} — a record of the exports
```

**Pinned by.** `TestTypeAliases` (`never_a_value`), `TestEnums` (`namespace_is_no_value`, `namespace_forms`),
`TestRegisteredEnums`, `TestCalendar` (`namespace_through_the_module`), `TestModules` (`namespace`, `refusals`,
`misspelt_name`), `TestMistakeCorpus` (the hints).

## P-35 A module holds nothing that changes

**Rule.** A source module contributes names — types, constants, functions — and holds no state. Its top-level code
initialises it, at most once per run and before its first use; how many times and when cannot be observed, because
initialisation reads nothing but the module's own code and its imports. Initialising has no world effects: a world
module's function called in top-level code is a compile error, one reached any other way while initialising raises
`module_not_allowed`. When initialisation ends, every value the module's scope reaches — captured variables included
— is frozen (P-36), and a store into a module-scope variable from inside a function is a compile error. A module
reaches the world exactly when it imports a world module, directly or through another module: its purity is derived
from its imports, never declared, and the grant checks it. Imports form no cycle.

**Check.** Can anything a module function answers depend on an earlier call, by this importer or another? Can
importing a module (or importing it twice) be observed, other than by the names it binds?

**Why.** Everything a module function depends on is then in its call: its arguments, and the world through a module
the host granted. Importers never affect each other; a module's values are constants that can be computed once and
shared; and the one property that tells modules apart — world access — is visible in the import lines and enforced
by the grant. State that changes belongs to a value the caller holds (a dict, a record, a closure, a module-owned
type such as `rand.generator`), where the caller sees it.

```go
// counter.kvn
count := 0
export bump := func() { count += 1 }   // compile error: cannot assign to module-scope 'count' inside a function
// table.kvn
table := [1]
table.push_in_place(2)                 // initialisation: fine
export grow := func() { table.push_in_place(3) } // compiles; raises not_mutable when called: table is frozen
// lib.kvn
import("io").print("loaded")           // compile error: initialising a module has no world effects
```

**Pinned by.** `TestModules` (`once_per_run`, `stateless`, `no_world_effects_at_initialisation`, `cycles`,
`derived_purity`, `recovered_body`).

## P-36 A frozen value changes nothing it holds

**Rule.** For every type, builtin, module-owned or host: a frozen value changes nothing it holds. A type whose
members change the value itself — a container's `_in_place` twins, a generator's draws, a file's reads and writes,
a process's wait — is created mutable, and on a frozen value each such member raises `not_mutable` before it changes
anything; so does a function that would change such a value given as an argument (`xs.shuffle(g)` with a frozen
generator). A frozen value answers reads only. `freeze` freezes values, not what a function reaches: a frozen
function's receiver and captured variables are not frozen (a module's freeze at the end of its initialisation is the
one freeze that reaches them, P-35).

**Check.** Does a new member or function that changes its receiver (or an argument) refuse a frozen one before its
first change? Does a new type that can change itself start mutable, and does its `freeze()` answer a value nothing
can change through?

**Why.** `freeze` is a promise to a reader — a value nothing can change — and the module freeze (P-35) relies on it
to make module state impossible without a list of types that are exempt. A type cannot be known to change itself
from its descriptor, so the rule is held per member; a flag on the descriptor was rejected because forgetting it
would pass silently.

```go
xs := freeze([1])
xs.push_in_place(2)                 // raises not_mutable
g := import("rand").generator(1)
f := freeze(g)
f.draw_int(100)                     // raises not_mutable: a draw changes the generator
g.draw_int(100)                     // 59 — the receiver draws on, unaffected
copy(f).draw_int(100)               // 59 — a copy at f's state, mutable
```

**Pinned by.** `TestRandGenerator`, `TestFsFileType`, `TestExecTypes` (`stdlib/stdlib_test.go`: every changing member
refused on a frozen value, reads answered); host types by docs
([extending_types.md](extending_types.md#a-frozen-value-changes-nothing)) and review.

## P-37 A call the declarations already refuse is a compile error

**Rule.** A call whose callee is certain and which passes a count of arguments that callee never accepts is a compile
error, `wrong_num_arguments`. The callee is certain when the call names a builtin function (`len()`), a function of a
builtin module (`math.hypot(1)`), or a native member of an operand whose one type the compiler knows (P-33's knowledge:
`"ab".pad_start()`, `date d; d.month(1)`). Everything else is counted when it runs, as before: a script function, a
function held in a variable, a member of an operand of unknown type, of several types or that may be `undefined`, a soft
call `x.?name()`, and a call that spreads its last argument. The check reads the source as written: the same at every
optimization level, also in code that never runs, and in a `defer`.

The relation is the run-time one: the count set of the declared parameter list, held to the bodies. An embedder's own
function or member may accept more than its template says, so only what the dispatcher itself refuses is refused early:
a count below the required parameters, or other than a fixed list's. The refusal carries the hint the run would give.

**Check.** Could the call answer in any run? Does the compiler's refusal say what the run's would, with the same hint?

**Why.** Such a call can only raise, and in a branch no test reaches it raises in production. The declaration has
always been there to read; reading it early costs a correct script nothing.

```go
math := import("math")
math.hypot(1)               // compile error: (math.hypot) expected (float p, float q), got 1 argument
[3, 1].sort(x => -x)        // compile error; hint: a function goes to sort_by
xs := [3, 1]
xs.sort(1)                  // raises wrong_num_arguments — xs is untyped: run time decides
```

**Pinned by.** `TestCallCountDeclared` (the refusals, the hints beside the run's, what stays a run-time answer, every
level), `TestMemberArity` (every native's body against its declared counts), `TestEmbedderModuleCount`.
