package kavungen

import "strings"

// The examples of the doc blocks. A fenced ```go block in a doc block is a standalone Kavun script: the reference
// carries it as an example block (docBlocks), which package reference/examples reads and runs, checking it line by
// line through its `// =>` and `// Error:` comments (TestDocExamples, kavun_test.go, runs Kavun's own). A block that
// is not a runnable script (a fragment, pseudo-code, placeholders) is fenced ```go norun, optionally followed by the
// reason; the reference marks it norun, it is not run, and the page shows a plain ```go fence (renderBody).

// NoRun is the fence marker of an example that is not run: ```go norun [reason].
const NoRun = "norun"

// fenceInfo reads a fence line's info string: lang is its first word ("go"), noRun reports the `norun` marker
// after it, and reason is the text after the marker, its leading dash dropped (```go norun — a fragment → "a
// fragment").
func fenceInfo(line string) (lang string, noRun bool, reason string) {
	info := strings.TrimSpace(strings.TrimLeft(line, "`"))
	lang, rest, _ := strings.Cut(info, " ")
	rest = strings.TrimSpace(rest)
	if word, after, _ := strings.Cut(rest, " "); word == NoRun {
		return lang, true, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(after), "—"))
	}
	return lang, false, ""
}

// containsTabbed reports whether a fenced block is in gofmt's code-block form (a tab before its lines).
func containsTabbed(content []string) bool {
	for _, l := range content {
		if strings.HasPrefix(l, "\t") {
			return true
		}
	}
	return false
}
