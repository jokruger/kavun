package benchmarks

// The JSON path through the Go APIs the json module keeps across its rebuild: decode is stdlib/json.Decode, encode
// is core.Value.EncodeJSON (compact). Every input is valid under both the old and the new rules: no duplicate
// object keys, valid UTF-8 only, no BOM, no NaN, integers within int64.
//
//	flat_large:  ~1 MB array of 8-field records (ints, fractional floats, ASCII strings, bool, null, escapes, é)
//	nested_deep: depth 1000, arrays and objects alternating, a small scalar at the bottom
//	small_many:  one ~200-byte record decoded / encoded per op
//
// The encode cases build their value once by decoding the same input, outside the timer.

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jokruger/kavun/stdlib/json"
)

type jsonBenchCase struct {
	name  string
	input []byte
}

var jsonBenchInputs = sync.OnceValue(func() []jsonBenchCase {
	return []jsonBenchCase{
		{"flat_large", jsonFlatLarge(1 << 20)},
		{"nested_deep", jsonNestedDeep(1000)},
		{"small_many", []byte(jsonSmallDoc)},
	}
})

// jsonFlatLarge is an array of records, generated deterministically until it reaches size octets.
func jsonFlatLarge(size int) []byte {
	var sb strings.Builder
	sb.Grow(size + 512)
	sb.WriteByte('[')
	for i := 0; sb.Len() < size; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb,
			`{"id":%d,"amount":%d.%02d,"rate":%d.75,"code":"C%04d","name":"customer account number %d","active":%t,"note":null,"memo":"line one\nsaid \"ok\" café %d"}`,
			i, i*37%100000, i%100, i%50, i%10000, i, i%3 == 0, i%7)
	}
	sb.WriteByte(']')
	return []byte(sb.String())
}

// jsonNestedDeep alternates objects and arrays, {"a":[{"a":[…]}]}, depth levels deep, with 1 at the bottom.
func jsonNestedDeep(depth int) []byte {
	var sb strings.Builder
	for i := 0; i < depth; i++ {
		if i%2 == 0 {
			sb.WriteString(`{"a":`)
		} else {
			sb.WriteByte('[')
		}
	}
	sb.WriteByte('1')
	for i := depth - 1; i >= 0; i-- {
		if i%2 == 0 {
			sb.WriteByte('}')
		} else {
			sb.WriteByte(']')
		}
	}
	return []byte(sb.String())
}

const jsonSmallDoc = `{"id":12345,"name":"Jane Doe","email":"jane.doe@example.com","balance":1024.5,"active":true,` +
	`"tags":["retail","priority","eu"],"limits":[100,250,500],"address":{"city":"Kyiv","zip":"01001"},"note":null}`

func TestJSONBenchInputs(t *testing.T) {
	t.Parallel()
	for _, c := range jsonBenchInputs() {
		v, err := json.Decode(c.input)
		if err != nil {
			t.Fatalf("%s: decode: %v", c.name, err)
		}
		out, err := v.EncodeJSON()
		if err != nil {
			t.Fatalf("%s: encode: %v", c.name, err)
		}
		if len(out) == 0 {
			t.Fatalf("%s: empty encoding", c.name)
		}
	}
}

func BenchmarkJSONDecode(b *testing.B) {
	for _, c := range jsonBenchInputs() {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(c.input)))
			for b.Loop() {
				if _, err := json.Decode(c.input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkJSONEncode(b *testing.B) {
	for _, c := range jsonBenchInputs() {
		b.Run(c.name, func(b *testing.B) {
			v, err := json.Decode(c.input)
			if err != nil {
				b.Fatal(err)
			}
			out, err := v.EncodeJSON()
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(out)))
			for b.Loop() {
				if _, err := v.EncodeJSON(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
