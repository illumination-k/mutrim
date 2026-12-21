package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// HashTests returns, by name, a SHA-256 for every top-level function in
// the given _test.go files (other files are skipped). It covers the
// function's own text, from `func` to the closing brace (a doc comment or
// an edit elsewhere in the file leaves it alone), the text of every
// declaration of those files it uses, transitively (a helper function, a
// method of a test type, the table a test ranges over), and the content
// of the testdata files its string literals name ("testdata/in.json", a
// testdata glob or directory). An edit of a helper or a fixture then
// re-runs the tests using it; one of the production code under test is
// the mutants' func_hash's.
func HashTests(files []string) (map[string]string, error) {
	hashes, _, err := analyzeTests(files)
	return hashes, err
}

// analyzeTests is HashTests, also reporting the tests that start a
// process with os/exec, themselves or through what they use: the process
// runs a built binary, not the schemata test binary, so no mutant is
// active in it.
func analyzeTests(files []string) (hashes map[string]string, execs map[string]bool, err error) {
	decls := map[string][]testDecl{} // top-level names of the test files, a method by its name
	var funcs []testDecl
	fset := token.NewFileSet()
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f) //nolint:gosec // the test sources the caller names
		if err != nil {
			return nil, nil, err
		}
		file, err := parser.ParseFile(fset, f, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, fmt.Errorf("runner: %w", err)
		}
		tf := fset.File(file.Pos())
		execName := ""
		for _, imp := range file.Imports {
			if imp.Path.Value == `"os/exec"` {
				execName = "exec"
				if imp.Name != nil {
					execName = imp.Name.Name
				}
			}
		}
		text := func(n ast.Node) string { return string(src[tf.Offset(n.Pos()):tf.Offset(n.End())]) }
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				td := testDecl{key: f + ":" + text(d.Name) + ":" + strconv.Itoa(tf.Offset(d.Pos())), text: text(d), node: d, dir: filepath.Dir(f), exec: execName}
				decls[d.Name.Name] = append(decls[d.Name.Name], td)
				if d.Recv == nil {
					funcs = append(funcs, td)
				}
			case *ast.GenDecl:
				td := testDecl{key: f + ":" + strconv.Itoa(tf.Offset(d.Pos())), text: text(d), node: d, dir: filepath.Dir(f), exec: execName}
				for _, spec := range d.Specs {
					for _, name := range specNames(spec) {
						decls[name] = append(decls[name], td)
					}
				}
			}
		}
	}
	hashes, execs = map[string]string{}, map[string]bool{}
	for _, fn := range funcs {
		h := sha256.New()
		seen := map[string]bool{fn.key: true}
		queue := []testDecl{fn}
		var used []testDecl
		for len(queue) > 0 {
			d := queue[0]
			queue = queue[1:]
			used = append(used, d)
			for _, name := range namesUsed(d.node) {
				for _, dep := range decls[name] {
					if !seen[dep.key] {
						seen[dep.key] = true
						queue = append(queue, dep)
					}
				}
			}
		}
		// The function first, then what it uses in a stable order, so
		// that a hash without helpers is the function's text alone.
		slices.SortFunc(used[1:], func(a, b testDecl) int { return strings.Compare(a.key, b.key) })
		for i, d := range used {
			if i > 0 {
				h.Write([]byte{0})
			}
			h.Write([]byte(d.text))
		}
		for _, path := range testdataFiles(used) {
			data, err := os.ReadFile(path) //nolint:gosec // a testdata file the tests name
			if err != nil {
				continue // a path the test only builds or probes for
			}
			h.Write([]byte{0})
			h.Write([]byte(path))
			h.Write([]byte{0})
			h.Write(data)
		}
		name := fn.node.(*ast.FuncDecl).Name.Name
		hashes[name] = hex.EncodeToString(h.Sum(nil))
		execs[name] = slices.ContainsFunc(used, startsProcess)
	}
	return hashes, execs, nil
}

// startsProcess reports whether d calls exec.Command or
// exec.CommandContext of os/exec, under its file's import name.
func startsProcess(d testDecl) bool {
	if d.exec == "" {
		return false
	}
	found := false
	ast.Inspect(d.node, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == d.exec && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
				found = true
			}
		}
		return !found
	})
	return found
}

// testDecl is a top-level declaration of a _test.go file: a function or
// method, or a var, const, type or import group.
type testDecl struct {
	key  string // unique per declaration
	text string
	node ast.Node
	dir  string // of its file, which relative testdata paths start from
	exec string // the name its file imports os/exec as; empty when it does not
}

// specNames lists the names a var, const or type spec declares.
func specNames(spec ast.Spec) []string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		names := make([]string, len(s.Names))
		for i, n := range s.Names {
			names[i] = n.Name
		}
		return names
	case *ast.TypeSpec:
		return []string{s.Name.Name}
	}
	return nil
}

// namesUsed lists the identifiers n refers to, selectors' too (x.helper
// may be a method of a test type), excluding a function declaration's own
// name.
func namesUsed(n ast.Node) []string {
	var names []string
	ast.Inspect(n, func(c ast.Node) bool {
		switch c := c.(type) {
		case *ast.FuncDecl:
			if c != n {
				return false
			}
			if c.Recv != nil {
				ast.Inspect(c.Recv, func(r ast.Node) bool {
					if id, ok := r.(*ast.Ident); ok {
						names = append(names, id.Name)
					}
					return true
				})
			}
			if c.Type != nil {
				ast.Inspect(c.Type, func(r ast.Node) bool {
					if id, ok := r.(*ast.Ident); ok {
						names = append(names, id.Name)
					}
					return true
				})
			}
			if c.Body != nil {
				names = append(names, namesUsed(c.Body)...)
			}
			return false
		case *ast.Ident:
			names = append(names, c.Name)
		}
		return true
	})
	return names
}

// testdataFiles lists, sorted, the files under a testdata directory that
// the string literals of decls name: a file, a directory (every file in
// it) or a glob, relative to the declaring file's directory.
func testdataFiles(decls []testDecl) []string {
	files := map[string]bool{}
	for _, d := range decls {
		ast.Inspect(d.node, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil || (v != "testdata" && !strings.HasPrefix(v, "testdata/")) {
				return true
			}
			matches, _ := filepath.Glob(filepath.Join(d.dir, filepath.FromSlash(v)))
			for _, m := range matches {
				_ = filepath.WalkDir(m, func(path string, e os.DirEntry, err error) error {
					if err == nil && !e.IsDir() {
						files[path] = true
					}
					return nil
				})
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(files))
}

// reusable reports whether prev, the result of mutant id in the previous
// report, still holds for the tests now reaching it (the ones that
// infect it, see Options.NoWeak). A kill holds while
// every killer is still a trustworthy row reaching the mutant, with the
// source it had then (PIT's incremental analysis); any other result, or a
// kill naming no killer, holds while the rows reaching the mutant and
// their sources are the ones it was observed with, so a new or rewritten
// test gets its chance at a survivor. Without test sources every hash is
// empty and only the rows themselves are compared.
func (o Options) reusable(id string, prev Result, reaching []string, now, before map[string]Test) bool {
	if !prev.Status.Executed() || (prev.Partial && !o.FirstKill) {
		return false // a full run rebuilds the rows a first-kill run left out
	}
	if (prev.Status == Killed || prev.Status == Timeout) && len(prev.KilledBy) > 0 {
		for _, k := range prev.KilledBy {
			t, ok := now[k]
			b, was := before[k]
			if !ok || !was || t.Flaky || t.Status == TestFailing || t.Hash != b.Hash || !slices.Contains(reaching, k) {
				return false
			}
		}
		return true
	}
	then := map[string]string{}
	for name, t := range before {
		if slices.Contains(t.Sites, id) && o.infects(t, id) {
			then[name] = t.Hash
		}
	}
	if len(then) != len(reaching) {
		return false
	}
	for _, name := range reaching {
		if h, ok := then[name]; !ok || h != now[name].Hash {
			return false
		}
	}
	return true
}
