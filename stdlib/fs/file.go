package fs

import (
	"fmt"
	"os"
	"time"
	"unsafe"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// fs.file is an open file. It is owned by the fs module — answered by fs.open, fs.open_file and fs.create — and
// registered by it (core.ModuleBuilder.Type). It is a handle on the world: every member is impure, and
// two values are equal only when they are the same handle. A file is created mutable, and a frozen one answers reads
// only — name and stat; every other member raises not_mutable: a frozen value changes nothing it holds
// (docs/extending_types.md).

const fileTypeName = "fs.file"

// NewFileValue wraps an open file, as a mutable value: a frozen one answers reads only.
func NewFileValue(f *os.File) core.Value {
	return core.Value{Type: value.FsFile, Ptr: unsafe.Pointer(f)}
}

// FileOf unwraps an fs.file value.
func FileOf(v core.Value) *os.File {
	return (*os.File)(v.Ptr)
}

// An open file, as `fs.open`, `fs.open_file` and `fs.create` answer it.
//
// ## Overview
//
// `fs.file` is a handle on the world: it is owned by the [`fs`](kavun:module/fs) module, every member touches the file
// system, and a refusal raises `io` naming the member (`(fs.file.read) read …: bad file descriptor`). It has no text
// content, so it renders instead (`format(f)` → `<fs.file:./out.txt>`) and has no `string()`.
//
// ```go
// fs := import("fs")
// f := fs.create("./out.txt")
// f.write_string("hello")      // => 5 — the number of bytes written
// f.seek(0, fs.seek_set)       // => 0
// buf := bytes(b"\x00", 5)
// f.read(buf)                  // => 5 — buf now holds "hello"
// f.stat().size                // => 5
// f.close()
// ```
//
// ## Frozen files
//
// A frozen handle answers reads only: `name` and `stat` work on a frozen file, and every other member — `read`,
// `write`, `write_string`, `seek`, `read_dir_names`, `close`, `sync`, `chmod`, `chown`, `chdir` — raises
// `not_mutable`. A handle cannot be duplicated, so `freeze` answers the same handle frozen: nothing changes it through
// the frozen value, while the receiver keeps reading and writing it (and `copy` answers the file itself, frozen or
// not).
//
// ```go
// fs := import("fs")
// f := fs.create("./frozen.txt")
// z := freeze(f)
// z.write_string("x")          // Error: not_mutable
// z.name()                     // => "./frozen.txt"
// f.write_string("x")          // => 1
// f.close()
// ```
//
// ## Operators
//
// | operator | reading |
// | --- | --- |
// | `==` / `!=` | the same open file (identity: two opens of one path are different files) |
// | `!` | a file is always truthy |
// | everything else | raises |
//
//kavun:type fs.file

// TypeFile is the fs.file type descriptor.
var TypeFile = core.ValueTypeDescr{
	Name:   core.ConstHook(fileTypeName),            // PURE by contract
	String: fileTypeString,                          // PURE by contract
	Format: core.RenderFormat,                       // PURE by contract
	IsTrue: core.Const2Hook[bool, error](true, nil), // PURE by contract
	Equal:  core.SamePtrEqual,                       // PURE by contract

	Methods: fileMethods,
}

// A file renders as <fs.file:NAME>; it has no text content, so no string() member.
func fileTypeString(v core.Value) string {
	return fmt.Sprintf("<%s:%s>", fileTypeName, FileOf(v).Name())
}

// NewStatValue is the frozen record fs.stat and file.stat() (ctx) answer: facts about a file at one moment. A
// modification time outside years 1…9999 — the file system's data, which no time can hold — raises io.
func NewStatValue(ctx string, fi os.FileInfo) (core.Value, error) {
	if !core.TimeInRange(fi.ModTime()) {
		return core.Undefined, errs.NewIOError(ctx, fmt.Errorf("modification time %s is outside years 1..9999", fi.ModTime().UTC().Format(time.RFC3339Nano)))
	}
	return core.NewRecordValue(map[string]core.Value{
		"name":      core.NewStringValue(fi.Name()),
		"mtime":     core.NewTimeValue(fi.ModTime()),
		"size":      core.IntValue(fi.Size()),
		"mode":      core.IntValue(int64(fi.Mode())),
		"directory": core.BoolValue(fi.IsDir()),
	}, true), nil
}
