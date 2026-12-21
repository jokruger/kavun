package gadget

import "github.com/jokruger/kavun/core"

// How much of a [gadget](kavun:type/gadget) a host lets a script use: an embedder's enum, named globally like a
// builtin type.
//
// Each element's value is its quota.
//
// ```go
// level.high > level.low   // => true
// level("low")             // => level.low
// type_name(level.high)    // => "level"
// level.high.value()       // => 10
// ```
//
//kavun:enum level values=levelValues low high
var Level *core.Enum

// levelValues are level's values, one per element: the quota of each.
var levelValues = []core.Value{core.IntValue(1), core.IntValue(10)}
