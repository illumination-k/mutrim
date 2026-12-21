package runner_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/illumination-k/mutrim/mutator"
	"github.com/illumination-k/mutrim/runner"
)

// A report written by Run reads back unchanged.
func TestReadReportRoundTrip(t *testing.T) {
	want := &runner.Report{
		BaselineMS: 12, TimeoutMS: 10000,
		Tests:   []runner.Test{{Name: "TestA", DurationMS: 3, Sites: []string{"a", "b"}}},
		Results: []runner.Result{{MutantID: "a", Status: runner.Killed, TestsRun: 1, KilledBy: []string{"TestA"}, DurationMS: 4}},
	}
	path := filepath.Join(t.TempDir(), "report.json")
	if err := writeJSON(t, path, want); err != nil {
		t.Fatal(err)
	}
	got, err := runner.ReadReport(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.BaselineMS != want.BaselineMS || got.TimeoutMS != want.TimeoutMS || len(got.Tests) != 1 || len(got.Results) != 1 {
		t.Errorf("ReadReport = %+v, want %+v", got, want)
	}
	if r := got.Results[0]; r.MutantID != "a" || r.Status != runner.Killed || r.KilledBy[0] != "TestA" || r.DurationMS != 4 {
		t.Errorf("result = %+v", r)
	}
}

// Weak spots count every surviving status per function, across shard
// reports, keyed by package so that same-named functions of two packages
// stay apart; the most survivors come first, ties by name.
func TestWeakSpots(t *testing.T) {
	mutants := []mutator.Mutant{
		{ID: "1", Pkg: "p", Func: "Lived", File: "p.go", Line: 20},
		{ID: "2", Pkg: "p", Func: "Lived", File: "p.go", Line: 10},
		{ID: "3", Pkg: "p", Func: "Lived", File: "p.go", Line: 30},
		{ID: "4", Pkg: "p", Func: "Unreached", File: "p.go", Line: 40},
		{ID: "5", Pkg: "q", Func: "Unreached", File: "q.go", Line: 1},
		{ID: "6", Pkg: "p", Func: "Fine", File: "p.go", Line: 50},
		{ID: "7", Pkg: "p", Func: "Fine", File: "p.go", Line: 51},
		{ID: "8", Pkg: "p", Func: "Absent", File: "p.go", Line: 60},
	}
	shard0 := &runner.Report{Results: []runner.Result{
		{MutantID: "1", Status: runner.Lived},
		{MutantID: "3", Status: runner.Killed},
		{MutantID: "5", Status: runner.NoCoverage},
		{MutantID: "7", Status: runner.Timeout},
	}}
	shard1 := &runner.Report{Results: []runner.Result{
		{MutantID: "2", Status: runner.Lived},
		{MutantID: "4", Status: runner.NoCoverage},
		{MutantID: "6", Status: runner.Killed},
	}}
	got := runner.WeakSpots(mutants, shard0, shard1)
	want := []runner.Spot{
		{Func: "Lived", File: "p.go", Line: 10, Killed: 1, Lived: 2},
		{Func: "Unreached", File: "p.go", Line: 40, NoCoverage: 1},
		{Func: "Unreached", File: "q.go", Line: 1, NoCoverage: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("weak spots = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("spot[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// Uncovered lists the functions with a block no test of any report
// reaches, keyed by package, most unreached blocks first, each at its
// first unreached line; a package no report ran is left out.
func TestUncovered(t *testing.T) {
	blocks := []mutator.Block{
		{ID: "a", Pkg: "p", Func: "Part", File: "p.go", Line: 10},
		{ID: "b", Pkg: "p", Func: "Part", File: "p.go", Line: 12},
		{ID: "c", Pkg: "p", Func: "Part", File: "p.go", Line: 11},
		{ID: "d", Pkg: "p", Func: "None", File: "p.go", Line: 20},
		{ID: "e", Pkg: "p", Func: "None", File: "p.go", Line: 21},
		{ID: "f", Pkg: "p", Func: "Full", File: "p.go", Line: 30},
		{ID: "g", Pkg: "q", Func: "Part", File: "q.go", Line: 1},
		{ID: "h", Pkg: "r", Func: "NotRun", File: "r.go", Line: 1},
	}
	r0 := &runner.Report{Pkg: "p", Tests: []runner.Test{{Name: "TestA", Blocks: []string{"a"}}}}
	r1 := &runner.Report{Pkg: "q", Tests: []runner.Test{{Name: "q.TestB", Blocks: []string{"f"}, Flaky: true}}}
	got := runner.Uncovered(blocks, r0, r1)
	want := []runner.Gap{
		{Func: "None", File: "p.go", Line: 20, Blocks: 2, Unreached: 2},
		{Func: "Part", File: "p.go", Line: 11, Blocks: 3, Unreached: 2},
		{Func: "Part", File: "q.go", Line: 1, Blocks: 1, Unreached: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("uncovered = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("uncovered[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// CompareKills reports the kills a run lost on an unchanged function,
// names the killers that are gone, and compares nothing else.
func TestCompareKills(t *testing.T) {
	prev := &runner.Report{Results: []runner.Result{
		{MutantID: "lost", Status: runner.Killed, KilledBy: []string{"TestA", "TestGone"}, FuncHash: "f"},
		{MutantID: "uncovered", Status: runner.Timeout, KilledBy: []string{"TestGone"}, FuncHash: "f"},
		{MutantID: "suspect", Status: runner.Killed, KilledBy: []string{"TestA"}, FuncHash: "f"},
		{MutantID: "kept", Status: runner.Killed, KilledBy: []string{"TestA"}, FuncHash: "f"},
		{MutantID: "edited", Status: runner.Killed, KilledBy: []string{"TestA"}, FuncHash: "f"},
		{MutantID: "unhashed", Status: runner.Killed, KilledBy: []string{"TestA"}},
		{MutantID: "skipped", Status: runner.Killed, KilledBy: []string{"TestA"}, FuncHash: "f"},
		{MutantID: "was-lived", Status: runner.Lived, FuncHash: "f"},
	}}
	cur := &runner.Report{
		Tests: []runner.Test{{Name: "TestA"}},
		Results: []runner.Result{
			{MutantID: "lost", Status: runner.Lived, FuncHash: "f"},
			{MutantID: "uncovered", Status: runner.NoCoverage, FuncHash: "f"},
			{MutantID: "suspect", Status: runner.SuspectEquivalent, FuncHash: "f"},
			{MutantID: "kept", Status: runner.Killed, FuncHash: "f"},
			{MutantID: "edited", Status: runner.Lived, FuncHash: "g"},
			{MutantID: "unhashed", Status: runner.Lived},
			{MutantID: "skipped", Status: runner.Skipped, FuncHash: "f"},
			{MutantID: "was-lived", Status: runner.Lived, FuncHash: "f"},
			{MutantID: "new", Status: runner.Lived, FuncHash: "f"},
		},
	}
	got := runner.CompareKills(prev, cur)
	if got.Compared != 4 {
		t.Errorf("compared = %d, want 4 (lost, uncovered, suspect, kept)", got.Compared)
	}
	want := []runner.Regression{
		{MutantID: "lost", Was: runner.Killed, Now: runner.Lived, KilledBy: []string{"TestA", "TestGone"}, Missing: []string{"TestGone"}},
		{MutantID: "uncovered", Was: runner.Timeout, Now: runner.NoCoverage, KilledBy: []string{"TestGone"}, Missing: []string{"TestGone"}},
		{MutantID: "suspect", Was: runner.Killed, Now: runner.SuspectEquivalent, KilledBy: []string{"TestA"}},
	}
	if len(got.Mutants) != len(want) {
		t.Fatalf("regressions = %+v, want %+v", got.Mutants, want)
	}
	for i, w := range want {
		g := got.Mutants[i]
		if g.MutantID != w.MutantID || g.Was != w.Was || g.Now != w.Now || !slices.Equal(g.KilledBy, w.KilledBy) || !slices.Equal(g.Missing, w.Missing) {
			t.Errorf("regression %d = %+v, want %+v", i, g, w)
		}
	}
	merged := runner.Merge(&runner.Report{Regressions: got}, &runner.Report{}, &runner.Report{Regressions: got})
	if merged.Regressions == nil || merged.Regressions.Compared != 8 || len(merged.Regressions.Mutants) != 6 {
		t.Errorf("merged regressions = %+v", merged.Regressions)
	}
	if runner.Merge(&runner.Report{}).Regressions != nil {
		t.Error("a merge of reports without a comparison must have none")
	}
}

// Removables lists the statement deletions tests run and never notice,
// not the unreached ones, not the killed ones and no other rewrite.
func TestRemovables(t *testing.T) {
	ms := []mutator.Mutant{
		{ID: "call", File: "a.go", Line: 9, Func: "F", Description: "call -> removed"},
		{ID: "store", File: "a.go", Line: 3, Func: "F", Description: "store -> dropped"},
		{ID: "branch", File: "a.go", Line: 5, Func: "F", Description: "if body -> empty"},
		{ID: "unreached", File: "a.go", Line: 6, Func: "F", Description: "call -> removed"},
		{ID: "killed", File: "a.go", Line: 7, Func: "F", Description: "call -> removed"},
		{ID: "boundary", File: "a.go", Line: 8, Func: "F", Description: "< -> <="},
	}
	rep := &runner.Report{Results: []runner.Result{
		{MutantID: "call", Status: runner.Lived},
		{MutantID: "store", Status: runner.SuspectEquivalent},
		{MutantID: "branch", Status: runner.Lived},
		{MutantID: "unreached", Status: runner.NoCoverage},
		{MutantID: "killed", Status: runner.Killed},
		{MutantID: "boundary", Status: runner.Lived},
	}}
	removable := runner.Removables(ms, rep)
	got := make([]string, 0, len(removable))
	for _, r := range removable {
		got = append(got, r.MutantID)
	}
	if want := []string{"store", "branch", "call"}; !slices.Equal(got, want) {
		t.Errorf("removable = %v, want %v", got, want)
	}
}

// SelectTests picks the rows reaching a mutant or the innermost block of
// an added line, and the new or rewritten tests; a line nothing covers is
// unmapped.
func TestSelectTests(t *testing.T) {
	diff, err := runner.ParseDiff(strings.NewReader("+++ b/p/a.go\n@@ -1,0 +3,1 @@\n+x\n@@ -1,0 +7,1 @@\n+y\n@@ -1,0 +20,1 @@\n+z\n"))
	if err != nil {
		t.Fatal(err)
	}
	ms := []mutator.Mutant{{ID: "m3", File: "/repo/p/a.go", Line: 3, EndLine: 3}, {ID: "m9", File: "/repo/p/a.go", Line: 9}}
	blocks := []mutator.Block{
		{ID: "outer", File: "/repo/p/a.go", Line: 2, EndLine: 12},
		{ID: "inner", File: "/repo/p/a.go", Line: 6, EndLine: 8},
	}
	rep := &runner.Report{Tests: []runner.Test{
		{Name: "TestSite", Hash: "s", Sites: []string{"m3"}},
		{Name: "TestInner/case", Parent: "TestInner", Hash: "i", Blocks: []string{"inner"}},
		{Name: "TestOuterOnly", Hash: "o", Blocks: []string{"outer"}},
		{Name: "TestOther", Hash: "x", Sites: []string{"m9"}},
		{Name: "TestRewritten", Hash: "old"},
		{Name: "example.com/q.TestDown", Pkg: "example.com/q", Sites: []string{"m3"}},
	}}
	hashes := map[string]string{"TestSite": "s", "TestInner": "i", "TestOuterOnly": "o", "TestOther": "x", "TestRewritten": "new", "TestNew": "n", "helper": "h"}
	sel := runner.SelectTests(diff, ms, blocks, []*runner.Report{rep}, hashes)
	// Line 3 lies in the outer block alone, line 7 in the inner one.
	if want := []string{"TestInner/case", "TestNew", "TestOuterOnly", "TestRewritten", "TestSite", "example.com/q.TestDown"}; !slices.Equal(sel.Tests, want) {
		t.Errorf("tests = %v, want %v", sel.Tests, want)
	}
	if want := `^(TestInner|TestNew|TestOuterOnly|TestRewritten|TestSite)$`; sel.Run != want {
		t.Errorf("run = %q, want %q", sel.Run, want)
	}
	if !slices.Equal(sel.Changed, []string{"TestNew", "TestRewritten"}) || !slices.Equal(sel.Unmapped, []string{"p/a.go:20"}) {
		t.Errorf("changed = %v, unmapped = %v", sel.Changed, sel.Unmapped)
	}
	if none := runner.SelectTests(diff, ms, nil, []*runner.Report{rep}, nil); !slices.Equal(none.Unmapped, []string{"p/a.go:7", "p/a.go:20"}) {
		t.Errorf("without blocks, unmapped = %v", none.Unmapped)
	}
}
