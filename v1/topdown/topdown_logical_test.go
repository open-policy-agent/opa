// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/types"
)

var touchCounters sync.Map // map[string]*atomic.Int64

func init() {
	ast.RegisterBuiltin(&ast.Builtin{
		Name: "test.touch",
		Decl: types.NewFunction(
			types.Args(types.S),
			types.B,
		),
	})

	RegisterBuiltinFunc("test.touch", func(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
		label := string(operands[0].Value.(ast.String))
		counter, _ := touchCounters.LoadOrStore(label, &atomic.Int64{})
		counter.(*atomic.Int64).Add(1)
		return iter(ast.BooleanTerm(true))
	})
}

func touchCount(label string) int {
	counter, ok := touchCounters.Load(label)
	if !ok {
		return 0
	}
	return int(counter.(*atomic.Int64).Load())
}

// logicalParserOptions opts in to the `and` / `or` keywords.
func logicalParserOptions() ast.ParserOptions {
	return ast.ParserOptions{
		FutureKeywords: []string{"and", "or"},
	}
}

func TestTopDownLogicalAnd(t *testing.T) {
	t.Parallel()

	n := func(ns ...string) []string { return ns }

	tests := []struct {
		note   string
		module string
		notes  []string
		fail   bool
	}{
		{
			note: "both succeed",
			module: `package test
				p if { 
					true and true
				}`,
		},
		{
			note: "lhs fails",
			module: `package test
				p if {
					false and true
				}`,
			fail: true,
		},
		{
			note: "rhs fails",
			module: `package test
				p if {
					true and false
				}`,
			fail: true,
		},
		{
			note: "lhs fails: rhs not evaluated (short-circuit)",
			module: `package test
				p if {
					false and {print("rhs"); true}
				}`,
			notes: n(),
			fail:  true,
		},
		{
			note: "lhs succeeds: rhs evaluated",
			module: `package test
				p if {
					{print("lhs"); true} and {print("rhs"); true}
				}`,
			notes: n("lhs", "rhs"),
		},
		{
			note: "explicit body operands",
			module: `package test
				p if {
					{x := 1; x > 0} and {y := 2; y > 0}
				}`,
		},
		{
			note: "explicit body: each operand has its own scope",
			module: `package test
				p if {
					{x := 1; x > 0} and {x := 2; x > 1}
				}`,
		},
		{
			note: "chained explicit body operands",
			module: `package test
				p if {
					{x := 1; x > 0} and true and {y := 2; y > 0}
				}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()
			runLogicalCase(t, tc.module, tc.notes, tc.fail)
		})
	}
}

func TestTopDownLogicalOr(t *testing.T) {
	t.Parallel()

	n := func(ns ...string) []string { return ns }

	tests := []struct {
		note   string
		module string
		notes  []string
		fail   bool
	}{
		{
			note: "both succeeds",
			module: `package test
				p if {
					true or true
				}`,
		},
		{
			note: "lhs succeeds",
			module: `package test
				p if {
					true or false
				}`,
		},
		{
			note: "lhs fails, rhs succeeds",
			module: `package test
				p if {
					false or true
				}`,
		},
		{
			note: "both fail",
			module: `package test
				p if {
					false or false
				}`,
			fail: true,
		},
		{
			note: "lhs succeeds: rhs not evaluated (short-circuit)",
			module: `package test
				p if {
					{print("lhs"); true} or {print("rhs"); true}
				}`,
			notes: n("lhs"),
		},
		{
			note: "lhs fails: rhs evaluated",
			module: `package test
				p if {
					false or {print("rhs"); true}
				}`,
			notes: n("rhs"),
		},
		{
			note: "explicit body operands",
			module: `package test
				p if {
					{x := 0; x > 0} or {y := 2; y > 0}
				}`,
		},
		{
			note: "chained explicit body operands",
			module: `package test
				p if {
					{x := 0; x > 0} or false or {y := 2; y > 0}
				}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()
			runLogicalCase(t, tc.module, tc.notes, tc.fail)
		})
	}
}

// TestTopDownLogicalOrSingleResult locks in the cardinality rule:
// `or` produces exactly one success even when both operands would succeed.
func TestTopDownLogicalOrSingleResult(t *testing.T) {
	t.Parallel()

	module := `package test
		q contains "x" if {
			true or true
		}`

	ctx := t.Context()
	c := ast.NewCompiler()
	mod := ast.MustParseModuleWithOpts(module, logicalParserOptions())
	c.Compile(map[string]*ast.Module{"test": mod})
	if c.Failed() {
		t.Fatal(c.Errors)
	}

	tr := NewBufferTracer()
	query := NewQuery(ast.MustParseBody("data.test.q = x")).
		WithCompiler(c).
		WithQueryTracer(tr)

	res, err := query.Run(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(res) != 1 {
		t.Fatalf("expected 1 result, got %d: %v", len(res), res)
	}

	set, ok := res[0]["x"].Value.(ast.Set)
	if !ok {
		t.Fatalf("expected set value, got %T: %v", res[0]["x"].Value, res[0]["x"])
	}
	if set.Len() != 1 {
		t.Errorf("expected set of size 1 (single-result `or`), got %d: %v", set.Len(), set)
	}

	if t.Failed() || testing.Verbose() {
		PrettyTrace(os.Stderr, *tr)
	}
}

func runLogicalCase(t *testing.T, module string, expectedNotes []string, expectFail bool) {
	t.Helper()

	ctx := t.Context()
	c := ast.NewCompiler().WithEnablePrintStatements(true)
	mod := ast.MustParseModuleWithOpts(module, logicalParserOptions())
	c.Compile(map[string]*ast.Module{"test": mod})
	if c.Failed() {
		t.Fatal(c.Errors)
	}
	if testing.Verbose() {
		t.Log(c.Modules)
	}

	buf := bytes.Buffer{}
	tr := NewBufferTracer()
	ph := NewPrintHook(&buf)
	query := NewQuery(ast.MustParseBody("data.test.p = x")).
		WithCompiler(c).
		WithPrintHook(ph).
		WithQueryTracer(tr)

	res, err := query.Run(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !expectFail {
		if len(res) == 0 {
			t.Error("unexpected failure, empty query result set")
		}
	} else {
		if len(res) > 0 {
			t.Errorf("unexpected results: %v, expected empty query result set", res)
		}
	}

	notes := strings.Split(buf.String(), "\n")
	notes = notes[:len(notes)-1] // last is empty after trailing "\n"
	if len(expectedNotes) != 0 || len(notes) != 0 {
		if !slices.Equal(notes, expectedNotes) {
			t.Errorf("unexpected prints, expected %q, got %q", expectedNotes, notes)
		}
	}

	if t.Failed() || testing.Verbose() {
		PrettyTrace(os.Stderr, *tr)
	}
}

func TestTopDownLogicalAndShortCircuit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note      string
		label     string // unique per case so subcases can run in parallel
		module    string
		wantTouch int
	}{
		{
			note:  "lhs false: rhs builtin not invoked",
			label: "and-shortcircuit-lhs-false",
			module: `package test
				import future.keywords.and
				p if {
					false and test.touch("and-shortcircuit-lhs-false")
				}`,
			wantTouch: 0,
		},
		{
			note:  "lhs true: rhs builtin invoked exactly once",
			label: "and-shortcircuit-lhs-true",
			module: `package test
				import future.keywords.and
				p if {
					true and test.touch("and-shortcircuit-lhs-true")
				}`,
			wantTouch: 1,
		},
		{
			note:  "lhs undefined ref: rhs builtin not invoked",
			label: "and-shortcircuit-lhs-undefined",
			module: `package test
				import future.keywords.and
				p if {
					input.missing and test.touch("and-shortcircuit-lhs-undefined")
				}`,
			wantTouch: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()
			runTouchCase(t, tc.label, tc.module, tc.wantTouch)
		})
	}
}

func TestTopDownLogicalOrShortCircuit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note      string
		label     string
		module    string
		wantTouch int
	}{
		{
			note:  "lhs true: rhs builtin not invoked",
			label: "or-shortcircuit-lhs-true",
			module: `package test
				import future.keywords.or
				p if {
					true or test.touch("or-shortcircuit-lhs-true")
				}`,
			wantTouch: 0,
		},
		{
			note:  "lhs false: rhs builtin invoked exactly once",
			label: "or-shortcircuit-lhs-false",
			module: `package test
				import future.keywords.or
				p if {
					false or test.touch("or-shortcircuit-lhs-false")
				}`,
			wantTouch: 1,
		},
		{
			note:  "lhs undefined ref: rhs builtin invoked exactly once",
			label: "or-shortcircuit-lhs-undefined",
			module: `package test
				import future.keywords.or
				p if {
					input.missing or test.touch("or-shortcircuit-lhs-undefined")
				}`,
			wantTouch: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()
			runTouchCase(t, tc.label, tc.module, tc.wantTouch)
		})
	}
}

func runTouchCase(t *testing.T, label, module string, wantTouch int) {
	t.Helper()

	ctx := t.Context()
	c := ast.NewCompiler()
	mod := ast.MustParseModuleWithOpts(module, logicalParserOptions())
	c.Compile(map[string]*ast.Module{"test": mod})
	if c.Failed() {
		t.Fatal(c.Errors)
	}

	tr := NewBufferTracer()
	query := NewQuery(ast.MustParseBody("data.test.p = x")).
		WithCompiler(c).
		WithQueryTracer(tr)

	if _, err := query.Run(ctx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := touchCount(label); got != wantTouch {
		t.Errorf("test.touch(%q) call count: got %d, want %d", label, got, wantTouch)
	}

	if t.Failed() || testing.Verbose() {
		PrettyTrace(os.Stderr, *tr)
	}
}

func TestTopDownLogicalImplicitOperandAssignment(t *testing.T) {
	// Regression test

	t.Parallel()

	tests := []struct {
		note   string
		module string
		expErr string
	}{
		{
			note: "and, implicit operand",
			module: `package test
				p if {
					input.a and x := input.b
					x == 1
				}`,
			expErr: "cannot assign vars inside implicit and operand",
		},
		{
			note: "or, implicit operand",
			module: `package test
				p if {
					input.a or x := input.b
					x == 1
				}`,
			expErr: "cannot assign vars inside implicit or operand",
		},
		{
			note: "not, implicit body",
			module: `package test
				import future.keywords.not
				p if {
					not x := input.b
					x == 1
				}`,
			expErr: "cannot assign vars inside negated expression",
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			c := ast.NewCompiler()
			c.Compile(map[string]*ast.Module{"test": ast.MustParseModuleWithOpts(tc.module, logicalParserOptions())})
			if !c.Failed() {
				t.Fatalf("expected compile error, got module: %v", c.Modules["test"])
			}
			if !strings.Contains(c.Errors.Error(), tc.expErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.expErr, c.Errors)
			}
		})
	}
}

// TestTopDownLogicalBuiltinCallForm covers evaluation of calls to the `and`/`or`
// set builtins in modules where the keywords of those names are active.
func TestTopDownLogicalBuiltinCallForm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note   string
		module string
		exp    string
	}{
		{
			note: "or call, rule value",
			module: `package test
				import future.keywords.or
				p := or({1}, {2})`,
			exp: `{1, 2}`,
		},
		{
			note: "and call, rule value",
			module: `package test
				import future.keywords.and
				p := and({1, 2}, {2, 3})`,
			exp: `{2}`,
		},
		{
			note: "or call equals infix form",
			module: `package test
				import future.keywords.or
				p if or({1}, {2}) == {1} | {2}`,
			exp: `true`,
		},
		{
			note: "or call as operand of or keyword",
			module: `package test
				import future.keywords.or
				p if {
					false or or({1}, {2}) == {1, 2}
				}`,
			exp: `true`,
		},
		{
			note: "and call as operand of and keyword",
			module: `package test
				import future.keywords.and
				p if {
					and({1, 2}, {2}) == {2} and true
				}`,
			exp: `true`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			mod, err := ast.ParseModuleWithOpts("test.rego", tc.module, logicalParserOptions())
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}

			c := ast.NewCompiler()
			c.Compile(map[string]*ast.Module{"test": mod})
			if c.Failed() {
				t.Fatal(c.Errors)
			}

			res, err := NewQuery(ast.MustParseBody("data.test.p = x")).WithCompiler(c).Run(t.Context())
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(res) != 1 {
				t.Fatalf("expected 1 result, got %d: %v", len(res), res)
			}

			exp := ast.MustParseTerm(tc.exp)
			if exp.Value.Compare(res[0]["x"].Value) != 0 {
				t.Errorf("expected %v, got %v", exp, res[0]["x"])
			}
		})
	}
}

func TestTopDownLogicalRuleIndexing(t *testing.T) {
	t.Parallel()

	modules := []string{
		`p if input.a = 1 and input.b = 2`,
		`p if input.a = 1 and input.b = 2 and input.c = 3`,
		`p if input.a = 1 or input.a = 2`,
		`p if input.a = 1 or input.a = 2 or input.a = 3`,
		`p if input.a = 1 or input.b = 2`,
		`p if input.a = 1 or input.a`,
		`p if input.a and input.b = 2`,
		`p if {input.a = 1; input.b = 2} or {input.a = 2; input.b = 1}`,
		`p if input.a = 1 and {input.b = 2 or input.b = 3}`,
		`p if {input.a = 1 or input.a = 2} and {input.b = 1 or input.b = 2}`,
		`p if {v = 1; input.a = v} and {v = 2; input.b = v}`,
		`p if {input.a = x} and {x = 1}`,
		`p if {x = 1} and {input.a = x}`,
		`p if {input.a = x} or {x = 1}`,
		`p if {input.a = x} and {x = 1} and {input.b = 2}`,
		`p if {
			{input.a = x} and {true}
			{x = 1} and {true}
		 }`,
		`p if input.a = 1 or input.b = 2`,
		`p if input.a = 1 or input.b = 2 or input.c = 3`,
		`p if {input.a = 1; input.b = 2} or {input.a = 2; input.c = 1}`,
		`p if {input.a = 1 or input.b = 1} and {input.b = 2 or input.c = 2}`,
		`p if {input.a = 1 or input.b = 1} or {input.b = 2 or input.c = 2}`,
		`p if input.a = 1 or count(input.b) = 3`,
		`p if count(input.b) = 3 or input.a = 1`,
		`p if input.a = 1 or not input.b = 2`,
		`p if input.a in {1, 2} or input.b = 2`,
		`p if glob.match("f*", [], input.a) or input.b = 2`,
		`p if {input.a = x} or {x = 1; input.b = x}`,
		`p if input.a or input.b = 2`,
		`p if {input.a = 1 and input.b = 1} or {input.a = 1 and input.b = 2} or input.c = 3`,
		`p if {input.a = 1; input.b = 1} or {input.a = 1; input.b = 2} or {input.a = 2}
		 p if input.c = 1
		 p if {input.a = 3 or input.b = 3} and input.c = 3`,
		`p if not input.a = 1 and input.b = 2`,
		`p if input.a in {1, 2} and input.b = 2`,
		`p if glob.match("f*", [], input.a) and input.b = 2`,
		`p if input.a = 1 and input.b = 2
		 p if input.a = 2 or input.b = 2
		 p if input.a`,
		`p if input.a = 1 and input.b = 2 else if input.a = 2`,
		`p contains x if {some x in [1, 2]; input.a = 1 or input.a = 2}`,
		`p = "x" if input.a = 1 or input.a = 2
		 p = "y" if input.a = 3`,
	}

	values := []string{`1`, `2`, `3`, `"foo"`, `true`}

	inputs := []string{`{}`}
	for _, a := range values {
		inputs = append(inputs, `{"a": `+a+`}`, `{"b": `+a+`}`, `{"c": `+a+`}`)
		for _, b := range values {
			inputs = append(inputs, `{"a": `+a+`, "b": `+b+`}`)
			for _, c := range values {
				inputs = append(inputs, `{"a": `+a+`, "b": `+b+`, "c": `+c+`}`)
			}
		}
	}

	for i, module := range modules {
		t.Run(fmt.Sprintf("module %d", i), func(t *testing.T) {
			t.Parallel()

			c := ast.NewCompiler()
			mod := ast.MustParseModuleWithOpts("package test\n\n"+module, logicalParserOptions())
			c.Compile(map[string]*ast.Module{"test": mod})
			if c.Failed() {
				t.Fatal(c.Errors)
			}

			for _, in := range inputs {
				input := ast.MustParseTerm(in)

				run := func(indexing bool) string {
					t.Helper()

					res, err := NewQuery(ast.MustParseBody("data.test.p = x")).
						WithCompiler(c).
						WithInput(input).
						WithIndexing(indexing).
						Run(t.Context())
					if err != nil {
						return fmt.Sprintf("error: %v", err)
					}

					return fmt.Sprintf("%v", res)
				}

				if exp, act := run(false), run(true); exp != act {
					t.Errorf("input %v: expected %v (indexing disabled) but got %v", in, exp, act)
				}
			}
		})
	}
}

func TestTopDownLogicalAndWildcardCardinality(t *testing.T) {
	t.Parallel()

	// Wildcard iteration inside an `and` operand must keep single-result
	// (findOne) semantics and not be flattened into the enclosing comprehension.
	module := `package test
		import future.keywords.and
		p := [1 | { input.arr[_] == 1 } and true]`

	c := ast.NewCompiler()
	c.Compile(map[string]*ast.Module{"test": ast.MustParseModuleWithOpts(module, logicalParserOptions())})
	if c.Failed() {
		t.Fatal(c.Errors)
	}

	res, err := NewQuery(ast.MustParseBody("data.test.p = x")).
		WithCompiler(c).
		WithInput(ast.MustParseTerm(`{"arr": [1, 1, 1]}`)).
		Run(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("expected 1 result, got %d: %v", len(res), res)
	}
	exp := ast.MustParseTerm(`[1]`)
	if exp.Value.Compare(res[0]["x"].Value) != 0 {
		t.Errorf("expected %v, got %v", exp, res[0]["x"])
	}
}

func BenchmarkLogicalAndImplicitVsExplicit(b *testing.B) {
	module := `package p
		import future.keywords.and

		r1 if input.x and input.y and input.z and input.foo and input.bar and input.baz

		r2 if {
			input.x
			input.y
			input.z
			input.foo
			input.bar
			input.baz
		}`

	c := ast.NewCompiler()
	c.Compile(map[string]*ast.Module{"p.rego": ast.MustParseModuleWithOpts(module, logicalParserOptions())})
	if c.Failed() {
		b.Fatal(c.Errors)
	}
	input := ast.MustParseTerm(`{"x": true, "y": true, "z": true, "foo": true, "bar": true, "baz": true}`)

	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "implicit_and", query: "data.p.r2"},
		{name: "explicit_and", query: "data.p.r1"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			body := ast.MustParseBody(tc.query)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				res, err := NewQuery(body).WithCompiler(c).WithInput(input).Run(b.Context())
				if err != nil || len(res) == 0 {
					b.Fatalf("unexpected result: res=%v err=%v", res, err)
				}
			}
		})
	}
}
