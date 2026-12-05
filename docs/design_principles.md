# Design Principles

This page states the rules that shape the Kavun language — why a member has the name it has, why it takes the
arguments it takes, why an operator exists on one type and not on another. It is written for anyone who extends
the language: a new member, a new type, a new builtin, a new operator.

[conventions.md](conventions.md) says **how** to write a member (the declaration, the dispatcher, the tests); this
page says **why** the language is shaped as it is. The [type pages](reference/types/array.md) and
[types.md](types.md) state what each rule produces. A proposed change that breaks a principle needs the principle
changed first — argued on its own, against every place it already holds — never an exception for one member.

Each principle has the same parts: the **Statement**, the **Check** an author applies, **Why** it holds (the
mistake it prevents), **Examples** (run against the binary; `// raises kind` marks a raise), and what it is
**Pinned by** — the tests that fail when it is broken, or "docs and review" where no test can hold it.

## P-1 One failure mode

**Statement.** An operation produces a valid value or raises a catchable error; it never answers a guessed zero,
`false`, empty value, `NaN` or error value instead. Absence is answered as `undefined` only where the author asked
for softness — a `?` slot (`x[?k]`, `x.?name`, P-3) — or where a member's contract says a miss is `undefined`:
the locators `index` / `index_last` / `index_if` / `index_last_if`, and `split_once`'s two missing parts. The
trailing `[default]` of a member form turns a miss into the value the caller names (a value: the end readers and
aggregators refuse a function there — P-6).

**Check.** Can this call, on bad input, answer something a script could mistake for a result?

**Why.** A silent fallback travels: `"12x".int()` answering `0` becomes an amount, a total, a decision, and the
fault surfaces far from its cause. A raise stops at the cause; a default states the fallback at the call site,
where a reader sees it.

**Examples.**

```go
int("12x")          // raises conversion
"12x".int(-1)       // -1 — the member form's default
int("12x", -1)      // raises wrong_num_arguments — the free form takes no default
[].first()          // raises invalid_value
[].first(0)         // 0
[1, 2].index(5)     // undefined — a locator's miss, by its contract
"abc".split_once("=")   // ["abc", undefined, undefined]
undefined + 1       // raises invalid_binary_operator — absence does not flow through an operator (P-21)
```

**Pinned by.** `TestEmptySequenceAggregatesRaise`, `TestConstructorFallback_NoFallback_Raises`,
`TestJSONFailuresRaise`, `TestModuleFailuresRaise`, `TestModuleStatementLikeAnswerUndefined`.

## P-2 Two severities, chosen by kind

**Statement.** An error is *recoverable* — the script or its data is wrong, the world refused, a declared limit
was hit — and reaches `recover()`; or it is *fatal* — the VM cannot continue (`stack_overflow`, `internal`,
`host`) — and bypasses every `recover()`. The kind decides, never the site that raises it: one kind, one
severity, one category.

**Check.** Does the new error kind already exist? If not, which severity and category does it belong to, for
every site that will ever raise it?

**Why.** A script that recovers from a kind must be able to rely on that kind always being recoverable; a host
must be able to rely on a fatal error never being swallowed by a script's `recover()`.

**Examples.**

```go
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
try(func() { return 1 / 0 }).kind()      // "division_by_zero" — recoverable
try(func() { return [1][5] }).kind()     // "index_out_of_bounds"
f := func(n) { return 1 + f(n + 1) }
try(func() { return f(0) })              // the run stops: stack_overflow is fatal, recover() never sees it
```

**Pinned by.** `TestErrorKindSeverityAndCategory`, `TestRecover_FatalErrorBypassesRecover`,
`TestDeclaredLimitsAreRecoverable`.

## P-3 Reading a part is strict; `?` marks the slot that may be absent

**Statement.** A read of a part that is not there — a position out of range, a key or field not held, a name not
answered, any part of `undefined` — raises. `x[?k]`, `x.?name`, a `?` slice bound and a `?name` destructuring
target mark the one slot that may be absent; that slot answers `undefined` (a bound clamps). The `?` is syntax of
the slot, never a value.

**Check.** Does the new reading form raise on a miss, and does its soft form excuse only the miss — not a key of
the wrong type, not a receiver without parts?

**Why.** A missing part that answers `undefined` silently is P-1's silent fallback; marking the slot puts the
author's "this may be absent" at the one place it holds, so a typo in another step still raises.

**Examples.**

```go
r := {a: 1}
r.b                  // raises key_not_found
r.?b                 // undefined
[1, 2][5]            // raises index_out_of_bounds
[1, 2][0:?9]         // [1, 2] — a soft bound clamps
```

**Pinned by.** `TestSingleReadMiss`, `TestSoftRead`, `TestSliceBounds`, `TestUnpack`.

## P-4 Operations are member functions, named in one style

**Statement.** An operation of a builtin type is a member function, even with no argument (`len()`, not `len`).
Names are `snake_case`, short and concrete; a boolean answer starts with `is_`, `has_` or `can_`; a conversion is
named by its target type, with no `to_` prefix.

**Check.** Is it called with parentheses? Does a boolean member read as a question? Does the name restate the
receiver?

**Why.** One mental model — `name(...)` always evaluates now — and a member can later take an optional argument
without a change of style. `to_` restates what the receiver already says.

**Examples.**

```go
[1, 2].len()         // 2
"ab".is_empty()      // false
"ab".has_prefix("a") // true
"ab".upper()         // "AB"
"ab".to_upper()      // raises invalid_method
```

**Pinned by.** Docs and review ([conventions.md § Kavun Language Conventions](conventions.md#kavun-language-conventions)).

## P-5 One name, one template

**Statement.** A member name shared by several types has the same signature template on each: every conversion
is `x.T([default])`, every locator `index(x[, default])`. A type may lack a member; it never gives a shared name a
narrower or different template.

**Check.** Does the name exist on another type? Then copy its template — or choose another name.

**Why.** Code holding a value of unknown type calls the member without a type check. A second template under the
same name is a second operation hiding behind it.

**Examples.**

```go
"12".int(0)          // 12
(1.5).int(0)         // 1
[1, 2].index(2)      // 1
"ab".index('b')      // 1
```

**Pinned by.** `TestMemberTemplateParity`, `TestFreeConversionParity`.

## P-6 One argument role per name

**Statement.** What a name's argument is never depends on the argument's type. A function argument gets a suffix
exactly when it replaces a criterion the plain name already has — `_if` replaces "equals this value", `_by`
replaces "the element itself" (what is compared or grouped on), `_with` replaces the ordering. When the function is
the operation's own subject, the name is plain: `map`, `flat_map`, `for_each`, `reduce`, the quantifiers `any` /
`all` / `none`, `take_while` / `drop_while`, `fin.root`, `fin.brackets`.

The same holds for a trailing default: a function is never the default of `first`, `last`, `min`, `max`, `sum` or
`avg` — it raises at the argument, and for a function of one argument the hint names the function form
(`first_if`, `last_if`, `min_by`, `max_by`, `map(fn).sum()`); a function that needs two arguments gets no hint, since
those forms would call it with `(index, element)`. The other default slots take any value, a function included
(`d.get("k", len)`).

**Check.** Does the call make sense with the function taken away? If yes (`keep(3)`, `sort()`), the function form
takes a suffix; if no (`map()`), the name is plain.

**Why.** If the argument's type chose the reading, `xs.contains(f)` could be a test or a search for the function
`f` as an element, and a reader could not tell which from the call. A name with one role reads the same whatever is
passed. A default slot is no exception: `[3, 1].max(x => -x)` reads as "the largest by `-x`", and if the function
were taken as the default the call would answer `3` without a sign that the key was ignored.

**Examples.**

```go
[1, 2, 3].count(2)               // 1
[1, 2, 3].count_if(x => x > 1)   // 2
[1, 2, 3].count(x => x > 1)      // raises invalid_argument_type; hint: a function is a test: use count_if
[1, 2, 3].any(2)                 // raises invalid_argument_type — a quantifier takes a test
["bb", "a"].min_by(s => s.len()) // "a"
[3, 1].max(x => -x)              // raises invalid_argument_type; hint: a function goes to max_by
[3, 1].max_by(x => -x)           // 1
[].max(0)                        // 0 — a value is the default
```

**Pinned by.** `TestMatchTestForms`, `TestTestFormEdges`, `TestOrderFamily`, `TestEndDefaultIsNeverAFunction`.

## P-7 A member name exists because a rule generates it

**Statement.** A member name follows from the language's own rules (P-6, P-8, P-13). A name known from other
languages is admitted only when (1) it has one reading across the languages that use it, (2) it carries no other
meaning in Kavun, and (3) no member name already spells the operation — or it is half of a pair whose other half
has no spelling. Otherwise it is not a member and never an alias: calling it raises `invalid_method`, as any
name the type does not have, and the error's hint names the member to use (P-22).

**Check.** Do the languages that use the name agree on what it does? Does a Kavun member already spell it?

**Why.** An alias picks one tradition and misleads the others. Admitted: `any` / `all` / `none` (Ruby's `any?` /
`all?` / `none?`), `take_while` / `drop_while`, `rsort`. Not admitted: `filter` (it keeps in JavaScript and Python,
as Ruby's `select` does, while the English "filter out" drops; `keep_if` states it), `find` (the element in
JavaScript, an index in Python's `str.find`), `append` (elements in Python, Ruby and Go; other languages use the
name to join sequences), `partition` (in Ruby, two piles on an array — `[1, 2, 3, 4].partition(&:even?)` — and
head / separator / tail on a string — `"k=v".partition("=")`).

**Examples.**

```go
[1, 2].filter(x => x > 1)       // raises invalid_method: type array has no method filter
[1, 2].keep_if(x => x > 1)      // [2] — what the author writes instead
[1].append(3)                   // raises invalid_method: type array has no method append
[1].push(3)                     // [1, 3] — one element; concat joins a sequence
"a=b".partition("=")            // raises invalid_method: type string has no method partition
"a=b".split_once("=")           // ["a", "=", "b"] — or separate_if for two piles
[1].none(x => x > 1)            // true
[3, 1, 2].rsort()               // [3, 2, 1]
```

The CLI prints each refusal's hint after the error line:

```text
Runtime Error: invalid_method: type array has no method filter
	hint: use keep_if
Runtime Error: invalid_method: type array has no method append
	hint: use push (elements) or concat (sequences)
Runtime Error: invalid_method: type string has no method partition
	hint: use separate_if (two piles) or split_once (head, separator, tail)
```

**Pinned by.** `TestKeepReplacesFilter`, `TestMistakeCorpus` (the hints), `TestHintTables` (a row names no member
that exists, and every target it names does); the rest docs and review.

## P-8 A negated twin only where the negation has its own word

**Statement.** A member has a negated twin only where the negation is a word of its own: `keep` / `remove`,
`any` / `none`. Where `!` reads naturally, there is none: `!x.contains(v)`, `!x.all(f)`, `!x.is_empty()`.

**Check.** Does `!x.m(…)` read naturally, close to the word it negates?

**Why.** Every twin doubles a family (value form, `_if` form, `_in_place`). A twin that only spells `!` adds names
without adding meaning; a twin with its own word replaces a reading that `!` makes awkward ("not any").

**Examples.**

```go
[1, 2, 3].keep(1, 3)        // [1, 3]
[1, 2, 3].remove(1, 3)      // [2]
[1].none(x => x > 1)        // true
![1].contains(2)            // true
```

**Pinned by.** Docs and review.

## P-9 A callback takes the forms `for` takes

**Statement.** Every element callback is called in the fewest form it accepts, and the forms are the ones `for`
takes: `(element)`, else `(index, element)`; on a dict `(key)`, else `(key, value)`. A `reduce` callback takes
`(acc, element)`, else `(acc, index, element)`; a `sort_with` comparator two elements; `fin.root` /
`fin.brackets` `x`. No member defines a form of its own, and the result never depends on the form.

**Check.** Does the new callback member use one of these forms, chosen by the callable's arity alone?

**Why.** One rule to learn, the one a loop already taught; a builtin or a bound member works as a callback like a
lambda; a lambda is the one adapter.

**Examples.**

```go
["a", "b"].map(func(i, x) { return string(i) + x })   // ["0a", "1b"]
["1", "2"].map(int)                                    // [1, 2]
dict({a: 1, b: 2}).keep_if((k, v) => v > 1)            // dict({"b": 2})
dict({a: 1, b: 2}).any(k => k == "b")                  // true — one argument: the key
```

**Pinned by.** `TestCallbackForm`, `TestForInSoloYieldsElement`.

## P-10 A contextual default is a value a reader can state

**Statement.** An argument has a default only when a reader states what the call does without the docs, and no
other language gives the call another meaning. The default is a value — a set, a fill — never a test. Today:
`trim()` / `trim_start()` / `trim_end()` (text: whitespace ∪ NUL; array: `undefined`), `split()` (whitespace),
the pad fill (the space; array: `undefined`).

**Check.** Would every reader say the same thing about the call with the argument left out?

**Why.** `trim()` reads the same everywhere. `count()` reads as the length in other languages;
any other default for it would be a guess each reader makes differently.

**Examples.**

```go
"  ab  ".trim()                         // "ab"
[undefined, 0, 1, undefined].trim()     // [0, 1] — zeros are data
[1, 2].count()                          // raises wrong_num_arguments
[1, 0, 2].count_if(is_true)             // 2
```

**Pinned by.** `TestContextualDefaults`, `TestIsSpace`.

## P-11 One argument is one thing; a member never unpacks a collection

**Statement.** One argument is one thing to look for; several things are several arguments, read as a set. A
member never unpacks a collection it is given — the caller spreads it (`xs...`). On an array every argument is an
element, an array included; on text, a range or a dict an array argument raises with the hint to spread it.

**Check.** Could an argument be read either as one value or as a group of values? Then it is one value.

**Why.** If an array argument were a group, `rows.contains(row)` would look for the row's cells, and a row could
not be looked for at all. Spreading at the call puts "these several" where a reader sees it.

**Examples.**

```go
[[1], [2]].contains([1])        // true — an array is one element
[1, 2].contains([1, 2])         // false
xs := [1, 3]
[1, 2, 3].remove(xs...)         // [2]
"abc".contains(["a"])           // raises invalid_argument_type; hint: to pass several, spread it: s.contains(xs...)
```

**Pinned by.** `TestArgumentRoles`, `TestInOperatorReadings`.

## P-12 The verb fixes element or sequence

**Statement.** Whether an argument is one element or a sequence of them is fixed by the verb, never by the
argument's type. The sequence verbs are `concat`, `concat_first`, `+`, `has_prefix`, `has_suffix`,
`remove_prefix`, `remove_suffix`; every other member takes elements (`push`, `push_first`, `insert`, `splice`'s
items, `replace`, the pad fill, the `trim` set, the match family).

**Check.** Name what the verb adds, looks for or replaces: one element, or a run of them?

**Why — and why the pair is `push` / `concat`.** One name for both roles has to let the argument's type decide,
and then adding an array as one row silently joins its cells. `push` adds elements and `concat` joins sequences,
as in JavaScript and Ruby (JavaScript's `concat` also takes a non-array as one element; Kavun's refuses it);
`append` names the element side in Python, Ruby and Go (`append(s, x)`, with `append(s, xs...)` to spread) and
the joining side elsewhere (P-7).

**Examples.**

```go
[1].push([2, 3])                // [1, [2, 3]]
[1].concat([2, 3])              // [1, 2, 3]
[1].concat(2)                   // raises invalid_argument_type — one element is push
[1, 2, 3].has_prefix([1, 2])    // true
[1, 2, 3].has_prefix(1)         // raises invalid_argument_type; hint: to match one element, wrap it: [x]
```

**Pinned by.** `TestArgumentRoles`, `TestConcatAllOrNothing`, `TestMatrix_SequenceConcat`.

## P-13 The order of qualifiers in a name

**Statement.** A name is the operation and its variant (`trim_start`, `index_last`, `rsort`), then the
argument-role suffix (`_if`, `_by`, `_with`), then `_in_place`. Every qualifier is a suffix; none is a prefix.

**Check.** Read the name left to right: what is done, at which end or in which direction, by what argument, to
which receiver.

**Why.** One order makes every name derivable from its parts, so an author who knows `trim_start` and `_if` can
write `trim_start_if_in_place` without looking it up.

**Examples.**

```go
"  ab".trim_start_if(c => c.is_space())     // "ab"
[1, 2, 1].index_last_if(x => x == 1)        // 2
[3, 1, 2].rsort_by_in_place(x => x)         // [3, 2, 1]
```

**Pinned by.** Docs and review.

## P-14 Members and operators correspond

**Statement.** An operator is its member narrowed to one value operand, after the universal operator rules (an
`undefined` operand whose value is needed raises — P-21 — and an `error` operand raises): `+` is `concat` (on a dict, `merge`), `in` is `contains`, `*` is
`repeat`. An operator exists on a type only where a reader can say what it does: `-` is not defined on `array`,
`string`, `runes`, `bytes` or `dict`.

**Check.** Can a reader say what `x op y` does on this type without the docs? Does the member accept every operand
the operator accepts, with the same result?

**Why.** An operator is read at a glance; one whose meaning has to be looked up (`"banana" - "an"`: one
occurrence, every occurrence, set difference?) is worse than the member that states it.

**Examples.**

```go
"ab" + "cd"                 // "abcd"
[1, 2] + [3]                // [1, 2, 3]
[1, 2] + 3                  // raises invalid_binary_operator; hint: + joins two arrays; to add one element, use push
"banana" - "an"             // raises invalid_binary_operator; hint: - is not defined on a collection: use remove
"banana".remove("an")       // "ba"
```

**Pinned by.** `TestMatrix_MemberOperatorParity`, `TestMatrix_SequenceRemoval`, `TestDictSubParity`,
`TestInOperatorReadings`.

## P-15 Non-mutating by default; `_in_place` mutates the body

**Statement.** Every member leaves its receiver unchanged and answers a new value. A mutating twin is named with
`_in_place`, mutates the receiver's body through its pointer (visible through every alias), returns the receiver,
and raises `not_mutable` on a frozen receiver. A member that only makes a new header (freezing, a view) is not
`_in_place`.

**Check.** Does the member change the receiver's body? Then it is the `_in_place` twin of a pure member, never a
plain name.

**Why.** A caller trusts what a call does to a shared container by reading its name. The optimizer folds every
member it may treat as pure: an unsuffixed mutating member would be folded away.

**Examples.**

```go
x := [2, 1]
x.sort()                    // [1, 2] — x is still [2, 1]
x.sort_in_place()           // [1, 2] — x is now [1, 2]
x.freeze().push_in_place(3) // raises not_mutable
```

**Pinned by.** `TestInPlaceTwinErrors`, `TestNotMutableKind`, `TestOptimizer_MethodCallPurityGate`.

## P-16 The receiver decides the result type

**Statement.** In a mixed text operation the receiver — the left operand of an operator — decides the result
type.

**Check.** Is the result's type read off the receiver, whatever the argument's type?

**Why.** One rule, readable at the call; no ranking of types for a reader to remember.

**Examples.**

```go
"ab" + u"cd"                // "abcd" — a string
u"ab" + "cd"                // u"abcd" — runes
```

**Pinned by.** `TestMatrix_SequenceConcat`.

## P-17 A constructor constructs

**Statement.** `T(x)` on an `x` that already is a `T` answers a new, independent, mutable shallow copy;
`x.copy()` is the deep spelling. Only the `_view` constructors share, and only a member's trailing default is
answered as it is.

**Check.** Can a conversion's result ever alias its argument?

**Why.** `array(a)` that sometimes answered `a` itself would make every write through the result a possible write
into the caller's data.

**Examples.**

```go
x := [1, 2]
y := array(x)
y.push_in_place(3)          // [1, 2, 3]
x                           // [1, 2]
```

**Pinned by.** `TestConstructorSameTypeConstructs`, `TestSameTypeConversionConstructs`.

## P-18 Literals come in two kinds

**Statement.** `"..."`, `u"..."`, `b"..."` and the scalar literals are compile-time constants — one shared,
immutable value. `[...]` and `{...}` hold expressions, so they are built per evaluation and are mutable.

**Check.** Is the literal's content fixed in the source? Then it is a constant.

**Why.** Text written in a program is constant text; a container literal is built from values only known at run
time. Construct a writable copy when one is wanted: `bytes(b"ab")`.

**Examples.**

```go
b"ab".push_in_place('c')            // raises not_mutable
bytes(b"ab").push_in_place('c')     // bytes([97, 98, 99])
```

**Pinned by.** `TestMemberFunctionAppendInPlace` (a text literal's `_in_place` raises `not_mutable`); the rest
docs and review.

## P-19 Text conversions are total

**Statement.** Every conversion among `byte`, `bytes`, `string` and `runes` is total and lossless: an octet no
decoder reads as a symbol becomes its own escape rune (U+DC80–U+DCFF) and encodes back to that octet. Nothing
raises and nothing becomes U+FFFD; the one partial boundary is `json.encode` on text holding escapes.

**Check.** Does the new text path go through the codec, and does a round trip give back the octets it started
with?

**Why.** Text that is not valid UTF-8 is data too — a file, an export, a frame — and a script must be able to
read, hold and write it back unchanged.

**Examples.**

```go
bytes([0x61, 0xff]).string().bytes() == bytes([0x61, 0xff])   // true
bytes([0x61, 0xff]).string().is_utf8()                         // false
```

**Pinned by.** `TestUndecodableText`, `TestStringMembersAgreeWithRunes`.

## P-20 Arithmetic raises rather than wrapping

**Statement.** `int` overflow, a rune out of range, a float result of NaN or ±Inf raise. `byte` is the one modular
type, and says so.

**Check.** Can the new arithmetic path produce a value that is not the mathematical result?

**Why.** A wrapped amount is a wrong amount that looks right.

**Examples.**

```go
9223372036854775807 + 1    // raises invalid_value
byte(255) + byte(1)        // byte(0) — byte is modular
```

**Pinned by.** `TestArith_IntOverflowRaises`, `TestArith_RuneOverflowRaises`, `TestMathResultCheck`.

## P-21 `undefined` answers questions about itself; an operator that needs its value raises

**Statement.** `undefined` is absence, not a value: it answers the questions that are about it — `==` and `!=`,
truthiness (`!`, `?:`, `&&`, `||`, `if`, `is_true`) and `?=` — and every operator that needs its value raises:
arithmetic, bitwise, concatenation and order operators with `undefined` on either side, the unary `-` and `^`, and
the compound assignments and `++` / `--` built on them. `undefined in xs` answers on an array, where `undefined`
is an element like any other; text, a dict and a range refuse it as they refuse any argument of the wrong type.
Unary `+` answers its operand unchanged on every type, `undefined` included. A member built on an operator (`sum`,
`min`, `sort`, the `_by` orderings) follows the operator, and on a one-element receiver, where it runs none,
answers that element: `[undefined].min()` and `[undefined].sum()` are `undefined`, `[undefined, 1].min()` and
`[undefined].avg()` raise.

**Check.** Do we know the answer without knowing the value?

**Why.** A propagated `undefined` only fails later, further from its cause: `r.?age < 18` and `r.?age >= 18` would
both be falsy, a sort would place an absent element where the input order put it, and a total would come out
`undefined` three calls later. Raising at the operator names the absent operand where it met the operation; the
script says what absence means with a test or a default.

**Examples.**

```go
undefined == undefined           // true
undefined in [1, undefined]      // true
undefined in "abc"               // raises invalid_argument_type
!undefined                       // true
+undefined                       // undefined — unary + answers its operand unchanged
undefined + 1                    // raises invalid_binary_operator
1 < undefined                    // raises invalid_binary_operator
-undefined                       // raises invalid_unary_operator
[2, undefined, 1].sort()         // raises invalid_binary_operator
[undefined].sum()                // undefined — one element, no operator runs
[undefined].avg()                // raises invalid_binary_operator — avg divides
dict({a: 1}).get("b", 0) + 1     // 1 — a default states what absence means
[3, undefined].remove(undefined).sum()   // 3
```

**Pinned by.** `TestMatrix_Universal`, `TestMatrix_Unary`, `TestUndefinedOperand`, `TestOrderFamily`.

## P-22 The message says what happened; the hint says what to do

**Statement.** An error's message states the fact: who refused, what was expected, what was given. What to write
instead is the error's hint, a separate part: the host reads it (`RuntimeError.Hint()`, the CLI's `hint:` line), a
script never does. A hint is advice for the author of the script, never data — a program branches on the kind and
reads the payload. A hint is given only where following it works: wrong advice is worse than none. A hint never
lists names that can be data — the keys of a dict, the field names of a record — while member names, module
exports and the identifiers in scope can be suggested.

**Check.** Would the sentence change if a better alternative were added to the language? Then it is advice, and it
belongs in the hint. Does the advised spelling run on every receiver the hint fires on?

**Why.** A message that mixes fact and advice is longer to read, and its advice cannot be turned off, tested on
its own or changed without changing what hosts match. Kept apart, the message stays the record of what happened
and the hint can grow as the language does. Advice that does not work sends the author further from the fix than
no advice at all, and a name echoed from data can carry what the script was handling into a log.

**Examples.**

```go
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
e := try(func() { return "abc".uper() })
e.kind()                      // "invalid_method"
e.value()                     // "type string has no method uper" — the message: no advice in it
e.hint()                      // raises invalid_method — a script cannot read the hint
[1, 2, 3].keep(x => x > 1)    // raises invalid_argument_type; hint: a function is a test: use keep_if
r := {anna: 1}
r.ann                         // raises key_not_found; hint: write r.?ann if the field may be absent
```

The host sees the hint (the CLI prints it after the error line); for the record, no field name is offered — the
record may come from decoded data:

```text
Runtime Error: invalid_method: type string has no method uper
	hint: did you mean upper?
Runtime Error: key_not_found: (field access) "ann" not found in record
	hint: write r.?ann if the field may be absent
```

**Pinned by.** `TestMistakeCorpus` (every hint, exact, and the near misses that must have none — the decoded
record among them), `TestHintAdvice` and `TestSituationalHintAdvice` (the advice runs), `TestHintTables`,
`TestErrorHint` (scripts cannot read it; `Error()` never holds it), `TestErrorTextHint`, `TestCheckStyle`.

## P-23 A function has no equality and no truth value

**Statement.** `==` asks whether two values hold the same data, and a function — a value of the type `function`: a
script function, a builtin, a host closure, a bound member — is not data. As a direct operand of `==` or `!=` a
function raises — only `undefined` may be compared with it, the presence test — and in a boolean context (`if`,
`?:`, `!`, the left operand of `&&` / `||`, `is_true`, a test callback's result) it raises `invalid_value`. Inside a
container's equality a function slot matches a function slot and the functions are not compared; a function
against any other value is unequal. `unique` and `dedup` raise on any function element, wherever it sits. A
placeholder expression written as an operand of `==` / `!=` (`_.phase == "Running"`) is a function too: a compile
error. Identity is `f.is_same(g)`; presence is `cb != undefined`; a default is `cb ?= default_fn`. A host type whose
values are callable is not the type `function`: it keeps its own equality and truth hooks
([extending_types.md](extending_types.md#a-callable-host-type-keeps-its-own-equality-and-truth)).

**Check.** Could the operation compare two functions, or ask one whether it is true?

**Why.** Functions deliberately have no comparison and no truth value: a misspelled or unfinished call that
silently compares or tests as true — `s.is_empty == true`, `if s.is_empty { … }` — costs more than comparing
functions gains. For containers: comparing two records asks whether they have the same fields and the same
state; as with objects, the member functions are never what is compared.

**Examples.**

```go
s := "abc"
s.is_empty == true                  // raises invalid_binary_operator; hint: is_empty is a function: call it, x.is_empty()
s.is_empty ? 1 : 2                  // raises invalid_value
s.is_empty() ? 1 : 2                // 2
f := func(x) { return x * 2 }
g := f
f == g                              // raises invalid_binary_operator
f.is_same(g)                        // true
f != undefined                      // true
make_account := func(n) {
    acc := {balance: n}
    acc.deposit = func(x) { acc.balance += x }
    return acc
}
make_account(1) == make_account(1)  // true — same fields, same state
make_account(1) == make_account(2)  // false
[f, len].contains(1)                // false — a function element matches no value
[f, 1, 1].unique()                  // raises invalid_value — a function element cannot be compared
[[f], [len]].unique()               // [[<compiled-function:f/1>]] — a nested function is a slot
cb := undefined
cb ?= f
cb(3)                               // 6
```

A placeholder wraps only the node it is a direct operand of, so `_.phase == "Running"` is a lambda compared with a
string — refused when the script is compiled:

```go
xs := [{phase: "Running"}, {phase: "Done"}]
xs.keep_if(_.phase == "Running")
// Compile Error: a placeholder expression cannot be an operand of ==
//     hint: write the whole test as a function: x => x.name == value
xs.keep_if(x => x.phase == "Running")   // [{"phase": "Running"}]
```

**Pinned by.** `TestFunctionEquality`, `TestFunctionIsSame`, `TestFunctionElementSearches`, `TestFunctionTruth`,
`TestMatrix_Function`.
