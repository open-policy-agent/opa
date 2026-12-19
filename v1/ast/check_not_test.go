// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

import (
	"strings"
	"testing"
)

func TestCheckTypesNotBlocks(t *testing.T) {
	t.Run("future.keywords.not reports builtin and function call type errors", func(t *testing.T) {
		module := `package p

import future.keywords.not

a if {
	x := 1
	not startswith(x, "a")
}

b if not is_blocked({"name": "bob"})

is_blocked(user) if user.nmae == "eve"
`
		c := NewCompiler()
		c.Compile(map[string]*Module{"test.rego": MustParseModule(module)})
		if len(c.Errors) != 2 {
			t.Fatalf("expected 2 type errors, got %d: %v", len(c.Errors), c.Errors)
		}
		got := c.Errors.Error()
		if !strings.Contains(got, "startswith: invalid argument(s)") {
			t.Errorf("expected startswith type error, got: %s", got)
		}
		if !strings.Contains(got, "data.p.is_blocked: invalid argument(s)") {
			t.Errorf("expected data.p.is_blocked type error, got: %s", got)
		}
	})

	t.Run("multi-statement not block checks expressions and keeps local scope", func(t *testing.T) {
		module := `package p

import future.keywords.not

a if {
	not {
		x := 1
		startswith(x, "a")
	}
}
`
		c := NewCompiler()
		c.Compile(map[string]*Module{"test.rego": MustParseModule(module)})
		if len(c.Errors) != 1 {
			t.Fatalf("expected 1 type error, got %d: %v", len(c.Errors), c.Errors)
		}
		if !strings.Contains(c.Errors[0].Error(), "startswith: invalid argument(s)") {
			t.Errorf("expected startswith type error, got: %v", c.Errors[0])
		}
	})

	t.Run("undefined ref inside not block is reported once", func(t *testing.T) {
		module := `package p

import future.keywords.not

r := {"a": 1}

a if {
	not r.b
}
`
		c := NewCompiler()
		c.Compile(map[string]*Module{"test.rego": MustParseModule(module)})
		if len(c.Errors) != 1 {
			t.Fatalf("expected 1 error, got %d: %v", len(c.Errors), c.Errors)
		}
	})

	t.Run("valid not block passes type checking", func(t *testing.T) {
		module := `package p

import future.keywords.not

a if {
	x := "hello"
	not startswith(x, "a")
}
`
		c := NewCompiler()
		c.Compile(map[string]*Module{"test.rego": MustParseModule(module)})
		if len(c.Errors) != 0 {
			t.Fatalf("expected no errors, got: %v", c.Errors)
		}
	})

	t.Run("not block with with-modifier checks both with and body", func(t *testing.T) {
		module := `package p

import future.keywords.not

bad_fn(x) := true

a if {
	not {
		x := 1
		startswith(x, "a")
	} with input as {"s": "hello"}
}

b if {
	not {
		startswith("abc", "a")
	} with startswith as bad_fn
}

c if {
	not {
		startswith(input.s, "a")
	} with input as {"s": "hello"}
}
`
		c := NewCompiler()
		c.Compile(map[string]*Module{"test.rego": MustParseModule(module)})
		if len(c.Errors) != 2 {
			t.Fatalf("expected 2 type errors, got %d: %v", len(c.Errors), c.Errors)
		}
		got := c.Errors.Error()
		if !strings.Contains(got, "startswith: invalid argument(s)") {
			t.Errorf("expected startswith type error inside not.Body, got: %s", got)
		}
		if !strings.Contains(got, "startswith: arity mismatch") {
			t.Errorf("expected startswith arity mismatch from with modifier, got: %s", got)
		}
	})
}
