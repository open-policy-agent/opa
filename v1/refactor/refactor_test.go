package refactor

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

func TestMoveRenamePackage(t *testing.T) {
	module := ast.MustParseModule(`package lib.foo
import rego.v1

default allow = false

allow if {
        input.message == "hello"
}`)

	modules := map[string]*ast.Module{
		"policy.rego": module,
	}

	mappings := map[string]string{
		"data.lib.foo": "data.baz.bar",
	}

	result, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err != nil {
		t.Fatal(err)
	}

	actual := result.Result["policy.rego"]

	expected := ast.MustParseModule(`package baz.bar
import rego.v1

default allow = false

allow if {
        input.message == "hello"
}`)

	if !expected.Equal(actual) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected, actual)
	}
}

func TestMoveRenamePackagePrefix(t *testing.T) {
	module1 := ast.MustParseModule(`package lib.foo
import rego.v1

default allow = false

allow if {
        input.message == "hello"
}`)

	module2 := ast.MustParseModule(`package lib.bar
import rego.v1

allow if {
        input.message == "world"
}`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
		"policy2.rego": module2,
	}

	mappings := map[string]string{
		"data.lib": "data.hidden",
	}

	result, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err != nil {
		t.Fatal(err)
	}

	actual1 := result.Result["policy1.rego"]
	actual2 := result.Result["policy2.rego"]

	expected1 := ast.MustParseModule(`package hidden.foo
import rego.v1

default allow = false

allow if {
        input.message == "hello"
}`)

	expected2 := ast.MustParseModule(`package hidden.bar
import rego.v1

allow if {
        input.message == "world"
}`)

	if !expected1.Equal(actual1) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected1, actual1)
	}

	if !expected2.Equal(actual2) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected2, actual2)
	}
}

func TestMovePrefixInjection(t *testing.T) {
	module1 := ast.MustParseModule(`package a.b
import rego.v1

p if { data.x.q }`)

	module2 := ast.MustParseModule(`package x

q = true`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
		"policy2.rego": module2,
	}

	mappings := map[string]string{
		"data": "data.deadbeef",
	}

	result, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err != nil {
		t.Fatal(err)
	}

	actual1 := result.Result["policy1.rego"]
	actual2 := result.Result["policy2.rego"]

	expected1 := ast.MustParseModule(`package deadbeef.a.b
import rego.v1

p if {
	data.deadbeef.x.q
}`)

	expected2 := ast.MustParseModule(`package deadbeef.x

q = true`)

	if !expected1.Equal(actual1) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected1, actual1)
	}

	if !expected2.Equal(actual2) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected2, actual2)
	}
}

func TestMoveWithKeyword(t *testing.T) {
	module1 := ast.MustParseModule(`package a.b
import rego.v1
import data.x.q as r

p if{ r with data.foo as 7 }`)

	module2 := ast.MustParseModule(`package x
import rego.v1

q if { data.foo == 7 }`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
		"policy2.rego": module2,
	}

	mappings := map[string]string{
		"data": "data.deadbeef",
	}

	result, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err != nil {
		t.Fatal(err)
	}

	actual1 := result.Result["policy1.rego"]
	actual2 := result.Result["policy2.rego"]

	expected1 := ast.MustParseModule(`package deadbeef.a.b
import rego.v1
import data.deadbeef.x.q as r

p if {
	r with data.deadbeef.foo as 7
}`)

	expected2 := ast.MustParseModule(`package deadbeef.x
import rego.v1

q if {
	data.deadbeef.foo == 7
}`)

	if !expected1.Equal(actual1) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected1, actual1)
	}

	if !expected2.Equal(actual2) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected2, actual2)
	}
}

func TestMovePrefixTooShort(t *testing.T) {
	module1 := ast.MustParseModule(`package foo.bar

p = 7`)

	module2 := ast.MustParseModule(`package a

p = data.foo`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
		"policy2.rego": module2,
	}

	mappings := map[string]string{
		"data.foo.bar": "data.baz",
	}

	_, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err == nil {
		t.Fatal("Expected error but got nil")
	}

	errMsg := "cannot rewrite `data.foo`: constant prefix `data.foo` of `data.foo` is too short"
	if !strings.Contains(err.Error(), errMsg) {
		t.Fatalf("Expected error message %v but got %v", errMsg, err.Error())
	}
}

func TestMovePrefixEmpty(t *testing.T) {
	module1 := ast.MustParseModule(`package foo.bar.v1
import rego.v1

helper_1 if {
	to_number(split(input.baz, ".")[1]) >= 1
}

helper_2 if {
	to_number(split(data.bar, ".")[1]) >= 1
}`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
	}

	mappings := map[string]string{
		"data.foo": "data.hidden.name[\"hello:0.1\"]",
		"data.bar": "data.hello",
	}

	result, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err != nil {
		t.Fatal(err)
	}

	actual := result.Result["policy1.rego"]

	expected := ast.MustParseModule(`package hidden.name["hello:0.1"].bar.v1
import rego.v1

helper_1 if{
	to_number(split(input.baz, ".")[1]) >= 1
}

helper_2 if {
	to_number(split(data.hello, ".")[1]) >= 1
}`)

	if !expected.Equal(actual) {
		t.Fatalf("Expected module:\n%v\n\nGot:\n%v\n", expected, actual)
	}
}

func TestMoveConflictingRulesNoValidation(t *testing.T) {
	module1 := ast.MustParseModule(`package a.b
import rego.v1

p contains 1`)

	module2 := ast.MustParseModule(`package b

p = 7`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
		"policy2.rego": module2,
	}

	mappings := map[string]string{
		"data.a": "data",
	}

	_, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMoveConflictingRulesWithValidation(t *testing.T) {
	module1 := ast.MustParseModule(`package a.b
import rego.v1

p contains 1`)

	module2 := ast.MustParseModule(`package b

p = 7`)

	modules := map[string]*ast.Module{
		"policy1.rego": module1,
		"policy2.rego": module2,
	}

	mappings := map[string]string{
		"data.a": "data",
	}

	_, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	}.WithValidation(true))
	if err == nil {
		t.Fatal("Expected error but got nil")
	}

	errMsg := "rego_type_error: conflicting rules data.b.p found"
	if !strings.Contains(err.Error(), errMsg) {
		t.Fatalf("Expected error message %v but got %v", errMsg, err.Error())
	}
}

func TestMoveBadSourceMapping(t *testing.T) {
	module := ast.MustParseModule(`package lib.foo
import rego.v1

default allow = false

allow if {
        input.message == "hello"
}`)

	modules := map[string]*ast.Module{
		"policy.rego": module,
	}

	mappings := map[string]string{
		"data.lib.": "data.hidden",
	}

	_, err := New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err == nil {
		t.Fatal("Expected error but got nil")
	}

	mappings = map[string]string{
		"data.lib": "data.hidden.",
	}

	_, err = New().Move(MoveQuery{
		Modules:       modules,
		SrcDstMapping: mappings,
	})
	if err == nil {
		t.Fatal("Expected error but got nil")
	}
}

func TestMoveOverlappingPrefixMappings(t *testing.T) {
	mappings := map[string]string{
		"data.foo":     "data.new_foo",
		"data.foo.bar": "data.new_bar",
	}

	expected1 := ast.MustParseModule(`package new_bar
import rego.v1

p = 1`)
	expected2 := ast.MustParseModule(`package new_foo.qux
import rego.v1

q if {
	data.new_bar.p == 1
}`)
	expected3 := ast.MustParseModule(`package a
import rego.v1

r if {
	data.new_foo.qux.q
}`)

	for i := range 50 {
		modules := map[string]*ast.Module{
			"policy1.rego": ast.MustParseModule(`package foo.bar
import rego.v1

p = 1`),
			"policy2.rego": ast.MustParseModule(`package foo.qux
import rego.v1

q if { data.foo.bar.p == 1 }`),
			"policy3.rego": ast.MustParseModule(`package a
import rego.v1

r if { data.foo.qux.q }`),
		}

		result, err := New().Move(MoveQuery{
			Modules:       modules,
			SrcDstMapping: mappings,
		})
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}

		if !expected1.Equal(result.Result["policy1.rego"]) {
			t.Fatalf("iteration %d: expected policy1:\n%v\n\ngot:\n%v", i, expected1, result.Result["policy1.rego"])
		}
		if !expected2.Equal(result.Result["policy2.rego"]) {
			t.Fatalf("iteration %d: expected policy2:\n%v\n\ngot:\n%v", i, expected2, result.Result["policy2.rego"])
		}
		if !expected3.Equal(result.Result["policy3.rego"]) {
			t.Fatalf("iteration %d: expected policy3:\n%v\n\ngot:\n%v", i, expected3, result.Result["policy3.rego"])
		}
	}
}

func TestMoveOverlappingPrefixTooShort(t *testing.T) {
	mappings := map[string]string{
		"data.foo":     "data.new_foo",
		"data.foo.bar": "data.new_bar",
	}

	tests := []struct {
		name   string
		policy string
		errMsg string
	}{
		{
			name: "exact_parent",
			policy: `package a

p = data.foo`,
			errMsg: "cannot rewrite `data.foo`: constant prefix `data.foo` of `data.foo` is too short",
		},
		{
			name: "dynamic_key",
			policy: `package a

p = data.foo[x]`,
			errMsg: "cannot rewrite `data.foo[x]`: constant prefix `data.foo` of `data.foo[x]` is too short",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for i := range 50 {
				modules := map[string]*ast.Module{
					"policy.rego": ast.MustParseModule(tc.policy),
				}

				_, err := New().Move(MoveQuery{
					Modules:       modules,
					SrcDstMapping: mappings,
				})
				if err == nil {
					t.Fatalf("iteration %d: expected error containing %q, got nil", i, tc.errMsg)
				}
				if !strings.Contains(err.Error(), tc.errMsg) {
					t.Fatalf("iteration %d: expected error containing %q, got %q", i, tc.errMsg, err.Error())
				}
			}
		})
	}
}

func TestMoveParentPackage(t *testing.T) {
	tests := []struct {
		name     string
		mappings map[string]string
		expected map[string]string
	}{
		{
			name:     "child only",
			mappings: map[string]string{"data.foo.bar": "data.baz"},
			expected: map[string]string{
				"foo.rego": "package foo\n\np := data.baz.q",
				"bar.rego": "package baz\n\nq := 1",
				"app.rego": "package app\n\nallow if data.baz.q == 1",
			},
		},
		{
			name:     "parent and child",
			mappings: map[string]string{"data.foo": "data.new_foo", "data.foo.bar": "data.new_bar"},
			expected: map[string]string{
				"foo.rego": "package new_foo\n\np := data.new_bar.q",
				"bar.rego": "package new_bar\n\nq := 1",
				"app.rego": "package app\n\nallow if data.new_bar.q == 1",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			modules := map[string]*ast.Module{
				"foo.rego": ast.MustParseModule("package foo\n\np := data.foo.bar.q"),
				"bar.rego": ast.MustParseModule("package foo.bar\n\nq := 1"),
				"app.rego": ast.MustParseModule("package app\n\nallow if data.foo.bar.q == 1"),
			}

			result, err := New().Move(MoveQuery{Modules: modules, SrcDstMapping: tc.mappings}.WithValidation(true))
			if err != nil {
				t.Fatal(err)
			}

			for name, exp := range tc.expected {
				if expected := ast.MustParseModule(exp); !expected.Equal(result.Result[name]) {
					t.Errorf("%s: expected:\n%v\n\ngot:\n%v", name, expected, result.Result[name])
				}
			}
		})
	}
}

func TestMoveParentPackageRuleUnderSource(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		src    string
		errMsg string
	}{
		{
			name:   "rule at source",
			policy: "package foo\n\nbar := 1",
			src:    "data.foo.bar",
			errMsg: "3:1: cannot rewrite `data.foo.bar`: rule `bar` defines documents under `data.foo.bar`",
		},
		{
			name:   "ref head under source",
			policy: "package foo\n\nbar.q := 1",
			src:    "data.foo.bar",
			errMsg: "3:1: cannot rewrite `data.foo.bar.q`: rule `bar.q` defines documents under `data.foo.bar`",
		},
		{
			name:   "var key under source",
			policy: "package foo\n\nbar[x] := 1 if some x in [\"q\"]",
			src:    "data.foo.bar.q",
			errMsg: "3:1: cannot rewrite `data.foo.bar[x]`: rule `bar[x]` defines documents under `data.foo.bar.q`",
		},
		{
			name:   "source inside rule value",
			policy: "package foo\n\nbar := {\"q\": 1}",
			src:    "data.foo.bar.q",
			errMsg: "3:1: cannot rewrite `data.foo.bar`: rule `bar` defines documents under `data.foo.bar.q`",
		},
		{
			name:   "function",
			policy: "package foo\n\nbar(x) := x",
			src:    "data.foo.bar",
			errMsg: "3:1: cannot rewrite `data.foo.bar`: rule `bar` defines documents under `data.foo.bar`",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			modules := map[string]*ast.Module{"foo.rego": ast.MustParseModule(tc.policy)}

			_, err := New().Move(MoveQuery{Modules: modules, SrcDstMapping: map[string]string{tc.src: "data.baz"}})
			if err == nil {
				t.Fatal("expected error but got nil")
			}
			if err.Error() != tc.errMsg {
				t.Fatalf("expected error %q, got %q", tc.errMsg, err.Error())
			}
		})
	}
}
