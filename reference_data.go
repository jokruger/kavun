package kavun

import (
	_ "embed" // the reference below
	"strings"

	"github.com/jokruger/kavun/reference"
)

// referenceJSON is Kavun's own kavun_reference.json, the file go generate writes beside this one (gen.go): embedded,
// it is the reference of the very build that holds it. A program that never calls Reference does not link it.
//
//go:embed kavun_reference.json
var referenceJSON string

// Reference answers Kavun's own language reference — the builtin types with their members, the builtin functions
// and the builtin modules, as package reference reads kavun_reference.json — from the copy embedded in this
// package, so it always describes the runtime it is linked with. Each call reads a fresh copy: the caller may
// change it. It is what `kavun doc` shows; an editor or a host's own help can read it the same way (merge it with
// an embedder's reference through reference.Merge).
func Reference() (*reference.Reference, error) {
	return reference.Read(strings.NewReader(referenceJSON))
}
