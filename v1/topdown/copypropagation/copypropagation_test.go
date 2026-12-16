// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package copypropagation

import (
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

// A variable bound to an 'unknown' ref is only known to be defined by the binding
// itself. If the binding is removed and the ref is plugged into a negation, the
// result succeeds where the original query did not (the ref being undefined).
func TestApplyBindingUsedUnderNegation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note     string
		query    string
		livevars []string
		want     string
	}{
		{
			note:  "negation only: binding is retained",
			query: `role = input.role; not role = "guest"`,
			want:  `not input.role = "guest"; _ = input.role`,
		},
		{
			note:  "multiple negations: binding is retained once",
			query: `role = input.role; not role = "guest"; not role = "admin"`,
			want:  `not input.role = "guest"; not input.role = "admin"; _ = input.role`,
		},
		{
			note:  "alias: binding is retained",
			query: `role = input.role; y = role; not y = "guest"`,
			want:  `not input.role = "guest"; _ = input.role`,
		},
		{
			note:  "negation of call: binding is retained",
			query: `role = input.role; not startswith(role, "g")`,
			want:  `not startswith(input.role, "g"); _ = input.role`,
		},
		{
			note:  "only used by a call, which is used under negation: call is kept as a variable, ref binding is redundant",
			query: `role = input.role; z = lower(role); not z = "guest"`,
			want:  `not z = "guest"; z = lower(input.role)`,
		},
		{
			note:  "call used positively and under negation: evaluated once",
			query: `role = input.role; z = lower(role); z != "a"; not z = "guest"`,
			want:  `neq(z, "a"); not z = "guest"; z = lower(input.role)`,
		},
		{
			note:  "call used twice positively, no negation: inlined",
			query: `role = input.role; z = lower(role); z != "a"; z != "b"`,
			want:  `neq(lower(input.role), "a"); neq(lower(input.role), "b")`,
		},
		{
			note:  "two calls only used under negation",
			query: `role = input.role; z = lower(role); w = upper(role); not z = w`,
			want:  `not z = w; z = lower(input.role); w = upper(input.role)`,
		},
		{
			note:  "used positively after the negation: no extra binding",
			query: `role = input.role; not role = "guest"; role != "admin"`,
			want:  `not input.role = "guest"; input.role != "admin"`,
		},
		{
			note:  "used positively before the negation: no extra binding",
			query: `role = input.role; role != "admin"; not role = "guest"`,
			want:  `input.role != "admin"; not input.role = "guest"`,
		},
		{
			note:     "live var: query is unchanged, no duplicate binding",
			query:    `role = input.role; not role = "guest"`,
			livevars: []string{"role"},
			want:     `role = input.role; not role = "guest"`,
		},
		{
			note:  "constant: propagated, no binding",
			query: `g = "guest"; not input.role = g`,
			want:  `not input.role = "guest"`,
		},
		{
			note:  "no binding: negated unknown ref",
			query: `not input.role = "guest"`,
			want:  `not input.role = "guest"`,
		},
		{
			note:  "used in non-negated expression only: propagated, no binding",
			query: `role = input.role; role = "guest"`,
			want:  `"guest" = input.role`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			got := apply(t, tc.query, tc.livevars, ast.ParserOptions{})
			want := ast.MustParseBody(tc.want)
			if got.String() != want.String() {
				t.Errorf("expected:\n%v\ngot:\n%v", want, got)
			}
		})
	}
}

// With the v2 'not' semantics, the body of a 'not' is part of the negation: if
// a value bound inside the body is undefined, the body fails, and the 'not'
// succeeds, in the query as well as in the result. Bindings made inside the
// body must therefore not be retained.
func TestApplyBindingInNotBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note  string
		query string
		want  string
	}{
		{
			note:  "inner binding: propagated, no extra expression",
			query: `not { x = input.x; x > 0 }`,
			want:  `not { input.x > 0 }`,
		},
		{
			note:  "inner binding used by several expressions: propagated, no extra expression",
			query: `not { x = input.x; x > 0; x < 10 }`,
			want:  `not { input.x > 0; input.x < 10 }`,
		},
		{
			note:  "inner binding of call output: propagated, no extra expression",
			query: `not { x = input.x; lower(x, y); y = "guest" }`,
			want:  `not { lower(input.x, "guest") }`,
		},
		{
			note:  "outer binding used in body: retained",
			query: `y = input.y; not { x = input.x; x = y }`,
			want:  `not { input.x = input.y }; _ = input.y`,
		},
		{
			note:  "outer binding used in body, also used positively: no extra binding",
			query: `y = input.y; not { x = input.x; x = y }; y != "a"`,
			want:  `not { input.x = input.y }; input.y != "a"`,
		},
		{
			note:  "inner binding only used under an inner negation: check retained inside the body",
			query: `not { x = input.x; not x = 1 }`,
			want:  `not { not input.x = 1; _ = input.x }`,
		},
		{
			note:  "triple nested negation of an outer binding: retained",
			query: `y = input.y; not { not { not y = 1 } }`,
			want:  `not { not { not input.y = 1 } }; _ = input.y`,
		},
		{
			note:  "outer binding used under a negation and under a nested negation: retained once",
			query: `y = input.y; not y = "a"; not { not y = "b" }`,
			want:  `not input.y = "a"; not { not input.y = "b" }; _ = input.y`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			got := apply(t, tc.query, nil, ast.ParserOptions{FutureKeywords: []string{"not"}})
			want := ast.MustParseBodyWithOpts(tc.want, ast.ParserOptions{FutureKeywords: []string{"not"}})
			if got.String() != want.String() {
				t.Errorf("expected:\n%v\ngot:\n%v", want, got)
			}
		})
	}
}

// A var of the outer scope used in a not body nested in another not body, must
// be treated as live there too: it can't be replaced by the constant it is
// compared to, which would make the comparison trivially true.
func TestApplyOuterVarInNestedNotBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note     string
		query    string
		livevars []string
		want     string
	}{
		{
			note:     "live var, nested not body",
			query:    `not { not z = "g" }`,
			livevars: []string{"z"},
			want:     `not { not z = "g" }`,
		},
		{
			note:     "live var, triple nested not body",
			query:    `not { not { not z = "g" } }`,
			livevars: []string{"z"},
			want:     `not { not { not z = "g" } }`,
		},
		{
			note:  "call binding, nested not body",
			query: `z = lower(input.role); not { not z = "g" }`,
			want:  `not { not z = "g" }; z = lower(input.role)`,
		},
		{
			note:  "call binding, nested not body, with a comprehension",
			query: `z = lower(input.role); not { not count([1 | z = "g"], 1) }`,
			want:  `not { not count([1 | z = "g"], 1) }; z = lower(input.role)`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			popts := ast.ParserOptions{FutureKeywords: []string{"not"}}
			got := apply(t, tc.query, tc.livevars, popts)
			want := ast.MustParseBodyWithOpts(tc.want, popts)
			if got.String() != want.String() {
				t.Errorf("expected:\n%v\ngot:\n%v", want, got)
			}
		})
	}
}

// A binding whose value overlaps a `with` target must not be plugged into the
// expression governed by that `with`, as doing so evaluates the ref under the
// overridden value instead of the outer scope.
func TestApplyWithTargetScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note  string
		query string
		want  string
	}{
		{
			note:  "ref under broader with target is not plugged",
			query: `role = input.role; data.example.f(role) with input as {"foo": "bar"}`,
			want:  `data.example.f(role) with input as {"foo": "bar"}; role = input.role`,
		},
		{
			note:  "ref matching exact with target is not plugged",
			query: `role = input.role; role = "g" with input.role as "x"`,
			want:  `role = "g" with input.role as "x"; role = input.role`,
		},
		{
			note:  "ref under narrower with target is not plugged",
			query: `obj = input.a; data.example.f(obj) with input.a.b as 1`,
			want:  `data.example.f(obj) with input.a.b as 1; obj = input.a`,
		},
		{
			note:  "ref head concatenation overlapping with target is not plugged",
			query: `obj = input.a; data.example.f(obj.b) with input.a.b as 1`,
			want:  `data.example.f(obj.b) with input.a.b as 1; obj = input.a`,
		},
		{
			note:  "ref disjoint from with target is still plugged",
			query: `role = input.role; data.example.f(role) with input.k as 1`,
			want:  `data.example.f(input.role) with input.k as 1`,
		},
		{
			note:  "ref plugged into with value remains in outer scope",
			query: `role = input.role; data.example.f() with input as {"foo": role}`,
			want:  `data.example.f() with input as {"foo": input.role}`,
		},
		{
			note:  "call containing affected ref is not plugged",
			query: `role = input.role; z = lower(role); data.example.f(z) with input as {"foo": "bar"}`,
			want:  `data.example.f(z) with input as {"foo": "bar"}; z = lower(input.role)`,
		},
		{
			note:  "call to mocked builtin is not plugged",
			query: `z = lower("ABC"); data.example.f(z) with lower as data.mock.lower`,
			want:  `data.example.f(z) with lower as data.mock.lower; z = lower("ABC")`,
		},
		{
			note:  "bare input alias is not plugged into with target",
			query: `orig = input; data.example.f(orig) with input as {"foo": "bar"}`,
			want:  `data.example.f(orig) with input as {"foo": "bar"}; orig = input`,
		},
		{
			note:  "nested with inside not body blocks plugging of outer ref",
			query: `role = input.role; not { data.example.f(role) with input as {"foo": "bar"} }`,
			want:  `not { data.example.f(role) with input as {"foo": "bar"} }; role = input.role`,
		},
		{
			note:  "with on not body blocks plugging of outer ref",
			query: `role = input.role; not { data.example.f(role) } with input as {"foo": "bar"}`,
			want:  `not { data.example.f(role) } with input as {"foo": "bar"}; role = input.role`,
		},
		{
			note:  "dynamic ref overlapping with target is not plugged",
			query: `x = input[k]; data.example.f(x) with input.role as "x"`,
			want:  `data.example.f(x) with input.role as "x"; x = input[k]`,
		},
		{
			note:  "constant binding is still plugged under with",
			query: `g = "guest"; data.example.f(g) with input as {"foo": "bar"}`,
			want:  `data.example.f("guest") with input as {"foo": "bar"}`,
		},
	}

	popts := ast.ParserOptions{FutureKeywords: []string{"not"}}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			got := apply(t, tc.query, nil, popts)
			want := ast.MustParseBodyWithOpts(tc.want, popts)
			if got.String() != want.String() {
				t.Errorf("expected:\n%v\ngot:\n%v", want, got)
			}
		})
	}
}

func apply(t *testing.T, query string, livevars []string, popts ast.ParserOptions) ast.Body {
	t.Helper()

	compiler := ast.NewCompiler()
	live := ast.NewVarSet()
	for _, v := range livevars {
		live.Add(ast.Var(v))
	}

	return New(live).
		WithCompiler(compiler).
		Apply(ast.MustParseBodyWithOpts(query, popts))
}
