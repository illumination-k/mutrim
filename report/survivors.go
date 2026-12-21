package report

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/illumination-k/mutrim/mutator"
	"github.com/illumination-k/mutrim/runner"
)

// Exported is an entry of `mutrim export-survivors`: a mutant no test
// killed, with what an external loop needs to write a test that kills it
// or to judge it equivalent (Foster et al., FSE 2025; Tian et al., ISSTA
// 2024), so that loop reads no other file. mutrim itself calls no model.
type Exported struct {
	ID          string        `json:"id"`
	Pkg         string        `json:"pkg"`
	File        string        `json:"file"`
	Line        int           `json:"line"`
	Col         int           `json:"col"`
	Func        string        `json:"func"`
	Operator    string        `json:"operator"`
	Description string        `json:"description"`
	Class       string        `json:"class"`
	Status      runner.Status `json:"status"`
	// Diff is the mutant's unified diff (gen -diff-context).
	Diff string `json:"diff,omitempty"`
	// FuncSource is the source of the mutated function, doc comment
	// included; empty when the file is not among the sources.
	FuncSource string `json:"func_source,omitempty"`
	// Gap says why the mutant survives, by the RIPR steps the tests
	// got through (Reach, Infect, Propagate, Reveal): GapNotReached,
	// GapNotInfected, GapNotDetected or GapSuspectEquivalent.
	Gap Gap `json:"gap"`
	// Hint is a short, operator-specific direction for the test that
	// would kill the mutant, or for judging it equivalent.
	Hint string `json:"hint"`
	// Tests are the rows that reach the mutant and still pass against it;
	// none for NO_COVERAGE.
	Tests []ExportedTest `json:"tests"`
}

// Gap is the step of a fault's detection a surviving mutant's tests miss.
type Gap string

const (
	// GapNotReached: no test executes the mutated code (NO_COVERAGE).
	GapNotReached Gap = "not_reached"
	// GapNotInfected: tests execute it, but none makes the mutant compute
	// another value there (Result.NotInfected): an input is missing, such
	// as the boundary value of a comparison.
	GapNotInfected Gap = "not_infected"
	// GapNotDetected: the mutant computes another value, or its effect is
	// not traced, but no test fails: an assertion on what the code
	// produces is missing.
	GapNotDetected Gap = "not_detected"
	// GapSuspectEquivalent: the mutant changed neither an outcome nor the
	// path its tests take; it is likely equivalent (accept it) or wants an
	// assertion on a value the trace cannot see.
	GapSuspectEquivalent Gap = "suspect_equivalent"
)

// gapOf classifies a survivor and returns a hint for its test.
func gapOf(s Survivor) (Gap, string) {
	switch {
	case s.Status == runner.NoCoverage:
		return GapNotReached, "no test runs " + s.Func + ": add a test that calls it and reaches line " + strconv.Itoa(s.Line)
	case s.NotInfected:
		return GapNotInfected, infectHint(s.Operator)
	case s.Status == runner.SuspectEquivalent:
		return GapSuspectEquivalent, "the mutant left every outcome and path unchanged: if no input can tell it from the original, accept it as equivalent; otherwise assert on the value it changes"
	}
	return GapNotDetected, "a reaching test runs the mutated code but asserts nothing it changes: check the result, the error or the side effect of " + s.Func
}

// infectHint is the input that makes a mutant of operator op compute
// another value than the original.
func infectHint(op string) string {
	switch op {
	case "relational":
		return "no test compares values on the boundary: add inputs where the two operands are equal (and one apart)"
	case "arithmetic", "assignop":
		return "the operands never tell the operators apart: use values other than 0 and 1, and for division a non-multiple"
	case "bitwise":
		return "the operands never tell the operators apart: use values with differing bits set in both"
	case "negatives":
		return "the negated value is always zero: use a non-zero input"
	case "condition", "negation", "errpath":
		return "the condition always takes the value the mutant forces: add a test where it takes the other one"
	}
	return "no test makes the mutated expression evaluate differently: add an input for which it does"
}

// ExportedTest is a test reaching an Exported survivor.
type ExportedTest struct {
	// Name is the row as report.json names it (TestX, TestX/case,
	// pkg.TestX for another package's test).
	Name string `json:"name"`
	Pkg  string `json:"pkg,omitempty"`
	// Source is the test function's source (the parent's for a subtest);
	// empty when no _test.go among the sources declares it.
	Source string `json:"source,omitempty"`
	// Uninfected says the test reaches the site without ever making the
	// mutant compute another value (Test.Uninfected).
	Uninfected bool `json:"uninfected,omitzero"`
}

// ExportSurvivors lists the Survivors of reports, SUSPECT_EQUIVALENT
// included whether or not the reports count it (an equivalence verdict is
// what such a mutant wants), with the sources of their function and of
// the tests reaching them read from sources (nil: only the paths in
// mutants.json are tried, and no test source is found).
func ExportSurvivors(mutants []mutator.Mutant, reports []*runner.Report, sources *Sources) []Exported {
	reaching := map[string][]runner.Test{}
	for _, r := range reports {
		for _, t := range r.Tests {
			for _, id := range t.Sites {
				reaching[id] = append(reaching[id], t)
			}
		}
	}
	src := &sourceIndex{sources: sources, files: map[string]*parsedFile{}}
	kept := survivors(mutants, reports, func(r *runner.Report, s runner.Status) bool {
		return r.Survived(s) || s == runner.SuspectEquivalent
	})
	out := make([]Exported, 0, len(kept))
	for _, m := range kept {
		e := Exported{
			ID: m.ID, Pkg: m.Pkg, File: m.File, Line: m.Line, Col: m.Col, Func: m.Func,
			Operator: m.Operator, Description: m.Description, Class: m.Class, Status: m.Status,
			Diff: m.Diff, FuncSource: src.funcSource(m.File, m.Func), Tests: []ExportedTest{},
		}
		e.Gap, e.Hint = gapOf(m)
		for _, t := range reaching[m.ID] {
			fn, _, _ := strings.Cut(strings.TrimPrefix(t.Name, t.Pkg+"."), "/")
			want := t.Pkg
			if want == "" {
				want = filepath.Dir(m.File)
			}
			e.Tests = append(e.Tests, ExportedTest{Name: t.Name, Pkg: t.Pkg, Source: src.testSource(fn, want), Uninfected: slices.Contains(t.Uninfected, m.ID)})
		}
		out = append(out, e)
	}
	return out
}

// sourceIndex parses the source files once and finds functions in them.
type sourceIndex struct {
	sources *Sources
	files   map[string]*parsedFile
	// tests maps a test function's name to the _test.go files declaring
	// it, built on first use.
	tests map[string][]*parsedFile
}

type parsedFile struct {
	path  string
	src   string
	fset  *token.FileSet
	funcs map[string]*ast.FuncDecl // by Mutant.Func spelling
}

func (x *sourceIndex) parse(path, src string) *parsedFile {
	if p, ok := x.files[path]; ok {
		return p
	}
	p := &parsedFile{path: path, src: src, fset: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}}
	if f, err := parser.ParseFile(p.fset, path, src, parser.ParseComments|parser.SkipObjectResolution); err == nil {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				p.funcs[funcName(fn)] = fn
			}
		}
	}
	x.files[path] = p
	return p
}

// funcSource returns the source of function name in file, or "".
func (x *sourceIndex) funcSource(file, name string) string {
	src := x.sources.Read(file)
	if src == "" {
		return ""
	}
	return x.parse(file, src).text(name)
}

// testSource returns the source of the test function name, from the
// _test.go file whose directory shares the longest trailing path with
// want (the mutant's directory, or an extra test's import path).
func (x *sourceIndex) testSource(name, want string) string {
	if x.tests == nil {
		x.tests = map[string][]*parsedFile{}
		if x.sources != nil {
			for _, paths := range x.sources.byBase {
				for _, path := range paths {
					if !strings.HasSuffix(path, "_test.go") {
						continue
					}
					p := x.parse(path, x.sources.Read(path))
					for fn := range p.funcs {
						x.tests[fn] = append(x.tests[fn], p)
					}
				}
			}
		}
	}
	cands := x.tests[name]
	if len(cands) == 0 {
		return ""
	}
	best := slices.MaxFunc(cands, func(a, b *parsedFile) int {
		if d := sharedSuffix(filepath.Dir(a.path), want) - sharedSuffix(filepath.Dir(b.path), want); d != 0 {
			return d
		}
		return strings.Compare(b.path, a.path) // the first path on a tie
	})
	return best.text(name)
}

// text is the source of function name, doc comment included, or "".
func (p *parsedFile) text(name string) string {
	fn, ok := p.funcs[name]
	if !ok {
		return ""
	}
	start := fn.Pos()
	if fn.Doc != nil {
		start = fn.Doc.Pos()
	}
	tf := p.fset.File(fn.Pos())
	return p.src[tf.Offset(start):tf.Offset(fn.End())]
}

// funcName spells a declaration as Mutant.Func does: "Name" or
// "(*T).Name".
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return "(" + types.ExprString(fn.Recv.List[0].Type) + ")." + fn.Name.Name
}
