package io

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
)

// The script's console: print, write and read on the VM's standard streams.
//
// It writes to the VM's stdout and reads from its stdin — the process streams unless the host redirects them
// (`VM.SetStdout`, `VM.SetStdin`, see [embedding.md § Standard streams](kavun:doc/embedding#standard-streams)).
//
// | | line-oriented | raw stream |
// | --- | --- | --- |
// | output | `print(...values)` | `write(...values)` |
// | input | `read_line([default])` | `read([n])` |
//
// Example:
//
// ```go
// io := import("io")
// io.print("sum:", 20 + 22)            // sum: 42
// io.write("a", "b"); io.write("c\n")  // abc
// name := io.read_line("anonymous")    // one line of input, or "anonymous" at end of input
// head := io.read(4)                   // the next 4 symbols ("" at end of input)
// rest := io.read()                    // everything after them ("" when nothing is left)
// ```
//
// Both readers share one input buffer, so `read_line` followed by `read` loses nothing. Octets that are not valid
// UTF-8 come through unchanged; each counts as one symbol, as in every text conversion.
//
// Failures: `io` (an output or input stream the world refused); `not_found` (end of input for `read_line` without a
// default); `invalid_value` (a negative count); `invalid_argument_type`; `wrong_num_arguments`.
//
//kavun:module io id=value.ModuleIo impure

// Print the values separated by spaces, then a newline.
//
// Text prints as its content, everything else as its render.
//
//kavun:fn print slot=0 impure func(any ...values) undefined
func ioPrint(vm core.VM, args []core.Value) (core.Value, error) {
	parts, err := printArgs(vm, "io.print", args)
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("io.print", writeOut(vm, fmt.Sprintln(parts...)))
}

// Write the values concatenated — no separator, no newline.
//
// The building block for output assembled piece by piece.
//
//kavun:fn write slot=1 impure func(any ...values) undefined
func ioWrite(vm core.VM, args []core.Value) (core.Value, error) {
	parts, err := printArgs(vm, "io.write", args)
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("io.write", writeOut(vm, fmt.Sprint(parts...)))
}

func writeOut(vm core.VM, s string) error {
	_, err := io.WriteString(vm.Stdout(), s)
	return err
}

// Read one line of input without its terminator (`\n` or `\r\n`).
//
// A last line with no terminator is still a line. At end of input it raises `not_found`
// (`(io.read_line) end of input`), unless a default is given — then the default is answered: a `string` (text, a rune
// or a byte, as its text), or `undefined` to tell end of input; another type raises `invalid_argument_type` before
// anything is read. (`""` is a valid line, so end of input cannot answer it.)
//
//kavun:fn read_line slot=2 impure func([string ?default]) string ?line
func ioReadLine(vm core.VM, args []core.Value) (core.Value, error) {
	args, err := core.WithDefault(args, 0, core.ConvDefault("io.read_line", "string"), nil)
	if err != nil {
		return core.Undefined, err
	}
	line, err := readLine(vm, stdinReader(vm)) // a charge's refusal passes RaiseIO unchanged (modkit.Fatal)
	if err != nil && !errors.Is(err, io.EOF) {
		return modkit.RaiseIO("io.read_line", err)
	}
	if err != nil && line == "" { // end of input; a last line without a terminator is still a line
		if len(args) == 1 {
			return args[0], nil
		}
		// a miss, not io: the stream did not fail, it holds no more lines
		e := errs.NewNotFoundError("io.read_line", "end of input")
		e.Hint = func() string { return hint.Fit("pass a default: io.read_line(undefined)") }
		return core.Undefined, e
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return core.NewStringValue(line), nil
}

// Read the rest of the input, or with `n`, the next `n` symbols.
//
// Without `n`, the rest of the input. With `n`, the next `n` symbols — the unit of a string's `len()` and indexing —
// waiting for them unless the input ends first, so it answers fewer only at end of input. `""` only at end of input
// (and for `n == 0`), so a loop `for s := io.read(64); s != ""; s = io.read(64)` ends cleanly. A negative `n` raises
// `invalid_value`; `n` bounds the read, it is not an allocation.
//
//kavun:fn read slot=3 impure func([int n]) string
func ioRead(vm core.VM, args []core.Value) (core.Value, error) {
	br := stdinReader(vm)
	switch len(args) {
	case 0:
		s, err := readAll(vm, br)
		if err != nil {
			return modkit.RaiseIO("io.read", err)
		}
		return core.NewStringValue(s), nil
	case 1:
		n, err := core.IntArg("io.read", "n", args[0])
		if err != nil {
			return core.Undefined, err
		}
		if n < 0 {
			return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(io.read) count must not be negative, got %d", n))
		}
		s, err := readSymbols(vm, br, n)
		if err != nil {
			return modkit.RaiseIO("io.read", err)
		}
		return core.NewStringValue(s), nil
	default:
		return core.Undefined, core.ErrArgCount
	}
}

// readSymbols reads up to n symbols, fewer only at end of input. It grows with what arrives, so a large n is a
// bound, not an allocation.
func readSymbols(vm core.VM, br *bufio.Reader, n int64) (string, error) {
	var b strings.Builder
	var g core.Growth
	for i := int64(0); i < n; i++ {
		r, size, err := br.ReadRune()
		if err == nil {
			if err := g.Grow(vm, "io.read", core.StringFootprint(b.Len()+size)); err != nil {
				return "", err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if r == utf8.RuneError && size == 1 { // an undecodable octet: keep the octet, not U+FFFD
			if err := br.UnreadRune(); err != nil {
				return "", err
			}
			c, err := br.ReadByte()
			if err != nil {
				return "", err
			}
			b.WriteByte(c)
			continue
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// stdinReader is the VM's buffered stdin; a VM that hands out a plain reader gets a buffer for this read only.
func stdinReader(vm core.VM) *bufio.Reader {
	r := vm.Stdin()
	if br, ok := r.(*bufio.Reader); ok {
		return br
	}
	return bufio.NewReader(r)
}

// printArgs renders each argument the way print shows it: text as its content, an enum element as its name,
// everything else as its render. The renders are charged to vm's run for the operation name before they are built
// (core.RenderBudget: a shared body renders once per occurrence, so a render can be far larger than what the run
// holds); the text the call writes is transient, the host's writer keeps it.
func printArgs(vm core.VM, name string, args []core.Value) ([]any, error) {
	budget := core.NewRenderBudget(vm, name)
	for _, arg := range args {
		if err := budget.Add(arg); err != nil {
			return nil, err
		}
	}
	out := make([]any, 0, len(args))
	for _, arg := range args {
		switch arg.Type {
		case value.Undefined, value.Bytes, value.Array, value.Record, value.Dict, value.IntRange:
			s, err := core.Render(vm, arg, name) // a container nested past core.MaxNestingDepth raises
			if err != nil {
				return nil, err
			}
			out = append(out, s)

		default:
			s, ok := arg.AsString()
			if !ok {
				s, ok = core.EnumElementName(arg) // an enum element prints its name
			}
			if !ok {
				s = arg.String()
			}
			out = append(out, s)
		}
	}
	return out, nil
}

// readLine reads up to and including the next '\n' (ReadString's answer), charging the line to vm's run as it grows
// (core.Growth) — a line is as long as the input makes it.
func readLine(vm core.VM, br *bufio.Reader) (string, error) {
	var b strings.Builder
	var g core.Growth
	for {
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 {
			if err := g.Grow(vm, "io.read_line", core.StringFootprint(b.Len()+len(chunk))); err != nil {
				return "", err
			}
			b.Write(chunk)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return b.String(), err
	}
}

// readAll reads to the end of input (io.ReadAll's answer), charging the text to vm's run as it grows (core.Growth).
func readAll(vm core.VM, r io.Reader) (string, error) {
	var b strings.Builder
	var g core.Growth
	buf := make([]byte, 32*1024) // transient: freed when the call returns
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if err := g.Grow(vm, "io.read", core.StringFootprint(b.Len()+n)); err != nil {
				return "", err
			}
			b.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			return b.String(), nil
		}
		if err != nil {
			return "", err
		}
	}
}
