// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"fmt"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

// diamondLadder returns n stacked diamonds, t(i+1) -> l(i), r(i) -> t(i),
// which has 2^n paths from t(n) to t0.
func diamondLadder(n int) ast.Object {
	graph := ast.NewObject(ast.Item(ast.StringTerm("t0"), ast.SetTerm()))
	for i := range n {
		t := ast.StringTerm(fmt.Sprintf("t%d", i))
		l := ast.StringTerm(fmt.Sprintf("l%d", i))
		r := ast.StringTerm(fmt.Sprintf("r%d", i))
		graph.Insert(l, ast.SetTerm(t))
		graph.Insert(r, ast.SetTerm(t))
		graph.Insert(ast.StringTerm(fmt.Sprintf("t%d", i+1)), ast.SetTerm(l, r))
	}
	return graph
}

// chain returns n0 -> n1 -> ... -> n(n-1).
func chain(n int) ast.Object {
	graph := ast.NewObject()
	for i := range n {
		edges := ast.SetTerm()
		if i+1 < n {
			edges = ast.SetTerm(ast.StringTerm(fmt.Sprintf("n%d", i+1)))
		}
		graph.Insert(ast.StringTerm(fmt.Sprintf("n%d", i)), edges)
	}
	return graph
}

// complete returns n nodes that each have an edge to every node, itself included.
func complete(n int) ast.Object {
	nodes := make([]*ast.Term, n)
	for i := range n {
		nodes[i] = ast.StringTerm(fmt.Sprintf("n%d", i))
	}
	graph := ast.NewObject()
	for _, node := range nodes {
		graph.Insert(node, ast.SetTerm(nodes...))
	}
	return graph
}

func BenchmarkReachable(b *testing.B) {
	run := func(b *testing.B, graph ast.Object, start string, want int) {
		operands := []*ast.Term{ast.NewTerm(graph), ast.SetTerm(ast.StringTerm(start))}
		iter := func(t *ast.Term) error {
			if n := t.Value.(ast.Set).Len(); n != want {
				return fmt.Errorf("reached %d nodes, want %d", n, want)
			}
			return nil
		}
		for b.Loop() {
			if err := builtinReachable(BuiltinContext{}, operands, iter); err != nil {
				b.Fatal(err)
			}
		}
	}

	for _, n := range []int{4, 8, 12, 16} {
		b.Run(fmt.Sprintf("diamonds_%d", n), func(b *testing.B) {
			run(b, diamondLadder(n), fmt.Sprintf("t%d", n), 3*n+1)
		})
	}
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprintf("chain_%d", n), func(b *testing.B) {
			run(b, chain(n), "n0", n)
		})
	}
	for _, n := range []int{10, 100} {
		b.Run(fmt.Sprintf("complete_%d", n), func(b *testing.B) {
			run(b, complete(n), "n0", n)
		})
	}
}
