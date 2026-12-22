package compiler

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/jokruger/kavun/errs"
)

// Module sources. A source module comes from a MOUNT only: a prefix and a read-only fs.FS the embedder gives the
// compiler (MountModules); the prefix "" is the root. A source module is named by its path from the mount root
// without the module-file extension (`import("rules/vat")` reads `vat.kvn` from the mount at "rules", or
// `rules/vat.kvn` from the mount at ""), the same name from anywhere: the importer's location plays no part. That
// name is the module's identity — the once-per-run cache key, cycle detection, every message, the names of its
// exported functions and of its body.
//
// A name is read from the mount with the LONGEST prefix covering it: that mount owns its subtree, so a name it does
// not hold is not found, even when a shorter covering mount holds the file (no fall-through). A name the owning
// mount holds and another covering mount holds too is a compile error at the import: no mount shadows another. A name that is a builtin module's and is
// found in a covering mount too is a compile error at the import (ambiguous); a name that is only a builtin module's
// never asks the mounts for more than that check.

// moduleMount is one mount: the prefix the names it holds start with ("" = the root) and its file system.
type moduleMount struct {
	prefix string
	fsys   fs.FS
}

// moduleSources is the module sources of a compile: its mounts, the one module-file extension, and the lookups
// the compile made, so a module file is read once per compile however many compiles of the program (the AST as
// written, the optimized one) import it. Every compiler of one compile shares it.
type moduleSources struct {
	mounts []moduleMount
	ext    string
	found  map[string]*moduleFile // the lookups made, by module name
	dirs   map[dirKey]dirListing  // the directory listings the lookups read (exactEntry)
}

// dirKey names a directory of a mount: the mount's prefix and the directory's path in its file system.
type dirKey struct{ prefix, dir string }

// dirListing is a directory's entry names, or the error that listing it answered.
type dirListing struct {
	names map[string]bool
	err   error
}

// moduleFile is what a lookup of a module name found: the file (its name as positions and messages spell it — the
// module name with the extension — and its source), or the error of the lookup, a compile error's message and hint.
type moduleFile struct {
	file     string
	src      []byte
	notFound bool   // in no covering mount
	msg      string // a refusal's message ("" = found, or not found)
	kind     string // a refusal's kind (errs.KindIO, errs.KindModuleAmbiguous)
	hint     string
}

func newModuleSources() *moduleSources {
	return &moduleSources{ext: DefaultSourceFileExt}
}

// ValidateMountPrefix answers the error MountModules gives for prefix, nil for a prefix it takes: "" (the root) or a
// slash-separated path in fs.ValidPath's sense other than ".", with no '\' or ':' (`rules`, `vendor/fin_rules`).
func ValidateMountPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if prefix == "." || !fs.ValidPath(prefix) || strings.ContainsAny(prefix, `\:`) {
		return fmt.Errorf("invalid mount prefix %q: a slash-separated path without '.', '..', empty elements, '\\' or ':', or \"\" for the root", prefix)
	}
	return nil
}

// ValidateModuleFileExt answers the error SetModuleFileExt gives for ext, nil for one it takes: a '.' followed by
// one or more ASCII letters, digits, '_' or '-' (`.kvn`, `.rules`, `.fin_v2`).
func ValidateModuleFileExt(ext string) error {
	ok := len(ext) >= 2 && ext[0] == '.'
	for i := 1; ok && i < len(ext); i++ {
		c := ext[i]
		ok = 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-'
	}
	if !ok {
		return fmt.Errorf("invalid module file extension %q: a '.' and ASCII letters, digits, '_' or '-' (\".kvn\")", ext)
	}
	return nil
}

// MountModules mounts fsys at prefix: an import of a name under prefix (`prefix/…`, or any name for the root "")
// reads the module file from fsys, at the name's path below the prefix with the module-file extension. fsys is
// read only. The same prefix mounted twice, an invalid prefix (ValidateMountPrefix) and a nil fsys are errors.
// For a directory on disk mount os.OpenRoot(dir).FS(): it keeps every read inside dir, symbolic links included
// (os.DirFS follows a symbolic link out of the directory).
func (c *Compiler) MountModules(prefix string, fsys fs.FS) error {
	if fsys == nil {
		return fmt.Errorf("mount %q: no file system", prefix)
	}
	if err := ValidateMountPrefix(prefix); err != nil {
		return err
	}
	for _, m := range c.sources.mounts {
		if m.prefix == prefix {
			return fmt.Errorf("mount %q: the prefix is already mounted", prefix)
		}
	}
	c.sources.mounts = append(c.sources.mounts, moduleMount{prefix: prefix, fsys: fsys})
	c.sources.found, c.sources.dirs = nil, nil
	return nil
}

// SetModuleFileExt sets the one module-file extension (".kvn" by default): an import of `rules/vat` reads
// `rules/vat` + ext. An invalid extension (ValidateModuleFileExt) is an error, and the extension stays.
func (c *Compiler) SetModuleFileExt(ext string) error {
	if err := ValidateModuleFileExt(ext); err != nil {
		return err
	}
	c.sources.ext = ext
	c.sources.found, c.sources.dirs = nil, nil
	return nil
}

// ModuleFileExt answers the module-file extension.
func (c *Compiler) ModuleFileExt() string {
	return c.sources.ext
}

// checkModuleName answers the refusal of an import name that names no source module whatever the mounts hold — a
// relative or absolute path, an empty element, a path fs.ValidPath refuses, the extension written — as the
// message, and the name the author may have meant ("" for none): the hint offers it when it resolves.
func (s *moduleSources) checkModuleName(name string) (msg, meant string) {
	const rooted = "a source module is named by its path from the mount root"
	elems := strings.Split(name, "/")
	switch {
	case strings.HasPrefix(name, "/"):
		return fmt.Sprintf("module name '%s' is an absolute path: %s", name, rooted), s.meantName(strings.TrimLeft(name, "/"))
	case slices.Contains(elems, ".") || slices.Contains(elems, ".."):
		return fmt.Sprintf("module name '%s' is a relative path: %s", name, rooted), s.meantName(name)
	case slices.Contains(elems, ""):
		return fmt.Sprintf("module name '%s' has an empty path element", name), s.meantName(name)
	case strings.ContainsAny(name, `\:`):
		return fmt.Sprintf("module name '%s' has a '\\' or ':': %s, its elements separated by '/'", name, rooted), ""
	case !fs.ValidPath(name):
		return fmt.Sprintf("module name '%s' is not a module path: %s", name, rooted), ""
	case strings.HasSuffix(name, s.ext):
		return fmt.Sprintf("module name '%s' carries the file extension: a source module is named without it", name),
			s.meantName(strings.TrimSuffix(name, s.ext))
	}
	return "", ""
}

// meantName answers the module name a refused spelling cleans to (path.Clean, the extension dropped), "" when it
// cleans to none: one that climbs above the root, or the root itself.
func (s *moduleSources) meantName(name string) string {
	name = path.Clean(name)
	name = strings.TrimSuffix(name, s.ext)
	if name == "" || name == "." || !fs.ValidPath(name) || strings.HasSuffix(name, "/") {
		return ""
	}
	return name
}

// lookup answers what the covering mounts hold for the module name, read once per compile: the file of the longest
// covering mount, not found when that mount does not hold it, or a refusal — another covering mount holds it too,
// or a covering mount answers an error other than "does not exist" (os.Root's refusal of a symbolic link leading out of it is one). name is a checked module
// name (checkModuleName).
func (s *moduleSources) lookup(name string) *moduleFile {
	if f, ok := s.found[name]; ok {
		return f
	}
	f := s.read(name)
	if s.found == nil {
		s.found = make(map[string]*moduleFile)
	}
	s.found[name] = f
	return f
}

func (s *moduleSources) read(name string) *moduleFile {
	file := name + s.ext
	covering := s.covering(name)
	if len(covering) == 0 {
		return &moduleFile{file: file, notFound: true}
	}
	// has reports whether mount m holds the file, answering its path there; a refusal other than "does not exist"
	// is the lookup's answer
	has := func(m moduleMount) (string, bool, *moduleFile) {
		rel := file
		if m.prefix != "" {
			rel = strings.TrimPrefix(file, m.prefix+"/")
		}
		exact, err := s.exactEntry(m, rel)
		if err == nil && !exact {
			return "", false, nil
		}
		var info fs.FileInfo
		if err == nil {
			info, err = fs.Stat(m.fsys, rel)
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", false, nil
		case err != nil:
			return "", false, &moduleFile{file: file, kind: errs.KindIO, msg: fmt.Sprintf("module '%s' cannot be read: %v", name, err)}
		}
		return rel, !info.IsDir(), nil
	}
	owner := covering[0] // the longest covering prefix owns its subtree: no fall-through to a shorter one
	rel, ok, refused := has(owner)
	switch {
	case refused != nil:
		return refused
	case !ok:
		return &moduleFile{file: file, notFound: true}
	}
	for _, m := range covering[1:] {
		_, other, refused := has(m)
		if refused != nil {
			return refused
		}
		if other {
			return &moduleFile{
				file: file,
				kind: errs.KindModuleAmbiguous,
				msg:  fmt.Sprintf("module '%s' is ambiguous: the mounts %s and %s both hold %s", name, mountName(owner.prefix), mountName(m.prefix), file),
				hint: "keep the module in one mount only",
			}
		}
	}
	src, err := fs.ReadFile(owner.fsys, rel)
	if err != nil {
		return &moduleFile{file: file, kind: errs.KindIO, msg: fmt.Sprintf("module '%s' cannot be read: %v", name, err)}
	}
	return &moduleFile{file: file, src: src}
}

// exactEntry reports whether every element of rel is an entry of its parent directory in m under exactly that name.
// A file system that finds a name whatever its case or Unicode normalisation (macOS, Windows) would otherwise reach
// one file under several names — several modules. The listings are read once per compile.
func (s *moduleSources) exactEntry(m moduleMount, rel string) (bool, error) {
	dir := "."
	for elem := range strings.SplitSeq(rel, "/") {
		key := dirKey{m.prefix, dir}
		l, ok := s.dirs[key]
		if !ok {
			entries, err := fs.ReadDir(m.fsys, dir)
			l.err = err
			if err == nil {
				l.names = make(map[string]bool, len(entries))
				for _, e := range entries {
					l.names[e.Name()] = true
				}
			}
			if s.dirs == nil {
				s.dirs = make(map[dirKey]dirListing)
			}
			s.dirs[key] = l
		}
		switch {
		case errors.Is(l.err, fs.ErrNotExist):
			return false, nil
		case l.err != nil:
			return false, l.err
		case !l.names[elem]:
			return false, nil
		}
		dir = path.Join(dir, elem)
	}
	return true, nil
}

// covering answers the mounts whose prefix covers name — the root, and every prefix that is name's leading path
// elements (`rules` covers `rules/vat`, `rul` does not) — longest prefix first.
func (s *moduleSources) covering(name string) []moduleMount {
	var out []moduleMount
	for _, m := range s.mounts {
		if m.prefix == "" || strings.HasPrefix(name, m.prefix+"/") {
			out = append(out, m)
		}
	}
	for i := 1; i < len(out); i++ { // insertion sort by prefix length, descending: a handful of mounts
		for j := i; j > 0 && len(out[j].prefix) > len(out[j-1].prefix); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// mountName spells a mount in a message: its prefix quoted, the root as `"" (the root)`.
func mountName(prefix string) string {
	if prefix == "" {
		return `"" (the root)`
	}
	return fmt.Sprintf("%q", prefix)
}
