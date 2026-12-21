package mutator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/printer"
	"go/types"
	"slices"

	"golang.org/x/tools/go/packages"
)

// depsIndex computes Mutant.DepsHash: per declaration of the package (a
// function or method, a var, const or type spec) its printed text's hash
// and the declarations it refers to, and per function the hash of the
// declarations it reaches, itself first.
type depsIndex struct {
	pkg *packages.Package
	// decl maps a package-level object to its declaration; method holds
	// the package's methods by name, for a call through an interface.
	decl   map[types.Object]*depNode
	method map[string][]*depNode
	byFunc map[*ast.FuncDecl]*depNode
	memo   map[*depNode]string
}

type depNode struct {
	node ast.Node // *ast.FuncDecl or the spec
	hash string
	uses []*depNode // resolved on first use
	done bool
}

func newDepsIndex(pkg *packages.Package) *depsIndex {
	x := &depsIndex{pkg: pkg, decl: map[types.Object]*depNode{}, method: map[string][]*depNode{}, byFunc: map[*ast.FuncDecl]*depNode{}, memo: map[*depNode]string{}}
	for _, f := range pkg.Syntax {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				n := &depNode{node: d}
				x.byFunc[d] = n
				if obj := pkg.TypesInfo.Defs[d.Name]; obj != nil {
					x.decl[obj] = n
				}
				if d.Recv != nil {
					x.method[d.Name.Name] = append(x.method[d.Name.Name], n)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					n := &depNode{node: spec}
					switch s := spec.(type) {
					case *ast.ValueSpec:
						for _, name := range s.Names {
							if obj := pkg.TypesInfo.Defs[name]; obj != nil {
								x.decl[obj] = n
							}
						}
					case *ast.TypeSpec:
						if obj := pkg.TypesInfo.Defs[s.Name]; obj != nil {
							x.decl[obj] = n
						}
					}
				}
			}
		}
	}
	return x
}

// hash is the SHA-256 of the hashes of every declaration fn reaches,
// fn's own first and the rest sorted.
func (x *depsIndex) hash(fn *ast.FuncDecl) string {
	root := x.byFunc[fn]
	if root == nil {
		return ""
	}
	if h, ok := x.memo[root]; ok {
		return h
	}
	seen := map[*depNode]bool{root: true}
	queue := []*depNode{root}
	var hashes []string
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		x.resolve(n)
		if n != root {
			hashes = append(hashes, n.hash)
		}
		for _, u := range n.uses {
			if !seen[u] {
				seen[u] = true
				queue = append(queue, u)
			}
		}
	}
	slices.Sort(hashes)
	h := sha256.New()
	h.Write([]byte(root.hash))
	for _, s := range hashes {
		h.Write([]byte{0})
		h.Write([]byte(s))
	}
	sum := hex.EncodeToString(h.Sum(nil))
	x.memo[root] = sum
	return sum
}

// resolve fills n's hash and the declarations it refers to.
func (x *depsIndex) resolve(n *depNode) {
	if n.done {
		return
	}
	n.done = true
	node := n.node
	if fn, ok := node.(*ast.FuncDecl); ok {
		bare := *fn
		bare.Doc = nil
		node = &bare
	}
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, x.pkg.Fset, node) // an AST go/types accepted prints
	sum := sha256.Sum256(buf.Bytes())
	n.hash = hex.EncodeToString(sum[:])

	added := map[*depNode]bool{n: true}
	add := func(d *depNode) {
		if d != nil && !added[d] {
			added[d] = true
			n.uses = append(n.uses, d)
		}
	}
	ast.Inspect(n.node, func(c ast.Node) bool {
		id, ok := c.(*ast.Ident)
		if !ok {
			return true
		}
		obj := x.pkg.TypesInfo.Uses[id]
		if obj == nil || obj.Pkg() != x.pkg.Types {
			return true
		}
		if fn, ok := obj.(*types.Func); ok {
			obj = fn.Origin() // a method of an instantiated generic type
		}
		if d, ok := x.decl[obj]; ok {
			add(d)
			return true
		}
		// A method called through an interface: every method of the name
		// may run.
		if fn, ok := obj.(*types.Func); ok {
			if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) {
				for _, d := range x.method[fn.Name()] {
					add(d)
				}
			}
		}
		return true
	})
}
