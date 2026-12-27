package mutator_test

import (
	"errors"
	"go/format"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/illumination-k/mutrim/mutator"
)

// extras are proposals against testdata/extra, keyed by what each checks.
var extras = map[string]mutator.Extra{
	"expr":        {File: "extra.go", Func: "Clamp", Line: 11, Original: "hi", Replacement: "hi - 1"},
	"stmt":        {File: "extra.go", Func: "Words", Original: "n++", Replacement: "n += 2", Description: "double count"},
	"duplicate":   {File: "extra.go", Func: "Clamp", Original: "x  >  hi", Replacement: "x >= hi"},
	"identical":   {File: "extra.go", Func: "Clamp", Original: "x < lo", Replacement: "x<lo"},
	"type":        {File: "testdata/extra/extra.go", Func: "Clamp", Line: 8, Original: "lo", Replacement: `"lo"`},
	"undefined":   {File: "extra.go", Func: "Clamp", Line: 13, Original: "x", Replacement: "y"},
	"unused":      {File: "extra.go", Func: "Words", Original: "n++", Replacement: "m := 1"},
	"declaring":   {File: "extra.go", Func: "Words", Original: "n := 0", Replacement: "n := 1"},
	"notfound":    {File: "extra.go", Original: "y + 1", Replacement: "y"},
	"ambiguous":   {File: "extra.go", Func: "Clamp", Original: "x", Replacement: "lo"},
	"nofile":      {File: "other.go", Original: "x", Replacement: "y"},
	"unparseable": {File: "extra.go", Original: "if {", Replacement: "x"},
}

func TestGenerateExtra(t *testing.T) {
	names := []string{"expr", "stmt", "duplicate", "identical", "type", "undefined", "unused", "declaring"}
	pkg := load(t, "extra")
	generated := mutator.Generate(pkg, mutator.Options{TypeCheck: true, Diff: mutator.DiffStmt})
	in := make([]mutator.Extra, 0, len(names))
	for _, name := range names {
		in = append(in, extras[name])
	}
	ms, errs := mutator.GenerateExtra(pkg, generated, in, mutator.Options{TypeCheck: true, Diff: mutator.DiffStmt})
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(ms) != len(names) {
		t.Fatalf("got %d mutants, want %d: %+v", len(ms), len(names), ms)
	}
	got := map[string]mutator.Mutant{}
	for i, name := range names {
		got[name] = ms[i] // one mutant per entry, in entry order
	}

	for name, m := range got {
		if m.Operator != mutator.ExtraOperator || m.Class != mutator.ClassDefault {
			t.Errorf("%s: operator %q class %q", name, m.Operator, m.Class)
		}
	}
	if m := got["expr"]; !m.Viable || m.Excluded() || m.Description != "hi -> hi-1" || m.Line != 11 || !strings.Contains(m.Diff, "+\t\treturn hi - 1") {
		t.Errorf("expr: %+v", m)
	}
	if m := got["stmt"]; !m.Viable || m.Excluded() || m.Description != "double count" || !strings.Contains(m.Diff, "+\t\tn += 2") {
		t.Errorf("stmt: %+v", m)
	}
	var relational string
	for _, g := range generated {
		if g.Func == "Clamp" && g.Description == "> -> >=" {
			relational = g.ID
		}
	}
	if m := got["duplicate"]; m.Ignored != "duplicate" || m.Reason != "of "+relational || m.Diff != "" {
		t.Errorf("duplicate: want ignored as duplicate of %s, got %+v", relational, m)
	}
	if m := got["identical"]; m.Equivalent != "identical" {
		t.Errorf("identical: %+v", m)
	}
	for name, want := range map[string]string{
		"type":      "replacement has type untyped string, want int",
		"undefined": "undefined: y",
		"unused":    "declared and not used: m",
		"declaring": "a declaring statement cannot be replaced",
	} {
		if m := got[name]; m.Viable || !strings.Contains(m.Reason, want) {
			t.Errorf("%s: want not viable with %q, got viable=%v reason=%q", name, want, m.Viable, m.Reason)
		}
	}
	if got["expr"].ID == got["type"].ID {
		t.Error("two rewrites share an ID")
	}
}

func TestGenerateExtraErrors(t *testing.T) {
	pkg := load(t, "extra")
	for name, want := range map[string]string{
		"notfound":    "original not found",
		"ambiguous":   "original matches 3 sites",
		"nofile":      "no file other.go",
		"unparseable": "original:",
	} {
		t.Run(name, func(t *testing.T) {
			ms, errs := mutator.GenerateExtra(pkg, nil, []mutator.Extra{extras[name]}, mutator.Options{TypeCheck: true})
			if len(ms) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Error(), want) {
				t.Errorf("want one error with %q, got %v %v", want, ms, errs)
			}
		})
	}
}

// A module-relative path names one file: a package with a file of that name
// further down never takes the entry, loaded or not.
func TestSplitExtras(t *testing.T) {
	pkgs := []*packages.Package{load(t, "extra"), load(t, "calls")}
	full := mutator.ModulePath(pkgs[1], pkgs[1].GoFiles[0])
	byPkg, rest := mutator.SplitExtras(pkgs, []mutator.Extra{
		extras["expr"], {File: full}, extras["nofile"], {File: "mutator/extra.go"},
	})
	if full != "mutator/testdata/calls/calls.go" || len(byPkg[pkgs[0]]) != 1 || len(byPkg[pkgs[1]]) != 1 {
		t.Errorf("%s: byPkg = %v", full, byPkg)
	}
	if len(rest) != 2 || rest[0].File != "other.go" || rest[1].File != "mutator/extra.go" {
		t.Errorf("rest = %v", rest)
	}
}

// CheckExtras answers per entry, in order, whatever fails first.
func TestCheckExtras(t *testing.T) {
	pkg := load(t, "extra")
	generated := mutator.Generate(pkg, mutator.Options{TypeCheck: true})
	names := []string{"undefined", "nofile", "expr", "duplicate", "ambiguous", "identical", "unparseable", "stmt"}
	in := make([]mutator.Extra, len(names))
	for i, name := range names {
		in[i] = extras[name]
	}
	verdicts := mutator.CheckExtras(pkg, generated, in)
	for i, want := range []string{"undefined: y", "no file other.go", "", "duplicate of ", "matches 3 sites", "changes nothing", "original:", ""} {
		if got := verdicts[i]; (got == nil) != (want == "") || got != nil && !strings.Contains(got.Error(), want) {
			t.Errorf("%s: got %v, want %q", names[i], got, want)
		}
	}
	if !errors.Is(verdicts[4], mutator.ErrAmbiguous) {
		t.Errorf("ambiguous: %v is not ErrAmbiguous", verdicts[4])
	}
}

// The ID is that of the rewrite: a reworded description keeps it, and two
// rewrites described alike do not share it.
func TestExtraIDIgnoresDescription(t *testing.T) {
	pkg := load(t, "extra")
	id := func(replacement, description string) string {
		ms, errs := mutator.GenerateExtra(pkg, nil, []mutator.Extra{{File: "extra.go", Func: "Words", Original: "n++", Replacement: replacement, Description: description}}, mutator.Options{TypeCheck: true})
		if len(errs) > 0 || len(ms) != 1 {
			t.Fatal(ms, errs)
		}
		return ms[0].ID
	}
	if id("n += 2", "counts twice") != id("n  +=  2", "double count") {
		t.Error("the description changed the ID")
	}
	if id("n += 2", "miscount") == id("n += 3", "miscount") {
		t.Error("two rewrites share an ID")
	}
}

// The forms a model's proposals take beside the plain expression: calls that
// are statements, and rewrites that compile alone but not as a schemata.
func TestCheckExtrasForms(t *testing.T) {
	pkg := load(t, "extraforms")
	for name, tc := range map[string]struct {
		fn, original, replacement, want string
	}{
		"void call swapped":       {"Locked", "mu.Lock()", "mu.RLock()", ""},
		"void call removed":       {"Locked", "mu.Lock()", "", ""},
		"value call swapped":      {"Closed", "a.Close()", "b.Close()", ""},
		"call to no call":         {"Closed", "a.Close()", "nil", "is not used"},
		"deferred call":           {"Closed", "b.Close()", "nil", "original not found"},
		"defer statement":         {"Closed", "defer b.Close()", "b.Close()", ""},
		"space inside a string":   {"Joined", `", "`, `","`, ""},
		"space outside a string":  {"Joined", `strings.Join(xs, ", ")`, `strings.Join( xs,", " )`, "changes nothing"},
		"to fallthrough":          {"Case", "y = 1", "fallthrough", "cannot be selected at run time"},
		"select receive":          {"Receive", "<-a", "<-b", "cannot be selected at run time"},
		"constant array key":      {"Keyed", "red", "blue", "cannot be selected at run time"},
		"variable declared later": {"Case", "y = 1", "z = 1", "undefined: z"},
	} {
		t.Run(name, func(t *testing.T) {
			before := source(t, pkg)
			err := mutator.CheckExtras(pkg, nil, []mutator.Extra{{File: "extraforms.go", Func: tc.fn, Original: tc.original, Replacement: tc.replacement}})[0]
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			if source(t, pkg) != before {
				t.Error("the check left the syntax tree changed")
			}
		})
	}
}

func source(t *testing.T, pkg *packages.Package) string {
	t.Helper()
	var b strings.Builder
	if err := format.Node(&b, pkg.Fset, pkg.Syntax[0]); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestSchemataExtra embeds extra mutants next to the generated ones: the
// source must behave like the original, and each extra mutant must fail
// the fixture's tests when selected.
func TestSchemataExtra(t *testing.T) {
	pkg := load(t, "extra")
	generated := mutator.Generate(pkg, mutator.Options{TypeCheck: true})
	ms, errs := mutator.GenerateExtra(pkg, generated, []mutator.Extra{extras["expr"], extras["stmt"]}, mutator.Options{TypeCheck: true})
	if len(errs) > 0 || len(ms) != 2 {
		t.Fatal(ms, errs)
	}
	sch, err := mutator.Lower(pkg, append(generated, ms...), mutator.Blocks(pkg), mutator.RuntimePath)
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := overlayFor(t, sch)
	if out, err := goTestOverlay(t, "extra", overlayPath, ""); err != nil {
		t.Fatalf("schemata source must pass the fixture tests: %v\n%s", err, out)
	}
	for _, m := range ms {
		if !sch.Embedded[m.ID] {
			t.Errorf("%s: not embedded", m.Description)
			continue
		}
		if out, err := goTestOverlay(t, "extra", overlayPath, m.ID); err == nil {
			t.Errorf("%s should have been killed\n%s", m.Description, out)
		}
	}
}
