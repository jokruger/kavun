package fs

import (
	"errors"
	"io"
	"os"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
)

// The fs module is the file system: files (the fs.file type), directories, links, permissions.

// The file system: files, directories, links, permissions.
//
// ```go
// fs := import("fs")
// f := fs.create("./out.txt")
// f.write_string("hello")
// f.close()
// string(fs.read_file("./out.txt"))   // => "hello" — read_file answers bytes
// fs.stat("./out.txt").size           // => 5
// ```
//
// The constants are the flags of [`open_file`](#open_file), combined with `|`; the whence of
// [`fs.file.seek`](kavun:type/fs.file/seek); and the bits of a file mode, the `mode` of [`stat`](#stat).
//
// An open file is an [`fs.file`](kavun:type/fs.file): `name`, `read(buffer)`, `write(bytes)`, `write_string(s)`,
// `seek(offset, whence)`, `stat`, `sync`, `chmod`, `chown`, `chdir`, `read_dir_names(n)`, `close`.
//
// **Failures.** Everything the world can refuse raises kind `io`, with the operation named in the message:
// `(fs.remove) remove /nope: no such file or directory`. A function whose success has no result answers `undefined`.
//
//kavun:module fs id=value.ModuleFs impure

// moduleExtras declares what the directives do not: the module's owned type.
func moduleExtras(m *core.ModuleBuilder) {
	m.Type(value.FsFile, fileTypeName, TypeFile)
}

// The [`open_file`](#open_file) flag that opens the file read-only.
//
//kavun:const int o_rd
var constORd = core.IntValue(int64(os.O_RDONLY))

// The [`open_file`](#open_file) flag that opens the file write-only.
//
//kavun:const int o_wr
var constOWr = core.IntValue(int64(os.O_WRONLY))

// The [`open_file`](#open_file) flag that opens the file for reading and writing.
//
//kavun:const int o_rdwr
var constORdwr = core.IntValue(int64(os.O_RDWR))

// The [`open_file`](#open_file) flag that makes every write append to the end of the file.
//
//kavun:const int o_append
var constOAppend = core.IntValue(int64(os.O_APPEND))

// The [`open_file`](#open_file) flag that creates the file when it does not exist.
//
//kavun:const int o_create
var constOCreate = core.IntValue(int64(os.O_CREATE))

// The [`open_file`](#open_file) flag that, with [`o_create`](#o_create), refuses a file that already exists.
//
//kavun:const int o_excl
var constOExcl = core.IntValue(int64(os.O_EXCL))

// The [`open_file`](#open_file) flag that opens the file for synchronous I/O.
//
//kavun:const int o_sync
var constOSync = core.IntValue(int64(os.O_SYNC))

// The [`open_file`](#open_file) flag that truncates a regular writable file to zero length on opening.
//
//kavun:const int o_trunc
var constOTrunc = core.IntValue(int64(os.O_TRUNC))

// The [`fs.file.seek`](kavun:type/fs.file/seek) whence that counts the offset from the start of the file.
//
//kavun:const int seek_set
var constSeekSet = core.IntValue(int64(io.SeekStart))

// The [`fs.file.seek`](kavun:type/fs.file/seek) whence that counts the offset from the current position.
//
//kavun:const int seek_cur
var constSeekCur = core.IntValue(int64(io.SeekCurrent))

// The [`fs.file.seek`](kavun:type/fs.file/seek) whence that counts the offset from the end of the file.
//
//kavun:const int seek_end
var constSeekEnd = core.IntValue(int64(io.SeekEnd))

// The file mode bit of a directory.
//
//kavun:const int mode_dir
var constModeDir = core.IntValue(int64(os.ModeDir))

// The file mode bit of an append-only file.
//
//kavun:const int mode_append
var constModeAppend = core.IntValue(int64(os.ModeAppend))

// The file mode bit of an exclusive-use file.
//
//kavun:const int mode_exclusive
var constModeExclusive = core.IntValue(int64(os.ModeExclusive))

// The file mode bit of a temporary file (Plan 9 only).
//
//kavun:const int mode_temporary
var constModeTemporary = core.IntValue(int64(os.ModeTemporary))

// The file mode bit of a symbolic link.
//
//kavun:const int mode_symlink
var constModeSymlink = core.IntValue(int64(os.ModeSymlink))

// The file mode bit of a device file.
//
//kavun:const int mode_device
var constModeDevice = core.IntValue(int64(os.ModeDevice))

// The file mode bit of a named pipe (FIFO).
//
//kavun:const int mode_named_pipe
var constModeNamedPipe = core.IntValue(int64(os.ModeNamedPipe))

// The file mode bit of a Unix domain socket.
//
//kavun:const int mode_socket
var constModeSocket = core.IntValue(int64(os.ModeSocket))

// The set-user-ID file mode bit.
//
//kavun:const int mode_set_uid
var constModeSetUID = core.IntValue(int64(os.ModeSetuid))

// The set-group-ID file mode bit.
//
//kavun:const int mode_set_gid
var constModeSetGID = core.IntValue(int64(os.ModeSetgid))

// The file mode bit of a Unix character device, set together with [`mode_device`](#mode_device).
//
//kavun:const int mode_char_device
var constModeCharDevice = core.IntValue(int64(os.ModeCharDevice))

// The sticky file mode bit.
//
//kavun:const int mode_sticky
var constModeSticky = core.IntValue(int64(os.ModeSticky))

// The mask of a file mode's type bits: `mode & fs.mode_type` is 0 for a regular file.
//
//kavun:const int mode_type
var constModeType = core.IntValue(int64(os.ModeType))

// The mask of a file mode's Unix permission bits, octal 777.
//
//kavun:const int mode_perm
var constModePerm = core.IntValue(int64(os.ModePerm))

// Open a file for reading.
//
// `path` is a `string`.
//
//kavun:fn open slot=0 impure func(string path) fs.file
func fsOpen(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.open", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	res, err := os.Open(s1)
	if err != nil {
		return modkit.RaiseIO("fs.open", err)
	}
	return NewFileValue(res), nil
}

// Open a file with flags and permission bits.
//
// `path` is a `string` and `flag` and `perm` are `int`s.
//
//kavun:fn open_file slot=1 impure func(string path, int flag, int perm) fs.file
func fsOpenFile(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.open_file", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.open_file", "flag", args[1])
	if err != nil {
		return core.Undefined, err
	}
	i3, err := core.IntArg("fs.open_file", "perm", args[2])
	if err != nil {
		return core.Undefined, err
	}
	res, err := os.OpenFile(s1, int(i2), os.FileMode(i3))
	if err != nil {
		return modkit.RaiseIO("fs.open_file", err)
	}
	return NewFileValue(res), nil
}

// Create (or truncate) a file.
//
// `path` is a `string`.
//
//kavun:fn create slot=2 impure func(string path) fs.file
func fsCreate(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.create", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	res, err := os.Create(s1)
	if err != nil {
		return modkit.RaiseIO("fs.create", err)
	}
	return NewFileValue(res), nil
}

// Read a whole file.
//
// `path` is a `string`.
//
//kavun:fn read_file slot=3 impure func(string path) bytes
func fsReadFile(vm core.VM, args []core.Value) (ret core.Value, err error) {
	fname, err := core.TextArg("fs.read_file", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	bytes, err := readFile(vm, "fs.read_file", fname)
	if err != nil {
		return modkit.RaiseIO("fs.read_file", err) // a charge's refusal passes unchanged (modkit.Fatal)
	}
	return core.NewBytesValue(bytes, false), nil
}

// Answer a frozen record `{name, mtime, size, mode, directory}` of facts about a file.
//
// `path` is a `string`.
//
//kavun:fn stat slot=4 impure func(string path) record
func fsStat(vm core.VM, args []core.Value) (ret core.Value, err error) {

	fname, err := core.TextArg("fs.stat", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}

	stat, err := os.Stat(fname)
	if err != nil {
		return modkit.RaiseIO("fs.stat", err)
	}

	return NewStatValue("fs.stat", stat)
}

// Create a directory.
//
// `path` is a `string` and `perm` is an `int`.
//
//kavun:fn mkdir slot=5 impure func(string path, int perm) undefined
func fsMkdir(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.mkdir", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.mkdir", "perm", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.mkdir", os.Mkdir(s1, os.FileMode(i2)))
}

// Create a directory and every missing parent; see [`mkdir`](#mkdir).
//
// `path` is a `string` and `perm` is an `int`.
//
//kavun:fn mkdir_all slot=6 impure func(string path, int perm) undefined
func fsMkdirAll(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.mkdir_all", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.mkdir_all", "perm", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.mkdir_all", os.MkdirAll(s1, os.FileMode(i2)))
}

// Remove a file or an empty directory.
//
// `path` is a `string`.
//
//kavun:fn remove slot=7 impure func(string path) undefined
func fsRemove(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.remove", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.remove", os.Remove(s1))
}

// Remove a file or a whole tree; see [`remove`](#remove).
//
// `path` is a `string`.
//
//kavun:fn remove_all slot=8 impure func(string path) undefined
func fsRemoveAll(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.remove_all", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.remove_all", os.RemoveAll(s1))
}

// Rename or move a file.
//
// `old_path` and `new_path` are `string`s.
//
//kavun:fn rename slot=9 impure func(string old_path, string new_path) undefined
func fsRename(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.rename", "old_path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	s2, err := core.TextArg("fs.rename", "new_path", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.rename", os.Rename(s1, s2))
}

// Truncate a file to `size` bytes.
//
// `path` is a `string` and `size` is an `int`.
//
//kavun:fn truncate slot=10 impure func(string path, int size) undefined
func fsTruncate(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("fs.truncate", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.truncate", "size", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.truncate", os.Truncate(s1, i2))
}

// Set a file's permission bits.
//
// `path` is a `string` and `mode` is an `int`.
//
//kavun:fn chmod slot=11 impure func(string path, int mode) undefined
func fsChmod(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.chmod", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.chmod", "mode", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.chmod", os.Chmod(s1, os.FileMode(i2)))
}

// Set a file's owner and group; see [`chmod`](#chmod).
//
// `path` is a `string` and `uid` and `gid` are `int`s.
//
//kavun:fn chown slot=12 impure func(string path, int uid, int gid) undefined
func fsChown(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("fs.chown", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.chown", "uid", args[1])
	if err != nil {
		return core.Undefined, err
	}
	i3, err := core.IntArg("fs.chown", "gid", args[2])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.chown", os.Chown(s1, int(i2), int(i3)))
}

// Set a symbolic link's own owner and group; see [`chmod`](#chmod).
//
// `path` is a `string` and `uid` and `gid` are `int`s.
//
//kavun:fn lchown slot=13 impure func(string path, int uid, int gid) undefined
func fsLchown(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("fs.lchown", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	i2, err := core.IntArg("fs.lchown", "uid", args[1])
	if err != nil {
		return core.Undefined, err
	}
	i3, err := core.IntArg("fs.lchown", "gid", args[2])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.lchown", os.Lchown(s1, int(i2), int(i3)))
}

// Create a hard link.
//
// `old_path` and `new_path` are `string`s.
//
//kavun:fn link slot=14 impure func(string old_path, string new_path) undefined
func fsLink(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.link", "old_path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	s2, err := core.TextArg("fs.link", "new_path", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.link", os.Link(s1, s2))
}

// Create a symbolic link; see [`link`](#link).
//
// `old_path` and `new_path` are `string`s.
//
//kavun:fn symlink slot=15 impure func(string old_path, string new_path) undefined
func fsSymlink(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.symlink", "old_path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	s2, err := core.TextArg("fs.symlink", "new_path", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return modkit.Done("fs.symlink", os.Symlink(s1, s2))
}

// Answer the target of a symbolic link; see [`link`](#link).
//
// `path` is a `string`.
//
//kavun:fn read_link slot=16 impure func(string path) string
func fsReadlink(vm core.VM, args []core.Value) (core.Value, error) {
	s1, err := core.TextArg("fs.read_link", "path", args[0])
	if err != nil {
		return core.Undefined, err
	}
	res, err := os.Readlink(s1)
	if err != nil {
		return modkit.RaiseIO("fs.read_link", err)
	}
	if err := core.Charge(vm, "fs.read_link", core.StringFootprint(len(res))); err != nil {
		return core.Undefined, err
	}
	return core.NewStringValue(res), nil
}

// Answer the system temporary directory.
//
//kavun:fn temp_dir slot=17 impure func() string
func fsTempDir(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s := os.TempDir()
	if err := core.Charge(vm, "fs.temp_dir", core.StringFootprint(len(s))); err != nil {
		return core.Undefined, err
	}
	return core.NewStringValue(s), nil
}

// readFile is os.ReadFile charging what it reads to vm's run, for name: the size the file states, before the buffer
// is made, then each growth (core.Growth) when the file holds more than it stated (a file growing meanwhile, a
// special file stating 0).
func readFile(vm core.VM, name, path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size := 0
	if info, err := f.Stat(); err == nil {
		if n := info.Size(); n > 0 && int64(int(n)) == n {
			size = int(n)
		}
	}
	size++ // one octet more than stated, to see end of file without growing
	size = max(size, 512)
	var g core.Growth
	if err := g.Grow(vm, name, core.BytesFootprint(size)); err != nil {
		return nil, err
	}
	data := make([]byte, 0, size)
	for {
		n, err := f.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return data, nil
			}
			return nil, err
		}
		if len(data) == cap(data) {
			c := 2 * cap(data)
			if err := g.Grow(vm, name, core.BytesFootprint(c)); err != nil {
				return nil, err
			}
			grown := make([]byte, len(data), c)
			copy(grown, data)
			data = grown
		}
	}
}
