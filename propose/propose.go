// Package propose asks a language model for mutants that look like real bugs
// and keeps the ones a run can use. It writes the prompts and reads the
// answers; who answers is the caller's business, so no model, SDK or key is
// known here. What it keeps are mutator.Extra entries, the input of
// `gen -extra`.
package propose

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/illumination-k/mutrim/mutator"
)

// Request asks for mutants of one function.
type Request struct {
	// File is relative to the module's root, as Extra.File.
	File string `json:"file"`
	Func string `json:"func"`
	Line int    `json:"line"`
	// Want is how many more mutants the function should get.
	Want   int    `json:"want"`
	Prompt string `json:"prompt"`

	fn *ast.FuncDecl
	// path is the source file as the loader reports it, source the
	// function's text with line numbers, read once: the file may be edited
	// while a run waits for its answers.
	path, source string
	imports      []string
}

// Rejection is a proposal no run could use, and why.
type Rejection struct {
	mutator.Extra
	Reason string `json:"reason"`
}

// Package collects the proposals of one package. It is not safe for
// concurrent use: checking a proposal rewrites the syntax trees in place.
type Package struct {
	pkg       *packages.Package
	generated []mutator.Mutant
	extras    []mutator.Extra
}

// New returns the package with the entries of existing (an earlier run's
// output) that still make a mutant, and the others as stale: the code they
// quote has changed, or they never made one. generated are the rule-based
// mutants of pkg, which no proposal should repeat, and whose Ignored marks
// say what is left out.
func New(pkg *packages.Package, generated []mutator.Mutant, existing []mutator.Extra) (p *Package, stale []Rejection) {
	p = &Package{pkg: pkg, generated: generated}
	for i, err := range mutator.CheckExtras(pkg, generated, existing) {
		if err != nil {
			stale = append(stale, Rejection{Extra: existing[i], Reason: err.Error()})
			continue
		}
		p.extras = append(p.extras, existing[i])
	}
	return p, stale
}

// Extras are the entries kept so far.
func (p *Package) Extras() []mutator.Extra { return p.extras }

// Requests asks for the functions of the package that have fewer than n
// entries, or than statements when they are shorter. A function without a rule-based mutant to run (logging, a
// getter, a filtered or disabled one) is left out, as is one touches
// rejects; touches may be nil.
func (p *Package) Requests(n int, touches func(file string, line, endLine int) bool) ([]*Request, error) {
	type key struct{ file, fn string }
	mutable := map[key]bool{}
	for _, m := range p.generated {
		if m.Ignored == "" {
			mutable[key{m.File, m.Func}] = true
		}
	}
	have := map[key]int{}
	for _, e := range p.extras {
		have[key{e.File, e.Func}]++
	}
	var reqs []*Request
	for _, f := range p.pkg.Syntax {
		path := p.pkg.Fset.Position(f.Package).Filename
		file := mutator.ModulePath(p.pkg, path)
		src, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			return nil, err
		}
		var imports []string
		for _, imp := range f.Imports {
			imports = append(imports, imp.Path.Value)
			if imp.Name != nil {
				imports[len(imports)-1] = imp.Name.Name + " " + imp.Path.Value
			}
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := mutator.FuncName(fn)
			start, end := p.line(fn.Pos()), p.line(fn.End())
			want := min(n, statements(fn)) - have[key{file, name}]
			if want <= 0 || !mutable[key{path, name}] || touches != nil && !touches(path, start, end) {
				continue
			}
			r := &Request{File: file, Func: name, Line: start, Want: want, fn: fn, path: path, source: p.numbered(src, fn), imports: imports}
			p.prompt(r, nil)
			reqs = append(reqs, r)
		}
	}
	return reqs, nil
}

// statements counts the statements of fn, blocks aside.
func statements(fn *ast.FuncDecl) int {
	n := 0
	ast.Inspect(fn.Body, func(c ast.Node) bool {
		if _, ok := c.(ast.Stmt); ok {
			if _, block := c.(*ast.BlockStmt); !block {
				n++
			}
		}
		return true
	})
	return n
}

func (p *Package) line(pos token.Pos) int { return p.pkg.Fset.Position(pos).Line }

// numbered is the text of fn, doc comment included, in its file src, each
// line with its number.
func (p *Package) numbered(src []byte, fn *ast.FuncDecl) string {
	from := fn.Pos()
	if fn.Doc != nil {
		from = fn.Doc.Pos()
	}
	tf := p.pkg.Fset.File(from)
	n := p.line(from)
	var b strings.Builder
	for line := range strings.Lines(string(src[tf.Offset(from):tf.Offset(fn.End())])) {
		fmt.Fprintf(&b, "%d| %s\n", n, strings.TrimRight(line, "\r\n"))
		n++
	}
	return b.String()
}

// proposal is one element of an answer.
type proposal struct {
	Line        int    `json:"line"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	Description string `json:"description"`
}

// Answer reads the answer to r, keeps up to r.Want of its proposals and
// returns the others with the reason. It lowers r.Want by the number kept
// and rewrites r.Prompt to ask for the rest, with the rejections to learn
// from.
func (p *Package) Answer(r *Request, answer string) (kept int, rejected []Rejection, err error) {
	proposals, err := parse(answer)
	if err != nil {
		return 0, nil, err
	}
	// The line is left out when the text alone finds the site: such an entry
	// survives edits above it, and a model miscounts lines.
	extras := make([]mutator.Extra, len(proposals))
	for i, pr := range proposals {
		extras[i] = mutator.Extra{File: r.File, Func: r.Func, Original: pr.Original, Replacement: pr.Replacement, Description: pr.Description}
	}
	verdicts := p.check(r, extras)
	pinned := false
	for i, err := range verdicts {
		if errors.Is(err, mutator.ErrAmbiguous) && proposals[i].Line > 0 {
			extras[i].Line = proposals[i].Line
			pinned = true
		}
	}
	if pinned {
		verdicts = p.check(r, extras)
	}
	for i, err := range verdicts {
		switch {
		case err != nil:
			rejected = append(rejected, Rejection{Extra: extras[i], Reason: err.Error()})
		case r.Want > 0:
			p.extras = append(p.extras, extras[i])
			r.Want--
			kept++
		}
	}
	p.prompt(r, rejected)
	return kept, rejected, nil
}

// check is the verdict on extras after the entries kept for r's function,
// which they may repeat.
func (p *Package) check(r *Request, extras []mutator.Extra) []error {
	kept := p.of(r)
	return mutator.CheckExtras(p.pkg, p.generated, slices.Concat(kept, extras))[len(kept):]
}

// of returns the entries kept for r's function, and those of its file that
// name no function.
func (p *Package) of(r *Request) []mutator.Extra {
	var out []mutator.Extra
	for _, e := range p.extras {
		if e.File == r.File && (e.Func == r.Func || e.Func == "") {
			out = append(out, e)
		}
	}
	return out
}

// parse finds the JSON array of proposals in an answer, which may wrap it
// in prose or a code fence. The longest array of the right shape wins.
func parse(answer string) ([]proposal, error) {
	var out []proposal
	size := 0
	for i := 0; i < len(answer); i++ {
		if answer[i] != '[' {
			continue
		}
		value, err := jsontext.NewDecoder(strings.NewReader(answer[i:])).ReadValue()
		if err != nil {
			continue
		}
		var ps []proposal
		if len(value) > size && json.Unmarshal(value, &ps) == nil {
			out, size = ps, len(value)
		}
		i += len(value) - 1
	}
	if size == 0 {
		return nil, fmt.Errorf("no JSON array of proposals in the answer: %.200q", strings.TrimSpace(answer))
	}
	return out, nil
}

// prompt writes r.Prompt.
func (p *Package) prompt(r *Request, rejected []Rejection) {
	var b strings.Builder
	fmt.Fprintf(&b, instructions, r.Want)
	fmt.Fprintf(&b, "\n## The function\n\n%s of package %s, in %s, with line numbers:\n\n%s", r.Func, p.pkg.PkgPath, r.File, r.source)
	section(&b, "Imports of the file", r.imports)
	section(&b, "What it uses from its package", p.uses(r.fn))
	var taken []string
	for _, m := range p.generated {
		if m.File == r.path && m.Func == r.Func && m.Viable && !m.Excluded() {
			taken = append(taken, fmt.Sprintf("line %d: %s", m.Line, m.Description))
		}
	}
	for _, e := range p.of(r) {
		taken = append(taken, rewrite(e))
	}
	section(&b, "Mutants that already exist, do not repeat them", taken)
	bad := make([]string, len(rejected))
	for i, rej := range rejected {
		bad[i] = rewrite(rej.Extra) + ": " + oneLine(rej.Reason)
	}
	section(&b, "Your last answer had these unusable mutants; fix them or propose others", bad)
	r.Prompt = b.String()
}

func section(b *strings.Builder, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## %s\n\n", title)
	for _, item := range items {
		fmt.Fprintf(b, "- %s\n", item)
	}
}

func rewrite(e mutator.Extra) string {
	return oneLine(e.Original) + " -> " + cmp.Or(oneLine(e.Replacement), "removed")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// uses lists the package-level declarations and methods of the package that
// fn refers to, and every method of the types among them, by signature: the
// calls a rewrite may make. An unknown method is the most common reason a
// model's mutant does not compile (Wang et al., TOSEM 2026).
func (p *Package) uses(fn *ast.FuncDecl) []string {
	seen := map[string]bool{}
	add := func(obj types.Object) {
		seen[types.ObjectString(obj, types.RelativeTo(p.pkg.Types))] = true
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		obj := p.pkg.TypesInfo.Uses[id]
		if obj == nil || obj.Pkg() != p.pkg.Types {
			return true
		}
		_, method := obj.(*types.Func)
		if !method && obj.Parent() != p.pkg.Types.Scope() {
			return true
		}
		add(obj)
		if tn, ok := obj.(*types.TypeName); ok {
			if named, ok := tn.Type().(*types.Named); ok {
				for m := range named.Methods() {
					add(m)
				}
			}
		}
		return true
	})
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// instructions opens every prompt; %d is the number of mutants wanted. The
// examples show one entry of each form an Extra takes.
const instructions = `You are writing mutants for mutation testing of Go code: small wrong versions of a
function, used to find out whether its tests would notice a real bug.

Propose up to %d mutants of the function below. Each is a mistake a competent Go
programmer could make here and a reviewer could miss, given what this function is for:
a case left out, a wrong variable of the same type, a bound off by one, an error dropped or
wrapped wrongly, a check in the wrong order, state not updated or not reset, a default or
unit mixed up, a nil or empty input mishandled. Prefer mistakes in different places, and
ones that simple operator swaps cannot make.

Rules:

- Some input must make the mutant behave differently from the original in a way a caller can
  see, every time and not only with some map orders or timings. If you cannot name one,
  leave the mutant out: fewer good mutants beat more weak ones.
- The mutant must compile: use only names in scope there and in the imports the file has,
  keep every variable and import used, and keep the types.
- Do not change only comments, names, log or error wording, or formatting.
- The mutant will run inside the package's tests: do not make it touch files, processes or
  the network in a way the original does not.

Answer with a JSON array and nothing else. Each element replaces one piece of the source:

- "original": exact source text of one whole expression, or of one whole statement standing
  directly in a block, at any depth. Copy it from the function without the line numbers;
  spacing and line breaks need not match. If the same text occurs more than once in the
  function, quote a larger piece if you can.
- "replacement": the source that takes its place: an expression for an expression, zero or
  more statements for a statement ("" removes it).
- "line": the line "original" starts on.
- "description": the mistake, and an input that shows it, in one sentence.

A call in a defer or go statement is replaced with its whole statement. A statement that
declares variables (:=, var) cannot be replaced as a whole, though an if, for or switch that
opens with one can; replace an expression on its right side. Neither can the left side of an
assignment, a call or map lookup giving several values (replace its operand, or the
statement), a constant's value, an operand of &, or a case expression that must stay
constant. Mutants may overlap: each is tried alone.

Examples, from other functions:

[
  {"line": 12, "original": "len(items)", "replacement": "cap(items)", "description": "counts the capacity: wrong for a slice that was appended to"},
  {"line": 20, "original": "return nil, err", "replacement": "return nil, nil", "description": "the read error is swallowed: a missing file looks empty"},
  {"line": 31, "original": "seen[key] = true", "replacement": "", "description": "keys are never remembered: a repeated key is emitted twice"},
  {"line": 40, "original": "if u.Expires.Before(now) { return ErrExpired }", "replacement": "if u.Expires.Before(now) && !u.Admin { return ErrExpired }", "description": "an expired admin is let in"}
]
`
