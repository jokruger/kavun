package kavunembed_test

import (
	"testing"

	"github.com/jokruger/kavun/reference"
	"github.com/jokruger/kavun/reference/examples"

	_ "example.com/kavunembed/gadget" // registers the gadget type and the level enum
	_ "example.com/kavunembed/mymod"  // registers the mymod module
)

// TestDocExamples runs the examples of the fixture's own kavun_reference.json, as an embedder checks its doc
// examples: its types and modules registered by the blank imports above, every example that is not norun run with
// the default Runner, every problem and failing check reported — the result-type checks of its members and module
// functions (gadget.double, mymod.double, gadget, abs, index, reverse) included, which resolve the embedder's own type
// gadget, and the examples of its enums level and mymod.shade (the module's own, reached through the module). The counts are pinned, so an example that stops being read is noticed.
func TestDocExamples(t *testing.T) {
	ref, err := reference.ReadFile(reference.FileName)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir()) // a world-module example would touch only a scratch directory

	var blocks, skipped, checks, resultTypes int
	for _, ex := range examples.All(ref) {
		if ex.Block.NoRun {
			skipped++
			continue
		}
		blocks++
		res := examples.Runner{}.Run(ex)
		checks += len(res.Checks)
		for _, p := range res.Problems {
			t.Error(p)
		}
		for _, c := range res.Checks {
			if c.Kind == examples.LineResultType {
				resultTypes++
			}
			if !c.OK {
				t.Error(c)
			}
		}
	}
	if blocks != 9 || checks != 23 || resultTypes != 6 || skipped != 1 {
		t.Errorf("doc examples: %d blocks run, %d checks (%d result types), %d norun; want 9, 23 (6), 1", blocks, checks, resultTypes, skipped)
	}
}
