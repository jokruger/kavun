package diag_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jokruger/kavun/diag"
)

// The record as JSON Lines: the schema's order, category and fatal exactly on a run record (fatal false included),
// zero lines and columns and empty optional fields left out (a frame with no position is its function only), text
// written as it is; it reads back as it was written.
func TestWrite(t *testing.T) {
	ds := []diag.Diagnostic{
		{Severity: diag.SeverityError, Phase: diag.PhaseCompile, Kind: "undefined_variable", Message: "unresolved reference 'x'",
			Hint: "write a <b> & c", File: "a.kvn", Line: 2, Col: 1, EndLine: 2, EndCol: 2},
		{Severity: diag.SeverityError, Phase: diag.PhaseRun, Kind: "requirement", Message: `{"code": 42}`, File: "a.kvn",
			Line: 3, Category: "requirement", Trace: []diag.Frame{{Function: "f", File: "a.kvn", Line: 3, Deferred: true}},
			Payload: json.RawMessage(`{"code":42}`)},
		{Severity: diag.SeverityError, Phase: diag.PhaseLoad, Kind: "untrusted", Message: "m", File: "a.kvc"},
		{Severity: diag.SeverityError, Phase: diag.PhaseRun, Kind: "internal", Message: "p", Category: "system", Fatal: true,
			Trace: []diag.Frame{{Function: "(main)"}}},
	}
	var buf bytes.Buffer
	if err := diag.Write(&buf, ds...); err != nil {
		t.Fatal(err)
	}
	want := `{"severity":"error","phase":"compile","kind":"undefined_variable","message":"unresolved reference 'x'","hint":"write a <b> & c","file":"a.kvn","line":2,"col":1,"end_line":2,"end_col":2}
{"severity":"error","phase":"run","kind":"requirement","message":"{\"code\": 42}","file":"a.kvn","line":3,"category":"requirement","fatal":false,"trace":[{"function":"f","file":"a.kvn","line":3,"deferred":true}],"payload":{"code":42}}
{"severity":"error","phase":"load","kind":"untrusted","message":"m","file":"a.kvc"}
{"severity":"error","phase":"run","kind":"internal","message":"p","file":"","category":"system","fatal":true,"trace":[{"function":"(main)"}]}
`
	if buf.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", buf.String(), want)
	}
	dec := json.NewDecoder(&buf)
	for i := range ds {
		var d diag.Diagnostic
		if err := dec.Decode(&d); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ds[i], d) {
			t.Fatalf("record %d read back as %+v", i, d)
		}
	}
}
