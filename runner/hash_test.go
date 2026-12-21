package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/illumination-k/mutrim/mutator"
)

// A test's hash covers its own text only: its doc comment and the rest of
// the file can change without invalidating it.
func TestHashTests(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("a_test.go", "package p\n\n// Doc.\nfunc TestA(t *T) { x() }\n\nfunc TestB(t *T) {}\n")
	lib := write("p.go", "package p\n\nfunc TestNotATestFile() {}\n")
	before, err := HashTests([]string{a, lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 2 || before["TestA"] == "" || before["TestA"] == before["TestB"] {
		t.Fatalf("hashes = %v, want distinct TestA and TestB only", before)
	}

	write("a_test.go", "package p\n\n// Other doc.\n\n\nfunc TestA(t *T) { x() }\n\nfunc TestB(t *T) { y() }\n")
	after, err := HashTests([]string{a})
	if err != nil {
		t.Fatal(err)
	}
	if after["TestA"] != before["TestA"] {
		t.Error("an edit outside TestA changed its hash")
	}
	if after["TestB"] == before["TestB"] {
		t.Error("an edit to TestB left its hash alone")
	}

	if _, err := HashTests([]string{write("bad_test.go", "package")}); err == nil {
		t.Error("a malformed test file must be an error")
	}
	if _, err := HashTests([]string{filepath.Join(dir, "missing_test.go")}); err == nil {
		t.Error("a missing test file must be an error")
	}
}

// A kill holds while its killers do; a survivor while the tests reaching
// it are the ones it survived.
func TestReusable(t *testing.T) {
	before := map[string]Test{
		"TestA": {Name: "TestA", Hash: "a", Sites: []string{"m"}},
		"TestB": {Name: "TestB", Hash: "b", Sites: []string{"m"}},
	}
	killed := Result{MutantID: "m", Status: Killed, KilledBy: []string{"TestA"}}
	lived := Result{MutantID: "m", Status: Lived}
	for name, tc := range map[string]struct {
		prev     Result
		reaching []string
		now      map[string]Test
		want     bool
	}{
		"kill, unchanged":           {killed, []string{"TestA", "TestB"}, before, true},
		"kill, other test rewrote":  {killed, []string{"TestA", "TestB"}, map[string]Test{"TestA": before["TestA"], "TestB": {Hash: "b2"}}, true},
		"kill, killer rewritten":    {killed, []string{"TestA", "TestB"}, map[string]Test{"TestA": {Hash: "a2"}, "TestB": before["TestB"]}, false},
		"kill, killer deleted":      {killed, []string{"TestB"}, map[string]Test{"TestB": before["TestB"]}, false},
		"kill, killer unreaching":   {killed, []string{"TestB"}, before, false},
		"kill, killer now flaky":    {killed, []string{"TestA", "TestB"}, map[string]Test{"TestA": {Hash: "a", Flaky: true}, "TestB": before["TestB"]}, false},
		"kill, killer now failing":  {killed, []string{"TestA", "TestB"}, map[string]Test{"TestA": {Hash: "a", Status: TestFailing}, "TestB": before["TestB"]}, false},
		"timeout without killers":   {Result{Status: Timeout}, []string{"TestA", "TestB"}, before, true},
		"survivor, unchanged":       {lived, []string{"TestA", "TestB"}, before, true},
		"survivor, test rewritten":  {lived, []string{"TestA", "TestB"}, map[string]Test{"TestA": before["TestA"], "TestB": {Hash: "b2"}}, false},
		"survivor, new test":        {lived, []string{"TestA", "TestB", "TestC"}, before, false},
		"survivor, test deleted":    {lived, []string{"TestA"}, before, false},
		"survivor, test swapped":    {lived, []string{"TestA", "TestC"}, map[string]Test{"TestA": before["TestA"], "TestC": {Hash: "b"}}, false},
		"run error is never reused": {Result{Status: RunError}, []string{"TestA", "TestB"}, before, false},
	} {
		if got := (Options{}).reusable("m", tc.prev, tc.reaching, tc.now, before); got != tc.want {
			t.Errorf("%s: reusable = %v, want %v", name, got, tc.want)
		}
	}
}

// killOrder runs the groups holding a previous killer first, then the
// fastest; groups of another binary are qualified by its package.
func TestKillOrder(t *testing.T) {
	o := Options{bins: []Binary{{}, {Pkg: "x"}}}
	ref := baseline{durations: map[string]int64{"TestSlow": 50, "TestFast": 1, "TestKiller/a": 30, "TestKiller/b": 30, "x.TestOther": 5}}
	groups := []group{
		{bin: 0, rows: []string{"TestSlow"}},
		{bin: 0, rows: []string{"TestKiller/a", "TestKiller/b"}},
		{bin: 1, rows: []string{"TestOther"}},
		{bin: 0, rows: []string{"TestFast"}},
	}
	o.killOrder(groups, []string{"TestKiller/b"}, ref)
	got := make([]string, 0, len(groups))
	for _, g := range groups {
		got = append(got, g.rows[0])
	}
	if want := []string{"TestKiller/a", "TestFast", "TestOther", "TestSlow"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// A test's hash covers the declarations of the test files it uses,
// transitively, and the testdata files its literals name: editing a
// helper, a table or a fixture changes the hash of the tests using it and
// of no other.
func TestHashTestsFollowsHelpersAndTestdata(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil { //nolint:gosec // a temp dir of the test
			t.Fatal(err)
		}
		return p
	}
	const tests = `package p

func TestHelper(t *T) { check(t) }

func TestTable(t *T) {
	for _, c := range cases {
		_ = c
	}
}

func TestMethod(t *T) { var f fixture; f.load() }

func TestData(t *T) { read("testdata/in.txt"); read("testdata/dir") }

func TestAlone(t *T) {}
`
	a := write("a_test.go", tests)
	h := write("helpers_test.go", "package p\n\nfunc check(t *T) { deeper() }\n\nfunc deeper() {}\n\nvar cases = []int{1}\n\ntype fixture struct{}\n\nfunc (fixture) load() {}\n")
	write("testdata/in.txt", "one")
	write("testdata/dir/x.txt", "x")
	before, err := HashTests([]string{a, h})
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct {
		file, src string
		changed   []string
	}{
		{"helpers_test.go", "package p\n\nfunc check(t *T) { deeper() }\n\nfunc deeper() { panic(1) }\n\nvar cases = []int{1}\n\ntype fixture struct{}\n\nfunc (fixture) load() {}\n", []string{"TestHelper", "check", "deeper"}},
		{"helpers_test.go", "package p\n\nfunc check(t *T) { deeper() }\n\nfunc deeper() {}\n\nvar cases = []int{1, 2}\n\ntype fixture struct{}\n\nfunc (fixture) load() {}\n", []string{"TestTable"}},
		{"helpers_test.go", "package p\n\nfunc check(t *T) { deeper() }\n\nfunc deeper() {}\n\nvar cases = []int{1}\n\ntype fixture struct{}\n\nfunc (fixture) load() { _ = 2 }\n", []string{"TestMethod"}},
		{"testdata/in.txt", "two", []string{"TestData"}},
		{"testdata/dir/x.txt", "y", []string{"TestData"}},
	} {
		orig, rerr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(edit.file))) //nolint:gosec // a temp dir of the test
		if rerr != nil {
			t.Fatal(rerr)
		}
		write(edit.file, edit.src)
		after, herr := HashTests([]string{a, h})
		if herr != nil {
			t.Fatal(herr)
		}
		for name, hash := range before {
			if changed := after[name] != hash; changed != slices.Contains(edit.changed, name) {
				t.Errorf("editing %s: %s changed = %v, want only %v", edit.file, name, changed, edit.changed)
			}
		}
		write(edit.file, string(orig))
	}
}

// A test starting a process with os/exec, itself or through a helper,
// under any import name, is reported; so is a changed _test.go file of the
// package that is no test source of the run.
func TestWarnings(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a_test.go")
	if err := os.WriteFile(src, []byte(`package p

import run "os/exec"

func TestCLI(t *T) { build() }

func build() { run.Command("go", "build") }

func TestPlain(t *T) {}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, execs, err := analyzeTests([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	if !execs["TestCLI"] || execs["TestPlain"] {
		t.Fatalf("execs = %v, want TestCLI alone", execs)
	}
	diff, err := ParseDiff(strings.NewReader("+++ b/p/a_test.go\n@@ -1,0 +1,1 @@\n+x\n+++ b/p/forgotten_test.go\n@@ -1,0 +1,1 @@\n+y\n+++ b/q/other_test.go\n@@ -1,0 +1,1 @@\n+z\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := diff.TestFiles(); !slices.Equal(got, []string{"p/a_test.go", "p/forgotten_test.go", "q/other_test.go"}) {
		t.Fatalf("test files = %v", got)
	}
	o := Options{
		bins:     []Binary{{Srcs: []string{"/repo/p/a_test.go"}}},
		execs:    []map[string]bool{execs},
		TestSrcs: []string{"/repo/p/a_test.go"},
		InDiff:   diff,
		Mutants:  []mutator.Mutant{{File: "/repo/p/a.go"}},
	}
	got := o.warnings([]row{{0, "TestCLI/case"}, {0, "TestCLI/other"}, {0, "TestPlain"}})
	if len(got) != 2 || !strings.HasPrefix(got[0], "TestCLI starts a process") || !strings.HasPrefix(got[1], "p/forgotten_test.go is changed") {
		t.Errorf("warnings = %q", got)
	}
}
