package gadget

import "github.com/jokruger/kavun/core"

// How much of a [gadget](kavun:type/gadget) a host lets a script use: an embedder's enum, named globally like a
// builtin type.
//
// ```go
// level.high > level.low   // => true
// level("low")             // => level.low
// type_name(level.high)    // => "level"
// ```
//
//kavun:enum level low high
var Level *core.Enum
