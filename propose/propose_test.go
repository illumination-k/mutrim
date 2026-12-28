package propose_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/illumination-k/mutrim/mutator"
	"github.com/illumination-k/mutrim/propose"
)

const cartSrc = `package cart

type Cart struct {
	items []int
	limit int
}

func (c *Cart) Len() int { return len(c.items) }

func (c *Cart) Clear() { c.items = nil }

const maxItems = 9

// Add doesn't add past the limit.
func (c *Cart) Add(x int) bool {
	if c.Len() >= c.limit || c.Len() >= maxItems {
		return false
	}
	c.items = append(c.items, x)
	return true
}

//mutrim:disable-func not worth it
func Double(x int) int { return x * 2 }

func Half(x int) int { return x / 2 }
`

// load type-checks cartSrc without the go command, so that the test runs
// under Bazel too.
func load(t *testing.T) *packages.Package {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cart.go")
	if err := os.WriteFile(path, []byte(cartSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	pkg, err := mutator.LoadFiles(mutator.FilesConfig{ImportPath: "example.com/cart", Files: []string{path}})
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

func open(t *testing.T, pkg *packages.Package, existing ...mutator.Extra) (*propose.Package, []propose.Rejection) {
	t.Helper()
	return propose.New(pkg, mutator.Generate(pkg, mutator.Options{TypeCheck: true}), existing)
}

func requests(t *testing.T, p *propose.Package, n int, touches func(string, int, int) bool) map[string]*propose.Request {
	t.Helper()
	reqs, err := p.Requests(n, touches)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*propose.Request{}
	for _, r := range reqs {
		out[r.Func] = r
	}
	return out
}

func TestRequests(t *testing.T) {
	p, _ := open(t, load(t))
	reqs := requests(t, p, 3, nil)
	if reqs["Double"] != nil || reqs["Half"] == nil {
		t.Errorf("a disabled function must be left out and Half asked about: %v", reqs)
	}
	add := reqs["(*Cart).Add"]
	if add == nil || add.Want != 3 {
		t.Fatalf("no request for Add: %+v", add)
	}
	for _, want := range []string{
		"Propose up to 3 mutants",
		"14| // Add doesn't add past the limit.\n15| func (c *Cart) Add(x int) bool {\n16| \tif c.Len() >= c.limit || c.Len() >= maxItems {",
		"21| }\n",
		"- func (*Cart).Clear()",
		"- const maxItems untyped int",
		"- type Cart struct{items []int; limit int}",
		"- line 16: >= -> >",
	} {
		if !strings.Contains(add.Prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, add.Prompt)
		}
	}
	if strings.Contains(add.Prompt, "22|") || strings.Contains(add.Prompt, "last answer") {
		t.Errorf("the prompt has more than the function:\n%s", add.Prompt)
	}

	half := requests(t, p, 3, func(_ string, line, end int) bool { return line <= 26 && 26 <= end })
	if len(half) != 1 || half["Half"] == nil {
		t.Errorf("only Half touches line 26, got %v", half)
	}
}

func TestAnswer(t *testing.T) {
	pkg := load(t)
	p, _ := open(t, pkg)
	r := requests(t, p, 3, nil)["(*Cart).Add"]

	// Prose with brackets and a fence around the array; a wrong line on a
	// text that stands once, a line needed on one that stands twice.
	kept, rejected, err := p.Answer(r, "The slice `c.items[:0]` and [] are fine.\n```json\n"+`[
  {"line": 99, "original": "append(c.items, x)", "replacement": "append(c.items[:0], x)", "description": "forgets the earlier items"},
  {"line": 16, "original": "c.Len()", "replacement": "c.limit", "description": "wrong operand"},
  {"line": 16, "original": "c.Len() >= c.limit", "replacement": "c.Len() > c.limit", "description": "one too many"},
  {"line": 19, "original": "c.items = append(c.items, x)", "replacement": "c.Reset()", "description": "unknown method"}
]`+"\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	if kept != 1 || len(rejected) != 3 || r.Want != 2 {
		t.Fatalf("kept %d, want 2 more = %d, rejected %+v", kept, r.Want, rejected)
	}
	if e := p.Extras()[0]; e.Line != 0 || e.Func != "(*Cart).Add" || e.Description != "forgets the earlier items" {
		t.Errorf("entry = %+v, want it found by its text alone", e)
	}
	for i, want := range []string{"matches 2 sites", "duplicate of ", "c.Reset undefined"} {
		if !strings.Contains(rejected[i].Reason, want) {
			t.Errorf("rejection %d = %q, want %q", i, rejected[i].Reason, want)
		}
	}
	for _, want := range []string{
		"Propose up to 2 mutants",
		"- append(c.items, x) -> append(c.items[:0], x)\n",
		"## Your last answer had these unusable mutants",
		"- c.items = append(c.items, x) -> c.Reset(): c.Reset undefined",
	} {
		if !strings.Contains(r.Prompt, want) {
			t.Errorf("the second prompt lacks %q:\n%s", want, r.Prompt)
		}
	}

	if _, _, err = p.Answer(r, "I cannot help with that [sorry]."); err == nil {
		t.Error("an answer without proposals must be an error")
	}
	if kept, rejected, err = p.Answer(r, "[]"); err != nil || kept != 0 || len(rejected) != 0 {
		t.Errorf("an empty answer: %d %v %v", kept, rejected, err)
	}

	// No more than wanted is kept.
	kept, _, err = p.Answer(r, `[
  {"original": "return false", "replacement": "panic(x)"},
  {"original": "return true", "replacement": "return c.Len() > 1"},
  {"original": "c.items = append(c.items, x)", "replacement": "c.items = append(c.items, x, x)"}
]`)
	if err != nil || kept != 2 || r.Want != 0 || len(p.Extras()) != 3 {
		t.Errorf("kept %d, want left %d, extras %v, err %v", kept, r.Want, p.Extras(), err)
	}
}

// A line pins an entry only when its text stands on several lines.
func TestAnswerPinsLine(t *testing.T) {
	p, _ := open(t, load(t))
	r := requests(t, p, 1, nil)["(*Cart).Add"]
	kept, rejected, err := p.Answer(r, `[{"line": 19, "original": "c.items", "replacement": "c.items[:0]", "description": "x"}]`)
	// Line 19 assigns c.items and reads it: the assigned one cannot be
	// replaced, so the text still matches two sites.
	if err != nil || kept != 0 || len(rejected) != 1 || rejected[0].Line != 19 {
		t.Errorf("kept %d, rejected %+v, err %v", kept, rejected, err)
	}
}

// An earlier run's entries count towards n, and those whose code is gone
// are taken out.
func TestNewKeepsWhatStillApplies(t *testing.T) {
	pkg := load(t)
	good := mutator.Extra{File: pkg.GoFiles[0], Func: "Half", Original: "x / 2", Replacement: "(x + 1) / 2"}
	gone := mutator.Extra{File: pkg.GoFiles[0], Func: "Half", Original: "x / 3", Replacement: "x"}
	p, stale := open(t, pkg, gone, good)
	if len(stale) != 1 || stale[0].Extra != gone || stale[0].Reason != "original not found" || len(p.Extras()) != 1 {
		t.Fatalf("stale = %+v, extras = %v", stale, p.Extras())
	}
	if r := requests(t, p, 3, nil)["Half"]; r != nil {
		t.Errorf("Half has an entry for its one statement, asked for %d more", r.Want)
	}

	add := mutator.Extra{File: pkg.GoFiles[0], Func: "(*Cart).Add", Original: "append(c.items, x)", Replacement: "append(c.items, x, x)"}
	p, _ = open(t, pkg, add)
	if r := requests(t, p, 3, nil)["(*Cart).Add"]; r == nil || r.Want != 2 || !strings.Contains(r.Prompt, "- append(c.items, x) -> append(c.items, x, x)") {
		t.Errorf("Add lacks two entries and must be told of the other: %+v", r)
	}
}
