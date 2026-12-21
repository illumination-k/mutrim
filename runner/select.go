package runner

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/illumination-k/mutrim/mutator"
)

// Selection is the tests a diff can break, from the traces of an earlier
// run (Report.Tests): the go test -run narrowing of a CI job that has no
// time to run every test (mutator's select-tests, Meta's predictive test
// selection without the model).
type Selection struct {
	// Tests are the rows that reach a mutant on an added line or the
	// innermost block holding one, and the tests whose source changed or
	// is new (Changed), sorted.
	Tests []string `json:"tests"`
	// Run is a -test.run pattern selecting the top-level tests of Tests
	// that belong to the reports' own package; empty when there is none.
	Run string `json:"run"`
	// Changed are the tests whose hash differs from the report's, or that
	// the report does not have: they were never traced, so they are
	// selected whatever they reach.
	Changed []string `json:"changed"`
	// Unmapped lists the added lines ("file:line") no mutant and no block
	// covers, such as a package-level declaration: a test may depend on
	// them through what it reaches, so run everything when any is listed.
	Unmapped []string `json:"unmapped"`
}

// SelectTests selects the tests diff can break. blocks may be nil, which
// leaves every added line without a mutant unmapped; hashes are the
// current tests' hashes (HashTests), nil when the test sources are not
// known, which selects no test as changed.
func SelectTests(diff *Diff, mutants []mutator.Mutant, blocks []mutator.Block, reports []*Report, hashes map[string]string) Selection {
	sel := Selection{Tests: []string{}, Changed: []string{}, Unmapped: []string{}}
	ids := map[string]bool{}
	for file, line := range diff.Lines() {
		touched := false
		for _, m := range mutants {
			if sameFile(m.File, file) && m.Line <= line && line <= max(m.Line, m.EndLine) {
				ids[m.ID] = true
				touched = true
			}
		}
		var inner *mutator.Block
		for i, b := range blocks {
			if sameFile(b.File, file) && b.Line <= line && line <= b.EndLine && (inner == nil || b.EndLine-b.Line < inner.EndLine-inner.Line) {
				inner = &blocks[i]
			}
		}
		if inner != nil {
			ids[inner.ID] = true
		} else if !touched {
			sel.Unmapped = append(sel.Unmapped, file+":"+strconv.Itoa(line))
		}
	}
	picked := map[string]bool{}
	known := map[string]Test{}
	for _, r := range reports {
		for _, t := range r.Tests {
			known[t.Name] = t
			if slices.ContainsFunc(t.Sites, func(id string) bool { return ids[id] }) || slices.ContainsFunc(t.Blocks, func(id string) bool { return ids[id] }) {
				picked[t.Name] = true
			}
		}
	}
	for name, h := range hashes {
		if !strings.HasPrefix(name, "Test") {
			continue
		}
		top := func(t Test) bool { return t.Pkg == "" && strings.Split(t.Name, "/")[0] == name }
		var rows []Test
		for _, t := range known {
			if top(t) {
				rows = append(rows, t)
			}
		}
		if len(rows) == 0 || slices.ContainsFunc(rows, func(t Test) bool { return t.Hash != h }) {
			sel.Changed = append(sel.Changed, name)
			picked[name] = true
		}
	}
	slices.Sort(sel.Changed)
	sel.Tests = slices.Sorted(maps.Keys(picked))
	tops := map[string]bool{}
	for _, name := range sel.Tests {
		if t, ok := known[name]; !ok || t.Pkg == "" {
			top, _, _ := strings.Cut(name, "/")
			tops[top] = true
		}
	}
	if len(tops) > 0 {
		names := slices.SortedFunc(maps.Keys(tops), cmp.Compare[string])
		for i, n := range names {
			names[i] = regexp.QuoteMeta(n)
		}
		sel.Run = "^(" + strings.Join(names, "|") + ")$"
	}
	return sel
}
