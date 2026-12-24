// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRewriteLogicalAnd(t *testing.T) {
	popts := ParserOptions{
		FutureKeywords: []string{"and", "or", "not"},
	}

	t.Run("chain compiles identically to implicit conjunction", func(t *testing.T) {
		mod := MustParseModuleWithOpts(`package test
			r1 if input.x and input.y and input.z and input.foo and input.bar and input.baz

			r2 if {
				input.x
				input.y
				input.z
				input.foo
				input.bar
				input.baz
			}
		`, popts)

		c := NewCompiler()
		c.Compile(map[string]*Module{"test.rego": mod})
		if c.Failed() {
			t.Fatalf("unexpected compile errors: %v", c.Errors)
		}

		compiled := c.Modules["test.rego"]
		if diff := cmp.Diff(compiled.Rules[1].Body, compiled.Rules[0].Body); diff != "" {
			t.Fatalf("explicit and body differs from implicit conjunction (-implicit, +explicit):\n%s", diff)
		}
	})

	tests := []struct {
		note          string
		module        string
		expectAndLeft bool
	}{
		{
			note: "function args are safe and flattened",
			module: `package test
				f(a, b) if a > 0 and b > 0`,
			expectAndLeft: false,
		},
		{
			note: "nested call expression in operand is flattened",
			module: `package test
				p if count(input.xs) > 0 and input.ok`,
			expectAndLeft: false,
		},
		{
			note: "and inside comprehension body is flattened",
			module: `package test
				p := [x | some x in input.xs; x > 0 and x < 10]`,
			expectAndLeft: false,
		},
		{
			note: "explicit wildcard iteration operand is preserved",
			module: `package test
				p if { input.xs[_] == 1 } and input.ok`,
			expectAndLeft: true,
		},
		{
			note: "explicit operand body is preserved",
			module: `package test
				p if { x := 1; x > 0 } and input.ok`,
			expectAndLeft: true,
		},
		{
			note: "with modifier on and expression is preserved",
			module: `package test
				p if (input.x and input.y) with input as {"x": true, "y": true}`,
			expectAndLeft: true,
		},
		{
			note: "relation builtin operand is preserved",
			module: `package test
				p if {
					p_var := ["a"]
					v_var := 1
					walk(input, [p_var, v_var]) and input.ok
				}`,
			expectAndLeft: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			c := NewCompiler()
			c.Compile(map[string]*Module{"test.rego": MustParseModuleWithOpts(tc.module, popts)})
			if c.Failed() {
				t.Fatalf("unexpected compile errors: %v", c.Errors)
			}

			hasAnd := false
			NewGenericVisitor(func(x any) bool {
				if _, ok := x.(*LogicalAnd); ok {
					hasAnd = true
					return true
				}
				return false
			}).Walk(c.Modules["test.rego"])

			if hasAnd != tc.expectAndLeft {
				t.Fatalf("has LogicalAnd = %v, want %v; compiled:\n%v", hasAnd, tc.expectAndLeft, c.Modules["test.rego"])
			}
		})
	}

	t.Run("query compiler flattens no-op and", func(t *testing.T) {
		c := NewCompiler()
		c.Compile(map[string]*Module{})
		if c.Failed() {
			t.Fatalf("unexpected compile errors: %v", c.Errors)
		}

		q := MustParseBodyWithOpts("input.x and input.y and input.z", popts)
		compiled, err := c.QueryCompiler().Compile(q)
		if err != nil {
			t.Fatalf("unexpected query compile error: %v", err)
		}

		want := MustParseBody("input.x; input.y; input.z")
		if diff := cmp.Diff(want, compiled); diff != "" {
			t.Fatalf("unexpected compiled query (-want, +got):\n%s", diff)
		}
	})
}
