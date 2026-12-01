package uuid

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"time"
	gouuid "uuid"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/text"
	"github.com/jokruger/kavun/stdlib/rand"
)

// Generating [`uuid`](kavun:type/uuid) identifiers, [RFC 9562](https://www.rfc-editor.org/rfc/rfc9562).
//
// Every random part comes from a [`rand.generator`](kavun:type/rand.generator) passed as the first argument, and every
// time from a `time` argument: the module reads nothing from the world, so it is pure and importable by default.
// With `os.rand_generator()` (needs the `os` grant) the random parts come from `crypto/rand`, as RFC 9562 §6.9 asks.
//
// | function | version | layout |
// | --- | --- | --- |
// | [`v1(g, t)`](#v1) | 1 (§5.1) | Gregorian time in 100 ns, clock sequence and node kept per generator |
// | [`v4(g)`](#v4) | 4 (§5.4) | 122 random bits |
// | [`v6(g, t)`](#v6) | 6 (§5.6) | v1's fields reordered to sort by time; clock sequence and node random per call |
// | [`v7(g, t)`](#v7) | 7 (§5.7) | unix milliseconds + 12 bits of sub-millisecond time, then 62 random bits |
// | [`v8(ns, name)`](#v8) | 8 (§5.8, Appendix B.2) | name-based over SHA-256, no generator |
//
// A module is destructured by name, which is the way to take the functions you use:
//
// ```go
// v7, v8, namespace_dns := import("uuid")
// g := import("rand").generator(1)
// v7(g, t"2026-01-02T03:04:05Z")               // => uuid("019b7ca9-8c88-7000-8329-edab29a12799")
// v8(namespace_dns, "www.example.com")         // => uuid("5c146b14-3c52-8afd-938a-375d0df1fbf6")
// ```
//
// A v7 UUID carries its creation time to the millisecond, readable by anyone with `time(u)`. Where an identifier
// leaves the system and its creation time is sensitive, use v4 ([`os.uuid_v4()`](kavun:module/os/uuid_v4)).
//
// With a seeded `rand.generator(seed)` the UUIDs are reproducible, and so predictable: for tests and simulations.
// Identifiers that leave the script come from [`os.rand_generator()`](kavun:module/os/rand_generator) or the defaults
// [`os.uuid_v4()`](kavun:module/os/uuid_v4) and [`os.uuid_v7()`](kavun:module/os/uuid_v7) (RFC 9562 §6.9).
//
// **Failures.** An argument of the wrong type (a `g` that is not a `rand.generator`, say) raises
// `invalid_argument_type`; a `t` before the version's epoch (1970-01-01 for v7, 1582-10-15 for v1 and v6) or past its
// timestamp field raises `invalid_value`.
//
//kavun:module uuid id=value.ModuleUuid pure

// The name space for fully-qualified domain names, `6ba7b810-9dad-11d1-80b4-00c04fd430c8` (RFC 9562 §6.6).
//
//kavun:const namespace_dns -> uuid
var constNamespaceDNS = core.UUIDValue(gouuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8"))

// The name space for URLs, `6ba7b811-9dad-11d1-80b4-00c04fd430c8` (RFC 9562 §6.6).
//
//kavun:const namespace_url -> uuid
var constNamespaceURL = core.UUIDValue(gouuid.MustParse("6ba7b811-9dad-11d1-80b4-00c04fd430c8"))

// The name space for ISO OIDs, `6ba7b812-9dad-11d1-80b4-00c04fd430c8` (RFC 9562 §6.6).
//
//kavun:const namespace_oid -> uuid
var constNamespaceOID = core.UUIDValue(gouuid.MustParse("6ba7b812-9dad-11d1-80b4-00c04fd430c8"))

// The name space for X.500 distinguished names, `6ba7b814-9dad-11d1-80b4-00c04fd430c8` (RFC 9562 §6.6).
//
//kavun:const namespace_x500 -> uuid
var constNamespaceX500 = core.UUIDValue(gouuid.MustParse("6ba7b814-9dad-11d1-80b4-00c04fd430c8"))

// The Max UUID, `ffffffff-ffff-ffff-ffff-ffffffffffff` (RFC 9562 §5.10); the Nil UUID is `uuid()`.
//
//kavun:const max_uuid -> uuid
var constMaxUUID = core.UUIDValue(gouuid.Max())

// generatorArg reads the generator parameter of the generating functions.
func generatorArg(name string, a core.Value) (*rand.Generator, error) {
	if a.Type != value.RandGenerator {
		return nil, errs.NewInvalidArgumentTypeError(name, "first", "rand.generator", a.TypeName())
	}
	return rand.GeneratorOf(a), nil
}

// putUint64LE writes one raw draw of g's source, little-endian, the octet order of draw_bytes.
func putUint64LE(b []byte, g *rand.Generator) {
	binary.LittleEndian.PutUint64(b, g.Uint64())
}

// setVersion sets the 4-bit version (octet 6) and the RFC 9562 variant `10` (octet 8).
func setVersion(u *gouuid.UUID, ver byte) {
	u[6] = u[6]&0x0f | ver<<4
	u[8] = u[8]&0x3f | 0x80
}

// Answer a version 4 UUID: 122 random bits (RFC 9562 §5.4).
//
// `g` is a [`rand.generator`](kavun:type/rand.generator). The octets are exactly those of `g.draw_bytes(16)`, with
// the version (`4`) and the variant (`10`) set over them; the call advances `g` as that draw does.
//
// With a seeded `rand.generator(seed)` the UUIDs are reproducible, and so predictable: for tests and simulations.
// Identifiers that leave the script come from [`os.rand_generator()`](kavun:module/os/rand_generator) or the defaults
// [`os.uuid_v4()`](kavun:module/os/uuid_v4) and [`os.uuid_v7()`](kavun:module/os/uuid_v7) (RFC 9562 §6.9).
//
// ```go
// v4 := import("uuid").v4
// g := import("rand").generator(1)
// u := v4(g)
// u                     // => uuid("0329edab-29a1-4799-9653-604a8c07d016")
// u.version()           // => 4
// ```
//
//kavun:fn v4 slot=1 impure (g) -> uuid
func uuidV4(_ core.VM, args []core.Value) (core.Value, error) {
	g, err := generatorArg("uuid.v4", args[0])
	if err != nil {
		return core.Undefined, err
	}
	var u gouuid.UUID
	putUint64LE(u[0:8], g)
	putUint64LE(u[8:16], g)
	setVersion(&u, 4)
	return core.UUIDValue(u), nil
}

const (
	ts60Limit = uint64(1) << 60
	// gregorianOffset is the count of 100 ns intervals from 1582-10-15T00:00:00Z to 1970-01-01T00:00:00Z.
	gregorianOffset = 122192928000000000
	// gregorianMinSec is 1582-10-15T00:00:00Z in unix seconds.
	gregorianMinSec = -gregorianOffset / 10_000_000
)

func timeRangeError(name string, t time.Time, why string) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) time %s %s", name, t.UTC().Format(time.RFC3339Nano), why))
}

// unixTS60 is v7's 60-bit timestamp of t: unix milliseconds << 12 | the sub-millisecond fraction in 1/4096 ms
// (RFC 9562 §6.2 method 3).
func unixTS60(name string, t time.Time) (uint64, error) {
	sec := t.Unix()
	if sec < 0 {
		return 0, timeRangeError(name, t, "is before 1970-01-01T00:00:00Z")
	}
	if uint64(sec) >= (uint64(1)<<48)/1000+1 {
		return 0, timeRangeError(name, t, "is past the 48-bit millisecond field")
	}
	ns := uint64(t.Nanosecond())
	ms := uint64(sec)*1000 + ns/1_000_000
	if ms >= uint64(1)<<48 {
		return 0, timeRangeError(name, t, "is past the 48-bit millisecond field")
	}
	return ms<<12 | (ns%1_000_000)*4096/1_000_000, nil
}

// gregorianTS is v1's and v6's 60-bit timestamp of t: 100 ns intervals since 1582-10-15T00:00:00Z (RFC 9562 §5.1).
func gregorianTS(name string, t time.Time) (uint64, error) {
	sec := t.Unix()
	if sec < gregorianMinSec {
		return 0, timeRangeError(name, t, "is before 1582-10-15T00:00:00Z")
	}
	if sec > int64(ts60Limit/10_000_000) {
		return 0, timeRangeError(name, t, "is past the 60-bit timestamp field")
	}
	ticks := uint64(sec-gregorianMinSec)*10_000_000 + uint64(t.Nanosecond())/100
	if ticks >= ts60Limit {
		return 0, timeRangeError(name, t, "is past the 60-bit timestamp field")
	}
	return ticks, nil
}

// nextTS is the ordering rule shared by v1 and v7: the generator's first call, or an input earlier than the last one,
// starts fresh at the input; otherwise the output is the input, or one past the last output when that is later, so
// that outputs strictly increase for non-decreasing inputs. rewound reports a fresh start after an earlier call.
func nextTS(name string, t time.Time, ts uint64, init bool, lastIn, lastOut uint64) (out uint64, rewound bool, err error) {
	if !init {
		return ts, false, nil
	}
	if ts < lastIn {
		return ts, true, nil
	}
	out = max(ts, lastOut+1)
	if out >= ts60Limit {
		return 0, false, timeRangeError(name, t, "leaves no later timestamp in the 60-bit field")
	}
	return out, false, nil
}

// Answer a version 7 UUID: the time `t` to the millisecond, then random bits (RFC 9562 §5.7).
//
// `g` is a [`rand.generator`](kavun:type/rand.generator), `t` a `time` (read as a time parameter). The first 48 bits
// are `t`'s unix milliseconds, the next 12 (`rand_a`) its sub-millisecond fraction in 1/4096 ms (§6.2 method 3), and
// `rand_b` is one 64-bit draw of `g` under the variant bits. `time(u)` answers `t` truncated to the millisecond.
//
// **Ordering.** Per generator, the UUIDs are strictly increasing for non-decreasing `t`: a `t` that does not move the
// 60-bit timestamp past the last one emitted takes the last one plus one (§6.2). A `t` earlier than the previous call's
// starts fresh at `t`. `g.copy()` carries this state, so a copy continues the same sequence.
//
// A v7 UUID carries its creation time to the millisecond, readable by anyone with `time(u)`. Where an identifier
// leaves the system and its creation time is sensitive, use v4 ([`os.uuid_v4()`](kavun:module/os/uuid_v4)).
//
// With a seeded `rand.generator(seed)` the UUIDs are reproducible, and so predictable: for tests and simulations.
// Identifiers that leave the script come from [`os.rand_generator()`](kavun:module/os/rand_generator) or the defaults
// [`os.uuid_v4()`](kavun:module/os/uuid_v4) and [`os.uuid_v7()`](kavun:module/os/uuid_v7) (RFC 9562 §6.9).
//
// ```go
// v7 := import("uuid").v7
// g := import("rand").generator(1)
// a := v7(g, t"2026-01-02T03:04:05.678Z")
// b := v7(g, t"2026-01-02T03:04:05.678Z")
// a                     // => uuid("019b7ca9-8f2e-7000-8329-edab29a12799")
// a < b                 // => true
// time(a)               // => time("2026-01-02T03:04:05.678Z")
// v7(g, t"1969-12-31T23:59:59Z")   // Error: invalid_value
// ```
//
//kavun:fn v7 slot=3 impure (g, t) -> uuid
func uuidV7(_ core.VM, args []core.Value) (core.Value, error) {
	const name = "uuid.v7"
	g, err := generatorArg(name, args[0])
	if err != nil {
		return core.Undefined, err
	}
	t, err := core.TimeArg(name, "second", args[1])
	if err != nil {
		return core.Undefined, err
	}
	ts, err := unixTS60(name, t)
	if err != nil {
		return core.Undefined, err
	}
	st := &g.UUID
	out, _, err := nextTS(name, t, ts, st.V7Init, st.V7In, st.V7Out)
	if err != nil {
		return core.Undefined, err
	}
	st.V7Init, st.V7In, st.V7Out = true, ts, out
	var u gouuid.UUID
	ms := out >> 12
	u[0], u[1], u[2], u[3], u[4], u[5] = byte(ms>>40), byte(ms>>32), byte(ms>>24), byte(ms>>16), byte(ms>>8), byte(ms)
	u[6] = byte(out >> 8 & 0x0f)
	u[7] = byte(out)
	putUint64LE(u[8:16], g)
	setVersion(&u, 7)
	return core.UUIDValue(u), nil
}

// drawNode draws a 48-bit node from one raw draw of g, with the multicast bit set: a random node must not be taken
// for an IEEE 802 address (RFC 9562 §6.10).
func drawNode(g *rand.Generator) (node [6]byte) {
	var w [8]byte
	putUint64LE(w[:], g)
	copy(node[:], w[:6])
	node[0] |= 0x01
	return node
}

// drawClockSeq draws a 14-bit clock sequence: the low 14 bits of one raw draw of g.
func drawClockSeq(g *rand.Generator) uint16 {
	return uint16(g.Uint64() & 0x3fff)
}

// putClockSeqNode writes octets 8–15 of a v1 or v6 UUID: the variant and the clock sequence, then the node.
func putClockSeqNode(u *gouuid.UUID, clockSeq uint16, node [6]byte) {
	u[8] = 0x80 | byte(clockSeq>>8&0x3f)
	u[9] = byte(clockSeq)
	copy(u[10:16], node[:])
}

// Answer a version 1 UUID: the Gregorian time of `t` in 100 ns intervals, a clock sequence and a node (RFC 9562
// §5.1).
//
// `g` is a [`rand.generator`](kavun:type/rand.generator), `t` a `time` (read as a time parameter, from
// 1582-10-15T00:00:00Z on). The node is not a hardware address: on the generator's first `v1` call it draws a random
// 48-bit node, with the multicast bit set (§6.10), and a random 14-bit clock sequence, and keeps both for its later
// calls. `time(u)` answers `t` truncated to 100 ns.
//
// **Ordering.** Per generator, a `t` that does not move the timestamp past the last one emitted takes the last one
// plus one 100 ns tick, so two calls never answer the same UUID. A `t` earlier than the previous call's starts fresh
// at `t` and increments the clock sequence (§5.1). `g.copy()` carries this state.
//
// With a seeded `rand.generator(seed)` the UUIDs are reproducible, and so predictable: for tests and simulations.
// Identifiers that leave the script come from [`os.rand_generator()`](kavun:module/os/rand_generator) or the defaults
// [`os.uuid_v4()`](kavun:module/os/uuid_v4) and [`os.uuid_v7()`](kavun:module/os/uuid_v7) (RFC 9562 §6.9).
//
// ```go
// v1 := import("uuid").v1
// g := import("rand").generator(1)
// a := v1(g, t"2026-01-02T03:04:05Z")
// a                     // => uuid("b282c080-e787-11f0-9356-0329edab29a1")
// a.version()           // => 1
// time(a)               // => time("2026-01-02T03:04:05Z")
// ```
//
//kavun:fn v1 slot=0 impure (g, t) -> uuid
func uuidV1(_ core.VM, args []core.Value) (core.Value, error) {
	const name = "uuid.v1"
	g, err := generatorArg(name, args[0])
	if err != nil {
		return core.Undefined, err
	}
	t, err := core.TimeArg(name, "second", args[1])
	if err != nil {
		return core.Undefined, err
	}
	ts, err := gregorianTS(name, t)
	if err != nil {
		return core.Undefined, err
	}
	st := &g.UUID
	out, rewound, err := nextTS(name, t, ts, st.V1Init, st.V1In, st.V1Out)
	if err != nil {
		return core.Undefined, err
	}
	if !st.V1Init {
		st.V1Node = drawNode(g)
		st.V1ClockSeq = drawClockSeq(g)
		st.V1Init = true
	} else if rewound {
		st.V1ClockSeq = (st.V1ClockSeq + 1) & 0x3fff
	}
	st.V1In, st.V1Out = ts, out
	var u gouuid.UUID
	binary.BigEndian.PutUint32(u[0:4], uint32(out))
	binary.BigEndian.PutUint16(u[4:6], uint16(out>>32))
	binary.BigEndian.PutUint16(u[6:8], 0x1000|uint16(out>>48&0x0fff))
	putClockSeqNode(&u, st.V1ClockSeq, st.V1Node)
	return core.UUIDValue(u), nil
}

// Answer a version 6 UUID: version 1's fields reordered so that the UUIDs sort by time (RFC 9562 §5.6).
//
// `g` is a [`rand.generator`](kavun:type/rand.generator), `t` a `time` (read as a time parameter, from
// 1582-10-15T00:00:00Z on). The timestamp is v1's — 100 ns intervals since 1582-10-15 — most significant bits first.
// The node (48 bits, multicast bit set, §6.10) and the clock sequence (14 bits) are drawn from `g` on every call, as
// §5.6 recommends; there is no per-generator ordering state, so two calls with the same `t` differ in those fields.
// `time(u)` answers `t` truncated to 100 ns.
//
// With a seeded `rand.generator(seed)` the UUIDs are reproducible, and so predictable: for tests and simulations.
// Identifiers that leave the script come from [`os.rand_generator()`](kavun:module/os/rand_generator) or the defaults
// [`os.uuid_v4()`](kavun:module/os/uuid_v4) and [`os.uuid_v7()`](kavun:module/os/uuid_v7) (RFC 9562 §6.9).
//
// ```go
// v6 := import("uuid").v6
// g := import("rand").generator(1)
// a := v6(g, t"2026-01-02T03:04:05Z")
// a                     // => uuid("1f0e787b-282c-6080-9356-0329edab29a1")
// a < v6(g, t"2026-01-02T03:04:06Z")   // => true
// time(a)               // => time("2026-01-02T03:04:05Z")
// ```
//
//kavun:fn v6 slot=2 impure (g, t) -> uuid
func uuidV6(_ core.VM, args []core.Value) (core.Value, error) {
	const name = "uuid.v6"
	g, err := generatorArg(name, args[0])
	if err != nil {
		return core.Undefined, err
	}
	t, err := core.TimeArg(name, "second", args[1])
	if err != nil {
		return core.Undefined, err
	}
	ts, err := gregorianTS(name, t)
	if err != nil {
		return core.Undefined, err
	}
	node := drawNode(g)
	clockSeq := drawClockSeq(g)
	var u gouuid.UUID
	binary.BigEndian.PutUint32(u[0:4], uint32(ts>>28))
	binary.BigEndian.PutUint16(u[4:6], uint16(ts>>12))
	binary.BigEndian.PutUint16(u[6:8], 0x6000|uint16(ts&0x0fff))
	putClockSeqNode(&u, clockSeq, node)
	return core.UUIDValue(u), nil
}

// Answer a version 8 name-based UUID over SHA-256 (RFC 9562 §5.8, Appendix B.2).
//
// `ns` is a `uuid` — a name space such as [`namespace_dns`](#namespace_dns) — and `name` a `string`, `runes` or
// `bytes`. The UUID is the first 16 octets of SHA-256(the 16 octets of `ns` ‖ the octets of `name`), with the version
// (`8`) and the variant (`10`) set over them. A `runes` name is hashed as its text's octets, so `"x"` and `u"x"` name
// the same UUID. Deterministic: the same `ns` and `name` answer the same UUID everywhere.
//
// ```go
// v8, namespace_dns := import("uuid")
// v8(namespace_dns, "www.example.com")    // => uuid("5c146b14-3c52-8afd-938a-375d0df1fbf6")
// v8(namespace_dns, u"www.example.com")   // => uuid("5c146b14-3c52-8afd-938a-375d0df1fbf6")
// ```
//
//kavun:fn v8 slot=4 pure (ns, name) -> uuid
func uuidV8(_ core.VM, args []core.Value) (core.Value, error) {
	const name = "uuid.v8"
	if args[0].Type != value.UUID {
		return core.Undefined, errs.NewInvalidArgumentTypeError(name, "first", "uuid", args[0].TypeName())
	}
	var octets []byte
	switch a := args[1]; a.Type {
	case value.String:
		octets = []byte(*(*string)(a.Ptr))
	case value.Runes:
		octets = text.EncodeOctets((*core.Runes)(a.Ptr).Elements)
	case value.Bytes:
		octets = (*core.Bytes)(a.Ptr).Elements
	default:
		return core.Undefined, errs.NewInvalidArgumentTypeError(name, "second", "string, runes or bytes", a.TypeName())
	}
	ns := core.UUIDOf(args[0])
	h := sha256.New()
	h.Write(ns[:])
	h.Write(octets)
	var u gouuid.UUID
	copy(u[:], h.Sum(nil))
	setVersion(&u, 8)
	return core.UUIDValue(u), nil
}
