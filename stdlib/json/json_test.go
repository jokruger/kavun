package json_test

import (
	gojson "encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/stdlib/json"
)

type ARR = []any
type MAP = map[string]any

func TestJSON(t *testing.T) {
	testJSONEncodeDecode(t, nil)

	testJSONEncodeDecode(t, 0)
	testJSONEncodeDecode(t, 1)
	testJSONEncodeDecode(t, -1)
	testJSONEncodeDecode(t, 1984)
	testJSONEncodeDecode(t, -1984)

	testJSONEncodeDecode(t, 0.0)
	testJSONEncodeDecode(t, 1.0)
	testJSONEncodeDecode(t, -1.0)
	testJSONEncodeDecode(t, 19.84)
	testJSONEncodeDecode(t, -19.84)

	testJSONEncodeDecode(t, "")
	testJSONEncodeDecode(t, "foo")
	testJSONEncodeDecode(t, "foo bar")
	testJSONEncodeDecode(t, "foo \"bar\"")

	testJSONEncodeDecode(t, "1\u001C04")
	testJSONEncodeDecode(t, "çığöşü")
	testJSONEncodeDecode(t, "ç1\u001C04IĞÖŞÜ")
	testJSONEncodeDecode(t, "エラーテスト")

	testJSONEncodeDecode(t, true)
	testJSONEncodeDecode(t, false)

	testJSONEncodeDecode(t, ARR{})
	testJSONEncodeDecode(t, ARR{0})
	testJSONEncodeDecode(t, ARR{false})
	testJSONEncodeDecode(t, ARR{1, 2, 3, "four", false})
	testJSONEncodeDecode(t, ARR{1, 2, 3, "four", false, MAP{"a": 0, "b": "bee", "bool": true}})

	testJSONEncodeDecode(t, MAP{})
	testJSONEncodeDecode(t, MAP{"a": 0})
	testJSONEncodeDecode(t, MAP{"a": 0, "b": "bee"})
	testJSONEncodeDecode(t, MAP{"a": 0, "b": "bee", "bool": true})

	testJSONEncodeDecode(t, MAP{"a": 0, "b": "bee", "arr": ARR{1, 2, 3, "four"}})
	testJSONEncodeDecode(t, MAP{"a": 0, "b": "bee", "arr": ARR{1, 2, 3, MAP{"a": false, "b": 109.4}}})

	testJSONEncodeDecode(t, MAP{"id1": 7075984636689534001, "id2": 7075984636689534002})
	testJSONEncodeDecode(t, ARR{1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10})
	testJSONEncodeDecode(t, ARR{math.MinInt64, math.MaxInt64})
}

func TestDecode(t *testing.T) {
	testDecodeError(t, `{`)
	testDecodeError(t, `}`)
	testDecodeError(t, `{}a`)
	testDecodeError(t, `{{}`)
	testDecodeError(t, `{}}`)
	testDecodeError(t, `[`)
	testDecodeError(t, `]`)
	testDecodeError(t, `[]a`)
	testDecodeError(t, `[[]`)
	testDecodeError(t, `[]]`)
	testDecodeError(t, `"`)
	testDecodeError(t, `"abc`)
	testDecodeError(t, `abc"`)
	testDecodeError(t, `.123`)
	testDecodeError(t, `123.`)
	testDecodeError(t, `1.2.3`)
	testDecodeError(t, `'a'`)
	testDecodeError(t, `true, false`)
	testDecodeError(t, `{"a:"b"}`)
	testDecodeError(t, `{a":"b"}`)
	testDecodeError(t, `{"a":"b":"c"}`)
	testDecodeError(t, `-9223372036854775809`)
	testDecodeError(t, `9223372036854775808`)
	testDecodeError(t, `[1, 99999999999999999999]`)
	testDecodeError(t, `{"a": -99999999999999999999}`)
	testDecodeError(t, `1e999`)
	testDecodeError(t, `-1e999`)
	testDecodeError(t, `[1.5, 1e400]`)
	testDecodeError(t, ``)
	testDecodeError(t, " \t\r\n")
	testDecodeError(t, "\xef\xbb\xbf")
	testDecodeError(t, "\xef\xbb\xbf\xef\xbb\xbf1")
	testDecodeError(t, "[\xef\xbb\xbf1]")
	testDecodeError(t, `1 2`)
	testDecodeError(t, `{"a":1,"a":2}`)
	testDecodeError(t, "\"\xff\"")
	testDecodeError(t, `"\ud800"`)
	testDecodeError(t, `"\udc7f"`)
	testDecodeError(t, `"\udc00"`)
	testDecodeError(t, `"\udbff\u0041"`)
	testDecodeError(t, `"\ud800\udc80x\udfff"`)
	testDecodeError(t, `{"\ud800": 1}`)
	testDecodeError(t, "{\"\xff\": 1}")
	testDecodeError(t, `{"\udcff":1,"\udcff":2}`)
	testDecodeError(t, `{"\udcc3\udca9":1,"é":2}`) // the same octets: the same name
}

// TestDecodeMessages pins the text of Decode's errors: `<reason> at line L, column C[, within <pointer>]`, the
// position in the input as given (a skipped BOM counted), the column in characters, long pointers shortened.
func TestDecodeMessages(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, msg string }{
		{"[1,\n  {\"x\": tru}]", `invalid character '}' in literal true (expecting 'e') at line 2, column 12, within /1/x`},
		{"\xef\xbb\xbf[1,\n  {\"x\": tru}]", `invalid character '}' in literal true (expecting 'e') at line 2, column 12, within /1/x`},
		{"\xef\xbb\xbf 1 2", `invalid character '2' after top-level value at line 1, column 5`},
		{`{"a":1,"a":2}`, `duplicate object member name "a" at line 1, column 8`},
		{`{"é":{"ü":1,"ü":2}}`, `duplicate object member name "ü" at line 1, column 13, within /é`},
		{`{"a/b~":[1, x]}`, `invalid character 'x' at start of value at line 1, column 13, within /a~1b~0/1`},
		{``, `the input holds no JSON value`},
		{"\n\n", `the input holds no JSON value`},
		{"\xef\xbb\xbf \t", `the input holds no JSON value`},
		{"[1,\n", `unexpected EOF at line 2, column 1`},
		{"{\"a\":1,\"a\":[2]}", `duplicate object member name "a" at line 1, column 8`},
		{"{\"a\":1,\"a\":x}", `invalid character 'x' at start of value at line 1, column 12, within /a`}, // the value is read first
		{"{\"\\udcff\":1,\"\\udcff\":2}", `duplicate object member name "\xff" at line 1, column 13`},
		{"[\"ok\", \"a\xffb\"]", `invalid UTF-8 at line 1, column 10, within /1`},
		{"{\"k\": {\"a\xc3\": 1}}", `invalid UTF-8 at line 1, column 10, within /k`},
		{"\"é\\n\xff\"", `invalid UTF-8 at line 1, column 5`},
		{`"\ud800"`, "invalid surrogate pair `\\ud800\"` in string at line 1, column 2"},
		{`["é", "x\udc7f"]`, "invalid surrogate pair `\\udc7f\"]` in string at line 1, column 9, within /1"},
		{`{"a": "\udc00\udc80"}`, "invalid surrogate pair `\\udc00\\udc80` in string at line 1, column 8, within /a"},
		{`{"\udbff\u0041": 1}`, "invalid surrogate pair `\\udbff\\u0041` in string at line 1, column 3"},
		{`"\ud83d\ude00\ud83d"`, "invalid surrogate pair `\\ud83d\"` in string at line 1, column 14"},
		{`"\q"`, "invalid escape sequence `\\q` in string at line 1, column 2"},
		{`9223372036854775808`, `number 9223372036854775808 is out of int range at line 1, column 1`},
		{`{"n": [1e400]}`, `number 1e400 is out of float range at line 1, column 8, within /n/0`},
		{strings.Repeat("[", 10_001), `nesting deeper than 10000 levels at line 1, column 10001, within ` +
			strings.Repeat("/0", 24) + "/…" + strings.Repeat("/0", 25)},
		{strings.Repeat(`{"k":`, 10_001), `nesting deeper than 10000 levels at line 1, column 50001, within ` +
			strings.Repeat("/k", 24) + "/…" + strings.Repeat("/k", 25)},
		{`{"` + strings.Repeat("é", 80) + `": x}`, `invalid character 'x' at start of value at line 1, column 86, within /` +
			strings.Repeat("é", 24) + "…" + strings.Repeat("é", 25)},
	} {
		_, err := json.Decode([]byte(c.in))
		require.Error(t, err, c.in)
		require.Equal(t, c.msg, err.Error())
	}
	// 10 000 levels are a value
	_, err := json.Decode([]byte(strings.Repeat("[", 10_000) + strings.Repeat("]", 10_000)))
	require.NoError(t, err)
}

// TestDecodeAccepts pins what Decode answers for input the strict rules leave valid.
func TestDecodeAccepts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		want any
	}{
		{"\xef\xbb\xbf1", int64(1)},
		{"\xef\xbb\xbf \n[]\n", []any{}},
		{`-0`, int64(0)},
		{`1.0`, 1.0},
		{`1E2`, 100.0},
		{`-123456789012345678`, int64(-123456789012345678)},
		{`"\ud83d\ude00 \u00e9\t"`, "\U0001F600 é\t"},
		{`"a\udcffb"`, "a\xffb"},                                                        // an octet escape is its octet
		{`"é\udcff\udc80ü"`, "é\xff\x80ü"},                                              // beside valid multibyte text
		{`"\udcc3\udca9"`, "é"},                                                         // octets that make a symbol read as it
		{`"\ud800\udc80"`, "\U00010080"},                                                // a pair takes precedence
		{`{"\udcff":1,"\udcfe":2}`, map[string]any{"\xff": int64(1), "\xfe": int64(2)}}, // distinct octets, distinct names
		{`{"a":{"a":1},"b":[{"a":2}]}`, map[string]any{"a": map[string]any{"a": int64(1)}, "b": []any{map[string]any{"a": int64(2)}}}},
	} {
		v, err := json.Decode([]byte(c.in))
		require.NoError(t, err, c.in)
		require.True(t, reflect.DeepEqual(c.want, v.Interface()), "%q: %#v", c.in, v.Interface())
	}
}

// TestDecodeConcurrent runs decodes side by side: the pooled readers are never shared, and none keeps its input.
func TestDecodeConcurrent(t *testing.T) {
	t.Parallel()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for k := range 200 {
				in := fmt.Sprintf(`{"i":%d,"k":%d,"s":"x\n%d"}`, i, k, k)
				v, err := json.Decode([]byte(in))
				if err != nil || !reflect.DeepEqual(map[string]any{"i": int64(i), "k": int64(k), "s": fmt.Sprintf("x\n%d", k)}, v.Interface()) {
					t.Errorf("%s: %v %v", in, v, err)
				}
				if _, err := json.Decode([]byte(in + "x")); err == nil {
					t.Errorf("%sx decoded", in)
				}
			}
		})
	}
	wg.Wait()
}

func testDecodeError(t *testing.T, input string) {
	_, err := json.Decode([]byte(input))
	require.Error(t, err)
}

func testJSONEncodeDecode(t *testing.T, v any) {
	o, err := kavun.ValueOf(v)
	require.NoError(t, err)

	b, err := o.EncodeJSON()
	require.NoError(t, err)

	a, err := json.Decode(b)
	require.NoError(t, err, string(b))

	vj, err := gojson.Marshal(v)
	require.NoError(t, err)

	aj, err := gojson.Marshal(a.Interface())
	require.NoError(t, err)

	require.Equal(t, vj, aj)
}
